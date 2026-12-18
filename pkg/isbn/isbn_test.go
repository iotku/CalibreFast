package isbn

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeISBN(t *testing.T) {
	cases := map[string]string{
		"9780134190440":              "9780134190440",
		"978-0-13-419044-0":          "9780134190440",
		"0134190440":                 "9780134190440", // ISBN-10 → 13
		"0-13-419044-0":              "9780134190440",
		"080442957X":                 "9780804429573", // X check digit
		"0-8044-2957-x":              "9780804429573",
		"urn:isbn:978-0-13-419058-7": "9780134190587",
		"ISBN-13: 978 0 13 419058 7": "9780134190587",
		"ISBN13: 9780134190587":      "9780134190587",
		"isbn:0306406152":            "9780306406157",
		"ISBN 0-306-40615-2":         "9780306406157",
		"979-10-90636-07-1":          "9791090636071", // 979 prefix
		"978–0–13–419044–0":          "9780134190440", // en dashes

		"0134190441":         "", // wrong ISBN-10 check digit
		"9780134190441":      "", // wrong ISBN-13 check digit
		"9770134190440":      "", // 977 is ISSN, not ISBN
		"978013419044":       "", // 12 digits
		"01341904X0":         "", // X not last
		"97801341904X0":      "",
		"978-0-13-419044-0a": "",
		"":                   "",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIdentifierISBN(t *testing.T) {
	cases := []struct{ scheme, value, want string }{
		{"ISBN", "978-0-13-419044-0", "9780134190440"},
		{"", "9780134190440", "9780134190440"},
		{"", "urn:isbn:9780134190440", "9780134190440"},
		{"AMAZON", "0134190440", ""},                       // an ASIN that looks like an ISBN-10
		{"calibre", "isbn:9780134190440", "9780134190440"}, // says so itself
		{"uuid", "urn:uuid:0b6f4d3a-5c1e-4f6a-9e3b-2f1d8c7a6b5e", ""},
	}
	for _, c := range cases {
		if got := FromIdentifier(c.scheme, c.value); got != c.want {
			t.Errorf("FromIdentifier(%q, %q) = %q, want %q", c.scheme, c.value, got, c.want)
		}
	}
}

type isbnLabel struct{ isbn, label string }

func labels(cs []Candidate) []isbnLabel {
	out := []isbnLabel{}
	for _, c := range cs {
		out = append(out, isbnLabel{c.ISBN13, c.Label})
	}
	return out
}

func TestISBNsInText(t *testing.T) {
	const hard, ebook, isbn10 = "9780134190440", "9780134190587", "9780306406157"
	cases := []struct {
		name, text string
		want       []isbnLabel
	}{
		{"one per line, in brackets",
			"ISBN 978-0-13-419044-0 (hardcover : alk. paper)\nISBN 978-0-13-419058-7 (ebook)",
			[]isbnLabel{{hard, "hardcover"}, {ebook, "ebook"}}},
		{"labels before, one line",
			"eBook ISBN: 9780134190587 Print ISBN: 9780134190440",
			[]isbnLabel{{ebook, "ebook"}, {hard, "print"}}},
		{"labels after, one line",
			"ISBN 9780134190440 hardcover, ISBN 9780134190587 ebook",
			[]isbnLabel{{hard, "hardcover"}, {ebook, "ebook"}}},
		{"eISBN", "e-ISBN 978-0-13-419058-7", []isbnLabel{{ebook, "ebook"}}},
		{"pbk in brackets", "ISBN 0-306-40615-2 (pbk.)", []isbnLabel{{isbn10, "paperback"}}},
		{"ISBN-10 and -13 of one book",
			"ISBN-13: 978-0-13-419044-0\nISBN-10: 0-13-419044-0",
			[]isbnLabel{{hard, ""}, {hard, ""}}},
		{"no keyword: 13 digits count", "Printed in the USA 978-0-13-419044-0", []isbnLabel{{hard, ""}}},
		{"no keyword: 10 digits don't", "Call 0-306-40615-2 for orders", []isbnLabel{}},
		{"keyword too far back", "ISBN is printed on the back cover, look for the barcode there: 0-306-40615-2", []isbnLabel{}},
		{"wrong check digit", "ISBN 978-0-13-419044-1", []isbnLabel{}},
		{"part of a longer number", "Order 12-9780134190440, ref 97801341904405", []isbnLabel{}},
		{"spaces and dashes", "ISBN 978 0 13 419058 7 / 978–0–13–419044–0", []isbnLabel{{ebook, ""}, {hard, ""}}},
		{"label on a different line doesn't count", "ebook\nISBN 978-0-13-419044-0", []isbnLabel{{hard, ""}}},
	}
	for _, c := range cases {
		got := labels(InText(c.text, "b.epub"))
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got  %v\n want %v", c.name, got, c.want)
		}
	}
}

func TestRankISBNs(t *testing.T) {
	in := []Candidate{
		{ISBN13: "A", Source: "text", Label: "hardcover"},
		{ISBN13: "B", Source: "text"},
		{ISBN13: "C", Source: "opf"},
		{ISBN13: "D", Source: "text", Label: "epub"},
		{ISBN13: "C", Source: "exth"}, // repeat
		{ISBN13: "A", Source: "text", Label: "audiobook"},
	}
	var got []string
	for _, c := range Rank(in) {
		got = append(got, c.ISBN13+"/"+c.Source)
	}
	want := []string{"D/text", "C/opf", "B/text", "A/text"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// writeISBNTestEPUB writes an EPUB whose package declares ids and whose spine
// has the given documents (path relative to OEBPS → body XHTML).
func writeISBNTestEPUB(t *testing.T, path, metadata string, docs []string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	add("mimetype", "application/epub+zip")
	add("META-INF/container.xml", `<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>`)
	var manifest, spine strings.Builder
	for i, body := range docs {
		id := "d" + string(rune('a'+i))
		name := "Text/doc " + id + ".xhtml"
		manifest.WriteString(`<item id="` + id + `" href="` + strings.ReplaceAll(name, " ", "%20") + `" media-type="application/xhtml+xml"/>`)
		spine.WriteString(`<itemref idref="` + id + `"/>`)
		add("OEBPS/"+name, `<html xmlns="http://www.w3.org/1999/xhtml"><head><title>t</title></head><body>`+body+`</body></html>`)
	}
	add("OEBPS/content.opf", `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="uid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">`+metadata+`</metadata>
  <manifest>`+manifest.String()+`</manifest>
  <spine>`+spine.String()+`</spine>
</package>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEPUBISBNs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "book.epub")
	docs := make([]string, 10)
	for i := range docs {
		docs[i] = "<p>Chapter text.</p>"
	}
	docs[1] = "<p>ISBN 978-0-13-419044-0 (hardcover)</p><p>ISBN 978-0-13-419058-7 (ebook)</p>"
	docs[6] = "<p>ISBN 978-3-16-148410-0</p>" // the middle of the book isn't read
	docs[9] = "<p>Also available: ISBN 0-306-40615-2</p>"
	writeISBNTestEPUB(t, path, `
    <dc:identifier id="uid">urn:uuid:0b6f4d3a-5c1e-4f6a-9e3b-2f1d8c7a6b5e</dc:identifier>
    <dc:identifier opf:scheme="ISBN">9780134190587</dc:identifier>
    <dc:identifier opf:scheme="AMAZON">0134190440</dc:identifier>
    <dc:source>urn:isbn:9780134190440</dc:source>`, docs)

	found, err := EPUB(path, "book.epub")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range Rank(found) {
		got = append(got, c.ISBN13+" "+c.Source+" "+c.Label)
	}
	want := []string{
		"9780134190587 text ebook",
		"9780306406157 text ",
		"9780134190440 opf print",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// testMOBI builds a MOBI file whose first record has an EXTH block with
// these records (when exth is non-nil), and these text records,
// uncompressed (one with "text record" when none are given).
func testMOBI(exth map[uint32]string, texts ...string) []byte {
	be := binary.BigEndian
	const mobiLen = 232
	if len(texts) == 0 {
		texts = []string{"text record"}
	}
	rec0 := make([]byte, 16+mobiLen)
	be.PutUint16(rec0[0:], 1) // no compression
	textLen := 0
	for _, x := range texts {
		textLen += len(x)
	}
	be.PutUint32(rec0[4:], uint32(textLen))
	be.PutUint16(rec0[8:], uint16(len(texts)))
	copy(rec0[16:], "MOBI")
	be.PutUint32(rec0[20:], mobiLen)
	if exth != nil {
		be.PutUint32(rec0[0x80:], 0x40)
		var recs []byte
		for _, typ := range []uint32{100, 104, 113} {
			v, ok := exth[typ]
			if !ok {
				continue
			}
			r := make([]byte, 8+len(v))
			be.PutUint32(r, typ)
			be.PutUint32(r[4:], uint32(len(r)))
			copy(r[8:], v)
			recs = append(recs, r...)
		}
		h := make([]byte, 12)
		copy(h, "EXTH")
		be.PutUint32(h[4:], uint32(12+len(recs)))
		be.PutUint32(h[8:], uint32(len(exth)))
		rec0 = append(rec0, append(h, recs...)...)
	}
	records := append([][]byte{rec0}, make([][]byte, len(texts))...)
	for i, x := range texts {
		records[i+1] = []byte(x)
	}
	hdr := make([]byte, 78+8*len(records)+2)
	copy(hdr[60:], "BOOKMOBI")
	be.PutUint16(hdr[76:], uint16(len(records)))
	at := len(hdr)
	for i, r := range records {
		be.PutUint32(hdr[78+8*i:], uint32(at))
		be.PutUint32(hdr[78+8*i+4:], uint32(i)) // unique ids
		at += len(r)
	}
	out := hdr
	for _, r := range records {
		out = append(out, r...)
	}
	return out
}

func TestMobiEXTH(t *testing.T) {
	data := testMOBI(map[uint32]string{100: "A. Author", 104: "978-0-13-419058-7", 113: "B00XYZ"})
	got, err := mobiEXTH(bytes.NewReader(data), 104)
	if err != nil || !reflect.DeepEqual(got, []string{"978-0-13-419058-7"}) {
		t.Fatalf("got %q, %v", got, err)
	}

	// No EXTH block: nothing, no error.
	if got, err := mobiEXTH(bytes.NewReader(testMOBI(nil)), 104); err != nil || got != nil {
		t.Errorf("without EXTH: got %q, %v", got, err)
	}
	// Not a MOBI file, or cut short: an error, never a panic.
	if _, err := mobiEXTH(bytes.NewReader([]byte("PK\x03\x04 not a mobi file at all, just some bytes here................................")), 104); err == nil {
		t.Error("zip accepted as MOBI")
	}
	for _, n := range []int{10, 90, 120, 200, 300} {
		if n < len(data) {
			mobiEXTH(bytes.NewReader(data[:n]), 104)
		}
	}

	path := filepath.Join(t.TempDir(), "b.azw3")
	os.WriteFile(path, data, 0o644)
	cs, err := MOBI(path, "b.azw3")
	if err != nil || len(cs) != 1 || cs[0] != (Candidate{ISBN13: "9780134190587", File: "b.azw3", Source: "exth"}) {
		t.Errorf("MOBI: %+v, %v", cs, err)
	}
}

// A Kindle book with no ISBN in its metadata: the copyright page near the
// start, and an "also by" page at the end, are read; the middle isn't.
func TestMOBITextISBNs(t *testing.T) {
	texts := []string{`<html><body><p>Chapter list</p><p>Copyright © 2020. eBook ISBN: 978-0-13-419058-7</p>`}
	for i := 0; i < mobiHeadRecords+mobiTailRecords+4; i++ {
		texts = append(texts, `<p>Filler paragraph with some words, and no ISBN.</p>`)
	}
	// The last record starts inside a tag, as records may.
	texts = append(texts, `lass="x">The end.</p><p>Hardcover ISBN 0-306-40615-2</p></body></html>`)
	middle := mobiHeadRecords + 2
	texts[middle] = `<p>Also ISBN 978-1-4028-9462-6, deep in the book.</p>`
	path := filepath.Join(t.TempDir(), "b.azw")
	os.WriteFile(path, testMOBI(nil, texts...), 0o644)

	resp := FindInBook(filepath.Dir(path), []string{"b.azw"}, nil)
	got := map[string]string{}
	for _, c := range resp.Candidates {
		if c.Source != "text" {
			t.Errorf("source %q", c.Source)
		}
		got[c.ISBN13] = c.Label
	}
	if l, ok := got["9780134190587"]; !ok || l != "ebook" {
		t.Errorf("copyright page: %v", got)
	}
	if l, ok := got["9780306406157"]; !ok || l != "hardcover" {
		t.Errorf("back page: %v", got)
	}
	if _, ok := got["9781402894626"]; ok {
		t.Errorf("read the middle of the book: %v", got)
	}

	// A book whose text can't be read still gives its EXTH ISBN.
	data := testMOBI(map[uint32]string{104: "978-0-13-419058-7"})
	binary.BigEndian.PutUint16(data[78+16+2:], 9) // unknown compression
	os.WriteFile(path, data, 0o644)
	if cs, err := MOBI(path, "b.azw"); len(cs) != 1 || cs[0].Source != "exth" || err == nil {
		t.Errorf("unreadable text: %+v, %v", cs, err)
	}
}

func TestXMPISBNs(t *testing.T) {
	xmp := `<?xpacket begin="" id="W5M0MpCehiHzreSzNTczkc9d"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about="" xmlns:prism="http://prismstandard.org/namespaces/basic/2.0/"
      xmlns:dc="http://purl.org/dc/elements/1.1/" prism:eIsbn="9780134190587">
   <prism:isbn>978-0-13-419044-0</prism:isbn>
   <dc:identifier><rdf:Bag><rdf:li>urn:isbn:0306406152</rdf:li><rdf:li>uuid:1234</rdf:li></rdf:Bag></dc:identifier>
   <dc:title><rdf:Alt><rdf:li xml:lang="x-default">9783161484100</rdf:li></rdf:Alt></dc:title>
  </rdf:Description>
 </rdf:RDF>
</x:xmpmeta>
<?xpacket end="w"?>`
	got := labels(XMP(xmp, "b.pdf"))
	want := []isbnLabel{{"9780134190587", "ebook"}, {"9780134190440", ""}, {"9780306406157", ""}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Calibre's conversions of one book (pkg/mobi/testdata): the text at both
// ends is read, from a KF8, a MOBI 6 and a joint file.
func TestMOBITextFixtures(t *testing.T) {
	for _, name := range []string{"tiny.azw3", "tiny_mobi6.mobi", "tiny_joint.mobi"} {
		text, err := mobiText(filepath.Join("..", "mobi", "testdata", name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, want := range []string{"Chapter One", "dark & stormy night", "This is the link target.", "The end."} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: no %q in %q", name, want, text)
			}
		}
	}
}
