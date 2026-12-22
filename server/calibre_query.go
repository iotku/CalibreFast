package main

// Calibre's search language, for dynamic shelves (shelves.query) and the
// virtual libraries imported from metadata.db (calibre_vls.go). A dynamic
// shelf's books are the library books its query matches, worked out from
// the in-memory catalog (catalog.go) whenever it's shown, so it follows the
// library as it changes.
//
// Only the part of the language CalibreFast can answer exactly as Calibre
// would is accepted; anything else is refused with a reason (cqError),
// never approximated, so a shelf never lists the wrong books:
//
//	tags:"=Science Fiction"      exact (case and accents ignored)
//	tags:"=.History"             History and the tags under it (History.Europe)
//	title:dragon                 contains
//	authors:~^Pratchett          regular expression (RE2)
//	series:true, tags:false      has a value, or none
//	rating:>=4, series_index:<3  numbers (rating in stars)
//	date:>30daysago, pubdate:2020, date:thismonth, pubdate:<2001-06
//	identifiers:isbn:, identifiers:=isbn:9780261102217
//	formats:epub, languages:eng (or English), cover:true, uuid:…
//	vl:"Other library"           another dynamic shelf's books
//	not, and, or, ( )            and is implied between terms
//
//	#genre:"=Fantasy", #read:yes, #pages:>300, #readon:thismonth
//	                             custom columns (custom_columns.go), by datatype
//
// Refused: plain words (Calibre searches comments and custom columns with
// them too), comments (and comments-type custom columns, kept out of the
// catalog), and fields the catalog doesn't hold. search:Name (Calibre's saved searches) is expanded when a virtual
// library is imported (expandSavedSearches), so a stored query never needs
// it.
//
// Queries are attacker-controlled (anyone can make a shelf): their size is
// bounded (cqMaxLen, cqMaxTerms, cqMaxDepth) and regular expressions are
// RE2, which runs in linear time.

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/iotku/CalibreFast/pkg/langcodes"
	"golang.org/x/text/unicode/norm"
)

const (
	cqMaxLen   = 4000 // bytes of a stored query (an imported one, its saved searches expanded)
	cqMaxEdit  = 1000 // runes of a query typed into the shelf editor
	cqMaxTerms = 200
	cqMaxDepth = 32 // nesting: parentheses, not, and vl: references
)

// cqError: a query CalibreFast can't evaluate, and why, for the user.
type cqError struct{ msg string }

func (e *cqError) Error() string { return e.msg }

func cqErrorf(format string, args ...any) error { return &cqError{fmt.Sprintf(format, args...)} }

// ---------------------------------------------------------------------------
// Tokens
// ---------------------------------------------------------------------------

type cqTokKind uint8

const (
	cqWord   cqTokKind = iota // a term: field:value (or a bare word)
	cqLParen                  // (
	cqRParen                  // )
	cqAndTok
	cqOrTok
	cqNotTok
)

type cqToken struct {
	kind       cqTokKind
	text       string // a word, quotes removed and escapes resolved
	start, end int    // byte offsets in the query
}

