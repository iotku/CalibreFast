package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// thumbLibrary: books whose cover.jpg is in the library (with), and one that
// says it has a cover but has no file (bare).
func thumbLibrary(t *testing.T, db *sql.DB, with int) (covered []string, bare string) {
	t.Helper()
	cover := testJPEG(t, 1200, 1800, 90)
	for i := range with {
		uuid := addTestBook(t, db, "Covered "+string(rune('A'+i)), []string{"A"}, nil, "")
		var path string
		if err := db.QueryRow(`SELECT path FROM books WHERE uuid = ?`, uuid).Scan(&path); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(baseDir, path, "cover.jpg"), cover)
		covered = append(covered, uuid)
	}
	bare = addTestBook(t, db, "Bare", []string{"A"}, nil, "")
	if _, err := db.Exec(`UPDATE books SET has_cover = 1`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, u := range append(covered, bare) {
			forgetBook(u)
		}
	})
	return covered, bare
}

// -build-thumbnails makes what's missing (1x and 2x), and only that; a book
// whose cover.jpg isn't there is counted, not a failure.
func TestBuildThumbnails(t *testing.T) {
	db := catalogFixture(t)
	covered, bare := thumbLibrary(t, db, 2)

	var out bytes.Buffer
	if err := buildThumbnails(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "3/3: 2 made, 0 already there, 1 without cover.jpg, 0 failed") {
		t.Errorf("first run:\n%s", out.String())
	}
	for _, u := range covered {
		if !thumbCached(u, thumb1x) || !thumbCached(u, thumb2x) {
			t.Errorf("%s: 1x %t, 2x %t; want both", u, thumbCached(u, thumb1x), thumbCached(u, thumb2x))
		}
	}
	if !strings.Contains(out.String(), "made 4 thumbnails") {
		t.Errorf("first run made other than 4 thumbnails:\n%s", out.String())
	}
	if thumbCached(bare, thumb1x) {
		t.Error("a thumbnail for a book without cover.jpg")
	}
	// Whole files only: no temporary ones left behind.
	entries, _ := os.ReadDir(filepath.Join(cacheDir, "covers", "thumb"))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("left %s", e.Name())
		}
	}

	out.Reset()
	if err := buildThumbnails(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "3/3: 0 made, 2 already there, 1 without cover.jpg, 0 failed") {
		t.Errorf("second run:\n%s", out.String())
	}
}

// A 1x that's already there gets its 2x; a cover narrower than the 1x
// gets no 2x (it would be the same image).
func TestBuildThumbnails2x(t *testing.T) {
	db := catalogFixture(t)
	covered, _ := thumbLibrary(t, db, 1)
	if _, _, err := loadThumb(covered[0], thumb1x, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	small := addTestBook(t, db, "Small", []string{"A"}, nil, "")
	var path string
	if err := db.QueryRow(`SELECT path FROM books WHERE uuid = ?`, small).Scan(&path); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(baseDir, path, "cover.jpg"), testJPEG(t, 300, 450, 90))
	if _, err := db.Exec(`UPDATE books SET has_cover = 1`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { forgetBook(small) })

	var out bytes.Buffer
	if err := buildThumbnails(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "made 2 thumbnails") {
		t.Errorf("want the covered book's 2x and the small one's 1x:\n%s", out.String())
	}
	if !thumbCached(covered[0], thumb2x) {
		t.Error("no 2x beside a 1x made earlier")
	}
	if !thumbCached(small, thumb1x) || thumbCached(small, thumb2x) {
		t.Errorf("small cover: 1x %t, 2x %t; want only the 1x", thumbCached(small, thumb1x), thumbCached(small, thumb2x))
	}
}

// Stopped (Ctrl-C): it returns at once, with nothing half-written.
func TestBuildThumbnailsStopped(t *testing.T) {
	db := catalogFixture(t)
	thumbLibrary(t, db, 2)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if err := buildThumbnails(ctx, &out); err == nil {
		t.Error("a stopped run said it finished")
	}
	entries, _ := os.ReadDir(filepath.Join(cacheDir, "covers", "thumb"))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("left %s", e.Name())
		}
	}
}
