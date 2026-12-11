package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if pc := byExt["pdf"].Choices[1]; pc.Verdict != "" || pc.Compare == "" {
		t.Errorf("B's pdf: %+v", pc)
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
	for _, want := range []string{"Text differs: 1 change", `<del class="bc-del" title="Only in A">cold</del>`, `<ins class="bc-ins" title="Only in B">warm</ins>`, "&lt;script&gt;x"} {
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