// cqTokenize splits a query as Calibre's parser does: parentheses, quoted
// strings ("a \"b\""), and words; a word ending in ":" takes the quoted
// string after it as its value (tags:"=Science Fiction"). and, or and not
// are operators unless quoted.
//
// As in Calibre, a backslash only escapes \\, \", \( and \); before anything
// else it's itself, for regular expressions (title:"~\d{4}").
func cqTokenize(q string) ([]cqToken, error) {
	var toks []cqToken
	i := 0
	// escape: q[i] is a backslash that escapes the byte after it.
	escape := func() bool { return i+1 < len(q) && strings.IndexByte(`\"()`, q[i+1]) >= 0 }
	quoted := func() (string, error) { // q[i] == '"'
		var b strings.Builder
		for i++; i < len(q); i++ {
			switch q[i] {
			case '\\':
				if escape() {
					i++
				}
				b.WriteByte(q[i])
			case '"':
				i++
				return b.String(), nil
			default:
				b.WriteByte(q[i])
			}
		}
		return "", cqErrorf("a quote isn't closed")
	}
	for i < len(q) {
		c := q[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '(':
			toks = append(toks, cqToken{kind: cqLParen, start: i, end: i + 1})
			i++
		case c == ')':
			toks = append(toks, cqToken{kind: cqRParen, start: i, end: i + 1})
			i++
		case c == '"':
			start := i
			s, err := quoted()
			if err != nil {
				return nil, err
			}
			toks = append(toks, cqToken{kind: cqWord, text: s, start: start, end: i})
		default:
			start := i
			var b strings.Builder
			for i < len(q) && !strings.ContainsRune(" \t\n\r()\"", rune(q[i])) {
				if q[i] == '\\' && escape() {
					i++
				}
				b.WriteByte(q[i])
				i++
			}
			w := b.String()
			if strings.Contains(w, ":") && i < len(q) && q[i] == '"' {
				s, err := quoted()
				if err != nil {
					return nil, err
				}
				toks = append(toks, cqToken{kind: cqWord, text: w + s, start: start, end: i})
				continue
			}
			kind := cqWord
			switch strings.ToLower(w) {
			case "and":
				kind = cqAndTok
			case "or":
				kind = cqOrTok
			case "not":
				kind = cqNotTok
			}
			toks = append(toks, cqToken{kind: kind, text: w, start: start, end: i})
		}
		if len(toks) > cqMaxTerms*3 {
			return nil, cqErrorf("the search is too long")
		}
	}
	return toks, nil
}

// ---------------------------------------------------------------------------
// The tree
// ---------------------------------------------------------------------------

type cqNode interface {
	match(c *catalog, b *catalogBook) bool
}

type cqAnd struct{ a, b cqNode }
type cqOr struct{ a, b cqNode }
type cqNot struct{ a cqNode }

func (n cqAnd) match(c *catalog, b *catalogBook) bool { return n.a.match(c, b) && n.b.match(c, b) }
func (n cqOr) match(c *catalog, b *catalogBook) bool  { return n.a.match(c, b) || n.b.match(c, b) }
func (n cqNot) match(c *catalog, b *catalogBook) bool { return !n.a.match(c, b) }

// cqAll matches every book (an empty vl: query, as Calibre's whole library).
type cqAll struct{}

func (cqAll) match(*catalog, *catalogBook) bool { return true }

// cqResolver looks up what vl:Name and search:Name stand for. A nil func
// refuses that kind of reference.
type cqResolver struct {
	vl     func(name string) (query string, ok bool)
	search func(name string) (query string, ok bool)
	// self: the name of the shelf whose search this is, which vl: can't name.
	self string
}

type cqParser struct {
	toks  []cqToken
	pos   int
	terms int
	res   cqResolver
	stack []string // vl: names being compiled, for cycles
	key   *strings.Builder
}

// cqCompiled: a parsed query and its cache key (the query and every vl:
// it reached, as resolved), so a shelf's results are recomputed when one of
// the shelves it names changes.
type cqCompiled struct {
	root cqNode
	key  string
}

// compileCalibreQuery parses q. An empty query matches every book.
func compileCalibreQuery(q string, res cqResolver) (*cqCompiled, error) {
	var key strings.Builder
	key.WriteString(q)
	p := &cqParser{res: res, key: &key}
	if res.self != "" {
		p.stack = []string{"vl:" + res.self}
	}
	root, err := p.compile(q, 0)
	if err != nil {
		return nil, err
	}
	return &cqCompiled{root: root, key: key.String()}, nil
}

func (p *cqParser) compile(q string, depth int) (cqNode, error) {
	if len(q) > cqMaxLen {
		return nil, cqErrorf("the search is too long")
	}
	if !utf8.ValidString(q) {
		return nil, cqErrorf("the search isn't valid text")
	}
	toks, err := cqTokenize(q)
	if err != nil {
		return nil, err
	}
	if len(toks) == 0 {
		return cqAll{}, nil
	}
	saved := *p
	p.toks, p.pos = toks, 0
	n, err := p.or(depth)
	if err == nil && p.pos < len(p.toks) {
		err = cqErrorf("unexpected %q", q[p.toks[p.pos].start:p.toks[p.pos].end])
	}
	p.toks, p.pos = saved.toks, saved.pos
	return n, err
}

