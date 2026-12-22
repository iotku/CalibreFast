package main

import (
	"bytes"
	"fmt"
	"html/template"
	"image"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/iotku/CalibreFast/pkg/hardcover"
	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/opf"
	"github.com/microcosm-cc/bluemonday"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var descriptionPolicy = func() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()

	p.RequireNoFollowOnLinks(true)
	p.RequireNoReferrerOnLinks(true)
	p.RequireCrossOriginAnonymous(true)

	return p
}()

// sanitizeDescription sanitizes a book's HTML description with bluemonday and
// balances it as an HTML5 fragment inside a <div>. bluemonday is a streaming
// tokenizer and does not close unclosed tags (like <b>, <i>, <div>, <table>) or
// drop stray closing tags (</div>); unbalanced tags in a truncated publisher
// description otherwise leak into the surrounding page and corrupt its layout.
func sanitizeDescription(raw string) string {
	clean := descriptionPolicy.Sanitize(raw)
	if clean == "" {
		return ""
	}
	ctx := &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div"}
	nodes, err := html.ParseFragment(strings.NewReader(clean), ctx)
	if err != nil {
		return clean
	}
	var buf bytes.Buffer
	for _, n := range nodes {
		if err := html.Render(&buf, n); err != nil {
			return clean
		}
	}
	return descriptionPolicy.Sanitize(buf.String())
}

// serverStarted is part of page ETags so a restart invalidates cached pages.
var serverStarted = time.Now().UnixNano()

type BookPageData struct {
	UUID       string
	Standalone bool // opened directly (permalink), not into the modal: show the top bar
	// For the list view's details pane (?view=pane): the same page, laid
	// out narrow by its width like a phone's popup; the cover is the
	// thumbnail alone and opens the popup rather than the reader.
	Pane bool
	// Each format's file size ("1.2 MB"), shown beside it in the details.
	FormatSizes map[string]string

	Title       string
	Authors     []string
	Description template.HTML
	Publisher   string
	Date        string
	Languages   []BookLanguage
	Tags        []string
	// The series as metadata.db has it ("" without one), and the book's
	// number in it ("2", "2.5").
	Series, SeriesIndex string
	Rating              *ratingStars // Calibre's rating (rating.go); nil when unrated
	// The book's values in the library's custom columns (custom_columns.go),
	// in the library's order: Fields in the details list, Notes (comments
	// columns) under the description.
	CustomFields, CustomNotes []customField

	Writable bool // server started with -allow-writes (shows the Edit button)
	// OpenReports: readers' reports about the book waiting or wanting a
	// better copy (reports.go), for editors only (Writable).
	OpenReports int

	// The book in a reader's preview mode (nothing saved; web/reader-preview.ts),
	// beside the title: "" without a format a reader opens.
	PreviewLink string

	Formats []string
	// The book's own identifiers (ISBN, Goodreads, …), not the library's
	// bookkeeping ones (uuid, Calibre's id).
	Identifiers []BookIdentifier
	PDFPages    int    // pages in the book's PDF; 0 without one, or unknown
	ModTime     string // cache-buster for cover-thumb (matches the library grid's)
	ThumbSrc    string // the cover thumbnail's URL, as the grid asks for it (thumbSrc)
	CoverStamp  string // cache-buster for the full cover: cover.jpg's modification time

	HasCover bool // cover.jpg exists; otherwise only the placeholder is shown
	// cover.jpg's size in pixels (0 when unknown): the page reserves the
	// cover's shape before any image loads, so nothing moves when it does.
	CoverW, CoverH int
	CoverHue       int // placeholder colour, as on the book's library card
}

func (d BookPageData) hasFormat(f string) bool { return slices.Contains(d.Formats, f) }

// The title as the book page's header shows it: "Name: Subheading (2nd
// Edition)" is the name, the subheading under it, and the edition in the
// details. The full title stays everywhere else (the tab, the cover).
func (d BookPageData) TitleMain() string { m, _, _ := splitBookTitle(d.Title); return m }
func (d BookPageData) Subtitle() string  { _, s, _ := splitBookTitle(d.Title); return s }
func (d BookPageData) Edition() string   { _, _, e := splitBookTitle(d.Title); return e }

