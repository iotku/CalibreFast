package main

import (
	"archive/zip"
	"bytes"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// testComicInfo is a ComicInfo.xml with everything a book takes from it,
// and markup in its summary that must stay text.
const testComicInfo = `<?xml version="1.0"?>
<ComicInfo xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <Title>The Cutting Room</Title>
  <Series>Night Shift</Series>
  <Number>3</Number>
  <Summary>A &lt;b&gt;bold&lt;/b&gt; start &amp; more.

Second paragraph.</Summary>
  <Year>2019</Year>
  <Month>7</Month>
  <Writer>Ann Writer, Bo Penner</Writer>
  <Publisher>Inkwell</Publisher>
  <LanguageISO>en</LanguageISO>
  <Manga>YesAndRightToLeft</Manga>
</ComicInfo>`

// Pages out of byte order: "2.jpg" (tall) comes before "10.jpg" (wide) as
// the reader orders them, and is the cover.
func testComicFiles(t *testing.T) [][2]string {
	t.Helper()
	return [][2]string{
		{"pages/10.jpg", string(testJPEG(t, 60, 20, 90))},
		{"ComicInfo.xml", testComicInfo},
		{"pages/2.jpg", string(testJPEG(t, 20, 60, 90))},
		{"__MACOSX/pages/._1.jpg", "not a page"},
		{"notes/ComicInfo.xml", "<ComicInfo><Title>Not this one</Title></ComicInfo>"},
	}
}

func testCBZ(t *testing.T, files [][2]string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, f := range files {
		w, err := zw.Create(f[0])
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(f[1]))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func checkComicMeta(t *testing.T, what string, m *UploadedBookMeta) {
	t.Helper()
	m.FillSeries()
	if m.Title != "The Cutting Room" || m.Series != "Night Shift" || m.SeriesIndex != "3" ||
		!slices.Equal(m.Creators, []string{"Ann Writer", "Bo Penner"}) || m.Publisher != "Inkwell" ||
		m.Date != "2019-07-01" || !slices.Equal(m.Languages, []string{"en"}) || !slices.Equal(m.Subjects, []string{"Manga"}) {
		t.Errorf("%s: %+v", what, m.OPFMetadata)
	}
	if want := "<p>A &lt;b&gt;bold&lt;/b&gt; start &amp; more.</p><p>Second paragraph.</p>"; m.Description != want {
		t.Errorf("%s: description %q, want %q", what, m.Description, want)
	}
}

// readBookMeta reads a comic's ComicInfo.xml, from a zip or a RAR, whatever
// its extension says.
func TestComicMetadata(t *testing.T) {
	dir := t.TempDir()
	files := testComicFiles(t)
	for name, data := range map[string][]byte{
		"a.cbz":       testCBZ(t, files),
		"b.cbr":       makeRAR(t, files),
		"zip-as.cbr":  testCBZ(t, files),
		"rar-as.cbz":  makeRAR(t, files),
		"none.cbz":    testCBZ(t, [][2]string{{"1.jpg", string(tinyJPEG)}}),
		"broken.cbz":  []byte("neither zip nor rar"),
		"bigInfo.cbz": testCBZ(t, [][2]string{{"ComicInfo.xml", "<ComicInfo><Title>" + strings.Repeat("x", comicInfoMaxBytes) + "</Title></ComicInfo>"}}),
	} {
		writeTestFile(t, filepath.Join(dir, name), data)
	}
	for _, name := range []string{"a.cbz", "b.cbr", "zip-as.cbr", "rar-as.cbz"} {
		m := readBookMeta(filepath.Join(dir, name), name)
		if want := strings.TrimPrefix(filepath.Ext(name), "."); m.Format != want {
			t.Errorf("%s: format %q", name, m.Format)
		}
		checkComicMeta(t, name, m)
	}
	// Without ComicInfo.xml, or one too large to read: nothing, and the
	// file's name stands in (mergeMeta).
	for _, name := range []string{"none.cbz", "broken.cbz", "bigInfo.cbz"} {
		m := readBookMeta(filepath.Join(dir, name), name)
		if m.Title != "" || m.Format != "cbz" || m.FileName != name {
			t.Errorf("%s: %+v", name, m)
		}
		if merged := mergeMeta([]*UploadedBookMeta{m}); merged.Title != strings.TrimSuffix(name, ".cbz") {
			t.Errorf("%s: merged title %q", name, merged.Title)
		}
	}

	// A comic with no title is named by its series and number, as Calibre does.
	ci := comicInfo{Series: "Night Shift", Number: "4"}
	if m := ci.metadata(); m.Title != "Night Shift #4" {
		t.Errorf("untitled: %q", m.Title)
	}
}

// The cover is the first page in the reader's order, from a zip or a RAR;
// names that climb out of the archive are never pages.
func TestComicCover(t *testing.T) {
	dir := t.TempDir()
	files := append(testComicFiles(t), [2]string{"../0.jpg", string(testJPEG(t, 50, 50, 90))})
	for _, name := range []string{"a.cbz", "b.cbr"} {
		p := filepath.Join(dir, name)
		if name == "a.cbz" {
			writeTestFile(t, p, testCBZ(t, files))
		} else {
			writeTestFile(t, p, makeRAR(t, files))
		}
		data, err := readComicCover(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		img, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil || img.Width != 20 || img.Height != 60 {
			t.Errorf("%s: cover %dx%d (%v), want the tall 2.jpg", name, img.Width, img.Height, err)
		}
	}
	empty := filepath.Join(dir, "empty.cbz")
	writeTestFile(t, empty, testCBZ(t, [][2]string{{"ComicInfo.xml", testComicInfo}}))
	if _, err := readComicCover(empty); err == nil {
		t.Error("a comic without pages has a cover")
	}
}

func TestNaturalLess(t *testing.T) {
	names := []string{"p10.jpg", "P2.jpg", "p1.jpg", "p02.jpg", "a/1.jpg", "p1b.jpg"}
	sort.Slice(names, func(i, j int) bool { return naturalLess(names[i], names[j]) })
	if want := []string{"a/1.jpg", "p1.jpg", "p1b.jpg", "P2.jpg", "p02.jpg", "p10.jpg"}; !slices.Equal(names, want) {
		t.Errorf("%v, want %v", names, want)
	}
}

// coverDims is the size of the book's cover.jpg.
func coverDims(t *testing.T, path string) (int, int) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := jpeg.DecodeConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	return c.Width, c.Height
}

// An uploaded CBZ or CBR is added with ComicInfo.xml's metadata and its
// first page as the cover.
func TestUploadComics(t *testing.T) {
	db := withTestLibrary(t)
	files := testComicFiles(t)
	for _, up := range []struct {
		name string
		data []byte
	}{{"night-shift-3.cbz", testCBZ(t, files)}, {"night-shift-3.cbr", makeRAR(t, files)}} {
		res := uploadFiles(t, up.name, up.data, true)
		if res.UUID == "" {
			t.Fatalf("%s: %+v", up.name, res)
		}
		var title, path, series string
		var index float64
		var hasCover bool
		if err := db.QueryRow(`SELECT b.title, b.path, b.has_cover, b.series_index, s.name FROM books b
			JOIN books_series_link l ON l.book = b.id JOIN series s ON s.id = l.series WHERE b.uuid = ?`, res.UUID).
			Scan(&title, &path, &hasCover, &index, &series); err != nil {
			t.Fatalf("%s: %v", up.name, err)
		}
		if title != "The Cutting Room" || series != "Night Shift" || index != 3 || !hasCover {
			t.Errorf("%s: %q, %q #%v, cover %v", up.name, title, series, index, hasCover)
		}
		var authors, tags int
		db.QueryRow(`SELECT COUNT(*) FROM books_authors_link l JOIN books b ON b.id = l.book WHERE b.uuid = ?`, res.UUID).Scan(&authors)
		db.QueryRow(`SELECT COUNT(*) FROM books_tags_link l JOIN books b ON b.id = l.book JOIN tags t ON t.id = l.tag
			WHERE b.uuid = ? AND t.name = 'Manga'`, res.UUID).Scan(&tags)
		if authors != 2 || tags != 1 {
			t.Errorf("%s: %d authors, manga tag %d", up.name, authors, tags)
		}
		ext := strings.TrimPrefix(filepath.Ext(up.name), ".")
		var format string
		db.QueryRow(`SELECT d.format FROM data d JOIN books b ON b.id = d.book WHERE b.uuid = ?`, res.UUID).Scan(&format)
		if format != strings.ToUpper(ext) {
			t.Errorf("%s: format %q", up.name, format)
		}
		if w, h := coverDims(t, filepath.Join(baseDir, path, "cover.jpg")); w >= h {
			t.Errorf("%s: cover %dx%d, want the first page (tall)", up.name, w, h)
		}
	}
}

// A CBR (and a CBZ) from the watch folder waits with its ComicInfo.xml's
// metadata and its first page as cover, and an editor can read it in the
// import review's Show Book: /import/{id}/comic/{format}, as a zip.
func TestWatchFolderTakesComics(t *testing.T) {
	setupTestAppDB(t)
	origCache := cacheDir
	cacheDir = t.TempDir()
	t.Cleanup(func() { cacheDir = origCache })
	w, dir := newTestWatcher(t)
	origImports, origWrites := imports, allowWrites
	imports, allowWrites = w.inbox, true
	t.Cleanup(func() { imports, allowWrites = origImports, origWrites })

	files := testComicFiles(t)
	cbz := testCBZ(t, files)
	writeTestFile(t, filepath.Join(dir, "Night Shift 3.cbr"), makeRAR(t, files))
	writeTestFile(t, filepath.Join(dir, "zipped", "Other.CBZ"), cbz)
	w.scan()
	if n := w.scan(); n != 2 {
		t.Fatalf("took %d comics, want 2", n)
	}

	editor, _ := createUser("comiceditor", "correct horse battery", true)
	reader, _ := createUser("comicreader", "correct horse battery", false)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /import/{id}/comic/{format}", requireEditor(importComicHandler))

	for _, it := range w.inbox.list() {
		if len(it.Files) != 1 {
			t.Fatalf("%+v", it.Files)
		}
		f := it.Files[0]
		if f.Format != "cbr" && f.Format != "cbz" {
			t.Errorf("format %q", f.Format)
		}
		meta := it.Merged
		meta.FillSeries()
		if meta.Title != "The Cutting Room" || meta.Series != "Night Shift" || meta.SeriesIndex != "3" {
			t.Errorf("%s: %+v", f.Name, meta.OPFMetadata)
		}
		// The cover, as the queue takes it.
		if !extractImportCover(w.inbox.itemDir(it.ID), it.Files) {
			t.Fatalf("%s: no cover", f.Name)
		}
		if cw, ch := coverDims(t, filepath.Join(w.inbox.itemDir(it.ID), "cover.jpg")); cw >= ch {
			t.Errorf("%s: cover %dx%d, want the first page", f.Name, cw, ch)
		}

		path := "/import/" + it.ID + "/comic/" + f.Format
		if rec := call(t, mux, reader, "GET", path, ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s for a reader: %d", path, rec.Code)
		}
		if rec := call(t, mux, nil, "GET", path, ""); rec.Code == http.StatusOK {
			t.Errorf("%s for nobody: %d", path, rec.Code)
		}
		rec := call(t, mux, editor, "GET", path, "")
		if rec.Code != http.StatusOK || !bytes.HasPrefix(rec.Body.Bytes(), []byte("PK\x03\x04")) {
			t.Fatalf("%s: %d %q", path, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Content-Type") != "application/vnd.comicbook+zip" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s headers: %v", path, rec.Header())
		}
		if f.Format == "cbz" && !bytes.Equal(rec.Body.Bytes(), cbz) {
			t.Error("a CBZ is served as it is")
		}
		if f.Format == "cbr" {
			names := zipNames(t, writeTemp(t, rec.Body.Bytes()))
			slices.Sort(names)
			if want := []string{"ComicInfo.xml", "notes/ComicInfo.xml", "pages/10.jpg", "pages/2.jpg"}; !slices.Equal(names, want) {
				t.Errorf("repacked: %v", names)
			}
			if cached, _ := filepath.Glob(filepath.Join(cacheDir, "converted", "import-"+it.ID+".cbr.*.cbz")); len(cached) != 1 {
				t.Errorf("cache: %v", cached)
			}
		}
		other := map[string]string{"cbr": "cbz", "cbz": "cbr"}[f.Format]
		for _, p := range []string{"/import/" + it.ID + "/comic/" + other, "/import/" + it.ID + "/comic/epub", "/import/nope/comic/cbz"} {
			if rec := call(t, mux, editor, "GET", p, ""); rec.Code != http.StatusNotFound {
				t.Errorf("%s: %d", p, rec.Code)
			}
		}
		if got := previewReadLink("import", it.ID, []string{f.Format}); got != "/read-comic?import="+it.ID+"&format="+f.Format+"&preview=1" {
			t.Errorf("Show Book: %q", got)
		}
	}
}

func writeTemp(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x.zip")
	writeTestFile(t, p, data)
	return p
}
