package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// calibrePubdate is how Calibre desktop writes books.pubdate: UTC, a space
// before the time, "+00:00". Calibre crashes opening a library whose dates
// it can split into fields but that aren't real dates ("hour must be in
// 0..23, not 24"), and reads other shapes only through a slow fallback.
var calibrePubdate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\+00:00$`)

func checkCalibrePubdate(t *testing.T, what, got string) {
	t.Helper()
	if !calibrePubdate.MatchString(got) {
		t.Errorf("%s: books.pubdate = %q, not Calibre's format", what, got)
		return
	}
	if _, err := time.Parse("2006-01-02 15:04:05-07:00", got); err != nil {
		t.Errorf("%s: books.pubdate = %q isn't a real date: %v", what, got, err)
	}
}

// Every date a path can hand over (an editor's day, a merge's or import's
// date-only value, an undo's raw OPF text, a PDF date, nonsense) is stored
// in Calibre's format, both when a book is added and when it is updated.
// Adding (insertBookTx) and updating (updateBookTx) are the only writes of
// books.pubdate: TestPubdateWrittenOnlyInDatabaseGo keeps it so.
func TestPubdateAlwaysCalibreFormat(t *testing.T) {
	db := setupRecycleLibrary(t)
	inputs := []string{
		"",
		"2012-07-18",                // merge, imports (normalizeDateOnly)
		"2012-07",                   // a partial date from a lookup
		"2012",                      //
		"2012-07-18T24:44-06:00",    // a real library's raw OPF text (undo)
		"2009-11-24T24:00:00Z",      // ISO end of day
		"2016-05-15T14:30:00-05:00", // an offset: stored in UTC
		"2025-11-14 00:00:00.000000",
		"D:20251006114506+00'00'", // PDF
		"Spring 1987",             // free text the OPF may keep
	}
	for _, in := range inputs {
		b := addRecycleTestBook(t, db, "Dated "+in, []string{"A"}, nil)
		var got string
		read := func() string {
			if err := db.QueryRow(`SELECT CAST(pubdate AS TEXT) FROM books WHERE id = ?`, b.id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			return got
		}

		meta := &UploadedBookMeta{OPFMetadata: OPFMetadata{Title: "Added " + in, Creators: []string{"A"}, Date: in}}
		id, _, _, err := insertBookIntoCalibreDB(db, meta, nil)
		if err != nil {
			t.Fatal(err)
		}
		var added string
		if err := db.QueryRow(`SELECT CAST(pubdate AS TEXT) FROM books WHERE id = ?`, id).Scan(&added); err != nil {
			t.Fatal(err)
		}
		checkCalibrePubdate(t, "add "+in, added)

		if _, err := updateBookInCalibreDB(db, baseDir, b.uuid, &OPFMetadata{Title: "Dated " + in, Creators: []string{"A"}, Date: in}); err != nil {
			t.Fatal(err)
		}
		checkCalibrePubdate(t, "update "+in, read())
	}

	// The offset is kept as the same moment, not dropped.
	b := addRecycleTestBook(t, db, "Offset", []string{"A"}, nil)
	if _, err := updateBookInCalibreDB(db, baseDir, b.uuid, &OPFMetadata{Title: "Offset", Creators: []string{"A"}, Date: "2016-05-15T22:30:00-05:00"}); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.QueryRow(`SELECT CAST(pubdate AS TEXT) FROM books WHERE id = ?`, b.id).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "2016-05-16 03:30:00+00:00" {
		t.Errorf("offset date stored as %q, want 2016-05-16 03:30:00+00:00", got)
	}
}

// books.pubdate is written only by insertBookTx and updateBookTx in
// database.go, which pass it through normalizeDate. A new INSERT or UPDATE
// of books that names pubdate anywhere else would skip that.
func TestPubdateWrittenOnlyInDatabaseGo(t *testing.T) {
	atRoot(t)
	write := regexp.MustCompile(`(?is)\b(INSERT\s+(OR\s+\w+\s+)?INTO\s+books\b[^_]|UPDATE\s+books\s+SET\b).*\bpubdate\b`)
	files, err := filepath.Glob(filepath.Join("server", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	found := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING || !write.MatchString(lit.Value) {
				return true
			}
			found++
			if path != filepath.Join("server", "database.go") {
				t.Errorf("%s: SQL writes books.pubdate outside database.go: go through insertBookTx/updateBookTx (normalizeDate)", fset.Position(lit.Pos()))
			}
			return true
		})
	}
	if found != 2 {
		t.Errorf("found %d writes of books.pubdate in database.go, want 2 (insertBookTx, updateBookTx): update this test with the new one", found)
	}
}
