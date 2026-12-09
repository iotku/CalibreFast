package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// manyPart: n books not in this library, each a favorite with a place, on
// a shelf of the part's, with a day of reading.
func manyPart(exportID string, n int, account bool) []byte {
	p := accountPart{Format: accountFileFormat, Version: accountFileVersion, ExportID: exportID, Part: 1, Of: 1,
		ExportedAt: time.Now().Unix(), LibraryID: "another-library", Shelves: []accountShelf{{Key: 1, Name: "Lots", CreatedAt: 1}}}
	if account {
		p.Account = &accountSettings{HiddenTags: []string{"Spoilers", "Horror"}}
	}
	day := time.Now().Format(dayLayout)
	for i := range n {
		pos := int64(i)
		p.Books = append(p.Books, accountBook{UUID: srcUUID(5000 + i), Kind: "book", Identity: userPlaceholderMeta{Title: fmt.Sprintf("Far %d", i), Authors: []string{"Nobody"}},
			Favorite: &accountFavorite{CreatedAt: 1, Position: &pos},
			Shelves:  []accountShelfEntry{{Shelf: 1, AddedAt: 1, Position: &pos}},
			Activity: []accountActivity{{Day: day, ClientID: "web", Pages: 3, Seconds: 60, UpdatedAt: 1}}})
	}
	b, _ := json.Marshal(p)
	return b
}

// A part bigger than a batch: the preview's counts are the apply's (a
// shelf it made is there in every batch), and a part that stops partway
// keeps what it stored; sending it again completes it at no extra cost.
func TestAccountImportBatches(t *testing.T) {
	setupLibraryAndUser(t, 0)
	freshImportLimits(t)
	n := importBatchBooks*2 + 50
	part := manyPart("many", n, false)

	one, _ := createUser("one", "longenough-pw", false)
	_, prev := previewImport(t, one, part)
	if prev == nil {
		t.Fatal("preview failed")
	}
	if n := len(accountSnapshot(t, one.ID)["favorites"]); n != 0 || importUsage(t, one.ID) != 0 {
		t.Fatalf("the preview wrote %d favorites", n)
	}
	rep := mustApply(t, one, part, nil)
	if prev.RowsWritten != rep.RowsWritten || prev.BytesWritten != rep.BytesWritten || prev.NewPlaceholds != n || rep.NewPlaceholds != n {
		t.Errorf("preview %d rows %d bytes %d new, apply %d rows %d bytes %d new", prev.RowsWritten, prev.BytesWritten, prev.NewPlaceholds,
			rep.RowsWritten, rep.BytesWritten, rep.NewPlaceholds)
	}
	if got := shelfInOrder(t, one.ID, "Lots"); len(got) != n || got[0] != srcUUID(5000) || got[n-1] != srcUUID(5000+n-1) {
		t.Errorf("shelf: %d books", len(got))
	}
	var rows, bytes int64
	_ = appDB.QueryRow(`SELECT rows_written, bytes_written FROM account_imports WHERE user_id = ? AND export_id = 'many'`, one.ID).Scan(&rows, &bytes)
	if rows != rep.RowsWritten || bytes != rep.BytesWritten || importUsage(t, one.ID) != bytes {
		t.Errorf("recorded %d rows %d bytes, usage %d; wrote %d rows %d bytes", rows, bytes, importUsage(t, one.ID), rep.RowsWritten, rep.BytesWritten)
	}
	var imports int
	_ = appDB.QueryRow(`SELECT imports FROM account_import_usage WHERE user_id = ?`, one.ID).Scan(&imports)
	if imports != 1 {
		t.Errorf("one import counted as %d", imports)
	}

	// The allowance reached partway (the worst-case check bypassed): the
	// batches before it stay, the import stops and says what it stored.
	two, _ := createUser("two", "longenough-pw", false)
	var p accountPart
	if err := json.Unmarshal(part, &p); err != nil {
		t.Fatal(err)
	}
	ip, err := cleanImportPart(&p)
	if err != nil {
		t.Fatal(err)
	}
	worst := ip.worst
	ip.worst = 0
	accountMB = 1 // the flags count bytes
	accountMove.ImportPartMB = 1 << 30
	accountMove.ImportMaxMB = int(rep.BytesWritten * 2 / 3)
	_, err = runAccountImport(two, ip, nil, true)
	var over *importAllowanceErr
	if !errors.As(err, &over) || over.storedRows == 0 || !strings.Contains(over.Error(), "partway") {
		t.Fatalf("allowance partway: %v", err)
	}
	stored := len(favoritesInOrder(t, two.ID))
	if stored == 0 || stored >= n || stored%importBatchBooks != 0 {
		t.Errorf("%d favorites kept, not whole batches", stored)
	}
	if u := importUsage(t, two.ID); u > int64(accountMove.ImportMaxMB) || u != over.storedBytes {
		t.Errorf("usage %d, stored %d, limit %d", u, over.storedBytes, accountMove.ImportMaxMB)
	}
	// Sent again with room: the rest, and the same in all as at once.
	accountMove.ImportMaxMB = int(over.storedBytes + worst)
	mustApply(t, two, part, nil)
	if importUsage(t, two.ID) != importUsage(t, one.ID) {
		t.Errorf("in two goes %d bytes, at once %d", importUsage(t, two.ID), importUsage(t, one.ID))
	}
	diffSnapshots(t, "in two goes", accountSnapshot(t, one.ID), accountSnapshot(t, two.ID))

	// Past the allowance in the account settings: 413 with the figures, not
	// a failure.
	three, _ := createUser("three", "longenough-pw", false)
	if err := json.Unmarshal(manyPart("settings", 1, true), &p); err != nil {
		t.Fatal(err)
	}
	ip, _ = cleanImportPart(&p)
	ip.worst = 0
	accountMove.ImportMaxMB = 3
	if _, err := runAccountImport(three, ip, nil, true); !errors.As(err, &over) {
		t.Errorf("settings past the allowance: %v", err)
	}
	if importUsage(t, three.ID) != 0 || len(rowsOf(t, `SELECT name FROM hidden_tags WHERE user_id = ?`, three.ID)) != 0 {
		t.Error("settings past the allowance left something")
	}
}

