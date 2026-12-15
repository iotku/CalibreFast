//go:build sqlite_fts5 || fts5

package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/iotku/CalibreFast/pkg/opf"
)

// addCalibreCustomColumn adds a custom column as Calibre does: its row in
// custom_columns and, unless the schema already has them, its tables.
func addCalibreCustomColumn(t *testing.T, db *sql.DB, id int, label, datatype string, multiple bool, display string) {
	t.Helper()
	c := customColumn{ID: int32(id), Datatype: datatype}
	normalized := c.linked()
	if _, err := db.Exec(`INSERT INTO custom_columns (id, label, name, datatype, is_multiple, editable, display, normalized)
		VALUES (?, ?, ?, ?, ?, 1, ?, ?)`, id, label, "The "+label, datatype, multiple, display, normalized); err != nil {
		t.Fatal(err)
	}
	if count(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, c.table()) > 0 {
		return
	}
	sqlType := map[string]string{"text": "TEXT", "enumeration": "TEXT", "series": "TEXT", "rating": "INT", "bool": "BOOL",
		"int": "INT", "float": "REAL", "datetime": "timestamp", "comments": "TEXT", "composite": "TEXT"}[datatype]
	var stmts []string
	if normalized {
		extra := ""
		if datatype == "series" {
			extra = "extra REAL,"
		}
		stmts = []string{
			fmt.Sprintf(`CREATE TABLE %s(id INTEGER PRIMARY KEY AUTOINCREMENT, value %s NOT NULL, link TEXT NOT NULL DEFAULT '', UNIQUE(value))`, c.table(), sqlType),
			fmt.Sprintf(`CREATE TABLE %s(id INTEGER PRIMARY KEY AUTOINCREMENT, book INTEGER NOT NULL, value INTEGER NOT NULL, %s UNIQUE(book, value))`, c.linkTable(), extra),
		}
	} else {
		stmts = []string{fmt.Sprintf(`CREATE TABLE %s(id INTEGER PRIMARY KEY AUTOINCREMENT, book INTEGER, value %s NOT NULL, UNIQUE(book))`, c.table(), sqlType)}
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// setupCustomColumnsLibrary is a real Calibre library with a custom column
// of every kind.
func setupCustomColumnsLibrary(t *testing.T) *sql.DB {
	t.Helper()
	db := setupRealCalibreLibrary(t)
	addCalibreCustomColumn(t, db, 1, "genre", "text", true, `{"is_names": false, "description": "What kind"}`)
	addCalibreCustomColumn(t, db, 2, "note", "comments", false, `{"interpret_as": "html"}`)
	addCalibreCustomColumn(t, db, 3, "stars", "rating", false, `{"allow_half_stars": true}`)
	addCalibreCustomColumn(t, db, 4, "subseries", "series", false, `{}`)
	addCalibreCustomColumn(t, db, 5, "read", "bool", false, `{}`)
	addCalibreCustomColumn(t, db, 6, "pages", "int", false, `{}`)
	addCalibreCustomColumn(t, db, 7, "price", "float", false, `{}`)
	addCalibreCustomColumn(t, db, 8, "readon", "datetime", false, `{}`)
	addCalibreCustomColumn(t, db, 9, "status", "enumeration", false, `{"enum_values": ["Owned", "Wanted"]}`)
	addCalibreCustomColumn(t, db, 10, "comp", "composite", false, `{"composite_template": "{title}"}`)
	return db
}

func writeTestOPF(t *testing.T, b testBook, metas ...opf.Meta) {
	t.Helper()
	var title string
	if err := calibreDB.QueryRow(`SELECT title FROM books WHERE id = ?`, b.id).Scan(&title); err != nil {
		t.Fatal(err)
	}
	p := &opf.Package{Metadata: opf.Metadata{Title: title, Creators: []string{"A"}, Meta: metas}}
	if err := opf.Write(p, filepath.Join(baseDir, b.path, "metadata.opf"), b.uuid); err != nil {
		t.Fatal(err)
	}
}

func TestCustomColumnsReadAndWrite(t *testing.T) {
	db := setupCustomColumnsLibrary(t)
	b := addRecycleTestBook(t, db, "Moby Dick", []string{"Herman Melville"}, nil) // genre "shelf A"
	other := addRecycleTestBook(t, db, "Emma", []string{"Jane Austen"}, nil)
	writeTestOPF(t, b, opf.Meta{Name: opf.UserMetadataPrefix + "genre", Content: `{"rec_index": 22, "label": "genre", "#value#": ["shelf A"]}`})

	// Read into the catalog.
	c, err := buildCatalog(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.customCols) != 10 {
		t.Fatalf("columns: %d", len(c.customCols))
	}
	book, _ := c.lookup(b.uuid)
	if cell, ok := book.custom(1); !ok || !slices.Equal(cell.Names, []string{"shelf A"}) {
		t.Fatalf("genre cell: %+v", book.Custom)
	}

	edit := map[string]opf.CustomValue{
		"genre":     {Values: []string{"Sea", "  Classic ", "sea"}},
		"note":      {Value: "<p>A whale</p>"},
		"stars":     {Value: "7"},
		"subseries": {Values: []string{"Whales"}, Index: "2.5"},
		"read":      {Value: "yes"},
		"pages":     {Value: "635"},
		"price":     {Value: "9.99"},
		"readon":    {Value: "2024-03-05"},
		"status":    {Values: []string{"owned"}},
	}
	meta, err := bookEditMetadata(b.uuid)
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(meta.Custom, edit)
	if _, err := updateBookInCalibreDB(db, baseDir, b.uuid, meta); err != nil {
		t.Fatal(err)
	}
	got, err := bookEditMetadata(b.uuid)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]opf.CustomValue{
		"genre":     {Values: []string{"Sea", "Classic"}},
		"note":      {Value: "<p>A whale</p>"},
		"stars":     {Value: "7"},
		"subseries": {Values: []string{"Whales"}, Index: "2.5"},
		"read":      {Value: "true"},
		"pages":     {Value: "635"},
		"price":     {Value: "9.99"},
		"readon":    {Value: "2024-03-05"},
		"status":    {Values: []string{"Owned"}},
	}
	for label, w := range want {
		if g := got.Custom[label]; !sameCustomValue(g, w) {
			t.Errorf("#%s = %+v, want %+v", label, g, w)
		}
	}
	if _, ok := got.Custom["comp"]; ok {
		t.Error("a composite column is listed as a value")
	}
	if n := count(t, db, `SELECT COUNT(*) FROM custom_column_1 WHERE value = 'shelf A'`); n != 1 {
		t.Errorf("shelf A, still used by Emma, is gone (%d)", n)
	}
	var stored string
	if err := db.QueryRow(`SELECT CAST(value AS TEXT) FROM custom_column_8 WHERE book = ?`, b.id).Scan(&stored); err != nil || stored != "2024-03-05 12:00:00+00:00" {
		t.Errorf("stored date %q %v", stored, err)
	}

	// metadata.opf: the value, and the keys Calibre wrote kept.
	p, err := opf.Load(filepath.Join(baseDir, b.path, "metadata.opf"))
	if err != nil {
		t.Fatal(err)
	}
	um := p.Metadata.UserMetadata("genre")
	if um["rec_index"] != float64(22) || fmt.Sprint(um["#value#"]) != "[Sea Classic]" {
		t.Errorf("genre's user_metadata: %v", um)
	}
	if um := p.Metadata.UserMetadata("subseries"); um["#value#"] != "Whales" || um["#extra#"] != 2.5 || um["datatype"] != "series" {
		t.Errorf("subseries' user_metadata: %v", um)
	}

	// Clearing: the value goes, and so does a value no book uses.
	meta, _ = bookEditMetadata(b.uuid)
	meta.Custom["genre"] = opf.CustomValue{}
	meta.Custom["subseries"] = opf.CustomValue{}
	meta.Custom["read"] = opf.CustomValue{}
	if _, err := updateBookInCalibreDB(db, baseDir, b.uuid, meta); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM custom_column_1 WHERE value IN ('Sea', 'Classic')`); n != 0 {
		t.Errorf("%d unused genres kept", n)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM custom_column_4`); n != 0 {
		t.Errorf("unused series value kept")
	}
	if n := count(t, db, `SELECT COUNT(*) FROM custom_column_5 WHERE book = ?`, b.id); n != 0 {
		t.Errorf("bool not cleared")
	}

	// Errors write nothing.
	title := bookTitleDB(t, db, b.uuid)
	for _, bad := range []map[string]opf.CustomValue{
		{"status": {Values: []string{"Lost"}}},
		{"nosuch": {Value: "1"}},
		{"comp": {Value: "x"}},
		{"pages": {Value: "many"}},
		{"readon": {Value: "someday"}},
	} {
		meta, _ = bookEditMetadata(b.uuid)
		meta.Title = "Changed"
		maps.Copy(meta.Custom, bad)
		if _, err := updateBookInCalibreDB(db, baseDir, b.uuid, meta); !errors.Is(err, errCustomColumn) {
			t.Errorf("%v: err %v", bad, err)
		}
		if bookTitleDB(t, db, b.uuid) != title {
			t.Fatalf("%v: written anyway", bad)
		}
	}

	// The catalog reads what was written.
	catalogBuilds.Store(0)
	c, err = buildCatalog(db)
	if err != nil {
		t.Fatal(err)
	}
	book, _ = c.lookup(b.uuid)
	if cell, ok := book.custom(6); !ok || cell.Num != 635 {
		t.Errorf("pages cell %+v", book.Custom)
	}
	if _, ok := book.custom(2); ok {
		t.Error("comments kept in the catalog")
	}
	if ob, _ := c.lookup(other.uuid); len(ob.Custom) != 1 {
		t.Errorf("Emma's cells %+v", ob.Custom)
	}
	checkCalibreIntegrity(t, db)
}

