package main

import (
	"os"
	"path/filepath"
	"testing"
)

func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root can write anywhere")
	}
}

// A save whose metadata.opf can't be written is kept in metadata.db, and the
// editor starts from there, so the next save doesn't bring the old values back.
func TestSaveSurvivesUnwritableOPF(t *testing.T) {
	skipAsRoot(t)
	db := setupRecycleLibrary(t)
	mustExec(t, db, `CREATE TABLE IF NOT EXISTS metadata_dirtied(id INTEGER PRIMARY KEY, book INTEGER NOT NULL, UNIQUE(book))`)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	dir := filepath.Join(baseDir, a.path)
	path := filepath.Join(dir, "metadata.opf")
	_ = os.Chmod(path, 0o444)
	_ = os.Chmod(dir, 0o555)
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	for range 2 { // twice: listing it again is no error
		if _, _, err := updateBookIfUnchanged(db, baseDir, a.uuid, &OPFMetadata{Title: "New", Creators: []string{"Ann"}}, ""); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := loadEditorOPF(a.uuid, dir)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Metadata.Title != "New" {
		t.Errorf("the editor starts from %q, want the saved title", doc.Metadata.Title)
	}
}

// When a removal fails half-way, books already moved go back, also into the
// empty folder that stays behind when the author's folder can't be written.
func TestFailedRemovalPutsFilesBack(t *testing.T) {
	skipAsRoot(t)
	db := setupRecycleLibrary(t)
	a := addRecycleTestBook(t, db, "Alpha", []string{"Ann"}, nil)
	b := addRecycleTestBook(t, db, "Beta", []string{"Bob"}, nil)
	dirA, dirB := filepath.Join(baseDir, a.path), filepath.Join(baseDir, b.path)
	list := func(dir string) int { e, _ := os.ReadDir(dir); return len(e) }
	nA, nB := list(dirA), list(dirB)
	if nA == 0 || nB == 0 {
		t.Fatal("the test's books have no files")
	}
	for _, d := range []string{filepath.Dir(dirA), filepath.Dir(dirB), dirB} {
		_ = os.Chmod(d, 0o555)
		t.Cleanup(func() { _ = os.Chmod(d, 0o755) })
	}
	if _, err := recycleBooks([]string{a.uuid, b.uuid}, "admin"); err == nil {
		t.Fatal("removed books whose files can't be moved")
	}
	if list(dirA) != nA || list(dirB) != nB {
		t.Errorf("files after the failed removal: %d and %d, want %d and %d", list(dirA), list(dirB), nA, nB)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM books WHERE uuid IN (?, ?)`, a.uuid, b.uuid); n != 2 {
		t.Errorf("%d of the 2 books left in metadata.db", n)
	}

	// Alone, Alpha can go (its empty folder stays) and come back.
	batch, err := recycleBooks([]string{a.uuid}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if list(dirA) != 0 {
		t.Fatal("files left in the library")
	}
	if res, err := restoreRecycled(batch.ID, nil, "admin"); err != nil || len(res) != 1 || res[0].Error != "" {
		t.Fatalf("restore into the empty folder: %v %+v", err, res)
	}
	if list(dirA) != nA {
		t.Errorf("%d files restored, want %d", list(dirA), nA)
	}
}