func (p *cqParser) peek() (cqToken, bool) {
	if p.pos < len(p.toks) {
		return p.toks[p.pos], true
	}
	return cqToken{}, false
}

func (p *cqParser) or(depth int) (cqNode, error) {
	n, err := p.and(depth)
	if err != nil {
		return nil, err
	}
	for {
		t, ok := p.peek()
		if !ok || t.kind != cqOrTok {
			return n, nil
		}
		p.pos++
		m, err := p.and(depth)
		if err != nil {
			return nil, err
		}
		n = cqOr{n, m}
	}
}

func (p *cqParser) and(depth int) (cqNode, error) {
	n, err := p.not(depth)
	if err != nil {
		return nil, err
	}
	for {
		t, ok := p.peek()
		if !ok || t.kind == cqOrTok || t.kind == cqRParen {
			return n, nil
		}
		if t.kind == cqAndTok {
			p.pos++
		}
		m, err := p.not(depth)
		if err != nil {
			return nil, err
		}
		n = cqAnd{n, m}
	}
}

func (p *cqParser) not(depth int) (cqNode, error) {
	if depth > cqMaxDepth {
		return nil, cqErrorf("the search is nested too deeply")
	}
	t, ok := p.peek()
	if ok && t.kind == cqNotTok {
		p.pos++
		n, err := p.not(depth + 1)
		if err != nil {
			return nil, err
		}
		return cqNot{n}, nil
	}
	return p.primary(depth)
}

func (p *cqParser) primary(depth int) (cqNode, error) {
	t, ok := p.peek()
	if !ok {
		return nil, cqErrorf("the search ends too soon")
	}
	p.pos++
	switch t.kind {
	case cqLParen:
		n, err := p.or(depth + 1)
		if err != nil {
			return nil, err
		}
		if t, ok := p.peek(); !ok || t.kind != cqRParen {
			return nil, cqErrorf("a parenthesis isn't closed")
		}
		p.pos++
		return n, nil
	case cqWord:
		p.terms++
		if p.terms > cqMaxTerms {
			return nil, cqErrorf("the search has too many terms")
		}
		return p.term(t.text, depth)
	}
	return nil, cqErrorf("unexpected %q", t.text)
}

// ---------------------------------------------------------------------------
// Terms
// ---------------------------------------------------------------------------

// cqFields: Calibre's search names (and its aliases) we can answer.
var cqFields = map[string]string{
	"title": "title", "author": "authors", "authors": "authors", "tag": "tags", "tags": "tags",
	"series": "series", "series_index": "series_index", "publisher": "publisher",
	"language": "languages", "languages": "languages", "format": "formats", "formats": "formats",
	"rating": "rating", "identifier": "identifiers", "identifiers": "identifiers",
	"cover": "cover", "date": "date", "timestamp": "date", "pubdate": "pubdate", "published": "pubdate",
	"uuid": "uuid", "vl": "vl", "search": "search",
}

// cqRefused: Calibre fields CalibreFast doesn't hold, and why.
var cqRefused = map[string]string{
	"comments":       "book descriptions (comments:) aren't searchable here",
	"author_sort":    "author_sort: isn't supported; use authors:",
	"sort":           "title sort (sort:) isn't supported; use title:",
	"title_sort":     "title sort isn't supported; use title:",
	"size":           "size: isn't supported",
	"last_modified":  "last_modified: isn't supported",
	"marked":         "marked books are a Calibre session's, not the library's",
	"ondevice":       "ondevice: is about Calibre's connected device",
	"in_tag_browser": "in_tag_browser: is about Calibre's window",
	"id":             "id: isn't supported; use uuid:",
	"path":           "path: isn't supported",
	"isbn":           "use identifiers:isbn:… instead of isbn:",
	"annotations":    "annotations: isn't supported",
	"formats_size":   "formats size isn't supported",
}

