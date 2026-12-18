package bookdiff

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/iotku/CalibreFast/pkg/epubzip"
	"github.com/iotku/CalibreFast/pkg/xml11"
)

// Kind is what a file inside an EPUB is for.
type Kind string

const (
	KindText    Kind = "text"    // a document in the spine
	KindStyle   Kind = "style"   // CSS
	KindCover   Kind = "cover"   // the cover image the package declares
	KindImage   Kind = "image"   // any other image
	KindFont    Kind = "font"    // embedded fonts
	KindPackage Kind = "package" // OPF, NCX, nav, container.xml, mimetype…
	KindCalibre Kind = "calibre" // what Calibre adds: its viewer's bookmarks
	KindOther   Kind = "other"
)

// kindOrder is the order entries are listed in.
var kindOrder = []Kind{KindText, KindCover, KindImage, KindStyle, KindFont, KindPackage, KindCalibre, KindOther}

// State says how a file differs.
type State string

const (
	Same    State = "same"
	Changed State = "changed"
	OnlyA   State = "onlyA"
	OnlyB   State = "onlyB"
)

// Entry is one file inside the EPUBs.
type Entry struct {
	Name  string `json:"name"`
	Kind  Kind   `json:"kind"`
	State State  `json:"state"`
	SizeA int64  `json:"sizeA"` // uncompressed; -1 when absent
	SizeB int64  `json:"sizeB"`
}

// Field is a metadata field whose values differ.
type Field struct {
	Name string `json:"name"`
	A    string `json:"a"`
	B    string `json:"b"`
}

// EPUBDiff compares two EPUB files.
type EPUBDiff struct {
	Entries []Entry `json:"entries"` // every file in either, by kind then name
	// Metadata: the package metadata fields that differ.
	Metadata []Field `json:"metadata"`
	// CoverA, CoverB: the zip paths of each one's declared cover ("": none).
	CoverA string `json:"coverA"`
	CoverB string `json:"coverB"`
	// Text: the spine documents' visible text, compared. Nil when it
	// couldn't be read (TextError says why).
	Text      *TextDiff `json:"text,omitempty"`
	TextError string    `json:"textError,omitempty"`
	// TOCSkipped: the tables of contents left out of Text (either book's
	// zip paths, sorted). Their page numbers and link text differ between
	// editions of the same text.
	TOCSkipped []string `json:"tocSkipped,omitempty"`
}

// Limits on what is read from an EPUB.
const (
	maxPackageBytes = 16 << 20
	maxDocBytes     = 8 << 20
	maxTextBytes    = 64 << 20 // all of one book's text documents together
	maxEntries      = 20000
)

// CalibreBookmarks is where Calibre's viewer keeps its bookmarks inside an
// EPUB it has opened.
const CalibreBookmarks = "META-INF/calibre_bookmarks.txt"

// book is what's read from one EPUB.
type book struct {
	zr       *zip.Reader
	files    map[string]*zip.File
	opfPath  string
	kinds    map[string]Kind // zip path -> kind, from the manifest
	spine    []string        // zip paths
	toc      map[string]bool // spine documents that are a table of contents
	cover    string
	metadata map[string][]string
}

// EPUB compares the EPUB files at paths a and b. With o.MaxEdits 0 the text
// isn't compared.
func EPUB(a, b string, o TextOptions) (*EPUBDiff, error) {
	za, err := zip.OpenReader(a)
	if err != nil {
		return nil, fmt.Errorf("A: %w", err)
	}
	defer za.Close()
	zb, err := zip.OpenReader(b)
	if err != nil {
		return nil, fmt.Errorf("B: %w", err)
	}
	defer zb.Close()
	return EPUBReaders(&za.Reader, &zb.Reader, o)
}

// EPUBReaders: EPUB for zips already open.
func EPUBReaders(za, zb *zip.Reader, o TextOptions) (*EPUBDiff, error) {
	ba, err := readBook(za)
	if err != nil {
		return nil, fmt.Errorf("A: %w", err)
	}
	bb, err := readBook(zb)
	if err != nil {
		return nil, fmt.Errorf("B: %w", err)
	}
	d := &EPUBDiff{CoverA: ba.cover, CoverB: bb.cover}
	d.Entries = entries(ba, bb)
	d.Metadata = metadataDiff(ba.metadata, bb.metadata)
	if o.MaxEdits > 0 {
		ta, skipA, errA := ba.text()
		tb, skipB, errB := bb.text()
		switch {
		case errA != nil:
			d.TextError = "A: " + errA.Error()
		case errB != nil:
			d.TextError = "B: " + errB.Error()
		default:
			t := Text(ta, tb, o)
			d.Text = &t
			d.TOCSkipped = slices.Compact(slices.Sorted(slices.Values(append(skipA, skipB...))))
		}
	}
	return d, nil
}

