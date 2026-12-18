package main

import (
	"bytes"
	"image"
	_ "image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// thumbGet asks for a thumbnail; it returns the image's width and the
// answer's Cache-Control.
func thumbGet(t *testing.T, target string) (width int, cacheControl string) {
	t.Helper()
	rec := httptest.NewRecorder()
	coverThumbHandler(rec, httptest.NewRequest(http.MethodGet, target, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: %d", target, rec.Code)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("%s: %v", target, err)
	}
	return cfg.Width, rec.Header().Get("Cache-Control")
}

const thumbKept = "public, max-age=31536000, immutable"

// A high-density screen asks for ?s=2 and gets the 600px thumbnail, kept
// beside the 400px one; a new cover removes both.
func TestCoverThumb2x(t *testing.T) {
	db := catalogFixture(t)
	covered, _ := thumbLibrary(t, db, 1) // covers 1200px wide
	uuid := covered[0]
	t.Cleanup(func() { lastThumb2x.Store(0); drainBacklog() })

	// Nothing cached: the 2x is made now (there's no 1x to send meanwhile).
	if w, cc := thumbGet(t, "/cover-thumb/"+uuid+"?t=1&s=2"); w != thumb2xWidth || cc != thumbKept {
		t.Errorf("2x: %dpx, %q; want %d, kept", w, cc, thumb2xWidth)
	}
	if w, _ := thumbGet(t, "/cover-thumb/"+uuid+"?t=1&s=2"); w != thumb2xWidth { // from the cache
		t.Errorf("cached 2x is %dpx wide, want %d", w, thumb2xWidth)
	}
	if w, _ := thumbGet(t, "/cover-thumb/"+uuid+"?t=1"); w != thumbWidth {
		t.Errorf("1x is %dpx wide, want %d", w, thumbWidth)
	}
	if !thumb2xWanted() {
		t.Error("a 2x request doesn't turn on 2x warming")
	}

	stamp, err := bookCoverStamp(uuid)
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []thumbSize{thumb1x, thumb2x} {
		if !thumbCached(uuid, size) {
			t.Errorf("size %d not cached", size)
		}
	}
	if err := removeThumbs(uuid, stamp); err != nil {
		t.Fatal(err)
	}
	for _, size := range []thumbSize{thumb1x, thumb2x} {
		if _, err := os.Stat(thumbCachePath(uuid, stamp, size)); !os.IsNotExist(err) {
			t.Errorf("size %d still cached after removeThumbs: %v", size, err)
		}
	}
	if err := removeThumbs(uuid, stamp); err != nil {
		t.Errorf("removing thumbnails that aren't there: %v", err)
	}
}

// With only the 1x made, a 2x request gets it at once, kept briefly, and
// the 2x goes to the backlog; once made, the 2x is sent. A cover narrower
// than the 1x has no other 2x: its 1x is sent to be kept, nothing queued.
func TestCoverThumb2xFallback(t *testing.T) {
	db := catalogFixture(t)
	covered, _ := thumbLibrary(t, db, 2)
	big, small := covered[0], covered[1]
	var path string
	if err := db.QueryRow(`SELECT path FROM books WHERE uuid = ?`, small).Scan(&path); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(baseDir, path, "cover.jpg"), testJPEG(t, 300, 450, 80))
	drainBacklog()
	t.Cleanup(func() { lastThumb2x.Store(0); drainBacklog() })

	thumbGet(t, "/cover-thumb/"+big+"?t=1")
	w, cc := thumbGet(t, "/cover-thumb/"+big+"?t=1&s=2")
	if w != thumbWidth || cc != "public, max-age="+strconv.Itoa(thumbFallbackMaxAge) {
		t.Errorf("fallback: %dpx, %q; want the 1x, kept briefly", w, cc)
	}
	if _, ok := backlogged.Load(thumbJob{big, thumb2x}); !ok {
		t.Error("the 2x wasn't queued")
	}
	if _, _, err := loadThumb(big, thumb2x, func() error { return nil }); err != nil { // the backlog's work
		t.Fatal(err)
	}
	if w, cc := thumbGet(t, "/cover-thumb/"+big+"?t=1&s=2"); w != thumb2xWidth || cc != thumbKept {
		t.Errorf("after the backlog: %dpx, %q; want the 2x, kept", w, cc)
	}

	drainBacklog()
	thumbGet(t, "/cover-thumb/"+small+"?t=1")
	if w, cc := thumbGet(t, "/cover-thumb/"+small+"?t=1&s=2"); w != 300 || cc != thumbKept {
		t.Errorf("small cover: %dpx, %q; want 300, kept", w, cc)
	}
	if n := len(thumbBacklog); n != 0 {
		t.Errorf("small cover queued %d thumbnails", n)
	}
}

// Warming makes 2x thumbnails too while high-density screens ask for them.
func TestWarmThumbs2x(t *testing.T) {
	db := catalogFixture(t)
	covered, _ := thumbLibrary(t, db, 1)
	warmingOn(t)
	t.Cleanup(func() { lastThumb2x.Store(0) })

	lastThumb2x.Store(0)
	warmThumbs(covered...)
	if got := queued(t, 1); len(got) != 1 || !got[covered[0]] {
		t.Errorf("no 2x screen: queued %v, want the 1x", got)
	}
	lastThumb2x.Store(time.Now().UnixNano())
	warmThumbs(covered...)
	if got := queued(t, 2); len(got) != 2 || !got[covered[0]] || !got[covered[0]+"@2x"] {
		t.Errorf("2x screen: queued %v, want both", got)
	}
	lastThumb2x.Store(time.Now().Add(-thumb2xWarmFor - time.Hour).UnixNano())
	if thumb2xWanted() {
		t.Error("2x warming still on long after the last 2x request")
	}
}

// thumbSrc makes the URL web/utils.ts coverUrl does, so the browser reuses it.
func TestThumbSrc(t *testing.T) {
	for _, c := range []struct {
		modTime string
		hi      bool
		want    string
	}{
		{"20240101", false, "/cover-thumb/u-1?t=20240101"},
		{"20240101", true, "/cover-thumb/u-1?t=20240101&s=2"},
		{"", false, "/cover-thumb/u-1"},
		{"", true, "/cover-thumb/u-1?s=2"},
	} {
		if got := thumbSrc("u-1", c.modTime, c.hi); got != c.want {
			t.Errorf("thumbSrc(%q, %t) = %q, want %q", c.modTime, c.hi, got, c.want)
		}
	}
}

// The popup asks for the thumbnail the grid loaded: the 2x when the page
// set thumb2xCookie, and a different ETag so a cached 1x page isn't reused.
func TestBookPopupThumb2x(t *testing.T) {
	db := setupRecycleLibrary(t)
	b := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	var path string
	if err := db.QueryRow(`SELECT path FROM books WHERE uuid = ?`, b.uuid).Scan(&path); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(baseDir, path, "cover.jpg"), testJPEG(t, 600, 900, 80))

	get := func(hi bool) (body, etag string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/book/get/"+b.uuid, nil)
		req.Header.Set("HX-Request", "true")
		if hi {
			req.AddCookie(&http.Cookie{Name: thumb2xCookie, Value: "1"})
		}
		rec := httptest.NewRecorder()
		bookHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("popup: %d", rec.Code)
		}
		return rec.Body.String(), rec.Header().Get("ETag")
	}
	lo, loTag := get(false)
	hi, hiTag := get(true)
	if !strings.Contains(lo, `src="/cover-thumb/`+b.uuid) || strings.Contains(lo, "s=2") {
		t.Errorf("1x popup's thumbnail:\n%s", lo)
	}
	if !strings.Contains(hi, "s=2\"") {
		t.Errorf("2x popup asks for no 2x thumbnail:\n%s", hi)
	}
	if loTag == hiTag {
		t.Errorf("both popups have ETag %s", loTag)
	}
}
