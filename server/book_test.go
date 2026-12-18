package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/iotku/CalibreFast/pkg/opf"
)

// coverHue must match coverHue in web/utils.ts (values from running it in a
// browser), so the book page's placeholder matches the library card.
func TestCoverHueMatchesJS(t *testing.T) {
	for uuid, want := range map[string]int{
		"1fb32edc-688c-461b-94fb-6fd25800189a": 143,
		"cb771cce-d1f7-4953-b432-3c1baef06ed9": 286,
		"afb0981a-7ab9-4475-aad1-3327c80d5462": 93,
		"f28b0d18-24c5-4921-84eb-ec719f344b17": 278,
		"a":                                    97,
		"":                                     0,
	} {
		if got := coverHue(uuid); got != want {
			t.Errorf("coverHue(%q) = %d, want %d", uuid, got, want)
		}
	}
}

// The book page shows the first 10 tags and 5 authors; the rest are marked
// for "+N more" (user.ts and style.css hide them until it's clicked).
func TestBookPageLimitsTagsAndAuthors(t *testing.T) {
	render := func(tags, authors int) string {
		t.Helper()
		data := BookPageData{UUID: "u", Title: "T"}
		for i := range tags {
			data.Tags = append(data.Tags, fmt.Sprintf("tag%d", i))
		}
		for i := range authors {
			data.Authors = append(data.Authors, fmt.Sprintf("author%d", i))
		}
		var buf bytes.Buffer
		if err := templates.ExecuteTemplate(&buf, "book.html", data); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}

	html := render(13, 7)
	for _, want := range []string{`+3 more</button>`, `and 2 more</button>`, `tag meta-link more-extra">tag10<`, `tag meta-link">tag9<`} {
		if !strings.Contains(html, want) {
			t.Errorf("13 tags, 7 authors: missing %s", want)
		}
	}
	if got := strings.Count(html, "more-extra"); got != 3+2 {
		t.Errorf("13 tags, 7 authors: %d hidden, want 5", got)
	}

	html = render(10, 5)
	if strings.Contains(html, "more-extra") || strings.Contains(html, "more-toggle") {
		t.Error("10 tags, 5 authors: nothing should be hidden")
	}
}