func (p *cqParser) term(word string, depth int) (cqNode, error) {
	name, value, ok := strings.Cut(word, ":")
	if !ok || name == "" {
		return nil, cqErrorf("plain words (%q) aren't supported: Calibre also searches descriptions and custom columns with them. Name a field, as in title:%s", word, word)
	}
	name = strings.ToLower(name)
	if strings.HasPrefix(name, "#") {
		return newCustomTerm(name, value)
	}
	if why, ok := cqRefused[name]; ok {
		return nil, &cqError{why}
	}
	field, ok := cqFields[name]
	if !ok {
		return nil, cqErrorf("unknown field %q", name)
	}
	switch field {
	case "vl":
		return p.ref(strings.TrimPrefix(value, "="), depth, "vl", p.res.vl)
	case "search":
		return p.ref(strings.TrimPrefix(value, "="), depth, "search", p.res.search)
	case "rating", "series_index":
		return newNumTerm(field, value)
	case "date", "pubdate":
		return newDateTerm(field, value, time.Now())
	case "cover":
		switch strings.ToLower(value) {
		case "true", "yes":
			return cqCover(true), nil
		case "false", "no":
			return cqCover(false), nil
		}
		return nil, cqErrorf("cover: takes true or false")
	case "identifiers":
		return newIdentTerm(value)
	}
	return newTextTerm(field, value)
}

// ref compiles what vl:Name or search:Name stands for, in its place.
func (p *cqParser) ref(name string, depth int, kind string, look func(string) (string, bool)) (cqNode, error) {
	if look == nil {
		if kind == "search" {
			return nil, cqErrorf("saved searches (search:%s) aren't supported: use the search itself", name)
		}
		return nil, cqErrorf("vl:%s can't be used here", name)
	}
	for _, n := range p.stack {
		if strings.EqualFold(n, kind+":"+name) {
			return nil, cqErrorf("%s:%q refers back to itself", kind, name)
		}
	}
	q, ok := look(name)
	if !ok {
		if kind == "vl" {
			return nil, cqErrorf("no dynamic shelf or virtual library named %q", name)
		}
		return nil, cqErrorf("no saved search named %q", name)
	}
	if depth > cqMaxDepth {
		return nil, cqErrorf("the search is nested too deeply")
	}
	fmt.Fprintf(p.key, "\x00%s:%s=%s", kind, name, q)
	p.stack = append(p.stack, kind+":"+name)
	defer func() { p.stack = p.stack[:len(p.stack)-1] }()
	n, err := p.compile(q, depth+1)
	if err != nil {
		if ce, ok := errors.AsType[*cqError](err); ok {
			return nil, cqErrorf("in %s:%q: %s", kind, name, ce.msg)
		}
		return nil, err
	}
	return n, nil
}

