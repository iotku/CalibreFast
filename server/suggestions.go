package main

// Suggested metadata (contributions.go has the rules shared with reports
// and requests). A signed-in user proposes better values for some fields on
// /book/suggest/{uuid}; only the fields they changed are kept (proposed),
// with each one's value at the time (base), so a reviewer can see what
// changed since. An editor reviews it in the metadata editor itself
// (/book/edit/{uuid}?suggestion=<id>), where it's one more source
// ("Suggestion (alice)", GetOptionsForBook) with pills for just those
// fields; the editor's own save is the only write, with its edit log and
// last_modified check. After that save, settleSuggestion marks it accepted
// (every proposed value saved), partial (some) or leaves it open (none).
//
// A description comes from the editor's description field as HTML (or, by
// the {fields} API, as plain text made into escaped paragraphs by
// metalookup.TextToHTML), and is sanitized like any description.
//
// Routes:
//   GET  /book/suggest/{uuid}                 the metadata editor, for suggesting (book-edit.html with .Suggest)
//   GET  /api/books/{uuid}/suggest/sources    its sources: the book's values and the user's open suggestion
//   POST /api/books/{uuid}/suggestions/form   the editor's form and a note: suggest (replaces the user's open one)
//   POST /api/books/{uuid}/suggestions        {fields, note}: the same, as suggestion fields
//   GET  /api/review/suggestions?status=      open (default) or closed
//   POST /api/review/suggestions/{id}         {status: "declined", reply}

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/iotku/CalibreFast/pkg/isbn"
	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/metalookup"
	"github.com/iotku/CalibreFast/pkg/opf"
	"golang.org/x/net/html"
)

// suggestionFields: a book's suggestable fields. A nil field isn't part of
// the suggestion (proposed) or wasn't read (base).
type suggestionFields struct {
	Title       *string   `json:"title,omitempty"`
	Authors     *[]string `json:"authors,omitempty"` // comma form, in order
	Series      *string   `json:"series,omitempty"`
	SeriesIndex *string   `json:"series_index,omitempty"`
	Publisher   *string   `json:"publisher,omitempty"`
	PubDate     *string   `json:"pubdate,omitempty"` // YYYY-MM-DD, or ""
	Languages   *[]string `json:"languages,omitempty"`
	ISBN        *string   `json:"isbn,omitempty"` // ISBN-13, or ""
	Tags        *[]string `json:"tags,omitempty"`
	// Description: HTML (sanitized). The form sends plain text.
	Description *string `json:"description,omitempty"`
}

// suggestionFieldNames: every field, in the order forms and diffs show them.
var suggestionFieldNames = []string{"title", "authors", "series", "series_index", "publisher", "pubdate", "languages", "isbn", "tags", "description"}

// field: name's value as text for comparing and showing ("A & B" for
// lists), and whether it's set.
func (f *suggestionFields) field(name string) (string, bool) {
	str := func(p *string) (string, bool) {
		if p == nil {
			return "", false
		}
		return *p, true
	}
	list := func(p *[]string, sep string) (string, bool) {
		if p == nil {
			return "", false
		}
		return strings.Join(*p, sep), true
	}
	switch name {
	case "title":
		return str(f.Title)
	case "authors":
		return list(f.Authors, " & ")
	case "series":
		return str(f.Series)
	case "series_index":
		return str(f.SeriesIndex)
	case "publisher":
		return str(f.Publisher)
	case "pubdate":
		return str(f.PubDate)
	case "languages":
		return list(f.Languages, ", ")
	case "isbn":
		return str(f.ISBN)
	case "tags":
		return list(f.Tags, ", ")
	case "description":
		return str(f.Description)
	}
	return "", false
}

// sameField: whether a and b hold the same value for name, as a reader
// would see it: tags in any order, case aside; descriptions by their text.
func sameField(name string, a, b *suggestionFields) bool {
	av, aok := a.field(name)
	bv, bok := b.field(name)
	if !aok || !bok {
		return aok == bok
	}
	switch name {
	case "tags":
		fold := func(p *[]string) []string {
			out := make([]string, len(*p))
			for i, t := range *p {
				out[i] = strings.ToLower(strings.TrimSpace(t))
			}
			slices.Sort(out)
			return out
		}
		return slices.Equal(fold(a.Tags), fold(b.Tags))
	case "description":
		return collapseSpace(descriptionText(av)) == collapseSpace(descriptionText(bv))
	case "series_index":
		x, err1 := strconv.ParseFloat(av, 64)
		y, err2 := strconv.ParseFloat(bv, 64)
		if err1 == nil && err2 == nil {
			return x == y
		}
	}
	return strings.TrimSpace(av) == strings.TrimSpace(bv)
}

