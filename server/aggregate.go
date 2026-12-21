package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/iotku/CalibreFast/internal/hardcoverauthors"
	"github.com/iotku/CalibreFast/pkg/langcodes"
)

// ---------------------------------------------------------------------------
// Category registry
// ---------------------------------------------------------------------------

// category describes one browsable Calibre link table.
type category struct {
	Key       string // singular id used in the groups store: "language"
	Plural    string // aggregate page + JSON API path: "languages"
	URLPrefix string // filtered page path: "lang" -> /lang/{value}
	Title     string // aggregate page title
	Label     string // singular, for UI text: "language"
	Table     string // entity table
	// NameSQL: the value as shown and matched, an expression over Table
	// (alias t). Authors' names go through replace(): metadata.db keeps a
	// comma as "|" (authors.go), so never compare t.name to a name directly.
	NameSQL   string
	LinkTable string // books_<x>_link
	LinkCol   string // column in LinkTable referencing Table.id
	// ShowSingles: the aggregate page lists values with a single book too
	// (otherwise only the search box finds them).
	ShowSingles bool
	// SortCol: Table's column to order A–Z by ("Tolkien, J. R. R."), or ""
	// for NameSQL.
	SortCol string
}

var categories = []*category{
	{"author", "authors", "author", "Authors", "author", "authors", authorNameSQLt, "books_authors_link", "author", false, "sort"},
	{"publisher", "publishers", "publisher", "Publishers", "publisher", "publishers", "t.name", "books_publishers_link", "publisher", false, "sort"},
	{"tag", "tags", "tag", "Tags", "tag", "tags", "t.name", "books_tags_link", "tag", false, ""},
	{"language", "languages", "lang", "Languages", "language", "languages", "t.lang_code", "books_languages_link", "lang_code", true, ""},
	{"series", "series", "series", "Series", "series", "series", "t.name", "books_series_link", "series", false, "sort"},
}

// sorts: the orders c's filtered pages offer (catalog_sort.go), the default
// first. A series reads in order by default.
func (c *category) sorts() []string {
	if c.Key == "series" {
		return seriesSorts
	}
	return filteredSorts
}

// bookSeriesSortSQL: a book's series, as sorted, for ordering books of
// several series (” for none, which sorts after).
const bookSeriesSortSQL = `(SELECT COALESCE(NULLIF(s.sort, ''), s.name) FROM books_series_link sl JOIN series s ON s.id = sl.series WHERE sl.book = b.id)`

// bookRatingSQL: a book's rating, 0 for none.
const bookRatingSQL = `COALESCE((SELECT r.rating FROM books_ratings_link rl JOIN ratings r ON r.id = rl.rating WHERE rl.book = b.id), 0)`

// sortOrderSQL is the fixed ORDER BY for each sort key: the only SQL a sort
// adds to a query. Keys come from c.sorts() via pickSort, never the request.
var sortOrderSQL = map[string]string{
	sortByTitle:     `b.sort COLLATE NOCASE, b.id`,
	sortByAuthor:    `COALESCE(b.author_sort, '') = '', b.author_sort COLLATE NOCASE, b.sort COLLATE NOCASE, b.id`,
	sortByAdded:     `b.timestamp DESC, b.id DESC`,
	sortByPublished: `(b.pubdate IS NULL OR substr(b.pubdate, 1, 10) < '0102'), b.pubdate DESC, b.sort COLLATE NOCASE, b.id`,
	sortBySeries:    bookSeriesSortSQL + ` IS NULL, ` + bookSeriesSortSQL + ` COLLATE NOCASE, b.series_index, b.sort COLLATE NOCASE, b.id`,
	sortByRating:    bookRatingSQL + ` DESC, b.sort COLLATE NOCASE, b.id`,
}

// bookOrder: how a filtered page lists its books in sort key. A series'
// own page in series order reads as seriesCompare (series.go) has it.
func (c *category) bookOrder(key string) string {
	if c.Key == "series" && key == sortBySeries {
		return seriesOrderSQL
	}
	if o, ok := sortOrderSQL[key]; ok {
		return o
	}
	return "b.sort"
}

func categoryByKey(key string) *category {
	for _, c := range categories {
		if c.Key == key {
			return c
		}
	}
	return nil
}

func (c *category) href(name string) string {
	return "/" + c.URLPrefix + "/" + url.PathEscape(name)
}

// ---------------------------------------------------------------------------
// Page data
// ---------------------------------------------------------------------------

type AggregateItem struct {
	Name    string   `json:"name"`
	Count   int      `json:"count"`
	Slug    string   `json:"slug"`
	Display string   `json:"display,omitempty"` // human label when it differs from Name (languages)
	Members []string `json:"members,omitempty"` // set when Name is a group
	Sort    string   `json:"-"`                 // A–Z key when it isn't the label: an author's "Surname, First"
}

// AggregateDisplayItem is used by the server-rendered aggregate template.
type AggregateDisplayItem struct {
	Name    string // label shown
	Sub     string // raw value shown small when Name is a display name, e.g. "eng"
	Href    string // path-escaped link, e.g. "/author/Terry%20Pratchett"
	Count   int
	Grouped bool
	Tier    int    // 1–5, the cloud's text size (aggregateTiers)
	Sort    string // A–Z key, "" for Name
	// Status: how much of a series is here (seriesStatuses), nil when it
	// isn't counted; set per request, never cached.
	Status *seriesStatus
}

// sortByCoverage orders series complete first, then those counted but
// not complete, then those nobody has counted, keeping the order within
// each (most books first, as served), so the best-kept series lead.
func sortByCoverage(items []AggregateDisplayItem) {
	rank := func(it AggregateDisplayItem) int {
		switch {
		case it.Status == nil:
			return 2
		case it.Status.Complete:
			return 0
		}
		return 1
	}
	slices.SortStableFunc(items, func(a, b AggregateDisplayItem) int { return rank(a) - rank(b) })
}

