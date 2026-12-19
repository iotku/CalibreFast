//go:build sqlite_fts5 || fts5

package main

import (
	"database/sql"
	"fmt"
	"reflect"
	"testing"
)

// categoryFixture is a library (Calibre's real schema and triggers) with
// the cases the category lists have to get right: an author with a comma
// (stored "Ashton| Hugh"), sorts that aren't the name (a series sorted
// oddly, a NULL sort), equal counts in an order their names don't have,
// values no book has, a language code with no display name, and a book
// without any series, publisher or language. It returns the books' uuids
// by title.
func categoryFixture(t *testing.T) (*sql.DB, map[string]string) {
	t.Helper()
	db := setupRealCalibreLibrary(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// Values first, ids in an order unlike the names', some never used.
	for _, a := range [][2]any{
		{"Zed Zimmer", "Zimmer, Zed"},
		{"Ashton| Hugh", "Ashton, Hugh"},
		{"Terry Pratchett", "Pratchett, Terry"},
		{"Neil Gaiman", nil}, // no sort
		{"Unused Author", "Author, Unused"},
		{"Plato", "Plato"}, // sort is the name
	} {
		exec(`INSERT INTO authors (name, sort) VALUES (?, ?)`, a[0], a[1])
	}
	for _, s := range []string{"Discworld", "The Expanse", "Odd One", "Unused Series", "Sandman"} {
		exec(`INSERT INTO series (name) VALUES (?)`, s) // sort by Calibre's trigger: "Expanse, The"
	}
	// Calibre's trigger sets a series' sort from its name on every update;
	// without it, sorts another program (or an older Calibre) left.
	exec(`DROP TRIGGER series_update_trg`)
	exec(`UPDATE series SET sort = 'zz odd sort' WHERE name = 'Odd One'`)
	exec(`UPDATE series SET sort = NULL WHERE name = 'Sandman'`)
	for _, p := range []string{"Tor", "Gollancz", "Unused Press"} {
		exec(`INSERT INTO publishers (name) VALUES (?)`, p)
	}
	exec(`UPDATE publishers SET sort = 'Gollancz Ltd' WHERE name = 'Gollancz'`)
	for _, g := range []string{"zebra", "fantasy", "apple", "unused tag", "Humor"} {
		exec(`INSERT INTO tags (name) VALUES (?)`, g)
	}
	for _, l := range []string{"fra", "eng", "xqz", "deu"} {
		exec(`INSERT INTO languages (lang_code) VALUES (?)`, l)
	}

	type fb struct {
		title     string
		authors   []string // authors.name, as stored
		series    string
		publisher string
		tags      []string
		langs     []string
	}
	books := []fb{
		{"Guards! Guards!", []string{"Terry Pratchett"}, "Discworld", "Gollancz", []string{"fantasy", "Humor"}, []string{"eng"}},
		{"Mort", []string{"Terry Pratchett"}, "Discworld", "Gollancz", []string{"fantasy", "Humor"}, []string{"eng"}},
		{"Good Omens", []string{"Terry Pratchett", "Neil Gaiman"}, "", "Gollancz", []string{"Humor", "zebra"}, []string{"eng", "fra"}},
		{"Sandman 1", []string{"Neil Gaiman"}, "Sandman", "Tor", []string{"zebra"}, []string{"eng"}},
		{"Leviathan Wakes", []string{"Ashton| Hugh", "Zed Zimmer"}, "The Expanse", "Tor", []string{"apple", "zebra"}, []string{"xqz"}},
		{"Caliban's War", []string{"Ashton| Hugh"}, "The Expanse", "", []string{"apple"}, []string{"deu"}},
		{"Odd", []string{"Zed Zimmer"}, "Odd One", "", []string{"fantasy"}, nil},
		{"Republic", []string{"Plato"}, "", "", nil, nil},
		{"Gone Soon", []string{"Plato"}, "Odd One", "Tor", []string{"apple"}, []string{"fra"}},
	}
	uuids := map[string]string{}
	for i, b := range books {
		res, err := db.Exec(`INSERT INTO books (title, path, timestamp) VALUES (?, ?, ?)`,
			b.title, fmt.Sprintf("Books/%d", i), fmt.Sprintf("2020-01-%02d 00:00:00+00:00", i+1))
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		var uuid string
		if err := db.QueryRow(`SELECT uuid FROM books WHERE id = ?`, id).Scan(&uuid); err != nil {
			t.Fatal(err)
		}
		uuids[b.title] = uuid
		for _, a := range b.authors {
			exec(`INSERT INTO books_authors_link (book, author) SELECT ?, id FROM authors WHERE name = ?`, id, a)
		}
		if b.series != "" {
			exec(`INSERT INTO books_series_link (book, series) SELECT ?, id FROM series WHERE name = ?`, id, b.series)
		}
		if b.publisher != "" {
			exec(`INSERT INTO books_publishers_link (book, publisher) SELECT ?, id FROM publishers WHERE name = ?`, id, b.publisher)
		}
		for _, g := range b.tags {
			exec(`INSERT INTO books_tags_link (book, tag) SELECT ?, id FROM tags WHERE name = ?`, id, g)
		}
		for n, l := range b.langs {
			exec(`INSERT INTO books_languages_link (book, lang_code, item_order) SELECT ?, id, ? FROM languages WHERE lang_code = ?`, id, n, l)
		}
	}
	return db, uuids
}

// checkCategoryItems compares every category's list from cat with
// metadata.db's (queryRawItemsSQL).
func checkCategoryItems(t *testing.T, cat *catalog, when string) map[string][]AggregateItem {
	t.Helper()
	out := map[string][]AggregateItem{}
	for _, c := range categories {
		got, ok := cat.categoryItems(c)
		if !ok {
			t.Fatalf("%s: %s: the catalog can't list it", when, c.Plural)
		}
		want := queryRawItemsSQL(c)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %s from the catalog:\n %+v\nfrom metadata.db:\n %+v", when, c.Plural, got, want)
		}
		out[c.Plural] = got
	}
	return out
}