func bookTitleDB(t *testing.T, db *sql.DB, uuid string) string {
	t.Helper()
	var title string
	if err := db.QueryRow(`SELECT title FROM books WHERE uuid = ?`, uuid).Scan(&title); err != nil {
		t.Fatal(err)
	}
	return title
}

// The edit log keeps the custom columns, and undoing an edit puts them back.
func TestCustomColumnsUndo(t *testing.T) {
	db := setupCustomColumnsLibrary(t)
	b := addRecycleTestBook(t, db, "Moby Dick", []string{"Herman Melville"}, nil)
	writeTestOPF(t, b)
	before := snapBook(b.uuid)
	if before == nil || before.Custom == nil {
		t.Fatalf("snapshot %+v", before)
	}
	meta, _ := bookEditMetadata(b.uuid)
	meta.Custom["genre"] = opf.CustomValue{Values: []string{"Sea"}}
	meta.Custom["pages"] = opf.CustomValue{Value: "12"}
	if _, err := updateBookInCalibreDB(db, baseDir, b.uuid, meta); err != nil {
		t.Fatal(err)
	}
	after := snapBook(b.uuid)
	if data, _ := json.Marshal(after.Custom["pages"]); string(data) != `{"value":"12"}` {
		t.Fatalf("after: %s", data)
	}
	undo := before.metadata()
	if _, err := updateBookInCalibreDB(db, baseDir, b.uuid, &undo); err != nil {
		t.Fatal(err)
	}
	now := snapBook(b.uuid)
	if !sameJSON(json.RawMessage(mustJSONBytes(before.Custom)), now.Custom) {
		t.Errorf("after undo %+v, want %+v", now.Custom, before.Custom)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM custom_column_6`); n != 0 {
		t.Errorf("pages kept")
	}
	checkCalibreIntegrity(t, db)
}

// setCustom gives a book these custom column values, through the editor's path.
func setCustom(t *testing.T, db *sql.DB, b testBook, values map[string]opf.CustomValue) {
	t.Helper()
	meta, err := bookEditMetadata(b.uuid)
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(meta.Custom, values)
	if _, err := updateBookInCalibreDB(db, baseDir, b.uuid, meta); err != nil {
		t.Fatal(err)
	}
}

// customLibrary: three books with values, in the catalog.
func customLibrary(t *testing.T) (db *sql.DB, books []testBook, c *catalog) {
	t.Helper()
	db = setupCustomColumnsLibrary(t)
	for i, title := range []string{"Moby Dick", "Emma", "Typee"} {
		b := addRecycleTestBook(t, db, title, []string{"Author " + title}, nil)
		writeTestOPF(t, b)
		books = append(books, b)
		_ = i
	}
	setCustom(t, db, books[0], map[string]opf.CustomValue{
		"genre": {Values: []string{"Sea", "Classic"}}, "read": {Value: "true"}, "pages": {Value: "635"},
		"readon": {Value: "2024-03-05"}, "subseries": {Values: []string{"Whales"}, Index: "2"}, "stars": {Value: "8"},
		"note": {Value: `<p>Call me <b>Ishmael</b></p><script>alert(1)</script><img src=x onerror="alert(2)">`},
	})
	setCustom(t, db, books[1], map[string]opf.CustomValue{
		"genre": {Values: []string{"Romance", "classic"}}, "read": {Value: "false"}, "pages": {Value: "300"},
		"readon": {Value: "2023-11-30"}, "status": {Values: []string{"Wanted"}},
	})
	setCustom(t, db, books[2], map[string]opf.CustomValue{"genre": {}}) // Typee: none (addRecycleTestBook gave it one)
	var err error
	if c, err = buildCatalog(db); err != nil {
		t.Fatal(err)
	}
	old := libraryCatalog.Load()
	libraryCatalog.Store(c)
	t.Cleanup(func() { libraryCatalog.Store(old) })
	return db, books, c
}

func TestCustomColumnsSearch(t *testing.T) {
	_, books, c := customLibrary(t)
	title := func(slot int32) string { return c.books[slot].Title }
	for q, want := range map[string][]string{
		`#genre:sea`:          {"Moby Dick"},
		`#genre:classic`:      {"Emma", "Moby Dick"},
		`#genre:"=Classic"`:   {"Emma", "Moby Dick"},
		`#genre:"=Clas"`:      {},
		`#GENRE:romance`:      {"Emma"},
		`#genre:true`:         {"Emma", "Moby Dick"},
		`#genre:false`:        {"Typee"},
		`#read:yes`:           {"Moby Dick"},
		`#read:no`:            {"Emma"},
		`-#read:yes`:          {},
		`#pages:>300`:         {"Moby Dick"},
		`#pages:>=300`:        {"Emma", "Moby Dick"},
		`#pages:300`:          {"Emma"},
		`#readon:2024`:        {"Moby Dick"},
		`#readon:<2024-01`:    {"Emma"},
		`#subseries:whales`:   {"Moby Dick"},
		`#stars:4`:            {"Moby Dick"},
		`#status:"=Wanted"`:   {"Emma"},
		`#nosuch:x`:           {},
		`emma #genre:classic`: {"Emma"},
	} {
		res, err := runSearch(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range res.slots {
			got = append(got, title(s))
		}
		slices.Sort(got)
		if !slices.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
			t.Errorf("%s: %v, want %v", q, got, want)
		}
	}
	_ = books
}