// The details list: the work's identifiers by name (not the library's
// bookkeeping ones), the languages, the PDF's length and the formats.
func TestBookPageDetails(t *testing.T) {
	data := BookPageData{
		UUID: "u", Title: "T: Sub (2nd Edition)", Date: "March 14, 2021", Publisher: "Harrow", Series: "Saga", SeriesIndex: "2",
		Languages: []BookLanguage{{Code: "eng", Name: "English"}},
		Formats:   []string{"epub", "pdf"},
		PDFPages:  412,
		Identifiers: bookIdentifiers([]opf.Identifier{
			{Scheme: "ISBN", Value: "9781000000000"},
			{Scheme: "isbn", Value: "9781000000000"}, // a repeat
			{Scheme: "goodreads", Value: "123"},
			{Scheme: "calibre", Value: "7"},
			{Scheme: "uuid", Value: "u"},
			{Value: "urn:uuid:abc"},
			{Scheme: "mobi-asin", Value: " "},
		}),
	}
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, "book.html", data); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, want := range []string{
		`<dt>Published</dt><dd>March 14, 2021</dd>`,
		`<dt>Language</dt>`, `href="/lang/eng"`,
		`<dt>Length</dt><dd>412 pages (PDF)</dd>`,
		`<dd class="book-details-formats">epub, pdf</dd>`,
		`<dt>ISBN</dt><dd class="book-details-id"><a href="https://search.worldcat.org/isbn/9781000000000" target="_blank" rel="noopener noreferrer"`,
		`>9781000000000</a></dd>`,
		`<dt>Goodreads</dt><dd class="book-details-id"><a href="https://www.goodreads.com/book/show/123"`,
		`<div class="book-series-kicker"><a href="/series/Saga">Saga</a> · Book 2</div>`,
		`<span class="book-subtitle">Sub</span></h1>`,
		`<h1>T <span class="pill book-edition">2nd Edition</span> <span class="book-quick-links"><a href="/book/get/`,
		`<title>T: Sub (2nd Edition)</title>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(html, `<dt>Edition</dt>`) {
		t.Error("the edition is after the title, not in the details too")
	}
	if n := strings.Count(html, `class="book-details-id"`); n != 2 {
		t.Errorf("%d identifiers shown, want 2 (no library ones, blanks or repeats)", n)
	}
	if strings.Contains(html, "Language: English") {
		t.Error("the book page's tags row repeats the language")
	}
}

// A book a reader opens gets a Preview button beside its title, opening the
// reader in preview mode; one with no such format gets none.
func TestBookPagePreviewButton(t *testing.T) {
	render := func(formats ...string) string {
		t.Helper()
		data := BookPageData{UUID: "u-1", Title: "T", Formats: formats, PreviewLink: previewReadLink("uuid", "u-1", formats)}
		var buf bytes.Buffer
		if err := templates.ExecuteTemplate(&buf, "book.html", data); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	for _, c := range []struct {
		formats []string
		want    string
	}{
		{[]string{"pdf", "epub"}, `href="/read?uuid=u-1&amp;preview=1"`},
		{[]string{"pdf"}, `href="/read-pdf?uuid=u-1&amp;preview=1"`},
		{[]string{"mobi"}, `href="/read?uuid=u-1&amp;format=mobi&amp;preview=1"`},
	} {
		html := render(c.formats...)
		if !strings.Contains(html, `aria-label="Preview book"`) || !strings.Contains(html, c.want) {
			t.Errorf("%v: no preview link %s", c.formats, c.want)
		}
	}
	if html := render("txt"); strings.Contains(html, `aria-label="Preview book"`) {
		t.Error("txt only: should have no preview button")
	}
}

// The list view's details pane (?view=pane) is the book's page, laid out
// narrow by its width as on a phone, with the thumbnail for a cover that
// opens the popup instead of the reader.
func TestBookPaneView(t *testing.T) {
	render := func(pane bool, formats ...string) string {
		t.Helper()
		data := BookPageData{UUID: "u-1", Title: "T", Authors: []string{"A"}, Formats: formats, Series: "S", SeriesIndex: "2", HasCover: true, Pane: pane}
		var buf bytes.Buffer
		if err := templates.ExecuteTemplate(&buf, "book.html", data); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	html := render(true, "epub", "mobi")
	for _, want := range []string{`class="book-page"`, `data-pane-open`, `class="book-user-actions" data-uuid="u-1"`,
		`href="/read?uuid=u-1"`, `href="/download/u-1/mobi"`, `class="book-offline"`, `class="book-shelves-block"`, `class="book-shelves-slot"`, `Book 2`} {
		if !strings.Contains(html, want) {
			t.Errorf("pane: missing %s", want)
		}
	}
	if strings.Contains(html, "cover-link") || strings.Contains(html, `src="/cover/u-1`) {
		t.Error("pane: has the popup's full cover or its read link")
	}
	if html := render(false, "epub"); strings.Contains(html, "data-pane-open") || !strings.Contains(html, "cover-link") {
		t.Error("popup: should have the cover that reads, not the pane's")
	}
}

// The details give each format's file size beside it.
func TestBookFormatSizes(t *testing.T) {
	data := BookPageData{UUID: "u-1", Title: "T", Formats: []string{"epub", "pdf"}, FormatSizes: map[string]string{"epub": "1.2 MB"}}
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, "book.html", data); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	if !strings.Contains(html, `epub <span class="book-details-size">(1.2 MB)</span>, pdf</dd>`) {
		t.Error("details: no size beside the EPUB, or one beside the PDF")
	}
}

func TestSplitBookTitle(t *testing.T) {
	for _, c := range []struct{ in, name, sub, ed string }{
		{"Eloquent JavaScript: A Modern Introduction to Programming (4th Edition)", "Eloquent JavaScript", "A Modern Introduction to Programming", "4th Edition"},
		{"Dune", "Dune", "", ""},
		{"Linnet: A Romance", "Linnet", "A Romance", ""},
		{"The C Programming Language (Second Edition)", "The C Programming Language", "", "Second Edition"},
		{"Physics [Revised ed.]", "Physics", "", "Revised ed."},
		{"Title: Part: Three", "Title", "Part: Three", ""},
		{"10:04", "10:04", "", ""},
		{"Re:Zero", "Re:Zero", "", ""},
		{": Nothing before", ": Nothing before", "", ""},
		{"Ends with colon:", "Ends with colon:", "", ""},
		{"(First Edition)", "(First Edition)", "", ""},
		{"Persuasion (Penguin Classics)", "Persuasion (Penguin Classics)", "", ""},
	} {
		n, s, e := splitBookTitle(c.in)
		if n != c.name || s != c.sub || e != c.ed {
			t.Errorf("splitBookTitle(%q) = %q, %q, %q; want %q, %q, %q", c.in, n, s, e, c.name, c.sub, c.ed)
		}
	}
}

