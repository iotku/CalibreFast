package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/iotku/CalibreFast/pkg/opf"
)

// Authors split on "&" only: other lists and "Last, First" stay as written
// until the admin clicks Split in the editor.
func TestSplitAuthors(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"Alan A. A. Donovan & Brian W. Kernighan", []string{"Alan A. A. Donovan", "Brian W. Kernighan"}},
		{"Hailu, Gebreyesus; Negash, Ghirmai; Chrisman, Laura", []string{"Hailu, Gebreyesus; Negash, Ghirmai; Chrisman, Laura"}},
		{"Donovan, Alan A. A.", []string{"Donovan, Alan A. A."}},
		{"Alan Donovan, Brian Kernighan", []string{"Alan Donovan, Brian Kernighan"}},
		{"  A  Writer && a writer & ", []string{"A Writer"}}, // spaces, empties, repeats
		{"", []string{}},
	}
	for _, c := range cases {
		if got := splitAuthors(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitAuthors(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := parseCreatorsString(" & "); !reflect.DeepEqual(got, []string{"Unknown"}) {
		t.Errorf("empty field: %q", got)
	}
	got := splitCreators([]string{"Hailu, Gebreyesus & Ghirmai Negash", "ghirmai negash", "Chrisman, Laura"})
	if want := []string{"Hailu, Gebreyesus", "Ghirmai Negash", "Chrisman, Laura"}; !reflect.DeepEqual(got, want) {
		t.Errorf("splitCreators = %q, want %q", got, want)
	}
	// A PDF's "First Last;" is the same author as an EPUB's "First Last".
	got = splitCreators([]string{"Firstname Lastname;", "firstname lastname", "A Writer ; & ;"})
	if want := []string{"Firstname Lastname", "A Writer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("splitCreators trailing ';' = %q, want %q", got, want)
	}
}

// The grids show authors' names in Calibre's order, like the book popup,
// not books.author_sort ("Last, First").
func TestBookAuthorsSQL(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer os.RemoveAll(tempDir)
	defer db.Close()
	origDB := calibreDB
	calibreDB = db
	defer func() { calibreDB = origDB }()

	_, uuid, _, err := insertBookIntoCalibreDB(db, &UploadedBookMeta{OPFMetadata: OPFMetadata{
		Title:    "The Go Programming Language",
		Creators: []string{"Alan A. A. Donovan", "Brian W. Kernighan"},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var sortForm string
	db.QueryRow(`SELECT author_sort FROM books WHERE uuid = ?`, uuid).Scan(&sortForm)
	books, err := booksByUUIDs([]string{uuid})
	if err != nil || len(books) != 1 {
		t.Fatalf("booksByUUIDs: %v %v", books, err)
	}
	if got := books[0].Authors; got != "Alan A. A. Donovan & Brian W. Kernighan" {
		t.Errorf("grid authors = %q (author_sort is %q)", got, sortForm)
	}
}

// Calibre stores a comma in an author's name as "|" (metadata.db's
// authors.name): it's read back as a comma, and written that way.
func TestAuthorNamesWithCommas(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer os.RemoveAll(tempDir)
	defer db.Close()
	origDB := calibreDB
	calibreDB = db
	defer func() { calibreDB = origDB }()

	_, uuid, _, err := insertBookIntoCalibreDB(db, &UploadedBookMeta{OPFMetadata: OPFMetadata{
		Title:    "Plants",
		Creators: []string{"Battey, Nick", "Mark Fellowes"},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var stored, sort string
	if err := db.QueryRow(`SELECT name, sort FROM authors WHERE sort LIKE 'Battey%'`).Scan(&stored, &sort); err != nil {
		t.Fatal(err)
	}
	if stored != "Battey| Nick" || sort != "Battey, Nick" {
		t.Errorf("stored as %q (sort %q), want %q (sort %q)", stored, sort, "Battey| Nick", "Battey, Nick")
	}

	want := "Battey, Nick & Mark Fellowes"
	books, err := booksByUUIDs([]string{uuid})
	if err != nil || len(books) != 1 || books[0].Authors != want {
		t.Errorf("grid authors: %v %v, want %q", books, err, want)
	}
	table, err := tableBooks(db, []string{uuid})
	if err != nil || len(table) != 1 || table[0].Authors != want {
		t.Errorf("bulk editor authors: %v %v, want %q", table, err, want)
	}
	// The bulk editor's whole-library rows come from the catalog (table_rows.go).
	if c, err := buildCatalog(db); err != nil {
		t.Fatal(err)
	} else if rows, _ := catalogTableBooks(c); !slices.ContainsFunc(rows, func(b tableBook) bool { return b.UUID == uuid && b.Authors == want }) {
		t.Errorf("bulk editor catalog rows: %+v, want %q", rows, want)
	}
	// The filter rail (browse.go): the author facet lists and matches the comma form.
	if c, err := buildCatalog(db); err != nil {
		t.Fatal(err)
	} else {
		bq, err := parseBrowse(context.Background(), c, url.Values{"author": {"Battey, Nick"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if f, _ := bq.facets(""); f.Total != 1 || !slices.ContainsFunc(f.Facets[facetAuthor].Values, func(v facetValue) bool {
			return v.Value == "Battey, Nick" && v.Selected && v.Count == 1
		}) {
			t.Errorf("browse by author %q: %+v", "Battey, Nick", f)
		}
		// The author's own page scopes its rail to the comma form too.
		bq, err = parseBrowse(context.Background(), c, url.Values{scopeParam: {facetAuthor}, scopeValueParam: {"Battey, Nick"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if f, _ := bq.facets(""); f.Total != 1 {
			t.Errorf("rail scoped to author %q: %d books, want 1", "Battey, Nick", f.Total)
		}
	}
	pickRec := httptest.NewRecorder()
	coverRefreshBooksHandler(pickRec, httptest.NewRequest("POST", "/api/covers/books", strings.NewReader(`{"uuids":["`+uuid+`"]}`)))
	var picked struct{ Books []coverRefreshBook }
	if err := json.Unmarshal(pickRec.Body.Bytes(), &picked); err != nil || len(picked.Books) != 1 || picked.Books[0].Authors != want {
		t.Errorf("cover updater authors: %s, want %q", pickRec.Body, want)
	}

	// The Authors page lists "Battey, Nick", and its link (/author/Battey,
	// Nick, as the book popup links it too) finds the book.
	c := categoryByKey("author")
	found := false
	for _, it := range queryRawItems(c) {
		if strings.Contains(it.Name, "|") {
			t.Errorf("Authors page lists %q", it.Name)
		}
		found = found || it.Name == "Battey, Nick"
	}
	if !found {
		t.Errorf("Authors page doesn't list %q", "Battey, Nick")
	}
	if n := countBooks(c, []string{"Battey, Nick"}); n != 1 {
		t.Errorf("countBooks(Battey, Nick) = %d, want 1", n)
	}
	rec := httptest.NewRecorder()
	filteredBooksHandler(rec, httptest.NewRequest("GET", "/author/"+url.PathEscape("Battey, Nick")+"?api=1", nil), c)
	var page []Book
	_ = json.Unmarshal(rec.Body.Bytes(), &page)
	if len(page) != 1 || page[0].UUID != uuid {
		t.Errorf("/author/Battey, Nick: %s", rec.Body.String())
	}
	if _, authors, ok := hcBookTitle(uuid); ok && authors != want {
		t.Errorf("hardcover book authors = %q, want %q", authors, want)
	}

	// A user placeholder (a book brought from another server, its authors
	// in the comma form) is this book by title and author: the library's
	// authors are read in the comma form too, and it fills itself.
	setupTestAppDB(t)
	makeUsers(t, 7)
	if b, ok := libBookByUUID(uuid); !ok || !slices.Contains(b.authors, "Battey, Nick") {
		t.Errorf("library book for user placeholders: %+v", b)
	}
	if _, err := saveUserPlaceholder(appDB, 7, "eeeeeeee-0000-4000-8000-000000000007", userPlaceholderMeta{Title: "Plants", Authors: []string{"Battey, Nick"}}, ""); err != nil {
		t.Fatal(err)
	}
	mustExec(t, appDB, `INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at) VALUES (7, 'eeeeeeee-0000-4000-8000-000000000007', 'finished', 'manual', 1)`)
	resolveUserPlaceholders(uuid)
	if userPlaceholder(7, "eeeeeeee-0000-4000-8000-000000000007") != nil {
		t.Error("user placeholder by Battey, Nick not filled with the library's Plants")
	} else if s, _ := readStatus(7, uuid); s != "finished" {
		t.Errorf("status moved to the book: %q", s)
	}

	// An account imported from another library (account_import.go): its
	// book by "Battey, Nick" is this one, by title and author, and the
	// match is shown in the comma form.
	placeholdersChanged()
	u7, err := getUserByID(7)
	if err != nil {
		t.Fatal(err)
	}
	ip, err := cleanImportPart(&accountPart{Format: accountFileFormat, Version: accountFileVersion, ExportID: "commas", Part: 1, Of: 1,
		Books: []accountBook{{UUID: "ffffffff-0000-4000-8000-00000000000f", Kind: "book",
			Identity: userPlaceholderMeta{Title: "Plants", Authors: []string{"Battey, Nick"}}, Favorite: &accountFavorite{CreatedAt: 1}}}})
	if err != nil {
		t.Fatal(err)
	}
	if rep, err := runAccountImport(u7, ip, nil, true); err != nil || len(rep.Books) != 1 || rep.Books[0].Tier != tierTitle ||
		rep.Books[0].Target != uuid || rep.Books[0].Match == nil || rep.Books[0].Match.Authors != want {
		t.Errorf("account import of a book by Battey, Nick: %+v %v", rep, err)
	} else if !isFavorite(7, uuid) {
		t.Error("account import: the favorite isn't on the library's Plants")
	}

	// The same name again is the same author, and so is a row an older
	// CalibreFast stored with the comma.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var first int64
	_ = tx.QueryRow(`SELECT id FROM authors WHERE name = 'Battey| Nick'`).Scan(&first)
	if id, err := upsertAuthor(tx, "Battey, Nick"); err != nil || id != first {
		t.Errorf("upsertAuthor again: %d %v, want %d", id, err, first)
	}
	res, err := tx.Exec(`INSERT INTO authors (name, sort) VALUES ('Old, Row', 'Old, Row')`)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := res.LastInsertId()
	if id, err := upsertAuthor(tx, "Old, Row"); err != nil || id != old {
		t.Errorf("upsertAuthor of a comma row: %d %v, want %d", id, err, old)
	}
}

// A book never has the same tag twice: tags are trimmed and repeats, in any
// case, dropped, keeping the first spelling.
func TestUniqueTags(t *testing.T) {
	got := parseSubjectsString(" Programming, go ,programming,, Go,PROGRAMMING , Fiction")
	if want := []string{"Programming", "go", "Fiction"}; !reflect.DeepEqual(got, want) {
		t.Errorf("parseSubjectsString = %q, want %q", got, want)
	}
	if got := opf.UniqueTags(nil); len(got) != 0 {
		t.Errorf("opf.UniqueTags(nil) = %q", got)
	}
}

func TestMergeMetaPrefersMetadataTitleOverFilename(t *testing.T) {
	epub := &UploadedBookMeta{OPFMetadata: OPFMetadata{Title: "Dune", Creators: []string{"Frank Herbert"}}, Format: "epub", FileName: "dune.epub"}
	pdf := &UploadedBookMeta{Format: "pdf", FileName: "Frank Herbert - Dune (1965) [scan].pdf"}
	for _, order := range [][]*UploadedBookMeta{{epub, pdf}, {pdf, epub}} {
		m := mergeMeta(order)
		if m.Title != "Dune" || !reflect.DeepEqual(m.Creators, []string{"Frank Herbert"}) {
			t.Errorf("merged = %q by %q; want Dune by Frank Herbert", m.Title, m.Creators)
		}
	}
	// No metadata title anywhere: the EPUB's filename stands in.
	m := mergeMeta([]*UploadedBookMeta{{Format: "pdf", FileName: "a long pdf name.pdf"}, {Format: "epub", FileName: "short.epub"}})
	if m.Title != "short" || !reflect.DeepEqual(m.Creators, []string{"Unknown"}) {
		t.Errorf("merged = %q by %q; want short by Unknown", m.Title, m.Creators)
	}
}
