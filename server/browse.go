package main

// Filtered browsing: Latest narrowed by any mix of facets (authors, tags,
// series, publishers, languages, formats, rating, when added, the user's
// reading status and shelves), from the in-memory catalog. The filter rail
// (web/filter-rail.ts) keeps its state in the page's URL, and the grid asks
// /api/browse for its pages with the same query.
//
// Within a facet the values are alternatives (OR); facets combine (AND). A
// value that names nothing matches nothing: it never widens the result.
// Facet values are names, as the category pages' links use them (authors in
// comma form, catalog.go), except shelves (by id: names aren't unique),
// languages (their codes) and the fixed rating/added/status values.
//
// A category page (/lang/English, /author/…: aggregate.go) is the library
// limited to its value: its scope (scopeParam, scopeValueParam), the value
// and, for a group, its members (groups.resolve). The scope isn't a choice
// in the rail: every book outside it is left out of the books and of every
// count, and the rail filters within it.

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The facets, in the rail's order. User input is only compared against these.
const (
	facetAuthor    = "author"
	facetTag       = "tag"
	facetSeries    = "series"
	facetPublisher = "publisher"
	facetLang      = "lang"
	facetFormat    = "format"
	facetRating    = "rating"
	facetAdded     = "added"
	facetStatus    = "status"
	facetShelf     = "shelf"
)

var browseFacets = []string{facetStatus, facetShelf, facetAuthor, facetSeries, facetTag, facetPublisher, facetLang, facetFormat, facetRating, facetAdded}

// browseFacetPerUser: only for a signed-in user, from their own data.
func browseFacetPerUser(f string) bool { return f == facetStatus || f == facetShelf }

// The scope's parameters: a name facet (scopeCategories) and a category
// page's value, as in its URL.
const (
	scopeParam      = "scope"
	scopeValueParam = "scope_value"
)

// scopeCategories: the name facets a category page can scope the rail to,
// and the category (aggregate.go) each is.
var scopeCategories = map[string]string{
	facetAuthor:    "author",
	facetTag:       "tag",
	facetSeries:    "series",
	facetPublisher: "publisher",
	facetLang:      "language",
}

// scopeFacet: the facet that scopes a category's pages ("" for none).
func scopeFacet(categoryKey string) string {
	for f, k := range scopeCategories {
		if k == categoryKey {
			return f
		}
	}
	return ""
}

// statusNone: books the user gave no status.
const statusNone = "none"

// The added facet's values: how far back.
var addedSpans = []struct {
	Key  string
	Span time.Duration
}{
	{"7d", 7 * 24 * time.Hour},
	{"30d", 30 * 24 * time.Hour},
	{"1y", 365 * 24 * time.Hour},
}

// addedSince: the books.timestamp of span ago (Calibre keeps UTC,
// "2006-01-02 15:04:05.000000+00:00": as strings, they sort by time).
func addedSince(span time.Duration) string {
	return time.Now().UTC().Add(-span).Format("2006-01-02 15:04:05")
}

// browseMaxValues bounds the values one facet takes from a URL.
const browseMaxValues = 50

// browseFacetLimit: values listed per facet, unless all are asked for.
const browseFacetLimit = 50

// browseQuery is a parsed filter, ready to match catalog books.
type browseQuery struct {
	cat *catalog
	q   string // search text (search.go syntax), "" for none

	// Name facets: nil when not filtered by it; a non-nil empty set
	// matches nothing (names that aren't in the library).
	ids     map[string]map[int32]bool // author, tag, series, publisher, lang
	formats map[string]bool
	rating  uint8  // minimum, in half-stars (0: any)
	since   string // books.timestamp lower bound, "" for any
	added   string // the added key, as given
	status  map[string]bool
	shelves []int64

	// The scope (a category page): facet, the ids of its value or group's
	// members, and the members' names. scope is "" for none. scopeFocusIDs is
	// set when scope_value names a specific member of a multi-member group
	// rather than the group itself; those books lead.
	scope         string
	scopeIDs      map[int32]bool
	scopeFocusIDs map[int32]bool
	scopeMembers  map[string]bool
	scopeGrouped  bool

	// The signed-in user's data, read once per query when filtered by it.
	user      *User
	statusOf  map[string]string // uuid → status
	onShelves map[string]bool   // uuids on any of shelves
	search    map[int32]bool    // slots that match q

	// The custom columns' facets (custom_columns.go), all of them, in the
	// rail's order, and what's chosen in each (nil: not filtered by it).
	customFacets []customFacet
	customWant   []map[string]bool
}

