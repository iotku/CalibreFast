package epubzip

import (
	"strings"
	"testing"
)

func TestXHTMLText(t *testing.T) {
	doc := `<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>SECRET 9783161484100</title>
<style>p { margin: 0 }</style></head>
<body><div class="copy"><p>Copyright &copy; 2015</p>
<p>ISBN&nbsp;978-0-13-419058-7
   (ebook)</p><script>var x = "SECRET 9783161484100";</script>
<p>Next<br/>line</p></div></body></html>`
	text := XHTMLText([]byte(doc))
	if strings.Contains(text, "SECRET") {
		t.Errorf("text from <title>/<script> leaked: %q", text)
	}
	for _, want := range []string{"Copyright © 2015", "ISBN 978-0-13-419058-7 (ebook)", "Next\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %q", want, text)
		}
	}
}

// Tag soup, as a Kindle book's text cut at a record boundary: an end tag
// with no start, a cut-off tag at the end, Kindle's page breaks.
func TestHTMLText(t *testing.T) {
	got := HTMLText([]byte(`</p><head><title>Hidden</title></head><p>One &amp; two</p><mbp:pagebreak/>` +
		`<p>ISBN&nbsp;978-0-13-419058-7</div><script>no()</script><p>Last <b>bit</b></p><p cla`))
	want := "\n\nOne & two\n\n\nISBN 978-0-13-419058-7\n\nLast bit\n"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
