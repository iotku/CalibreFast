package main

// Comparing two copies of a book's file before a merge (pkg/bookdiff), to
// tell close duplicates apart: an EPUB that Calibre's viewer wrote its
// bookmarks into, one with another cover or stylesheet, a PDF with a page
// changed.
//
// GET /book/merge/compare?a=&b=&format= is the comparison page
// (book-compare.html). a and b are library book uuids, or "new" for the
// files waiting to be added to a book (add_format.go), with ?import= their
// id in the import queue. An EPUB is compared here; a PDF's text is read in
// the browser with pdf.js (web/book-compare.ts), which posts it to
// /book/merge/compare/text to be compared here too.
//
// The merge page (merge.go) shows a short verdict for each EPUB that
// differs from the one chosen, and links here.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/iotku/CalibreFast/pkg/bookdiff"
	"github.com/iotku/CalibreFast/pkg/epubzip"
	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/pdfmeta"
	pdfapi "github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
)

// compareFormats are the formats the comparison page reads.
var compareFormats = map[string]bool{"epub": true, "pdf": true}

// compareLetterRe: a book's label on the page, as the merge page names it.
var compareLetterRe = regexp.MustCompile(`^[A-Za-z0-9]{1,10}$`)

// compareURL is the comparison page for ref's and other's files in format.
// la and lb label them.
func compareURL(ref, other *mergeBook, format, la, lb string) string {
	q := url.Values{"format": {format}, "a": {ref.UUID}, "b": {other.UUID}, "la": {la}, "lb": {lb}}
	for _, b := range []*mergeBook{ref, other} {
		if b.Incoming() {
			q.Set("import", b.Import)
		}
	}
	return "/book/merge/compare?" + q.Encode()
}

// compareBook is the book a request's parameter names ("new": the import
// queue's ?import=).
func compareBook(r *http.Request, param, letter string) (*mergeBook, error) {
	u := r.URL.Query().Get(param)
	if u == incomingUUID {
		id := r.URL.Query().Get("import")
		if !isSafeUUIDComponent(id) {
			return nil, errNoSuchBook
		}
		it := imports.get(id)
		if it == nil {
			return nil, errNoSuchBook
		}
		b := incomingMergeBook(it)
		b.Letter = letter
		return b, nil
	}
	return loadMergeBook(u, letter)
}

func compareLetter(r *http.Request, param, def string) string {
	if l := r.URL.Query().Get(param); compareLetterRe.MatchString(l) {
		return l
	}
	return def
}

// compareSide is one of the two files on the page.
type compareSide struct {
	Book     *mergeBook
	Size     string
	Bytes    int64
	Hash     string // the start of its SHA-256
	Download string
	Cover    string // EPUB: its own declared cover image
	Tags     []bookdiff.Tag
}

type comparePageData struct {
	Title  string
	Format string
	A, B   compareSide
	// Identical: byte for byte the same file.
	Identical bool
	EPUB      *bookdiff.EPUBDiff
	Verdict   string
	Error     string
	// ChangedEntries: EPUB entries that differ, of all.
	ChangedEntries int
}

// Sides: A and B, for ranging over.
func (d *comparePageData) Sides() []compareSide { return []compareSide{d.A, d.B} }

// FormatName: "EPUB", "PDF".
func (d *comparePageData) FormatName() string { return strings.ToUpper(d.Format) }

// TextPercent: the EPUBs' share of words in common, as a whole percent.
func (d *comparePageData) TextPercent() int {
	if d.EPUB == nil || d.EPUB.Text == nil {
		return 0
	}
	return int(math.Floor(d.EPUB.Text.Common * 100))
}

// CoverSame: both EPUBs declare the same cover file, unchanged.
func (d *comparePageData) CoverSame() bool {
	if d.EPUB == nil || d.EPUB.CoverA == "" || d.EPUB.CoverA != d.EPUB.CoverB {
		return false
	}
	for _, e := range d.EPUB.Entries {
		if e.Name == d.EPUB.CoverA {
			return e.State == bookdiff.Same
		}
	}
	return false
}

// StateLabel names an entry's state for the page.
func (d *comparePageData) StateLabel(s bookdiff.State) string {
	switch s {
	case bookdiff.Changed:
		return "differs"
	case bookdiff.OnlyA:
		return "only in " + d.A.Book.Letter
	case bookdiff.OnlyB:
		return "only in " + d.B.Book.Letter
	}
	return "same"
}

func newCompareSide(b *mergeBook, format string) (compareSide, error) {
	p, ok := b.Files[format]
	if !ok {
		return compareSide{}, errors.New(b.Letter + " has no " + strings.ToUpper(format))
	}
	s := compareSide{Book: b, Download: b.DownloadURL(format)}
	if st, err := os.Stat(p); err == nil {
		s.Bytes = st.Size()
		s.Size = humanSize(st.Size())
	}
	if h := fileHash(p); len(h) > 16 {
		s.Hash = h[:16]
	}
	if format == "epub" {
		q := url.Values{"book": {b.UUID}}
		if b.Incoming() {
			q.Set("import", b.Import)
		}
		s.Cover = "/book/merge/compare/cover?" + q.Encode()
	}
	return s, nil
}