func readBook(zr *zip.Reader) (*book, error) {
	if len(zr.File) > maxEntries {
		return nil, fmt.Errorf("more than %d files inside", maxEntries)
	}
	b := &book{zr: zr, files: map[string]*zip.File{}, kinds: map[string]Kind{}, toc: map[string]bool{}}
	for _, f := range zr.File {
		if !strings.HasSuffix(f.Name, "/") {
			b.files[f.Name] = f
		}
	}
	opfPath, err := epubzip.PackagePath(zr)
	if err != nil {
		return nil, err
	}
	b.opfPath = opfPath
	opfData, err := epubzip.ReadEntry(zr, opfPath, maxPackageBytes)
	if err != nil {
		return nil, err
	}
	var pkg struct {
		Items []struct {
			ID         string `xml:"id,attr"`
			Href       string `xml:"href,attr"`
			MediaType  string `xml:"media-type,attr"`
			Properties string `xml:"properties,attr"`
		} `xml:"manifest>item"`
		Spine []struct {
			IDRef string `xml:"idref,attr"`
		} `xml:"spine>itemref"`
		Guide []struct {
			Type string `xml:"type,attr"`
			Href string `xml:"href,attr"`
		} `xml:"guide>reference"`
	}
	if err := xml11.Unmarshal(opfData, &pkg); err != nil {
		return nil, fmt.Errorf("parsing the OPF: %w", err)
	}
	if href, err := epubzip.CoverHref(opfPath, opfData); err == nil {
		b.cover = href
	}
	b.kinds[opfPath] = KindPackage
	byID := map[string]string{}
	toc := map[string]bool{}
	for _, it := range pkg.Items {
		p := epubzip.HrefPath(opfPath, it.Href)
		byID[it.ID] = p
		b.kinds[p] = mediaKind(it.MediaType, p, it.Properties)
		if slices.Contains(strings.Fields(it.Properties), "nav") {
			toc[p] = true
		}
	}
	for _, g := range pkg.Guide {
		if strings.EqualFold(g.Type, "toc") {
			href, _, _ := strings.Cut(g.Href, "#")
			toc[epubzip.HrefPath(opfPath, href)] = true
		}
	}
	for _, ref := range pkg.Spine {
		if p := byID[ref.IDRef]; p != "" {
			b.spine = append(b.spine, p)
			b.kinds[p] = KindText
			if toc[p] || tocName(p) {
				b.toc[p] = true
			}
		}
	}
	if b.cover != "" {
		b.kinds[b.cover] = KindCover
	}
	b.metadata = readMetadata(opfData)
	return b, nil
}

// tocNames: what a table of contents' file is called, without extension.
var tocNames = map[string]bool{"toc": true, "nav": true, "contents": true, "table-of-contents": true, "table_of_contents": true}

// tocName: the file's name says it's a table of contents.
func tocName(p string) bool {
	name := strings.ToLower(path.Base(p))
	return tocNames[strings.TrimSuffix(name, path.Ext(name))]
}

func mediaKind(mediaType, p, properties string) Kind {
	mt := strings.ToLower(mediaType)
	switch {
	case strings.Contains(" "+properties+" ", " nav "):
		return KindPackage
	case mt == "text/css":
		return KindStyle
	case strings.HasPrefix(mt, "image/"):
		return KindImage
	case strings.HasPrefix(mt, "font/") || strings.Contains(mt, "font") || mt == "application/vnd.ms-opentype":
		return KindFont
	case mt == "application/x-dtbncx+xml":
		return KindPackage
	}
	return extKind(p)
}

func extKind(p string) Kind {
	name := strings.ToLower(p)
	switch {
	case p == CalibreBookmarks || strings.HasPrefix(path.Base(name), "calibre_"):
		return KindCalibre
	case name == "mimetype" || strings.HasPrefix(name, "meta-inf/") || strings.HasSuffix(name, ".opf") || strings.HasSuffix(name, ".ncx"):
		return KindPackage
	}
	switch path.Ext(name) {
	case ".css":
		return KindStyle
	case ".jpg", ".jpeg", ".png", ".gif", ".svg", ".webp", ".bmp":
		return KindImage
	case ".ttf", ".otf", ".woff", ".woff2":
		return KindFont
	case ".xhtml", ".html", ".htm":
		return KindText
	}
	return KindOther
}

func (b *book) kind(name string) Kind {
	if name == CalibreBookmarks {
		return KindCalibre
	}
	if k, ok := b.kinds[name]; ok {
		return k
	}
	return extKind(name)
}

