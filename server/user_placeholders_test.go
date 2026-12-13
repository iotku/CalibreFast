package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Made-up uuids from "another server".
const (
	upA = "aaaaaaaa-0000-4000-8000-000000000001"
	upB = "bbbbbbbb-0000-4000-8000-000000000002"
	upC = "cccccccc-0000-4000-8000-000000000003"
)

func mustSaveUserPlaceholder(t *testing.T, uid int64, uuid string, m userPlaceholderMeta) {
	t.Helper()
	added, err := saveUserPlaceholder(appDB, uid, uuid, m, "old server")
	if err != nil || !added {
		t.Fatalf("save user placeholder %s: %v %v", uuid, added, err)
	}
}

func setWanted(t *testing.T, uid int64, uuid string, position int, at int64) {
	t.Helper()
	if _, err := appDB.Exec(`INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at, position) VALUES (?, ?, 'wanted', 'manual', ?, ?)`,
		uid, uuid, at, position); err != nil {
		t.Fatal(err)
	}
}

func userPlaceholderMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /me/{list}", requireUser(meListHandler))
	mux.HandleFunc("GET /me/unmatched", requireUser(userUnmatchedPageHandler))
	mux.HandleFunc("GET /me/missing/{uuid}", requireUser(userMissingPageHandler))
	mux.HandleFunc("POST /api/me/user-placeholders/{uuid}/fill", requireUser(userPlaceholderFillHandler))
	mux.HandleFunc("DELETE /api/me/user-placeholders/{uuid}", requireUser(userPlaceholderDeleteHandler))
	mux.HandleFunc("PUT /api/me/books/{uuid}/status", requireUser(setStatusHandler))
	mux.HandleFunc("PUT /api/me/books/{uuid}/favorite", requireUser(setFavoriteHandler))
	mux.HandleFunc("PUT /api/me/prefs", requireUser(putPrefsHandler))
	return mux
}

func myListUUIDs(t *testing.T, mux http.Handler, u *User, path string) []string {
	t.Helper()
	rec := call(t, mux, u, "GET", path, "")
	var books []Book
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &books) != nil {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
	}
	out := []string{}
	for _, b := range books {
		out = append(out, b.UUID)
	}
	return out
}

func TestCleanUserPlaceholderMeta(t *testing.T) {
	m := cleanUserPlaceholderMeta(userPlaceholderMeta{
		Title:       "  A\x00 title​\xff ",
		Authors:     []string{"Ashton, Hugh", "", "Ashton, Hugh", strings.Repeat("x", 1000)},
		ISBNs:       []string{"0-306-40615-2", "not an isbn", "9780306406157"},
		Series:      "S",
		SeriesIndex: -3,
		HardcoverID: "12<script>",
		Digests:     []string{"ABCDEFABCDEFABCDEFABCDEFABCDEFAB", "zz"},
	})
	if m.Title != "A title​" {
		t.Errorf("title %q", m.Title)
	}
	if len(m.Authors) != 2 || m.Authors[0] != "Ashton, Hugh" || len(m.Authors[1]) > maxUPName {
		t.Errorf("authors %q", m.Authors)
	}
	if !slices.Equal(m.ISBNs, []string{"9780306406157"}) {
		t.Errorf("isbns %q", m.ISBNs)
	}
	if m.SeriesIndex != 0 || m.HardcoverID != "" || !slices.Equal(m.Digests, []string{"abcdefabcdefabcdefabcdefabcdefab"}) {
		t.Errorf("cleaned: %+v", m)
	}
	if cleanUserPlaceholderMeta(userPlaceholderMeta{}).Title != "Untitled" {
		t.Error("no title")
	}
	setupTestAppDB(t)
	makeUsers(t, 1)
	for _, bad := range []string{"", "../etc", "abc", "zzzzzzzz-0000", strings.Repeat("a", 65)} {
		if _, err := saveUserPlaceholder(appDB, 1, bad, userPlaceholderMeta{Title: "x"}, ""); err == nil {
			t.Errorf("uuid %q accepted", bad)
		}
	}
}