func comparePage(w http.ResponseWriter, r *http.Request) {
	format := strings.ToLower(r.URL.Query().Get("format"))
	if !compareFormats[format] {
		http.Error(w, "only EPUB and PDF files can be compared", http.StatusBadRequest)
		return
	}
	a, errA := compareBook(r, "a", compareLetter(r, "la", "A"))
	b, errB := compareBook(r, "b", compareLetter(r, "lb", "B"))
	if err := errors.Join(errA, errB); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errNoSuchBook) {
			status = http.StatusNotFound
		}
		http.Error(w, err.Error(), status)
		return
	}
	if a.Letter == b.Letter {
		a.Letter, b.Letter = "A", "B"
	}
	d := &comparePageData{Title: SiteTitle, Format: format}
	var err error
	if d.A, err = newCompareSide(a, format); err == nil {
		d.B, err = newCompareSide(b, format)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	d.Identical = d.A.Hash != "" && d.A.Hash == d.B.Hash && d.A.Bytes == d.B.Bytes
	if format == "epub" && !d.Identical {
		diff, err := bookdiff.EPUB(a.Files["epub"], b.Files["epub"], bookdiff.DefaultTextOptions)
		if err != nil {
			d.Error = err.Error()
		} else {
			d.EPUB = diff
			d.Verdict = diff.Verdict(a.Letter, b.Letter)
			d.A.Tags, d.B.Tags = diff.Tags(a.Letter, b.Letter)
			for _, e := range diff.Entries {
				if e.State != bookdiff.Same {
					d.ChangedEntries++
				}
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	logErr(templates.ExecuteTemplate(w, "book-compare.html", d), "render book-compare")
}

// compareTextRequest is two texts the browser read (a PDF's pages).
type compareTextRequest struct {
	A []bookdiff.Section `json:"a"`
	B []bookdiff.Section `json:"b"`
}

func compareTextHandler(w http.ResponseWriter, r *http.Request) {
	var req compareTextRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 48<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	d := bookdiff.Text(req.A, req.B, bookdiff.DefaultTextOptions)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, d)
}

// compareCoverTypes are the image types the cover of an EPUB is served as;
// anything else (SVG, which can hold script, above all) isn't served.
var compareCoverTypes = map[string]bool{"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true}

// compareCoverHandler serves the cover image an EPUB declares, as it is
// inside the file (the library's cover.jpg may be another).
func compareCoverHandler(w http.ResponseWriter, r *http.Request) {
	b, err := compareBook(r, "book", "A")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	p, ok := b.Files["epub"]
	if !ok {
		http.NotFound(w, r)
		return
	}
	data, err := epubzip.CoverData(p, 32<<20)
	if err != nil {
		slog.ErrorContext(r.Context(), "compare: cover", "uuid", logsafe.Text(b.UUID), "err", logsafe.Text(err))
		http.NotFound(w, r)
		return
	}
	ct := http.DetectContentType(data)
	if !compareCoverTypes[ct] {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

// mergeVerdicts fills in, for each EPUB that differs from the one chosen,
// how it differs (mergeFileView.Verdict) and where to compare them.
func mergeVerdicts(books []*mergeBook, v *mergeFormatView) {
	if !v.Different() || !compareFormats[v.Ext] {
		return
	}
	byUUID := map[string]*mergeBook{}
	for _, b := range books {
		byUUID[b.UUID] = b
	}
	var ref *mergeBook
	for _, c := range v.Choices {
		if c.Chosen {
			ref = byUUID[c.UUID]
		}
	}
	if ref == nil {
		return
	}
	// Adding new files to a book: its own are "current", as the page says.
	label := func(b *mergeBook) string { return b.Letter }
	if slices.ContainsFunc(books, (*mergeBook).Incoming) {
		label = func(b *mergeBook) string {
			if b.Incoming() {
				return b.Letter
			}
			return "current"
		}
	}
	for i := range v.Choices {
		c := &v.Choices[i]
		other := byUUID[c.UUID]
		if c.Chosen || other == nil || c.Hash != "" && c.Hash == v.chosenHash() {
			continue
		}
		// The page puts them in the merge page's order: the book first,
		// new files after.
		if slices.Index(books, other) < slices.Index(books, ref) {
			c.Compare = compareURL(other, ref, v.Ext, label(other), label(ref))
		} else {
			c.Compare = compareURL(ref, other, v.Ext, label(ref), label(other))
		}
		c.Against = label(ref)
		var forRef, forOther []bookdiff.Tag
		switch v.Ext {
		case "epub":
			d, err := bookdiff.EPUB(ref.Files["epub"], other.Files["epub"], bookdiff.QuickTextOptions)
			if err != nil {
				slog.Error("merge: comparing", "uuid", logsafe.Text(ref.UUID), "with", logsafe.Text(other.UUID), "err", logsafe.Text(err))
				continue
			}
			c.Verdict = d.Verdict(label(ref), label(other))
			forRef, forOther = d.Tags(label(ref), label(other))
		case "pdf":
			forRef, forOther = pdfTags(ref.Files["pdf"], other.Files["pdf"], label(ref), label(other))
		}
		c.Tags = forOther
		if r := v.chosen(); r != nil {
			for _, t := range forRef {
				if !slices.ContainsFunc(r.Tags, func(x bookdiff.Tag) bool { return x.Text == t.Text }) {
					r.Tags = append(r.Tags, t)
				}
			}
		}
	}
}

// preferWithoutBookmarks: where the EPUB picked is another book's but for
// the bookmarks Calibre's viewer saved in it, the page starts with that
// other one chosen instead (no reader but Calibre's uses them). Only the
// zips' lists of files are read.
func preferWithoutBookmarks(books []*mergeBook, picked map[string]*mergeBook) {
	p := picked["epub"]
	if p == nil {
		return
	}
	for _, b := range books {
		other, ok := b.Files["epub"]
		if b == p || !ok {
			continue
		}
		d, err := bookdiff.EPUB(p.Files["epub"], other, bookdiff.TextOptions{})
		if err != nil {
			continue
		}
		if inPicked, _ := d.BookmarksOnly(); inPicked {
			picked["epub"] = b
			return
		}
	}
}

// pdfTags: tags for two PDFs from their document info (pdfcpu reads no
// text: the comparison page does, in the browser).
func pdfTags(a, b, la, lb string) (forA, forB []bookdiff.Tag) {
	ia, errA := pdfInfo(a)
	ib, errB := pdfInfo(b)
	if errA != nil || errB != nil {
		return nil, nil
	}
	pages := func(n int, comparative string) string {
		if n == 1 {
			return "1 " + comparative + " page"
		}
		return fmt.Sprintf("%d %s pages", n, comparative)
	}
	switch n := ib.PageCount - ia.PageCount; {
	case n > 0:
		forB = append(forB, bookdiff.Tag{Text: pages(n, "more") + " than " + la, Kind: bookdiff.TagHas})
		forA = append(forA, bookdiff.Tag{Text: pages(n, "fewer") + " than " + lb, Kind: bookdiff.TagDiffers})
	case n < 0:
		forB = append(forB, bookdiff.Tag{Text: pages(-n, "fewer") + " than " + la, Kind: bookdiff.TagDiffers})
		forA = append(forA, bookdiff.Tag{Text: pages(-n, "more") + " than " + lb, Kind: bookdiff.TagHas})
	default:
		forB = append(forB, bookdiff.Tag{Text: "Same page count as " + la, Kind: bookdiff.TagSame, Title: fmt.Sprintf("%d pages each", ia.PageCount)})
	}
	for _, f := range []struct{ name, a, b string }{{"title", ia.Title, ib.Title}, {"author", ia.Author, ib.Author}} {
		if strings.TrimSpace(f.a) != strings.TrimSpace(f.b) {
			forB = append(forB, bookdiff.Tag{Text: "Different " + f.name, Kind: bookdiff.TagDiffers, Title: la + ": " + f.a + "\n" + lb + ": " + f.b})
		}
	}
	return forA, forB
}

func pdfInfo(p string) (*pdfcpu.PDFInfo, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if pm, err := pdfmeta.Inspect(f, fi.Size()); err == nil && pm.PageCount > 0 {
		return &pdfcpu.PDFInfo{
			PageCount: pm.PageCount,
			Title:     pm.Title,
			Author:    pm.Author,
		}, nil
	}
	if fi.Size() > pdfcpuMaxInputBytes {
		return nil, fmt.Errorf("PDF too large for pdfcpu fallback (%d bytes)", fi.Size())
	}
	info, err := pdfapi.PDFInfo(context.Background(), f, filepath.Base(p), nil, false, pdfcpuConfig())
	if err != nil {
		slog.Error("merge: reading", "file", logsafe.Text(filepath.Base(p)), "err", logsafe.Text(err))
	}
	return info, err
}

func (v *mergeFormatView) chosen() *mergeFileView {
	for i := range v.Choices {
		if v.Choices[i].Chosen {
			return &v.Choices[i]
		}
	}
	return nil
}

func (v *mergeFormatView) chosenHash() string {
	for _, c := range v.Choices {
		if c.Chosen {
			return c.Hash
		}
	}
	return ""
}
