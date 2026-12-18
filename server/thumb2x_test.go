package main

import (
	"bytes"
	"image"
	_ "image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A high-density screen asks for ?s=2 and gets the 600px thumbnail, kept
// beside the 400px one; a new cover removes both.
func TestCoverThumb2x(t *testing.T) {
	db := catalogFixture(t)
	covered, _ := thumbLibrary(t, db, 1) // covers 1200px wide
	uuid := covered[0]

	width := func(target string) int {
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
		return cfg.Width
	}
	if w := width("/cover-thumb/" + uuid + "?t=1"); w != thumbWidth {
		t.Errorf("1x is %dpx wide, want %d", w, thumbWidth)
	}
	if w := width("/cover-thumb/" + uuid + "?t=1&s=2"); w != thumb2xWidth {
		t.Errorf("2x is %dpx wide, want %d", w, thumb2xWidth)
	}
	if w := width("/cover-thumb/" + uuid + "?t=1&s=2"); w != thumb2xWidth { // from the cache
		t.Errorf("cached 2x is %dpx wide, want %d", w, thumb2xWidth)
	}

	stamp, err := bookCoverStamp(uuid)
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []thumbSize{thumb1x, thumb2x} {
		if _, err := os.Stat(thumbCachePath(uuid, stamp, size)); err != nil {
			t.Errorf("size %d not cached: %v", size, err)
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
