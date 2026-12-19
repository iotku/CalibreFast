package main

// Packing a freshly read catalog into fewer, fuller allocations.
//
// Read from metadata.db or the snapshot (gob), every string and small slice
// of every book is an allocation of its own: about 1.7 million at 100k
// books, each rounded up to Go's next size class (a 36-byte uuid takes 48)
// and each another object for the garbage collector to visit. compact
// copies them into shared blocks instead, and keeps one copy of the values
// many books share (author lists, dates, formats). A field is still a plain
// string or slice, read as before: nothing is looked up.
//
// Blocks are packBlock bytes, not one for the whole catalog: a string kept
// past the catalog's life (in a cache built from it) keeps only its block
// alive, not every book's text.

import (
	"slices"
	"strings"
)

// packBlock: the size of one block of packed strings.
const packBlock = 64 << 10

// stringPacker copies strings into shared blocks. Each block is a
// strings.Builder grown once and only appended to, so a substring of its
// String() stays valid however much is written after it.
type stringPacker struct {
	b     strings.Builder
	dedup map[string]string // for fields whose values repeat
}

// pack returns a copy of s in the current block.
func (p *stringPacker) pack(s string) string {
	n := len(s)
	if n == 0 {
		return ""
	}
	if n > packBlock/16 {
		return s // a rare long one: as it is
	}
	if p.b.Cap()-p.b.Len() < n {
		p.b = strings.Builder{}
		p.b.Grow(packBlock)
	}
	off := p.b.Len()
	p.b.WriteString(s)
	return p.b.String()[off : off+n]
}

// shared returns the one copy of a value many books may share.
func (p *stringPacker) shared(s string) string {
	if s == "" {
		return ""
	}
	if v, ok := p.dedup[s]; ok {
		return v
	}
	v := p.pack(s)
	p.dedup[v] = v
	return v
}

// packedSlices hands out pieces of one backing array. Each piece's capacity
// is its length, so an append to one book's slice copies rather than writing
// over the next book's.
type packedSlices[T any] struct{ buf []T }

func newPackedSlices[T any](total int) packedSlices[T] {
	return packedSlices[T]{buf: make([]T, 0, total)}
}

func (p *packedSlices[T]) put(s []T) []T {
	if len(s) == 0 {
		return nil
	}
	start := len(p.buf)
	p.buf = append(p.buf, s...)
	return p.buf[start:len(p.buf):len(p.buf)]
}

// compact packs c's books and names (above). Call it on a catalog nobody
// else holds yet, before byUUID is filled: its keys are the books' uuids.
func (c *catalog) compact() {
	if cap(c.books)-len(c.books) > len(c.books)/32 {
		c.books = slices.Clone(c.books) // gob and append leave spare room
	}
	var ids, strs int
	for i := range c.books {
		b := &c.books[i]
		ids += len(b.TagIDs) + len(b.AuthorIDs) + len(b.LangIDs)
		strs += len(b.Formats) + len(b.ISBNs) + len(b.Identifiers)
	}
	idBuf := newPackedSlices[int32](ids)
	strBuf := newPackedSlices[string](strs)
	p := &stringPacker{dedup: make(map[string]string, len(c.books)/2)}
	var tmp []string
	packAll := func(in []string, share bool) []string {
		tmp = tmp[:0]
		for _, s := range in {
			if share {
				tmp = append(tmp, p.shared(s))
			} else {
				tmp = append(tmp, p.pack(s))
			}
		}
		return strBuf.put(tmp)
	}
	for i := range c.books {
		b := &c.books[i]
		title := p.pack(b.Title)
		if b.Sort == b.Title { // most titles sort as they are
			b.Sort = title
		} else {
			b.Sort = p.pack(b.Sort)
		}
		b.Title = title
		b.Authors = p.shared(b.Authors)
		b.PubDate = p.shared(b.PubDate)
		b.Path = p.pack(b.Path)
		b.UUID = p.pack(b.UUID)
		b.LastModified = p.pack(b.LastModified)
		b.Timestamp = p.pack(b.Timestamp)
		b.Why = p.shared(b.Why)
		b.TagIDs = idBuf.put(b.TagIDs)
		b.AuthorIDs = idBuf.put(b.AuthorIDs)
		b.LangIDs = idBuf.put(b.LangIDs)
		b.Formats = packAll(b.Formats, true)
		b.ISBNs = packAll(b.ISBNs, false)
		b.Identifiers = packAll(b.Identifiers, false)
		for j := range b.Custom {
			cell := &b.Custom[j]
			for k, n := range cell.Names {
				cell.Names[k] = p.shared(n)
			}
			cell.Date = p.shared(cell.Date)
		}
	}
	// Names are each their own; a sort is often its name.
	for _, m := range []map[int32]string{c.tagNames, c.authorNames, c.seriesNames, c.publisherNames, c.langCodes} {
		for id, s := range m {
			m[id] = p.pack(s)
		}
	}
	for _, pair := range [][2]map[int32]string{{c.authorSorts, c.authorNames}, {c.seriesSorts, c.seriesNames}, {c.publisherSorts, c.publisherNames}} {
		sorts, names := pair[0], pair[1]
		for id, s := range sorts {
			if n, ok := names[id]; ok && n == s {
				sorts[id] = n
			} else {
				sorts[id] = p.pack(s)
			}
		}
	}
}