// AggregatePageData is passed to aggregate.html for server-side rendering.
type AggregatePageData struct {
	Title   string
	Kind    string                 // the category's key, "author": favorites (web/aggregate.ts)
	Active  string                 // top-bar nav item: the category's plural, e.g. "authors"
	Label   string                 // "author", for the search box
	Prefix  string                 // filtered page path prefix: "/author/"
	DataURL string                 // every entry as JSON (/api/<plural>), for the search box
	Items   []AggregateDisplayItem // the cloud's first aggPageFirst entries
	// Total: entries in the whole cloud; More: whether there are more than
	// Items, which aggregate.ts fetches (?part=rest) after the first paint.
	Total    int
	More     bool
	Featured []FeaturedCard
	Discover []AggregateDisplayItem // a random few, single-book ones too
	Tiers    string                 // tier thresholds, "3,5,9,20", for the search box's results
	// Series only: how many are complete (seriesStatuses), and whether the
	// page lists only those (?complete=1).
	CompleteCount int
	CompleteOnly  bool
	// CoverageOrder: Items are served complete series first, then
	// counted ones, then the rest (sortByCoverage), not by count alone.
	CoverageOrder bool
}

// FilteredPageData is passed to filtered.html.
type FilteredPageData struct {
	Title       string // site title
	Name        string // group name, or the raw value
	Display     string // heading: Name, or a language's display name
	Sub         string // raw value shown small next to Display when they differ
	SuggestName string // default for the editor's display-name field
	Category    string // category key, e.g. "language"
	Active      string // top-bar nav item, e.g. "languages" or "favorites"
	Label       string // "language"
	Key         string // value from the URL (used to address the group)
	Members     []string
	Grouped     bool
	GroupsError string // non-empty when grouping is read-only
	Writable    bool   // an admin, with -allow-writes (shows the group editor)
	Featured    bool   // on the aggregate page's Featured list
	Description string // the entry's description (aggregate_meta)
	ImageURL    string // the entry's picture, "" for none
	// Missing: placeholders among the books (placeholders.go), counted in
	// TotalBooks. NewPlaceholder: where admins start one for this page.
	Missing        int
	NewPlaceholder string
	// Hardcover: where editors identify this series, or this author's
	// series, on Hardcover (internal/hardcoverseries); "" when it isn't set up.
	Hardcover string
	// HardcoverSeries: for a series linked to Hardcover, its page there, or
	// the pages of the parts Hardcover splits it into (author_profile.go).
	HardcoverSeries []hcSeriesPage
	// A series: how much of it is here (series_complete.go), and for
	// editors,
	SeriesStatus *seriesStatus
	CanVerify    bool
	// the highest number and number of books they gave it (0: none), and
	// the ones to offer.
	VerifiedTotal, VerifiedBooks int
	SuggestTotal, SuggestBooks   int
	Series                       []AuthorSeries // an author's series, shown above the books
	Profile                      *AuthorProfile // an author's, from Hardcover (author_profile.go)
	Extra                        map[string]any // page-specific extras (e.g. shelf controls)
	// FavKind: the category's key when the entry can be favorited (the ★
	// after its name, web/aggregate-fav.ts); the same for everyone.
	FavKind string
	// The books (templates/book-view.html): PageURL is the API's, with its
	// sort (addSort); the Sort is none on lists with an arranged order. The
	// Rail is scoped to the page's value; nil on pages without one
	// (shelves, lists). A category page's list rows (ListView) come from
	// /api/browse, scoped to the page (categoryList); a list's from its own
	// API (serveUUIDList, setList).
	BookView
}

// pageRail: what a page's filter rail needs.
type pageRail struct {
	Facet  string // a category page's scope: "lang" ("": the whole library)
	Value  string // the page's value, as in its URL
	Closed bool   // folded away on a wide screen (railClosedCookie)
	// Filtered: the rail narrows the page, whose books come from
	// /api/browse (without placeholders).
	Filtered bool
	// Members: a group's values, each with its books, to narrow the page to
	// one ("All · eng 40 · en 6"); none for a single value.
	Members []railMember
	// FocusMember: when a grouped page was opened via a specific non-primary
	// member (e.g. /publisher/Springer%20Nature for group "Springer"), that
	// member's books lead; GroupName and GroupHref point to the full group
	// page to return to when removing that subgroup focus.
	FocusMember string
	GroupName   string
	GroupHref   string
	// Authors: a series' authors, to narrow the page to one or more
	// (railSeriesAuthors).
	Authors []railMember
}

type railMember struct {
	Value    string
	Label    string
	Count    int
	Href     string
	Selected bool
	Focused  bool
}

// SearchPageData is passed to search.html.
type SearchPageData struct {
	Title string            // site title
	Query string            // pre-filled query from URL
	Links []searchLinkGroup // matching authors, series and tags (search.go)
	BookView
}

// ---------------------------------------------------------------------------
// Caches — populated at startup, refreshed on book upload / metadata / group edits.
// ---------------------------------------------------------------------------

var (
	// aggregateGen changes whenever an aggregate cache is rebuilt: the
	// search box's /api/<plural>?v= URL, so a browser never searches a
	// stale copy.
	aggregateGen atomic.Uint64
	// aggregateDisplayCache: plural ("authors") -> aggregateDisplay
	aggregateDisplayCache sync.Map
	// aggregateJSONCache: plural -> pre-serialised []AggregateItem
	aggregateJSONCache sync.Map
	// filteredTotalCache: "key/lowercased resolved name" -> book count
	filteredTotalCache sync.Map
)

// booksPerPage is how many books one page of JSON holds, in every
// paginated view. The grid lays books out by index, not by page
// (web/app-htmx.ts), so it needn't divide the column counts.
const booksPerPage = 60

// preloadCaches populates the aggregate caches at startup.
func preloadCaches() {
	for _, c := range categories {
		refreshAggregateCache(c)
	}
	log.Println("caches: aggregates pre-loaded")
}

// countWith is how many books (not removed) have any of values in facet,
// names compared as countBooks's SQL does: case aside (metadata.db's
// NOCASE columns), but an author's exactly (replace() leaves NOCASE
// behind). ok is false for a facet the catalog doesn't hold.
func (c *catalog) countWith(facet string, values []string) (n int, ok bool) {
	names := c.facetNames(facet)
	if names == nil {
		return 0, false
	}
	fold := func(s string) string { return strings.ToLower(s) }
	if facet == facetAuthor {
		fold = func(s string) string { return s }
	}
	want := make(map[string]bool, len(values))
	for _, v := range values {
		want[fold(v)] = true
	}
	ids := map[int32]bool{}
	for id, name := range names {
		if want[fold(name)] {
			ids[id] = true
		}
	}
	if len(ids) == 0 {
		return 0, true
	}
	for i := range c.books {
		b := &c.books[i]
		if b.Removed {
			continue
		}
		for _, id := range bookFacetIDs(b, facet) {
			if ids[id] {
				n++
				break
			}
		}
	}
	return n, true
}

