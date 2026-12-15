package mobi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

var (
	// ErrNotMobi: the data isn't a MOBI-family book (no BOOKMOBI PDB header).
	ErrNotMobi = errors.New("mobi: not a MOBI/AZW3 book")
	// ErrDRM: the book is encrypted.
	ErrDRM = errors.New("mobi: book is DRM-protected")
	// ErrTooLarge: some part of the book is larger than the Limits allow.
	ErrTooLarge = errors.New("mobi: book exceeds size limits")
)

// errCorrupt wraps a description of malformed data.
func errCorrupt(format string, a ...any) error {
	return fmt.Errorf("mobi: corrupt book: "+format, a...)
}

// noIndex is the "absent" value for record indexes in MOBI headers.
const noIndex = 0xFFFFFFFF

func be16(b []byte, off int) uint16 {
	if off < 0 || off+2 > len(b) {
		return 0
	}
	return binary.BigEndian.Uint16(b[off:])
}

func be32(b []byte, off int) uint32 {
	if off < 0 || off+4 > len(b) {
		return 0
	}
	return binary.BigEndian.Uint32(b[off:])
}

// pdb is a Palm database: a header and a list of records. Records are read
// from r as they are asked for, so a book's images are never all in memory
// at once.
type pdb struct {
	r         io.ReaderAt
	size      int64
	offsets   []int64 // start of each record; record i ends where i+1 starts
	typ       string
	maxRecord int64 // record refuses records larger than this
}

func parsePDB(r io.ReaderAt, size int64, maxRecord int64) (*pdb, error) {
	if size < 78 {
		return nil, ErrNotMobi
	}
	var hdr [78]byte
	if n, err := r.ReadAt(hdr[:], 0); n < len(hdr) {
		return nil, err
	}
	typ := string(hdr[60:68])
	if typ != "BOOKMOBI" {
		return nil, ErrNotMobi
	}
	n := int(be16(hdr[:], 76))
	if n == 0 || int64(78+8*n) > size {
		return nil, errCorrupt("record list")
	}
	table := make([]byte, 8*n)
	if n, err := r.ReadAt(table, 78); n < len(table) {
		return nil, err
	}
	p := &pdb{r: r, size: size, offsets: make([]int64, n), typ: typ, maxRecord: maxRecord}
	for i := range n {
		p.offsets[i] = int64(be32(table, 8*i))
	}
	return p, nil
}

func (p *pdb) count() int { return len(p.offsets) }

// bounds returns where record i starts and ends, ok false when i is out of
// range or its bounds are bad (offsets past the end of the file or going
// backwards).
func (p *pdb) bounds(i int) (start, end int64, ok bool) {
	if i < 0 || i >= len(p.offsets) {
		return 0, 0, false
	}
	start, end = p.offsets[i], p.size
	if i+1 < len(p.offsets) {
		end = p.offsets[i+1]
	}
	if start < 0 || start > end || end > p.size {
		return 0, 0, false
	}
	return start, end, true
}

// recordLen is the length of record i, -1 when its bounds are bad.
func (p *pdb) recordLen(i int) int64 {
	start, end, ok := p.bounds(i)
	if !ok {
		return -1
	}
	return end - start
}

// record returns record i, or nil when i is out of range, its bounds are
// bad, it is larger than maxRecord or it can't be read.
func (p *pdb) record(i int) []byte {
	start, end, ok := p.bounds(i)
	if !ok || end-start > p.maxRecord {
		return nil
	}
	buf := make([]byte, end-start)
	if n, _ := p.r.ReadAt(buf, start); n < len(buf) {
		return nil
	}
	return buf
}

// recordPrefix returns up to n bytes from the start of record i, nil as
// record does.
func (p *pdb) recordPrefix(i, n int) []byte {
	start, end, ok := p.bounds(i)
	if !ok {
		return nil
	}
	buf := make([]byte, min(int64(n), end-start))
	if n, _ := p.r.ReadAt(buf, start); n < len(buf) {
		return nil
	}
	return buf
}

// recordAt is record(i) for a header's uint32 index, nil for noIndex.
func (p *pdb) recordAt(i uint32) []byte {
	if i == noIndex || i > 1<<16 {
		return nil
	}
	return p.record(int(i))
}
