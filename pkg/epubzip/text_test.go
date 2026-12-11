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
