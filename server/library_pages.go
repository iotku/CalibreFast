package main

// Small edits to the page files (page_store.go) when books leave or come
// back (recycle.go), instead of writing every page again. Only the pages holding those books
// are rewritten; the full order is restored by the next writeLibraryPages
// (at startup).
//
// A removed book leaves a gap at the end of its page: the grid's count
// (totalBooks) stays the same, so no other page's books shift, and the grid
// shows the missing slot as empty (MISSING in web/app-htmx.ts).

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

var (
	// pagesMu serializes everything that writes the library's page files.
	pagesMu sync.Mutex
	// bookPages: uuid -> the page files holding it ([]int). After an upload a
	// book can be on page 1 and still on the page it was on before.
	bookPages sync.Map
	// pageSlots: uuid -> where a book was removed from in this run
	// ([]pageSlot), so restoring puts it back in the same place.
	pageSlots sync.Map
)

type pageSlot struct {
	Page, Pos int
	Book      Book
}

func readPage(page int) ([]Book, error) {
	data, err := pageBytes(pageFile(page))
	if err != nil {
		return nil, err
	}
	var books []Book
	return books, json.Unmarshal(data, &books)
}

// notePage records that a page file holds a book. Callers hold pagesMu.
func notePage(uuid string, page int) {
	var pages []int
	if v, ok := bookPages.Load(uuid); ok {
		pages = v.([]int)
	}
	if !slices.Contains(pages, page) {
		bookPages.Store(uuid, append(slices.Clone(pages), page))
	}
}

// removeFromPages takes books out of the page files that hold them.
func removeFromPages(uuids []string) error {
	pagesMu.Lock()
	defer pagesMu.Unlock()
	gone := map[string]bool{}
	pages := map[int]bool{}
	for _, u := range uuids {
		gone[u] = true
		if v, ok := bookPages.Load(u); ok {
			for _, p := range v.([]int) {
				pages[p] = true
			}
		}
	}
	var errs []error
	changed := false
	for page := range pages {
		books, err := readPage(page)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		kept := books[:0:0]
		for i, b := range books {
			if !gone[b.UUID] {
				kept = append(kept, b)
				continue
			}
			var slots []pageSlot
			if v, ok := pageSlots.Load(b.UUID); ok {
				slots = v.([]pageSlot)
			}
			pageSlots.Store(b.UUID, append(slices.Clone(slots), pageSlot{page, i, b}))
		}
		if len(kept) == len(books) {
			continue
		}
		if err := writePage(page, kept); err != nil {
			errs = append(errs, err)
			continue
		}
		changed = true
	}
	for _, u := range uuids {
		bookPages.Delete(u)
	}
	if changed {
		pagesVersion.Store(time.Now().UnixNano())
	}
	return errors.Join(errs...)
}

// restoreToPages puts a book that came back into the pages: where it was
// removed from in this run, or else (removed before a restart) at the end
// of the last page, until the next full rewrite puts it in order.
func restoreToPages(uuid string) error {
	pagesMu.Lock()
	defer pagesMu.Unlock()
	defer pagesVersion.Store(time.Now().UnixNano())

	if v, ok := pageSlots.LoadAndDelete(uuid); ok {
		placed := false
		for _, s := range v.([]pageSlot) {
			books, err := readPage(s.Page)
			if err != nil || len(books) >= booksPerPage {
				continue // rewritten since and full: the book goes at the end
			}
			if !slices.ContainsFunc(books, func(b Book) bool { return b.UUID == uuid }) {
				books = slices.Insert(books, min(s.Pos, len(books)), s.Book)
				if err := writePage(s.Page, books); err != nil {
					return err
				}
			}
			notePage(uuid, s.Page)
			placed = true
		}
		if placed {
			return nil
		}
	}

	var b Book
	var id int64
	var index seriesIndex
	if err := calibreDB.QueryRow(`SELECT b.id, b.title, `+bookAuthorsSQL+`, b.series_index, b.pubdate, b.path, b.uuid, b.last_modified
		FROM books b WHERE b.uuid = ?`, uuid).Scan(&id, &b.Title, &b.Authors, &index, &b.PubDate, &b.Path, &b.UUID, &b.LastModified); err != nil {
		return err
	}
	b.SeriesIndex = index.F
	bad := seriesIndexFallbacks{where: "library pages"}
	bad.note(id, b.Title, index)
	bad.done()
	b.LastModified = coverStamp(b.LastModified)
	total := int(totalBooks.Load())
	page := max(1, (total+booksPerPage-1)/booksPerPage)
	books, err := readPage(page)
	if errors.Is(err, fs.ErrNotExist) {
		books, err = nil, nil
	}
	if err != nil {
		return err
	}
	if len(books) >= booksPerPage {
		page, books = page+1, nil
	}
	books = append(books, b)
	if err := writePage(page, books); err != nil {
		return err
	}
	notePage(uuid, page)
	totalBooks.Store(int64(max(total, (page-1)*booksPerPage+len(books))))
	return nil
}

