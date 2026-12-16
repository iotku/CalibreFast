package main

// Sort options for the book grids: Latest, the filtered pages (an author,
// tag, series, …) and search. The order is ?sort=<key>, one of a fixed list;
// anything else is the page's default. The page shows a select above the
// grid (templates/grid-sort.html, web/grid-sort.ts), which also remembers the
// choice in the browser.
//
// Latest and search sort the in-memory catalog (no metadata.db reads); the
// filtered pages, which read metadata.db anyway, map the key to a fixed SQL
// ORDER BY (aggregate.go). A shelf starts in the order its owner arranged
// and sorts its entries with the catalog's keys (shelves.go); the /me
// lists keep the order their owner arranged.

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/iotku/CalibreFast/pkg/textkey"
)

// Sort keys. User input is only ever compared against these.
const (
	sortByBest      = "best"      // search: relevance
	sortByAdded     = "added"     // newest added first
	sortByTitle     = "title"     // A–Z by title sort ("Hobbit, The")
	sortByAuthor    = "author"    // A–Z by the first author's sort name
	sortBySeries    = "series"    // by series, in reading order; books in none after
	sortByPublished = "published" // newest published first; unknown dates last
	sortByRating    = "rating"    // highest rated first; unrated last (rating.go)
	sortByArranged  = "arranged"  // a shelf: the order its owner arranged
)

var sortLabels = map[string]string{
	sortByBest:      "Best match",
	sortByAdded:     "Recently added",
	sortByTitle:     "Title",
	sortByAuthor:    "Author",
	sortBySeries:    "Series",
	sortByPublished: "Published",
	sortByRating:    "Rating",
	sortByArranged:  "Shelf order",
}

// headingSortLabels: the sorts as All books' heading (its select is the
// page's name, so it says what the page shows).
var headingSortLabels = map[string]string{
	sortByBest:      "Best match",
	sortByAdded:     "Recently added",
	sortByTitle:     "Title A–Z",
	sortByAuthor:    "Author A–Z",
	sortBySeries:    "By series",
	sortByPublished: "Recently published",
	sortByRating:    "Top rated",
}

// headingReverseLabels: All books' heading for an order reversed (?rev=1).
var headingReverseLabels = map[string]string{
	sortByAdded:     "First added",
	sortByTitle:     "Title Z–A",
	sortByAuthor:    "Author Z–A",
	sortBySeries:    "By series, last first",
	sortByPublished: "Earliest published",
	sortByRating:    "Lowest rated",
}

// The sorts each kind of page offers, its default first.
var (
	// Latest, filtered or not (browse.go); with search text, as search.
	latestSorts    = []string{sortByAdded, sortByTitle, sortByAuthor, sortBySeries, sortByPublished, sortByRating}
	latestAPISorts = latestSorts
	filteredSorts  = []string{sortByTitle, sortByAuthor, sortBySeries, sortByAdded, sortByPublished, sortByRating}
	seriesSorts    = []string{sortBySeries, sortByTitle, sortByAdded, sortByPublished, sortByRating}
	// A shelf: as arranged, or added to the shelf (newest first), or by
	// the books' own details (shelves.go: sortShelfEntries).
	shelfSorts  = []string{sortByArranged, sortByAdded, sortByTitle, sortByAuthor, sortBySeries, sortByPublished, sortByRating}
	searchSorts = []string{sortByBest, sortByTitle, sortByAuthor, sortBySeries, sortByAdded, sortByPublished, sortByRating}
)

// pickSort is the requested sort if it's one of allowed, else the default
// (allowed[0]).
func pickSort(r *http.Request, allowed []string) string {
	if s := r.URL.Query().Get("sort"); slices.Contains(allowed, s) {
		return s
	}
	return allowed[0]
}

