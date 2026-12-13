package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// accountExportMux: the export routes as routes.go registers them.
func accountExportMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /account/export", requireUser(accountExportHandler))
	mux.HandleFunc("GET "+accountExportLinkPrefix+"{token}", accountExportTokenHandler)
	mux.HandleFunc("GET /api/me/account-import/limits", requireUser(accountLimitsHandler))
	return mux
}

// freshExportLimits: the export and sign-in limits start empty, and the
// switches and clock as configured, for this test.
func freshExportLimits(t *testing.T) {
	t.Helper()
	origExp, origLogin, origRun := accountExportLimiter, accountExportLinkLimiter, accountExportsRunning
	origMove, origMB, origClock, origGrace := accountMove, accountMB, accountExportClock, accountDeleteGrace
	accountExportLimiter = &limiter{hits: map[string][]time.Time{}, max: 6, window: time.Hour, nowFunc: time.Now}
	accountExportLinkLimiter = &limiter{hits: map[string][]time.Time{}, max: 10, window: 15 * time.Minute, nowFunc: time.Now}
	accountExportsRunning = newOneAtATime()
	t.Cleanup(func() {
		accountExportLimiter, accountExportLinkLimiter, accountExportsRunning = origExp, origLogin, origRun
		accountMove, accountMB, accountExportClock, accountDeleteGrace = origMove, origMB, origClock, origGrace
	})
	placeholdersChanged()
	t.Cleanup(placeholdersChanged)
}

// getExport: GET path as u (nil: no session).
func getExport(t *testing.T, u *User, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	if u != nil {
		req = asUser(req, u)
	}
	rec := httptest.NewRecorder()
	accountExportMux().ServeHTTP(rec, req)
	return rec
}

// exportParts: the parts of an export response, each as sent and decoded.
func exportParts(t *testing.T, rec *httptest.ResponseRecorder) ([][]byte, []accountPart) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("export: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment;") {
		t.Errorf("export headers: %v", rec.Header())
	}
	var raw [][]byte
	switch ct := rec.Header().Get("Content-Type"); ct {
	case "application/json":
		raw = [][]byte{rec.Body.Bytes()}
	case "application/zip":
		body := rec.Body.Bytes()
		zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
		if err != nil {
			t.Fatal(err)
		}
		for i, f := range zr.File {
			if !regexp.MustCompile(fmt.Sprintf(`^calibrefast-account-\d{4}-\d\d-\d\d-part-%02d-of-%02d\.json$`, i+1, len(zr.File))).MatchString(f.Name) {
				t.Errorf("part file name %q", f.Name)
			}
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(rc)
			rc.Close()
			raw = append(raw, b)
		}
	default:
		t.Fatalf("content type %q", ct)
	}
	var parts []accountPart
	for _, b := range raw {
		var p accountPart
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatalf("part doesn't decode: %v", err)
		}
		parts = append(parts, p)
	}
	return raw, parts
}

func findBook(parts []accountPart, uuid string) []accountBook {
	var out []accountBook
	for _, p := range parts {
		for _, b := range p.Books {
			if b.UUID == uuid {
				out = append(out, b)
			}
		}
	}
	return out
}