// editionSuffix: a title's trailing "(2nd Edition)", "[Revised ed.]", ….
var editionSuffix = regexp.MustCompile(`(?i)\s*[(\[]\s*([^()\[\]]*\b(?:edition|ed\.)[^()\[\]]*?)\s*[)\]]\s*$`)

// subtitleColon: the colon between a name and its subheading, followed by
// a space (so "10:04" or "Re:Zero" stay whole).
var subtitleColon = regexp.MustCompile(`:\s+`)

// splitBookTitle splits "Name: Subheading (nth Edition)" into its parts;
// a title without them comes back whole as the name.
func splitBookTitle(title string) (name, subtitle, edition string) {
	name = strings.TrimSpace(title)
	if m := editionSuffix.FindStringSubmatchIndex(name); m != nil && m[0] > 0 {
		edition = strings.TrimSpace(name[m[2]:m[3]])
		name = strings.TrimSpace(name[:m[0]])
	}
	if loc := subtitleColon.FindStringIndex(name); loc != nil {
		head, tail := strings.TrimSpace(name[:loc[0]]), strings.TrimSpace(name[loc[1]:])
		if head != "" && tail != "" {
			name, subtitle = head, tail
		}
	}
	return name, subtitle, edition
}

// OfflineLink is the reader link for a book kept on the device for reading
// offline: its EPUB, else its PDF, else its comic ("" with none).
func (d BookPageData) OfflineLink() string {
	if d.hasFormat("epub") {
		return "/read?uuid=" + d.UUID
	}
	if d.hasFormat("pdf") {
		return "/read-pdf?uuid=" + d.UUID
	}
	if c := d.Comic(); c != "" {
		return "/read-comic?uuid=" + d.UUID + "&format=" + c
	}
	return ""
}

// Kindle is the Kindle format read converted to EPUB (convert_read.go)
// when the book has no EPUB of its own: AZW3, else AZW, else MOBI.
func (d BookPageData) Kindle() string {
	if d.hasFormat("epub") {
		return ""
	}
	for _, f := range []string{"azw3", "azw", "mobi"} {
		if d.hasFormat(f) {
			return f
		}
	}
	return ""
}

// Comic is the format the comic reader opens (comic.go): CBZ, else CBR.
func (d BookPageData) Comic() string {
	for _, f := range []string{"cbz", "cbr"} {
		if d.hasFormat(f) {
			return f
		}
	}
	return ""
}

// ReadLink is where the cover's Read goes: EPUB, PDF, a Kindle format,
// then a comic ("" when no reader opens the book).
func (d BookPageData) ReadLink() string {
	if d.hasFormat("epub") {
		return "/read?uuid=" + d.UUID
	}
	if d.hasFormat("pdf") {
		return "/read-pdf?uuid=" + d.UUID
	}
	if k := d.Kindle(); k != "" {
		return "/read?uuid=" + d.UUID + "&format=" + k
	}
	if c := d.Comic(); c != "" {
		return "/read-comic?uuid=" + d.UUID + "&format=" + c
	}
	return ""
}

// The book page shows this many tags and authors; a "+N more" button
// (user.ts) shows the rest.
const (
	bookPageTagLimit    = 10
	bookPageAuthorLimit = 5
)

// TagLimit and AuthorLimit are bookPageTagLimit and bookPageAuthorLimit, for the template.
func (BookPageData) TagLimit() int    { return bookPageTagLimit }
func (BookPageData) AuthorLimit() int { return bookPageAuthorLimit }

// MoreTags and MoreAuthors are how many are left out until "+N more" is clicked.
func (d BookPageData) MoreTags() int    { return max(0, len(d.Tags)-bookPageTagLimit) }
func (d BookPageData) MoreAuthors() int { return max(0, len(d.Authors)-bookPageAuthorLimit) }

// coverHue is the hue of a book's placeholder cover: the same string hash as
// coverHue in web/utils.ts (JavaScript's 32-bit arithmetic), so the book page
// matches the book's card in the library.
func coverHue(uuid string) int {
	var h int32
	for _, c := range utf16.Encode([]rune(uuid)) {
		h = h<<5 - h + int32(c)
	}
	return int(max(int64(h), -int64(h)) % 360)
}