func refreshAggregateCache(c *category) {
	items := queryAggregateItems(c)
	if data, err := json.Marshal(items); err == nil {
		aggregateJSONCache.Store(c.Plural, data)
	}
	aggregateDisplayCache.Store(c.Plural, computeAggregateDisplay(c, items))
	aggregateGen.Add(1)
}

// refreshCachesForEdit brings the caches up to date after one book's
// metadata changed from before to after (nil: unknown, all of them). Each
// category's list goes over the whole library, so only those whose names
// on the book changed are rebuilt, in the background (the editor answers
// first; the lists follow a moment later).
func refreshCachesForEdit(before, after *bookSnap) {
	var cs []*category
	for _, c := range categories {
		if before == nil || after == nil || categoryChanged(c.Key, before, after) {
			cs = append(cs, c)
		}
	}
	filteredTotalCache.Clear()
	clearBrowseCache()
	refreshCategoriesSoon(cs)
}

// categoryChanged reports whether the book's names in category key differ.
func categoryChanged(key string, before, after *bookSnap) bool {
	switch key {
	case "author":
		return !slices.Equal(before.Creators, after.Creators)
	case "publisher":
		return before.Publisher != after.Publisher
	case "tag":
		return !slices.Equal(before.Subjects, after.Subjects)
	case "language":
		return !slices.Equal(before.Languages, after.Languages)
	case "series":
		return before.Series != after.Series
	}
	return true // a category added later: rebuilt to be safe
}

// categoryRefresh rebuilds categories' lists in the background, one at a
// time, each once however many edits asked.
var categoryRefresh struct {
	sync.Mutex
	pending map[*category]bool
	running bool
	wg      sync.WaitGroup // tests: waitCategoryRefreshes
}

// categoryRefreshInline: rebuild at once instead (tests, which read the
// lists right after a change: category_refresh_test.go).
var categoryRefreshInline bool

// categoryRefreshDelay: how long refreshCategoriesSoon waits before it
// starts; changes in the meantime join the same rebuild.
const categoryRefreshDelay = 300 * time.Millisecond

func refreshCategoriesSoon(cs []*category) {
	if len(cs) == 0 {
		return
	}
	if categoryRefreshInline {
		for _, c := range cs {
			refreshAggregateCache(c)
		}
		filteredTotalCache.Clear()
		clearBrowseCache()
		return
	}
	categoryRefresh.Lock()
	defer categoryRefresh.Unlock()
	if categoryRefresh.pending == nil {
		categoryRefresh.pending = map[*category]bool{}
	}
	for _, c := range cs {
		categoryRefresh.pending[c] = true
	}
	if categoryRefresh.running {
		return
	}
	categoryRefresh.running = true
	categoryRefresh.wg.Add(1)
	go func() {
		defer categoryRefresh.wg.Done()
		// Let the request that asked finish first: its last steps (the
		// edit log's snapshot) read metadata.db too, over its one
		// connection, which the lists' queries would hold.
		time.Sleep(categoryRefreshDelay)
		for {
			categoryRefresh.Lock()
			todo := categoryRefresh.pending
			categoryRefresh.pending = nil
			if len(todo) == 0 {
				categoryRefresh.running = false
				categoryRefresh.Unlock()
				return
			}
			categoryRefresh.Unlock()
			// The changes that asked, in the catalog first: the lists are
			// counted from it (catalogForCategories).
			if calibreDB != nil {
				logErr(catalogFlush(), "category lists: couldn't apply the catalog's changes")
			}
			for _, c := range categories { // in their usual order
				if todo[c] && calibreDB != nil {
					refreshAggregateCache(c)
				}
			}
			filteredTotalCache.Clear()
			clearBrowseCache()
		}
	}()
}

// waitCategoryRefreshes waits for the background rebuilds asked for so far.
func waitCategoryRefreshes() {
	categoryRefresh.wg.Wait()
	discoverRefresh.wg.Wait()
	shuffleRefresh.wg.Wait()
}

// refreshAllCaches rebuilds every cache. Called after book upload, metadata
// edits and group edits, where the exact scope of changes is hard to predict.
// The category lists are rebuilt in the background (refreshCategoriesSoon):
// each is a query over the whole library, seconds for the five on a large
// one, which a merge, a removal or an upload used to wait for (a merge
// twice: its removal's, then its own).
func refreshAllCaches() {
	filteredTotalCache.Clear()
	clearBrowseCache() // a category page's rail covers its group (browse.go)
	refreshCategoriesSoon(categories)
}

