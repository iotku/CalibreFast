package main

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"mime/multipart"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/iotku/CalibreFast/pkg/opf"
)

// epubWithOPF is a minimal EPUB whose package (of the given version) has a
// title, an author and the given extra metadata XML.
func epubWithOPF(t *testing.T, version, extra string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct{ name, body string }{
		{"mimetype", "application/epub+zip"},
		{"META-INF/container.xml", `<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>`},
		{"OEBPS/content.opf", `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" unique-identifier="uid" version="` + version + `">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
    <dc:title>Series Test</dc:title>
    <dc:creator>Some Author</dc:creator>
    <dc:language>en</dc:language>
    ` + extra + `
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

// seriesImportCases: what a book's OPF says about its series, and what the
// library should hold, as Calibre reads it (ebooks/metadata/opf3.py
// read_series: belongs-to-collection with an id and collection-type series
// or none first, then calibre:series; the index defaults to 1; names have
// their whitespace normalized). An index Calibre would keep but the editor
// can't save (negative, over a million) is taken as 1 too.
var seriesImportCases = []struct {
	name, version, meta string
	series              string // "": no books_series_link
	index               float64
	tags                int
}{
	{"no series", "2.0", ``, "", 1, 0},
	{"series, no index", "2.0", `<meta name="calibre:series" content="Dune"/>`, "Dune", 1, 0},
	{"index 2.5", "2.0", `<meta name="calibre:series_index" content="2.5"/><meta name="calibre:series" content="Dune"/>`, "Dune", 2.5, 0},
	{"index garbage", "2.0", `<meta name="calibre:series" content="Dune"/><meta name="calibre:series_index" content="two"/>`, "Dune", 1, 0},
	{"index negative", "2.0", `<meta name="calibre:series" content="Dune"/><meta name="calibre:series_index" content="-3"/>`, "Dune", 1, 0},
	{"index huge", "2.0", `<meta name="calibre:series" content="Dune"/><meta name="calibre:series_index" content="1e400"/>`, "Dune", 1, 0},
	{"index over a million", "2.0", `<meta name="calibre:series" content="Dune"/><meta name="calibre:series_index" content="99999999"/>`, "Dune", 1, 0},
	{"index NaN", "2.0", `<meta name="calibre:series" content="Dune"/><meta name="calibre:series_index" content="NaN"/>`, "Dune", 1, 0},
	{"index without series", "2.0", `<meta name="calibre:series_index" content="4"/>`, "", 1, 0},
	{"EPUB 3 series", "3.0", `<meta property="belongs-to-collection" id="c1">The Expanse</meta>
		<meta refines="#c1" property="collection-type">series</meta>
		<meta refines="#c1" property="group-position">3</meta>`, "The Expanse", 3, 0},
	{"EPUB 3 untyped collection", "3.0", `<meta property="belongs-to-collection" id="c1">The Expanse</meta>
		<meta refines="#c1" property="group-position">1.5</meta>`, "The Expanse", 1.5, 0},
	{"EPUB 3 set only", "3.0", `<meta property="belongs-to-collection" id="c1">Box Set</meta>
		<meta refines="#c1" property="collection-type">set</meta>`, "", 1, 0},
	{"EPUB 3 garbage position", "3.0", `<meta property="belongs-to-collection" id="c1">The Expanse</meta>
		<meta refines="#c1" property="group-position">third</meta>`, "The Expanse", 1, 0},
	{"EPUB 3 and Calibre disagree", "3.0", `<meta name="calibre:series" content="Calibre Name"/>
		<meta name="calibre:series_index" content="5"/>
		<meta property="belongs-to-collection" id="c1">EPUB Name</meta>
		<meta refines="#c1" property="collection-type">series</meta>
		<meta refines="#c1" property="group-position">2</meta>`, "EPUB Name", 2, 0},
	{"two Calibre series", "2.0", `<meta name="calibre:series" content="First"/><meta name="calibre:series" content="Second"/>
		<meta name="calibre:series_index" content="2"/>`, "First", 2, 0},
	{"two EPUB 3 series", "3.0", `<meta property="belongs-to-collection" id="c1">Box</meta>
		<meta refines="#c1" property="collection-type">set</meta>
		<meta property="belongs-to-collection" id="c2">One</meta>
		<meta refines="#c2" property="group-position">4</meta>
		<meta property="belongs-to-collection" id="c3">Two</meta>
		<meta refines="#c3" property="group-position">7</meta>`, "One", 4, 0},
	{"whitespace-only series", "2.0", `<meta name="calibre:series" content="   "/><meta name="calibre:series_index" content="3"/>`, "", 1, 0},
	{"whitespace-only EPUB 3, then Calibre", "3.0", `<meta property="belongs-to-collection" id="c1">  </meta>
		<meta name="calibre:series" content="Dune"/>`, "Dune", 1, 0},
	{"whitespace in the name", "2.0", "<meta name=\"calibre:series\" content=\"  The   Wheel&#10;of Time \"/>", "The Wheel of Time", 1, 0},
	{"name too long", "2.0", `<meta name="calibre:series" content="` + strings.Repeat("é", 1000) + `"/>`, strings.Repeat("é", opf.MaxSeriesName), 1, 0},
	{"empty subjects", "2.0", `<dc:subject/><dc:subject>  </dc:subject><dc:subject>Fiction</dc:subject>`, "", 1, 1},
}

// checkImportedSeries checks a book's series in metadata.db and in its
// metadata.opf against want.
func checkImportedSeries(t *testing.T, db *sql.DB, uuid, series string, index float64, tags int) {
	t.Helper()
	var gotIndex float64
	var gotSeries sql.NullString
	var path string
	if err := db.QueryRow(`SELECT b.series_index, s.name, b.path FROM books b
		LEFT JOIN books_series_link l ON l.book = b.id LEFT JOIN series s ON s.id = l.series
		WHERE b.uuid = ?`, uuid).Scan(&gotIndex, &gotSeries, &path); err != nil {
		t.Fatal(err)
	}
	// The library still loads, and its pages show the series (the grid's
	// entry, as pages/*.json has it), as does the editor.
	if c, err := buildCatalog(db); err != nil {
		t.Errorf("catalog: %v", err)
	} else if i, ok := c.byUUID[uuid]; !ok {
		t.Errorf("not in the catalog")
	} else if b := c.books[i]; c.seriesNames[b.Series] != series || (series != "" && b.SeriesIndex != index) {
		t.Errorf("catalog: series %q #%v, want %q #%v", c.seriesNames[b.Series], b.SeriesIndex, series, index)
	}
	if em, err := bookEditMetadata(uuid); err != nil {
		t.Errorf("editor: %v", err)
	} else if em.Series != series || (series != "" && em.SeriesIndex != strconv.FormatFloat(index, 'f', -1, 64)) {
		t.Errorf("editor: series %q #%q, want %q #%v", em.Series, em.SeriesIndex, series, index)
	}
	if gotSeries.String != series || gotIndex != index {
		t.Errorf("metadata.db: series %q #%v, want %q #%v", gotSeries.String, gotIndex, series, index)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM books_tags_link l JOIN books b ON b.id = l.book WHERE b.uuid = ?`, uuid).Scan(&n)
	if n != tags {
		t.Errorf("metadata.db: %d tags, want %d", n, tags)
	}
	pkg, err := opf.Load(filepath.Join(baseDir, path, "metadata.opf"))
	if err != nil {
		t.Fatal(err)
	}
	// What Calibre reads from metadata.opf (an OPF 2 file: calibre:series
	// only), and what CalibreFast reads back.
	m := pkg.Metadata
	if got := m.GetMeta("calibre:series"); got != series {
		t.Errorf("metadata.opf: calibre:series %q, want %q", got, series)
	}
	if series != "" {
		if got, want := m.GetMeta("calibre:series_index"), strconv.FormatFloat(index, 'f', -1, 64); got != want {
			t.Errorf("metadata.opf: calibre:series_index %q, want %q", got, want)
		}
	}
	for _, x := range m.Meta {
		if x.Property == "belongs-to-collection" {
			t.Errorf("metadata.opf keeps an EPUB 3 collection: %+v", m.Meta)
		}
	}
	if m.Series != series {
		t.Errorf("metadata.opf read back: series %q, want %q", m.Series, series)
	}
	for _, s := range m.Subjects {
		if strings.TrimSpace(s) == "" {
			t.Errorf("metadata.opf: empty subject in %q", m.Subjects)
		}
	}
}

// Uploading a book (upload.go) keeps the series its file names.
func TestUploadSeries(t *testing.T) {
	db := withTestLibrary(t)
	setupTestAppDB(t)
	t.Cleanup(favNotifyWG.Wait) // news of the series, for those who starred them
	for _, c := range seriesImportCases {
		t.Run(c.name, func(t *testing.T) {
			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			fw, _ := mw.CreateFormFile("books", "Series Test "+c.name+".epub")
			fw.Write(epubWithOPF(t, c.version, c.meta))
			mw.Close()
			form, err := multipart.NewReader(&body, mw.Boundary()).ReadForm(1 << 20)
			if err != nil {
				t.Fatal(err)
			}
			defer form.RemoveAll()
			// Each case its own title, so none is a duplicate of another.
			res := processUploadGroup(form.File["books"], true, placeholdersAsk, nil)
			if res.Error != "" || res.UUID == "" {
				t.Fatalf("upload: %+v", res)
			}
			checkImportedSeries(t, db, res.UUID, c.series, c.index, c.tags)
		})
	}
}

// Taking a book from the watch folder's queue as it is (Accept all) keeps
// the series its file names, as uploading does.
func TestImportQueueSeries(t *testing.T) {
	db := withTestLibrary(t)
	setupTestAppDB(t)
	t.Cleanup(favNotifyWG.Wait)
	origImports, origWrites := imports, allowWrites
	t.Cleanup(func() { imports, allowWrites = origImports, origWrites })
	for _, c := range seriesImportCases {
		t.Run(c.name, func(t *testing.T) {
			w, dir := newTestWatcher(t)
			imports, allowWrites = w.inbox, true
			writeTestFile(t, filepath.Join(dir, "Book.epub"), epubWithOPF(t, c.version, c.meta))
			w.scan()
			w.scan()
			items := w.inbox.list()
			if len(items) != 1 {
				t.Fatalf("%d waiting", len(items))
			}
			// The review page shows the series the file has.
			m := items[0].Merged
			m.FillSeries()
			if m.Series != c.series {
				t.Errorf("queued: series %q, want %q", m.Series, c.series)
			}
			// Distinct titles: not duplicates of each other.
			items[0].Merged.Title = "Queued " + c.name
			uuid, reason := acceptImportTimed(items[0], nil, &acceptTiming{})
			if uuid == "" {
				t.Fatalf("accept: %s", reason)
			}
			checkImportedSeries(t, db, uuid, c.series, c.index, c.tags)
		})
	}
}

// A comic's ComicInfo.xml Series and Number, hostile or not.
func TestComicInfoSeries(t *testing.T) {
	for _, c := range []struct{ series, number, wantSeries, wantIndex string }{
		{"Night Shift", "3", "Night Shift", "3"},
		{"Night Shift", "2.5", "Night Shift", "2.5"},
		{"Night Shift", "", "Night Shift", "1"},
		{"Night Shift", "½", "Night Shift", "1"},
		{"Night Shift", "-1", "Night Shift", "1"},
		{"Night Shift", "1e9", "Night Shift", "1"},
		{"  Night \n Shift ", "4", "Night Shift", "4"},
		{"   ", "4", "", ""},
		{strings.Repeat("x", 5000), "1", strings.Repeat("x", opf.MaxSeriesName), "1"},
	} {
		ci := comicInfo{Series: c.series, Number: c.number}
		m := ci.metadata()
		m.Series, m.SeriesIndex = "", ""
		m.FillSeries()
		if m.Series != c.wantSeries || m.SeriesIndex != c.wantIndex {
			t.Errorf("Series %q Number %q: got %q #%q, want %q #%q", c.series, c.number, m.Series, m.SeriesIndex, c.wantSeries, c.wantIndex)
		}
	}
}
