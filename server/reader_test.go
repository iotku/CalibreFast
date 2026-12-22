package main

import (
	"bytes"
	"strings"
	"testing"
)

// The readers' scripts look their controls up by id and fail loudly when one
// is missing, so both pages must render with everything web/reader-chrome.ts
// needs.
func TestReaderPages(t *testing.T) {
	shared := []string{
		`id="toc-sidebar"`, `id="toc-btn"`, `id="settings-sheet"`, `id="settings-btn"`, `id="bookmark-btn"`,
		`id="prev-btn"`, `id="next-btn"`, `id="scrubber"`, `id="progress-label"`, `id="reader-mini"`,
		`id="reader-toast"`, `id="chapter-title"`, `id="toc-list"`, `id="bookmark-list"`, `id="sync-status"`,
		`data-setting="theme"`, `id="annot-bar"`, `id="annot-note"`, `id="annot-copy"`, `id="annot-delete"`,
		`id="note-dialog"`, `id="koreader-tools"`, `id="ko-export"`, `id="ko-import"`, `id="ko-file"`, `id="ko-status"`, `id="note-text"`, `id="note-quote"`, `id="annotation-list"`,
	}
	for _, tc := range []struct {
		name   string
		search bool
		want   []string
		absent string
	}{
		{"reader.html", true, []string{`id="reader-container"`, `id="search-input"`, `id="search-results"`, `data-setting="flow"`}, ""},
		{"reader-pdf.html", false, []string{`id="pdf-container"`, `id="zoom-in"`, `id="zoom-out"`, `id="zoom-actual"`, `id="zoom-label"`, `id="loupe-btn"`,
			`id="pdf-filter-seg"`, `id="pdf-filter-light-only"`,
			`data-setting="pdfDual"`, `data-setting="pdfRtl"`, `data-setting="pdfCover"`, `data-setting="pdfZoom"`}, `id="search-input"`},
		{"reader-comic.html", false, []string{`id="pdf-container"`, `id="zoom-in"`, `id="zoom-out"`, `id="zoom-actual"`, `id="zoom-label"`, `id="loupe-btn"`,
			`data-setting="comicDual"`, `data-setting="comicCover"`, `data-setting="comicZoom"`, `id="comic-rtl"`}, `id="pdf-filter-seg"`},
	} {
		var buf bytes.Buffer
		data := ReaderPageData{Title: "Library", BookTitle: `A <b>Book</b>`, Search: tc.search}
		if err := templates.ExecuteTemplate(&buf, tc.name, data); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		html := buf.String()
		for _, want := range append(shared, tc.want...) {
			if !strings.Contains(html, want) {
				t.Errorf("%s: missing %s", tc.name, want)
			}
		}
		if tc.absent != "" && strings.Contains(html, tc.absent) {
			t.Errorf("%s: has %s", tc.name, tc.absent)
		}
		if !strings.Contains(html, `A &lt;b&gt;Book&lt;/b&gt;`) || strings.Contains(html, `A <b>Book</b>`) {
			t.Errorf("%s: the book title isn't escaped", tc.name)
		}
	}
}

// A preview (opened from the metadata editor) is marked on the page, which
// hides the bookmark and notes controls (web/reader.css).
func TestReaderPreviewPage(t *testing.T) {
	for _, name := range []string{"reader.html", "reader-pdf.html", "reader-comic.html"} {
		for _, preview := range []bool{false, true} {
			var buf bytes.Buffer
			if err := templates.ExecuteTemplate(&buf, name, ReaderPageData{Title: "Library", Preview: preview}); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			html := buf.String()
			if got := strings.Contains(html, " data-preview>") && strings.Contains(html, `class="r-preview"`); got != preview {
				t.Errorf("%s preview=%v: marked as preview: %v", name, preview, got)
			}
		}
	}
}

func TestPreviewReadLink(t *testing.T) {
	for _, tc := range []struct {
		param, id string
		formats   []string
		want      string
	}{
		{"uuid", "abc-1", []string{"pdf", "EPUB"}, "/read?uuid=abc-1&preview=1"},
		{"uuid", "abc-1", []string{"mobi", "pdf"}, "/read-pdf?uuid=abc-1&preview=1"},
		{"import", "x y", []string{"epub"}, "/read?import=x+y&preview=1"},
		{"uuid", "abc-1", []string{"mobi"}, "/read?uuid=abc-1&format=mobi&preview=1"},
		{"uuid", "abc-1", []string{"mobi", "AZW3"}, "/read?uuid=abc-1&format=azw3&preview=1"},
		{"import", "x", []string{"azw3"}, "/read?import=x&format=azw3&preview=1"},     // converted, as in the library
		{"import", "x", []string{"cbr"}, "/read-comic?import=x&format=cbr&preview=1"}, // /import/{id}/comic/cbr
		{"uuid", "abc-1", []string{"djvu"}, ""},
		{"uuid", "abc-1", nil, ""},
	} {
		if got := previewReadLink(tc.param, tc.id, tc.formats); got != tc.want {
			t.Errorf("previewReadLink(%q, %q, %v) = %q, want %q", tc.param, tc.id, tc.formats, got, tc.want)
		}
	}
}

// A book tagged as manga opens right to left in the comic reader.
func TestComicReaderMangaHint(t *testing.T) {
	for _, manga := range []bool{false, true} {
		var buf bytes.Buffer
		if err := templates.ExecuteTemplate(&buf, "reader-comic.html", ReaderPageData{Title: "Library", Manga: manga}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(buf.String(), " data-manga"); got != manga {
			t.Errorf("manga=%v: marked %v", manga, got)
		}
	}
}

// The PDF reader is told the book's language, to read aloud in.
func TestPDFReaderLanguage(t *testing.T) {
	for lang, want := range map[string]string{"": "", "fra": ` data-lang="fra"`, `"><script>`: ` data-lang="&#34;&gt;&lt;script&gt;"`} {
		var buf bytes.Buffer
		if err := templates.ExecuteTemplate(&buf, "reader-pdf.html", ReaderPageData{Title: "Library", Lang: lang}); err != nil {
			t.Fatal(err)
		}
		if html := buf.String(); strings.Contains(html, " data-lang=") != (want != "") || !strings.Contains(html, want) {
			t.Errorf("lang %q: want %q on the page", lang, want)
		}
	}
}