// ---------------------------------------------------------------------------
// Queries
// ---------------------------------------------------------------------------

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func toArgs(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// countBooks returns the number of distinct books linked to any of values.
func countBooks(c *category, values []string) int {
	if len(values) == 0 {
		return 0
	}
	// From the catalog in memory, as the grid shows the books: in SQL an
	// author's name is matched through replace(), which no index serves, so
	// each count joined every author link (seconds for a page of featured
	// authors on a large library, the first view after a start or an edit).
	if cat := libraryCatalog.Load(); cat != nil {
		if n, ok := cat.countWith(c.URLPrefix, values); ok {
			return n
		}
	}
	query := fmt.Sprintf(`
		SELECT COUNT(DISTINCT x.book)
		FROM %s x
		JOIN %s t ON t.id = x.%s
		WHERE %s IN (%s)`,
		c.LinkTable, c.Table, c.LinkCol, c.NameSQL, placeholders(len(values)))
	var n int
	if err := calibreDB.QueryRow(query, toArgs(values)...).Scan(&n); err != nil {
		log.Printf("countBooks(%s): %v", c.Key, err)
		return 0
	}
	return n
}

// queryRawItems lists every value in the category with its book count,
// most books first, then by id (as SQLite returns the query's ties). From
// the catalog when it's current (categoryItems, category_catalog.go): a
// quarter second of queries for the five on a large library, over
// metadata.db's one connection, which saves and filtered pages waited for.
func queryRawItems(c *category) []AggregateItem {
	if cat := catalogForCategories(); cat != nil {
		if items, ok := cat.categoryItems(c); ok {
			return items
		}
	}
	return queryRawItemsSQL(c)
}

// queryRawItemsSQL is queryRawItems from metadata.db: before the catalog
// is built, or while changes to it are waiting.
func queryRawItemsSQL(c *category) []AggregateItem {
	sortExpr := "''"
	if c.SortCol != "" {
		sortExpr = "COALESCE(t." + c.SortCol + ", '')"
	}
	query := fmt.Sprintf(`
		SELECT %s, %s, COUNT(x.book) AS count
		FROM %s t
		JOIN %s x ON x.%s = t.id
		GROUP BY t.id
		ORDER BY count DESC, t.id`,
		c.NameSQL, sortExpr, c.Table, c.LinkTable, c.LinkCol)

	rows, err := calibreDB.Query(query)
	if err != nil {
		log.Printf("queryRawItems(%s): %v", c.Key, err)
		return nil
	}
	defer func(rows *sql.Rows) {
		logErr(rows.Close(), "failed to close rows in queryRawItems")
	}(rows)

	items := make([]AggregateItem, 0)
	for rows.Next() {
		var item AggregateItem
		if err := rows.Scan(&item.Name, &item.Sort, &item.Count); err != nil {
			continue
		}
		item.Slug = item.Name
		if item.Sort == item.Name {
			item.Sort = ""
		}
		if c.Key == "language" {
			if name, ok := langcodes.DisplayName(item.Name); ok {
				item.Display = name
			}
		}
		items = append(items, item)
	}
	return items
}

// queryAggregateItems lists values with grouped ones collapsed into a single
// entry per group, counting distinct books so overlaps aren't double-counted.
func queryAggregateItems(c *category) []AggregateItem {
	raw := queryRawItems(c)
	gs := groups.all(c.Key)
	if len(gs) == 0 {
		return raw
	}

	memberOf := map[string]int{}
	for i, g := range gs {
		for _, m := range g.Members {
			memberOf[strings.ToLower(m)] = i
		}
	}

	items := make([]AggregateItem, 0, len(raw))
	present := make([]bool, len(gs))
	for _, it := range raw {
		if i, ok := memberOf[strings.ToLower(it.Name)]; ok {
			present[i] = true
			continue
		}
		items = append(items, it)
	}
	for i, g := range gs {
		if !present[i] {
			continue // no books in any member: nothing to browse
		}
		items = append(items, AggregateItem{
			Name:    g.Name,
			Slug:    g.Name,
			Count:   countBooks(c, g.Members),
			Members: g.Members,
		})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Count > items[j].Count })
	return items
}

// aggregateDisplay is what the aggregate page shows of a category, cached.
type aggregateDisplay struct {
	Items []AggregateDisplayItem // the cloud: values with more than one book (or all)
	All   []AggregateItem        // every value, for the Discover sample
	Tiers [4]int                 // minimum counts of tiers 2–5
}

// aggregateTiers splits counts (sorted, largest first) into five text
// sizes by rank, not by ratio to the largest: with a linear scale one
// huge entry shrinks everything else to the same small size. Tier 5 is
// about the top 1%, 4 down to 5%, 3 down to 15%, 2 down to 40%, 1 the
// rest. Equal counts share a tier, and each tier needs more books than
// the one below, so a list of all-equal counts is all tier 1.
func aggregateTiers(counts []int) (t [4]int) {
	n := len(counts)
	if n == 0 {
		return [4]int{2, 3, 4, 5}
	}
	at := func(frac float64) int { return counts[min(n-1, int(frac*float64(n)))] }
	t = [4]int{at(0.40), at(0.15), at(0.05), at(0.01)}
	lowest := counts[n-1]
	if t[0] <= lowest {
		t[0] = lowest + 1
	}
	for i := 1; i < len(t); i++ {
		if t[i] <= t[i-1] {
			t[i] = t[i-1] + 1
		}
	}
	return t
}

// tierOf is count's tier, 1–5, under thresholds t.
func tierOf(t [4]int, count int) int {
	tier := 1
	for _, lo := range t {
		if count >= lo {
			tier++
		}
	}
	return tier
}

func displayItem(c *category, item AggregateItem, tiers [4]int) AggregateDisplayItem {
	label := item.Name
	if item.Display != "" {
		label = item.Display
	}
	sub := ""
	if label != item.Name {
		sub = item.Name
	}
	return AggregateDisplayItem{
		Name:    label,
		Sub:     sub,
		Href:    c.href(item.Name),
		Count:   item.Count,
		Grouped: len(item.Members) > 0,
		Tier:    tierOf(tiers, item.Count),
		Sort:    item.Sort,
	}
}

func computeAggregateDisplay(c *category, items []AggregateItem) aggregateDisplay {
	shown := items
	if !c.ShowSingles {
		shown = make([]AggregateItem, 0, len(items))
		for _, item := range items {
			if item.Count >= 2 { // the rest: found by the search box and Discover
				shown = append(shown, item)
			}
		}
	}
	counts := make([]int, len(shown))
	for i, item := range shown {
		counts[i] = item.Count // sorted descending, as items is
	}
	d := aggregateDisplay{All: items, Tiers: aggregateTiers(counts)}
	d.Items = make([]AggregateDisplayItem, len(shown))
	for i, item := range shown {
		d.Items[i] = displayItem(c, item, d.Tiers)
	}
	return d
}

func getAggregateData(c *category) aggregateDisplay {
	if val, ok := aggregateDisplayCache.Load(c.Plural); ok {
		return val.(aggregateDisplay)
	}
	refreshAggregateCache(c)
	val, _ := aggregateDisplayCache.Load(c.Plural)
	d, _ := val.(aggregateDisplay)
	return d
}

func getAggregateDisplay(c *category) []AggregateDisplayItem {
	return getAggregateData(c).Items
}

// discoverCount: how many entries the Discover row shows. It shows only
// when there are more than discoverMin values: below that the cloud has
// room for all of them anyway.
const (
	discoverCount = 12
	discoverMin   = 3 * discoverCount
)