// gridSort is what templates/grid-sort.html needs.
type gridSort struct {
	Kind    string // the localStorage key's suffix: latest, author, tag, …
	Current string
	Default string
	Options []sortOption
	Reverse bool   // the order the other way round (?rev=1; All books' list heads)
	Browse  bool   // All books: the filter rail's button and chips go in its row, and the select is the heading
	Rail    bool   // a category page's filter rail: its button and chips go in the row, before the select
	List    bool   // the grid/list switch (web/book-list.ts): All books and the category pages
	Heading string // with Browse: the page's name, read before the select (the h1's)
}

// Has: whether key is one of the sorts offered (a list head sorts by its
// column only if so: templates/book-list.html).
func (g gridSort) Has(key string) bool {
	for _, o := range g.Options {
		if o.Key == key {
			return true
		}
	}
	return false
}

type sortOption struct {
	Key, Label string
}

func newGridSort(kind, current string, allowed []string) gridSort {
	g := gridSort{Kind: kind, Current: current, Default: allowed[0]}
	for _, k := range allowed {
		g.Options = append(g.Options, sortOption{k, sortLabel(k)})
	}
	return g
}

// ---------------------------------------------------------------------------
// Sorting the catalog
// ---------------------------------------------------------------------------

// sortKeys: each book's folded keys, made once per catalog.
type sortKeys struct {
	cat    *catalog
	title  []string
	author []string
	series []string // "" when in none
	pub    []string // "" when unknown
}

var sortKeyCache struct {
	sync.Mutex
	keys   *sortKeys
	orders map[string][]int32 // Latest, by sort key
}

func catalogSortKeys(c *catalog) *sortKeys {
	sortKeyCache.Lock()
	defer sortKeyCache.Unlock()
	if k := sortKeyCache.keys; k != nil && k.cat == c {
		return k
	}
	n := len(c.books)
	k := &sortKeys{cat: c, title: make([]string, n), author: make([]string, n), series: make([]string, n), pub: make([]string, n)}
	for i := range c.books {
		b := &c.books[i]
		k.title[i] = textkey.Fold(cmp.Or(b.Sort, b.Title))
		if len(b.AuthorIDs) > 0 {
			id := b.AuthorIDs[0]
			k.author[i] = textkey.Fold(cmp.Or(c.authorSorts[id], c.authorNames[id]))
		}
		if b.Series != 0 {
			k.series[i] = textkey.Fold(c.seriesNames[b.Series])
		}
		k.pub[i] = seriesDate(b.PubDate)
	}
	sortKeyCache.keys = k
	sortKeyCache.orders = map[string][]int32{}
	return k
}

// sortSlots sorts slots (catalog c's) by key, in place and stably: books
// equal by key keep their order (newest added first, for Latest; relevance,
// for search).
func sortSlots(c *catalog, slots []int32, key string) {
	if key == sortByBest || key == sortByAdded || len(slots) < 2 {
		return // already in that order
	}
	k := catalogSortKeys(c)
	books := c.books
	// Empty keys (no author, no series, no date) go last.
	last := func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == "":
			return 1
		case b == "":
			return -1
		}
		return strings.Compare(a, b)
	}
	var less func(a, b int32) int
	switch key {
	case sortByTitle:
		less = func(a, b int32) int { return strings.Compare(k.title[a], k.title[b]) }
	case sortByAuthor:
		less = func(a, b int32) int {
			return cmp.Or(last(k.author[a], k.author[b]), strings.Compare(k.title[a], k.title[b]))
		}
	case sortBySeries:
		less = func(a, b int32) int {
			return cmp.Or(last(k.series[a], k.series[b]), cmp.Compare(books[a].SeriesIndex, books[b].SeriesIndex),
				strings.Compare(k.title[a], k.title[b]))
		}
	case sortByPublished:
		less = func(a, b int32) int {
			pa, pb := k.pub[a], k.pub[b]
			switch {
			case pa == pb:
				return 0
			case pa == "":
				return 1 // unknown dates last
			case pb == "":
				return -1
			}
			return strings.Compare(pb, pa) // newest first
		}
	case sortByRating:
		less = func(a, b int32) int {
			return cmp.Or(cmp.Compare(books[b].Rating, books[a].Rating), strings.Compare(k.title[a], k.title[b]))
		}
	default:
		col, ok := customSortColumn(c, key)
		if !ok {
			return
		}
		less = customSortLess(c, col, k.title)
	}
	slices.SortStableFunc(slots, less)
}

