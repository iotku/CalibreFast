package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// /me/not-interested lists the user's own hidden books, last first, and one
// can be taken back even once it has left the library.
func TestNotInterestedPage(t *testing.T) {
	db := catalogFixture(t)
	setupTestAppDB(t)
	t.Chdir(t.TempDir())
	a := addTestBook(t, db, `Dune <img src=x onerror="1">`, []string{"Herbert, Frank"}, nil, "", "epub")
	b := addTestBook(t, db, "Emma", []string{"Jane Austen"}, nil, "", "epub")
	other := addTestBook(t, db, "Persuasion", []string{"Jane Austen"}, nil, "", "epub")
	if err := writeLibraryPages(); err != nil {
		t.Fatal(err)
	}
	u, _ := createUser("reader", "a long enough password", false)
	v, _ := createUser("someone", "a long enough password", false)
	for i, row := range []struct {
		user int64
		uuid string
	}{{u.ID, a}, {u.ID, b}, {u.ID, "gone-from-the-library"}, {v.ID, other}} {
		mustExec(t, appDB, `INSERT INTO not_interested (user_id, book_uuid, created_at) VALUES (?, ?, ?)`, row.user, row.uuid, 1000+i)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /me/{list}", requireUser(meListHandler))
	mux.HandleFunc("GET /me/not-interested", requireUser(notInterestedPage))
	mux.HandleFunc("PUT /api/me/books/{uuid}/not-interested", requireUser(setNotInterestedHandler))
	page := func() string {
		t.Helper()
		rec := call(t, mux, u, "GET", "/me/not-interested", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("page: %d %s", rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	put := func(uuid, on string) int {
		t.Helper()
		return call(t, mux, u, "PUT", "/api/me/books/"+uuid+"/not-interested", `{"not_interested":`+on+`}`).Code
	}

	html := page()
	if at, bt := strings.Index(html, `data-uuid="`+a), strings.Index(html, `data-uuid="`+b); at < 0 || bt < 0 || bt > at {
		t.Errorf("want both books, Emma (hidden last) first: %d, %d", at, bt)
	}
	if strings.Contains(html, other) || strings.Contains(html, "gone-from-the-library") {
		t.Error("someone else's book, or one not in the library, is listed")
	}
	if strings.Contains(html, "<img src=x") || !strings.Contains(html, "Herbert, Frank") {
		t.Error("the title isn't escaped, or the author's comma is lost")
	}

	if c := put(b, "false"); c != http.StatusOK {
		t.Fatalf("undo: %d", c)
	}
	if html = page(); strings.Contains(html, b) || !strings.Contains(html, a) {
		t.Error("undo took back the wrong book")
	}
	if c := put("gone-from-the-library", "false"); c != http.StatusOK {
		t.Errorf("undo for a book that's gone: %d", c)
	}
	if c := put("gone-from-the-library", "true"); c != http.StatusNotFound {
		t.Errorf("hiding a book that isn't there: %d", c)
	}
	if c := put(a, "false"); c != http.StatusOK || !strings.Contains(page(), "Nothing here") {
		t.Errorf("undo of the last: %d, and the page doesn't say it's empty", c)
	}
}

func TestRecommendedState(t *testing.T) {
	db := catalogFixture(t)
	setupTestAppDB(t)
	t.Chdir(t.TempDir())
	var b []string
	for i := range 30 {
		b = append(b, addTestBook(t, db, "Book "+strconv.Itoa(i), []string{"A"}, []string{"Space"}, "", "epub"))
		// Other books, so Space is a tag that says something.
		addTestBook(t, db, "Other "+strconv.Itoa(i), []string{"B"}, []string{"Other"}, "", "epub")
	}
	if err := writeLibraryPages(); err != nil {
		t.Fatal(err)
	}
	u, err := createUser("reader", "a long enough password", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appDB.Exec(`INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at) VALUES (?, ?, 'wanted', 'manual', 1)`, u.ID, b[0]); err != nil {
		t.Fatal(err)
	}
	ids := func(recs []recBook) string {
		var s []string
		for _, r := range recs {
			s = append(s, r.Book.UUID)
		}
		return strings.Join(s, ",")
	}
	home := func() []recBook {
		t.Helper()
		rec := httptest.NewRecorder()
		homeHandler(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/me/home", nil), u))
		var h homeAnswer
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &h) != nil {
			t.Fatalf("home: %d %s", rec.Code, rec.Body)
		}
		return h.Recommended
	}
	next := func() []recBook {
		t.Helper()
		rec := httptest.NewRecorder()
		recNextHandler(rec, asUser(httptest.NewRequest(http.MethodPost, "/api/me/recommended/next", nil), u))
		var a recNextAnswer
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &a) != nil {
			t.Fatalf("next: %d %s", rec.Code, rec.Body)
		}
		return a.Recommended
	}

	// The same row on every load.
	first := home()
	if len(first) != recRowMax {
		t.Fatalf("first page: %d books", len(first))
	}
	if again := home(); ids(again) != ids(first) {
		t.Fatalf("the row changed between loads:\n%s\n%s", ids(first), ids(again))
	}

	// Not interested: gone, for good.
	gone := first[3].Book.UUID
	rec := httptest.NewRecorder()
	req := asUser(httptest.NewRequest(http.MethodPut, "/", strings.NewReader(`{"not_interested":true}`)), u)
	req.SetPathValue("uuid", gone)
	setNotInterestedHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("not interested: %d %s", rec.Code, rec.Body)
	}
	after := home()
	if strings.Contains(ids(after), gone) {
		t.Fatal("a book the user isn't interested in was recommended")
	}
	// Only that one changed: the next book of the list took its place.
	for i := range first {
		if (i == 3) == (after[i].Book.UUID == first[i].Book.UUID) {
			t.Fatalf("slot %d: %s, was %s", i, after[i].Book.UUID, first[i].Book.UUID)
		}
	}
	if strings.Contains(ids(first), after[3].Book.UUID) {
		t.Fatal("the replacement was already in the row")
	}

	// Want to read one: the same, though it's now a seed the list ranks by.
	wanted := after[7].Book.UUID
	if _, err := appDB.Exec(`INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at) VALUES (?, ?, 'wanted', 'manual', 2)`, u.ID, wanted); err != nil {
		t.Fatal(err)
	}
	marked := home()
	for i := range after {
		if (i == 7) == (marked[i].Book.UUID == after[i].Book.UUID) {
			t.Fatalf("after want, slot %d: %s, was %s", i, marked[i].Book.UUID, after[i].Book.UUID)
		}
	}
	after = marked

	// 27 Space books left (30, less two wanted and the hidden one), and a
	// few wildcards: Refresh shows those not on screen first, then (a short
	// list) those that were.
	second := next()
	if len(second) != recRowMax {
		t.Fatalf("second page: %d books", len(second))
	}
	fresh := 0
	for i, r := range second {
		was := strings.Contains(ids(after), r.Book.UUID)
		if !was {
			fresh++
		}
		if (was && fresh < 27-recRowMax) || (!was && fresh != i+1) || r.Book.UUID == gone || r.Book.UUID == wanted {
			t.Fatalf("second page, %d: %s", i, r.Book.UUID)
		}
	}
	if ids(home()) != ids(second) {
		t.Fatal("the page asked for isn't the one loaded next")
	}
	if wrapped := next(); len(wrapped) != recRowMax || strings.Contains(ids(wrapped), gone) {
		t.Fatalf("wrapped: %d books", len(wrapped))
	}
	var page int
	if err := appDB.QueryRow(`SELECT page FROM rec_state WHERE user_id = ?`, u.ID).Scan(&page); err != nil || page != 0 {
		t.Fatalf("page after wrapping: %d %v", page, err)
	}
}