func TestCustomColumnsBrowseAndSort(t *testing.T) {
	_, _, c := customLibrary(t)
	params := browseParams(url.Values{"#genre": {"Classic"}, "#read": {"Yes"}, "#nosuch": {"x"}})
	if params.Has("#nosuch") || !params.Has("#genre") {
		t.Fatalf("params %v", params)
	}
	bq, err := parseBrowse(t.Context(), c, params, nil)
	if err != nil {
		t.Fatal(err)
	}
	slots, err := bq.order(t.Context(), sortByTitle)
	if err != nil {
		t.Fatal(err)
	}
	if len(slots) != 1 || c.books[slots[0]].Title != "Moby Dick" {
		t.Errorf("filtered: %v", slots)
	}
	f, err := bq.facets("")
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, v := range f.Facets["#genre"].Values {
		counts[v.Value] = v.Count
	}
	// Counted as if #genre weren't chosen: the books that are read.
	if counts["Sea"] != 1 || counts["Classic"] != 1 || counts["Romance"] != 0 {
		t.Errorf("#genre facet %v", f.Facets["#genre"])
	}
	// Counted as if #read weren't chosen: Classic books, read or not.
	if read := f.Facets["#read"].Values; len(read) != 2 || read[0].Value != "Yes" || !read[0].Selected || read[1].Count != 1 {
		t.Errorf("#read facet %v", read)
	}

	if !slices.Contains(withCustomSorts(latestSorts), "#pages") || slices.Contains(withCustomSorts(latestSorts), "#genre") {
		t.Errorf("sorts %v", withCustomSorts(latestSorts))
	}
	var order []string
	for _, s := range latestOrder(c, "#pages") {
		order = append(order, c.books[s].Title)
	}
	if !slices.Equal(order, []string{"Moby Dick", "Emma", "Typee"}) {
		t.Errorf("by #pages: %v", order)
	}
	order = nil
	for _, s := range latestOrder(c, "#pages"+revSuffix) {
		order = append(order, c.books[s].Title)
	}
	if !slices.Equal(order, []string{"Emma", "Moby Dick", "Typee"}) {
		t.Errorf("by #pages reversed: %v", order)
	}
}