func bookHandler(w http.ResponseWriter, r *http.Request) {
	// A shelf's series card's #book/ link (the popup steps onto those too):
	// its key is "series:<name>", and the name may hold a slash.
	if name, ok := shelfSeriesName(strings.TrimPrefix(r.URL.Path, "/book/get/")); ok {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/series-popup/"+url.PathEscape(name), http.StatusFound)
		return
	}
	uuid := filepath.Base(r.URL.Path)

	path, err := resolveBookPath(uuid)
	if err != nil {
		if redirectMerged(w, r, uuid) {
			return
		}
		// A placeholder's #book/ link (the popup steps onto placeholders).
		if p := placeholderByUUID(uuid); p != nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, p.href(), http.StatusFound)
			return
		}
		// One of the viewer's own books this library doesn't have (user_placeholders.go).
		if u := currentUser(r); u != nil {
			if p := userPlaceholder(u.ID, uuid); p != nil {
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, p.href(), http.StatusFound)
				return
			}
		}
		http.NotFound(w, r)
		return
	}

	opfPath := filepath.Join(
		baseDir,
		path,
		"metadata.opf",
	)

	opfStat, err := os.Stat(opfPath)
	if err != nil {
		bookPageError(w, r, uuid, err)
		return
	}
	coverStat, err := os.Stat(filepath.Join(baseDir, path, "cover.jpg"))
	hasCover := err == nil
	var coverTime int64
	if hasCover {
		coverTime = coverStat.ModTime().UnixNano()
	}

	// Groups version: the language label depends on group names.
	// Varies with whether this viewer may edit (shows the Edit button).
	// Server start time: a restart (e.g. after updating templates) must not
	// keep serving browsers a cached page in the old layout.
	// The cover's modification time (a new cover doesn't touch the OPF), so
	// the page links to the new one.
	// The modal (an htmx request) gets the bare fragment; a direct visit gets
	// the full page with the top bar.
	// The list view's details pane (web/book-pane.ts) asks for the same
	// fragment with a small cover that opens the popup: ?view=pane.
	standalone := r.Header.Get("HX-Request") == ""
	pane := !standalone && r.URL.Query().Get("view") == "pane"
	// The thumbnail size the grid uses on this screen (thumb2xCookie).
	thumb2x := wantsThumb2x(r)
	// Editors see how many reports wait on it: one indexed count.
	reports := 0
	if canEditLibrary(r) {
		reports = openReportCount(uuid)
	}
	// The book's last_modified: its rating and series come from metadata.db,
	// and Calibre rewrites metadata.opf only some time after changing them.
	modTime, _ := modTimeCache.Load(uuid) // also cache-busting for cover.jpg and cover-thumb.jpg
	etag := fmt.Sprintf(`"%x-%s-%x-%t-%x-%t-%x-%t-%t-%d"`, opfStat.ModTime().UnixNano(), modTime, groups.currentVersion(), canEditLibrary(r), serverStarted, standalone, coverTime, pane, thumb2x, reports)
	w.Header().Set("ETag", etag)
	w.Header().Set("Vary", "HX-Request")
	// Revalidated every time (a cheap 304), so a cover or metadata change
	// shows as soon as the book is opened again.
	w.Header().Set("Cache-Control", "private, no-cache")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	opfDoc, err := opf.Load(opfPath)
	if err != nil {
		bookPageError(w, r, uuid, err)
		return
	}

	files := resolveFormats(uuid, baseDir, path)

	formats := make([]string, 0, len(files))
	formatSizes := make(map[string]string, len(files))

	for _, f := range files {
		ext := strings.TrimPrefix(filepath.Ext(f), ".")
		formats = append(formats, ext)
		if fi, err := libraryStat(filepath.Join(baseDir, path, filepath.Base(f))); err == nil {
			formatSizes[ext] = humanSize(fi.Size())
		}
	}

	formattedDate := opfDoc.Metadata.Date
	if t, err := opf.ParseAnyDate(opfDoc.Metadata.Date); err == nil {
		formattedDate = t.Format("January 2, 2006")
	}
	if strings.HasPrefix(opfDoc.Metadata.Date, "0101-01-01") { // Calibre's "no date"
		formattedDate = ""
	}

	data := BookPageData{
		UUID:       uuid,
		Standalone: standalone,
		Pane:       pane,

		Title:       opfDoc.Metadata.Title,
		Authors:     opfDoc.Metadata.Creators,
		Publisher:   opfDoc.Metadata.Publisher,
		Date:        formattedDate,
		Languages:   bookLanguages(opfDoc.Metadata.Languages),
		Writable:    canEditLibrary(r),
		OpenReports: reports,
		Tags:        opfDoc.Metadata.Subjects,

		Description: template.HTML(
			sanitizeDescription(
				opfDoc.Metadata.Description,
			),
		),

		Formats:     formats,
		FormatSizes: formatSizes,
		Identifiers: bookIdentifiers(opfDoc.Metadata.Identifiers),
		PreviewLink: previewReadLink("uuid", uuid, formats),
		ModTime:     modTime,
		ThumbSrc:    thumbSrc(uuid, modTime, thumb2x),
		CoverStamp:  strconv.FormatInt(coverTime, 36),

		HasCover: hasCover,
		CoverHue: coverHue(uuid),
	}
	if hasCover {
		data.CoverW, data.CoverH = imageSize(filepath.Join(baseDir, path, "cover.jpg"))
	}
	data.Series, data.SeriesIndex = librarySeriesFields(uuid)
	data.Rating = starsFor(libraryRating(uuid))
	data.CustomFields, data.CustomNotes = bookCustomFields(uuid)
	if !pane && data.hasFormat("pdf") {
		data.PDFPages = pdfPageCount(uuid)
	}
	// render into buffer first
	var buf bytes.Buffer

	err = templates.ExecuteTemplate(&buf, "book.html", data)
	if err != nil {
		bookPageError(w, r, uuid, err)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

// bookPageError answers a book page that couldn't be made. The error goes in
// the log only: it holds the server's folders, and with -public anyone can ask.
func bookPageError(w http.ResponseWriter, r *http.Request, uuid string, err error) {
	slog.ErrorContext(r.Context(), "book page", "uuid", logsafe.Text(uuid), "err", logsafe.Text(err.Error()))
	h := w.Header()
	h.Del("ETag") // set for the page this isn't
	h.Set("Cache-Control", "no-store")
	http.Error(w, "This book's metadata.opf can't be read. The server's log says why.", http.StatusInternalServerError)
}

// imageSize is an image file's width and height, read from its header
// (0, 0 when it can't be read).
func imageSize(p string) (int, int) {
	f, err := os.Open(p)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

// BookLanguage is one language tag in the book modal.
// BookIdentifier is one of a book's identifiers, for the details list.
type BookIdentifier struct {
	Label string // "ISBN", "Goodreads", or the scheme as written
	Value string
	URL   string // its page on the site the scheme belongs to, or ""
}

// identifierLabels: how the details list names the schemes it knows.
var identifierLabels = map[string]string{
	"isbn": "ISBN", "isbn10": "ISBN-10", "isbn13": "ISBN-13", "asin": "ASIN", "amazon": "Amazon",
	"goodreads": "Goodreads", "google": "Google Books", "hardcover": "Hardcover",
	"openlibrary": "Open Library", "olid": "Open Library", "doi": "DOI", "issn": "ISSN", "lccn": "LCCN", "oclc": "OCLC",
	"mobi-asin": "ASIN",
}

// bookIdentifiers is a book's identifiers for the details list: the work's
// own (not the library's bookkeeping), with no blank values or repeats.
func bookIdentifiers(ids []opf.Identifier) []BookIdentifier {
	_, others := opf.SplitLibraryIdentifiers(ids)
	out := []BookIdentifier{}
	seen := map[string]bool{}
	for _, id := range others {
		scheme := strings.TrimSpace(id.Scheme)
		value := strings.TrimSpace(id.Value)
		if scheme == "" || value == "" {
			continue // an unnamed identifier says nothing to a reader
		}
		key := strings.ToLower(scheme) + ":" + value
		if seen[key] {
			continue
		}
		seen[key] = true
		label, ok := identifierLabels[strings.ToLower(scheme)]
		if !ok {
			label = scheme
		}
		out = append(out, BookIdentifier{Label: label, Value: value, URL: identifierURL(scheme, value)})
	}
	return out
}

// Identifier values a link is built from: each scheme's own shape, so a
// value that isn't one (it's metadata: anyone's) gets no link at all.
var (
	idISBN      = regexp.MustCompile(`^(?:\d{9}[\dXx]|\d{13})$`)
	idISSN      = regexp.MustCompile(`^\d{4}-?\d{3}[\dXx]$`)
	idASIN      = regexp.MustCompile(`^[A-Za-z0-9]{10}$`)
	idDigits    = regexp.MustCompile(`^\d{1,20}$`)
	idGoogle    = regexp.MustCompile(`^[A-Za-z0-9_-]{6,20}$`)
	idOpenLib   = regexp.MustCompile(`^OL\d{1,12}[MWA]$`)
	idLCCN      = regexp.MustCompile(`^[a-z]{0,3}\d{6,12}$`)
	idDOI       = regexp.MustCompile(`^10\.\d{4,9}/[^\s"<>]{1,200}$`)
	idGoodreads = regexp.MustCompile(`^\d{1,12}(?:[.-][A-Za-z0-9_.-]{0,200})?$`)
)

// amazonHosts: calibre's "amazon_xx" schemes (the store an ASIN is from).
var amazonHosts = map[string]string{
	"amazon": "www.amazon.com", "asin": "www.amazon.com", "mobi-asin": "www.amazon.com",
	"amazon_uk": "www.amazon.co.uk", "amazon_de": "www.amazon.de", "amazon_fr": "www.amazon.fr",
	"amazon_it": "www.amazon.it", "amazon_es": "www.amazon.es", "amazon_ca": "www.amazon.ca",
	"amazon_jp": "www.amazon.co.jp", "amazon_in": "www.amazon.in", "amazon_au": "www.amazon.com.au",
	"amazon_br": "www.amazon.com.br", "amazon_mx": "www.amazon.com.mx", "amazon_nl": "www.amazon.nl",
}

// identifierURL is an identifier's page on its own site (WorldCat for an
// ISBN, Google Books, Amazon, …), or "" for a scheme we don't know or a
// value that isn't that scheme's shape. The value only ever goes into the
// path or query of a fixed https host, escaped by net/url.
func identifierURL(scheme, value string) string {
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	value = strings.TrimSpace(value)
	page := func(host, path string) string {
		return (&url.URL{Scheme: "https", Host: host, Path: path}).String()
	}
	switch scheme {
	case "isbn", "isbn10", "isbn13":
		if v := strings.ReplaceAll(strings.ReplaceAll(value, "-", ""), " ", ""); idISBN.MatchString(v) {
			return page("search.worldcat.org", "/isbn/"+strings.ToUpper(v))
		}
	case "issn":
		if idISSN.MatchString(value) {
			return page("search.worldcat.org", "/issn/"+strings.ToUpper(value))
		}
	case "oclc":
		if idDigits.MatchString(value) {
			return page("search.worldcat.org", "/title/"+value)
		}
	case "google":
		if idGoogle.MatchString(value) {
			return (&url.URL{Scheme: "https", Host: "books.google.com", Path: "/books", RawQuery: url.Values{"id": {value}}.Encode()}).String()
		}
	case "goodreads":
		if idGoodreads.MatchString(value) {
			return page("www.goodreads.com", "/book/show/"+value)
		}
	case "hardcover":
		if hardcover.ValidSlug(value) {
			return page("hardcover.app", "/books/"+value)
		}
	case "openlibrary", "olid":
		if idOpenLib.MatchString(value) {
			kind := map[byte]string{'M': "books", 'W': "works", 'A': "authors"}[value[len(value)-1]]
			return page("openlibrary.org", "/"+kind+"/"+value)
		}
	case "lccn":
		if v := strings.ReplaceAll(value, " ", ""); idLCCN.MatchString(v) {
			return page("lccn.loc.gov", "/"+v)
		}
	case "doi":
		if idDOI.MatchString(value) {
			return page("doi.org", "/"+value)
		}
	default:
		if host, ok := amazonHosts[scheme]; ok && idASIN.MatchString(value) {
			return page(host, "/dp/"+strings.ToUpper(value))
		}
	}
	return ""
}

type BookLanguage struct {
	Code string // raw code, used in the link
	Name string // group name or display name, e.g. "English"
}

func bookLanguages(codes []string) []BookLanguage {
	out := []BookLanguage{}
	for _, c := range opf.CleanLanguages(codes) {
		out = append(out, BookLanguage{Code: c, Name: languageLabel(c)})
	}
	return out
}
