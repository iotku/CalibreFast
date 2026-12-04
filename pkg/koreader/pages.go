package koreader

import (
	"strings"
)

// PageCount estimates how many pages the web reader gives an EPUB: epub.js
// (book.locations.generate) splits each spine item's body text into pages of
// charsPerPage characters, counting the text nodes that aren't only white
// space, and starts a new page with every item. Items that can't be read
// count nothing.
func PageCount(file string, charsPerPage int) (int, error) {
	b, err := openEPUB(file)
	if err != nil {
		return 0, err
	}
	defer b.Close()
	pages := 0
	for _, href := range b.itemrefs {
		if href == "" {
			continue
		}
		data, err := b.readFile(href)
		if err != nil {
			continue
		}
		c, err := parseChapter(data)
		if err != nil {
			continue
		}
		chars := 0
		for _, t := range c.texts {
			if inBody(t) && strings.TrimSpace(string(t.text)) != "" {
				chars += len(t.text)
			}
		}
		pages += (chars + charsPerPage - 1) / charsPerPage
	}
	return pages, nil
}

// inBody: n is inside <body>, and not in a script or style there.
func inBody(n *tnode) bool {
	for p := n.parent; p != nil; p = p.parent {
		switch p.name {
		case "script", "style":
			return false
		case "body":
			return true
		}
	}
	return false
}