// cqFold compares text as Calibre does by default: without case or
// accents (its ICU "primary" strength). Punctuation counts.
func cqFold(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

type cqMode uint8

const (
	cqContains cqMode = iota
	cqExact
	cqHier // =.Parent: Parent and Parent.Child…
	cqRegex
	cqHas  // true
	cqNone // false
)

// cqText: the matching rule of a text value.
type cqText struct {
	mode cqMode
	s    string // folded
	re   *regexp.Regexp
}

func parseTextValue(v string) (cqText, error) {
	switch {
	case strings.EqualFold(v, "true"):
		return cqText{mode: cqHas}, nil
	case strings.EqualFold(v, "false"):
		return cqText{mode: cqNone}, nil
	case strings.HasPrefix(v, "=."):
		return cqText{mode: cqHier, s: cqFold(v[2:])}, nil
	case strings.HasPrefix(v, "="):
		return cqText{mode: cqExact, s: cqFold(v[1:])}, nil
	case strings.HasPrefix(v, "~"):
		re, err := regexp.Compile("(?i)" + v[1:])
		if err != nil {
			return cqText{}, cqErrorf("the regular expression %q isn't valid here (CalibreFast's are RE2: no look-arounds or back-references)", v[1:])
		}
		return cqText{mode: cqRegex, re: re}, nil
	case strings.HasPrefix(v, `\`):
		v = v[1:] // \= searches for "=" itself
	}
	if v == "" {
		return cqText{}, cqErrorf("a search term has no value")
	}
	return cqText{mode: cqContains, s: cqFold(v)}, nil
}

// one: whether a single value matches (not for cqHas / cqNone).
func (t cqText) one(v string) bool {
	switch t.mode {
	case cqRegex:
		return t.re.MatchString(v)
	case cqExact:
		return cqFold(v) == t.s
	case cqHier:
		f := cqFold(v)
		return f == t.s || strings.HasPrefix(f, t.s+".")
	}
	return strings.Contains(cqFold(v), t.s)
}

// cqTextTerm: a text field. For the fields kept as ids (authors, tags,
// series, publisher, languages) the ids that match are worked out once per
// catalog, not once per book.
type cqTextTerm struct {
	field string
	t     cqText
	mu    sync.Mutex
	cat   *catalog
	ids   map[int32]bool
}

func newTextTerm(field, value string) (cqNode, error) {
	t, err := parseTextValue(value)
	if err != nil {
		return nil, err
	}
	return &cqTextTerm{field: field, t: t}, nil
}

func (m *cqTextTerm) idSet(c *catalog) map[int32]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cat == c {
		return m.ids
	}
	names := map[int32]string{}
	switch m.field {
	case "authors":
		names = c.authorNames
	case "tags":
		names = c.tagNames
	case "series":
		names = c.seriesNames
	case "publisher":
		names = c.publisherNames
	}
	ids := map[int32]bool{}
	if m.field == "languages" {
		for id, code := range c.langCodes {
			name, _ := langcodes.DisplayName(code)
			if m.t.one(code) || m.t.one(name) {
				ids[id] = true
			}
		}
	} else {
		for id, name := range names {
			if m.t.one(name) {
				ids[id] = true
			}
		}
	}
	m.cat, m.ids = c, ids
	return ids
}

func (m *cqTextTerm) match(c *catalog, b *catalogBook) bool {
	var have []int32
	switch m.field {
	case "title":
		return m.single(b.Title)
	case "uuid":
		return m.single(b.UUID)
	case "formats":
		switch m.t.mode {
		case cqHas:
			return len(b.Formats) > 0
		case cqNone:
			return len(b.Formats) == 0
		}
		for _, f := range b.Formats {
			if m.t.one(f) {
				return true
			}
		}
		return false
	case "authors":
		have = b.AuthorIDs
	case "tags":
		have = b.TagIDs
	case "languages":
		have = b.LangIDs
	case "series":
		if b.Series != 0 {
			have = []int32{b.Series}
		}
	case "publisher":
		if b.Publisher != 0 {
			have = []int32{b.Publisher}
		}
	}
	switch m.t.mode {
	case cqHas:
		return len(have) > 0
	case cqNone:
		return len(have) == 0
	}
	return anyIn(have, m.idSet(c))
}

func (m *cqTextTerm) single(v string) bool {
	switch m.t.mode {
	case cqHas:
		return v != ""
	case cqNone:
		return v == ""
	}
	return m.t.one(v)
}

type cqCover bool

func (m cqCover) match(_ *catalog, b *catalogBook) bool { return b.HasCover == bool(m) }

// cqIdentTerm: identifiers:type:value, identifiers:=type:value,
// identifiers:type: (has one of that type), identifiers:true / false, or
// identifiers:value (any identifier's "type:value").
type cqIdentTerm struct {
	typ    *cqText // nil: any type
	val    cqText
	any    bool // identifiers:true / false
	negate bool
}

func newIdentTerm(v string) (cqNode, error) {
	switch strings.ToLower(v) {
	case "true":
		return &cqIdentTerm{any: true}, nil
	case "false":
		return &cqIdentTerm{any: true, negate: true}, nil
	}
	exact := strings.HasPrefix(v, "=")
	typ, val, ok := strings.Cut(strings.TrimPrefix(v, "="), ":")
	if !ok {
		t, err := parseTextValue(v)
		if err != nil {
			return nil, err
		}
		return &cqIdentTerm{val: t}, nil
	}
	if typ == "" {
		return nil, cqErrorf("identifiers: needs a type, as in identifiers:isbn:")
	}
	tt := cqText{mode: cqContains, s: cqFold(typ)}
	vt := cqText{mode: cqHas}
	if exact {
		tt.mode = cqExact
	}
	switch {
	case val == "" || strings.EqualFold(val, "true"):
	case strings.EqualFold(val, "false"):
		vt.mode = cqNone
	case exact:
		vt = cqText{mode: cqExact, s: cqFold(val)}
	default:
		var err error
		if vt, err = parseTextValue(val); err != nil {
			return nil, err
		}
	}
	return &cqIdentTerm{typ: &tt, val: vt}, nil
}

func (m *cqIdentTerm) match(_ *catalog, b *catalogBook) bool {
	if m.any {
		return (len(b.Identifiers) > 0) != m.negate
	}
	if m.typ == nil {
		for _, id := range b.Identifiers {
			if m.val.one(id) {
				return true
			}
		}
		return false
	}
	found := false
	for _, id := range b.Identifiers {
		typ, val, _ := strings.Cut(id, ":")
		if !m.typ.one(typ) {
			continue
		}
		found = true
		if m.val.mode == cqHas || (m.val.mode != cqNone && m.val.one(val)) {
			return true
		}
	}
	return m.val.mode == cqNone && !found
}

// cqOp: a comparison, for numbers and dates. Calibre's default is equality.
type cqOp uint8

const (
	cqEq cqOp = iota
	cqNe
	cqGt
	cqGe
	cqLt
	cqLe
)

func cutOp(v string) (cqOp, string) {
	for _, o := range []struct {
		s  string
		op cqOp
	}{{">=", cqGe}, {"<=", cqLe}, {"!=", cqNe}, {">", cqGt}, {"<", cqLt}, {"=", cqEq}} {
		if strings.HasPrefix(v, o.s) {
			return o.op, strings.TrimSpace(v[len(o.s):])
		}
	}
	return cqEq, v
}

func (o cqOp) cmp(n int) bool {
	switch o {
	case cqNe:
		return n != 0
	case cqGt:
		return n > 0
	case cqGe:
		return n >= 0
	case cqLt:
		return n < 0
	case cqLe:
		return n <= 0
	}
	return n == 0
}

type cqNumTerm struct {
	field string
	op    cqOp
	n     float64
	has   int8 // 1: true, -1: false, 0: compare
}

func newNumTerm(field, v string) (cqNode, error) {
	switch strings.ToLower(v) {
	case "true":
		return &cqNumTerm{field: field, has: 1}, nil
	case "false":
		return &cqNumTerm{field: field, has: -1}, nil
	}
	op, rest := cutOp(v)
	n, err := strconv.ParseFloat(rest, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return nil, cqErrorf("%s: takes a number, as in %s:>=3", field, field)
	}
	return &cqNumTerm{field: field, op: op, n: n}, nil
}

func (m *cqNumTerm) match(_ *catalog, b *catalogBook) bool {
	var v float64
	have := true
	switch m.field {
	case "rating":
		v = float64(b.Rating) / 2
		have = b.Rating > 0
	case "series_index":
		v = b.SeriesIndex
		have = b.Series != 0
	}
	switch m.has {
	case 1:
		return have
	case -1:
		return !have
	}
	if m.field == "rating" && !have {
		v = 0 // Calibre compares an unrated book as 0 stars
	}
	return m.compare(v)
}

func (m *cqNumTerm) compare(v float64) bool {
	switch {
	case v < m.n:
		return m.op.cmp(-1)
	case v > m.n:
		return m.op.cmp(1)
	}
	return m.op.cmp(0)
}

// cqDateTerm compares a date at the precision the query gives: a year
// (2020), a month (2020-03, thismonth) or a day (2020-03-15, today,
// yesterday, 30daysago), in the server's time zone, as Calibre does in its
// user's.
type cqDateTerm struct {
	field string
	op    cqOp
	prec  int // 1 year, 2 month, 3 day
	y     int
	mo    time.Month
	d     int
	has   int8
}

var cqDaysAgo = regexp.MustCompile(`^(\d{1,5})daysago$`)

func newDateTerm(field, v string, now time.Time) (cqNode, error) {
	switch strings.ToLower(v) {
	case "true":
		return &cqDateTerm{field: field, has: 1}, nil
	case "false":
		return &cqDateTerm{field: field, has: -1}, nil
	}
	op, rest := cutOp(v)
	m := &cqDateTerm{field: field, op: op}
	now = now.In(time.Local)
	lower := strings.ToLower(rest)
	setDay := func(t time.Time) { m.prec, m.y, m.mo, m.d = 3, t.Year(), t.Month(), t.Day() }
	switch {
	case lower == "today":
		setDay(now)
	case lower == "yesterday":
		setDay(now.AddDate(0, 0, -1))
	case lower == "thismonth":
		m.prec, m.y, m.mo = 2, now.Year(), now.Month()
	case cqDaysAgo.MatchString(lower):
		n, _ := strconv.Atoi(cqDaysAgo.FindStringSubmatch(lower)[1])
		setDay(now.AddDate(0, 0, -n))
	default:
		for _, f := range []struct {
			layout string
			prec   int
		}{{"2006-01-02", 3}, {"2006-01", 2}, {"2006", 1}} {
			if t, err := time.Parse(f.layout, rest); err == nil {
				m.prec, m.y, m.mo, m.d = f.prec, t.Year(), t.Month(), t.Day()
				return m, nil
			}
		}
		return nil, cqErrorf("%s: takes a date such as 2020, 2020-03, 2020-03-15, today, thismonth or 30daysago", field)
	}
	return m, nil
}

// cqParseDate reads a date as metadata.db keeps it; ok is false for none
// (empty, or Calibre's "undefined" year 101).
func cqParseDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05-07:00", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			if t.Year() <= 101 {
				return time.Time{}, false
			}
			return t.In(time.Local), true
		}
	}
	return time.Time{}, false
}

func (m *cqDateTerm) match(_ *catalog, b *catalogBook) bool {
	raw := b.Timestamp
	if m.field == "pubdate" {
		raw = b.PubDate
	}
	return m.matchDate(cqParseDate(raw))
}

func (m *cqDateTerm) matchDate(t time.Time, ok bool) bool {
	switch m.has {
	case 1:
		return ok
	case -1:
		return !ok
	}
	if !ok {
		return false
	}
	n := cmpInt(t.Year(), m.y)
	if n == 0 && m.prec >= 2 {
		n = cmpInt(int(t.Month()), int(m.mo))
	}
	if n == 0 && m.prec >= 3 {
		n = cmpInt(t.Day(), m.d)
	}
	return m.op.cmp(n)
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// Saved searches (import only)
// ---------------------------------------------------------------------------

// expandSavedSearches replaces each search:Name in q with its saved
// search, in parentheses, so the query stands on its own once imported.
func expandSavedSearches(q string, saved map[string]string) (string, error) {
	return expandSaved(q, saved, 0)
}

func expandSaved(q string, saved map[string]string, depth int) (string, error) {
	if depth > 8 {
		return "", cqErrorf("saved searches refer to each other too deeply")
	}
	toks, err := cqTokenize(q)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	last := 0
	for _, t := range toks {
		if t.kind != cqWord {
			continue
		}
		name, value, ok := strings.Cut(t.text, ":")
		if !ok || !strings.EqualFold(name, "search") {
			continue
		}
		value = strings.TrimPrefix(value, "=")
		s, ok := lookupFold(saved, value)
		if !ok {
			return "", cqErrorf("no saved search named %q", value)
		}
		inner, err := expandSaved(s, saved, depth+1)
		if err != nil {
			return "", err
		}
		b.WriteString(q[last:t.start])
		b.WriteByte('(')
		b.WriteString(inner)
		b.WriteByte(')')
		last = t.end
	}
	b.WriteString(q[last:])
	out := b.String()
	if len(out) > cqMaxLen {
		return "", cqErrorf("the search is too long once its saved searches are put in")
	}
	return out, nil
}

// lookupFold finds name in m, as Calibre does: case doesn't count.
func lookupFold(m map[string]string, name string) (string, bool) {
	if v, ok := m[name]; ok {
		return v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

// ---------------------------------------------------------------------------
// Evaluating, with a cache
// ---------------------------------------------------------------------------

var cqCache struct {
	sync.Mutex
	cat     *catalog
	results map[string][]int32
}

const cqCacheSize = 512

// evalCalibreQuery: the slots of the library books cq matches, newest
// added first (as Latest). Cached per catalog and query.
func evalCalibreQuery(c *catalog, cq *cqCompiled) []int32 {
	cqCache.Lock()
	if cqCache.cat == c {
		if r, ok := cqCache.results[cq.key]; ok {
			cqCache.Unlock()
			return r
		}
	}
	cqCache.Unlock()

	out := []int32{}
	for _, i := range c.latest() {
		if cq.root.match(c, &c.books[i]) {
			out = append(out, i)
		}
	}

	cqCache.Lock()
	defer cqCache.Unlock()
	if cqCache.cat != c || len(cqCache.results) >= cqCacheSize {
		cqCache.cat, cqCache.results = c, map[string][]int32{}
	}
	cqCache.results[cq.key] = out
	return out
}

// ---------------------------------------------------------------------------
// Custom columns
// ---------------------------------------------------------------------------

// cqCustomTerm: #label:value, matched by the column's datatype against the
// book's cell in the catalog (catalogBook.Custom). The column is looked up
// by label when the search is compiled, so a renamed or deleted column
// makes the search fail with a reason rather than match nothing.
type cqCustomTerm struct {
	col  customColumn
	text cqText      // text, enumeration, series
	num  *cqNumTerm  // int, float, rating (stars)
	date *cqDateTerm // datetime
	want int8        // bool: 1 yes, -1 no, 0 no value
}

func newCustomTerm(name, value string) (cqNode, error) {
	col, ok := customColumnByLabel(currentCatalog().customCols, name)
	if !ok {
		return nil, cqErrorf("the library has no custom column %s", name)
	}
	if !col.inCatalog() {
		if col.Datatype == "comments" {
			return nil, cqErrorf("%s is a long-text column, which isn't searchable here", name)
		}
		return nil, cqErrorf("%s is a kind of column CalibreFast can't search (%s)", name, col.Datatype)
	}
	m := &cqCustomTerm{col: col}
	switch col.Datatype {
	case "text", "enumeration", "series":
		t, err := parseTextValue(value)
		if err != nil {
			return nil, err
		}
		m.text = t
	case "int", "float", "rating":
		n, err := newNumTerm("custom", value)
		if err != nil {
			return nil, cqErrorf("%s takes a number, as in %s:>=3", name, name)
		}
		m.num = n.(*cqNumTerm)
	case "datetime":
		d, err := newDateTerm("custom", value, time.Now())
		if err != nil {
			return nil, cqErrorf("%s takes a date such as 2020, 2020-03, 2020-03-15, today, thismonth or 30daysago", name)
		}
		m.date = d.(*cqDateTerm)
	case "bool":
		switch strings.ToLower(value) {
		case "true", "yes", "checked":
			m.want = 1
		case "false", "no", "unchecked":
			m.want = -1
		case "empty", "blank":
		default:
			return nil, cqErrorf("%s takes yes, no or empty", name)
		}
	}
	return m, nil
}

func (m *cqCustomTerm) match(_ *catalog, b *catalogBook) bool {
	cell, has := b.custom(m.col.ID)
	switch m.col.Datatype {
	case "text", "enumeration", "series":
		has = has && len(cell.Names) > 0
		switch m.text.mode {
		case cqHas:
			return has
		case cqNone:
			return !has
		}
		for _, v := range cell.Names {
			if m.text.one(v) {
				return true
			}
		}
		return false
	case "int", "float", "rating":
		v := cell.Num
		if m.col.Datatype == "rating" {
			v /= 2 // stars, as for rating:
			has = has && cell.Num > 0
		}
		switch m.num.has {
		case 1:
			return has
		case -1:
			return !has
		}
		if !has {
			if m.col.Datatype != "rating" {
				return false // no value isn't 0
			}
			v = 0
		}
		return m.num.compare(v)
	case "datetime":
		if !has {
			return m.date.matchDate(time.Time{}, false)
		}
		return m.date.matchDate(cqParseDate(cell.Date))
	case "bool":
		switch m.want {
		case 1:
			return has && cell.Num != 0
		case -1:
			return has && cell.Num == 0
		}
		return !has
	}
	return false
}
