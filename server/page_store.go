package main

// The grid's page files (/pages/pageN.json, /pages/shuffle/pageN.json,
// /pages/discover/featured.json) are held in memory and served from there.
// They are always built from the catalog, whose snapshot (catalog_snapshot.go)
// is what makes a restart on an unchanged library fast, and pagesVersion
// changes at every start, so a copy on disk would buy nothing. At 70k books
// they come to about 28 MB, plus a gzipped copy of each page once it has
// been asked for.
//
// Earlier versions wrote them to a pages/ folder in the working directory;
// noteLegacyPagesDir points it out at startup but never removes it.

import (
	"bytes"
	"compress/gzip"
	"hash/fnv"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// pageEntry is one page's contents. It never changes once stored: a new
// version of the page is a new entry, so a request can serve one without
// holding a lock.
type pageEntry struct {
	data    []byte
	etag    string
	modTime time.Time

	gzOnce sync.Once
	gz     []byte // nil when compressing doesn't help
}

// gzipped: the page gzipped, made on the first request that accepts it.
func (e *pageEntry) gzipped() []byte {
	e.gzOnce.Do(func() {
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
		_, _ = zw.Write(e.data)
		_ = zw.Close()
		if buf.Len() < len(e.data) {
			e.gz = buf.Bytes()
		}
	})
	return e.gz
}

var pageStore struct {
	sync.RWMutex
	pages map[string]*pageEntry // by the path under /pages/: "page1.json", "shuffle/page3.json"
}

func pageFile(page int) string { return "page" + strconv.Itoa(page) + ".json" }

func shufflePageFile(page int) string { return "shuffle/page" + strconv.Itoa(page) + ".json" }

func featuredFile() string { return "discover/featured.json" }

func pageEntryFor(key string) *pageEntry {
	pageStore.RLock()
	defer pageStore.RUnlock()
	return pageStore.pages[key]
}

// pageBytes: a page's contents (not to be modified), or fs.ErrNotExist.
func pageBytes(key string) ([]byte, error) {
	if e := pageEntryFor(key); e != nil {
		return e.data, nil
	}
	return nil, fs.ErrNotExist
}

// pagePut stores a page's contents, unless it already has exactly these;
// reports whether it changed. data must not be modified afterwards.
func pagePut(key string, data []byte) bool {
	pageStore.Lock()
	defer pageStore.Unlock()
	if old := pageStore.pages[key]; old != nil && bytes.Equal(old.data, data) {
		return false
	}
	if pageStore.pages == nil {
		pageStore.pages = map[string]*pageEntry{}
	}
	h := fnv.New64a()
	h.Write(data)
	pageStore.pages[key] = &pageEntry{
		data:    data,
		etag:    `"` + strconv.FormatUint(h.Sum64(), 36) + `"`,
		modTime: time.Now(),
	}
	return true
}

// pageDropFrom removes the numbered pages from page on (keyOf names them),
// after the library got shorter; reports whether any were there.
func pageDropFrom(keyOf func(int) string, page int) bool {
	pageStore.Lock()
	defer pageStore.Unlock()
	dropped := false
	for ; ; page++ {
		k := keyOf(page)
		if _, ok := pageStore.pages[k]; !ok {
			return dropped
		}
		delete(pageStore.pages, k)
		dropped = true
	}
}

// pageStoreReset forgets every page (writeLibraryPages, at startup).
func pageStoreReset() {
	pageStore.Lock()
	pageStore.pages = map[string]*pageEntry{}
	pageStore.Unlock()
}

// servePageEntry writes a page: gzipped when the browser accepts it, and
// answering If-None-Match. Cache-Control is the caller's.
func servePageEntry(w http.ResponseWriter, r *http.Request, e *pageEntry) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Vary", "Accept-Encoding")
	if acceptsGzip(r) {
		if gz := e.gzipped(); gz != nil {
			// Another representation, another ETag (as with nginx and Apache).
			etag := strings.TrimSuffix(e.etag, `"`) + `-gz"`
			h.Set("ETag", etag)
			if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, etag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			h.Set("Content-Encoding", "gzip")
			h.Set("Content-Length", strconv.Itoa(len(gz)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(gz)
			}
			return
		}
	}
	h.Set("ETag", e.etag)
	http.ServeContent(w, r, "", e.modTime, bytes.NewReader(e.data))
}

// etagMatches: If-None-Match names etag (or is "*").
func etagMatches(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		t = strings.TrimPrefix(strings.TrimSpace(t), "W/")
		if t == etag || t == "*" {
			return true
		}
	}
	return false
}

// noteLegacyPagesDir says so when a pages/ folder from an earlier version
// is in the working directory. It's left alone: a folder of that name could
// be someone else's, so removing it is the admin's call.
func noteLegacyPagesDir() {
	if fi, err := os.Stat("pages"); err == nil && fi.IsDir() {
		slog.Info("library pages: the pages/ folder in the working directory is no longer used (page files are kept in memory); if an earlier CalibreFast version made it, it can be removed")
	}
}
