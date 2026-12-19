package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// calibreDesktop is another program with metadata.db open, as Calibre
// desktop would have it.
func calibreDesktop(t *testing.T) *sql.DB {
	t.Helper()
	other, err := sql.Open("sqlite3_calibre", calibreDSN(filepath.Join(baseDir, "metadata.db"), false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	return other
}

// calibreRenames renames a book as Calibre does: the title, and
// last_modified now.
func calibreRenames(t *testing.T, other *sql.DB, uuid, title string) {
	t.Helper()
	mustExec(t, other, `UPDATE books SET title = ?, last_modified = ? WHERE uuid = ?`, title, calibreDateTime(time.Now().Add(time.Second)), uuid)
}

func bookTitleIn(t *testing.T, db *sql.DB, uuid string) string {
	t.Helper()
	var title string
	if err := db.QueryRow(`SELECT title FROM books WHERE uuid = ?`, uuid).Scan(&title); err != nil {
		t.Fatal(err)
	}
	return title
}

// saveFromEditor posts the editor's save of uuid with modified, the
// last_modified the editor was opened with.
func saveFromEditor(t *testing.T, uuid, title, modified string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"title": title, "creators": "Ann", "modified": modified})
	r := httptest.NewRequest(http.MethodPost, "/metadata/"+uuid+"/apply", strings.NewReader(string(body)))
	r.SetPathValue("uuid", uuid)
	w := httptest.NewRecorder()
	applyMetadataHandler(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

// bookToken is the book's last_modified now, as the editor page would hand
// it to the browser: what a save must send back as "modified".
func bookToken(t testing.TB, uuid string) string {
	t.Helper()
	m, err := libraryBookModified(uuid)
	if err != nil || m == "" {
		t.Fatalf("last_modified of %s: %q, %v", uuid, m, err)
	}
	return m
}

// withToken adds the book's current "modified" token to a JSON object body.
func withToken(t testing.TB, uuid, body string) string {
	t.Helper()
	i := strings.Index(body, "{")
	if i < 0 {
		t.Fatalf("not a JSON object: %s", body)
	}
	tok, _ := json.Marshal(bookToken(t, uuid))
	return body[:i+1] + `"modified":` + string(tok) + `,` + body[i+1:]
}

func opened(t *testing.T, uuid string) string {
	t.Helper()
	m, err := libraryBookModified(uuid)
	if err != nil || m == "" {
		t.Fatalf("last_modified of %s: %q, %v", uuid, m, err)
	}
	return m
}

// Calibre changes book A while its editor is open: saving A is refused and
// writes nothing, while B, which Calibre didn't change, still saves.
func TestEditorSaveRefusedAfterCalibreChange(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	b := addOPFTestBook(t, db, "Beta", []string{"Ann"}, nil, nil)
	tokA, tokB := opened(t, a.uuid), opened(t, b.uuid)

	calibreRenames(t, calibreDesktop(t), a.uuid, "Alpha (Calibre)")

	// (a) Another book: saved.
	if w, _ := saveFromEditor(t, b.uuid, "Beta 2", tokB); w.Code != http.StatusOK {
		t.Fatalf("saving B: %d %s", w.Code, w.Body)
	}
	if got := bookTitleIn(t, db, b.uuid); got != "Beta 2" {
		t.Errorf("B's title %q", got)
	}

	// (b) The book Calibre changed: refused, nothing written.
	opf := readFile(t, filepath.Join(baseDir, a.path, "metadata.opf"))
	w, out := saveFromEditor(t, a.uuid, "Alpha (editor)", tokA)
	if w.Code != http.StatusConflict || out["changed_elsewhere"] != true {
		t.Fatalf("saving A: %d %s", w.Code, w.Body)
	}
	if got := bookTitleIn(t, db, a.uuid); got != "Alpha (Calibre)" {
		t.Errorf("A's title %q: Calibre's change was written over", got)
	}
	if got := readFile(t, filepath.Join(baseDir, a.path, "metadata.opf")); got != opf {
		t.Error("A's metadata.opf was written")
	}

	// Reloaded, the editor has A's new last_modified: saved.
	if w, _ := saveFromEditor(t, a.uuid, "Alpha (editor)", opened(t, a.uuid)); w.Code != http.StatusOK {
		t.Fatalf("saving A after a reload: %d %s", w.Code, w.Body)
	}
	if got := bookTitleIn(t, db, a.uuid); got != "Alpha (editor)" {
		t.Errorf("A's title %q", got)
	}
}

// A cover saved from the editor moves last_modified on from the editor's
// own: coverChanged says from what to what, so the editor can follow it.
func TestCoverChangedSaysWhatItMoved(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	tok := opened(t, a.uuid)
	time.Sleep(time.Millisecond) // a new stamp
	prev, now := coverChanged(a.uuid)
	if prev != tok || now != opened(t, a.uuid) || now == tok {
		t.Fatalf("coverChanged = %q, %q; opened with %q, now %q", prev, now, tok, opened(t, a.uuid))
	}
	if w, _ := saveFromEditor(t, a.uuid, "Alpha 2", tok); w.Code != http.StatusConflict {
		t.Errorf("saved against the last_modified before the cover: %d", w.Code)
	}
	if w, _ := saveFromEditor(t, a.uuid, "Alpha 2", now); w.Code != http.StatusOK {
		t.Errorf("saving against the cover's last_modified: %d %s", w.Code, w.Body)
	}
}

// A merge into a book Calibre changed since the merge editor was opened is
// refused before anything is moved.
func TestMergeRefusedAfterCalibreChange(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	b := addOPFTestBook(t, db, "Alpha (pdf)", []string{"Ann"}, nil, nil)
	addFormat(t, b, "Alpha (pdf)", "pdf", "PDF!")
	tok := opened(t, a.uuid)
	calibreRenames(t, calibreDesktop(t), a.uuid, "Alpha (Calibre)")

	req := &mergeRequest{
		ApplyMetadataRequest: ApplyMetadataRequest{Title: "Alpha", Creators: "Ann", Modified: tok},
		Keep:                 a.uuid,
		UUIDs:                []string{a.uuid, b.uuid},
	}
	if _, err := mergeBooks(req, "admin"); !errors.Is(err, errChangedElsewhere) {
		t.Fatalf("merge: %v", err)
	}
	if got := bookTitleIn(t, db, a.uuid); got != "Alpha (Calibre)" {
		t.Errorf("A's title %q", got)
	}
	if got := bookTitleIn(t, db, b.uuid); got != "Alpha (pdf)" {
		t.Errorf("B was merged away: %q", got)
	}

	req.Modified = opened(t, a.uuid)
	if _, err := mergeBooks(req, "admin"); err != nil {
		t.Fatalf("merge after a reload: %v", err)
	}
	if got := bookTitleIn(t, db, a.uuid); got != "Alpha" {
		t.Errorf("merged title %q", got)
	}
}

// The same book open in two of CalibreFast's own editors: the first save
// goes ahead; the second, opened before it, is refused with nothing written.
// No other program is involved, so the token is always checked.
func TestEditorSaveTwoWindows(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	win1, win2 := opened(t, a.uuid), opened(t, a.uuid)

	w, out := saveFromEditor(t, a.uuid, "Alpha (window 1)", win1)
	if w.Code != http.StatusOK {
		t.Fatalf("window 1: %d %s", w.Code, w.Body)
	}
	opfPath := filepath.Join(baseDir, a.path, "metadata.opf")
	opf := readFile(t, opfPath)

	w, out2 := saveFromEditor(t, a.uuid, "Alpha (window 2)", win2)
	if w.Code != http.StatusConflict || out2["changed_elsewhere"] != true {
		t.Fatalf("window 2: %d %s", w.Code, w.Body)
	}
	if msg, _ := out2["error"].(string); !strings.Contains(msg, "another window") {
		t.Errorf("message %q", msg)
	}
	if got := bookTitleIn(t, db, a.uuid); got != "Alpha (window 1)" {
		t.Errorf("title %q: window 1's save was written over", got)
	}
	if got := readFile(t, opfPath); got != opf {
		t.Error("metadata.opf was written by the refused save")
	}

	// Window 1 saves again, against what its own save answered: saved.
	next, _ := out["modified"].(string)
	if next == "" || next != opened(t, a.uuid) {
		t.Fatalf("the save answered modified %q; the book has %q", next, opened(t, a.uuid))
	}
	if w, _ := saveFromEditor(t, a.uuid, "Alpha (window 1, again)", next); w.Code != http.StatusOK {
		t.Fatalf("window 1's second save: %d %s", w.Code, w.Body)
	}
	// But not against the token it was opened with, which its first save
	// moved on (the editor takes the new one).
	if w, _ := saveFromEditor(t, a.uuid, "Alpha (stale)", win1); w.Code != http.StatusConflict {
		t.Errorf("saved against a token two saves old: %d", w.Code)
	}
	// A save without a token is refused too, and writes nothing.
	titleBefore, opfBefore := bookTitleIn(t, db, a.uuid), readFile(t, opfPath)
	if w, out := saveFromEditor(t, a.uuid, "Alpha (no token)", ""); w.Code != http.StatusConflict || out["changed_elsewhere"] != true {
		t.Errorf("save without a token: %d %s", w.Code, w.Body)
	}
	if bookTitleIn(t, db, a.uuid) != titleBefore || readFile(t, opfPath) != opfBefore {
		t.Error("a save without a token wrote something")
	}
}

// The editor's own cover change between opening and saving doesn't stop
// the save: the cover's answer moves the editor's token on (followModified,
// web/cover-sources.ts), which the save is then made against.
func TestEditorOwnCoverThenSave(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	tok := opened(t, a.uuid)
	time.Sleep(time.Millisecond) // a new stamp
	prev, now := coverChanged(a.uuid)
	if prev != tok {
		t.Fatalf("cover moved last_modified from %q, the editor had %q", prev, tok)
	}
	// What followModified does.
	if prev == tok {
		tok = now
	}
	if w, _ := saveFromEditor(t, a.uuid, "Alpha 2", tok); w.Code != http.StatusOK {
		t.Fatalf("save after the editor's own cover: %d %s", w.Code, w.Body)
	}
	if got := bookTitleIn(t, db, a.uuid); got != "Alpha 2" {
		t.Errorf("title %q", got)
	}
}

// calibreDirties changes book uuid in metadata.db as Calibre does, through
// its own connection, without rewriting metadata.opf: the book is listed
// in metadata_dirtied until Calibre gets to it.
func calibreDirties(t *testing.T, other *sql.DB, uuid string) {
	t.Helper()
	mustExec(t, other, `CREATE TABLE IF NOT EXISTS metadata_dirtied(id INTEGER PRIMARY KEY, book INTEGER NOT NULL, UNIQUE(book))`)
	var id int64
	if err := other.QueryRow(`SELECT id FROM books WHERE uuid = ?`, uuid).Scan(&id); err != nil {
		t.Fatal(err)
	}
	mustExec(t, other, `UPDATE books SET title = 'Alpha (Calibre)', pubdate = '1999-05-06 00:00:00+00:00', last_modified = ? WHERE id = ?`,
		calibreDateTime(time.Now().Add(time.Second)), id)
	mustExec(t, other, `UPDATE comments SET text = '<p>Calibre''s blurb</p>' WHERE book = ?`, id)
	// Authors: "Ashton, Hugh" as Calibre stores it, then Ann.
	mustExec(t, other, `DELETE FROM books_authors_link WHERE book = ?`, id)
	mustExec(t, other, `INSERT INTO authors (name, sort) VALUES ('Ashton| Hugh', 'Ashton, Hugh')`)
	mustExec(t, other, `INSERT INTO books_authors_link (book, author) SELECT ?, id FROM authors WHERE name = 'Ashton| Hugh'`, id)
	mustExec(t, other, `INSERT INTO books_authors_link (book, author) SELECT ?, id FROM authors WHERE name = 'Ann'`, id)
	mustExec(t, other, `DELETE FROM books_tags_link WHERE book = ?`, id)
	mustExec(t, other, `INSERT INTO tags (name) VALUES ('Calibre tag')`)
	mustExec(t, other, `INSERT INTO books_tags_link (book, tag) SELECT ?, id FROM tags WHERE name = 'Calibre tag'`, id)
	mustExec(t, other, `INSERT INTO identifiers (book, type, val) VALUES (?, 'isbn', '9780306406157')`, id)
	mustExec(t, other, `INSERT INTO metadata_dirtied (book) VALUES (?)`, id)
}

// Calibre changed a book in metadata.db and hasn't rewritten its
// metadata.opf yet: the editor starts from metadata.db's values, not the
// OPF's older ones, so saving the form as it opened keeps Calibre's change.
func TestEditorStartsFromMetadataDBWhenOPFStale(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, []string{"OPF tag"}, []string{"eng"})
	b := addOPFTestBook(t, db, "Beta", []string{"Bob"}, nil, nil)
	other := calibreDesktop(t)
	calibreDirties(t, other, a.uuid)
	opfPath := filepath.Join(baseDir, a.path, "metadata.opf")
	opfBefore := readFile(t, opfPath)
	if !strings.Contains(opfBefore, "<dc:title>Alpha</dc:title>") {
		t.Fatalf("the OPF should still be the old one:\n%s", opfBefore)
	}

	// The editor's "current" values (GET /metadata/{uuid}).
	r := httptest.NewRequest(http.MethodGet, "/metadata/"+a.uuid, nil)
	r.SetPathValue("uuid", a.uuid)
	w := httptest.NewRecorder()
	GetOptionsForBook(w, r)
	var sources []UploadedBookMeta
	if err := json.Unmarshal(w.Body.Bytes(), &sources); err != nil || len(sources) == 0 || sources[0].Format != "current" {
		t.Fatalf("sources: %v %s", err, w.Body)
	}
	cur := sources[0]
	if cur.Title != "Alpha (Calibre)" {
		t.Errorf("title %q, want metadata.db's", cur.Title)
	}
	if strings.Join(cur.Creators, " & ") != "Ashton, Hugh & Ann" {
		t.Errorf("authors %q, want metadata.db's, with the comma", cur.Creators)
	}
	if strings.Join(cur.Subjects, ",") != "Calibre tag" {
		t.Errorf("tags %q", cur.Subjects)
	}
	if cur.Description != "<p>Calibre's blurb</p>" {
		t.Errorf("description %q", cur.Description)
	}
	if !strings.HasPrefix(cur.Date, "1999-05-06") {
		t.Errorf("date %q", cur.Date)
	}
	if len(cur.Identifiers) != 1 || cur.Identifiers[0].Scheme != "isbn" || cur.Identifiers[0].Value != "9780306406157" {
		t.Errorf("identifiers %+v", cur.Identifiers)
	}
	if cur.Publisher != "Pub Alpha" || strings.Join(cur.Languages, ",") != "eng" {
		t.Errorf("publisher %q, languages %q: unchanged fields should still be there", cur.Publisher, cur.Languages)
	}

	// The editor page's own values, and what the bulk editor and the edit
	// log start from.
	m, err := bookEditMetadata(a.uuid)
	if err != nil || m.Title != "Alpha (Calibre)" || len(m.Creators) != 2 {
		t.Fatalf("bookEditMetadata: %+v %v", m, err)
	}
	// A book Calibre hasn't touched still comes from its OPF.
	if mb, err := bookEditMetadata(b.uuid); err != nil || mb.Title != "Beta" || mb.Description != "About Beta" {
		t.Errorf("Beta: %+v %v", mb, err)
	}

	// The form saved as it opened (the token read after Calibre's change):
	// Calibre's change is kept, and the OPF catches up.
	tok := opened(t, a.uuid)
	body, _ := json.Marshal(map[string]any{
		"title": cur.Title, "creators": strings.Join(cur.Creators, " & "), "description": cur.Description,
		"publisher": cur.Publisher, "subjects": strings.Join(cur.Subjects, ", "), "date": cur.Date,
		"languages": strings.Join(cur.Languages, ", "), "identifiers": "isbn:9780306406157", "modified": tok,
	})
	r = httptest.NewRequest(http.MethodPost, "/metadata/"+a.uuid+"/apply", strings.NewReader(string(body)))
	r.SetPathValue("uuid", a.uuid)
	w = httptest.NewRecorder()
	applyMetadataHandler(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	got := readWant(t, db, a.uuid)
	if got.title != "Alpha (Calibre)" || got.authors != "Ashton, Hugh & Ann" || strings.Join(got.tags, ",") != "Calibre tag" {
		t.Errorf("after the save: %+v", got)
	}
	if after := readFile(t, opfPath); !strings.Contains(after, "Alpha (Calibre)") {
		t.Errorf("metadata.opf not brought up to date:\n%s", after)
	}
	// Left for Calibre, which clears its own rows.
	if n := count(t, db, `SELECT COUNT(*) FROM metadata_dirtied`); n != 1 {
		t.Errorf("metadata_dirtied has %d rows", n)
	}
}

// A bulk edit of a book whose OPF Calibre hasn't rewritten yet changes the
// one field, starting from metadata.db's values: Calibre's other changes stay.
func TestBulkEditKeepsCalibreChangeWhenOPFStale(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, []string{"OPF tag"}, []string{"eng"})
	calibreDirties(t, calibreDesktop(t), a.uuid)

	res := bulkEditBooks([]string{a.uuid}, &bulkEdit{AddTags: []string{"Bulk"}})
	if res.Changed != 1 || len(res.Failed) != 0 {
		t.Fatalf("result %+v", res)
	}
	got := readWant(t, db, a.uuid)
	if got.title != "Alpha (Calibre)" || got.authors != "Ashton, Hugh & Ann" {
		t.Errorf("Calibre's change was written over: %+v", got)
	}
	if strings.Join(got.tags, ",") != "Calibre tag,Bulk" {
		t.Errorf("tags %q", got.tags)
	}
	var isbn int
	if err := db.QueryRow(`SELECT COUNT(*) FROM identifiers i JOIN books b ON b.id = i.book WHERE b.uuid = ? AND i.type = 'isbn'`, a.uuid).Scan(&isbn); err != nil || isbn != 1 {
		t.Errorf("Calibre's ISBN: %d %v", isbn, err)
	}
}

// What the check adds to opening the editor (and to each save's snapshots):
// the metadata_dirtied lookup.
func BenchmarkOPFStaleCheck(b *testing.B) {
	db, dir := setupTestDB(b)
	b.Cleanup(func() { db.Close() })
	origDB, origBase := calibreDB, baseDir
	calibreDB, baseDir = db, dir
	b.Cleanup(func() { calibreDB, baseDir = origDB, origBase })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE metadata_dirtied(id INTEGER PRIMARY KEY, book INTEGER NOT NULL, UNIQUE(book))`); err != nil {
		b.Fatal(err)
	}
	_, uuid, _, err := insertBookIntoCalibreDB(db, &UploadedBookMeta{OPFMetadata: OPFMetadata{Title: "Bench", Creators: []string{"Ann"}}}, nil)
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, stale, err := opfStaleBookID(uuid); err != nil || stale {
			b.Fatal(stale, err)
		}
	}
}

// A merge without the kept book's token is refused before any file moves.
func TestMergeWithoutTokenRefused(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	b := addOPFTestBook(t, db, "Beta", []string{"Bob"}, nil, nil)
	aEPUB := filepath.Join(baseDir, a.path, "Alpha.epub")
	bEPUB := filepath.Join(baseDir, b.path, "Beta.epub")
	aBefore, bBefore := readFile(t, aEPUB), readFile(t, bEPUB)

	_, err := mergeBooks(&mergeRequest{
		ApplyMetadataRequest: ApplyMetadataRequest{Title: "Merged", Creators: "Ann"},
		Keep:                 a.uuid,
		UUIDs:                []string{a.uuid, b.uuid},
		Formats:              map[string]string{"epub": b.uuid},
	}, "admin")
	if !errors.Is(err, errNoToken) {
		t.Fatalf("merge without a token: %v", err)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM books`); n != 2 {
		t.Errorf("%d books left, want 2", n)
	}
	if readFile(t, aEPUB) != aBefore || readFile(t, bEPUB) != bBefore {
		t.Error("a file moved")
	}
	if got := bookTitleIn(t, db, a.uuid); got != "Alpha" {
		t.Errorf("title %q", got)
	}
}

// A save without the book's token is refused: 409, changed_elsewhere, and
// neither metadata.db nor metadata.opf is written.
func TestApplyMetadataWithoutTokenRefused(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	opfPath := filepath.Join(baseDir, a.path, "metadata.opf")
	opfBefore := readFile(t, opfPath)
	tokBefore := bookToken(t, a.uuid)

	w, out := saveFromEditor(t, a.uuid, "Alpha (no token)", "")
	if w.Code != http.StatusConflict || out["changed_elsewhere"] != true {
		t.Fatalf("tokenless save: %d %s", w.Code, w.Body)
	}
	if got := bookTitleIn(t, db, a.uuid); got != "Alpha" {
		t.Errorf("title %q", got)
	}
	if readFile(t, opfPath) != opfBefore {
		t.Error("metadata.opf was written")
	}
	if bookToken(t, a.uuid) != tokBefore {
		t.Error("last_modified moved")
	}
}