// discoverSample picks n entries at random from every value, single-book
// ones too: the long tail outnumbers the rest, so most are ones the cloud
// shows small or not at all.
func discoverSample(c *category, d aggregateDisplay, n int) []AggregateDisplayItem {
	if len(d.All) <= discoverMin {
		return nil
	}
	out := make([]AggregateDisplayItem, 0, n)
	for _, i := range rand.Perm(len(d.All))[:n] {
		out = append(out, displayItem(c, d.All[i], d.Tiers))
	}
	return out
}

// getFilteredTotal returns the book count for a resolved entity, cached.
func getFilteredTotal(c *category, name string, members []string) int {
	key := c.Key + "/" + strings.ToLower(name)
	if val, ok := filteredTotalCache.Load(key); ok {
		return val.(int)
	}
	total := countBooks(c, members)
	filteredTotalCache.Store(key, total)
	return total
}

// ---------------------------------------------------------------------------
// HTTP handlers
// ---------------------------------------------------------------------------

// pathValue extracts the value after "/<prefix>/" (already URL-decoded).
func pathValue(r *http.Request) string {
	parts := strings.SplitN(r.URL.Path, "/", 3)
	if len(parts) < 3 {
		return ""
	}
	return parts[2]
}

// aggregateHandler serves /api/<plural> JSON from cache.
func aggregateHandler(w http.ResponseWriter, c *category) {
	data, ok := aggregateJSONCache.Load(c.Plural)
	if !ok {
		refreshAggregateCache(c)
		data, _ = aggregateJSONCache.Load(c.Plural)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "max-age=3600, stale-while-revalidate=86400")
	if b, ok := data.([]byte); ok {
		_, _ = w.Write(b)
	} else {
		_, _ = w.Write([]byte("[]"))
	}
}

// filteredBooksHandler serves a page of books for a value or its group.
func filteredBooksHandler(w http.ResponseWriter, r *http.Request, c *category) {
	value := pathValue(r)
	if value == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	name, members, grouped := groups.resolve(c.Key, value)
	focus := groupFocusMember(name, members, grouped, value)

	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	offset := (page - 1) * booksPerPage
	key := pickSort(r, c.sorts())

	// Books not in the library yet go among the rest (placeholders.go),
	// unless the user would rather not see them.
	if phs := placeholdersFor(c, members); len(phs) > 0 && !hidesPlaceholders(currentUser(r)) {
		books, err := filteredPageWithPlaceholders(c, members, focus, phs, page, key)
		if err != nil {
			log.Println("filtered books error:", err)
			http.Error(w, "query failed", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, books)
		return
	}

	orderExpr := c.bookOrder(key)
	args := toArgs(members)
	if focus != "" {
		orderExpr = fmt.Sprintf("MAX(CASE WHEN %s = ? THEN 1 ELSE 0 END) DESC, %s", c.NameSQL, orderExpr)
		args = append(args, focus)
	}
	query := fmt.Sprintf(`
		SELECT b.uuid, b.title, `+bookAuthorsSQL+` AS authors,
			b.pubdate, b.path, b.last_modified
		FROM books b
		JOIN %s x ON x.book = b.id
		JOIN %s t ON t.id = x.%s
		WHERE %s IN (%s)
		GROUP BY b.id
		ORDER BY %s
		LIMIT ? OFFSET ?`,
		c.LinkTable, c.Table, c.LinkCol, c.NameSQL, placeholders(len(members)), orderExpr)

	args = append(args, booksPerPage, offset)
	rows, err := calibreDB.Query(query, args...)
	if err != nil {
		log.Println("filtered books error:", err)
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	defer func(rows *sql.Rows) {
		logErr(rows.Close(), "failed to close rows in filteredBooksHandler")
	}(rows)

	logErr(encodeBooksJSONFromRows(rows, w), "filtered books encode")
}

// filteredPageHandler serves the HTML shell (or the JSON API with ?api=1).
func filteredPageHandler(c *category) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("api") == "1" {
			filteredBooksHandler(w, r, c)
			return
		}
		value := pathValue(r)
		if value == "" {
			http.NotFound(w, r)
			return
		}
		name, members, grouped := groups.resolve(c.Key, value)
		display, suggest := name, name
		if c.Key == "language" && !grouped {
			if dn, ok := langcodes.DisplayName(name); ok {
				display = dn
				// Grouping "en" with others defaults to "English", not "en (US)".
				suggest, _ = langcodes.DisplayName(strings.SplitN(strings.ReplaceAll(name, "_", "-"), "-", 2)[0])
			}
		}
		sub := ""
		if display != name {
			sub = name
		}
		data := FilteredPageData{
			Title:       SiteTitle,
			Name:        name,
			Display:     display,
			Sub:         sub,
			SuggestName: suggest,
			Category:    c.Key,
			Active:      c.Plural,
			Label:       c.Label,
			Key:         value,
			Members:     members,
			Grouped:     grouped,
			Writable:    canAdminLibrary(r), // groups and featured entries: admins
			BookView: BookView{
				PageURL:    c.href(value) + "?api=1",
				Sort:       newGridSort(c.Key, pickSort(r, c.sorts()), c.sorts()),
				TotalBooks: getFilteredTotal(c, name, members),
			},
		}
		inLibrary := data.TotalBooks
		if facet := scopeFacet(c.Key); facet != "" {
			rail, ok := categoryRail(w, r, c, facet, value, &data)
			if !ok {
				return // the visitor left
			}
			data.Rail = rail
			data.Sort.List = true
			if listView(r) {
				categoryList(r, facet, value, &data)
			}
		}
		// Placeholders are the cover grid's: the list's rows are the library's (/api/browse).
		if (data.Rail == nil || !data.Rail.Filtered) && !data.ListView {
			if !hidesPlaceholders(currentUser(r)) {
				data.Missing = len(placeholdersFor(c, members))
			}
			data.TotalBooks += data.Missing
			if data.Missing > 0 {
				w.Header().Set("Cache-Control", "no-cache")
			}
		}
		if canEditLibrary(r) && (c.Key == "series" || c.Key == "author") {
			q := url.Values{}
			if c.Key == "series" {
				q.Set("series", name)
			} else {
				q.Set("authors", name)
			}
			data.NewPlaceholder = "/missing/new?" + q.Encode()
			if hardcoverEnabled() {
				if c.Key == "series" {
					data.Hardcover = hcReviewURL(name)
				} else {
					data.Hardcover = "/missing/hardcover/author?" + url.Values{"author": {name}}.Encode()
				}
			}
		}
		if c.Key == "author" {
			data.Series = authorSeries(members)
			if st := seriesStatuses(); len(st) > 0 {
				for i := range data.Series {
					data.Series[i].Status = statusPtr(st, data.Series[i].Name)
				}
			}
		}
		if c.Key == "series" {
			if st, ok := seriesStatusOf(name); ok {
				data.SeriesStatus = &st
			}
			if data.CanVerify = canEditLibrary(r) && inLibrary > 0; data.CanVerify {
				v := seriesVerified(name)
				data.VerifiedTotal, data.VerifiedBooks = v.Total, v.Books
				data.SuggestTotal, data.SuggestBooks = v.Total, v.Books
				if v.Total == 0 && v.Books == 0 {
					// Nothing said yet: offer what the library has. A series
					// with no book numbered past #1 is counted by its books.
					books, top, numbered := seriesShape(members)
					if numbered {
						data.SuggestTotal = top
					} else {
						data.SuggestBooks = books
					}
				}
			}
		}
		if m, ok := aggregateMetaFor(c.Key, name); ok {
			data.Description, data.ImageURL = m.Description, m.imageURL()
		}
		hcFillAuthorProfile(r, &data)
		hcFillSeriesDescription(&data)
		if data.Profile != nil && (data.Profile.Lookup != "" || data.Profile.Refresh != "") {
			w.Header().Set("Cache-Control", "private, no-cache")
		}
		if data.Writable {
			data.Featured = isFeaturedAggregate(c.Key, name)
		}
		if groups.readOnly != nil {
			data.GroupsError = groups.readOnly.Error()
		}
		if inLibrary > 0 {
			data.FavKind = c.Key
		}
		// A tag can be pinned to the user's home page (shelf_pins.go), and
		// so can a series (series_pins.go).
		if u := currentUser(r); u != nil && c.Key == "tag" && inLibrary > 0 {
			w.Header().Set("Cache-Control", "private, no-store")
			data.Extra = map[string]any{"TagPin": name, "Pinned": tagPinnedFor(u, name)}
		}
		// A series can be pinned to home (series_pins.go) and go on a shelf,
		// whole (shelf_series.go).
		if u := currentUser(r); u != nil && c.Key == "series" && inLibrary > 0 {
			w.Header().Set("Cache-Control", "private, no-store")
			if data.Extra == nil {
				data.Extra = map[string]any{}
			}
			data.Extra["SeriesPin"] = name
			data.Extra["Pinned"] = seriesPinnedFor(u, name)
			data.Extra["SeriesShelf"] = name
			data.Extra["SeriesShelves"] = seriesShelfMarks(u, name)
		}
		data.addSort()
		logErr(templates.ExecuteTemplate(w, "filtered.html", data), "failed to execute filtered template")
	}
}