// seedAccount: a user with a little of everything, on a library book, a
// global placeholder, one of their own placeholders and a book that left.
func seedAccount(t *testing.T) (u, other *User, book, ph string) {
	t.Helper()
	u, books := setupLibraryAndUser(t, 1)
	book = books[0]
	other, err := createUser("other", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	_, ashton, _, err := insertBookIntoCalibreDB(calibreDB, &UploadedBookMeta{OPFMetadata: OPFMetadata{
		Title: "Commas", Creators: []string{"Ashton, Hugh"},
		Identifiers: []opfIdentifier{{Scheme: "isbn", Value: "978-0-306-40615-7"}, {Scheme: "hardcover-id", Value: "4242"}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := &placeholder{Meta: OPFMetadata{Title: "Wanted", Creators: []string{"B"}, Series: "Saga", SeriesIndex: "2"}}
	if err := savePlaceholder(p, nil); err != nil {
		t.Fatal(err)
	}
	ph = p.UUID
	userBookFixture(t, u.ID, book, "a", 100)
	userBookFixture(t, u.ID, ashton, "b", 110)
	userBookFixture(t, u.ID, ph, "c", 120)
	userBookFixture(t, u.ID, "up-elsewhere", "d", 130)
	userBookFixture(t, u.ID, "gone-book", "e", 140)
	userBookFixture(t, other.ID, book, "zz-other", 150)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`CREATE TABLE IF NOT EXISTS library_id (id INTEGER PRIMARY KEY, uuid TEXT NOT NULL UNIQUE)`, nil},
		{`INSERT INTO library_id (uuid) VALUES ('lib-1234')`, nil},
	} {
		if _, err := calibreDB.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO user_placeholders (user_id, uuid, meta, created_at) VALUES (?, 'up-elsewhere', '{"title":"Elsewhere","authors":["C"],"isbns":["9781234567897"]}', 1)`, []any{u.ID}},
		{`INSERT INTO book_digests (book_uuid, format, digest, size, mtime) VALUES (?, 'epub', 'digest-0', 1, 1)`, []any{book}},
		{`INSERT INTO annotations (user_id, book_uuid, client_id, format, anchor, created_at, updated_at, deleted) VALUES (?, ?, 'an-deleted', 'epub', 'x', 1, 1, 1)`, []any{u.ID, book}},
		{`INSERT INTO user_prefs (user_id, prefs) VALUES (?, '{"theme":"dark"}')`, []any{u.ID}},
		{`INSERT INTO user_time_zones (user_id, zone) VALUES (?, 'Europe/Paris')`, []any{u.ID}},
		{`INSERT INTO home_layout (user_id, layout) VALUES (?, '["reading","saved"]')`, []any{u.ID}},
		{`INSERT INTO hidden_tags (user_id, name) VALUES (?, 'Spoilers')`, []any{u.ID}},
		{`INSERT INTO tag_pins (user_id, name, position) VALUES (?, 'Fantasy', 2)`, []any{u.ID}},
		{`INSERT INTO series_pins (user_id, name, position, show_finished) VALUES (?, 'Saga', 1, 1)`, []any{u.ID}},
		{`INSERT INTO aggregate_favorites (user_id, kind, name, created_at, position) VALUES (?, 'author', 'Ashton, Hugh', 5, 3)`, []any{u.ID}},
		{`INSERT INTO aggregate_favorites (user_id, kind, name, created_at, removed_at) VALUES (?, 'author', 'Removed Author', 5, 6)`, []any{u.ID}},
		{`UPDATE shelves SET position = 7, private = 1, description = 'my shelf' WHERE owner_id = ?`, []any{u.ID}},
		{`INSERT INTO shelf_pins (user_id, shelf_id, pinned, position) SELECT owner_id, id, 1, 9 FROM shelves WHERE owner_id = ?`, []any{u.ID}},
		// Not exported: their sign-ins, Hardcover, push and notifications.
		{`INSERT INTO user_prefs (user_id, prefs) VALUES (?, '{"theme":"other-users-theme"}')`, []any{other.ID}},
		{`INSERT INTO aggregate_favorites (user_id, kind, name, created_at) VALUES (?, 'author', 'Other Users Author', 5)`, []any{other.ID}},
	} {
		if _, err := appDB.Exec(q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	// A shelf of someone else's with the user's book on it: theirs.
	res, err := appDB.Exec(`INSERT INTO shelves (owner_id, name, created_at, updated_at) VALUES (?, 'Other Shelf', 0, 0)`, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := res.LastInsertId()
	_, _ = appDB.Exec(`INSERT INTO shelf_books (shelf_id, book_uuid, added_at) VALUES (?, 'only-on-other-shelf', 1)`, sid)
	return u, other, book, ph
}

func TestAccountExportContents(t *testing.T) {
	freshExportLimits(t)
	u, other, book, ph := seedAccount(t)
	if err := startSession(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), u.ID); err != nil {
		t.Fatal(err)
	}
	syncKey, err := newSyncKey(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	var sessionHash string
	_ = appDB.QueryRow(`SELECT token_hash FROM sessions WHERE user_id = ?`, u.ID).Scan(&sessionHash)

	raw, parts := exportParts(t, getExport(t, u, "/account/export"))
	if len(parts) != 1 {
		t.Fatalf("%d parts for a small account", len(parts))
	}
	p := parts[0]
	if p.Format != accountFileFormat || p.Version != accountFileVersion || p.Part != 1 || p.Of != 1 || p.ExportID == "" || p.ExportedAt == 0 {
		t.Errorf("header: %+v", p)
	}
	if p.LibraryID != "lib-1234" {
		t.Errorf("library id %q", p.LibraryID)
	}

	// Account settings.
	a := p.Account
	if a == nil || string(a.Prefs) != `{"theme":"dark"}` || a.TimeZone != "Europe/Paris" || string(a.HomeLayout) != `["reading","saved"]` ||
		!slices.Equal(a.HiddenTags, []string{"Spoilers"}) || len(a.TagPins) != 1 || *a.TagPins[0].Position != 2 ||
		len(a.SeriesPins) != 1 || !a.SeriesPins[0].ShowFinished {
		t.Errorf("account settings: %+v", a)
	}
	if len(a.AggregateFavorites) != 1 || a.AggregateFavorites[0].Name != "Ashton, Hugh" || *a.AggregateFavorites[0].Position != 3 {
		t.Errorf("aggregate favorites (live ones only): %+v", a.AggregateFavorites)
	}

	// Shelves, with their place and pin.
	if len(p.Shelves) != 1 || p.Shelves[0].Name != "Mine" || !p.Shelves[0].Private || *p.Shelves[0].Position != 7 ||
		!p.Shelves[0].Pinned || *p.Shelves[0].PinPosition != 9 || p.Shelves[0].Description != "my shelf" {
		t.Errorf("shelves: %+v", p.Shelves)
	}

	// Books, by uuid, each with every userBookTables row.
	var uuids []string
	for _, b := range p.Books {
		uuids = append(uuids, b.UUID)
	}
	if !slices.IsSorted(uuids) || len(uuids) != 5 {
		t.Errorf("books: %v", uuids)
	}
	has := map[string]func(b accountBook) bool{
		"favorites": func(b accountBook) bool { return b.Favorite != nil && *b.Favorite.Position == 3 },
		"reading_status": func(b accountBook) bool {
			return b.Status != nil && b.Status.Status == "finished" && *b.Status.Position == 2
		},
		"user_ratings":      func(b accountBook) bool { return b.Rating != nil && b.Rating.Rating == 7 },
		"reading_progress":  func(b accountBook) bool { return len(b.Progress) == 1 && b.Progress[0].Position == "epubcfi(/6/4)" },
		"bookmarks":         func(b accountBook) bool { return len(b.Bookmarks) == 1 },
		"annotations":       func(b accountBook) bool { return len(b.Annotations) == 1 && b.Annotations[0].Text == "words" },
		"reading_activity":  func(b accountBook) bool { return len(b.Activity) == 1 && b.Activity[0].Seconds == 600 },
		"reading_events":    func(b accountBook) bool { return len(b.Events) == 1 },
		"not_interested":    func(b accountBook) bool { return b.NotInterested != 0 },
		"on_deck_dismissed": func(b accountBook) bool { return b.OnDeckDismiss != 0 },
		"mark_changes":      func(b accountBook) bool { return len(b.MarkChanges) == 1 },
		"shelf_books": func(b accountBook) bool {
			return len(b.Shelves) == 1 && b.Shelves[0].Shelf == p.Shelves[0].Key && *b.Shelves[0].Position == 4
		},
	}
	for _, tb := range userBookTables {
		if has[tb.Name] == nil {
			t.Errorf("no check for %s: add one", tb.Name)
		}
	}
	for _, b := range p.Books {
		for name, ok := range has {
			if !ok(b) {
				t.Errorf("%s: %s missing or wrong: %+v", b.UUID, name, b)
			}
		}
	}

	// Identities.
	kinds := map[string]string{}
	for _, b := range p.Books {
		kinds[b.UUID] = b.Kind
		switch {
		case b.UUID == book:
			if b.Identity.Title != "Book 0" || !slices.Equal(b.Identity.Authors, []string{"A"}) || !slices.Equal(b.Identity.Digests, []string{"digest-0"}) {
				t.Errorf("library book identity: %+v", b.Identity)
			}
		case b.Identity.Title == "Commas":
			if !slices.Equal(b.Identity.Authors, []string{"Ashton, Hugh"}) || !slices.Contains(b.Identity.ISBNs, "9780306406157") || b.Identity.HardcoverID != "4242" {
				t.Errorf("identity of a book by an author with a comma: %+v", b.Identity)
			}
		case b.UUID == ph:
			if b.Kind != "placeholder" || b.Identity.Title != "Wanted" || b.Identity.Series != "Saga" || b.Identity.SeriesIndex != 2 {
				t.Errorf("placeholder: %+v", b)
			}
		case b.UUID == "up-elsewhere":
			if b.Kind != "user_placeholder" || b.Identity.Title != "Elsewhere" || !slices.Equal(b.Identity.ISBNs, []string{"9781234567897"}) {
				t.Errorf("user placeholder: %+v", b)
			}
		case b.UUID == "gone-book":
			if b.Kind != accountKindUnknown || b.Identity.Title != unknownBookTitle {
				t.Errorf("a book no longer here: %+v", b)
			}
		default:
			t.Errorf("unexpected book %s", b.UUID)
		}
	}

	// Never in it: deleted annotations, other users' data, secrets.
	body := string(raw[0])
	for _, leak := range []string{"an-deleted", "zz-other", "other-users-theme", "Other Users Author", "Other Shelf",
		"only-on-other-shelf", "Removed Author", syncKey, sessionHash, "longenough", "password", other.Username + `"`} {
		if leak != "" && strings.Contains(body, leak) {
			t.Errorf("export contains %q", leak)
		}
	}
	if strings.Contains(body, "hc_ref") || strings.Contains(body, "device_progress") {
		t.Error("export contains Hardcover or device data")
	}
}

// A book gone from the library and the recycling bin is still known by its
// last edit in the activity log; one known nowhere is "unknown".
func TestAccountExportEditedIdentity(t *testing.T) {
	freshExportLimits(t)
	seedAccount(t)
	after := `{"title":"Edited Away","creators":["Ashton, Hugh"],"identifiers":[{"scheme":"isbn","value":"978-0-306-40615-7"}],"series":"Saga","series_index":"3"}`
	for _, q := range []struct{ title, after string }{{"Older Title", `{"title":"Older Title"}`}, {"Edited Away", after}} {
		if _, err := appDB.Exec(`INSERT INTO edit_log (username, at, action, kind, target, title, after) VALUES ('x', 1, 'edit', ?, 'edited-gone', ?, ?)`,
			logKindBook, q.title, q.after); err != nil {
			t.Fatal(err)
		}
	}
	ids := bookIdentities([]string{"edited-gone", "known-nowhere"}, nil)
	got := ids["edited-gone"]
	if got.unknown || got.kind != "book" || got.meta.Title != "Edited Away" || !slices.Equal(got.meta.Authors, []string{"Ashton, Hugh"}) ||
		!slices.Contains(got.meta.ISBNs, "9780306406157") || got.meta.Series != "Saga" || got.meta.SeriesIndex != 3 {
		t.Errorf("from the activity log: %+v", got)
	}
	if n := ids["known-nowhere"]; !n.unknown || n.kind != accountKindUnknown {
		t.Errorf("known nowhere: %+v", n)
	}
}

// Small parts: several, each within the limit, a big book spread over
// consecutive ones.
func TestAccountExportParts(t *testing.T) {
	freshExportLimits(t)
	accountMB = 1000 // part_mb=4: 4000 bytes
	u, _, book, _ := seedAccount(t)
	for i := range 20 {
		userBookFixture(t, u.ID, fmt.Sprintf("filler-%02d", i), fmt.Sprintf("f%02d", i), 200)
	}
	for i := range 60 {
		if _, err := appDB.Exec(`INSERT INTO annotations (user_id, book_uuid, client_id, format, anchor, text, note, created_at, updated_at)
			VALUES (?, ?, ?, 'epub', 'epubcfi(/6/2,/1:0,/1:4)', ?, 'a note', ?, ?)`,
			u.ID, book, fmt.Sprintf("big-%03d", i), strings.Repeat("long highlighted text ", 8), 1000+i, 1000+i); err != nil {
			t.Fatal(err)
		}
	}

	raw, parts := exportParts(t, getExport(t, u, "/account/export?part_mb=4"))
	if len(parts) < 3 {
		t.Fatalf("only %d parts", len(parts))
	}
	var order []string
	for i, p := range parts {
		if len(raw[i]) > 4000 {
			t.Errorf("part %d is %d bytes, over 4000", i+1, len(raw[i]))
		}
		if p.Part != i+1 || p.Of != len(parts) || p.ExportID != parts[0].ExportID {
			t.Errorf("part %d header: part %d of %d, export %s", i+1, p.Part, p.Of, p.ExportID)
		}
		if (p.Account != nil) != (i == 0) {
			t.Errorf("part %d: account settings %v", i+1, p.Account != nil)
		}
		if len(p.Shelves) != 1 {
			t.Errorf("part %d: shelves %+v", i+1, p.Shelves)
		}
		for _, b := range p.Books {
			if len(order) == 0 || order[len(order)-1] != b.UUID {
				order = append(order, b.UUID)
			}
		}
	}
	if !slices.IsSorted(order) || len(order) != 25 {
		t.Errorf("books across parts: %d, sorted %v", len(order), slices.IsSorted(order))
	}

	// The big book: in consecutive parts, its rows all there once, what
	// isn't a list in the first share only.
	var in []int
	seen := map[string]bool{}
	for i, p := range parts {
		for _, b := range p.Books {
			if b.UUID != book {
				continue
			}
			in = append(in, i)
			if b.Identity.Title != "Book 0" || b.Kind != "book" {
				t.Errorf("share in part %d lacks its identity", i+1)
			}
			if (b.Favorite != nil || b.Status != nil || b.NotInterested != 0) != (len(in) == 1) {
				t.Errorf("share in part %d: favorite/status in the wrong share", i+1)
			}
			for _, a := range b.Annotations {
				if seen[a.ClientID] {
					t.Errorf("annotation %s twice", a.ClientID)
				}
				seen[a.ClientID] = true
			}
		}
	}
	if len(in) < 2 {
		t.Fatalf("the big book wasn't split: parts %v", in)
	}
	for j := 1; j < len(in); j++ {
		if in[j] != in[j-1]+1 {
			t.Errorf("the big book's shares aren't in consecutive parts: %v", in)
		}
	}
	if len(seen) != 61 {
		t.Errorf("%d of the big book's 61 annotations", len(seen))
	}

	// One part as large as allowed.
	if _, parts := exportParts(t, getExport(t, u, "/account/export?part_mb=500")); len(parts) != 1 {
		t.Errorf("part_mb above 95: %d parts", len(parts))
	}
}

func TestAccountExportOff(t *testing.T) {
	freshExportLimits(t)
	u, _, _, _ := seedAccount(t)
	accountMove.Export, accountMove.Import = false, false
	if rec := getExport(t, u, "/account/export"); rec.Code != http.StatusNotFound {
		t.Errorf("export with -account-export=false: %d", rec.Code)
	}
	rec := getExport(t, u, "/api/me/account-import/limits")
	var l accountMoveLimits
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil || rec.Code != 200 || l.Export || l.Import ||
		l.PartMB != 95 || l.MaxMB != 250 || l.MaxPlaceholders != 20000 || l.PartBytes != 95*accountMB {
		t.Errorf("limits: %d %+v", rec.Code, l)
	}
	if rec := getExport(t, nil, "/api/me/account-import/limits"); rec.Code != http.StatusUnauthorized {
		t.Errorf("limits without a session: %d", rec.Code)
	}
	if rec := getExport(t, nil, "/account/export"); rec.Code == http.StatusOK {
		t.Errorf("export without a session: %d", rec.Code)
	}
	// Read-only: only GET.
	req := httptest.NewRequest("POST", "/account/export", nil)
	rec = httptest.NewRecorder()
	accountMove.Export = true
	accountExportMux().ServeHTTP(rec, asUser(req, u))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /account/export: %d", rec.Code)
	}
}

func TestAccountExportLimits(t *testing.T) {
	freshExportLimits(t)
	u, other, _, _ := seedAccount(t)
	release, ok := accountExportsRunning.begin(u.ID)
	if !ok {
		t.Fatal("begin")
	}
	if rec := getExport(t, u, "/account/export"); rec.Code != http.StatusConflict {
		t.Errorf("a second export at once: %d", rec.Code)
	}
	if rec := getExport(t, other, "/account/export"); rec.Code != http.StatusOK {
		t.Errorf("someone else's export meanwhile: %d", rec.Code)
	}
	release()
	now := time.Now()
	accountExportLimiter.nowFunc = func() time.Time { return now }
	for i := range 6 {
		if rec := getExport(t, u, "/account/export"); rec.Code != http.StatusOK {
			t.Fatalf("export %d: %d", i+1, rec.Code)
		}
	}
	if rec := getExport(t, u, "/account/export"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("a 7th export in an hour: %d", rec.Code)
	}
	now = now.Add(time.Hour + time.Minute)
	if rec := getExport(t, u, "/account/export"); rec.Code != http.StatusOK {
		t.Errorf("an export an hour later: %d", rec.Code)
	}
}

func TestDeleteAccountExport(t *testing.T) {
	freshExportLimits(t)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	u, _, book, _ := seedAccount(t)
	admin, _ := createUser("theadmin", "longenough-pw", true)

	// The Account page: an export link and the grace period.
	page := func() string {
		rec := httptest.NewRecorder()
		renderAuthPage(rec, "account.html", AuthPageData{User: u}, http.StatusOK)
		return rec.Body.String()
	}
	if body := page(); !strings.Contains(body, `href="/account/move#move-export">Export my data first`) || !strings.Contains(body, "kept for 7 days, then deleted") ||
		!strings.Contains(body, `href="/account/move">Import / Export account data`) || strings.Contains(body, `action="/account/export"`) {
		t.Errorf("Account page: no export link or grace text")
	}
	accountDeleteGrace = 0
	if body := page(); !strings.Contains(body, "deleted immediately, and can't be restored") {
		t.Errorf("Account page with no grace period: %s", body)
	}
	accountMove.Export = false
	if body := page(); !strings.Contains(body, "doesn't allow moving accounts out") || strings.Contains(body, `href="/account/export"`) {
		t.Error("Account page with exports off still offers one")
	}
	accountMove.Export, accountDeleteGrace = true, 7*24*time.Hour

	_, fromSession := exportParts(t, getExport(t, u, "/account/export"))

	rec := deleteOwn(t, u, url.Values{"current": {"longenough-pw"}, "confirm_username": {"reader"}})
	m := regexp.MustCompile(`href="(/account/export/t/([A-Za-z0-9_-]+))"`).FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || m == nil {
		t.Fatalf("delete: %d, no export link in %s", rec.Code, rec.Body.String())
	}
	link, token := m[1], m[2]
	if !isPublicPath(link) {
		t.Error("the export link needs a session")
	}
	var deletedAt int64
	_ = appDB.QueryRow(`SELECT deleted_at FROM users WHERE id = ?`, u.ID).Scan(&deletedAt)

	// Without a session, the same export as from one.
	_, fromLink := exportParts(t, getExport(t, nil, link))
	norm := func(ps []accountPart) string {
		for i := range ps {
			ps[i].ExportID, ps[i].ExportedAt = "", 0
		}
		b, _ := json.Marshal(ps)
		return string(b)
	}
	if norm(fromLink) != norm(fromSession) {
		t.Error("the link's export differs from the session's")
	}
	if len(findBook(fromLink, book)) != 1 {
		t.Error("the link's export lacks the user's book")
	}
	if rec := getExport(t, nil, link+"x"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown token: %d", rec.Code)
	}

	// Exports off: 404.
	accountMove.Export = false
	if rec := getExport(t, nil, link); rec.Code != http.StatusNotFound {
		t.Errorf("exports off: %d", rec.Code)
	}
	accountMove.Export = true

	// After purgeAt: 404.
	accountExportClock = func() time.Time { return purgeAt(deletedAt).Add(time.Minute) }
	if rec := getExport(t, nil, link); rec.Code != http.StatusNotFound {
		t.Errorf("after purgeAt: %d", rec.Code)
	}
	accountExportClock = time.Now

	// Restored: the link ends.
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/admin/users/{id}/restore", adminRestoreUser)
	restore := httptest.NewRecorder()
	mux.ServeHTTP(restore, asUser(httptest.NewRequest("POST", "/api/admin/users/"+itoa(u.ID)+"/restore", nil), admin))
	if restore.Code != http.StatusOK {
		t.Fatalf("restore: %d", restore.Code)
	}
	if rec := getExport(t, nil, link); rec.Code != http.StatusNotFound {
		t.Errorf("after a restore: %d", rec.Code)
	}
	var n int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM account_export_tokens WHERE user_id = ?`, u.ID).Scan(&n)
	if n != 0 {
		t.Error("tokens kept after a restore")
	}

	// Purged: 404.
	u, _ = getUserByID(u.ID)
	rec = deleteOwn(t, u, url.Values{"current": {"longenough-pw"}, "confirm_username": {"reader"}})
	m = regexp.MustCompile(`href="(/account/export/t/[A-Za-z0-9_-]+)"`).FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatal("no link on deleting again")
	}
	if rec := getExport(t, nil, m[1]); rec.Code != http.StatusOK {
		t.Fatalf("second link: %d", rec.Code)
	}
	if err := purgeUser(u); err != nil {
		t.Fatal(err)
	}
	if rec := getExport(t, nil, m[1]); rec.Code != http.StatusNotFound {
		t.Errorf("after a purge: %d", rec.Code)
	}

	// Limited per address, like signing in.
	for range 10 {
		getExport(t, nil, link)
	}
	if rec := getExport(t, nil, link); rec.Code != http.StatusTooManyRequests {
		t.Errorf("many tries from one address: %d", rec.Code)
	}

	// The token is never logged, even in a slow request's line.
	log.Print(loggedPath(link))
	if strings.Contains(logs.String(), token) {
		t.Error("the token is in the log")
	}

	// No grace period: gone at once, no link.
	v, _ := createUser("quick", "longenough-pw", false)
	userBookFixture(t, v.ID, book, "q", 100)
	accountDeleteGrace = 0
	rec = deleteOwn(t, v, url.Values{"current": {"longenough-pw"}, "confirm_username": {"quick"}})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login?") {
		t.Fatalf("delete with no grace: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if _, err := getUserByID(v.ID); err == nil {
		t.Error("account kept with no grace period")
	}
	for name, c := range userBookCounts(t, v.ID, book) {
		if c != 0 {
			t.Errorf("%s rows kept with no grace period", name)
		}
	}
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM account_export_tokens`).Scan(&n)
	if n != 0 {
		t.Errorf("%d export tokens left", n)
	}
}

// A book merged into one still here: what the merge copied onto the kept
// book goes only with it, so the other server can't put it in the kept
// book's place in a list; what the merge couldn't copy still goes.
func TestAccountExportMergedAway(t *testing.T) {
	freshExportLimits(t)
	u, _, book, _ := seedAccount(t)
	userBookFixture(t, u.ID, "abcdef12-0000-4000-8000-000000000003", "m", 160)
	if _, err := appDB.Exec(`INSERT INTO book_redirects (old_uuid, new_uuid, created_at) VALUES ('abcdef12-0000-4000-8000-000000000003', ?, 1)`, book); err != nil {
		t.Fatal(err)
	}
	// The merge copied the bookmark (same file), not the highlight.
	if _, err := appDB.Exec(`INSERT INTO bookmarks (user_id, book_uuid, client_id, format, position, created_at) VALUES (?, ?, 'bm-m-mabcdef12', 'epub', 'epubcfi(/6/2)', 1)`, u.ID, book); err != nil {
		t.Fatal(err)
	}
	raw, _ := exportParts(t, getExport(t, u, "/account/export"))
	var p struct{ Books []accountBook }
	if err := json.Unmarshal(raw[0], &p); err != nil {
		t.Fatal(err)
	}
	var got *accountBook
	for i := range p.Books {
		if p.Books[i].UUID == "abcdef12-0000-4000-8000-000000000003" {
			got = &p.Books[i]
		}
	}
	if got == nil {
		t.Fatal("abcdef12-0000-4000-8000-000000000003 book with an uncopied highlight left out")
	}
	if got.Favorite != nil || got.Status != nil || len(got.Progress) != 0 || len(got.Shelves) != 0 || len(got.Activity) != 0 ||
		len(got.Events) != 0 || len(got.MarkChanges) != 0 || len(got.Bookmarks) != 0 {
		t.Errorf("abcdef12-0000-4000-8000-000000000003 book carries what the kept one has: %+v", got)
	}
	if len(got.Annotations) != 1 || got.Annotations[0].ClientID != "an-m" {
		t.Errorf("uncopied highlight: %+v", got.Annotations)
	}

	// Nothing left that the merge didn't copy: not exported at all.
	if _, err := appDB.Exec(`DELETE FROM annotations WHERE book_uuid = 'abcdef12-0000-4000-8000-000000000003'`); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"not_interested", "on_deck_dismissed"} {
		if _, err := appDB.Exec(`DELETE FROM ` + tbl + ` WHERE book_uuid = 'abcdef12-0000-4000-8000-000000000003'`); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ = exportParts(t, getExport(t, u, "/account/export"))
	if strings.Contains(string(raw[0]), "abcdef12-0000-4000-8000-000000000003") {
		t.Error("abcdef12-0000-4000-8000-000000000003 book with nothing of its own still exported")
	}
}

// A global placeholder removed by hand: its marks were in no list here, so
// they don't go as a placeholder (they'd come back on the other server);
// one a library book replaced keeps its identity.
func TestAccountExportRemovedPlaceholder(t *testing.T) {
	freshExportLimits(t)
	seedAccount(t)
	for _, q := range []struct{ uuid, by string }{{"ph-removed", ""}, {"ph-replaced", "some-book"}} {
		if _, err := appDB.Exec(`INSERT INTO placeholders (uuid, meta, created_at, updated_at, deleted_at, replaced_by) VALUES (?, '{"title":"Gone Want","creators":["A"]}', 1, 1, 2, ?)`, q.uuid, q.by); err != nil {
			t.Fatal(err)
		}
	}
	ids := bookIdentities([]string{"ph-removed", "ph-replaced"}, nil)
	if r := ids["ph-removed"]; !r.unknown {
		t.Errorf("removed by hand: %+v", r)
	}
	if r := ids["ph-replaced"]; r.unknown || r.kind != "placeholder" || r.meta.Title != "Gone Want" {
		t.Errorf("replaced: %+v", r)
	}
}
