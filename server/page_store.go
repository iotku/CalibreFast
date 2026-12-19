package main

// The grid's page files (/pages/pageN.json, /pages/shuffle/pageN.json,
// /pages/discover/featured.json) are held in memory and served from there.
// They are always built from the catalog, whose snapshot (catalog_snapshot.go)
// is what makes a restart on an unchanged library fast, and pagesVersion
// changes at every start, so a copy on disk would buy nothing. At 70k books
// they come to about 33 MB of JSON, held gzipped (about 6 MB) once the
// background compression has been through them.
//
// Earlier versions wrote them to a pages/ folder in the working directory;
// noteLegacyPagesDir points it out at startup but never removes it.

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// pageEntry is one page's contents. Its contents never change once stored:
// a new version of the page is a new entry, so a request can serve one
// without holding a lock. Only how they're held changes: a new entry holds
// the JSON, and a background job (compressPage) swaps that for the gzipped
// copy alone, about a fifth of the size. Nearly every request accepts gzip;
// the few that don't, and the edits that read a page back, unzip it.
type pageEntry struct {
	etag    string
	modTime time.Time
	sum     [sha256.Size]byte // of the JSON: pagePut's "unchanged?" check
	size    int               // the JSON's length

	rep atomic.Pointer[pageRep]
}

// pageRep: the JSON or its gzipped copy. kept: the JSON stays, because
// gzip didn't make it smaller.
type pageRep struct {
	data []byte
	gz   []byte
	kept bool
}

// pageGzipSlots bounds the background compression to half the CPU threads,
// so a full page rebuild at startup doesn't crowd out requests.
var pageGzipSlots = make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2))

// pageGzipWriters: a gzip.Writer holds ~1 MB of state, and a full rebuild
// compresses a couple of thousand pages: made fresh, they'd be most of the
// rebuild's garbage.
var pageGzipWriters = sync.Pool{New: func() any {
	zw, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression)
	return zw
}}

func gzipPage(data []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(len(data) / 4)
	zw := pageGzipWriters.Get().(*gzip.Writer)
	zw.Reset(&buf)
	_, _ = zw.Write(data)
	_ = zw.Close()
	pageGzipWriters.Put(zw)
	if buf.Len() >= len(data) {
		return nil
	}
	return buf.Bytes()
}

// compressPage compresses e in the background, after pagePut.
func compressPage(e *pageEntry) {
	pageGzipSlots <- struct{}{}
	defer func() { <-pageGzipSlots }()
	e.gzipped()
}

// gzipped: the page gzipped, nil when that's no smaller. The first call
// (compressPage, or a request that came first) replaces the JSON with it.
// Two at once both compress, and store the same.
func (e *pageEntry) gzipped() []byte {
	r := e.rep.Load()
	if r.gz != nil || r.kept {
		return r.gz
	}
	gz := gzipPage(r.data)
	if gz != nil {
		e.rep.Store(&pageRep{gz: gz})
	} else {
		e.rep.Store(&pageRep{data: r.data, kept: true})
	}
	return gz
}

// json: the page's JSON (not to be modified), unzipped if need be.
func (e *pageEntry) json() ([]byte, error) {
	r := e.rep.Load()
	if r.data != nil {
		return r.data, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(r.gz))
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, e.size)
	buf := bytes.NewBuffer(out)
	if _, err := io.Copy(buf, zr); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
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
		return e.json()
	}
	return nil, fs.ErrNotExist
}

// pagePut stores a page's contents, unless it already has exactly these;
// reports whether it changed. data must not be modified afterwards.
func pagePut(key string, data []byte) bool {
	sum := sha256.Sum256(data)
	pageStore.Lock()
	defer pageStore.Unlock()
	if old := pageStore.pages[key]; old != nil && old.sum == sum && old.size == len(data) {
		return false
	}
	if pageStore.pages == nil {
		pageStore.pages = map[string]*pageEntry{}
	}
	e := &pageEntry{
		etag:    `"` + strconv.FormatUint(binary.BigEndian.Uint64(sum[:8]), 36) + `"`,
		modTime: time.Now(),
		sum:     sum,
		size:    len(data),
	}
	e.rep.Store(&pageRep{data: data})
	pageStore.pages[key] = e
	go compressPage(e)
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
	data, err := e.json()
	if err != nil {
		http.Error(w, "page unreadable", http.StatusInternalServerError)
		return
	}
	h.Set("ETag", e.etag)
	http.ServeContent(w, r, "", e.modTime, bytes.NewReader(data))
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