func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// descriptionText: an HTML description as plain text, paragraphs apart by
// a blank line, for the form and for comparing.
func descriptionText(h string) string {
	z := html.NewTokenizer(strings.NewReader(h))
	var b strings.Builder
	block := func() {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n\n") {
			b.WriteString("\n\n")
		}
	}
	for {
		switch z.Next() {
		case html.ErrorToken:
			return strings.TrimSpace(b.String())
		case html.TextToken:
			b.WriteString(collapseInline(string(z.Text())))
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "br":
				b.WriteString("\n")
			case "p", "div", "li", "ul", "ol", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "tr", "table":
				block()
			}
		}
	}
}

// collapseInline: runs of white space in HTML text as one space.
func collapseInline(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !space {
				b.WriteByte(' ')
			}
			space = true
			continue
		}
		space = false
		b.WriteRune(r)
	}
	return b.String()
}

// cleanMultiline: s as valid UTF-8, line breaks kept and other control
// characters dropped, at most max bytes.
func cleanMultiline(s string, max int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r\n", "\n")
	s = strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		if r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut])
	}
	return s
}

// currentSuggestionFields: the book's values now, every field set: the
// editor's "current" source (loadEditorOPF, with metadata.db's series).
func currentSuggestionFields(uuid string) (*suggestionFields, error) {
	path, err := resolveBookPath(uuid)
	if err != nil {
		return nil, err
	}
	doc, err := loadEditorOPF(uuid, filepath.Join(baseDir, path))
	if err != nil {
		return nil, err
	}
	m := doc.Metadata
	series, index := librarySeriesFields(uuid)
	if series == "" {
		index = ""
	}
	isbn13 := ""
	for _, id := range m.Identifiers {
		if n := isbn.FromIdentifier(id.Scheme, id.Value); n != "" {
			isbn13 = n
			break
		}
	}
	authors := slices.Clone(m.Creators)
	langs := slices.Clone(m.Languages)
	tags := slices.Clone(m.Subjects)
	for _, l := range []*[]string{&authors, &langs, &tags} {
		if *l == nil {
			*l = []string{}
		}
	}
	date := normalizeDateOnly(m.Date)
	desc := sanitizeDescription(m.Description)
	return &suggestionFields{
		Title: &m.Title, Authors: &authors, Series: &series, SeriesIndex: &index,
		Publisher: &m.Publisher, PubDate: &date, Languages: &langs, ISBN: &isbn13,
		Tags: &tags, Description: &desc,
	}, nil
}

