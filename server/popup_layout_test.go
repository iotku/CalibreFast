package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/iotku/CalibreFast/internal/testroot"
)

// TestPopupViewsLaidOutLikeABook: the book popup's other views (a
// placeholder's, a user's own placeholder's, a shelf's series) are laid out
// by the book's own rules (book-detail.css, modal.css, book-narrow.css), so
// they keep book.html's wrappers: the header and the info inside
// .book-page-main, beside .book-page-side. Without it the roomy popup's grid
// (cover | main) put the title over the arrows at the bottom right.
func TestPopupViewsLaidOutLikeABook(t *testing.T) {
	views := map[string]string{
		"placeholder.html":  "placeholder-popup",
		"user-missing.html": "user-missing-popup",
		"series-popup.html": "series-popup",
	}
	ws := regexp.MustCompile(`\s+`)
	for file, name := range views {
		b, err := os.ReadFile(filepath.Join(testroot.Dir, "templates", file))
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		start := strings.Index(src, `{{ define "`+name+`" }}`)
		if start < 0 {
			t.Errorf("%s: no %q", file, name)
			continue
		}
		def := ws.ReplaceAllString(src[start:], " ")
		main := strings.Index(def, `<div class="book-page-main">`)
		header := strings.Index(def, `<div class="book-header">`)
		info := strings.Index(def, `<div class="book-page-info">`)
		side := strings.Index(def, `<div class="book-page-side">`)
		if main < 0 || header < main || info < header || side < info {
			t.Errorf("%s %q: want .book-page-main holding .book-header and .book-page-info, then .book-page-side (as book.html)", file, name)
		}
	}
}