// A shelf takes at most maxBooksPerShelf: the rest are refused, and listed.
func TestAccountImportShelfFull(t *testing.T) {
	u, _ := setupLibraryAndUser(t, 0)
	freshImportLimits(t)
	res, err := appDB.Exec(`INSERT INTO shelves (owner_id, name, created_at, updated_at) VALUES (?, 'Lots', 1, 1)`, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	mustExecApp(t, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO shelf_books (shelf_id, book_uuid, added_at) SELECT ?, 'filler-' || i, 1 FROM n`, maxBooksPerShelf-1, id)
	part := manyPart("full", 3, false)
	_, prev := previewImport(t, u, part)
	rep := mustApply(t, u, part, nil)
	for _, r := range []*importReport{prev, rep} {
		if r == nil {
			t.Fatal("no report")
		}
		full := 0
		for _, b := range r.Books {
			if slices.ContainsFunc(b.Refused, func(s string) bool { return strings.Contains(s, `"Lots": full`) }) {
				full++
			}
		}
		if full != 2 {
			t.Errorf("applied %v: %d books refused for a full shelf, want 2", r.Applied, full)
		}
	}
	var n int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM shelf_books WHERE shelf_id = ?`, id).Scan(&n)
	if n != maxBooksPerShelf {
		t.Errorf("%d books on the shelf", n)
	}
	if len(favoritesInOrder(t, u.ID)) != 3 {
		t.Error("the books' other rows weren't imported")
	}
}

// Reading activity: the most of each, never summed, never lowered.
func TestAccountImportActivity(t *testing.T) {
	u, L := setupLibraryAndUser(t, 1)
	freshImportLimits(t)
	day := time.Now().Format(dayLayout)
	book := func(pages, secs int64) accountBook {
		return accountBook{UUID: L[0], Kind: "book", Identity: userPlaceholderMeta{Title: "Here"},
			Activity: []accountActivity{{Day: day, ClientID: "web", Pages: pages, Seconds: secs, UpdatedAt: 5}}}
	}
	minutes := func() (int64, int64) {
		var p, s int64
		_ = appDB.QueryRow(`SELECT pages, seconds FROM reading_activity WHERE user_id = ? AND book_uuid = ? AND day = ?`, u.ID, L[0], day).Scan(&p, &s)
		return p, s
	}
	// Two books from the file that are one here.
	mustApply(t, u, matchPart("act", 1, 1, book(10, 600), book(4, 900)), nil)
	if p, s := minutes(); p != 10 || s != 900 {
		t.Errorf("two onto one: %d pages %d s", p, s)
	}
	// Less: nothing; more: raised.
	if rep := mustApply(t, u, matchPart("act-less", 1, 1, book(1, 1)), nil); rep.RowsWritten != 0 {
		t.Errorf("less reading wrote %d rows", rep.RowsWritten)
	}
	if rep := mustApply(t, u, matchPart("act-more", 1, 1, book(12, 300)), nil); rep.RowsWritten != 1 {
		t.Errorf("more reading wrote %d rows", rep.RowsWritten)
	}
	if p, s := minutes(); p != 12 || s != 900 {
		t.Errorf("after more: %d pages %d s", p, s)
	}
}

// The apply request's keys in either order, and others ignored.
func TestAccountImportRequestOrder(t *testing.T) {
	u, _ := setupLibraryAndUser(t, 0)
	freshImportLimits(t)
	part := matchPart("keys", 1, 1, accountBook{UUID: srcUUID(1), Kind: "book", Identity: userPlaceholderMeta{Title: "Keys"}, Favorite: &accountFavorite{CreatedAt: 1}})
	body := `{"part":` + string(part) + `,"extra":[1,{"a":2}],"overrides":{}}`
	if rec := call(t, accountImportMux(), u, "POST", "/api/me/account-import", body); rec.Code != http.StatusOK {
		t.Errorf("part first: %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{`{"overrides":{}}`, `[1]`, `{"part":` + string(part)} {
		if rec := call(t, accountImportMux(), u, "POST", "/api/me/account-import", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%.30s: %d", bad, rec.Code)
		}
	}
}
