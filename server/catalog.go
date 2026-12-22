package main

// The catalog: every book's grid entry and the ids of its tags, authors and
// series, held in memory so pages can be served without reading the library
// (metadata.db and the book folders may be on slow or network storage;
// docs/notes/Discover.md, "Storage model").
//
//   - Built at startup from a few sequential reads of metadata.db
//     (writeLibraryPages), in Latest order (books.timestamp DESC).
//   - Kept current by the write paths: catalogChanged / catalogRemoved re-read
//     only the books named, with indexed queries, and swap in an updated copy.
//     Readers never lock: they take the current *catalog and read it.
//   - Removed books stay as tombstones until the next full build, as the page
//     files keep their gaps (library_pages.go).

import (
	"cmp"
	"database/sql"
	"errors"
	"log"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type catalogBook struct {
	Book             // the grid entry, as in pages/*.json
	ID        int64  // books.id
	Timestamp string // books.timestamp: when it was added (Latest order)
	Sort      string // books.sort: the title as sorted ("Hobbit, The")
	TagIDs    []int32
	AuthorIDs []int32
	Series    int32    // 0 if none
	Publisher int32    // 0 if none
	HasCover  bool     // books.has_cover
	Removed   bool     // recycled since the last full build
	Rating    uint8    // 0–10 half-stars, 0 if none (rating.go); beside the other small fields, so no padding
	Formats   []string // lower case, from the data table ("epub", "pdf", …)
	LangIDs   []int32
	ISBNs     []string // identifiers of type isbn, digits (and X) only (search.go)
	// Identifiers: every identifier but the library's own (calibre, uuid),
	// "type:value" as metadata.db keeps them, by type (the bulk editor).
	Identifiers []string
	Size        int64 // the book's files' sizes as metadata.db lists them, in bytes (the bulk editor)
	// Custom: the book's values in the library's custom columns, one cell
	// per column it has a value in (custom_columns.go).
	Custom []customCell
}

type catalog struct {
	books          []catalogBook // full build: Latest order; later additions at the end
	byUUID         map[string]int32
	tagNames       map[int32]string
	authorNames    map[int32]string
	seriesNames    map[int32]string
	publisherNames map[int32]string
	langCodes      map[int32]string // languages.lang_code ("eng")
	authorSorts    map[int32]string // authors.sort ("Tolkien, J. R. R."), for sorting (catalog_sort.go)
	// seriesSorts, publisherSorts: series.sort and publishers.sort, as the
	// category lists order them A–Z (categoryItems).
	seriesSorts    map[int32]string
	publisherSorts map[int32]string
	customCols     []customColumn // the library's custom columns (custom_columns.go)
	// shuffle: every slot of books in a random order, made at each start
	// (Shuffle, docs/notes/Discover.md section 2). Books added while running
	// go at the end, so the shuffle page files before them don't change.
	shuffle []int32
}

var libraryCatalog atomic.Pointer[catalog]

func newCatalog() *catalog {
	return &catalog{
		byUUID:         map[string]int32{},
		tagNames:       map[int32]string{},
		authorNames:    map[int32]string{},
		seriesNames:    map[int32]string{},
		publisherNames: map[int32]string{},
		langCodes:      map[int32]string{},
		authorSorts:    map[int32]string{},
		seriesSorts:    map[int32]string{},
		publisherSorts: map[int32]string{},
	}
}

// currentCatalog never returns nil (an empty catalog before the first build).
func currentCatalog() *catalog {
	if c := libraryCatalog.Load(); c != nil {
		return c
	}
	return newCatalog()
}

// known: whether the catalog has this uuid at all, removed or not. A
// removed book's row is gone from metadata.db: no use asking it.
func (c *catalog) known(uuid string) bool {
	_, ok := c.byUUID[uuid]
	return ok
}

// bookWhere: the condition (alias b) and its args that find uuid's row in
// metadata.db. Calibre has no index on books.uuid, so "b.uuid = ?" reads
// the whole table (tens of ms in a big library, more on network storage);
// a book the catalog knows is found by its id instead, one index lookup.
// The uuid is checked too: the id may be a moment out of date (a book
// restored from the Recycling Bin gets a new one before the catalog
// catches up), and then nothing is found rather than another book.
// queryBookRow runs QueryRow with "WHERE "+bookWhere(uuid) appended to
// query and scans into dest; when the id hint was stale (no row), it asks
// again by uuid alone.
func queryBookRow(query, uuid string, dest ...any) error {
	where, args := bookWhere(uuid)
	err := calibreDB.QueryRow(query+" WHERE "+where, args...).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) && len(args) > 1 {
		err = calibreDB.QueryRow(query+" WHERE b.uuid = ?", uuid).Scan(dest...)
	}
	return err
}

