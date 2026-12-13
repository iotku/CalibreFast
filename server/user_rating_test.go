package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/iotku/CalibreFast/pkg/hardcover"
)

// A reader's own rating: set, cleared, refused out of range, kept per user,
// and never written to metadata.db (Calibre's rating stays as it was).
func TestUserRatingAPI(t *testing.T) {
	u, books := setupLibraryAndUser(t, 1)
	b := books[0]
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/me/books/{uuid}/rating", requireUser(setRatingHandler))
	mux.HandleFunc("GET /api/me/books/{uuid}", requireUser(bookStateHandler))
	do := func(method, path, body string, who *User) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if who != nil {
			req = asUser(req, who)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	put := func(body string, who *User) map[string]any {
		t.Helper()
		rec := do("PUT", "/api/me/books/"+b+"/rating", body, who)
		if rec.Code != 200 {
			t.Fatalf("PUT %s: %d %s", body, rec.Code, rec.Body)
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	tx, err := calibreDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	_ = tx.QueryRow(`SELECT id FROM books WHERE uuid = ?`, b).Scan(&id)
	if err := setBookRating(tx, id, 4); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	if rec := do("PUT", "/api/me/books/"+b+"/rating", `{"rating":8}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", rec.Code)
	}
	if rec := do("GET", "/api/me/books/"+b+"/rating", "", u); rec.Code == 200 {
		t.Fatal("GET must not set a rating")
	}
	if rec := do("PUT", "/api/me/books/not-a-book/rating", `{"rating":8}`, u); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown book: %d", rec.Code)
	}
	for _, bad := range []string{`{"rating":11}`, `{"rating":-1}`, `{}`, `{"rating":"8"}`, `nope`} {
		if rec := do("PUT", "/api/me/books/"+b+"/rating", bad, u); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
	if got := put(`{"rating":9}`, u); got["rating"] != 9.0 || got["applied"] != true || userRating(u.ID, b) != 9 {
		t.Fatalf("set: %v", got)
	}
	var st bookState
	_ = json.Unmarshal(do("GET", "/api/me/books/"+b, "", u).Body.Bytes(), &st)
	if st.Rating != 9 {
		t.Errorf("state: %+v", st)
	}
	other, _ := createUser("other", "longenough-pw", false)
	if userRating(other.ID, b) != 0 {
		t.Fatal("a rating leaked to another user")
	}
	put(`{"rating":3}`, other)
	if userRating(u.ID, b) != 9 {
		t.Fatal("another user's rating changed this one's")
	}
	if libraryRating(b) != 4 {
		t.Fatalf("Calibre's rating changed: %d", libraryRating(b))
	}

	// Offline: an older change loses to a later one; a newer one wins.
	put(`{"rating":6}`, u)
	if got := put(`{"rating":2,"age_ms":3600000}`, u); got["applied"] != false || got["rating"] != 6.0 {
		t.Fatalf("an older offline rating undid a later one: %v", got)
	}
	time.Sleep(30 * time.Millisecond)
	if got := put(`{"rating":0,"age_ms":10}`, u); got["applied"] != true || got["rating"] != 0.0 || userRating(u.ID, b) != 0 {
		t.Fatalf("clear: %v", got)
	}
	if libraryRating(b) != 4 {
		t.Fatal("clearing touched Calibre's rating")
	}
}

// A merge keeps the newer of two ratings on the kept book.
func TestUserRatingMerge(t *testing.T) {
	u, books := setupLibraryAndUser(t, 2)
	mustExecApp(t, `INSERT INTO user_ratings (user_id, book_uuid, rating, updated_at) VALUES (?, '`+books[0]+`', 4, 100)`, u.ID)
	mustExecApp(t, `INSERT INTO user_ratings (user_id, book_uuid, rating, updated_at) VALUES (?, '`+books[1]+`', 10, 200)`, u.ID)
	if _, err := mergeReaderData(books[0], []string{books[1]}, nil); err != nil {
		t.Fatal(err)
	}
	if r := userRating(u.ID, books[0]); r != 10 {
		t.Fatalf("kept book's rating: %d, want the newer 10", r)
	}
}

// Sent to Hardcover with a shared book's status: on adding the entry, on a
// change, not again when unchanged; cleared there only if it was ours.
func TestHardcoverSyncRating(t *testing.T) {
	u, books, f := setupHardcoverSync(t)
	linkHardcover(t, u)
	b := books[0]
	rating := func() *float64 {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.books[50] == nil {
			return nil
		}
		return f.books[50].rating
	}

	// Not shared: nothing goes.
	if _, err := setUserRating(u.ID, b, 7, nowMilli()); err != nil {
		t.Fatal(err)
	}
	step(t)
	if f.books[50] != nil {
		t.Fatal("a rating of an unshared book was sent")
	}
	// Shared, no status: still nothing (a rating goes with a status).
	if err := hcSync.SetBookShared(u.ID, b, true); err != nil {
		t.Fatal(err)
	}
	step(t)
	if f.books[50] != nil {
		t.Fatal("a book with no status was added for its rating")
	}
	// A status: added with the rating.
	if err := setStatus(u.ID, b, "finished", "manual"); err != nil {
		t.Fatal(err)
	}
	step(t)
	if r := rating(); r == nil || *r != 3.5 {
		t.Fatalf("on adding: rating %v (last insert %v)", r, f.lastObj["InsertUserBook"])
	}
	// Changed: sent.
	if _, err := setUserRating(u.ID, b, 10, nowMilli()); err != nil {
		t.Fatal(err)
	}
	step(t)
	if r := rating(); r == nil || *r != 5 {
		t.Fatalf("changed: %v", r)
	}
	// Unchanged: no change to the entry.
	ops := len(f.ops)
	hcSync.Touch(u.ID, b, 0)
	step(t)
	for _, op := range f.opsSince(ops) {
		if op == "UpdateUserBook" || op == "InsertUserBook" {
			t.Fatalf("an unchanged rating was sent again: %v", f.opsSince(ops))
		}
	}
	// Cleared here: cleared there, as it was ours.
	if _, err := setUserRating(u.ID, b, 0, nowMilli()); err != nil {
		t.Fatal(err)
	}
	step(t)
	if r := rating(); r != nil {
		t.Fatalf("cleared here, still %v there", *r)
	}
	// One given on Hardcover itself stays when nothing is rated here.
	f.mu.Lock()
	theirs := 2.0
	f.books[50].rating = &theirs
	f.mu.Unlock()
	if err := setStatus(u.ID, b, "reading", "manual"); err != nil {
		t.Fatal(err)
	}
	step(t)
	if r := rating(); r == nil || *r != 2 || f.books[50].status != hardcover.StatusReading {
		t.Fatalf("Hardcover's own rating was touched: %v", r)
	}
}