func TestCustomColumnsBulkEdit(t *testing.T) {
	db, books, _ := customLibrary(t)
	uuids := []string{books[0].uuid, books[1].uuid, books[2].uuid}

	for _, bad := range []map[string]*bulkCustomEdit{
		{"status": {Set: &opf.CustomValue{Values: []string{"Lost"}}}},
		{"pages": {Add: []string{"1"}}},
		{"note": {Set: &opf.CustomValue{Value: "x"}}},
		{"nosuch": {Set: &opf.CustomValue{}}},
	} {
		if err := cleanBulkCustom(bad); !errors.Is(err, errCustomColumn) {
			t.Errorf("%v: %v", bad, err)
		}
	}

	edit := &bulkEdit{Custom: map[string]*bulkCustomEdit{
		"GENRE": {Add: []string{"Epic"}, Remove: []string{"CLASSIC"}},
		"read":  {Set: &opf.CustomValue{Value: "yes"}},
	}}
	if err := cleanBulkCustom(edit.Custom); err != nil {
		t.Fatal(err)
	}
	rows, err := tableBooks(db, uuids)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if p, changed := predictRow(r, edit); !changed || !slices.Contains(p.Custom["genre"].Values, "Epic") {
			t.Errorf("%s predicted %+v", r.Title, p.Custom)
		}
	}
	res := bulkEditBooks(uuids, edit)
	if res.Changed != 3 || len(res.Failed) != 0 {
		t.Fatalf("result %+v", res)
	}
	want := map[string][]string{"Moby Dick": {"Sea", "Epic"}, "Emma": {"Romance", "Epic"}, "Typee": {"Epic"}}
	for _, r := range res.Books {
		if g := r.Custom["genre"].Values; !slices.Equal(g, want[r.Title]) {
			t.Errorf("%s genre %v, want %v", r.Title, g, want[r.Title])
		}
		if r.Custom["read"].Value != "true" {
			t.Errorf("%s read %+v", r.Title, r.Custom["read"])
		}
	}
	if n := count(t, db, `SELECT COUNT(*) FROM custom_column_1 WHERE value = 'Classic'`); n != 0 {
		t.Errorf("Classic, no longer used, kept")
	}
	// The other columns stay as they were.
	if got, _ := bookEditMetadata(books[0].uuid); got.Custom["pages"].Value != "635" || !strings.Contains(got.Custom["note"].Value, "Ishmael") {
		t.Errorf("Moby Dick's others: %+v", got.Custom)
	}
	checkCalibreIntegrity(t, db)
}