func bookWhere(uuid string) (string, []any) {
	if id, ok := bookIDHint(uuid); ok {
		return "b.id = ? AND b.uuid = ?", []any{id, uuid}
	}
	return "b.uuid = ?", []any{uuid}
}

// lookup returns the book with this uuid, unless it isn't known or was removed.
// The result shares its slices with the catalog: don't modify them.
func (c *catalog) lookup(uuid string) (catalogBook, bool) {
	i, ok := c.byUUID[uuid]
	if !ok || c.books[i].Removed {
		return catalogBook{}, false
	}
	return c.books[i], true
}

// latest lists the books not removed, newest added first (as
// ORDER BY timestamp DESC, id DESC: books added since the full build were
// appended at the end).
func (c *catalog) latest() []int32 {
	order := make([]int32, 0, len(c.books))
	for i := range c.books {
		if !c.books[i].Removed {
			order = append(order, int32(i))
		}
	}
	slices.SortStableFunc(order, func(a, b int32) int {
		x, y := &c.books[a], &c.books[b]
		if n := strings.Compare(y.Timestamp, x.Timestamp); n != 0 {
			return n
		}
		return cmp.Compare(y.ID, x.ID)
	})
	return order
}

// randomOrder is the slots from..to-1 in a random order (Fisher–Yates).
func randomOrder(from, to int) []int32 {
	order := make([]int32, 0, to-from)
	for i := from; i < to; i++ {
		order = append(order, int32(i))
	}
	rand.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	return order
}