// entries compares the books' files by the zip's own record of each: its
// uncompressed size and CRC-32. Nothing is decompressed.
func entries(a, b *book) []Entry {
	var out []Entry
	for name, fa := range a.files {
		e := Entry{Name: name, Kind: a.kind(name), SizeA: int64(fa.UncompressedSize64), SizeB: -1, State: OnlyA}
		if fb, ok := b.files[name]; ok {
			e.SizeB = int64(fb.UncompressedSize64)
			e.State = Same
			if fa.CRC32 != fb.CRC32 || fa.UncompressedSize64 != fb.UncompressedSize64 {
				e.State = Changed
			}
		}
		out = append(out, e)
	}
	for name, fb := range b.files {
		if _, ok := a.files[name]; !ok {
			out = append(out, Entry{Name: name, Kind: b.kind(name), SizeA: -1, SizeB: int64(fb.UncompressedSize64), State: OnlyB})
		}
	}
	slices.SortFunc(out, func(x, y Entry) int {
		if c := slices.Index(kindOrder, x.Kind) - slices.Index(kindOrder, y.Kind); c != 0 {
			return c
		}
		return strings.Compare(x.Name, y.Name)
	})
	return out
}

// text is the visible text of each spine document, in order, but for
// tables of contents (skipped: their paths), unless that leaves none.
func (b *book) text() ([]Section, []string, error) {
	var docs, skipped []string
	for _, p := range b.spine {
		if _, ok := b.files[p]; !ok {
			continue // the manifest names a file that isn't there
		}
		if b.toc[p] {
			skipped = append(skipped, p)
		} else {
			docs = append(docs, p)
		}
	}
	if len(docs) == 0 {
		docs, skipped = skipped, nil
	}
	var out []Section
	total := 0
	for _, p := range docs {
		data, err := epubzip.ReadEntry(b.zr, p, maxDocBytes)
		if err != nil {
			return nil, nil, err
		}
		total += len(data)
		if total > maxTextBytes {
			return nil, nil, fmt.Errorf("text documents larger than %d MB in all", maxTextBytes>>20)
		}
		out = append(out, Section{Label: p, Text: epubzip.XHTMLText(data)})
	}
	if len(out) == 0 {
		return nil, nil, errors.New("no text documents in the spine")
	}
	return out, skipped, nil
}

// readMetadata reads the package's <metadata>: each child element's values
// under a key, "title", "creator", "meta:calibre:series" (EPUB 2 <meta
// name content>), "meta:dcterms:modified" (EPUB 3 <meta property>), and
// "identifier:isbn" for an identifier with a scheme.
func readMetadata(opf []byte) map[string][]string {
	out := map[string][]string{}
	dec := xml.NewDecoder(bytes.NewReader(xml11.XML11To10(opf)))
	dec.Strict = false
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	depth, inMeta := 0, false
	for {
		tok, err := dec.Token()
		if err != nil {
			return out
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if !inMeta {
				if t.Name.Local == "metadata" {
					inMeta, depth = true, 0
				}
				continue
			}
			if depth != 1 {
				continue
			}
			key := t.Name.Local
			attr := func(name string) string {
				for _, a := range t.Attr {
					if a.Name.Local == name {
						return a.Value
					}
				}
				return ""
			}
			var value string
			switch {
			case key == "meta" && attr("name") != "":
				key, value = "meta:"+attr("name"), attr("content")
			case key == "meta" && attr("property") != "":
				key = "meta:" + attr("property")
				if r := attr("refines"); r != "" {
					key += " (refines)"
				}
			case key == "identifier" && attr("scheme") != "":
				key += ":" + strings.ToLower(attr("scheme"))
			}
			if value == "" {
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil {
					return out
				}
				depth--
				value = s
			}
			if value = strings.Join(strings.Fields(value), " "); value != "" {
				out[key] = append(out[key], value)
			}
		case xml.EndElement:
			if !inMeta {
				continue
			}
			if depth == 0 {
				return out
			}
			depth--
		}
	}
}

// metaNames are the friendly names of common metadata keys.
var metaNames = map[string]string{
	"title":                        "Title",
	"creator":                      "Authors",
	"contributor":                  "Contributors",
	"publisher":                    "Publisher",
	"date":                         "Published",
	"language":                     "Language",
	"subject":                      "Tags",
	"description":                  "Description",
	"rights":                       "Rights",
	"source":                       "Source",
	"identifier":                   "Identifiers",
	"meta:calibre:series":          "Series",
	"meta:calibre:series_index":    "Series number",
	"meta:calibre:rating":          "Rating",
	"meta:calibre:timestamp":       "Added to Calibre",
	"meta:calibre:title_sort":      "Title sort",
	"meta:calibre:author_link_map": "Calibre author links",
	"meta:cover":                   "Cover id",
	"meta:dcterms:modified":        "Modified",
}

// FieldName is a metadata key's name for people.
func FieldName(key string) string {
	if n, ok := metaNames[key]; ok {
		return n
	}
	if s, ok := strings.CutPrefix(key, "identifier:"); ok {
		return "Identifier (" + s + ")"
	}
	return key
}

func metadataDiff(a, b map[string][]string) []Field {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var out []Field
	for k := range keys {
		va, vb := strings.Join(a[k], "\n"), strings.Join(b[k], "\n")
		if va != vb {
			out = append(out, Field{Name: FieldName(k), A: va, B: vb})
		}
	}
	slices.SortFunc(out, func(x, y Field) int { return strings.Compare(x.Name, y.Name) })
	return out
}