// categoryRail: the filter rail of c's page for value, scoped to it
// (browse.go). When the page's query chooses filters, its books are the
// ones they leave, from /api/browse in the page's sort, and data's count
// and grid URL say so. ok is false when the request ended.
func categoryRail(w http.ResponseWriter, r *http.Request, c *category, facet, value string, data *FilteredPageData) (rail *pageRail, ok bool) {
	rail = &pageRail{Facet: facet, Value: value, Closed: railClosed(r)}
	data.Sort.Rail = true
	params := browseParams(r.URL.Query())
	params.Del(scopeParam) // the page's own, from its path
	params.Del(scopeValueParam)
	rail.Filtered = len(params) > 0
	if data.Grouped && len(data.Members) > 1 {
		focus := groupFocusMember(data.Name, data.Members, data.Grouped, value)
		if focus != "" {
			rail.FocusMember = focus
			rail.GroupName = data.Name
			rail.GroupHref = c.href(data.Name)
		}
		rail.Members = railMembers(c, facet, value, data.Name, focus, data.Members, params, r.URL.Query().Get("sort"))
	}
	if c.Key == "series" {
		rail.Authors = railSeriesAuthors(c, value, params, r.URL.Query().Get("sort"))
	}
	if !rail.Filtered {
		return rail, true
	}
	w.Header().Set("Cache-Control", "private, no-cache") // the user's statuses and shelves
	params.Set(scopeParam, facet)
	params.Set(scopeValueParam, value)
	key := pickSort(r, c.sorts())
	slots, _, err := browseOrder(r.Context(), params, currentUser(r), key)
	if err != nil {
		return nil, false
	}
	data.TotalBooks = len(slots)
	data.PageURL = "/api/browse?" + params.Encode() // the handler adds &sort= (addSort), the template &page={n}
	data.EmptyText = "No books match these filters."
	return rail, true
}

// categoryList: a category page as a list (web/book-list.ts): its rows
// from /api/browse, scoped to value, with the rail's filters, in the
// page's sort, which the list's heads can also turn round (?rev=1).
func categoryList(r *http.Request, facet, value string, data *FilteredPageData) {
	key := data.Sort.Current
	rev := pickReverse(r, key)
	data.ListView = true
	data.PaneClosed = paneClosed(r)
	data.Sort.Reverse = rev
	lp := browseParams(r.URL.Query())
	lp.Set(scopeParam, facet)
	lp.Set(scopeValueParam, value)
	lp.Set("sort", key)
	if rev {
		lp.Set("rev", "1")
	}
	lp.Set("fields", "list")
	data.ListURL = "/api/browse?" + lp.Encode() // the template adds &page={n}
}

