package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServePagesCaching(t *testing.T) {
	pageStoreReset()
	t.Cleanup(pageStoreReset)
	pagePut(pageFile(1), []byte(`[]`))
	pagesVersion.Store(12345)
	h := servePages()
	get := func(url string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
		return rec.Code, rec.Header().Get("Cache-Control")
	}

	if code, cc := get("/pages/page1.json?v=" + currentPagesVersion()); code != 200 || cc != "private, max-age=31536000, immutable" {
		t.Errorf("current version: %d %q, want 200 and cached for good", code, cc)
	}
	for _, url := range []string{"/pages/page1.json", "/pages/page1.json?v=old"} {
		if code, cc := get(url); code != 200 || cc != "no-cache" {
			t.Errorf("%s: %d %q, want 200 and no-cache", url, code, cc)
		}
	}
	// A rewrite changes the version: what was current is now revalidated.
	old := currentPagesVersion()
	pagesVersion.Store(67890)
	if _, cc := get("/pages/page1.json?v=" + old); cc != "no-cache" {
		t.Errorf("stale version: %q, want no-cache", cc)
	}
	// Only pages that are there; nothing is read from disk.
	for _, url := range []string{"/pages/page2.json", "/pages/", "/pages/../main.go", "/pages/shuffle/page1.json"} {
		if code, _ := get(url); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", url, code)
		}
	}
}

func TestServePagesGzipAndETag(t *testing.T) {
	pageStoreReset()
	t.Cleanup(pageStoreReset)
	body := []byte(`[` + strings.Repeat(`{"title":"A book","uuid":"x"},`, 60) + `{}]`)
	pagePut(shufflePageFile(1), body)
	h := servePages()
	do := func(hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/pages/shuffle/page1.json", nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	plain := do(nil)
	if plain.Code != 200 || !bytes.Equal(plain.Body.Bytes(), body) || plain.Header().Get("Content-Encoding") != "" {
		t.Fatalf("plain: %d %q", plain.Code, plain.Header().Get("Content-Encoding"))
	}
	if ct := plain.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	etag := plain.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}

	gz := do(map[string]string{"Accept-Encoding": "gzip"})
	if gz.Header().Get("Content-Encoding") != "gzip" || gz.Body.Len() >= len(body) {
		t.Fatalf("gzip: %q, %d bytes of %d", gz.Header().Get("Content-Encoding"), gz.Body.Len(), len(body))
	}
	zr, err := gzip.NewReader(gz.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(zr); !bytes.Equal(got, body) {
		t.Fatal("gzipped body differs")
	}

	gzTag := gz.Header().Get("ETag")
	if gzTag == "" || gzTag == etag {
		t.Errorf("gzip ETag %q, plain %q: want another", gzTag, etag)
	}
	for enc, tag := range map[string]string{"": etag, "gzip": gzTag} {
		if rec := do(map[string]string{"If-None-Match": tag, "Accept-Encoding": enc}); rec.Code != http.StatusNotModified {
			t.Errorf("If-None-Match (%q): %d, want 304", enc, rec.Code)
		}
	}
	// New contents, new ETag.
	pagePut(shufflePageFile(1), []byte(`[]`))
	if rec := do(map[string]string{"If-None-Match": etag}); rec.Code != 200 || rec.Header().Get("ETag") == etag {
		t.Errorf("after a change: %d %q", rec.Code, rec.Header().Get("ETag"))
	}
}

// Writing the pages leaves nothing on disk, and leaves alone a pages/
// folder an earlier version wrote (or anyone else's).
func TestLibraryPagesInMemory(t *testing.T) {
	db := catalogFixture(t)
	setupTestAppDB(t)
	t.Chdir(t.TempDir())
	for i := range 3 {
		addTestBook(t, db, fmt.Sprintf("Book %d", i), []string{"A"}, nil, "", "epub")
	}
	if err := writeLibraryPages(); err != nil {
		t.Fatal(err)
	}
	refreshLibraryPages()
	if _, err := os.Stat("pages"); err == nil {
		t.Fatal("pages/ was created")
	}
	books, err := readPage(1)
	if err != nil || len(books) != 3 {
		t.Fatalf("page 1: %d books, %v", len(books), err)
	}
	if _, err := pageBytes(shufflePageFile(1)); err != nil {
		t.Fatal("no shuffle page:", err)
	}

	old := []string{"pages/page1.json", "pages/shuffle/page1.json", "pages/discover/featured.json"}
	for _, f := range old {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("[]"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeLibraryPages(); err != nil {
		t.Fatal(err)
	}
	for _, f := range old {
		if data, err := os.ReadFile(f); err != nil || string(data) != "[]" {
			t.Errorf("%s touched: %q, %v", f, data, err)
		}
	}
}

// A library that gets shorter loses the pages past its end.
func TestPagesDropPastEnd(t *testing.T) {
	pageStoreReset()
	t.Cleanup(pageStoreReset)
	c := &catalog{}
	for i := range booksPerPage*2 + 1 {
		c.books = append(c.books, catalogBook{Book: Book{Title: "T", UUID: fmt.Sprint(i)}, ID: int64(i), Timestamp: fmt.Sprintf("%06d", i)})
	}
	c.shuffle = randomOrder(0, len(c.books))
	pagesMu.Lock()
	defer pagesMu.Unlock()
	if _, err := writePagesFromCatalog(c); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{pageFile(3), shufflePageFile(3)} {
		if _, err := pageBytes(k); err != nil {
			t.Fatalf("%s missing", k)
		}
	}
	c.books[0].Removed = true
	if changed, err := writePagesFromCatalog(c); err != nil || !changed {
		t.Fatalf("changed %v, %v", changed, err)
	}
	for _, k := range []string{pageFile(3), shufflePageFile(3)} {
		if _, err := pageBytes(k); err == nil {
			t.Errorf("%s still there", k)
		}
	}
}

// BenchmarkWritePages: building every page of a 70k-book library from the
// catalog, as at startup.
func BenchmarkWritePages(b *testing.B) {
	c := &catalog{}
	for i := range 70000 {
		c.books = append(c.books, catalogBook{
			Book: Book{
				Title: fmt.Sprintf("A Fairly Ordinary Book Title %d", i), Authors: "Some Author & Another",
				SeriesIndex: 1, PubDate: "2001-01-01T00:00:00+00:00", UUID: fmt.Sprintf("0b5e3c1e-0000-4000-8000-%012d", i),
				LastModified: "1700000000",
			},
			ID: int64(i), Timestamp: fmt.Sprintf("2020-01-01 %08d", i),
		})
	}
	c.shuffle = randomOrder(0, len(c.books))
	b.Cleanup(pageStoreReset)
	pagesMu.Lock()
	defer pagesMu.Unlock()
	for b.Loop() {
		pageStoreReset()
		if _, err := writePagesFromCatalog(c); err != nil {
			b.Fatal(err)
		}
	}
}