// revSuffix marks an order key as reversed (orderKey): All books' list
// heads sort the other way on a second click (?rev=1).
const revSuffix = ":rev"

// pickReverse: ?rev=1, for any sort but relevance.
func pickReverse(r *http.Request, key string) bool {
	return r.URL.Query().Get("rev") == "1" && key != sortByBest
}

// orderKey: a sort key, reversed or not, as latestOrder and browseOrder take it.
func orderKey(key string, rev bool) string {
	if rev {
		return key + revSuffix
	}
	return key
}

// reverseSlots: slots, sorted by key, the other way round; books without
// that value (no author, series, date or rating), last in key's order,
// stay last.
func reverseSlots(c *catalog, slots []int32, key string) []int32 {
	out := slices.Clone(slots)
	k := catalogSortKeys(c)
	empty := func(s int32) bool {
		switch key {
		case sortByAuthor:
			return k.author[s] == ""
		case sortBySeries:
			return k.series[s] == ""
		case sortByPublished:
			return k.pub[s] == ""
		case sortByRating:
			return c.books[s].Rating == 0
		}
		if col, ok := customSortColumn(c, key); ok {
			_, has := c.books[s].custom(col.ID)
			return !has
		}
		return false
	}
	n := len(out)
	for n > 0 && empty(out[n-1]) {
		n--
	}
	slices.Reverse(out[:n])
	return out
}

// latestOrder is every book in Latest sorted by key (orderKey: maybe
// reversed), cached per catalog.
func latestOrder(c *catalog, key string) []int32 {
	if base, ok := strings.CutSuffix(key, revSuffix); ok {
		catalogSortKeys(c)
		sortKeyCache.Lock()
		if o, ok := sortKeyCache.orders[key]; ok && sortKeyCache.keys.cat == c {
			sortKeyCache.Unlock()
			return o
		}
		sortKeyCache.Unlock()
		o := reverseSlots(c, latestOrder(c, base), base)
		sortKeyCache.Lock()
		if sortKeyCache.keys != nil && sortKeyCache.keys.cat == c {
			sortKeyCache.orders[key] = o
		}
		sortKeyCache.Unlock()
		return o
	}
	catalogSortKeys(c) // resets the cache for a new catalog
	sortKeyCache.Lock()
	if o, ok := sortKeyCache.orders[key]; ok && sortKeyCache.keys.cat == c {
		sortKeyCache.Unlock()
		return o
	}
	sortKeyCache.Unlock()
	o := c.latest()
	sortSlots(c, o, key)
	sortKeyCache.Lock()
	if sortKeyCache.keys != nil && sortKeyCache.keys.cat == c {
		sortKeyCache.orders[key] = o
	}
	sortKeyCache.Unlock()
	return o
}

// latestSortedHandler: GET /api/latest?sort=…[&rev=1]&page=N, a page of
// Latest in another order than the page files' (newest added first).
func latestSortedHandler(w http.ResponseWriter, r *http.Request) {
	key := pickSort(r, withCustomSorts(latestAPISorts))
	key = orderKey(key, pickReverse(r, key))
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = max(page, 1)
	c := currentCatalog()
	order := latestOrder(c, key)
	writeJSON(w, http.StatusOK, pageOfSlots(c, order, page))
}

// pageOfSlots is page (from 1) of slots as grid entries.
func pageOfSlots(c *catalog, slots []int32, page int) []Book {
	books := make([]Book, 0, booksPerPage)
	from := (page - 1) * booksPerPage
	if from < 0 || from >= len(slots) {
		return books
	}
	for _, s := range slots[from:min(from+booksPerPage, len(slots))] {
		b := c.books[s].Book
		uuidPathIndex.Store(b.UUID, b.Path)
		books = append(books, b)
	}
	return books
}