// railMembers: a group's values with their books, as multi-select toggle
// links after "All" (the page without that facet's filter).
// The other filters chosen, and the sort, are kept. When focus is non-empty
// (the page was opened via a specific non-primary member), that member is
// placed right after "All"; with no explicit filter on facet, both "All" and
// the focused member are marked active and link to the full group page so the
// user can remove the subgroup focus and return to normal ordering.
func railMembers(c *category, facet, value, groupName, focus string, members []string, params url.Values, sort string) []railMember {
	counts := scopeMemberCounts(currentCatalog(), facet, value)
	var vals []railMember
	for _, m := range members {
		if n := counts[m]; n > 0 {
			vals = append(vals, railMember{Value: m, Label: m, Count: n})
		}
	}
	if focus != "" {
		if i := slices.IndexFunc(vals, func(m railMember) bool { return strings.EqualFold(m.Value, focus) }); i > 0 {
			focused := vals[i]
			copy(vals[1:i+1], vals[0:i])
			vals[0] = focused
		}
	}
	out := railToggles(c, value, facet, vals, params, sort)
	if focus != "" {
		q := url.Values{}
		for k, v := range params {
			if k != facet {
				q[k] = append([]string(nil), v...)
			}
		}
		if sort != "" {
			q.Set("sort", sort)
		}
		groupURL := c.href(groupName)
		if len(q) > 0 {
			groupURL += "?" + q.Encode()
		}
		out[0].Href = groupURL
		if len(params[facet]) == 0 {
			for i := 1; i < len(out); i++ {
				if strings.EqualFold(out[i].Value, focus) {
					out[i].Selected = true
					out[i].Focused = true
					out[i].Href = groupURL
					break
				}
			}
		}
	}
	return out
}

// railToggles: vals as multi-select toggle links on facet, after "All" (the
// page without that facet's filter), each keeping the other filters and the
// sort. vals carry Value, Label and Count; Href and Selected are set here.
func railToggles(c *category, value, facet string, vals []railMember, params url.Values, sort string) []railMember {
	chosen := params[facet]
	link := func(member string) string {
		q := url.Values{}
		for k, v := range params {
			q[k] = append([]string(nil), v...)
		}
		q.Del(facet)
		if member != "" {
			var next []string
			has := false
			for _, v := range chosen {
				if v == member {
					has = true
					continue
				}
				next = append(next, v)
			}
			if !has {
				next = append(next, member)
			}
			if len(next) > 0 {
				q[facet] = next
			}
		}
		if sort != "" {
			q.Set("sort", sort)
		}
		if len(q) == 0 {
			return c.href(value)
		}
		return c.href(value) + "?" + q.Encode()
	}
	out := []railMember{{Label: "All", Href: link(""), Selected: len(chosen) == 0}}
	for _, m := range vals {
		m.Href, m.Selected = link(m.Value), slices.Contains(chosen, m.Value)
		out = append(out, m)
	}
	return out
}

// railSeriesAuthors: the authors of a series page's books (its group's,
// when grouped), most books first. With two or more, toggle links that
// narrow the page to their books (the rail's author facet); one author
// links to their page instead, as there's nothing to narrow.
func railSeriesAuthors(c *category, value string, params url.Values, sort string) []railMember {
	counts := scopeFacetCounts(currentCatalog(), facetSeries, value, facetAuthor)
	vals := make([]railMember, 0, len(counts))
	for name, n := range counts {
		vals = append(vals, railMember{Value: name, Label: name, Count: n})
	}
	slices.SortFunc(vals, func(a, b railMember) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label))
	})
	switch len(vals) {
	case 0:
		return nil
	case 1:
		a := vals[0]
		return []railMember{{Label: a.Label, Count: a.Count, Href: categoryByKey("author").href(a.Value)}}
	}
	return railToggles(c, value, facetAuthor, vals, params, sort)
}

// aggPageFirst: the cloud entries drawn with the page. A big library has
// thousands (every author with two or more books): drawn all at once they
// make a page of a megabyte or more to send, parse and lay out before
// anything shows. The rest come as a fragment of the same entries
// (?part=rest), which aggregate.ts adds once the page is up.
const aggPageFirst = 300

// aggregatePageHandler serves the server-rendered tag cloud: the page with
// its first aggPageFirst entries, or (?part=rest) the entries after those.
func aggregatePageHandler(c *category) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		done := timeStage(r, "data")
		d := getAggregateData(c)
		tiers := make([]string, len(d.Tiers))
		for i, t := range d.Tiers {
			tiers[i] = strconv.Itoa(t)
		}
		doneFeatured := timeStage(r, "featured") // part of data
		featured := featuredCards(c)
		doneFeatured()
		items, discover := d.Items, discoverSample(c, d, discoverCount)
		completeOnly, completeCount, coverageOrder := false, 0, false
		// Only the Series page shows them: worked out the first time, with
		// Hardcover's series matched against the library, they took
		// seconds on the first view of Authors too.
		var st map[string]seriesStatus
		if c.Key == "series" {
			doneStatus := timeStage(r, "status") // part of data
			st = seriesStatuses()
			doneStatus()
		}
		if len(st) > 0 {
			complete := func(name string) bool { return st[strings.ToLower(name)].Complete }
			var all []AggregateDisplayItem
			for _, it := range d.All {
				if complete(it.Name) {
					all = append(all, displayItem(c, it, d.Tiers))
				}
			}
			if completeOnly = r.URL.Query().Get("complete") == "1"; completeOnly {
				items, featured, discover = all, nil, nil
			} else {
				items = slices.Clone(items)
			}
			for i := range items {
				items[i].Status = statusPtr(st, items[i].Name)
			}
			sortByCoverage(items)
			coverageOrder = true
			for i := range discover {
				discover[i].Status = statusPtr(st, discover[i].Name)
			}
			completeCount = len(all)
		}
		first := items[:min(len(items), aggPageFirst)]
		if r.URL.Query().Get("part") == "rest" {
			done()
			w.Header().Set("Cache-Control", "no-cache")
			done = timeStage(r, "render")
			var buf bytes.Buffer
			if err := templates.ExecuteTemplate(&buf, "agg-rest", items[len(first):]); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			done()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = buf.WriteTo(w)
			return
		}
		data := AggregatePageData{
			Title:    c.Title,
			Kind:     c.Key,
			Active:   c.Plural,
			Label:    c.Label,
			Prefix:   "/" + c.URLPrefix + "/",
			DataURL:  fmt.Sprintf("/api/%s?v=%d", c.Plural, aggregateGen.Load()),
			Items:    first,
			Total:    len(items),
			More:     len(items) > len(first),
			Featured: featured,
			Discover: discover,
			Tiers:    strings.Join(tiers, ","),

			CompleteCount: completeCount,
			CompleteOnly:  completeOnly,
			CoverageOrder: coverageOrder,
		}
		done()
		w.Header().Set("Cache-Control", "no-cache")
		// The page is written in pieces: the header (with the timings) goes
		// out with the first, so render is timed from the stages before it.
		done = timeStage(r, "render")
		var buf bytes.Buffer
		if err := templates.ExecuteTemplate(&buf, "aggregate.html", data); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		done()
		_, _ = buf.WriteTo(w)
	}
}