// browseParams: the query's filter parameters, in a fixed order, without
// sort and page: the grid's page URL is built from it.
func browseParams(v url.Values) url.Values {
	out := url.Values{}
	if f := v.Get(scopeParam); scopeCategories[f] != "" {
		if sv := v.Get(scopeValueParam); sv != "" {
			out.Set(scopeParam, f)
			out.Set(scopeValueParam, sv)
		}
	}
	if q := strings.TrimSpace(v.Get("q")); q != "" {
		out.Set("q", q)
	}
	for _, f := range browseFacets {
		var vals []string
		for _, s := range v[f] {
			if s = strings.TrimSpace(s); s != "" && !slices.Contains(vals, s) {
				vals = append(vals, s)
			}
		}
		if len(vals) > browseMaxValues {
			vals = vals[:browseMaxValues]
		}
		if len(vals) > 0 {
			out[f] = vals
		}
	}
	for _, cf := range customFacetsOf(currentCatalog()) {
		var vals []string
		for _, s := range v[cf.Key] {
			if s = strings.TrimSpace(s); s != "" && !slices.Contains(vals, s) {
				vals = append(vals, s)
			}
		}
		if len(vals) > browseMaxValues {
			vals = vals[:browseMaxValues]
		}
		if len(vals) > 0 {
			out[cf.Key] = vals
		}
	}
	return out
}

// facetNames: a name facet's values by id, nil for the other facets.
func (c *catalog) facetNames(f string) map[int32]string {
	switch f {
	case facetAuthor:
		return c.authorNames
	case facetTag:
		return c.tagNames
	case facetSeries:
		return c.seriesNames
	case facetPublisher:
		return c.publisherNames
	case facetLang:
		return c.langCodes
	}
	return nil
}

// parseBrowse reads the filter from params (browseParams), for user (nil
// when signed out). It fails only if ctx ends while searching.
func parseBrowse(ctx context.Context, c *catalog, params url.Values, user *User) (*browseQuery, error) {
	bq := &browseQuery{cat: c, user: user, ids: map[string]map[int32]bool{}}
	if f := params.Get(scopeParam); scopeCategories[f] != "" {
		// As the category page has it: the value, or its group's members,
		// compared as metadata.db's names are (aggregate.go: IN (…)).
		sv := params.Get(scopeValueParam)
		name, members, grouped := groups.resolve(scopeCategories[f], sv)
		bq.scope, bq.scopeGrouped = f, grouped
		bq.scopeMembers = map[string]bool{}
		for _, m := range members {
			bq.scopeMembers[m] = true
		}
		focus := groupFocusMember(name, members, grouped, sv)
		bq.scopeIDs = map[int32]bool{}
		for id, n := range c.facetNames(f) {
			if bq.scopeMembers[n] {
				bq.scopeIDs[id] = true
				if focus != "" && strings.EqualFold(n, focus) {
					if bq.scopeFocusIDs == nil {
						bq.scopeFocusIDs = map[int32]bool{}
					}
					bq.scopeFocusIDs[id] = true
				}
			}
		}
	}
	for _, f := range []string{facetAuthor, facetTag, facetSeries, facetPublisher, facetLang} {
		byID := c.facetNames(f)
		vals := params[f]
		if len(vals) == 0 {
			continue
		}
		want := map[string]bool{}
		for _, v := range vals {
			want[v] = true
		}
		set := map[int32]bool{}
		for id, name := range byID {
			if want[name] {
				set[id] = true
			}
		}
		bq.ids[f] = set
	}
	if vals := params[facetFormat]; len(vals) > 0 {
		bq.formats = map[string]bool{}
		for _, v := range vals {
			bq.formats[strings.ToLower(strings.TrimPrefix(v, "."))] = true
		}
	}
	if v := params.Get(facetRating); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 5 {
			bq.rating = uint8(n * 2)
		} else {
			bq.rating = 255 // not a rating: nothing matches
		}
	}
	if v := params.Get(facetAdded); v != "" {
		bq.added = v
		bq.since = "￿" // unknown span: nothing matches
		for _, s := range addedSpans {
			if s.Key == v {
				bq.since = addedSince(s.Span)
			}
		}
	}
	if vals := params[facetStatus]; len(vals) > 0 {
		bq.status = map[string]bool{}
		for _, v := range vals {
			if readingStatuses[v] || v == statusNone {
				bq.status[v] = true
			}
		}
	}
	if vals := params[facetShelf]; len(vals) > 0 {
		bq.shelves = []int64{}
		for _, v := range vals {
			if id, err := strconv.ParseInt(v, 10, 64); err == nil {
				bq.shelves = append(bq.shelves, id)
			}
		}
	}
	bq.customFacets = customFacetsOf(c)
	bq.customWant = make([]map[string]bool, len(bq.customFacets))
	for k, cf := range bq.customFacets {
		if vals := params[cf.Key]; len(vals) > 0 {
			bq.customWant[k] = map[string]bool{}
			for _, v := range vals {
				bq.customWant[k][v] = true
			}
		}
	}
	if err := bq.loadUserData(); err != nil {
		return nil, err
	}
	if q := params.Get("q"); q != "" {
		bq.q = q
		res, err := runSearch(ctx, q)
		if err != nil {
			return nil, err
		}
		bq.search = make(map[int32]bool, len(res.slots))
		for _, s := range res.slots {
			bq.search[s] = true
		}
	}
	return bq, nil
}