// The category lists counted from the catalog are metadata.db's, item for
// item: names, sort keys, counts, order (ties by id) and display names;
// after an edit and a removal applied to the catalog; and from a snapshot.
func TestCategoryItemsMatchSQL(t *testing.T) {
	db, uuids := categoryFixture(t)
	origCat, origCache := libraryCatalog.Load(), cacheDir
	t.Cleanup(func() { libraryCatalog.Store(origCat); cacheDir = origCache })
	cat, err := buildCatalog(db)
	if err != nil {
		t.Fatal(err)
	}
	libraryCatalog.Store(cat)

	lists := checkCategoryItems(t, cat, "built")
	// What the fixture is there for, spelled out.
	find := func(plural, name string) *AggregateItem {
		for i := range lists[plural] {
			if lists[plural][i].Name == name {
				return &lists[plural][i]
			}
		}
		return nil
	}
	if a := find("authors", "Ashton, Hugh"); a == nil || a.Count != 2 || a.Sort != "" {
		t.Errorf("author with a comma: %+v (want the comma form, 2 books, sort = name)", a)
	}
	if find("authors", "Ashton| Hugh") != nil {
		t.Error(`an author listed in metadata.db's "|" form`)
	}
	if a := find("authors", "Terry Pratchett"); a == nil || a.Sort != "Pratchett, Terry" || a.Count != 3 {
		t.Errorf("Terry Pratchett: %+v", a)
	}
	if s := find("series", "Odd One"); s == nil || s.Sort != "zz odd sort" {
		t.Errorf("oddly sorted series: %+v", s)
	}
	if s := find("series", "The Expanse"); s == nil || s.Sort != "Expanse, The" {
		t.Errorf("series sorted by Calibre's trigger: %+v", s)
	}
	if p := find("publishers", "Gollancz"); p == nil || p.Sort != "Gollancz Ltd" || p.Count != 3 {
		t.Errorf("publisher with a sort: %+v", p)
	}
	if l := find("languages", "eng"); l == nil || l.Display == "" || l.Count != 4 {
		t.Errorf("eng: %+v", l)
	}
	for plural, name := range map[string]string{"authors": "Unused Author", "series": "Unused Series", "publishers": "Unused Press", "tags": "unused tag"} {
		if find(plural, name) != nil {
			t.Errorf("%s lists %q, which no book has", plural, name)
		}
	}
	// Equal counts by id: "zebra" (id 1) and "apple" (id 3) have 3 books.
	var tags []string
	for _, it := range lists["tags"] {
		tags = append(tags, fmt.Sprintf("%s:%d", it.Name, it.Count))
	}
	if want := []string{"zebra:3", "fantasy:3", "apple:3", "Humor:3"}; !reflect.DeepEqual(tags, want) {
		t.Errorf("tags in order %v, want %v", tags, want)
	}

	// queryRawItems uses the catalog while nothing is waiting for it...
	if catalogForCategories() == nil {
		t.Fatal("a current catalog isn't used")
	}
	// ...and metadata.db while a change is.
	mustExec(t, db, `INSERT INTO books_tags_link (book, tag) SELECT b.id, t.id FROM books b, tags t WHERE b.title = 'Republic' AND t.name = 'unused tag'`)
	catalogChanged(uuids["Republic"])
	if catalogForCategories() != nil {
		t.Error("the catalog is used with a change queued for it")
	}
	if got := queryRawItems(categoryByKey("tag")); got[len(got)-1].Name != "unused tag" {
		t.Errorf("tags while the catalog is behind: %+v", got)
	}
	// Edits and a removal, applied to the catalog.
	mustExec(t, db, `UPDATE series SET sort = 'aaa first' WHERE name = 'Sandman'`)
	mustExec(t, db, `INSERT INTO series (name) VALUES ('A New Series')`)
	mustExec(t, db, `UPDATE books_series_link SET series = (SELECT id FROM series WHERE name = 'A New Series')
		WHERE book = (SELECT id FROM books WHERE title = 'Odd')`)
	mustExec(t, db, `INSERT INTO authors (name, sort) VALUES ('Brandt| Anna', 'Brandt, Anna')`)
	mustExec(t, db, `INSERT INTO books_authors_link (book, author) SELECT b.id, a.id FROM books b, authors a WHERE b.title = 'Odd' AND a.name = 'Brandt| Anna'`)
	mustExec(t, db, `DELETE FROM books WHERE title = 'Gone Soon'`) // Calibre's trigger drops its links
	catalogChanged(uuids["Odd"], uuids["Sandman 1"])
	catalogRemoved(uuids["Gone Soon"])
	if err := catalogFlush(); err != nil {
		t.Fatal(err)
	}
	cat = libraryCatalog.Load()
	lists = checkCategoryItems(t, cat, "after changes")
	if find("authors", "Brandt, Anna") == nil || find("series", "A New Series") == nil {
		t.Errorf("new values missing: %+v %+v", lists["authors"], lists["series"])
	}

	// The snapshot keeps the sorts.
	cacheDir = t.TempDir()
	key := libraryKey{Library: "test"}
	if err := writeCatalogSnapshot(cat, key); err != nil {
		t.Fatal(err)
	}
	snap, ok := loadCatalogSnapshot(key)
	if !ok {
		t.Fatal("snapshot not read back")
	}
	checkCategoryItems(t, snap, "from the snapshot")
}
