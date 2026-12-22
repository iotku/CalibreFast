package main

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// titledEPUB is an EPUB with this title and author; extra (any metadata)
// makes otherwise equal books different files.
func titledEPUB(t *testing.T, title, author, extra string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct{ name, body string }{
		{"mimetype", "application/epub+zip"},
		{"META-INF/container.xml", `<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>`},
		{"content.opf", `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>` + title + `</dc:title>
    <dc:creator>` + author + `</dc:creator>
    <dc:language>en</dc:language>
    <dc:description>` + extra + `</dc:description>
  </metadata>
</package>`},
	} {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(f.body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// uploadFiles runs one upload group, as the upload page sends it.
func uploadFiles(t *testing.T, name string, data []byte, override bool) UploadResult {
	t.Helper()
	return uploadFilesChoosing(t, name, data, override, placeholdersAsk)
}

// uploadFilesChoosing is uploadFiles with which placeholders it replaces.
func uploadFilesChoosing(t *testing.T, name string, data []byte, override bool, placeholders string) UploadResult {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("books", name)
	if err != nil {
		t.Fatal(err)
	}
	fw.Write(data)
	mw.Close()
	form, err := multipart.NewReader(&body, mw.Boundary()).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { form.RemoveAll() })
	res := processUploadGroup(form.File["books"], override, placeholders, nil)
	if res.Error != "" {
		t.Fatalf("upload %s: %s", name, res.Error)
	}
	if res.UUID != "" {
		t.Cleanup(func() { uuidPathIndex.Delete(res.UUID); bookMetadataCache.Delete(res.UUID) })
	}
	return res
}

func TestUploadDuplicates(t *testing.T) {
	db := withTestLibrary(t)
	books := func() int {
		var n int
		db.QueryRow(`SELECT COUNT(*) FROM books`).Scan(&n)
		return n
	}
	original := titledEPUB(t, "Dune", "Frank Herbert", "first")
	first := uploadFiles(t, "Dune.epub", original, false)
	if first.UUID == "" || first.Duplicate != nil {
		t.Fatalf("first upload: %+v", first)
	}

	// The same file again: refused, override or not.
	for _, override := range []bool{false, true} {
		res := uploadFiles(t, "Dune (copy).epub", original, override)
		if res.UUID != "" || !res.Duplicate.found() || !res.Duplicate.SameFile() {
			t.Errorf("same file, override %v: %+v", override, res)
		} else if b := res.Duplicate.Books[0]; b.UUID != first.UUID || !b.SameAuthors {
			t.Errorf("same file names %+v", b)
		}
		if len(res.Files) != 1 || res.Files[0] != "Dune (copy).epub" {
			t.Errorf("files to send again: %v", res.Files)
		}
	}

	// Another edition (a different file) of the same title and author:
	// refused unless overridden. Case and spacing don't hide it.
	edition := titledEPUB(t, "dune ", "FRANK  herbert", "second")
	res := uploadFiles(t, "Dune 2.epub", edition, false)
	if res.UUID != "" || !res.Duplicate.found() || res.Duplicate.SameFile() {
		t.Fatalf("other edition: %+v", res)
	}
	if b := res.Duplicate.Books[0]; !b.SameAuthors || b.SameFile || b.Title != "Dune" {
		t.Errorf("other edition names %+v", b)
	}
	if books() != 1 {
		t.Fatalf("%d books after refused uploads", books())
	}
	if res = uploadFiles(t, "Dune 2.epub", edition, true); res.UUID == "" {
		t.Fatalf("override: %+v", res)
	}

	// Same title, another author, another file: a different book.
	if res = uploadFiles(t, "Dune other.epub", titledEPUB(t, "Dune", "Someone Else", "x"), false); res.UUID == "" || res.Duplicate != nil {
		t.Errorf("same title, other author: %+v", res)
	}
	if books() != 3 {
		t.Errorf("%d books, want 3", books())
	}

	// Same title, another author, but a file the library has: a duplicate.
	copyPath := filepath.Join(t.TempDir(), "x.epub")
	writeTestFile(t, copyPath, original)
	check, err := findDuplicates(db, baseDir, "Dune", []string{"Nobody"}, []dupFile{{copyPath, "epub"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Books) != 1 || check.Books[0].UUID != first.UUID || check.Books[0].SameAuthors || !check.Books[0].SameFile {
		t.Errorf("same title, same file: %+v", check)
	}

	// The editor's warning leaves the book itself out.
	check, err = libraryBookDuplicates(db, baseDir, first.UUID)
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Books) != 1 || check.Books[0].UUID == first.UUID || !check.Books[0].SameAuthors {
		t.Errorf("library book's duplicates: %+v", check)
	}
}

func TestApproveRefusesDuplicates(t *testing.T) {
	db := withTestLibrary(t)
	uploadFiles(t, "Dune.epub", titledEPUB(t, "Dune", "Frank Herbert", "first"), false)

	w, dir := newTestWatcher(t)
	second := titledEPUB(t, "Dune", "Frank Herbert", "second")
	// Named unlike its title: in the library it's "Dune.epub", while
	// metadata.db's data.name keeps "Dune 2nd".
	writeTestFile(t, filepath.Join(dir, "Dune 2nd.epub"), second)
	w.scan()
	w.scan()
	it := w.inbox.list()[0]
	if dup := w.inbox.duplicates(it); !dup.found() || dup.SameFile() {
		t.Errorf("queue's duplicate note: %+v", dup)
	}

	meta := metadataFromRequest(ApplyMetadataRequest{Title: "Dune", Creators: "Frank Herbert"})
	_, err := w.inbox.approve(it.ID, meta, false)
	var dup *duplicateError
	if !errors.As(err, &dup) {
		t.Fatalf("approving a duplicate: %v", err)
	}
	if w.inbox.get(it.ID) == nil {
		t.Fatal("a refused book must stay in the queue")
	}
	// Retitled by the admin: no longer a duplicate.
	other := metadataFromRequest(ApplyMetadataRequest{Title: "Dune Messiah", Creators: "Frank Herbert"})
	if check, _ := findDuplicates(db, baseDir, other.Title, other.Creators, w.inbox.dupFiles(it), ""); check.found() {
		t.Errorf("another title: %+v", check)
	}
	bookUUID, err := w.inbox.approve(it.ID, meta, true)
	if err != nil {
		t.Fatalf("override: %v", err)
	}
	t.Cleanup(func() { uuidPathIndex.Delete(bookUUID); bookMetadataCache.Delete(bookUUID) })
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM books WHERE title = 'Dune'`).Scan(&n)
	if n != 2 {
		t.Errorf("%d Dunes, want 2", n)
	}
	// The added file is still found byte for byte.
	if res := uploadFiles(t, "Dune again.epub", second, true); res.UUID != "" || !res.Duplicate.SameFile() {
		t.Errorf("the imported file again: %+v", res)
	}
	calibreFindsFiles(t, db)
}

// calibreFindsFiles fails unless every format in metadata.db is at
// <path>/<data.name>.<format>, where Calibre looks for it.
func calibreFindsFiles(t *testing.T, db *sql.DB) {
	t.Helper()
	rows, err := db.Query(`SELECT b.path, d.name, d.format FROM data d JOIN books b ON b.id = d.book`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var path, name, format string
		if err := rows.Scan(&path, &name, &format); err != nil {
			t.Fatal(err)
		}
		n++
		if p := filepath.Join(baseDir, path, name+"."+strings.ToLower(format)); !exists(p) {
			t.Errorf("Calibre looks for %s, which isn't there", p)
		}
	}
	if n == 0 {
		t.Error("no formats in metadata.db")
	}
}

func TestAddedFilesAreWhereCalibreLooks(t *testing.T) {
	db := withTestLibrary(t)

	// Uploaded under a name unlike its title.
	uploadFiles(t, "dune_scan_v2.epub", titledEPUB(t, "Dune", "Frank Herbert", ""), false)

	// From the import queue, two formats, retitled by the admin.
	w, dir := newTestWatcher(t)
	writeTestFile(t, filepath.Join(dir, "Book 2nd.epub"), titledEPUB(t, "Emma", "Jane Austen", ""))
	writeTestFile(t, filepath.Join(dir, "Book 2nd.pdf"), []byte("%PDF-1.4 not really"))
	w.scan()
	w.scan()
	it := w.inbox.list()[0]
	meta := metadataFromRequest(ApplyMetadataRequest{Title: "Emma: A Novel", Creators: "Jane Austen"})
	u, err := w.inbox.approve(it.ID, meta, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { uuidPathIndex.Delete(u); bookMetadataCache.Delete(u) })

	// A folder already where the next book's would go, which metadata.db
	// doesn't know: it's moved aside, kept, and the book gets its own.
	// (The next book is id 3 in a fresh library.)
	stray := filepath.Join(baseDir, "Jane Austen", "Persuasion (3)")
	writeTestFile(t, filepath.Join(stray, "Persuasion.epub"), []byte("in the way"))
	uploadFiles(t, "p.epub", titledEPUB(t, "Persuasion", "Jane Austen", ""), false)
	var name string
	db.QueryRow(`SELECT d.name FROM data d JOIN books b ON b.id = d.book WHERE b.title = 'Persuasion'`).Scan(&name)
	if name != "Persuasion" {
		t.Errorf("data.name after a clash: %q", name)
	}
	if got, _ := filepath.Glob(stray + " (stray *)/Persuasion.epub"); len(got) != 1 {
		t.Errorf("the stray folder's file wasn't kept aside: %v", got)
	}

	calibreFindsFiles(t, db)
}

// The queue's list doesn't wait for duplicate checks: it says which books
// are still being checked, and a later poll has the result.
func TestImportQueueChecksDuplicatesInTheBackground(t *testing.T) {
	withTestLibrary(t)
	uploadFiles(t, "Dune.epub", titledEPUB(t, "Dune", "Frank Herbert", "first"), false)
	w, dir := newTestWatcher(t)
	writeTestFile(t, filepath.Join(dir, "Dune 2nd.epub"), titledEPUB(t, "Dune", "Frank Herbert", "second"))
	w.scan()
	w.scan()
	origImports := imports
	imports = w.inbox
	t.Cleanup(func() { imports = origImports })

	list := func() importSummary {
		t.Helper()
		rec := httptest.NewRecorder()
		importQueueHandler(rec, httptest.NewRequest("GET", "/api/imports", nil))
		var q importQueue
		if err := json.Unmarshal(rec.Body.Bytes(), &q); err != nil || len(q.Items) != 1 {
			t.Fatalf("queue: %s", rec.Body)
		}
		return q.Items[0]
	}
	if s := list(); !s.Checking || s.Duplicate != nil {
		t.Fatalf("first list: checking %v, duplicate %+v", s.Checking, s.Duplicate)
	}
	it := w.inbox.list()[0]
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok, _ := w.inbox.cachedDuplicates(it); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the background check never finished")
		}
	}
	if s := list(); s.Checking || !s.Duplicate.found() {
		t.Errorf("after the check: checking %v, duplicate %+v", s.Checking, s.Duplicate)
	}

	// The library changing (a mass import adds a book): the list keeps
	// showing the result, not "checking", while it's checked again.
	checked, _, _ := w.inbox.cachedDuplicates(it)
	libraryCatalog.Store(newCatalog())
	t.Cleanup(func() { libraryCatalog.Store(nil) })
	if _, _, stale := w.inbox.cachedDuplicates(it); !stale {
		t.Error("not stale after a library change")
	}
	if s := list(); s.Checking || !s.Duplicate.found() {
		t.Errorf("after a library change: checking %v, duplicate %+v", s.Checking, s.Duplicate)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if c, _, stale := w.inbox.cachedDuplicates(it); !stale {
			if c == checked {
				t.Error("not checked again")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the background recheck never finished")
		}
	}
	// Its review page checks afresh.
	libraryCatalog.Store(nil)
	if c := w.inbox.recheckDuplicates(it); c == checked || !c.found() {
		t.Errorf("recheck: %+v", c)
	}
}

// The metadata editor checks again as the title and authors are edited:
// changed to another book's, they're a possible duplicate before applying.
func TestEditorRechecksDuplicates(t *testing.T) {
	db := withTestLibrary(t)
	dune := uploadFiles(t, "Dune.epub", titledEPUB(t, "Dune", "Herbert, Frank", "a"), false)
	other := uploadFiles(t, "Other.epub", titledEPUB(t, "Something Else", "Someone", "b"), false)
	if dune.UUID == "" || other.UUID == "" {
		t.Fatalf("uploads: %+v %+v", dune, other)
	}
	var stored string
	if err := db.QueryRow(`SELECT name FROM authors WHERE name LIKE 'Herbert%'`).Scan(&stored); err != nil || stored != "Herbert| Frank" {
		t.Fatalf("author stored as %q (%v)", stored, err)
	}

	ask := func(title, creators string) (int, duplicateCheck) {
		q := url.Values{"title": {title}, "creators": {creators}}
		r := httptest.NewRequest("GET", "/book/edit/"+other.UUID+"/duplicates?"+q.Encode(), nil)
		r.SetPathValue("uuid", other.UUID)
		w := httptest.NewRecorder()
		bookDuplicatesHandler(w, r)
		var c duplicateCheck
		if w.Code == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
				t.Fatal(err)
			}
		}
		return w.Code, c
	}

	// As it is: none.
	if code, c := ask("Something Else", "Someone"); code != 200 || len(c.Books) != 0 {
		t.Errorf("unchanged: %d %+v", code, c)
	}
	// Edited to Dune by the same author (the comma form, as the field holds it).
	if code, c := ask(" dune ", "Herbert, Frank"); code != 200 || len(c.Books) != 1 || c.Books[0].UUID != dune.UUID || !c.Books[0].SameAuthors {
		t.Errorf("edited to Dune: %d %+v", code, c)
	} else if len(c.Books[0].Authors) != 1 || c.Books[0].Authors[0] != "Herbert, Frank" {
		t.Errorf("authors shown as %q", c.Books[0].Authors)
	}
	// Same title, other author, different file: not a duplicate.
	if code, c := ask("Dune", "Someone"); code != 200 || len(c.Books) != 0 {
		t.Errorf("same title, other author: %d %+v", code, c)
	}
	// The book itself is never its own duplicate.
	r := httptest.NewRequest("GET", "/book/edit/"+dune.UUID+"/duplicates?title=Dune&creators=Herbert%2C+Frank", nil)
	r.SetPathValue("uuid", dune.UUID)
	w := httptest.NewRecorder()
	bookDuplicatesHandler(w, r)
	if !strings.Contains(w.Body.String(), `"books":[]`) {
		t.Errorf("own values: %s", w.Body.String())
	}
	// No such book.
	r = httptest.NewRequest("GET", "/book/edit/nope/duplicates?title=Dune", nil)
	r.SetPathValue("uuid", "nope")
	w = httptest.NewRecorder()
	bookDuplicatesHandler(w, r)
	if w.Code != 404 {
		t.Errorf("unknown book: %d", w.Code)
	}
}

// An import's review page checks again as its title and authors are edited.
func TestImportRechecksDuplicates(t *testing.T) {
	withTestLibrary(t)
	original := titledEPUB(t, "Dune", "Herbert, Frank", "first")
	dune := uploadFiles(t, "Dune.epub", original, false)
	w, dir := newTestWatcher(t)
	writeTestFile(t, filepath.Join(dir, "Mystery.epub"), titledEPUB(t, "Mystery", "Nobody", "second"))
	writeTestFile(t, filepath.Join(dir, "Copy.epub"), original)
	w.scan()
	w.scan()
	origImports := imports
	imports = w.inbox
	t.Cleanup(func() { imports = origImports })
	var mystery, copied *pendingImport
	for _, it := range w.inbox.list() {
		switch it.Merged.Title {
		case "Mystery":
			mystery = it
		case "Dune":
			copied = it
		}
	}
	if mystery == nil || copied == nil {
		t.Fatalf("queue: %+v", w.inbox.list())
	}

	ask := func(id, title, creators string) (int, duplicateCheck) {
		t.Helper()
		q := url.Values{"title": {title}, "creators": {creators}}
		r := httptest.NewRequest("GET", "/import/"+id+"/duplicates?"+q.Encode(), nil)
		r.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		importDuplicatesHandler(rec, r)
		var c duplicateCheck
		if rec.Code == 200 {
			if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, c
	}

	if code, c := ask(mystery.ID, "Mystery", "Nobody"); code != 200 || len(c.Books) != 0 {
		t.Errorf("as its files say: %d %+v", code, c)
	}
	if code, c := ask(mystery.ID, "dune", "Herbert, Frank"); code != 200 || len(c.Books) != 1 || c.Books[0].UUID != dune.UUID || !c.Books[0].SameAuthors || c.Books[0].SameFile {
		t.Errorf("edited to Dune: %d %+v", code, c)
	}
	// An identical file is found under the title it has in the library.
	if code, c := ask(copied.ID, "Dune", "Someone Else"); code != 200 || len(c.Books) != 1 || !c.Books[0].SameFile {
		t.Errorf("identical file: %d %+v", code, c)
	}
	if code, _ := ask("nope", "Dune", ""); code != 404 {
		t.Errorf("unknown import: %d", code)
	}
}

// Main titles match (before a ":"), but another edition or subtitle is
// another book: in metadata.db and in the in-memory index alike.
func TestDuplicatesBySubtitleAndEdition(t *testing.T) {
	db := withTestLibrary(t)
	for i, title := range []string{"Linnet: A Romance", "Dune (2nd Edition)", "Dune: Part One"} {
		if res := uploadFiles(t, fmt.Sprintf("%d.epub", i), titledEPUB(t, title, "Frank Herbert", title), true); res.UUID == "" {
			t.Fatalf("upload %q: %+v", title, res)
		}
	}
	cat, err := buildCatalog(db)
	if err != nil {
		t.Fatal(err)
	}
	orig := libraryCatalog.Load()
	libraryCatalog.Store(cat)
	t.Cleanup(func() { libraryCatalog.Store(orig) })
	idx := currentDupIndex()

	for _, c := range []struct {
		title string
		want  []string // titles found as likely duplicates
	}{
		{"Linnet", []string{"Linnet: A Romance"}},
		{"linnet: a romance", []string{"Linnet: A Romance"}},
		{"Linnet: A Novel", nil},
		{"Dune", []string{"Dune (2nd Edition)", "Dune: Part One"}},
		{"Dune, Second Edition", []string{"Dune (2nd Edition)", "Dune: Part One"}},
		{"Dune (3rd Edition)", []string{"Dune: Part One"}},
		{"Dune: Part Two", []string{"Dune (2nd Edition)"}},
		{"Dune Messiah", nil},
	} {
		sql, err := findDuplicates(db, baseDir, c.title, []string{"Frank Herbert"}, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		mem, err := idx.find(baseDir, c.title, []string{"Frank Herbert"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for name, check := range map[string]*duplicateCheck{"metadata.db": sql, "index": mem} {
			var got []string
			for _, b := range check.Books {
				if b.SameAuthors {
					got = append(got, b.Title)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("%s: %q found %q, want %q", name, c.title, got, c.want)
			}
		}
	}
}

// Adding a book checks it against the catalog's title index only while that
// is metadata.db as it is: books added since it was read are found too, and
// once something else has written to metadata.db, metadata.db is asked.
func TestLibraryDuplicatesFromIndex(t *testing.T) {
	db := withTestLibrary(t)
	db.SetMaxOpenConns(1) // as calibreDB is: data_version is per connection
	uploadFiles(t, "Dune.epub", titledEPUB(t, "Dune", "Frank Herbert", "first"), false)
	c, err := buildCatalog(db)
	if err != nil {
		t.Fatal(err)
	}
	libraryCatalog.Store(c)
	snapshots.Lock()
	origEnabled, origStale, origBaseline := snapshots.enabled, snapshots.stale, snapshots.baseline
	snapshots.Unlock()
	t.Cleanup(func() {
		libraryCatalog.Store(nil)
		addedBookIDs.Clear()
		snapshots.Lock()
		snapshots.enabled, snapshots.stale, snapshots.baseline = origEnabled, origStale, origBaseline
		snapshots.Unlock()
	})
	if err := trackLibraryChanges(); err != nil {
		t.Fatal(err)
	}
	snapshots.Lock()
	if snapshots.timer != nil {
		snapshots.timer.Stop()
	}
	snapshots.Unlock()

	// Added after the catalog was read, which isn't told (as a mass import).
	uploadFiles(t, "Emma.epub", titledEPUB(t, "Emma", "Jane Austen", ""), false)
	catalogQueue.Lock()
	catalogQueue.ops = nil
	catalogQueue.Unlock()
	if _, ok := c.byUUID[func() string {
		var u string
		db.QueryRow(`SELECT uuid FROM books WHERE title = 'Emma'`).Scan(&u)
		return u
	}()]; ok {
		t.Fatal("Emma is in the catalog")
	}

	for _, tc := range []struct {
		title, author string
		found         bool
	}{{"Dune", "Frank Herbert", true}, {"emma", "Jane Austen", true}, {"Persuasion", "Jane Austen", false}} {
		check, ok, err := indexedDuplicates(baseDir, tc.title, []string{tc.author}, nil)
		if err != nil || !ok {
			t.Fatalf("%s: index not used: %v", tc.title, err)
		}
		if check.found() != tc.found {
			t.Errorf("%s: found %v", tc.title, check.found())
		}
		fromDB, _ := findDuplicates(db, baseDir, tc.title, []string{tc.author}, nil, "")
		a, _ := json.Marshal(fromDB)
		b, _ := json.Marshal(check)
		if string(a) != string(b) {
			t.Errorf("%s:\n db    %s\n index %s", tc.title, a, b)
		}
	}

	// Calibre desktop renames a book: the index no longer answers.
	other, err := sql.Open("sqlite3_calibre", calibreDSN(filepath.Join(baseDir, "metadata.db"), false))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	mustExec(t, other, `UPDATE books SET title = 'Persuasion' WHERE title = 'Emma'`)
	if _, ok, _ := indexedDuplicates(baseDir, "Persuasion", []string{"Jane Austen"}, nil); ok {
		t.Error("the index answered after another program wrote to metadata.db")
	}
	if check, err := libraryDuplicates(baseDir, "Persuasion", []string{"Jane Austen"}, nil); err != nil || !check.found() {
		t.Errorf("Persuasion not found in metadata.db: %v", err)
	}
}
