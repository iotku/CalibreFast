package epubzip

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"unicode"

	"github.com/iotku/CalibreFast/pkg/xml11"
	"golang.org/x/net/html"
)

// Elements whose text isn't shown, and block elements, which end a line.
var (
	textSkipElements  = map[string]bool{"head": true, "script": true, "style": true, "title": true}
	textBlockElements = map[string]bool{
		"address": true, "article": true, "aside": true, "blockquote": true, "body": true, "br": true,
		"dd": true, "div": true, "dl": true, "dt": true, "figcaption": true, "figure": true, "footer": true,
		"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "header": true, "hr": true,
		"li": true, "nav": true, "ol": true, "p": true, "pre": true, "section": true, "table": true,
		"td": true, "th": true, "tr": true, "ul": true,
	}
)

// XHTMLText is the visible text of an (X)HTML document, one block per line
// and whitespace collapsed. It's lenient: a malformed document gives the
// text up to the error.
func XHTMLText(data []byte) string {
	d := xml.NewDecoder(bytes.NewReader(xml11.XML11To10(data)))
	d.Strict = false
	d.AutoClose = xml.HTMLAutoClose
	d.Entity = xml.HTMLEntity
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	var b strings.Builder
	skip := 0
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if textSkipElements[name] {
				skip++
			}
			if textBlockElements[name] {
				b.WriteByte('\n')
			}
		case xml.EndElement:
			name := strings.ToLower(t.Name.Local)
			if textSkipElements[name] && skip > 0 {
				skip--
			}
			if textBlockElements[name] {
				b.WriteByte('\n')
			}
		case xml.CharData:
			if skip == 0 {
				writeCollapsed(&b, string(t))
			}
		}
	}
	return b.String()
}

// HTMLText is the visible text of HTML as XHTMLText gives it, read the way
// browsers read tag soup: unmatched or cut-off tags don't stop it. For
// markup that isn't a well-formed document, such as a Kindle book's text
// (with its <mbp:pagebreak/>s) cut at a record boundary.
func HTMLText(data []byte) string {
	z := html.NewTokenizer(bytes.NewReader(data))
	var b strings.Builder
	skip := 0
	for {
		switch z.Next() {
		case html.ErrorToken:
			return b.String()
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			n := strings.ToLower(string(name))
			if textSkipElements[n] && z.Token().Type == html.StartTagToken {
				skip++
			}
			if textBlockElements[n] || n == "mbp:pagebreak" {
				b.WriteByte('\n')
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			n := strings.ToLower(string(name))
			if textSkipElements[n] && skip > 0 {
				skip--
			}
			if textBlockElements[n] {
				b.WriteByte('\n')
			}
		case html.TextToken:
			if skip == 0 {
				writeCollapsed(&b, html.UnescapeString(string(z.Raw())))
			}
		}
	}
}

// writeCollapsed writes s with each run of whitespace (newlines included)
// as one space.
func writeCollapsed(b *strings.Builder, s string) {
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	if space {
		b.WriteByte(' ')
	}
}