// live counts the books not removed.
func (c *catalog) live() int {
	n := 0
	for i := range c.books {
		if !c.books[i].Removed {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------------------
// Reading from metadata.db
// ---------------------------------------------------------------------------

type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// loadCatalogBooks reads books and their links. uuids nil: every book, in
// Latest order, each table in one sequential pass. Otherwise only those
// books (by books.id), through the link tables' (book, x) indexes.
func loadCatalogBooks(db queryer, uuids []string, names *catalog) ([]catalogBook, error) {
	if uuids == nil {
		return loadCatalogBooksWhere(db, "", nil, names)
	}
	return loadCatalogBooksWhere(db, `b.uuid IN (`+placeholders(len(uuids))+`)`, toArgs(uuids), names)
}

// loadCatalogBooksByID is loadCatalogBooks for the books with these ids:
// metadata.db has no index on books.uuid, so by uuid it reads the whole
// table, by id only the rows. The caller checks each book's uuid.
func loadCatalogBooksByID(db queryer, ids []int64, names *catalog) ([]catalogBook, error) {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return loadCatalogBooksWhere(db, `b.id IN (`+placeholders(len(ids))+`)`, args, names)
}

// loadCatalogBooksWhere is loadCatalogBooks for the books matching cond
// (on books b; "" for every book).
func loadCatalogBooksWhere(db queryer, cond string, args []any, names *catalog) ([]catalogBook, error) {
	some := cond != "" // some books: their links are read by id below
	q := `SELECT b.id, b.timestamp, b.title, b.series_index, b.pubdate, b.path, b.uuid, b.last_modified, COALESCE(b.has_cover, 0),
			COALESCE(b.sort, b.title, '')
		FROM books b`
	if cond != "" {
		q += ` WHERE ` + cond
	}
	q += ` ORDER BY b.timestamp DESC, b.id DESC`
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	var books []catalogBook
	at := map[int64]int{}
	bad := seriesIndexFallbacks{where: "catalog"}
	defer bad.done()
	for rows.Next() {
		var b catalogBook
		var index seriesIndex
		if err := rows.Scan(&b.ID, &b.Timestamp, &b.Title, &index, &b.PubDate, &b.Path, &b.UUID, &b.LastModified, &b.HasCover, &b.Sort); err != nil {
			rows.Close()
			return nil, err
		}
		b.SeriesIndex = index.F
		bad.note(b.ID, b.Title, index)
		b.LastModified = coverStamp(b.LastModified)
		at[b.ID] = len(books)
		books = append(books, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(books) == 0 {
		return books, nil
	}

	var where string
	if some {
		ids := make([]any, 0, len(books))
		for _, b := range books {
			ids = append(ids, b.ID)
		}
		where = ` WHERE l.book IN (` + placeholders(len(ids)) + `)`
		args = ids
	} else {
		args = nil
	}

	// Authors: also the grid's "A & B" (bookAuthorsSQL's order: the link's id).
	authorList := map[int64][]string{}
	err = scanLinks(db, `SELECT l.book, a.id, `+authorNameSQL+` FROM books_authors_link l JOIN authors a ON a.id = l.author`+where+` ORDER BY l.id`, args,
		func(book int64, id int32, name string) {
			if i, ok := at[book]; ok {
				books[i].AuthorIDs = append(books[i].AuthorIDs, id)
				authorList[book] = append(authorList[book], name)
				names.authorNames[id] = name
			}
		})
	if err != nil {
		return nil, err
	}
	for i := range books {
		books[i].AuthorIDs = slices.Clip(books[i].AuthorIDs)
		books[i].Book.Authors = strings.Join(authorList[books[i].ID], " & ")
	}
	err = scanLinks(db, `SELECT l.book, a.id, COALESCE(a.sort, '') FROM books_authors_link l JOIN authors a ON a.id = l.author`+where, args,
		func(_ int64, id int32, sort string) { names.authorSorts[id] = sort })
	if err != nil {
		return nil, err
	}
	err = scanLinks(db, `SELECT l.book, t.id, t.name FROM books_tags_link l JOIN tags t ON t.id = l.tag`+where+` ORDER BY l.id`, args,
		func(book int64, id int32, name string) {
			if i, ok := at[book]; ok {
				books[i].TagIDs = append(books[i].TagIDs, id)
				names.tagNames[id] = name
			}
		})
	if err != nil {
		return nil, err
	}
	err = scanSortedLinks(db, `SELECT l.book, s.id, s.name, COALESCE(s.sort, '') FROM books_series_link l JOIN series s ON s.id = l.series`+where, args,
		func(book int64, id int32, name, sort string) {
			if i, ok := at[book]; ok {
				books[i].Series = id
				names.seriesNames[id] = name
				names.seriesSorts[id] = sort
			}
		})
	if err != nil {
		return nil, err
	}
	err = scanLinks(db, `SELECT l.book, 0, lower(l.format) FROM data l`+where, args,
		func(book int64, _ int32, format string) {
			if i, ok := at[book]; ok && !slices.Contains(books[i].Formats, format) {
				books[i].Formats = append(books[i].Formats, format)
			}
		})
	if err != nil {
		return nil, err
	}
	err = scanSortedLinks(db, `SELECT l.book, p.id, p.name, COALESCE(p.sort, '') FROM books_publishers_link l JOIN publishers p ON p.id = l.publisher`+where, args,
		func(book int64, id int32, name, sort string) {
			if i, ok := at[book]; ok {
				books[i].Publisher = id
				names.publisherNames[id] = name
				names.publisherSorts[id] = sort
			}
		})
	if err != nil {
		return nil, err
	}
	err = scanLinks(db, `SELECT l.book, g.id, g.lang_code FROM books_languages_link l JOIN languages g ON g.id = l.lang_code`+where+` ORDER BY l.item_order`, args,
		func(book int64, id int32, code string) {
			if i, ok := at[book]; ok {
				books[i].LangIDs = append(books[i].LangIDs, id)
				names.langCodes[id] = code
			}
		})
	if err != nil {
		return nil, err
	}
	err = scanLinks(db, `SELECT l.book, r.rating, '' FROM books_ratings_link l JOIN ratings r ON r.id = l.rating`+where, args,
		func(book int64, rating int32, _ string) {
			if i, ok := at[book]; ok {
				books[i].Rating = uint8(min(max(rating, 0), 10))
			}
		})
	if err != nil {
		return nil, err
	}
	idWhere := ` WHERE lower(l.type) NOT IN ('calibre', 'uuid')`
	if where != "" {
		idWhere = where + ` AND lower(l.type) NOT IN ('calibre', 'uuid')`
	}
	err = scanLinks(db, `SELECT l.book, 0, l.type || ':' || l.val FROM identifiers l`+idWhere+` ORDER BY l.type, l.id`, args,
		func(book int64, _ int32, id string) {
			i, ok := at[book]
			if !ok {
				return
			}
			books[i].Identifiers = append(books[i].Identifiers, id)
			if typ, val, _ := strings.Cut(id, ":"); strings.EqualFold(typ, "isbn") {
				if n := normalizeISBN(val); n != "" && !slices.Contains(books[i].ISBNs, n) {
					books[i].ISBNs = append(books[i].ISBNs, n)
				}
			}
		})
	if err != nil {
		return nil, err
	}
	sizes, err := db.Query(`SELECT l.book, COALESCE(SUM(l.uncompressed_size), 0) FROM data l`+where+` GROUP BY l.book`, args...)
	if err != nil {
		return nil, err
	}
	for sizes.Next() {
		var book, size int64
		if err := sizes.Scan(&book, &size); err != nil {
			sizes.Close()
			return nil, err
		}
		if i, ok := at[book]; ok {
			books[i].Size = size
		}
	}
	sizes.Close()
	if err := sizes.Err(); err != nil {
		return nil, err
	}
	if err := loadCatalogCustom(db, names.customCols, where, args, at, books); err != nil {
		return nil, err
	}
	for i := range books {
		books[i].TagIDs = slices.Clip(books[i].TagIDs)
		books[i].LangIDs = slices.Clip(books[i].LangIDs)
	}
	return books, nil
}

func scanLinks(db queryer, q string, args []any, add func(book int64, id int32, name string)) error {
	rows, err := db.Query(q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var book int64
		var id int32
		var name string
		if err := rows.Scan(&book, &id, &name); err != nil {
			return err
		}
		add(book, id, name)
	}
	return rows.Err()
}

// scanSortedLinks is scanLinks for rows with a sort column after the name.
func scanSortedLinks(db queryer, q string, args []any, add func(book int64, id int32, name, sort string)) error {
	rows, err := db.Query(q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var book int64
		var id int32
		var name, sort string
		if err := rows.Scan(&book, &id, &name, &sort); err != nil {
			return err
		}
		add(book, id, name, sort)
	}
	return rows.Err()
}

// catalogBuilds counts full reads of the library (for tests).
var catalogBuilds atomic.Int64

// buildCatalog reads every book.
func buildCatalog(db queryer) (*catalog, error) {
	catalogBuilds.Add(1)
	start := time.Now()
	c := newCatalog()
	cols, err := loadCustomColumns(db)
	if err != nil {
		return nil, err
	}
	c.customCols = cols
	books, err := loadCatalogBooks(db, nil, c)
	if err != nil {
		return nil, err
	}
	c.books = books
	c.compact() // catalog_compact.go
	for i := range c.books {
		c.byUUID[c.books[i].UUID] = int32(i)
	}
	c.shuffle = randomOrder(0, len(c.books))
	log.Printf("catalog: %d books, %d tags, %d authors, %d series in %s",
		len(books), len(c.tagNames), len(c.authorNames), len(c.seriesNames), time.Since(start).Round(time.Millisecond))
	return c, nil
}

// ---------------------------------------------------------------------------
// Changes
// ---------------------------------------------------------------------------

// Changes are queued and applied together by one goroutine, so a bulk edit's
// batches cost one copy of the catalog.
var catalogQueue struct {
	sync.Mutex
	ops       map[string]bool // uuid -> true: re-read, false: removed
	scheduled bool
}

// catalogApplyMu serializes applying changes (the queue's goroutine, and
// catalogFlush from tests and full builds).
var catalogApplyMu sync.Mutex

var catalogCoalesce = 250 * time.Millisecond

// catalogChanged re-reads these books from metadata.db (added, edited, a new
// cover, restored from the Recycling Bin). A uuid no longer in the library
// is removed.
func catalogChanged(uuids ...string) { catalogEnqueue(uuids, true) }

// catalogRemoved marks these books as gone (recycled).
func catalogRemoved(uuids ...string) { catalogEnqueue(uuids, false) }

func catalogEnqueue(uuids []string, reread bool) {
	if len(uuids) == 0 {
		return
	}
	for _, u := range uuids {
		noCover.Delete(u)
	}
	if libraryCatalog.Load() == nil {
		return // not built yet: the build reads everything
	}
	catalogQueue.Lock()
	defer catalogQueue.Unlock()
	if catalogQueue.ops == nil {
		catalogQueue.ops = map[string]bool{}
	}
	for _, u := range uuids {
		if u != "" {
			catalogQueue.ops[u] = reread
		}
	}
	if !catalogQueue.scheduled {
		catalogQueue.scheduled = true
		time.AfterFunc(catalogCoalesce, func() { logErr(catalogFlush(), "catalog: couldn't apply changes") })
	}
}

// catalogFlush applies the queued changes now.
func catalogFlush() error { return catalogFlushTimed(nil) }

// stageTimes collects how long the named steps of something took, for a
// slow request's log line (noteStage). A nil *stageTimes records nothing.
type stageTimes struct {
	list   []stageTime
	prefix string      // for sub
	parent *stageTimes // for sub: where the steps go
}

// time runs f, recording it as name.
func (t *stageTimes) time(name string, f func()) {
	if t == nil {
		f()
		return
	}
	start := time.Now()
	f()
	t.add(name, time.Since(start))
}

// sub is a stageTimes whose steps join t's, named prefix+name, for a step
// of something that records its own (nil when t is).
func (t *stageTimes) sub(prefix string) *stageTimes {
	if t == nil {
		return nil
	}
	return &stageTimes{prefix: prefix, parent: t}
}

// add records a step that took d.
func (t *stageTimes) add(name string, d time.Duration) {
	if t == nil {
		return
	}
	if t.parent != nil {
		t.parent.add(t.prefix+name, d)
		return
	}
	t.list = append(t.list, stageTime{name, d})
}

// note adds them to the request's stages.
func (t *stageTimes) note(r *http.Request) {
	for _, s := range t.list {
		noteStage(r, s.name, s.dur)
	}
}

// catalogFlushTimed is catalogFlush, recording its steps in t.
func catalogFlushTimed(t *stageTimes) error {
	wait := time.Now()
	catalogApplyMu.Lock()
	t.add("wait", time.Since(wait)) // another flush (the queue's own) going on
	defer catalogApplyMu.Unlock()
	catalogQueue.Lock()
	ops := catalogQueue.ops
	catalogQueue.ops = nil
	catalogQueue.scheduled = false
	catalogQueue.Unlock()
	old := libraryCatalog.Load()
	if len(ops) == 0 || old == nil || calibreDB == nil {
		return nil // nothing to apply, or no catalog built (yet): the build reads everything
	}
	var reread, removed []string
	for u, r := range ops {
		if r {
			reread = append(reread, u)
		} else {
			removed = append(removed, u)
		}
	}
	next, err := applyCatalogChanges(calibreDB, old, reread, removed, t)
	if err != nil {
		// Put them back for the next change to retry.
		catalogQueue.Lock()
		if catalogQueue.ops == nil {
			catalogQueue.ops = map[string]bool{}
		}
		for u, r := range ops {
			if _, newer := catalogQueue.ops[u]; !newer {
				catalogQueue.ops[u] = r
			}
		}
		catalogQueue.Unlock()
		return err
	}
	libraryCatalog.Store(next)
	changed := slices.Concat(reread, removed)
	t.time("table", func() { tableChanged(changed) })                                // the bulk editor's rows (table_journal.go)
	t.time("gaps", func() { gapsCatalogChanged(old, next, changed) })                // only their series (series_gaps.go)
	t.time("hcreviews", func() { hcReviewsCatalogChanged(old, next, changed) })      // series they could match (hardcover_reviews.go)
	t.time("placeholders", func() { placeholdersCatalogChanged(old, next, reread) }) // a book edited to be a placeholder's (placeholder_resolve.go)
	t.time("favorites", func() { favoritesCatalogChanged(old, next, reread) })       // news for those who starred its authors or series (aggregate_favorites_notify.go)
	scheduleCatalogSnapshot()
	refreshDiscoverSoon() // featured shelves and tag rows, after answering
	return nil
}

// discoverRefresh brings Discover's featured shelves (a title or cover on
// one) and tag rows (the tags' counts) up to date after the catalog
// changed, in the background: both go over the whole catalog, about a
// third of a second together on a large library, which every edit, merge
// and removal waited for (a merge twice). Changes while one runs are
// caught by one more run.
var discoverRefresh struct {
	sync.Mutex
	pending, running bool
	wg               sync.WaitGroup // tests: waitCategoryRefreshes
}

func refreshDiscoverSoon() {
	if categoryRefreshInline { // tests: at once (category_refresh_test.go)
		refreshFeatured()
		refreshTagRows()
		return
	}
	discoverRefresh.Lock()
	defer discoverRefresh.Unlock()
	discoverRefresh.pending = true
	if discoverRefresh.running {
		return
	}
	discoverRefresh.running = true
	discoverRefresh.wg.Add(1)
	go func() {
		defer discoverRefresh.wg.Done()
		for {
			discoverRefresh.Lock()
			if !discoverRefresh.pending {
				discoverRefresh.running = false
				discoverRefresh.Unlock()
				return
			}
			discoverRefresh.pending = false
			discoverRefresh.Unlock()
			refreshFeatured()
			refreshTagRows()
		}
	}()
}

// applyCatalogChanges returns a copy of old with the books in reread read
// again and those in removed marked removed. old isn't modified.
func applyCatalogChanges(db queryer, old *catalog, reread, removed []string, t *stageTimes) (*catalog, error) {
	var c *catalog
	t.time("copy", func() {
		c = &catalog{
			books:          slices.Clone(old.books),
			byUUID:         maps.Clone(old.byUUID),
			tagNames:       old.tagNames,
			authorNames:    old.authorNames,
			seriesNames:    old.seriesNames,
			publisherNames: old.publisherNames,
			langCodes:      old.langCodes,
			authorSorts:    old.authorSorts,
			seriesSorts:    old.seriesSorts,
			publisherSorts: old.publisherSorts,
			shuffle:        old.shuffle,
			customCols:     old.customCols,
		}
	})
	readStart := time.Now()
	if t != nil {
		defer func() { t.add("read", time.Since(readStart)) }()
	}
	names := newCatalog()
	names.customCols = old.customCols
	found := map[string]bool{}
	take := func(books []catalogBook) {
		for _, b := range books {
			found[b.UUID] = true
			if i, ok := c.byUUID[b.UUID]; ok {
				c.books[i] = b
			} else {
				c.byUUID[b.UUID] = int32(len(c.books))
				c.books = append(c.books, b)
			}
		}
	}
	// By id where it's known (the book's catalog entry, or its add):
	// metadata.db has no index on uuid, so by uuid each read is of the
	// whole books table. A row whose uuid isn't the one expected (an id
	// reused) is left, and that book read by uuid.
	wantByID := map[int64]string{}
	var ids []int64
	var byUUID []string
	for _, u := range reread {
		id := int64(0)
		if i, ok := old.byUUID[u]; ok {
			id = old.books[i].ID
		} else if v, ok := addedBookIDs.Load(u); ok {
			id = v.(int64)
		}
		if id == 0 || wantByID[id] != "" {
			byUUID = append(byUUID, u)
			continue
		}
		wantByID[id] = u
		ids = append(ids, id)
	}
	for chunk := range slices.Chunk(ids, 500) {
		books, err := loadCatalogBooksByID(db, chunk, names)
		if err != nil {
			return nil, err
		}
		books = slices.DeleteFunc(books, func(b catalogBook) bool { return wantByID[b.ID] != b.UUID })
		take(books)
	}
	for _, id := range ids {
		if u := wantByID[id]; !found[u] {
			byUUID = append(byUUID, u) // gone, or not at that id
		}
	}
	for chunk := range slices.Chunk(byUUID, 500) {
		books, err := loadCatalogBooks(db, chunk, names)
		if err != nil {
			return nil, err
		}
		take(books)
	}
	if n := len(c.books); n > len(old.books) {
		c.shuffle = append(slices.Clone(old.shuffle), randomOrder(len(old.books), n)...)
	}
	for _, u := range reread {
		if !found[u] {
			removed = append(removed, u) // gone from metadata.db
		}
	}
	for _, u := range removed {
		if i, ok := c.byUUID[u]; ok {
			c.books[i].Removed = true
		}
	}
	// New names (a new tag, author or series): copy the maps only then.
	merge := func(dst *map[int32]string, src map[int32]string) {
		for id, name := range src {
			if (*dst)[id] != name {
				m := maps.Clone(*dst)
				maps.Copy(m, src)
				*dst = m
				return
			}
		}
	}
	merge(&c.tagNames, names.tagNames)
	merge(&c.authorNames, names.authorNames)
	merge(&c.seriesNames, names.seriesNames)
	merge(&c.publisherNames, names.publisherNames)
	merge(&c.langCodes, names.langCodes)
	merge(&c.authorSorts, names.authorSorts)
	merge(&c.seriesSorts, names.seriesSorts)
	merge(&c.publisherSorts, names.publisherSorts)
	return c, nil
}
