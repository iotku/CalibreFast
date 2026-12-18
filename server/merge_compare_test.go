package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/iotku/CalibreFast/pkg/bookdiff"
)

// compareTestEPUB is an EPUB's bytes with these spine documents.
func compareTestEPUB(t *testing.T, docs ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x.epub")
	writeISBNTestEPUB(t, p, `<dc:title>T</dc:title>`, docs)
	return readFile(t, p)
}

// setEPUB replaces a test book's EPUB (every test book has one).
func setEPUB(t *testing.T, b testBook, title, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(baseDir, b.path, title+".epub"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMergeCompare(t *testing.T) {
	origWrites := allowWrites
	allowWrites = true
	t.Cleanup(func() { allowWrites = origWrites })
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	b := addOPFTestBook(t, db, "Alpha copy", []string{"Ann"}, nil, nil)
	// Book text is hostile: it must come out as text.
	setEPUB(t, a, "Alpha", compareTestEPUB(t, "<p>It was a cold day &lt;script&gt;x</p>", "<p>The end.</p>"))
	setEPUB(t, b, "Alpha copy", compareTestEPUB(t, "<p>It was a warm day &lt;script&gt;x</p>", "<p>The end.</p>"))
	addFormat(t, a, "Alpha", "pdf", "PDF one")
	addFormat(t, b, "Alpha copy", "pdf", "PDF two")

	// The merge page: a verdict for B's EPUB, against A's (chosen).
	books, err := loadMergeBooks([]string{a.uuid, b.uuid})
	if err != nil {
		t.Fatal(err)
	}
	d := newMergePageData(books, a.uuid, "", nil)
	byExt := map[string]mergeFormatView{}
	for _, v := range d.Formats {
		byExt[v.Ext] = v
	}
	epub := byExt["epub"]
	if c := epub.Choices[0]; c.Verdict != "" || c.Compare != "" {
		t.Errorf("chosen file has a verdict: %+v", c)
	}
	c := epub.Choices[1]
	if !strings.HasPrefix(c.Verdict, "Text differs: 1 change") || c.Against != "A" || !strings.HasPrefix(c.Compare, "/book/merge/compare?") {
		t.Errorf("B's epub: %+v", c)
	}
	var tags []string
	for _, tg := range c.Tags {
		tags = append(tags, tg.Text)
	}
	if strings.Join(tags, "|") != "Text differs from A" {
		t.Errorf("B's epub tags %q", tags)
	}
	if pc := byExt["pdf"].Choices[1]; pc.Verdict != "" || pc.Compare == "" {
		t.Errorf("B's pdf: %+v", pc)
	}
	// With B chosen, A's link still puts A (first on the merge page) on
	// the left.
	for _, v := range newMergePageData(books, b.uuid, "", nil).Formats {
		if v.Ext != "epub" {
			continue
		}
		c := v.Choices[0]
		u, _ := url.Parse(c.Compare)
		if q := u.Query(); q.Get("a") != a.uuid || q.Get("b") != b.uuid || q.Get("la") != "A" || q.Get("lb") != "B" || c.Against != "B" {
			t.Errorf("A's epub against B: %+v", c)
		}
	}

	editor, _ := createUser("compareadmin", "correct horse battery", true)
	reader, _ := createUser("comparereader", "correct horse battery", false)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /book/merge/compare", requireEditor(comparePage))
	mux.HandleFunc("GET /book/merge/compare/cover", requireEditor(compareCoverHandler))
	mux.HandleFunc("POST /book/merge/compare/text", requireEditor(compareTextHandler))

	rec := call(t, mux, editor, "GET", c.Compare, "")
	if rec.Code != 200 {
		t.Fatalf("compare page: %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, want := range []string{"Text differs: 1 change", `<del class="bc-del" title="Only in A">cold</del>`, `<ins class="bc-ins" title="Only in B">warm</ins>`, `<span class="pill diff-tag diff-tag--differs"`, "&lt;script&gt;x"} {
		if !strings.Contains(body, want) {
			t.Errorf("compare page lacks %q", want)
		}
	}
	if strings.Contains(body, "<script>x") {
		t.Error("book text not escaped")
	}

	pdf := call(t, mux, editor, "GET", byExt["pdf"].Choices[1].Compare, "")
	if pdf.Code != 200 || !strings.Contains(pdf.Body.String(), `id="bc-pdf-text"`) {
		t.Errorf("pdf page: %d", pdf.Code)
	}

	q := func(v url.Values) string { return "/book/merge/compare?" + v.Encode() }
	for path, want := range map[string]int{
		q(url.Values{"a": {a.uuid}, "b": {b.uuid}, "format": {"mobi"}}):                                 http.StatusBadRequest,
		q(url.Values{"a": {a.uuid}, "b": {"00000000-0000-0000-0000-000000000000"}, "format": {"epub"}}): http.StatusNotFound,
		q(url.Values{"a": {a.uuid}, "b": {"../etc"}, "format": {"epub"}}):                               http.StatusBadRequest,
		q(url.Values{"a": {a.uuid}, "b": {"new"}, "import": {"x"}, "format": {"epub"}}):                 http.StatusNotFound,
	} {
		if rec := call(t, mux, editor, "GET", path, ""); rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
	for _, u := range []*User{reader, nil} {
		if rec := call(t, mux, u, "GET", c.Compare, ""); rec.Code == 200 {
			t.Errorf("user %v compared books", u)
		}
	}

	// The text of two PDFs, as the browser reads it.
	rec = call(t, mux, editor, "POST", "/book/merge/compare/text", `{"a":[{"label":"Page 1","text":"one two three"}],"b":[{"label":"Page 1","text":"one 2 three"}]}`)
	var td struct {
		Changes int `json:"changes"`
		Hunks   []struct {
			LabelB string `json:"labelB"`
		} `json:"hunks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &td); rec.Code != 200 || err != nil || td.Changes != 1 || len(td.Hunks) != 1 || td.Hunks[0].LabelB != "Page 1" {
		t.Errorf("text: %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, mux, editor, "GET", "/book/merge/compare/text", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET text: %d", rec.Code)
	}
}

// Texts too far apart to line up word by word still list the words only
// one has (here a word split in two by bad formatting), escaped.
func TestMergeCompareTooDifferent(t *testing.T) {
	origWrites := allowWrites
	allowWrites = true
	t.Cleanup(func() { allowWrites = origWrites })
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Beta", []string{"Ann"}, nil, nil)
	b := addOPFTestBook(t, db, "Beta copy", []string{"Ann"}, nil, nil)
	var ta, tb strings.Builder
	n := bookdiff.DefaultTextOptions.MaxEdits
	for i := range n {
		fmt.Fprintf(&ta, "w%d beautiful &lt;b&gt; ", i)
		fmt.Fprintf(&tb, "w%d beau tiful &lt;b&gt; ", (i*7)%n)
	}
	setEPUB(t, a, "Beta", compareTestEPUB(t, "<p>"+ta.String()+"</p>", "<p>The end.</p>"))
	setEPUB(t, b, "Beta copy", compareTestEPUB(t, "<p>"+tb.String()+"</p>", "<p>The end.</p>"))

	editor, _ := createUser("compareadmin2", "correct horse battery", true)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /book/merge/compare", requireEditor(comparePage))
	path := "/book/merge/compare?" + url.Values{"a": {a.uuid}, "b": {b.uuid}, "format": {"epub"}}.Encode()
	rec := call(t, mux, editor, "GET", path, "")
	if rec.Code != 200 {
		t.Fatalf("compare page: %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, want := range []string{"Too different to compare word by word", "More in A", `<del class="bc-del">beautiful</del>`, `<ins class="bc-ins">beau</ins>`, `<ins class="bc-ins">tiful</ins>`, fmt.Sprintf("×%d", n)} {
		if !strings.Contains(body, want) {
			t.Errorf("compare page lacks %q", want)
		}
	}
	if strings.Contains(body, "<b>") {
		t.Error("book text not escaped")
	}
}

// withTOC is an EPUB's bytes with its first document renamed toc.xhtml.
func withTOC(t *testing.T, epub string) string {
	t.Helper()
	zr, err := zip.NewReader(strings.NewReader(epub), int64(len(epub)))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		rc.Close()
		name := strings.Replace(f.Name, "Text/doc da.xhtml", "toc.xhtml", 1)
		data = bytes.Replace(data, []byte("Text/doc%20da.xhtml"), []byte("toc.xhtml"), 1)
		w, _ := zw.Create(name)
		w.Write(data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// A table of contents that differs is left out of the text, and the page
// says so.
func TestMergeCompareSkipsTOC(t *testing.T) {
	origWrites := allowWrites
	allowWrites = true
	t.Cleanup(func() { allowWrites = origWrites })
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Gamma", []string{"Ann"}, nil, nil)
	b := addOPFTestBook(t, db, "Gamma copy", []string{"Ann"}, nil, nil)
	setEPUB(t, a, "Gamma", withTOC(t, compareTestEPUB(t, "<p>One 1 Two 5</p>", "<p>The text.</p>")))
	setEPUB(t, b, "Gamma copy", withTOC(t, compareTestEPUB(t, "<p>One 3 Two 9</p>", "<p>The text.</p>")))
	editor, _ := createUser("compareadmin3", "correct horse battery", true)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /book/merge/compare", requireEditor(comparePage))
	rec := call(t, mux, editor, "GET", "/book/merge/compare?"+url.Values{"a": {a.uuid}, "b": {b.uuid}, "format": {"epub"}}.Encode(), "")
	body := rec.Body.String()
	for _, want := range []string{"The same text, word for word", `Table of contents not compared`, `<span class="bc-mono">OEBPS/toc.xhtml</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("compare page lacks %q", want)
		}
	}
}

// withBookmarks is an EPUB's bytes with Calibre's viewer's bookmarks added.
func withBookmarks(t *testing.T, epub string) string {
	t.Helper()
	zr, err := zip.NewReader(strings.NewReader(epub), int64(len(epub)))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range zr.File {
		if err := zw.Copy(f); err != nil {
			t.Fatal(err)
		}
	}
	w, _ := zw.Create(bookdiff.CalibreBookmarks)
	w.Write([]byte("encoding=json+base64:"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// The merge page starts with the EPUB without Calibre's bookmarks chosen,
// when that's all that tells two apart.
func TestMergePrefersNoBookmarks(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	b := addOPFTestBook(t, db, "Alpha copy", []string{"Ann"}, nil, nil)
	c := addOPFTestBook(t, db, "Alpha other", []string{"Ann"}, nil, nil)
	clean := compareTestEPUB(t, "<p>It was a cold day.</p>")
	setEPUB(t, a, "Alpha", withBookmarks(t, clean))
	setEPUB(t, b, "Alpha copy", clean)
	setEPUB(t, c, "Alpha other", compareTestEPUB(t, "<p>It was a warm day.</p>"))

	chosen := func(ids ...string) (string, []string) {
		books, err := loadMergeBooks(ids)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range newMergePageData(books, ids[0], "", nil).Formats {
			if v.Ext != "epub" {
				continue
			}
			var letter string
			var tags []string
			for _, ch := range v.Choices {
				if ch.Chosen {
					letter = ch.Letter
				}
				for _, tg := range ch.Tags {
					tags = append(tags, ch.Letter+":"+tg.Text+"/"+tg.Kind)
				}
			}
			return letter, tags
		}
		return "", nil
	}
	// A is kept, but B's EPUB, the same without bookmarks, is chosen.
	letter, tags := chosen(a.uuid, b.uuid)
	if letter != "B" || !slices.Contains(tags, "A:Calibre bookmarks/unwanted") {
		t.Errorf("chosen %s, tags %q", letter, tags)
	}
	// Another text: the kept book's stays chosen.
	if letter, _ := chosen(a.uuid, c.uuid); letter != "A" {
		t.Errorf("different text: chosen %s", letter)
	}
}

func TestMergeCompareCover(t *testing.T) {
	origWrites := allowWrites
	allowWrites = true
	t.Cleanup(func() { allowWrites = origWrites })
	db := setupRecycleLibrary(t)
	png := addOPFTestBook(t, db, "Png", []string{"Ann"}, nil, nil)
	svg := addOPFTestBook(t, db, "Svg", []string{"Ann"}, nil, nil)
	pngData := []byte("\x89PNG\r\n\x1a\n0000IHDR fake")
	setEPUB(t, png, "Png", string(coverEPUB(t, "", `<item id="c" href="images/c.png" media-type="image/png" properties="cover-image"/>`, pngData)))
	setEPUB(t, svg, "Svg", string(coverEPUB(t, "", `<item id="c" href="images/c.png" media-type="image/png" properties="cover-image"/>`, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))))

	editor, _ := createUser("coveradmin", "correct horse battery", true)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /book/merge/compare/cover", requireEditor(compareCoverHandler))
	rec := call(t, mux, editor, "GET", "/book/merge/compare/cover?book="+png.uuid, "")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("png cover: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	// Not an image we serve, whatever the manifest says.
	if rec := call(t, mux, editor, "GET", "/book/merge/compare/cover?book="+svg.uuid, ""); rec.Code != http.StatusNotFound {
		t.Errorf("svg cover: %d", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(baseDir, png.path, "Png.epub")); err != nil {
		t.Fatal(err)
	}
}