func TestCustomColumnsBookPage(t *testing.T) {
	_, books, _ := customLibrary(t)
	fields, notes := bookCustomFields(books[0].uuid)
	byName := map[string]customField{}
	for _, f := range fields {
		byName[f.Name] = f
	}
	if f := byName["The genre"]; f.Text != "Sea, Classic" || len(f.Links) != 2 || f.Links[0].Href != "/search?q=%23genre%3A%22%3DSea%22" {
		t.Errorf("genre field %+v", f)
	}
	if f := byName["The subseries"]; f.Text != "Whales [2]" {
		t.Errorf("subseries %+v", f)
	}
	if f := byName["The read"]; f.Text != "Yes" {
		t.Errorf("read %+v", f)
	}
	if f := byName["The stars"]; f.Text != "4 stars" {
		t.Errorf("stars %+v", f)
	}
	if _, ok := byName["The comp"]; ok {
		t.Error("composite shown")
	}
	if len(notes) != 1 {
		t.Fatalf("notes %+v", notes)
	}
	var buf strings.Builder
	data := BookPageData{UUID: books[0].uuid, Title: "Moby Dick", CustomFields: fields, CustomNotes: notes}
	if err := templates.ExecuteTemplate(&buf, "book.html", data); err != nil {
		t.Fatal(err)
	}
	page := buf.String()
	for _, bad := range []string{"<script>alert", "onerror", "alert("} {
		if strings.Contains(page, bad) {
			t.Errorf("the page has %q", bad)
		}
	}
	for _, good := range []string{"<b>Ishmael</b>", `href="/search?q=%23genre%3A%22%3DSea%22"`, "Whales [2]"} {
		if !strings.Contains(page, good) {
			t.Errorf("the page lacks %q", good)
		}
	}
	// Emma has no comments: no notes, and no empty fields.
	fields, notes = bookCustomFields(books[1].uuid)
	if len(notes) != 0 || len(fields) != 5 {
		t.Errorf("Emma: %d fields %d notes", len(fields), len(notes))
	}
}
