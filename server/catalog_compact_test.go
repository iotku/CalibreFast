package main

import (
	"reflect"
	"strings"
	"testing"
	"unsafe"
)

// TestCatalogCompact: packing changes no value, shares what repeats, and an
// append to one book's slice never writes over the next book's.
func TestCatalogCompact(t *testing.T) {
	c := newCatalog()
	long := strings.Repeat("x", packBlock) // kept as it is
	for i, title := range []string{"The Hobbit", "Dune", "Dune", long, ""} {
		b := catalogBook{
			Book:        Book{Title: title, Authors: "Frank Herbert", PubDate: "1965-08-01T00:00:00+00:00", UUID: string(rune('a'+i)) + "-uuid", Path: "Herbert/" + title, LastModified: "20240101"},
			Sort:        title,
			TagIDs:      []int32{int32(i), 7},
			AuthorIDs:   []int32{1},
			Formats:     []string{"epub", "pdf"},
			ISBNs:       []string{"9780441013593"},
			Identifiers: []string{"isbn:9780441013593"},
			Custom:      []customCell{{Col: 1, Names: []string{"Read"}, Date: "2024-01-01"}},
		}
		if i == 0 {
			b.Sort = "Hobbit, The"
		}
		c.books = append(c.books, b)
	}
	c.tagNames[7] = "sf"
	c.authorNames[1] = "Frank Herbert"
	c.authorSorts[1] = "Herbert, Frank"
	c.seriesNames[2] = "Dune"
	c.seriesSorts[2] = "Dune"

	want := cloneCatalogBooks(t, c)
	c.compact()
	if !reflect.DeepEqual(c.books, want.books) || !reflect.DeepEqual(c.authorSorts, want.authorSorts) ||
		!reflect.DeepEqual(c.seriesSorts, want.seriesSorts) || !reflect.DeepEqual(c.tagNames, want.tagNames) {
		t.Fatal("compact changed the catalog's values")
	}
	same := func(a, b string) bool { return a != "" && a == b && unsafe.StringData(a) == unsafe.StringData(b) } // one copy
	if !same(c.books[0].Authors, c.books[1].Authors) || !same(c.books[0].Formats[0], c.books[2].Formats[0]) {
		t.Error("repeated values aren't shared")
	}
	if !same(c.books[1].Sort, c.books[1].Title) || !same(c.seriesSorts[2], c.seriesNames[2]) {
		t.Error("a sort equal to its title or name isn't shared")
	}
	next := c.books[1].TagIDs[0]
	_ = append(c.books[0].TagIDs, 99)
	_ = append(c.books[0].Formats, "mobi")
	if c.books[1].TagIDs[0] != next || c.books[1].Formats[0] != "epub" {
		t.Error("an append to one book's slice wrote over the next book's")
	}
}

func cloneCatalogBooks(t *testing.T, c *catalog) *catalog {
	t.Helper()
	out := newCatalog()
	for _, b := range c.books {
		b.TagIDs = append([]int32(nil), b.TagIDs...)
		b.AuthorIDs = append([]int32(nil), b.AuthorIDs...)
		b.Formats = append([]string(nil), b.Formats...)
		b.ISBNs = append([]string(nil), b.ISBNs...)
		b.Identifiers = append([]string(nil), b.Identifiers...)
		var cells []customCell
		for _, cell := range b.Custom {
			cell.Names = append([]string(nil), cell.Names...)
			cells = append(cells, cell)
		}
		b.Custom = cells
		out.books = append(out.books, b)
	}
	for k, v := range c.tagNames {
		out.tagNames[k] = v
	}
	for k, v := range c.authorSorts {
		out.authorSorts[k] = v
	}
	for k, v := range c.seriesSorts {
		out.seriesSorts[k] = v
	}
	return out
}