// groupValuesHandler: GET /api/groups/{cat}/values — every value in the
// library for the editor's suggestion list (the only source it offers).
func groupValuesHandler(w http.ResponseWriter, r *http.Request) {
	c := categoryByKey(r.PathValue("cat"))
	if c == nil {
		http.NotFound(w, r)
		return
	}
	type value struct {
		Value string `json:"value"`
		Label string `json:"label,omitempty"` // e.g. "English" for "eng"
		Count int    `json:"count"`           // books with it (the editor's common languages)
	}
	raw := queryRawItems(c)
	names := make([]value, len(raw))
	for i, it := range raw {
		names[i] = value{Value: it.Name, Label: it.Display, Count: it.Count}
	}
	sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i].Value) < strings.ToLower(names[j].Value) })
	w.Header().Set("Content-Type", "application/json")
	logErr(json.NewEncoder(w).Encode(names), "encode group values")
}

// groupEdit is what the editor on a filtered page saves.
type groupEdit struct {
	Name        string    `json:"name"`
	Members     *[]string `json:"members"`     // nil: the grouping is left as it is; empty: dissolved
	Description *string   `json:"description"` // nil: left as it is
	RemoveImage bool      `json:"removeImage"`
	// Years: an author's years of birth and death (0: not known); nil:
	// left as they are. The same as Hardcover's: Hardcover's again.
	Years *struct {
		Born int `json:"born"`
		Died int `json:"died"`
	} `json:"years"`
}

// readGroupEdit reads a group edit: a JSON body, or a multipart form with
// the JSON in "data" and a new picture (raster or SVG) in "image".
func readGroupEdit(r *http.Request) (e groupEdit, img *aggImage, err error) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		err = json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&e)
		return
	}
	r.Body = http.MaxBytesReader(nil, r.Body, coverUploadMaxBytes+1<<20)
	if err = r.ParseMultipartForm(coverUploadMaxBytes); err != nil {
		return e, nil, fmt.Errorf("failed to parse form: %w", err)
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	if err = json.Unmarshal([]byte(r.FormValue("data")), &e); err != nil {
		return
	}
	data, ferr := formImageFile(r, "image")
	switch {
	case errors.Is(ferr, http.ErrMissingFile):
		return e, nil, nil
	case ferr != nil:
		return e, nil, ferr
	}
	img, err = aggregateImage(data)
	return
}

// groupPutHandler: PUT /api/groups/{cat}/{value...} with {"name","members"}
// replaces the group that value resolves to (empty members removes it), and
// with "description", "removeImage" and an "image" file (multipart) sets
// the entry's description and picture (aggregate_meta.go). A single value
// works the same: leave out "members" and only the meta changes.
func groupPutHandler(w http.ResponseWriter, r *http.Request) {
	c := categoryByKey(r.PathValue("cat"))
	value := r.PathValue("value")
	if c == nil || value == "" {
		http.NotFound(w, r)
		return
	}
	e, img, err := readGroupEdit(r)
	if err != nil {
		http.Error(w, "invalid request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if e.Description != nil && len(*e.Description) > aggregateDescriptionMax {
		http.Error(w, fmt.Sprintf("the description is too long (at most %d characters)", aggregateDescriptionMax), http.StatusBadRequest)
		return
	}

	oldName, _, _ := groups.resolve(c.Key, value)
	newName := oldName
	next := value // where the page should go next
	var saved Group
	if e.Members != nil {
		g := Group{Name: e.Name, Members: *e.Members}
		saved, err = groups.set(c.Key, value, g)
		switch {
		case errors.Is(err, errGroupNameTaken):
			http.Error(w, err.Error(), http.StatusConflict)
			return
		case errors.Is(err, errGroupsReadOnly):
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		case err != nil:
			log.Println("save groups:", err)
			http.Error(w, "failed to save groups: "+err.Error(), http.StatusInternalServerError)
			return
		}
		// Its own list now (the page that follows shows the group); a
		// group only changes how its category's values are listed.
		refreshAggregateCache(c)
		filteredTotalCache.Clear()
		clearBrowseCache()
		if c.Key == "tag" {
			refreshTagRows() // groups decide what a tag row is
		}
		// The group, or the original value if the group was dissolved.
		if saved.Name != "" {
			next = saved.Name
		} else if ms := cleanMembers(g.Members); len(ms) > 0 {
			next = ms[0]
		}
		newName, _, _ = groups.resolve(c.Key, next)
		renameAggregate(c.Key, oldName, newName)
	}

	edit := metaEdit{Description: e.Description, Image: img, RemoveImage: e.RemoveImage}
	if e.Years != nil && c.Key == "author" {
		y := &metaYears{Set: true, Born: e.Years.Born, Died: e.Years.Died}
		if err := checkYears(y.Born, y.Died); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		hc := hcAuthors.For(newName)
		if !hc.Found() {
			hc = &hardcoverauthors.Author{}
		}
		if y.Born == hc.Born && y.Died == hc.Died {
			y = &metaYears{} // Hardcover's, kept up to date with it
		}
		edit.Years = y
	}
	if err := setAggregateMeta(c.Key, newName, edit); err != nil {
		log.Println("save aggregate meta:", err)
		http.Error(w, "failed to save the description or picture: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	logErr(json.NewEncoder(w).Encode(map[string]any{
		"group": saved,
		"url":   c.href(next),
	}), "encode group")
}

// aggregateAPIHandler serves /api/{plural}: the category's entries as
// JSON.
func aggregateAPIHandler(c *category) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { aggregateHandler(w, c) }
}

// groupsHandler serves GET /api/groups: every group, as JSON.
func groupsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	logErr(json.NewEncoder(w).Encode(groups.snapshot()), "encode groups")
}
