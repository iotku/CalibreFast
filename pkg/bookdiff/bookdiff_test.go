package bookdiff

import (
	"archive/zip"
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// testBook describes an EPUB to build.
type testBook struct {
	title    string
	chapters []string // body text of each spine document
	css      string
	cover    []byte
	extra    map[string]string // more files: zip path -> contents
	store    bool              // store instead of deflate
	front    []frontDoc        // spine documents before the chapters
}

// frontDoc is a spine document such as a table of contents.
type frontDoc struct {
	name, props, body string
	guide             bool // the OPF's guide names it the "toc"
}

func baseBook() testBook {
	return testBook{
		title: "A Book",
		chapters: []string{
			"<h1>One</h1><p>It was a bright cold day in April, and the clocks were striking thirteen.</p>",
			"<h1>Two</h1><p>The hallway smelt of boiled cabbage and old rag mats.</p>",
			"<h1>Three</h1><p>Outside, even through the shut window-pane, the world looked cold.</p>",
		},
		css:   "p { margin: 0 }",
		cover: []byte("\x89PNG cover one"),
	}
}

func (tb testBook) zip(t *testing.T) *zip.Reader {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	method := zip.Deflate
	if tb.store {
		method = zip.Store
	}
	put := func(name, body string) {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	put("mimetype", "application/epub+zip")
	put("META-INF/container.xml", `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`)
	var manifest, spine, guide strings.Builder
	for i, f := range tb.front {
		fmt.Fprintf(&manifest, `<item id="f%d" href="%s" media-type="application/xhtml+xml" properties="%s"/>`, i, f.name, f.props)
		fmt.Fprintf(&spine, `<itemref idref="f%d"/>`, i)
		if f.guide {
			fmt.Fprintf(&guide, `<reference type="toc" title="Contents" href="%s#start"/>`, f.name)
		}
		put("OEBPS/"+f.name, `<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml"><head><title>x</title></head><body>`+f.body+`</body></html>`)
	}
	for i, ch := range tb.chapters {
		name := fmt.Sprintf("ch%d.xhtml", i+1)
		fmt.Fprintf(&manifest, `<item id="c%d" href="%s" media-type="application/xhtml+xml"/>`, i+1, name)
		fmt.Fprintf(&spine, `<itemref idref="c%d"/>`, i+1)
		put("OEBPS/"+name, `<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml"><head><title>x</title><link rel="stylesheet" href="style.css"/></head><body>`+ch+`</body></html>`)
	}
	put("OEBPS/style.css", tb.css)
	put("OEBPS/cover.png", string(tb.cover))
	put("OEBPS/content.opf", `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="id">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
<dc:title>`+tb.title+`</dc:title><dc:creator opf:role="aut">Ann Author</dc:creator>
<dc:identifier id="id" opf:scheme="uuid">1234</dc:identifier><dc:language>en</dc:language>
<meta name="cover" content="cover"/></metadata>
<manifest>`+manifest.String()+`<item id="css" href="style.css" media-type="text/css"/><item id="cover" href="cover.png" media-type="image/png"/></manifest>
<spine>`+spine.String()+`</spine><guide>`+guide.String()+`</guide></package>`)
	for name, body := range tb.extra {
		put(name, body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	return zr
}

func compare(t *testing.T, a, b testBook) *EPUBDiff {
	t.Helper()
	d, err := EPUBReaders(a.zip(t), b.zip(t), DefaultTextOptions)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Tables of contents (the nav document, the guide's "toc", a file called
// toc or contents) are left out of the text, but still listed as files.
func TestEPUBSkipsTOC(t *testing.T) {
	for _, f := range []frontDoc{
		{name: "navigation.xhtml", props: "nav"},
		{name: "front1.xhtml", guide: true},
		{name: "Contents.html"},
		{name: "toc.xhtml"},
	} {
		a, b := baseBook(), baseBook()
		f.body = "<p>One 1 Two 5 Three 9</p>"
		a.front = []frontDoc{f}
		f.body = "<p>One 3 Two 12 Three 20</p>"
		b.front = []frontDoc{f}
		d := compare(t, a, b)
		if d.Text == nil || !d.Text.Same || !slices.Equal(d.TOCSkipped, []string{"OEBPS/" + f.name}) {
			t.Errorf("%s: text %+v, skipped %v", f.name, d.Text, d.TOCSkipped)
		}
		if !slices.ContainsFunc(d.Entries, func(e Entry) bool { return e.Name == "OEBPS/"+f.name && e.State == Changed }) {
			t.Errorf("%s: not listed as changed", f.name)
		}
	}
	// A book of nothing but a table of contents still has its text compared.
	a, b := baseBook(), baseBook()
	a.chapters, b.chapters = nil, nil
	a.front = []frontDoc{{name: "toc.xhtml", body: "<p>One 1</p>"}}
	b.front = []frontDoc{{name: "toc.xhtml", body: "<p>One 2</p>"}}
	if d := compare(t, a, b); d.Text == nil || d.Text.Same || d.TOCSkipped != nil {
		t.Errorf("only a toc: text %+v, skipped %v", d.Text, d.TOCSkipped)
	}
	// A chapter that only mentions contents is compared.
	a, b = baseBook(), baseBook()
	a.front = []frontDoc{{name: "contents-of-the-box.xhtml", body: "<p>Old</p>"}}
	b.front = []frontDoc{{name: "contents-of-the-box.xhtml", body: "<p>New</p>"}}
	if d := compare(t, a, b); d.Text == nil || d.Text.Same {
		t.Errorf("chapter skipped: %+v", d.Text)
	}
}

func TestEPUBVerdicts(t *testing.T) {
	bookmarks := baseBook()
	bookmarks.extra = map[string]string{CalibreBookmarks: "encoding=json+base64:\neyJ0eXBlIjoibGFzdC1yZWFkIn0="}

	css := baseBook()
	css.css = "p { margin: 0; text-indent: 1em }"

	cover := baseBook()
	cover.cover = []byte("\x89PNG cover two")

	split := baseBook() // the same text, chapters one and two in one file
	split.chapters = []string{split.chapters[0] + split.chapters[1], split.chapters[2]}

	word := baseBook()
	word.chapters = append([]string(nil), word.chapters...)
	word.chapters[2] = strings.Replace(word.chapters[2], "looked cold", "looked frozen", 1)

	repacked := baseBook()
	repacked.store = true

	quotes := baseBook()
	quotes.chapters = append([]string(nil), quotes.chapters...)
	quotes.chapters[1] = strings.Replace(quotes.chapters[1], "<p>The", "<p class=\"x\">The", 1)

	title := baseBook()
	title.title = "A Book: Revised"

	cases := []struct {
		name string
		b    testBook
		want string
	}{
		{"bookmarks", bookmarks, "Same text; B has Calibre bookmarks"},
		{"css", css, "Same text; different styles"},
		{"cover", cover, "Same text; different cover"},
		{"split", split, "Same text; different markup"},
		{"one word", word, "Text differs: 1 change (1 words only in A, 1 only in B)"},
		{"repacked", repacked, "Same contents, packed differently"},
		{"markup", quotes, "Same text; different markup"},
		{"title", title, "Same text; metadata differs (title)"},
	}
	for _, c := range cases {
		d := compare(t, baseBook(), c.b)
		if got := d.Verdict("A", "B"); !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: verdict %q, want %q…", c.name, got, c.want)
		}
	}
}

func TestEPUBEntries(t *testing.T) {
	b := baseBook()
	b.extra = map[string]string{CalibreBookmarks: "x"}
	d := compare(t, baseBook(), b)
	var got []string
	for _, e := range d.Entries {
		if e.State != Same {
			got = append(got, fmt.Sprintf("%s %s %s", e.Name, e.Kind, e.State))
		}
	}
	if want := []string{CalibreBookmarks + " calibre onlyB"}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("differing entries %q, want %q", got, want)
	}
	for _, e := range d.Entries {
		if e.Name == "OEBPS/cover.png" && e.Kind != KindCover {
			t.Errorf("cover.png kind %s", e.Kind)
		}
		if e.Name == "OEBPS/ch1.xhtml" && e.Kind != KindText {
			t.Errorf("ch1 kind %s", e.Kind)
		}
	}
}

func TestEPUBOneWordHunk(t *testing.T) {
	b := baseBook()
	b.chapters = append([]string(nil), b.chapters...)
	b.chapters[2] = strings.Replace(b.chapters[2], "looked cold", "looked frozen", 1)
	d := compare(t, baseBook(), b)
	if d.Text == nil || len(d.Text.Hunks) != 1 {
		t.Fatalf("text %+v", d.Text)
	}
	h := d.Text.Hunks[0]
	if h.LabelB != "OEBPS/ch3.xhtml" {
		t.Errorf("hunk label %q", h.LabelB)
	}
	var del, ins string
	for _, op := range h.Ops {
		switch op.Kind {
		case "-":
			del = op.Text
		case "+":
			ins = op.Text
		}
	}
	if del != "cold." || ins != "frozen." {
		t.Errorf("ops %+v", h.Ops)
	}
}

func TestEPUBMetadata(t *testing.T) {
	b := baseBook()
	b.title = "Other"
	d := compare(t, baseBook(), b)
	if len(d.Metadata) != 1 || d.Metadata[0].Name != "Title" || d.Metadata[0].A != "A Book" || d.Metadata[0].B != "Other" {
		t.Errorf("metadata %+v", d.Metadata)
	}
}

func TestEPUBOversizedChapter(t *testing.T) {
	big := baseBook()
	big.chapters = []string{"<p>" + strings.Repeat("word ", (maxDocBytes/5)+10) + "</p>"}
	d := compare(t, baseBook(), big)
	if d.Text != nil || !strings.Contains(d.TextError, "larger than") {
		t.Errorf("text %v, error %q", d.Text != nil, d.TextError)
	}
	if v := d.Verdict("A", "B"); !strings.HasPrefix(v, "Text not compared") {
		t.Errorf("verdict %q", v)
	}
}

func sections(texts ...string) []Section {
	var out []Section
	for i, s := range texts {
		out = append(out, Section{Label: fmt.Sprintf("Page %d", i+1), Text: s})
	}
	return out
}

func TestTextNormalisation(t *testing.T) {
	d := Text(sections("“Don’t,” she said. ﬁne co­operate"), sections("\"Don't,\" she", "said. fine cooperate"), DefaultTextOptions)
	if !d.Same {
		t.Errorf("not same: %+v", d)
	}
}

func TestTextHunks(t *testing.T) {
	a := strings.Fields("one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty")
	b := append([]string(nil), a...)
	b[2] = "THREE"
	b[17] = "EIGHTEEN"
	b = append(b[:10], append([]string{"inserted"}, b[10:]...)...)
	o := TextOptions{MaxEdits: 100, MaxHunks: 10, Context: 2}
	d := Text(sections(strings.Join(a, " ")), sections(strings.Join(b, " ")), o)
	if d.Changes != 3 || d.Deleted != 2 || d.Inserted != 3 {
		t.Fatalf("changes %d, deleted %d, inserted %d", d.Changes, d.Deleted, d.Inserted)
	}
	if len(d.Hunks) != 3 {
		t.Fatalf("%d hunks: %+v", len(d.Hunks), d.Hunks)
	}
	first := d.Hunks[0].Ops
	if first[0].Text != "one two" || first[1].Text != "three" || first[2].Text != "THREE" || first[3].Text != "four five" {
		t.Errorf("first hunk %+v", first)
	}
	// Close changes merge into one hunk.
	o.Context = 4
	if d := Text(sections(strings.Join(a, " ")), sections(strings.Join(b, " ")), o); len(d.Hunks) != 1 {
		t.Errorf("context 4: %d hunks", len(d.Hunks))
	}
	o.Context = 2
	// Limits.
	o.MaxHunks = 1
	if d := Text(sections(strings.Join(a, " ")), sections(strings.Join(b, " ")), o); len(d.Hunks) != 1 || !d.HunksCut {
		t.Errorf("max hunks: %d, cut %v", len(d.Hunks), d.HunksCut)
	}
}

func TestTextTooDifferent(t *testing.T) {
	a := strings.Repeat("alpha beta gamma ", 200)
	b := strings.Repeat("delta beta epsilon ", 200)
	d := Text(sections(a), sections(b), TextOptions{MaxEdits: 50})
	if !d.TooDifferent || d.Common < 0.3 || d.Common > 0.35 {
		t.Errorf("too different %v, common %.2f", d.TooDifferent, d.Common)
	}
	if !strings.Contains(d.Verdict("A", "B"), "33% of words in common") {
		t.Errorf("verdict %q", d.Verdict("A", "B"))
	}
	if d.OnlyA != nil || d.OnlyB != nil {
		t.Errorf("words listed without MaxWords: %v %v", d.OnlyA, d.OnlyB)
	}
}

// Texts too far apart to line up still list the words only one has, such
// as pieces of words split by bad formatting.
func TestTextTooDifferentWords(t *testing.T) {
	var a, b []string
	for i := range 400 {
		a = append(a, fmt.Sprintf("w%d", i), "beautiful", "day")
		b = append(b, fmt.Sprintf("w%d", (i*7)%400), "beau", "tiful", "day")
	}
	b = append(b, "extra")
	d := Text(sections(strings.Join(a, " ")), sections(strings.Join(b, " ")), TextOptions{MaxEdits: 50, MaxWords: 2, Context: 1})
	if !d.TooDifferent {
		t.Fatal("not too different")
	}
	if len(d.OnlyA) != 1 || d.OnlyA[0].Word != "beautiful" || d.OnlyA[0].Count != 400 || d.OnlyACut {
		t.Errorf("only in A: %+v cut %v", d.OnlyA, d.OnlyACut)
	}
	if len(d.OnlyB) != 2 || d.OnlyB[0].Word != "beau" || d.OnlyB[1].Word != "tiful" || d.OnlyB[0].Count != 400 || !d.OnlyBCut {
		t.Errorf("only in B: %+v cut %v", d.OnlyB, d.OnlyBCut)
	}
	if w := d.OnlyB[0]; w.Before != "w0" || w.After != "tiful" || w.Label != "Page 1" {
		t.Errorf("context %+v", w)
	}
}

func TestMyersRandomised(t *testing.T) {
	// The script must turn a into b.
	texts := [][2]string{
		{"a b c a b b a", "c b a b a c"},
		{"", "x y"},
		{"x y", ""},
		{"same", "same"},
		{"a a a a b", "b a a a a"},
	}
	for _, tc := range texts {
		wa, wb := words(sections(tc[0])), words(sections(tc[1]))
		script, ok := myers(wa, wb, 100)
		if !ok {
			t.Fatalf("%q: gave up", tc)
		}
		var out []string
		i, j := 0, 0
		for _, c := range script {
			switch c {
			case '=':
				if wa[i].key != wb[j].key {
					t.Fatalf("%q: = on %q/%q", tc, wa[i].key, wb[j].key)
				}
				out = append(out, wa[i].key)
				i++
				j++
			case '-':
				i++
			case '+':
				out = append(out, wb[j].key)
				j++
			}
		}
		if i != len(wa) || j != len(wb) || strings.Join(out, " ") != strings.Join(strings.Fields(tc[1]), " ") {
			t.Errorf("%q: script %s gives %q", tc, script, out)
		}
	}
}

func tagTexts(tags []Tag) string {
	var out []string
	for _, t := range tags {
		out = append(out, t.Text)
	}
	return strings.Join(out, " | ")
}

func TestEPUBTags(t *testing.T) {
	bookmarks := baseBook()
	bookmarks.extra = map[string]string{CalibreBookmarks: "x"}

	longer := baseBook()
	longer.chapters = append([]string(nil), longer.chapters...)
	longer.chapters[2] += "<p>An extra line of four.</p>"
	longer.css = "p { margin: 1em }"

	cover := baseBook()
	cover.cover = []byte("\x89PNG cover two")
	cover.title = "Another"

	repacked := baseBook()
	repacked.store = true

	cases := []struct {
		name         string
		a, b         testBook
		wantA, wantB string
	}{
		{"bookmarks in B", baseBook(), bookmarks, "", "Same text as A | Calibre bookmarks"},
		{"bookmarks in A", bookmarks, baseBook(), "Calibre bookmarks", "Same text as A"},
		{"longer B", baseBook(), longer, "5 fewer words than B", "5 more words than A | Different styles"},
		{"shorter B", longer, baseBook(), "5 more words than B", "5 fewer words than A | Different styles"},
		{"cover and title", baseBook(), cover, "", "Same text as A | Different cover | Different title"},
		{"repacked", baseBook(), repacked, "", "Same text as A | Repacked"},
	}
	for _, c := range cases {
		forA, forB := compare(t, c.a, c.b).Tags("A", "B")
		if got := tagTexts(forA); got != c.wantA {
			t.Errorf("%s: A's tags %q, want %q", c.name, got, c.wantA)
		}
		if got := tagTexts(forB); got != c.wantB {
			t.Errorf("%s: B's tags %q, want %q", c.name, got, c.wantB)
		}
	}
	if wordCount(1204, "fewer") != "1,204 fewer words" || wordCount(1, "more") != "1 more word" {
		t.Error("wordCount")
	}
}

func TestBookmarksOnly(t *testing.T) {
	bookmarks := baseBook()
	bookmarks.extra = map[string]string{CalibreBookmarks: "x"}
	other := baseBook()
	other.extra = map[string]string{CalibreBookmarks: "y"}
	styled := bookmarks
	styled.css = "p { margin: 2em }"
	for _, c := range []struct {
		name     string
		a, b     testBook
		inA, inB bool
	}{
		{"in A", bookmarks, baseBook(), true, false},
		{"in B", baseBook(), bookmarks, false, true},
		{"in both", bookmarks, other, false, false},
		{"and styles", baseBook(), styled, false, false},
		{"none", baseBook(), baseBook(), false, false},
	} {
		d, err := EPUBReaders(c.a.zip(t), c.b.zip(t), TextOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if inA, inB := d.BookmarksOnly(); inA != c.inA || inB != c.inB {
			t.Errorf("%s: %v %v", c.name, inA, inB)
		}
	}
	_, forB := compare(t, baseBook(), bookmarks).Tags("A", "B")
	if forB[1].Kind != TagUnwanted {
		t.Errorf("bookmarks tag %+v", forB[1])
	}
}