func TestIdentifierURL(t *testing.T) {
	for _, c := range []struct{ scheme, value, want string }{
		{"isbn", "978-0-14-143951-8", "https://search.worldcat.org/isbn/9780141439518"},
		{"ISBN", "014143951x", "https://search.worldcat.org/isbn/014143951X"},
		{"google", "aBc_D-1234", "https://books.google.com/books?id=aBc_D-1234"},
		{"amazon", "B00ABCDEFG", "https://www.amazon.com/dp/B00ABCDEFG"},
		{"amazon_uk", "b00abcdefg", "https://www.amazon.co.uk/dp/B00ABCDEFG"},
		{"goodreads", "12345", "https://www.goodreads.com/book/show/12345"},
		{"hardcover", "the-salt-road", "https://hardcover.app/books/the-salt-road"},
		{"openlibrary", "OL123M", "https://openlibrary.org/books/OL123M"},
		{"olid", "OL45W", "https://openlibrary.org/works/OL45W"},
		{"doi", "10.1000/xyz123", "https://doi.org/10.1000/xyz123"},
		{"oclc", "12345678", "https://search.worldcat.org/title/12345678"},
		{"lccn", "2001012345", "https://lccn.loc.gov/2001012345"},
		{"issn", "1234-567X", "https://search.worldcat.org/issn/1234-567X"},
		// Not the scheme's shape (metadata is anyone's): no link.
		{"isbn", "javascript:alert(1)", ""},
		{"isbn", "12345", ""},
		{"google", "../../evil", ""},
		{"amazon", "B00/../x?y=1", ""},
		{"goodreads", "1/../../x", ""},
		{"doi", "10.1000/a b", ""},
		{"hardcover", "Bad Slug", ""},
		{"uri", "https://example.com", ""},
		{"calibre", "1", ""},
	} {
		if got := identifierURL(c.scheme, c.value); got != c.want {
			t.Errorf("identifierURL(%q, %q) = %q; want %q", c.scheme, c.value, got, c.want)
		}
	}
}

// Truncated or malformed publisher HTML descriptions must never leave unclosed
// formatting/block tags or stray closing tags that escape .description and
// corrupt the surrounding book modal / standalone page DOM.
func TestSanitizeDescriptionBalancesHTML(t *testing.T) {
	t.Run("unclosed formatting tags from truncated description", func(t *testing.T) {
		raw := `<P><B>Headline</B><BR /><b>—Author of <i>Boy...`
		got := sanitizeDescription(raw)
		if !strings.HasSuffix(got, `<i>Boy...</i></b></p>`) {
			t.Errorf("got %q, want balanced closing </i></b></p>", got)
		}
	})

	t.Run("stray closing div dropped", func(t *testing.T) {
		raw := `<p>First</p></div></div><p>Second</p>`
		got := sanitizeDescription(raw)
		if strings.Contains(got, "</div>") {
			t.Errorf("stray </div> leaked: %q", got)
		}
		if !strings.Contains(got, "<p>First</p>") || !strings.Contains(got, "<p>Second</p>") {
			t.Errorf("content lost: %q", got)
		}
	})

	t.Run("unclosed block and table closed", func(t *testing.T) {
		raw := `<div><table><tr><td>Cell`
		got := sanitizeDescription(raw)
		if !strings.HasSuffix(got, `</td></tr></tbody></table></div>`) {
			t.Errorf("got %q, want closed table and div", got)
		}
	})

	t.Run("unsafe markup still stripped", func(t *testing.T) {
		raw := `<p>Hi<script>alert(1)</script><img src=x onerror=alert(2)><b>ok`
		got := sanitizeDescription(raw)
		if strings.Contains(got, "script") || strings.Contains(got, "onerror") {
			t.Errorf("unsafe markup leaked: %q", got)
		}
		if !strings.HasSuffix(got, `<b>ok</b></p>`) {
			t.Errorf("got %q, want balanced <b>ok</b></p>", got)
		}
	})
}