// shuffleTotal is how many books the shuffle pages hold.
var shuffleTotal atomic.Int64

// latestRowBooks: books in the Discover page's Recently added row (web/discover.ts STRIP).
const latestRowBooks = 12

// warmLatestRow warms the Recently added row: the first books of page1.json.
func warmLatestRow() {
	data, err := pageBytes(pageFile(1))
	if err != nil {
		return
	}
	var books []Book
	if json.Unmarshal(data, &books) != nil {
		return
	}
	warmThumbs(bookUUIDs(books[:min(len(books), latestRowBooks)])...)
}

// shufflePageUUIDs: the books of pages/shuffle/pageN.json, as
// writeShufflePages makes it (the books not removed, in the shuffle order,
// booksPerPage a page).
func shufflePageUUIDs(c *catalog, page int) []string {
	var out []string
	if page < 1 {
		return out
	}
	skip := (page - 1) * booksPerPage
	for _, i := range c.shuffle {
		b := &c.books[i]
		if b.Removed {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		out = append(out, b.UUID)
		if len(out) == booksPerPage {
			break
		}
	}
	return out
}

// The Shuffle row walks a page file a strip at a time, one strip a visit
// (the page keeps its place, cf-shuffle): when a browser first asks for a
// page, the rest of it and the page after are what it shows next. Each page
// is warmed once per pages version.
var shuffleWarmed struct {
	sync.Mutex
	version string
	pages   map[int]bool
}

// warmShufflePage warms pages/shuffle/pageN.json and the page after (once).
func warmShufflePage(page int) {
	v := currentPagesVersion()
	shuffleWarmed.Lock()
	if shuffleWarmed.version != v || shuffleWarmed.pages == nil {
		shuffleWarmed.version, shuffleWarmed.pages = v, map[int]bool{}
	}
	first := !shuffleWarmed.pages[page]
	shuffleWarmed.pages[page] = true
	shuffleWarmed.Unlock()
	if !first {
		return
	}
	c := currentCatalog()
	warmThumbs(append(shufflePageUUIDs(c, page), shufflePageUUIDs(c, page+1)...)...)
}

// writeShufflePages writes the shuffle pages (/pages/shuffle/pageN.json): the books not removed,
// in the catalog's random order, booksPerPage per page. Like the library
// pages, only files whose contents change are written: an edit rewrites the
// page holding the book, an upload only the last page (new books go at the
// end of the order). Sets shuffleTotal; doesn't bump pagesVersion (callers
// do). Pages before from are taken as they are (from 1: all of them): the
// books before a removed one keep their places. Callers hold pagesMu.
func writeShufflePages(c *catalog, from int) (changed bool, err error) {
	var books []Book
	page := 1
	flush := func() error {
		if page < from {
			return nil
		}
		data, err := json.Marshal(books)
		if err != nil {
			return err
		}
		if pagePut(shufflePageFile(page), data) {
			changed = true
		}
		return nil
	}
	n := 0
	for _, i := range c.shuffle {
		b := &c.books[i]
		if b.Removed {
			continue
		}
		books = append(books, b.Book)
		n++
		if len(books) == booksPerPage {
			if err := flush(); err != nil {
				return changed, err
			}
			page++
			books = books[:0]
		}
	}
	if len(books) > 0 {
		if err := flush(); err != nil {
			return changed, err
		}
		page++
	}
	if pageDropFrom(shufflePageFile, page) {
		changed = true
	}
	if shuffleTotal.Swap(int64(n)) != int64(n) {
		changed = true
	}
	return changed, nil
}

// refreshShufflePages brings the shuffle pages up to date after books were
// removed or restored (the library pages keep gaps then, but a random order
// has no place to keep: the files after a removed book shift).
func refreshShufflePages() { refreshShufflePagesAfter() }

// shuffleRefresh: removals' shuffle page updates, made in the background
// (refreshShufflePagesSoon).
var shuffleRefresh struct {
	sync.Mutex
	removed []string
	running bool
	wg      sync.WaitGroup // tests: waitCategoryRefreshes
}

// refreshShufflePagesSoon is refreshShufflePagesAfter after answering:
// from the first page holding a removed book to the end, every page is
// encoded again, up to a quarter of a second on a large library depending
// on where in the random order the book was, which a removal or a merge
// waited for. Until then the shuffle pages still list the books removed.
// Removals made meanwhile join the same update.
func refreshShufflePagesSoon(removed ...string) {
	if categoryRefreshInline { // tests: at once (category_refresh_test.go)
		refreshShufflePagesAfter(removed...)
		return
	}
	shuffleRefresh.Lock()
	defer shuffleRefresh.Unlock()
	shuffleRefresh.removed = append(shuffleRefresh.removed, removed...)
	if shuffleRefresh.running {
		return
	}
	shuffleRefresh.running = true
	shuffleRefresh.wg.Add(1)
	go func() {
		defer shuffleRefresh.wg.Done()
		for {
			shuffleRefresh.Lock()
			todo := shuffleRefresh.removed
			shuffleRefresh.removed = nil
			if len(todo) == 0 {
				shuffleRefresh.running = false
				shuffleRefresh.Unlock()
				return
			}
			shuffleRefresh.Unlock()
			refreshShufflePagesAfter(todo...)
		}
	}()
}

// refreshShufflePagesAfter: refreshShufflePages after these books were
// removed, writing again only the pages from the first one that held one
// of them: encoding every page is most of a second on a large library.
// With none named, all of them.
func refreshShufflePagesAfter(removed ...string) { refreshShufflePagesAfterTimed(nil, removed...) }

// refreshShufflePagesAfterTimed: refreshShufflePagesAfter, recording its
// steps in t.
func refreshShufflePagesAfterTimed(t *stageTimes, removed ...string) {
	if libraryCatalog.Load() == nil {
		return
	}
	logErr(catalogFlushTimed(t), "shuffle pages: couldn't apply the catalog's changes")
	pagesMu.Lock()
	defer pagesMu.Unlock()
	c := currentCatalog()
	from := 1
	if len(removed) > 0 {
		from = shuffleFirstPage(c, removed)
	}
	changed, err := writeShufflePages(c, from)
	logErr(err, "shuffle pages: couldn't write")
	if changed {
		pagesVersion.Store(time.Now().UnixNano())
	}
}

// refreshPagesFor brings the page files up to date after the books named
// were edited in place (metadata, a cover): editing doesn't change the
// Latest or Shuffle order, so only the pages holding those books are read,
// patched and written, instead of every page (a quarter of a second at
// 100k books). Uploads and imports change the order: refreshLibraryPages.
func refreshPagesFor(uuids ...string) { refreshPagesForTimed(nil, uuids...) }

// refreshPagesForTimed is refreshPagesFor, recording its steps in t.
func refreshPagesForTimed(t *stageTimes, uuids ...string) {
	if libraryCatalog.Load() == nil {
		writePage1FromDB() // no catalog (tests that don't build one)
		return
	}
	logErr(catalogFlushTimed(t), "library pages: couldn't apply the catalog's changes")
	if t != nil {
		start := time.Now()
		defer func() { t.add("patch", time.Since(start)) }()
	}
	pagesMu.Lock()
	defer pagesMu.Unlock()
	c := currentCatalog()
	want := map[string]Book{}
	for _, u := range uuids {
		if b, ok := c.lookup(u); ok {
			want[u] = b.Book
		}
	}
	if len(want) == 0 {
		return
	}
	// Once the pages are written: Recently added, on everyone's Discover
	// page, shows a book just added (or a new cover on one there) next.
	defer func() { go warmLatestRow() }()
	// Latest: the pages each book was written to.
	pages := map[int]bool{}
	for u, b := range want {
		v, ok := bookPages.Load(u)
		if !ok {
			// Not on any page we know of: write them all (only what differs).
			_, err := writePagesFromCatalog(c)
			logErr(err, "library pages: couldn't write")
			return
		}
		for _, p := range v.([]int) {
			pages[p] = true
		}
		modTimeCache.Store(u, b.LastModified)
		uuidPathIndex.Store(u, b.Path)
	}
	changed := false
	for p := range pages {
		ch, err := patchPageFile(pageFile(p), want)
		logErr(err, "library pages: couldn't patch")
		changed = changed || ch
	}
	// Shuffle: a book's place among those not removed.
	shuffled := map[int]bool{}
	n := 0
	for _, i := range c.shuffle {
		b := &c.books[i]
		if b.Removed {
			continue
		}
		if _, ok := want[b.UUID]; ok {
			shuffled[n/booksPerPage+1] = true
		}
		n++
	}
	for p := range shuffled {
		ch, err := patchPageFile(shufflePageFile(p), want)
		logErr(err, "shuffle pages: couldn't patch")
		changed = changed || ch
	}
	if changed {
		pagesVersion.Store(time.Now().UnixNano())
	}
}

// patchPageFile replaces the books in a page file that are in want, keeping
// everything else byte for byte (gaps included).
func patchPageFile(key string, want map[string]Book) (bool, error) {
	data, err := pageBytes(key)
	if err != nil {
		return false, err
	}
	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil {
		return false, err
	}
	patched := false
	for i, raw := range items {
		var id struct {
			UUID string `json:"uuid"`
		}
		if json.Unmarshal(raw, &id) != nil || id.UUID == "" {
			continue
		}
		b, ok := want[id.UUID]
		if !ok {
			continue
		}
		enc, err := json.Marshal(b)
		if err != nil {
			return false, err
		}
		if !bytes.Equal(enc, raw) {
			items[i] = enc
			patched = true
		}
	}
	if !patched {
		return false, nil
	}
	out, err := json.Marshal(items)
	if err != nil {
		return false, err
	}
	return pagePut(key, out), nil
}

// writePagesFromCatalog writes the page files from the catalog: every book
// not removed, newest added first, booksPerPage per page. Only files whose
// contents change are written, so after an edit only the pages holding the
// edited books are, and the others stay cached in browsers. Sets totalBooks,
// and pagesVersion when anything was written. Callers hold pagesMu.
func writePagesFromCatalog(c *catalog) (changed bool, err error) {
	bookPages.Clear()
	pageSlots.Clear()
	order := c.latest()
	for start := 0; start < len(order); start += booksPerPage {
		page := start/booksPerPage + 1
		books := make([]Book, 0, booksPerPage)
		for _, i := range order[start:min(start+booksPerPage, len(order))] {
			b := c.books[i].Book
			modTimeCache.Store(b.UUID, b.LastModified)
			uuidPathIndex.Store(b.UUID, b.Path)
			notePage(b.UUID, page)
			books = append(books, b)
		}
		data, err := json.Marshal(books)
		if err != nil {
			return changed, err
		}
		if pagePut(pageFile(page), data) {
			changed = true
		}
	}
	// Pages past the end, after books left (a full write closes the gaps).
	if pageDropFrom(pageFile, (len(order)+booksPerPage-1)/booksPerPage+1) {
		changed = true
	}
	if total := int64(len(order)); totalBooks.Swap(total) != total {
		changed = true
	}
	shuffled, err := writeShufflePages(c, 1)
	if err != nil {
		return changed, err
	}
	changed = changed || shuffled
	if changed {
		pagesVersion.Store(time.Now().UnixNano())
	}
	return changed, nil
}

// shuffleFirstPage: the first shuffle page that held one of the books
// removed (each book's place counts only the books not removed before it,
// as the pages were written); 1 when one isn't in the catalog.
func shuffleFirstPage(c *catalog, removed []string) int {
	want := map[string]bool{}
	for _, u := range removed {
		if _, ok := c.byUUID[u]; !ok {
			return 1
		}
		want[u] = true
	}
	n := 0
	for _, i := range c.shuffle {
		b := &c.books[i]
		if want[b.UUID] {
			return n/booksPerPage + 1
		}
		if !b.Removed {
			n++
		}
	}
	return 1
}