// loadUserData reads the statuses and shelves the user needs, always (for
// the facet counts) when signed in.
func (bq *browseQuery) loadUserData() error {
	if bq.user == nil {
		return nil
	}
	statuses, err := statusByBook(bq.user.ID)
	if err != nil {
		return err
	}
	bq.statusOf = statuses
	if len(bq.shelves) > 0 {
		bq.onShelves = map[string]bool{}
		for _, id := range bq.shelves {
			uuids, err := browseShelfUUIDs(bq.user, id)
			if err != nil {
				return err
			}
			for _, u := range uuids {
				bq.onShelves[u] = true
			}
		}
	}
	return nil
}

// statusByBook: every book the user gave a reading status, uuid → status.
func statusByBook(userID int64) (map[string]string, error) {
	rows, err := appDB.Query(`SELECT book_uuid, status FROM reading_status WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var uuid, status string
		if err := rows.Scan(&uuid, &status); err != nil {
			return nil, err
		}
		out[uuid] = status
	}
	return out, rows.Err()
}

// browseShelfSQL: the shelves the filter offers user ?1: their own and the
// ones they help with. Global and others' shared shelves have pages of
// their own; these are the user's working lists.
const browseShelfSQL = `(s.owner_id = ?1 OR EXISTS (SELECT 1 FROM shelf_members m WHERE m.shelf_id = s.id AND m.user_id = ?1))`

// browseShelfUUIDs: the books on shelf id, if it's one of user's (else none).
func browseShelfUUIDs(u *User, id int64) ([]string, error) {
	return scanStrings(appDB.Query(`SELECT b.book_uuid FROM shelf_books b JOIN shelves s ON s.id = b.shelf_id
		WHERE s.id = ?2 AND `+browseShelfSQL, u.ID, id))
}

type browseShelf struct {
	id    int64
	name  string
	books map[string]bool
}

// browseShelves: the user's shelves (browseShelfSQL) and their books, by name.
func browseShelves(u *User) ([]browseShelf, error) {
	rows, err := appDB.Query(`SELECT s.id, s.name, b.book_uuid FROM shelves s
		LEFT JOIN shelf_books b ON b.shelf_id = s.id
		WHERE `+browseShelfSQL+` ORDER BY s.name COLLATE NOCASE, s.id`, u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []browseShelf
	for rows.Next() {
		var id int64
		var name string
		var uuid *string
		if err := rows.Scan(&id, &name, &uuid); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].id != id {
			out = append(out, browseShelf{id: id, name: name, books: map[string]bool{}})
		}
		if uuid != nil {
			out[len(out)-1].books[*uuid] = true
		}
	}
	return out, rows.Err()
}

// scopeMemberCounts: how many books of the library each of a category
// page's values has (the group's members), by name, for the page's member
// links (aggregate.go: railMembers).
func scopeMemberCounts(c *catalog, facet, value string) map[string]int {
	bq, err := parseBrowse(context.Background(), c, url.Values{scopeParam: {facet}, scopeValueParam: {value}}, nil)
	if err != nil {
		return nil
	}
	names := c.facetNames(facet)
	out := map[string]int{}
	for i := range c.books {
		b := &c.books[i]
		if b.Removed || !bq.inScope(b) {
			continue
		}
		for _, id := range bookFacetIDs(b, facet) {
			if bq.scopeIDs[id] {
				out[names[id]]++
			}
		}
	}
	return out
}

// scopeFacetCounts: how many books in a category page's scope (facet,
// value) each of another facet's names has, e.g. a series' authors.
func scopeFacetCounts(c *catalog, facet, value, other string) map[string]int {
	bq, err := parseBrowse(context.Background(), c, url.Values{scopeParam: {facet}, scopeValueParam: {value}}, nil)
	if err != nil {
		return nil
	}
	names := c.facetNames(other)
	out := map[string]int{}
	for i := range c.books {
		b := &c.books[i]
		if b.Removed || !bq.inScope(b) {
			continue
		}
		for _, id := range bookFacetIDs(b, other) {
			if n, ok := names[id]; ok && n != "" {
				out[n]++
			}
		}
	}
	return out
}

// bookFacetIDs: book b's ids in a name facet.
func bookFacetIDs(b *catalogBook, facet string) []int32 {
	switch facet {
	case facetAuthor:
		return b.AuthorIDs
	case facetTag:
		return b.TagIDs
	case facetLang:
		return b.LangIDs
	case facetSeries:
		return []int32{b.Series}
	case facetPublisher:
		return []int32{b.Publisher}
	}
	return nil
}

// boolFirst orders true before false.
func boolFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}

func anyIn(ids []int32, set map[int32]bool) bool {
	for _, id := range ids {
		if set[id] {
			return true
		}
	}
	return false
}

// bookInFacetSet reports whether book b has any id in set for facet.
func bookInFacetSet(b *catalogBook, facet string, set map[int32]bool) bool {
	switch facet {
	case facetAuthor:
		return anyIn(b.AuthorIDs, set)
	case facetTag:
		return anyIn(b.TagIDs, set)
	case facetSeries:
		return set[b.Series]
	case facetPublisher:
		return set[b.Publisher]
	case facetLang:
		return anyIn(b.LangIDs, set)
	}
	return false
}

// inScope: whether book b is in the query's scope (any book without one).
func (bq *browseQuery) inScope(b *catalogBook) bool {
	if bq.scope == "" {
		return true
	}
	return bookInFacetSet(b, bq.scope, bq.scopeIDs)
}

// fails: the facets (bits, by index in browseFacets) book i doesn't match;
// bit len(browseFacets) for the search text, len(browseFacets)+1 for the
// scope (so a book outside it counts in no facet), then one per custom
// column's facet (customFacetBit). 0: it matches.
func (bq *browseQuery) fails(i int32) uint64 {
	b := &bq.cat.books[i]
	var m uint64
	bit := func(f string) uint64 { return 1 << slices.Index(browseFacets, f) }
	for k, cf := range bq.customFacets {
		if want := bq.customWant[k]; want != nil && !cf.matches(b, want) {
			m |= customFacetBit(k)
		}
	}
	if !bq.inScope(b) {
		m |= 1 << (len(browseFacets) + 1)
	}
	if set, ok := bq.ids[facetAuthor]; ok && !anyIn(b.AuthorIDs, set) {
		m |= bit(facetAuthor)
	}
	if set, ok := bq.ids[facetTag]; ok && !anyIn(b.TagIDs, set) {
		m |= bit(facetTag)
	}
	if set, ok := bq.ids[facetSeries]; ok && !set[b.Series] {
		m |= bit(facetSeries)
	}
	if set, ok := bq.ids[facetPublisher]; ok && !set[b.Publisher] {
		m |= bit(facetPublisher)
	}
	if set, ok := bq.ids[facetLang]; ok && !anyIn(b.LangIDs, set) {
		m |= bit(facetLang)
	}
	if bq.formats != nil && !slices.ContainsFunc(b.Formats, func(f string) bool { return bq.formats[f] }) {
		m |= bit(facetFormat)
	}
	if bq.rating > 0 && b.Rating < bq.rating {
		m |= bit(facetRating)
	}
	if bq.since != "" && b.Timestamp < bq.since {
		m |= bit(facetAdded)
	}
	if bq.status != nil {
		s := statusNone
		if v, ok := bq.statusOf[b.UUID]; ok {
			s = v
		}
		if !bq.status[s] || bq.user == nil {
			m |= bit(facetStatus)
		}
	}
	if bq.shelves != nil && !bq.onShelves[b.UUID] {
		m |= bit(facetShelf)
	}
	if bq.search != nil && !bq.search[i] {
		m |= 1 << len(browseFacets)
	}
	return m
}

// order: the matching books sorted by key (a key of latestAPISorts, or
// best with search text).
func (bq *browseQuery) order(ctx context.Context, key string) ([]int32, error) {
	var base []int32
	if bq.q != "" {
		res, err := runSearch(ctx, bq.q)
		if err != nil {
			return nil, err
		}
		sortKey, rev := strings.CutSuffix(key, revSuffix)
		base = res.inOrder(sortKey)
		if rev {
			base = reverseSlots(bq.cat, base, sortKey)
		}
	} else {
		base = latestOrder(bq.cat, key) // reversed itself (orderKey)
	}
	out := make([]int32, 0, len(base)/4)
	if len(bq.scopeFocusIDs) > 0 {
		var rest []int32
		for _, s := range base {
			if !bq.cat.books[s].Removed && bq.fails(s) == 0 {
				if bookInFacetSet(&bq.cat.books[s], bq.scope, bq.scopeFocusIDs) {
					out = append(out, s)
				} else {
					rest = append(rest, s)
				}
			}
		}
		return append(out, rest...), nil
	}
	for _, s := range base {
		if !bq.cat.books[s].Removed && bq.fails(s) == 0 {
			out = append(out, s)
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Facet counts
// ---------------------------------------------------------------------------

// facetValue: one choice in the rail. Value is what goes in the URL; Name
// what to show.
type facetValue struct {
	Value    string `json:"value"`
	Name     string `json:"name"`
	Count    int    `json:"count"`
	Selected bool   `json:"selected,omitempty"`
}

type facetList struct {
	Values []facetValue `json:"values"`
	More   int          `json:"more,omitempty"` // values not listed (browseFacetLimit)
}

type facetsResponse struct {
	Total  int                  `json:"total"`
	Facets map[string]facetList `json:"facets"`
}

// facets counts, for each facet, the books that match every other facet,
// by this facet's values: so choosing a value doesn't hide its siblings.
// all: one facet listed in full ("" for none).
func (bq *browseQuery) facets(all string) (facetsResponse, error) {
	c := bq.cat
	n := len(browseFacets)
	counts := make([]map[string]int, n)
	for i := range counts {
		counts[i] = map[string]int{}
	}
	var shelves []browseShelf
	if bq.user != nil {
		var err error
		if shelves, err = browseShelves(bq.user); err != nil {
			return facetsResponse{}, err
		}
	}
	idx := func(f string) int { return slices.Index(browseFacets, f) }
	since := make([]string, len(addedSpans))
	for k, s := range addedSpans {
		since[k] = addedSince(s.Span)
	}
	customCounts := make([]map[string]int, len(bq.customFacets))
	for k := range customCounts {
		customCounts[k] = map[string]int{}
	}
	total := 0
	for i := range c.books {
		b := &c.books[i]
		if b.Removed {
			continue
		}
		m := bq.fails(int32(i))
		if m == 0 {
			total++
		}
		// Counted in facet f when f is all that fails (or nothing does).
		in := func(f string) bool { k := idx(f); return m == 0 || m == 1<<k }
		add := func(f, v string) { counts[idx(f)][v]++ }
		for k, cf := range bq.customFacets {
			if m == 0 || m == customFacetBit(k) {
				for _, v := range cf.values(b) {
					customCounts[k][v]++
				}
			}
		}
		if in(facetAuthor) {
			for _, id := range b.AuthorIDs {
				add(facetAuthor, c.authorNames[id])
			}
		}
		if in(facetTag) {
			for _, id := range b.TagIDs {
				add(facetTag, c.tagNames[id])
			}
		}
		if in(facetSeries) && b.Series != 0 {
			add(facetSeries, c.seriesNames[b.Series])
		}
		if in(facetPublisher) && b.Publisher != 0 {
			add(facetPublisher, c.publisherNames[b.Publisher])
		}
		if in(facetLang) {
			for _, id := range b.LangIDs {
				add(facetLang, c.langCodes[id])
			}
		}
		if in(facetFormat) {
			for _, f := range b.Formats {
				add(facetFormat, f)
			}
		}
		if in(facetRating) {
			for s := 1; s <= 5 && int(b.Rating) >= s*2; s++ {
				add(facetRating, strconv.Itoa(s)) // at least s stars
			}
		}
		if in(facetAdded) {
			for k, s := range addedSpans {
				if b.Timestamp >= since[k] {
					add(facetAdded, s.Key)
				}
			}
		}
		if bq.user != nil && in(facetStatus) {
			s := statusNone
			if v, ok := bq.statusOf[b.UUID]; ok {
				s = v
			}
			add(facetStatus, s)
		}
		if in(facetShelf) {
			for _, sh := range shelves {
				if sh.books[b.UUID] {
					add(facetShelf, strconv.FormatInt(sh.id, 10))
				}
			}
		}
	}

	out := facetsResponse{Total: total, Facets: map[string]facetList{}}
	for k, f := range browseFacets {
		if browseFacetPerUser(f) && bq.user == nil {
			continue
		}
		out.Facets[f] = bq.facetList(f, counts[k], shelves, all == f)
	}
	for k, cf := range bq.customFacets {
		out.Facets[cf.Key] = bq.facetList(cf.Key, customCounts[k], nil, all == cf.Key)
	}
	return out, nil
}

// selected: the values of facet f in the query.
func (bq *browseQuery) selected(f string) map[string]bool {
	sel := map[string]bool{}
	switch f {
	case facetFormat:
		for v := range bq.formats {
			sel[v] = true
		}
	case facetRating:
		if bq.rating > 0 && bq.rating <= 10 {
			sel[strconv.Itoa(int(bq.rating/2))] = true
		}
	case facetAdded:
		if bq.added != "" {
			sel[bq.added] = true
		}
	case facetStatus:
		for v := range bq.status {
			sel[v] = true
		}
	case facetShelf:
		for _, id := range bq.shelves {
			sel[strconv.FormatInt(id, 10)] = true
		}
	default:
		if k := slices.IndexFunc(bq.customFacets, func(cf customFacet) bool { return cf.Key == f }); k >= 0 {
			for v := range bq.customWant[k] {
				sel[v] = true
			}
			return sel
		}
		names := bq.cat.facetNames(f)
		for id := range bq.ids[f] {
			sel[names[id]] = true
		}
	}
	return sel
}

// labelLangCodes: languages a group gathers (eng, en and en-US, all
// "English") are still chosen one code at a time, so a name more than one
// value shares carries its code: "English (eng)", "English (en-US)".
func labelLangCodes(vals []facetValue) {
	seen := map[string]int{}
	for _, v := range vals {
		seen[v.Name]++
	}
	for i, v := range vals {
		if seen[v.Name] > 1 {
			vals[i].Name = v.Name + " (" + v.Value + ")"
		}
	}
}

// facetList: facet f's values with counts. The fixed facets keep their
// order; the rest go most books first, the chosen ones always listed. In
// the scope's facet, a group's members come first; a single value, which
// every book in scope has, isn't offered.
func (bq *browseQuery) facetList(f string, counts map[string]int, shelves []browseShelf, all bool) facetList {
	sel := bq.selected(f)
	vals := []facetValue{}
	fixed := func(keys []string, label func(string) string) {
		for _, k := range keys {
			if counts[k] > 0 || sel[k] {
				vals = append(vals, facetValue{Value: k, Name: label(k), Count: counts[k], Selected: sel[k]})
			}
		}
	}
	switch f {
	case facetRating:
		fixed([]string{"5", "4", "3", "2", "1"}, func(k string) string { return k })
		return facetList{Values: vals}
	case facetAdded:
		keys := make([]string, len(addedSpans))
		for i, s := range addedSpans {
			keys[i] = s.Key
		}
		fixed(keys, func(k string) string { return k })
		return facetList{Values: vals}
	case facetStatus:
		fixed([]string{"reading", "wanted", "paused", "finished", "dropped", statusNone}, func(k string) string { return k })
		return facetList{Values: vals}
	case facetShelf:
		for _, sh := range shelves {
			id := strconv.FormatInt(sh.id, 10)
			vals = append(vals, facetValue{Value: id, Name: sh.name, Count: counts[id], Selected: sel[id]})
		}
		return facetList{Values: vals}
	}
	for v, n := range counts {
		if v == "" || (f == bq.scope && !bq.scopeGrouped && bq.scopeMembers[v] && !sel[v]) {
			continue
		}
		fv := facetValue{Value: v, Name: v, Count: n, Selected: sel[v]}
		if f == facetLang {
			fv.Name = cmp.Or(languageLabel(v), v)
		}
		vals = append(vals, fv)
	}
	for v := range sel { // chosen, but no book left with it
		if counts[v] == 0 && v != "" {
			fv := facetValue{Value: v, Name: v, Selected: true}
			if f == facetLang {
				fv.Name = cmp.Or(languageLabel(v), v)
			}
			vals = append(vals, fv)
		}
	}
	if f == facetLang {
		labelLangCodes(vals)
	}
	type sortableFacet struct {
		fv     facetValue
		lower  string
		member bool
	}
	sortable := make([]sortableFacet, len(vals))
	isScope := f == bq.scope
	for i, v := range vals {
		sortable[i] = sortableFacet{
			fv:     v,
			lower:  strings.ToLower(v.Name),
			member: isScope && bq.scopeMembers[v.Value],
		}
	}
	slices.SortFunc(sortable, func(a, b sortableFacet) int {
		return cmp.Or(boolFirst(a.fv.Selected, b.fv.Selected), boolFirst(a.member, b.member), cmp.Compare(b.fv.Count, a.fv.Count), strings.Compare(a.lower, b.lower))
	})
	for i, s := range sortable {
		vals[i] = s.fv
	}
	if all || len(vals) <= browseFacetLimit {
		return facetList{Values: vals}
	}
	shown := vals[:browseFacetLimit:browseFacetLimit]
	for _, v := range vals[browseFacetLimit:] {
		if v.Selected {
			shown = append(shown, v)
		}
	}
	return facetList{Values: shown, More: len(vals) - len(shown)}
}

// ---------------------------------------------------------------------------
// Cache: the grid asks for one page after another of the same filter
// ---------------------------------------------------------------------------

const (
	browseCacheSize = 32
	browseCacheTTL  = 30 * time.Second
)

type browseCached struct {
	cat   *catalog
	slots []int32
	at    time.Time
}

var browseCache struct {
	sync.Mutex
	m      map[string]browseCached
	recent []string
}

// clearBrowseCache: after a group edit, which changes what a scope covers.
func clearBrowseCache() {
	browseCache.Lock()
	defer browseCache.Unlock()
	browseCache.m, browseCache.recent = nil, nil
}

// browseOrder: the books matching params for user, sorted by key, cached a
// short while (the user's statuses and shelves can change).
func browseOrder(ctx context.Context, params url.Values, user *User, key string) ([]int32, *catalog, error) {
	c := currentCatalog()
	var uid int64
	if user != nil {
		uid = user.ID
	}
	ck := strconv.FormatInt(uid, 10) + "\x1f" + key + "\x1f" + params.Encode()
	browseCache.Lock()
	if e, ok := browseCache.m[ck]; ok && e.cat == c && time.Since(e.at) < browseCacheTTL {
		browseCache.Unlock()
		return e.slots, c, nil
	}
	browseCache.Unlock()

	bq, err := parseBrowse(ctx, c, params, user)
	if err != nil {
		return nil, nil, err
	}
	slots, err := bq.order(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	browseCache.Lock()
	defer browseCache.Unlock()
	if browseCache.m == nil {
		browseCache.m = map[string]browseCached{}
	}
	if _, ok := browseCache.m[ck]; !ok {
		browseCache.recent = append(browseCache.recent, ck)
	}
	browseCache.m[ck] = browseCached{cat: c, slots: slots, at: time.Now()}
	if len(browseCache.recent) > browseCacheSize {
		delete(browseCache.m, browseCache.recent[0])
		browseCache.recent = browseCache.recent[1:]
	}
	return slots, c, nil
}

// browseSort: the sorts filtered browsing offers; with search text, best
// match first. Reversed with ?rev=1 (orderKey).
func browseSort(r *http.Request, params url.Values) string {
	key := pickSort(r, withCustomSorts(latestAPISorts))
	if params.Get("q") != "" {
		key = pickSort(r, withCustomSorts(searchSorts))
	}
	return orderKey(key, pickReverse(r, key))
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// listBook: a grid entry with what the list view's columns show besides
// (web/book-list.ts COLUMNS; the published date is the grid entry's).
type listBook struct {
	Book
	Series    string   `json:"series,omitempty"`
	Rating    uint8    `json:"rating,omitempty"` // 0–10 half-stars
	Added     string   `json:"added"`            // YYYY-MM-DD
	Formats   []string `json:"formats"`
	Publisher string   `json:"publisher,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Languages []string `json:"languages,omitempty"` // display names (languageLabel)
}

// browseHandler: GET /api/browse?<filter>&sort=…&page=N[&fields=list], a
// page of the filtered books: grid entries, or list rows.
func browseHandler(w http.ResponseWriter, r *http.Request) {
	params := browseParams(r.URL.Query())
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = max(page, 1)
	slots, c, err := browseOrder(r.Context(), params, currentUser(r), browseSort(r, params))
	if err != nil {
		http.Error(w, "cancelled", http.StatusServiceUnavailable)
		return
	}
	books := pageOfSlots(c, slots, page)
	if r.URL.Query().Get("fields") != "list" {
		writeJSON(w, http.StatusOK, books)
		return
	}
	rows := make([]listBook, len(books))
	from := (page - 1) * booksPerPage
	for i, b := range books {
		rows[i] = listRow(c, b, &c.books[slots[from+i]])
	}
	writeJSON(w, http.StatusOK, rows)
}

// browseFacetsHandler: GET /api/browse/facets?<filter>[&all=<facet>], how
// many books there are, and each facet's values with how many books each
// would leave.
func browseFacetsHandler(w http.ResponseWriter, r *http.Request) {
	params := browseParams(r.URL.Query())
	bq, err := parseBrowse(r.Context(), currentCatalog(), params, currentUser(r))
	if err != nil {
		http.Error(w, "cancelled", http.StatusServiceUnavailable)
		return
	}
	all := r.URL.Query().Get("all")
	if !slices.Contains(browseFacets, all) {
		all = ""
	}
	res, err := bq.facets(all)
	if err != nil {
		http.Error(w, "could not count", http.StatusInternalServerError)
		logErr(err, "browse facets")
		return
	}
	writeJSON(w, http.StatusOK, res)
}