// A user placeholder shows in its owner's lists and on its page, and to
// nobody else.
func TestUserPlaceholderShown(t *testing.T) {
	u, books := setupLibraryAndUser(t, 1)
	other, err := createUser("other", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	mustSaveUserPlaceholder(t, u.ID, upA, userPlaceholderMeta{Title: "Far Away", Authors: []string{"Ashton, Hugh"}})
	mustSaveUserPlaceholder(t, u.ID, upB, userPlaceholderMeta{Title: "Wanted Elsewhere"})
	if _, err := appDB.Exec(`INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at) VALUES (?, ?, 'finished', 'manual', 1)`, u.ID, upA); err != nil {
		t.Fatal(err)
	}
	setWanted(t, u.ID, upB, 0, 1)
	setWanted(t, other.ID, upB, 0, 1) // the same uuid in someone else's list: not theirs
	mux := userPlaceholderMux()

	rec := call(t, mux, u, "GET", "/me/finished?api=1&page=1", "")
	var got []Book
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 1 || got[0].UUID != upA ||
		got[0].Placeholder == nil || !got[0].Placeholder.Mine || got[0].Placeholder.Href != "/me/missing/"+upA || got[0].Authors != "Ashton, Hugh" {
		t.Fatalf("finished: %s", rec.Body)
	}
	if ids := myListUUIDs(t, mux, u, "/me/saved?api=1&page=1"); !slices.Equal(ids, []string{upB}) {
		t.Errorf("saved: %v", ids)
	}
	if ids := myListUUIDs(t, mux, other, "/me/saved?api=1&page=1"); len(ids) != 0 {
		t.Errorf("another user's saved shows someone's placeholder: %v", ids)
	}

	if rec := call(t, mux, u, "GET", "/me/missing/"+upA, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Far Away") {
		t.Errorf("own page: %d", rec.Code)
	}
	if rec := call(t, mux, other, "GET", "/me/missing/"+upA, ""); rec.Code != http.StatusNotFound {
		t.Errorf("another user's page: %d", rec.Code)
	}
	if rec := call(t, mux, u, "GET", "/me/unmatched", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Wanted Elsewhere") {
		t.Errorf("unmatched page: %d", rec.Code)
	}

	// Its marks can be changed by its owner only.
	if rec := call(t, mux, u, "PUT", "/api/me/books/"+upA+"/status", `{"status":"reading"}`); rec.Code != http.StatusOK {
		t.Errorf("owner's status: %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, mux, u, "PUT", "/api/me/books/"+upA+"/favorite", `{"favorite":true}`); rec.Code != http.StatusOK {
		t.Errorf("owner's favorite: %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, mux, other, "PUT", "/api/me/books/"+upA+"/status", `{"status":"reading"}`); rec.Code != http.StatusNotFound {
		t.Errorf("another user's status: %d", rec.Code)
	}
	if !knownToUser(u, upA) || knownToUser(other, upA) || !knownToUser(other, books[0]) {
		t.Error("knownToUser")
	}
}

// hide_placeholders hides global placeholders from Saved and Home but not the
// user's own; hide_user_placeholders does the reverse; both hide both.
func TestHideUserPlaceholders(t *testing.T) {
	db := catalogFixture(t)
	setupTestAppDB(t)
	t.Chdir(t.TempDir())
	origData := dataDir
	dataDir = t.TempDir()
	placeholdersChanged()
	t.Cleanup(func() { dataDir = origData; placeholdersChanged() })
	book := addTestBook(t, db, "In The Library", []string{"A"}, nil, "", "epub")
	if err := writeLibraryPages(); err != nil {
		t.Fatal(err)
	}
	u, err := createUser("reader", "a long enough password", false)
	if err != nil {
		t.Fatal(err)
	}
	gp := &placeholder{Meta: OPFMetadata{Title: "Coming Soon", Creators: []string{"B"}}}
	if err := savePlaceholder(gp, nil); err != nil {
		t.Fatal(err)
	}
	mustSaveUserPlaceholder(t, u.ID, upA, userPlaceholderMeta{Title: "Brought Along"})
	now := time.Now().Unix()
	setWanted(t, u.ID, book, 0, now)
	setWanted(t, u.ID, gp.UUID, 1, now)
	setWanted(t, u.ID, upA, 2, now)
	mux := userPlaceholderMux()

	home := func() []string {
		t.Helper()
		rec := httptest.NewRecorder()
		homeHandler(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/me/home", nil), u))
		var h homeAnswer
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &h) != nil {
			t.Fatalf("home: %d %s", rec.Code, rec.Body)
		}
		ids := []string{}
		for _, b := range h.Wanted {
			ids = append(ids, b.UUID)
		}
		if h.WantedCount != len(ids) {
			t.Errorf("home counts %d saved, shows %v", h.WantedCount, ids)
		}
		return ids
	}
	for _, c := range []struct {
		prefs string
		want  []string
	}{
		{`{"hide_placeholders":false,"hide_user_placeholders":false}`, []string{book, gp.UUID, upA}},
		{`{"hide_placeholders":true,"hide_user_placeholders":false}`, []string{book, upA}},
		{`{"hide_placeholders":false,"hide_user_placeholders":true}`, []string{book, gp.UUID}},
		{`{"hide_placeholders":true,"hide_user_placeholders":true}`, []string{book}},
	} {
		if rec := call(t, mux, u, "PUT", "/api/me/prefs", c.prefs); rec.Code != http.StatusNoContent {
			t.Fatalf("prefs: %d %s", rec.Code, rec.Body)
		}
		if got := myListUUIDs(t, mux, u, "/me/saved?api=1&page=1"); !slices.Equal(got, c.want) {
			t.Errorf("%s: saved %v, want %v", c.prefs, got, c.want)
		}
		// Discover's Up next: only what's in the library, whatever the prefs.
		if got := home(); !slices.Equal(got, []string{book}) {
			t.Errorf("%s: home %v, want only the library's book", c.prefs, got)
		}
	}
}

// The library gets a book with a user placeholder's ISBN: the user's data
// moves to it and the placeholder goes. Two of one user's placeholders
// with the same ISBN: neither is filled.
func TestUserPlaceholderAutoFill(t *testing.T) {
	u, _ := setupLibraryAndUser(t, 0)
	makeUsers(t, 50)
	mustSaveUserPlaceholder(t, u.ID, upA, userPlaceholderMeta{Title: "Old Title", ISBNs: []string{"9780306406157"}})
	userBookFixture(t, u.ID, upA, "a", 100)
	mustSaveUserPlaceholder(t, 50, upB, userPlaceholderMeta{Title: "One", ISBNs: []string{"9781861972712"}})
	mustSaveUserPlaceholder(t, 50, upC, userPlaceholderMeta{Title: "Two", ISBNs: []string{"9781861972712"}})

	add := func(title, isbnValue string) string {
		t.Helper()
		_, entries := newUpload(t)
		meta := &UploadedBookMeta{OPFMetadata: OPFMetadata{Title: title, Creators: []string{"Someone"},
			Identifiers: []opfIdentifier{{Scheme: "isbn", Value: isbnValue}}}}
		uuid, _, err := addBookToLibrary(meta, entries)
		if err != nil {
			t.Fatal(err)
		}
		return uuid
	}
	got := add("A New Edition", "0-306-40615-2") // the ISBN-10 of the same book
	if userPlaceholder(u.ID, upA) != nil {
		t.Error("the user placeholder is still there")
	}
	for table, n := range userBookCounts(t, u.ID, upA) {
		if n != 0 {
			t.Errorf("%s: %d rows left on the placeholder", table, n)
		}
	}
	for table, n := range userBookCounts(t, u.ID, got) {
		if n != 1 {
			t.Errorf("%s: %d rows on the book, want 1", table, n)
		}
	}
	var pos string
	if err := appDB.QueryRow(`SELECT position FROM reading_progress WHERE user_id = ? AND book_uuid = ?`, u.ID, got).Scan(&pos); err != nil || pos != "" {
		t.Errorf("position %q (%v): another file's place must go", pos, err)
	}
	ns, err := userNotifications(u.ID)
	if err != nil || len(ns) != 1 || ns[0].Kind != notifyUserPlaceholderFilled || ns[0].BookUUID != got || ns[0].Title != "A New Edition" {
		t.Errorf("notifications: %+v %v", ns, err)
	}

	add("Either", "1861972717")
	if userPlaceholder(50, upB) == nil || userPlaceholder(50, upC) == nil {
		t.Error("an ambiguous match was filled")
	}
}

// Filling by hand moves the user's rows; deleting removes them all.
func TestUserPlaceholderFillAndDelete(t *testing.T) {
	u, books := setupLibraryAndUser(t, 1)
	other, err := createUser("other", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	mustSaveUserPlaceholder(t, u.ID, upA, userPlaceholderMeta{Title: "Fill Me"})
	mustSaveUserPlaceholder(t, u.ID, upB, userPlaceholderMeta{Title: "Delete Me"})
	userBookFixture(t, u.ID, upA, "a", 100)
	userBookFixture(t, u.ID, upB, "b", 100)
	mux := userPlaceholderMux()
	fill := "/api/me/user-placeholders/" + upA + "/fill"

	if rec := call(t, mux, u, "GET", fill, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET fill: %d", rec.Code)
	}
	if rec := call(t, mux, other, "POST", fill, `{"book_uuid":"`+books[0]+`"}`); rec.Code != http.StatusNotFound {
		t.Errorf("someone else's fill: %d", rec.Code)
	}
	for _, bad := range []string{`{"book_uuid":"nope"}`, `{"book_uuid":"` + upB + `"}`, `{"book_uuid":"` + upA + `"}`, `[`} {
		if rec := call(t, mux, u, "POST", fill, bad); rec.Code != http.StatusBadRequest {
			t.Errorf("fill %s: %d", bad, rec.Code)
		}
	}
	if rec := call(t, mux, u, "POST", fill, `{"book_uuid":"`+books[0]+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("fill: %d %s", rec.Code, rec.Body)
	}
	for table, n := range userBookCounts(t, u.ID, books[0]) {
		if n != 1 {
			t.Errorf("%s: %d rows on the book, want 1", table, n)
		}
	}
	if userPlaceholder(u.ID, upA) != nil {
		t.Error("filled, yet still there")
	}

	del := "/api/me/user-placeholders/" + upB
	if rec := call(t, mux, other, "DELETE", del, ""); rec.Code != http.StatusNotFound {
		t.Errorf("someone else's delete: %d", rec.Code)
	}
	if rec := call(t, mux, u, "DELETE", del, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	for table, n := range userBookCounts(t, u.ID, upB) {
		if n != 0 {
			t.Errorf("%s: %d rows left", table, n)
		}
	}
	if rec := call(t, mux, u, "DELETE", del, ""); rec.Code != http.StatusNotFound {
		t.Errorf("delete again: %d", rec.Code)
	}
}

// Saved keeps the library's books first in the user's order and the books
// not in the library after them in theirs; a filled one goes back to its
// place, and a deleted one leaves the rest as they were.
func TestUserPlaceholderSavedOrder(t *testing.T) {
	u, b := setupLibraryAndUser(t, 4)
	origData := dataDir
	dataDir = t.TempDir()
	placeholdersChanged()
	t.Cleanup(func() { dataDir = origData; placeholdersChanged() })
	gp := &placeholder{Meta: OPFMetadata{Title: "Global One", Creators: []string{"G"}}}
	if err := savePlaceholder(gp, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{upA, upB, upC} {
		mustSaveUserPlaceholder(t, u.ID, id, userPlaceholderMeta{Title: "Brought " + id[:1]})
	}
	// As arranged: b0, A, global, b1, B, C, b2.
	for i, id := range []string{b[0], upA, gp.UUID, b[1], upB, upC, b[2]} {
		setWanted(t, u.ID, id, i, 100+int64(i))
	}
	mux := userPlaceholderMux()
	check := func(want ...string) {
		t.Helper()
		if got := myListUUIDs(t, mux, u, "/me/saved?api=1&page=1"); !slices.Equal(got, want) {
			t.Errorf("saved page:\n got %v\nwant %v", got, want)
		}
		if got, err := wantedInOrder(u); err != nil || !slices.Equal(got, want) {
			t.Errorf("wantedInOrder:\n got %v\nwant %v", got, want)
		}
	}
	check(b[0], b[1], b[2], upA, gp.UUID, upB, upC)

	// B is library book b3: back to its place, after b1.
	if err := fillUserPlaceholder(u.ID, upB, b[3], false); err != nil {
		t.Fatal(err)
	}
	check(b[0], b[1], b[3], b[2], upA, gp.UUID, upC)

	if err := deleteUserPlaceholder(u.ID, upA); err != nil {
		t.Fatal(err)
	}
	check(b[0], b[1], b[3], b[2], gp.UUID, upC)
}

// Many users' placeholders: the cache is per user.
func TestUserPlaceholdersPerUser(t *testing.T) {
	setupTestAppDB(t)
	makeUsers(t, 1, 2)
	for i := range 3 {
		mustSaveUserPlaceholder(t, 1, "dddddddd-0000-0000-0000-00000000000"+strconv.Itoa(i), userPlaceholderMeta{Title: "T" + strconv.Itoa(i)})
	}
	if again, err := saveUserPlaceholder(appDB, 1, "dddddddd-0000-0000-0000-000000000000", userPlaceholderMeta{Title: "Again"}, ""); err != nil || again {
		t.Errorf("saved twice: %v %v", again, err)
	}
	if n := len(userPlaceholders(1)); n != 3 {
		t.Errorf("user 1 has %d", n)
	}
	if n := len(userPlaceholders(2)); n != 0 {
		t.Errorf("user 2 has %d", n)
	}
}

// A filled placeholder's page sends the user to the book it became, as a
// replaced global placeholder's does, and on through a later merge.
func TestUserPlaceholderFilledRedirect(t *testing.T) {
	u, b := setupLibraryAndUser(t, 2)
	mux := userPlaceholderMux()
	mustSaveUserPlaceholder(t, u.ID, "11111111-2222-4333-8444-555555555555", userPlaceholderMeta{Title: "Filled"})
	if err := fillUserPlaceholder(u.ID, "11111111-2222-4333-8444-555555555555", b[0], false); err != nil {
		t.Fatal(err)
	}
	rec := call(t, mux, u, "GET", "/me/missing/11111111-2222-4333-8444-555555555555", "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/book/get/"+b[0] {
		t.Fatalf("filled: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	other, err := createUser("other", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	if rec := call(t, mux, other, "GET", "/me/missing/11111111-2222-4333-8444-555555555555", ""); rec.Code != http.StatusNotFound {
		t.Errorf("another user: %d", rec.Code)
	}
	// The book it became, merged since: the kept book.
	if _, err := appDB.Exec(`INSERT INTO book_redirects (old_uuid, new_uuid, created_at) VALUES ('66666666-7777-4888-8999-aaaaaaaaaaaa', ?, 1)`, b[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := appDB.Exec(`UPDATE user_placeholder_fills SET to_uuid = '66666666-7777-4888-8999-aaaaaaaaaaaa' WHERE uuid = '11111111-2222-4333-8444-555555555555'`); err != nil {
		t.Fatal(err)
	}
	if rec := call(t, mux, u, "GET", "/me/missing/11111111-2222-4333-8444-555555555555", ""); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/book/get/"+b[1] {
		t.Errorf("merged since: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}
