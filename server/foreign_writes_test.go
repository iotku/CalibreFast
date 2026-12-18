package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// withOtherWriters follows other programs' writes to the test library from
// now, as main does at startup, and puts the state back after.
func withOtherWriters(t *testing.T, db *sql.DB) {
	t.Helper()
	db.SetMaxOpenConns(1) // as calibreDB is: data_version is per connection
	base, known, seen := otherWriters.baseline.Load(), otherWriters.known.Load(), otherWriters.seen.Load()
	t.Cleanup(func() {
		otherWriters.baseline.Store(base)
		otherWriters.known.Store(known)
		otherWriters.seen.Store(seen)
	})
	if err := watchOtherWriters(); err != nil {
		t.Fatal(err)
	}
}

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

func opened(t *testing.T, uuid string) string {
	t.Helper()
	m, err := libraryBookModified(uuid)
	if err != nil || m == "" {
		t.Fatalf("last_modified of %s: %q, %v", uuid, m, err)
	}
	return m
}

// While nothing else writes to metadata.db, a save goes ahead as it always
// has, whatever last_modified the editor sends: the check is never made.
func TestEditorSaveWithoutOtherWriters(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	withOtherWriters(t, db)

	tok := opened(t, a.uuid)
	if w, _ := saveFromEditor(t, a.uuid, "Alpha 2", tok); w.Code != http.StatusOK {
		t.Fatalf("first save: %d %s", w.Code, w.Body)
	}
	// Saved again from the same editor, its last_modified now CalibreFast's
	// own older one: unchanged behaviour, saved.
	if w, _ := saveFromEditor(t, a.uuid, "Alpha 3", tok); w.Code != http.StatusOK {
		t.Fatalf("second save: %d %s", w.Code, w.Body)
	}
	if got := bookTitleIn(t, db, a.uuid); got != "Alpha 3" {
		t.Errorf("title %q", got)
	}
	if otherWriters.seen.Load() {
		t.Error("CalibreFast's own writes were taken for another program's")
	}
}

// Calibre changes book A while its editor is open: saving A is refused and
// writes nothing, while B, which Calibre didn't change, still saves; and A
// is still refused after that, though data_version hasn't moved since.
func TestEditorSaveRefusedAfterCalibreChange(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	b := addOPFTestBook(t, db, "Beta", []string{"Ann"}, nil, nil)
	withOtherWriters(t, db)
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
	if !otherWriters.seen.Load() {
		t.Error("Calibre's write wasn't noticed")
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
	withOtherWriters(t, db)
	calibreRenames(t, calibreDesktop(t), a.uuid, "Alpha (Calibre)") // checks on from here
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
	withOtherWriters(t, db)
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

// The cost a save pays while nothing else writes: one PRAGMA data_version
// in the transaction it writes in.
func BenchmarkOtherWriterSeen(b *testing.B) {
	db, dir := setupTestDB(b)
	b.Cleanup(func() { db.Close() })
	origDB, origBase := calibreDB, baseDir
	calibreDB, baseDir = db, dir
	b.Cleanup(func() { calibreDB, baseDir = origDB, origBase })
	db.SetMaxOpenConns(1)
	base, known, seen := otherWriters.baseline.Load(), otherWriters.known.Load(), otherWriters.seen.Load()
	b.Cleanup(func() {
		otherWriters.baseline.Store(base)
		otherWriters.known.Store(known)
		otherWriters.seen.Store(seen)
	})
	if err := watchOtherWriters(); err != nil {
		b.Fatal(err)
	}
	// A save's transaction reads the book before writing it (here, a read
	// by id stands for that); with and without the pragma first, the
	// difference is what the check adds to a save.
	read := func(tx *sql.Tx) {
		var n int
		_ = tx.QueryRow(`SELECT count(*) FROM books WHERE id = 1`).Scan(&n)
	}
	b.Run("save-read", func(b *testing.B) {
		for b.Loop() {
			tx, err := db.Begin()
			if err != nil {
				b.Fatal(err)
			}
			read(tx)
			tx.Rollback()
		}
	})
	b.Run("save-read+check", func(b *testing.B) {
		for b.Loop() {
			tx, err := db.Begin()
			if err != nil {
				b.Fatal(err)
			}
			if otherWriterSeen(tx) {
				b.Fatal("seen")
			}
			read(tx)
			tx.Rollback()
		}
	})
	// A whole save of a book (metadata.db and metadata.opf), without a
	// token and with one: for scale.
	_, uuid, path, err := insertBookIntoCalibreDB(db, &UploadedBookMeta{OPFMetadata: OPFMetadata{Title: "Bench", Creators: []string{"Ann"}}}, nil)
	if err != nil {
		b.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(dir, path), 0o755)
	for _, c := range []struct{ name, opened string }{{"save", ""}, {"save-with-token", "2000-01-01 00:00:00+00:00"}} {
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				m := OPFMetadata{Title: "Bench", Creators: []string{"Ann"}}
				if _, _, err := updateBookChecked(db, dir, uuid, &m, "", c.opened); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