var (
	pubDateRe = regexp.MustCompile(`^\d{4}(-\d{2}(-\d{2})?)?$`)
	// A language code ("eng", "en") or tag ("en-US", "zh-Hant-TW"), as
	// Calibre keeps them from EPUBs and the editor saves them.
	langCodeRe = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{1,8}){0,3}$`)
)

// errSuggestion: what's wrong with a suggestion, in words for its author.
type errSuggestion string

func (e errSuggestion) Error() string { return string(e) }

// cleanSuggestion checks and cleans what a form sent, returning only the
// fields that differ from cur. The description is plain text, or HTML when
// descHTML (the editor's description field); either way it's sanitized.
func cleanSuggestion(in suggestionFields, cur *suggestionFields, descHTML bool) (*suggestionFields, error) {
	out := &suggestionFields{}
	text := func(p *string, max int) *string {
		if p == nil {
			return nil
		}
		s := cleanUPText(*p, max)
		return &s
	}
	list := func(p *[]string, max, n int) *[]string {
		if p == nil {
			return nil
		}
		l := cleanUPList(*p, max, n, func(s string) string { return cleanUPText(s, max) })
		if l == nil {
			l = []string{}
		}
		return &l
	}
	out.Title = text(in.Title, 500)
	if out.Title != nil && *out.Title == "" {
		return nil, errSuggestion("A book needs a title.")
	}
	out.Authors = list(in.Authors, 200, 20)
	if out.Authors != nil && len(*out.Authors) == 0 {
		return nil, errSuggestion("A book needs at least one author.")
	}
	out.Series = text(in.Series, 200)
	out.SeriesIndex = text(in.SeriesIndex, 12)
	if out.SeriesIndex != nil && *out.SeriesIndex != "" {
		if _, _, err := opf.CleanSeries("x", *out.SeriesIndex); err != nil {
			return nil, errSuggestion("The number in the series should be a number, like 2 or 2.5.")
		}
	}
	out.Publisher = text(in.Publisher, 200)
	out.PubDate = text(in.PubDate, 10)
	if out.PubDate != nil && *out.PubDate != "" && !pubDateRe.MatchString(*out.PubDate) {
		return nil, errSuggestion("Write the date as a year, or as YYYY-MM-DD.")
	}
	if in.Languages != nil {
		langs := opf.ParseLanguages(strings.Join(*in.Languages, ","))
		if len(langs) > 8 {
			langs = langs[:8]
		}
		for _, l := range langs {
			if !langCodeRe.MatchString(l) {
				return nil, errSuggestion("Languages are codes like eng or fra.")
			}
		}
		if langs == nil {
			langs = []string{}
		}
		out.Languages = &langs
	}
	if in.ISBN != nil {
		s := strings.TrimSpace(*in.ISBN)
		if s != "" {
			if s = isbn.Normalize(s); s == "" {
				return nil, errSuggestion("That ISBN isn't valid: check its digits.")
			}
		} else if cur.ISBN != nil && *cur.ISBN != "" {
			// A reader can correct an ISBN, not remove it: an empty box is
			// more often a slip (or a form that didn't show it) than a book
			// that truly has none.
			return nil, errSuggestion("An ISBN can't be removed: enter the right one, or leave the book's as it is.")
		}
		out.ISBN = &s
	}
	out.Tags = list(in.Tags, 100, 50)
	if in.Description != nil {
		var d string
		if descHTML {
			if len(*in.Description) > suggestionDescriptionMax {
				return nil, errSuggestion("The description is too long.")
			}
			d = sanitizeDescription(*in.Description)
		} else {
			d = sanitizeDescription(metalookup.TextToHTML(cleanMultiline(*in.Description, 10000)))
		}
		out.Description = &d
	}

	// Only what changes.
	changed := false
	for _, name := range suggestionFieldNames {
		if _, set := out.field(name); !set {
			continue
		}
		if sameField(name, out, cur) {
			out.clear(name)
			continue
		}
		changed = true
	}
	if !changed {
		return nil, errSuggestion("Nothing's different from what the book has now.")
	}
	return out, nil
}

// clear unsets name.
func (f *suggestionFields) clear(name string) {
	switch name {
	case "title":
		f.Title = nil
	case "authors":
		f.Authors = nil
	case "series":
		f.Series = nil
	case "series_index":
		f.SeriesIndex = nil
	case "publisher":
		f.Publisher = nil
	case "pubdate":
		f.PubDate = nil
	case "languages":
		f.Languages = nil
	case "isbn":
		f.ISBN = nil
	case "tags":
		f.Tags = nil
	case "description":
		f.Description = nil
	}
}

// only: f with just the fields set in keep.
func (f *suggestionFields) only(keep *suggestionFields) *suggestionFields {
	out := *f
	for _, name := range suggestionFieldNames {
		if _, set := keep.field(name); !set {
			out.clear(name)
		}
	}
	return &out
}

// ---------------------------------------------------------------------------
// Stored suggestions
// ---------------------------------------------------------------------------

type bookSuggestion struct {
	ID         int64             `json:"id"`
	Book       contributionBook  `json:"book"`
	Base       *suggestionFields `json:"base"`
	Proposed   *suggestionFields `json:"proposed"`
	Note       string            `json:"note"`
	Status     string            `json:"status"`
	Reply      string            `json:"reply"`
	User       string            `json:"user,omitempty"`
	Reviewer   string            `json:"reviewer,omitempty"`
	CreatedAt  int64             `json:"created_at"`
	ReviewedAt int64             `json:"reviewed_at"`
	// Now: the book's values now for the proposed fields (the staff's
	// lists), to show what changed since.
	Now        *suggestionFields `json:"now,omitempty"`
	userID     int64
	reviewerID int64
}

// querySuggestions: suggestions matching where (a fixed string from this
// package, never data), args its values.
func querySuggestions(where string, args ...any) ([]bookSuggestion, error) {
	rows, err := appDB.Query(`SELECT s.id, s.user_id, s.book_uuid, s.base, s.proposed, s.note, s.status, s.reply,
		s.reviewer_id, s.created_at, s.reviewed_at
		FROM book_suggestions s WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []bookSuggestion{}
	var ids []int64
	for rows.Next() {
		var s bookSuggestion
		var uuid, base, proposed string
		var rid sql.NullInt64
		if err := rows.Scan(&s.ID, &s.userID, &uuid, &base, &proposed, &s.Note, &s.Status, &s.Reply,
			&rid, &s.CreatedAt, &s.ReviewedAt); err != nil {
			return nil, err
		}
		s.Base, s.Proposed = &suggestionFields{}, &suggestionFields{}
		if json.Unmarshal([]byte(base), s.Base) != nil || json.Unmarshal([]byte(proposed), s.Proposed) != nil {
			slog.Error("suggestions: unreadable", "id", logsafe.Text(s.ID))
			continue
		}
		s.Book = bookForContribution(uuid)
		s.reviewerID = nullInt64(rid)
		ids = append(ids, s.userID)
		if s.reviewerID != 0 {
			ids = append(ids, s.reviewerID)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	names := usernamesByID(ids)
	for i := range out {
		out[i].User, out[i].Reviewer = names[out[i].userID], names[out[i].reviewerID]
	}
	return out, nil
}

func suggestionByID(id int64) (*bookSuggestion, error) {
	ss, err := querySuggestions(`s.id = ?`, id)
	if err != nil || len(ss) == 0 {
		return nil, err
	}
	return &ss[0], nil
}

// asText: s with its descriptions as plain text, for the lists the
// browser shows as text (review.ts, me-contributions.ts).
func (s bookSuggestion) asText() bookSuggestion {
	for _, f := range []**suggestionFields{&s.Base, &s.Proposed, &s.Now} {
		if *f == nil || (*f).Description == nil {
			continue
		}
		c := **f
		d := descriptionText(*c.Description)
		c.Description = &d
		*f = &c
	}
	return s
}

// suggestionSourceName: the metadata editor source label for s.
func (s *bookSuggestion) SourceFormat() string {
	name := s.User
	if name == "" {
		name = "a reader"
	}
	return "Suggestion (" + name + ")"
}

// suggestionDiffRow: one changed field in a suggestion, for templates.
type suggestionDiffRow struct {
	Label        string
	Now          string
	Proposed     string
	ChangedSince bool
}

var suggestionFieldLabels = map[string]string{
	"title":        "Title",
	"authors":      "Authors",
	"series":       "Series",
	"series_index": "Number in series",
	"publisher":    "Publisher",
	"pubdate":      "Published",
	"languages":    "Languages",
	"isbn":         "ISBN",
	"tags":         "Tags",
	"description":  "Description",
}

// DiffRows: s's proposed fields as a summary table (Field / Now / Suggested),
// matching /review. Descriptions are shown as plain text.
func (s *bookSuggestion) DiffRows() []suggestionDiffRow {
	t := s.asText()
	var rows []suggestionDiffRow
	for _, name := range suggestionFieldNames {
		proposed, ok := t.Proposed.field(name)
		if !ok {
			continue
		}
		base, _ := t.Base.field(name)
		now := base
		changed := false
		if t.Now != nil {
			now, _ = t.Now.field(name)
			changed = now != base
		}
		rows = append(rows, suggestionDiffRow{
			Label:        suggestionFieldLabels[name],
			Now:          now,
			Proposed:     proposed,
			ChangedSince: changed,
		})
	}
	return rows
}

// suggestionSource: s as a source for the metadata editor: only its
// proposed fields, so pills show where it offers something new.
func suggestionSource(s *bookSuggestion) *UploadedBookMeta {
	p := s.Proposed
	m := OPFMetadata{}
	deref := func(v *string) string {
		if v == nil {
			return ""
		}
		return *v
	}
	m.Title = deref(p.Title)
	if p.Authors != nil {
		m.Creators = *p.Authors
	}
	m.Series, m.SeriesIndex = deref(p.Series), deref(p.SeriesIndex)
	if m.SeriesIndex != "" && m.Series == "" && s.Base.Series != nil {
		m.Series = *s.Base.Series // a new number for the same series
	}
	m.Publisher = deref(p.Publisher)
	m.Date = deref(p.PubDate)
	if p.Languages != nil {
		m.Languages = *p.Languages
	}
	if p.ISBN != nil && *p.ISBN != "" {
		m.Identifiers = []opf.Identifier{{Scheme: "isbn", Value: *p.ISBN}}
	}
	if p.Tags != nil {
		m.Subjects = *p.Tags
	}
	m.Description = deref(p.Description)
	return &UploadedBookMeta{OPFMetadata: m, Format: s.SourceFormat()}
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// suggestPageData: the suggest page is the metadata editor
// (book-edit.html) with this set (EditBookPageData.Suggest).
type suggestPageData struct {
	// Pending: the user has an open suggestion for the book, offered as
	// the "Your suggestion" source; sending replaces it. Note is its note.
	Pending bool
	Note    string
}

// mySuggestion: the user's open suggestion for the book, or nil.
func mySuggestion(userID int64, uuid string) *bookSuggestion {
	ss, err := querySuggestions(`s.user_id = ? AND s.book_uuid = ? AND s.status = 'open' ORDER BY s.id DESC LIMIT 1`, userID, uuid)
	if err != nil || len(ss) == 0 {
		return nil
	}
	return &ss[0]
}

// GET /book/suggest/{uuid}: the metadata editor, for suggesting.
func suggestPage(w http.ResponseWriter, r *http.Request) {
	uuid := r.PathValue("uuid")
	if !bookForContribution(uuid).InLibrary {
		http.NotFound(w, r)
		return
	}
	bookPath, err := resolveBookPath(uuid)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	doc, err := loadEditorOPF(uuid, filepath.Join(baseDir, bookPath))
	if err != nil {
		slog.ErrorContext(r.Context(), "suggest: current values", "uuid", logsafe.Text(uuid), "err", logsafe.Text(err))
		http.Error(w, "Couldn't read the book's metadata.", http.StatusInternalServerError)
		return
	}
	data := EditBookPageData{
		UUID:     uuid,
		Metadata: &doc.Metadata,
		ReadLink: previewReadLink("uuid", uuid, extractFormats(resolveFormats(uuid, baseDir, bookPath))),
		Suggest:  &suggestPageData{},
	}
	data.Date, data.RawDate = editorDate(doc.Metadata.Date)
	if st, err := os.Stat(filepath.Join(baseDir, bookPath, "cover.jpg")); err == nil {
		data.CoverModTime = st.ModTime().UnixNano()
	}
	if mine := mySuggestion(currentUser(r).ID, uuid); mine != nil {
		data.Suggest.Pending, data.Suggest.Note = true, mine.Note
	}
	w.Header().Set("Cache-Control", "no-store")
	logErr(templates.ExecuteTemplate(w, "book-edit.html", data), "render suggest")
}

// GET /api/books/{uuid}/suggest/sources: the suggest page's sources, as the
// editor's (GetOptionsForBook) but only the book's values ("current") and
// the user's open suggestion ("Your suggestion"): no file is opened.
func suggestSourcesHandler(w http.ResponseWriter, r *http.Request) {
	uuid := r.PathValue("uuid")
	if !bookForContribution(uuid).InLibrary {
		http.NotFound(w, r)
		return
	}
	cur, err := currentMetaSource(uuid)
	if err != nil {
		slog.ErrorContext(r.Context(), "suggest: current values", "uuid", logsafe.Text(uuid), "err", logsafe.Text(err))
		http.Error(w, "Couldn't read the book's metadata.", http.StatusInternalServerError)
		return
	}
	cur.Identifiers = isbnLabelled(cur.Identifiers)
	metas := []*UploadedBookMeta{cur}
	if mine := mySuggestion(currentUser(r).ID, uuid); mine != nil {
		src := suggestionSource(mine)
		src.Format = "Your suggestion"
		metas = append(metas, src)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, metas)
}

// POST /api/books/{uuid}/suggestions {fields, note}
func suggestionCreateHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Fields suggestionFields `json:"fields"`
		Note   string           `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	saveSuggestion(w, r, req.Fields, req.Note, false)
}

// POST /api/books/{uuid}/suggestions/form: the suggest page's editor
// (book-edit.html with .Suggest; web/book-target.ts suggestBook) sends
// its form as the metadata editor does (ApplyMetadataRequest), with a
// note. What can be suggested is taken from it; the rest (the rating,
// other identifiers, custom columns) is ignored.
func suggestionFormHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ApplyMetadataRequest
		Note string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var known []string // the book's tags now: kept whole though they hold a comma
	if cur, err := currentSuggestionFields(r.PathValue("uuid")); err == nil {
		known = *cur.Tags
	}
	saveSuggestion(w, r, suggestionFromForm(&req.ApplyMetadataRequest, known), req.Note, true)
}

// splitFormTags: the editor's tags ("a, b, c", as its chips join them) as a
// list. A tag of known (the book's tags now) that holds a comma itself
// ("Holmes, Sherlock -- Fiction") is kept whole, so leaving it as it is
// isn't read as a change.
func splitFormTags(s string, known []string) []string {
	withComma := make([]string, 0, len(known))
	for _, k := range known {
		if strings.Contains(k, ",") {
			withComma = append(withComma, strings.TrimSpace(k))
		}
	}
	slices.SortFunc(withComma, func(a, b string) int { return len(b) - len(a) }) // longest first
	var out []string
	rest := strings.TrimSpace(s)
	for rest != "" {
		took := false
		for _, k := range withComma {
			if !strings.HasPrefix(rest, k) {
				continue
			}
			if after := strings.TrimSpace(rest[len(k):]); after == "" || strings.HasPrefix(after, ",") {
				out = append(out, k)
				rest = strings.TrimSpace(strings.TrimPrefix(after, ","))
				took = true
				break
			}
		}
		if !took {
			part, after, _ := strings.Cut(rest, ",")
			out = append(out, part)
			rest = strings.TrimSpace(after)
		}
	}
	return opf.UniqueTags(out)
}

// isbnLabelled: ids with the book's ISBN labelled "isbn", the only scheme
// the editor's ISBN box takes (metadata.ts populateIdentifiers). With none
// labelled so, the first that isbn.FromIdentifier reads as an ISBN, as
// currentSuggestionFields does ("urn:isbn:…", or a bare number with no
// scheme, as EPUBs often have it), becomes one, as its 13 digits. Without
// this the suggest page's box is empty (that identifier sits in the hidden
// list of others), and a form sent untouched reads as removing the ISBN.
func isbnLabelled(ids []opfIdentifier) []opfIdentifier {
	for _, id := range ids {
		if strings.EqualFold(strings.TrimSpace(id.Scheme), "isbn") {
			return ids
		}
	}
	for i, id := range ids {
		if n := isbn.FromIdentifier(id.Scheme, id.Value); n != "" {
			out := slices.Clone(ids)
			out[i] = opfIdentifier{Scheme: "isbn", Value: n, ID: id.ID}
			return out
		}
	}
	return ids
}

// suggestionFromForm: the editor's form values as suggestion fields, every
// field set (cleanSuggestion keeps only what changed); knownTags as for
// splitFormTags.
func suggestionFromForm(req *ApplyMetadataRequest, knownTags []string) suggestionFields {
	authors := splitAuthors(req.Creators)
	tags := splitFormTags(req.Subjects, knownTags)
	isbnText := ""
	for _, id := range isbnLabelled(req.Identifiers) {
		if strings.EqualFold(strings.TrimSpace(id.Scheme), "isbn") {
			isbnText = id.Value
			break
		}
	}
	series, index := "", ""
	if req.Series != nil {
		series = *req.Series
	}
	if req.SeriesIndex != nil && strings.TrimSpace(series) != "" {
		index = *req.SeriesIndex // no series, no number (currentSuggestionFields)
	}
	f := suggestionFields{
		Title: &req.Title, Authors: &authors, Series: &series, SeriesIndex: &index,
		Publisher: &req.Publisher, PubDate: &req.Date, ISBN: &isbnText,
		Tags: &tags, Description: &req.Description,
	}
	if req.Languages != nil {
		langs := opf.ParseLanguages(*req.Languages)
		f.Languages = &langs
	}
	return f
}

// saveSuggestion stores fields (what the form sent) as the user's open
// suggestion for the book in the path, replacing theirs if they had one.
func saveSuggestion(w http.ResponseWriter, r *http.Request, fields suggestionFields, rawNote string, descHTML bool) {
	uuid := r.PathValue("uuid")
	u := currentUser(r)
	if !bookForContribution(uuid).InLibrary {
		http.Error(w, "That book isn't in the library.", http.StatusNotFound)
		return
	}
	cur, err := currentSuggestionFields(uuid)
	if err != nil {
		slog.ErrorContext(r.Context(), "suggest: current values", "uuid", logsafe.Text(uuid), "err", logsafe.Text(err))
		http.Error(w, "Couldn't read the book's metadata.", http.StatusInternalServerError)
		return
	}
	proposed, err := cleanSuggestion(fields, cur, descHTML)
	var bad errSuggestion
	if errors.As(err, &bad) {
		http.Error(w, bad.Error(), http.StatusBadRequest)
		return
	}
	base := cur.only(proposed)
	baseJSON, _ := json.Marshal(base)
	propJSON, _ := json.Marshal(proposed)
	note := cleanUPText(rawNote, contributionNoteMax)

	tx, err := appDB.Begin()
	if err != nil {
		http.Error(w, "save failed", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if err := takeContribution(tx, u.ID); err != nil {
		if err == errContributionLimit {
			http.Error(w, err.Error(), http.StatusTooManyRequests)
			return
		}
		http.Error(w, "save failed", http.StatusInternalServerError)
		return
	}
	// One open suggestion per user and book: a new one replaces it.
	_, err = tx.Exec(`DELETE FROM book_suggestions WHERE user_id = ? AND book_uuid = ? AND status = 'open'`, u.ID, uuid)
	var id int64
	if err == nil {
		var res sql.Result
		res, err = tx.Exec(`INSERT INTO book_suggestions (user_id, book_uuid, base, proposed, note, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			u.ID, uuid, string(baseJSON), string(propJSON), note, nowUnix())
		if err == nil {
			id, _ = res.LastInsertId()
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "suggest: save", "err", logsafe.Text(err))
		http.Error(w, "save failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

// GET /api/review/suggestions?status=open|closed
func reviewSuggestionsHandler(w http.ResponseWriter, r *http.Request) {
	var where string
	switch r.URL.Query().Get("status") {
	case "", "open":
		where = `s.status = 'open' ORDER BY s.created_at, s.id`
	case "closed":
		where = `s.status IN ('accepted', 'partial', 'declined') ORDER BY s.reviewed_at DESC, s.id DESC LIMIT 200`
	default:
		http.Error(w, "unknown status", http.StatusBadRequest)
		return
	}
	ss, err := querySuggestions(where)
	if err != nil {
		slog.ErrorContext(r.Context(), "suggestions", "err", logsafe.Text(err))
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	for i := range ss {
		if ss[i].Status == "open" && ss[i].Book.InLibrary {
			if cur, err := currentSuggestionFields(ss[i].Book.UUID); err == nil {
				ss[i].Now = cur.only(ss[i].Proposed)
			}
		}
		ss[i] = ss[i].asText()
	}
	writeJSON(w, http.StatusOK, ss)
}

// POST /api/review/suggestions/{id} {status: "declined", reply}
func reviewSuggestionHandler(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Status string `json:"status"`
		Reply  string `json:"reply"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || req.Status != "declined" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s, err := suggestionByID(id)
	if err != nil || s == nil {
		http.NotFound(w, r)
		return
	}
	res, err := appDB.Exec(`UPDATE book_suggestions SET status = 'declined', reply = ?, reviewer_id = ?, reviewed_at = ? WHERE id = ? AND status = 'open'`,
		cleanUPText(req.Reply, contributionReplyMax), currentUser(r).ID, nowUnix(), id)
	if err != nil {
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Error(w, "It's already been decided, or withdrawn: reload the page.", http.StatusConflict)
		return
	}
	notifyContributor(s.userID, notifySuggestionReviewed, s.Book.Title, s.Book.Authors, "declined")
	w.WriteHeader(http.StatusNoContent)
}

// POST /api/review/suggestions/{id}/accept
// Applies s's proposed fields to the book through the normal write path
// (edit log, last_modified check, cache refresh) and settles s as accepted.
func reviewSuggestionAcceptHandler(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s, err := suggestionByID(id)
	if err != nil || s == nil {
		http.NotFound(w, r)
		return
	}
	if s.Status != "open" {
		http.Error(w, "It's already been decided, or withdrawn: reload the page.", http.StatusConflict)
		return
	}
	uuid := s.Book.UUID
	path, err := resolveBookPath(uuid)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	doc, err := loadEditorOPF(uuid, filepath.Join(baseDir, path))
	if err != nil {
		slog.ErrorContext(r.Context(), "suggestions: accept load", "id", logsafe.Text(id), "err", logsafe.Text(err))
		http.Error(w, "couldn't load the book's metadata", http.StatusInternalServerError)
		return
	}
	meta := doc.Metadata
	p := s.Proposed
	if p.Title != nil {
		meta.Title = *p.Title
	}
	if p.Authors != nil {
		meta.Creators = slices.Clone(*p.Authors)
	}
	if p.Series != nil || p.SeriesIndex != nil {
		series, index := librarySeriesFields(uuid)
		if p.Series != nil {
			series = *p.Series
			if series == "" {
				index = ""
			}
		}
		if p.SeriesIndex != nil {
			index = *p.SeriesIndex
		}
		meta.Series, meta.SeriesIndex, meta.SeriesSet = series, index, true
		if _, _, err := opf.CleanSeries(meta.Series, meta.SeriesIndex); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if p.Publisher != nil {
		meta.Publisher = *p.Publisher
	}
	if p.PubDate != nil {
		meta.Date = *p.PubDate
	}
	if p.Languages != nil {
		meta.Languages = slices.Clone(*p.Languages)
	}
	if p.ISBN != nil && *p.ISBN != "" {
		replaced := false
		for i, idf := range meta.Identifiers {
			if isbn.FromIdentifier(idf.Scheme, idf.Value) != "" {
				meta.Identifiers[i] = opf.Identifier{Scheme: "isbn", Value: *p.ISBN}
				replaced = true
				break
			}
		}
		if !replaced {
			meta.Identifiers = append(meta.Identifiers, opf.Identifier{Scheme: "isbn", Value: *p.ISBN})
		}
	}
	if p.Tags != nil {
		meta.Subjects = slices.Clone(*p.Tags)
	}
	if p.Description != nil {
		meta.Description = sanitizeDescription(*p.Description)
	}

	bulkMu.Lock()
	before := snapBook(uuid)
	_, modified, err := updateBookIfUnchanged(calibreDB, baseDir, uuid, &meta, "")
	bulkMu.Unlock()
	if errors.Is(err, errChangedElsewhere) {
		writeChangedElsewhere(w)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "suggestions: accept write", "id", logsafe.Text(id), "err", logsafe.Text(err))
		http.Error(w, "Failed to update metadata: "+err.Error(), http.StatusInternalServerError)
		return
	}
	after := snapBook(uuid)
	if before != nil {
		logBookEditSnaps(currentUser(r), "edit", uuid, before, after)
	}
	if val, ok := bookMetadataCache.Load(uuid); ok {
		cached := val.([]*UploadedBookMeta)
		var updated []*UploadedBookMeta
		for _, m := range cached {
			if m.Format != "current" {
				updated = append(updated, m)
			}
		}
		bookMetadataCache.Store(uuid, updated)
	}
	catalogChanged(uuid)
	refreshPagesFor(uuid)
	refreshCachesForEdit(before, after)

	outcome := settleSuggestion(id, uuid, currentUser(r))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   outcome,
		"modified": modified,
	})
}

// settleSuggestion: after an editor's save of uuid from the editor opened
// for suggestion id, whether the book now has what it proposed: all of it
// (accepted), some (partial) or none (left open, for another try). The
// user is told. A failure is logged: the save stands.
func settleSuggestion(id int64, uuid string, editor *User) string {
	s, err := suggestionByID(id)
	if err != nil || s == nil || s.Status != "open" || s.Book.UUID != uuid {
		return ""
	}
	cur, err := currentSuggestionFields(uuid)
	if err != nil {
		slog.Error("suggestions: settle", "id", logsafe.Text(id), "err", logsafe.Text(err))
		return ""
	}
	total, taken := 0, 0
	for _, name := range suggestionFieldNames {
		if _, set := s.Proposed.field(name); !set {
			continue
		}
		total++
		if sameField(name, s.Proposed, cur) {
			taken++
		}
	}
	status := ""
	switch {
	case taken == 0:
		return ""
	case taken == total:
		status = "accepted"
	default:
		status = "partial"
	}
	res, err := appDB.Exec(`UPDATE book_suggestions SET status = ?, reviewer_id = ?, reviewed_at = ? WHERE id = ? AND status = 'open'`,
		status, editor.ID, nowUnix(), id)
	if err != nil {
		slog.Error("suggestions: settle", "id", logsafe.Text(id), "err", logsafe.Text(err))
		return ""
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ""
	}
	outcome := "accepted"
	if status == "partial" {
		outcome = "partly accepted"
	}
	notifyContributor(s.userID, notifySuggestionReviewed, cur.str(cur.Title), strings.Join(*cur.Authors, " & "), outcome)
	return status
}

func (f *suggestionFields) str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
