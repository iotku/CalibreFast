// Package pdfmeta reads a PDF's page count and document Info dictionary by
// seeking directly to the cross-reference table/stream, catalog, page-tree
// root, and Info dictionary.
//
// Unlike full PDF processors (such as pdfcpu's ReadContext, which eagerly
// loads every stream object into memory), pdfmeta never reads page content
// streams, fonts, or embedded images. Its memory usage stays small and
// bounded even on multi-gigabyte PDFs.
package pdfmeta

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Info holds the lightweight metadata extracted from a PDF.
type Info struct {
	PageCount    int
	Title        string
	Author       string
	Subject      string
	Keywords     []string
	CreationDate string
}

var (
	ErrNotPDF       = errors.New("not a PDF file")
	ErrNoXRef       = errors.New("startxref not found")
	ErrInvalidXRef  = errors.New("invalid cross-reference table")
	ErrLimitReached = errors.New("PDF structure exceeds safety limits")
)

const (
	maxHeaderScan       = 1024
	maxTailScan         = 64 << 10 // 64 KiB for %%EOF / startxref scan
	maxPrevDepth        = 32
	maxRefDepth         = 8
	maxDictDepth        = 32
	maxObjectReadBytes  = 1 << 20  // 1 MiB for a single non-stream object / dict
	maxXRefTableBytes   = 32 << 20 // 32 MiB cap for classic xref text section
	maxXRefTableEntries = 1_000_000
	maxXRefStreamBytes  = 16 << 20 // 16 MiB cap for decompressed xref stream
	maxObjStmBytes      = 8 << 20  // 8 MiB cap for a single decompressed /ObjStm
	maxCachedObjStms    = 4
)

// PageCount returns the number of pages in a PDF without loading stream bodies.
func PageCount(r io.ReaderAt, size int64) (int, error) {
	info, err := Inspect(r, size)
	if err != nil {
		return 0, err
	}
	if info.PageCount <= 0 {
		return 0, errors.New("page count not found")
	}
	return info.PageCount, nil
}

// InspectReadSeeker is a convenience wrapper around Inspect for an io.ReadSeeker.
// If rs also implements io.ReaderAt, it is used directly without extra seeking.
func InspectReadSeeker(rs io.ReadSeeker) (Info, error) {
	size, err := rs.Seek(0, io.SeekEnd)
	if err != nil {
		return Info{}, err
	}
	if ra, ok := rs.(io.ReaderAt); ok {
		return Inspect(ra, size)
	}
	return Inspect(&readSeekerAt{rs: rs}, size)
}

type readSeekerAt struct {
	rs io.ReadSeeker
}

func (a *readSeekerAt) ReadAt(p []byte, off int64) (int, error) {
	if _, err := a.rs.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	return io.ReadFull(a.rs, p)
}

// Inspect reads the PDF's page count and Info dictionary from r (of length size).
func Inspect(r io.ReaderAt, size int64) (Info, error) {
	if r == nil || size < 8 {
		return Info{}, ErrNotPDF
	}

	// Verify %PDF- header within the first 1024 bytes.
	hdrLen := min(size, int64(maxHeaderScan))
	hdr := make([]byte, hdrLen)
	if _, err := readAtFull(r, hdr, 0); err != nil {
		return Info{}, err
	}
	pdfOffset := bytes.Index(hdr, []byte("%PDF-"))
	if pdfOffset < 0 {
		return Info{}, ErrNotPDF
	}

	p := &reader{
		r:          r,
		size:       size,
		pdfOffset:  int64(pdfOffset),
		objStmData: make(map[int]*parsedObjStm),
	}

	startXRef, err := p.findStartXRef()
	if err != nil {
		return Info{}, err
	}

	if err := p.loadXRefChain(startXRef); err != nil {
		return Info{}, err
	}

	var info Info

	// Read page count: /Root -> /Pages -> /Count
	if rootVal, ok := p.trailer["Root"]; ok {
		if rootDict, err := p.resolveDict(rootVal, 0); err == nil {
			if pagesVal, ok := rootDict["Pages"]; ok {
				if pagesDict, err := p.resolveDict(pagesVal, 0); err == nil {
					if countVal, ok := pagesDict["Count"]; ok {
						if n, ok := p.resolveInt(countVal, 0); ok && n > 0 {
							info.PageCount = n
						}
					}
				}
			}
		}
	}

	// Read /Info dictionary (skip strings if /Encrypt is present, since PDF
	// encryption encrypts all string literals and we don't decrypt them here).
	_, encrypted := p.trailer["Encrypt"]
	if !encrypted {
		if infoVal, ok := p.trailer["Info"]; ok {
			if infoDict, err := p.resolveDict(infoVal, 0); err == nil {
				info.Title = p.resolveString(infoDict["Title"], 0)
				info.Author = p.resolveString(infoDict["Author"], 0)
				info.Subject = p.resolveString(infoDict["Subject"], 0)
				info.CreationDate = p.resolveString(infoDict["CreationDate"], 0)
				if kw := p.resolveString(infoDict["Keywords"], 0); kw != "" {
					info.Keywords = splitKeywords(kw)
				}
			}
		}
	}

	return info, nil
}

func splitKeywords(s string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';'
	}) {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Cross-reference table & stream loading
// ---------------------------------------------------------------------------

type xrefEntry struct {
	kind   byte  // 1 = uncompressed at offset, 2 = compressed in objStm (offset=objStmNum, gen=index)
	offset int64 // byte offset (kind 1) or object stream number (kind 2)
	gen    int   // generation (kind 1) or index within object stream (kind 2)
}

type xrefStreamSection struct {
	data      []byte
	w         [3]int
	index     [][2]int // (firstObj, count) pairs
	pdfOffset int64
}

func (s *xrefStreamSection) lookup(objNum int) (xrefEntry, bool) {
	stride := s.w[0] + s.w[1] + s.w[2]
	if stride <= 0 {
		return xrefEntry{}, false
	}
	row := 0
	for _, pair := range s.index {
		start, count := pair[0], pair[1]
		if objNum >= start && objNum < start+count {
			r := row + (objNum - start)
			pos := r * stride
			if pos < 0 || pos+stride > len(s.data) {
				return xrefEntry{}, false
			}
			f1 := uint64(1) // PDF spec: default type is 1 when w[0] == 0
			if s.w[0] > 0 {
				f1 = readBigEndianUint(s.data[pos : pos+s.w[0]])
			}
			f2 := readBigEndianUint(s.data[pos+s.w[0] : pos+s.w[0]+s.w[1]])
			f3 := readBigEndianUint(s.data[pos+s.w[0]+s.w[1] : pos+stride])
			switch f1 {
			case 0:
				return xrefEntry{}, true // free entry; shadows older sections
			case 1:
				return xrefEntry{kind: 1, offset: int64(f2) + s.pdfOffset, gen: int(f3)}, true
			case 2:
				return xrefEntry{kind: 2, offset: int64(f2), gen: int(f3)}, true
			default:
				return xrefEntry{}, false
			}
		}
		row += count
	}
	return xrefEntry{}, false
}

type xrefSection struct {
	table  map[int]xrefEntry  // non-nil for classic xref table
	stream *xrefStreamSection // non-nil for PDF 1.5+ xref stream
}

func (s *xrefSection) lookup(objNum int) (xrefEntry, bool) {
	if s.stream != nil {
		return s.stream.lookup(objNum)
	}
	e, ok := s.table[objNum]
	return e, ok
}

type parsedObjStm struct {
	first   int
	offsets map[int]int // objNum -> byte offset relative to data[first:]
	data    []byte
}

type reader struct {
	r          io.ReaderAt
	size       int64
	pdfOffset  int64
	sections   []xrefSection // newest first
	trailer    pdfDict
	objStmData map[int]*parsedObjStm
}

func (p *reader) findStartXRef() (int64, error) {
	tailLen := min(p.size, int64(maxTailScan))
	tail := make([]byte, tailLen)
	if _, err := readAtFull(p.r, tail, p.size-tailLen); err != nil {
		return 0, err
	}
	// Search backwards for the last "startxref".
	idx := bytes.LastIndex(tail, []byte("startxref"))
	if idx < 0 {
		return 0, ErrNoXRef
	}
	rest := tail[idx+len("startxref"):]
	// Skip whitespace/comments, then read integer offset.
	sc := newScanner(rest)
	tok, ok := sc.nextToken()
	if !ok {
		return 0, ErrNoXRef
	}
	off, err := strconv.ParseInt(tok, 10, 64)
	if err != nil || off < 0 || off+p.pdfOffset >= p.size {
		return 0, ErrNoXRef
	}
	return off + p.pdfOffset, nil
}

func (p *reader) loadXRefChain(startOffset int64) error {
	visited := make(map[int64]bool)
	offset := startOffset
	for depth := 0; depth < maxPrevDepth; depth++ {
		if offset < 0 || offset >= p.size || visited[offset] {
			break
		}
		visited[offset] = true

		trailer, err := p.loadXRefAt(offset)
		if err != nil {
			if depth == 0 {
				return err
			}
			break // tolerate broken /Prev if we already have the latest xref
		}
		if p.trailer == nil {
			p.trailer = trailer
		} else {
			// Fill in missing trailer keys from older trailers (e.g. /Root, /Info, /Encrypt).
			for k, v := range trailer {
				if _, exists := p.trailer[k]; !exists {
					p.trailer[k] = v
				}
			}
		}

		// Hybrid-reference PDF: classic trailer may point to an /XRefStm stream.
		if stmOff, ok := asInt64(trailer["XRefStm"]); ok && stmOff > 0 {
			adj := stmOff + p.pdfOffset
			if !visited[adj] && adj < p.size {
				visited[adj] = true
				_, _ = p.loadXRefAt(adj)
			}
		}

		prevOff, ok := asInt64(trailer["Prev"])
		if !ok || prevOff <= 0 {
			break
		}
		offset = prevOff + p.pdfOffset
	}
	if p.trailer == nil {
		return ErrInvalidXRef
	}
	return nil
}

func (p *reader) loadXRefAt(offset int64) (pdfDict, error) {
	// Peek first 64 bytes to distinguish classic "xref" table vs xref stream object.
	peekLen := min(p.size-offset, int64(64))
	if peekLen <= 0 {
		return nil, ErrInvalidXRef
	}
	peek := make([]byte, peekLen)
	if _, err := readAtFull(p.r, peek, offset); err != nil {
		return nil, err
	}
	trimmed := bytes.TrimLeft(peek, " \t\r\n\x00\f")
	if bytes.HasPrefix(trimmed, []byte("xref")) && (len(trimmed) == 4 || isWhitespace(trimmed[4])) {
		return p.loadClassicXRef(offset)
	}
	return p.loadXRefStream(offset)
}

func (p *reader) loadClassicXRef(offset int64) (pdfDict, error) {
	// Read chunks starting at offset until we find "trailer" and its dictionary.
	// Classic xref tables are typically a few KB to a few MB.
	const chunkSize = 64 << 10
	var buf []byte
	pos := offset
	trailerIdx := -1
	for len(buf) < maxXRefTableBytes && pos < p.size {
		want := min(int64(chunkSize), p.size-pos)
		want = min(want, int64(maxXRefTableBytes-len(buf)))
		chunk := make([]byte, want)
		if _, err := readAtFull(p.r, chunk, pos); err != nil {
			return nil, err
		}
		searchFrom := max(0, len(buf)-16)
		buf = append(buf, chunk...)
		pos += want
		if idx := findKeyword(buf[searchFrom:], "trailer"); idx >= 0 {
			trailerIdx = searchFrom + idx
			// Ensure we have enough bytes after "trailer" to read the trailer dict.
			if len(buf)-trailerIdx < 4096 && pos < p.size {
				extra := min(int64(8192), p.size-pos)
				more := make([]byte, extra)
				if _, err := readAtFull(p.r, more, pos); err == nil {
					buf = append(buf, more...)
					pos += extra
				}
			}
			break
		}
	}
	if trailerIdx < 0 {
		return nil, ErrInvalidXRef
	}

	// Parse trailer dictionary.
	sc := newScanner(buf[trailerIdx+len("trailer"):])
	trailerObj, err := sc.parseValue(0)
	if err != nil {
		return nil, fmt.Errorf("%w: trailer: %v", ErrInvalidXRef, err)
	}
	trailer, ok := trailerObj.(pdfDict)
	if !ok {
		return nil, ErrInvalidXRef
	}

	// Parse xref subsections before "trailer".
	table := make(map[int]xrefEntry)
	xsc := newScanner(buf[:trailerIdx])
	kw, ok := xsc.nextToken()
	if !ok || kw != "xref" {
		return nil, ErrInvalidXRef
	}
	entries := 0
	for {
		tok1, ok := xsc.nextToken()
		if !ok {
			break
		}
		startObj, err1 := strconv.Atoi(tok1)
		tok2, ok := xsc.nextToken()
		if !ok {
			break
		}
		count, err2 := strconv.Atoi(tok2)
		if err1 != nil || err2 != nil || startObj < 0 || count < 0 {
			return nil, ErrInvalidXRef
		}
		if entries+count > maxXRefTableEntries {
			return nil, ErrLimitReached
		}
		for i := 0; i < count; i++ {
			offTok, ok1 := xsc.nextToken()
			genTok, ok2 := xsc.nextToken()
			flagTok, ok3 := xsc.nextToken()
			if !ok1 || !ok2 || !ok3 {
				return nil, ErrInvalidXRef
			}
			objNum := startObj + i
			if flagTok == "n" {
				off, err := strconv.ParseInt(offTok, 10, 64)
				gen, errG := strconv.Atoi(genTok)
				if err == nil && errG == nil && off >= 0 {
					table[objNum] = xrefEntry{kind: 1, offset: off + p.pdfOffset, gen: gen}
				}
			} else if flagTok == "f" {
				table[objNum] = xrefEntry{kind: 0}
			}
		}
		entries += count
	}

	p.sections = append(p.sections, xrefSection{table: table})
	return trailer, nil
}

func (p *reader) loadXRefStream(offset int64) (pdfDict, error) {
	dict, rawStream, err := p.readStreamAt(offset, maxXRefStreamBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidXRef, err)
	}
	if name, _ := dict["Type"].(pdfName); name != "XRef" {
		return nil, ErrInvalidXRef
	}

	// Parse /W [w1 w2 w3]
	wArr, ok := dict["W"].(pdfArray)
	if !ok || len(wArr) != 3 {
		return nil, ErrInvalidXRef
	}
	var w [3]int
	for i := 0; i < 3; i++ {
		v, ok := asInt64(wArr[i])
		if !ok || v < 0 || v > 8 {
			return nil, ErrInvalidXRef
		}
		w[i] = int(v)
	}
	if w[0]+w[1]+w[2] == 0 {
		return nil, ErrInvalidXRef
	}

	// Parse /Index [first count ...]; default is [0 Size]
	var index [][2]int
	if idxArr, ok := dict["Index"].(pdfArray); ok && len(idxArr) >= 2 && len(idxArr)%2 == 0 {
		for i := 0; i < len(idxArr); i += 2 {
			a, okA := asInt64(idxArr[i])
			b, okB := asInt64(idxArr[i+1])
			if !okA || !okB || a < 0 || b < 0 || a > math.MaxInt32 || b > math.MaxInt32 {
				return nil, ErrInvalidXRef
			}
			index = append(index, [2]int{int(a), int(b)})
		}
	} else if sz, ok := asInt64(dict["Size"]); ok && sz > 0 && sz <= math.MaxInt32 {
		index = [][2]int{{0, int(sz)}}
	} else {
		return nil, ErrInvalidXRef
	}

	decoded, err := decodeStreamData(rawStream, dict, maxXRefStreamBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: decode xref stream: %v", ErrInvalidXRef, err)
	}

	p.sections = append(p.sections, xrefSection{
		stream: &xrefStreamSection{
			data:      decoded,
			w:         w,
			index:     index,
			pdfOffset: p.pdfOffset,
		},
	})
	return dict, nil
}

func (p *reader) lookup(objNum int) (xrefEntry, bool) {
	for i := range p.sections {
		if e, ok := p.sections[i].lookup(objNum); ok {
			if e.kind == 0 {
				return xrefEntry{}, false
			}
			return e, true
		}
	}
	return xrefEntry{}, false
}

// ---------------------------------------------------------------------------
// Indirect object & object stream resolution
// ---------------------------------------------------------------------------

func (p *reader) resolve(val any, depth int) (any, error) {
	for {
		ref, ok := val.(pdfRef)
		if !ok {
			return val, nil
		}
		if depth >= maxRefDepth {
			return nil, ErrLimitReached
		}
		depth++
		obj, err := p.readObject(ref.obj)
		if err != nil {
			return nil, err
		}
		val = obj
	}
}

func (p *reader) resolveDict(val any, depth int) (pdfDict, error) {
	v, err := p.resolve(val, depth)
	if err != nil {
		return nil, err
	}
	d, ok := v.(pdfDict)
	if !ok {
		return nil, errors.New("not a dictionary")
	}
	return d, nil
}

func (p *reader) resolveInt(val any, depth int) (int, bool) {
	v, err := p.resolve(val, depth)
	if err != nil {
		return 0, false
	}
	n, ok := asInt64(v)
	if !ok || n < math.MinInt32 || n > math.MaxInt32 {
		return 0, false
	}
	return int(n), true
}

func (p *reader) resolveString(val any, depth int) string {
	if val == nil {
		return ""
	}
	v, err := p.resolve(val, depth)
	if err != nil {
		return ""
	}
	s, ok := v.(pdfString)
	if !ok {
		return ""
	}
	return decodePDFString(s.raw)
}

func (p *reader) readObject(objNum int) (any, error) {
	entry, ok := p.lookup(objNum)
	if !ok {
		return nil, fmt.Errorf("object %d not found in xref", objNum)
	}
	switch entry.kind {
	case 1:
		return p.readUncompressedObject(entry.offset)
	case 2:
		return p.readCompressedObject(int(entry.offset), objNum)
	default:
		return nil, fmt.Errorf("object %d is free", objNum)
	}
}

func (p *reader) readUncompressedObject(offset int64) (any, error) {
	if offset < 0 || offset >= p.size {
		return nil, errors.New("object offset out of range")
	}
	// Read a small initial window first (most dictionaries are < 4 KiB).
	// Grow up to maxObjectReadBytes only if needed.
	for win := int64(4096); win <= maxObjectReadBytes; win *= 4 {
		n := min(win, p.size-offset)
		buf := make([]byte, n)
		if _, err := readAtFull(p.r, buf, offset); err != nil {
			return nil, err
		}
		sc := newScanner(buf)
		// Skip "N G obj"
		if _, ok := sc.nextToken(); !ok {
			return nil, errors.New("missing obj number")
		}
		if _, ok := sc.nextToken(); !ok {
			return nil, errors.New("missing obj generation")
		}
		kw, ok := sc.nextToken()
		if !ok || kw != "obj" {
			return nil, errors.New("missing obj keyword")
		}
		val, err := sc.parseValue(0)
		if err == nil {
			return val, nil
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) || n == p.size-offset {
			return nil, err
		}
	}
	return nil, ErrLimitReached
}

func (p *reader) readCompressedObject(objStmNum, targetObjNum int) (any, error) {
	stm, ok := p.objStmData[objStmNum]
	if !ok {
		if len(p.objStmData) >= maxCachedObjStms {
			clear(p.objStmData)
		}
		entry, ok := p.lookup(objStmNum)
		if !ok || entry.kind != 1 {
			return nil, fmt.Errorf("object stream %d not found", objStmNum)
		}
		dict, raw, err := p.readStreamAt(entry.offset, maxObjStmBytes)
		if err != nil {
			return nil, err
		}
		nVal, okN := asInt64(dict["N"])
		firstVal, okF := asInt64(dict["First"])
		if !okN || !okF || nVal < 0 || firstVal < 0 || nVal > 100_000 || firstVal > maxObjStmBytes {
			return nil, errors.New("invalid /ObjStm header")
		}
		decoded, err := decodeStreamData(raw, dict, maxObjStmBytes)
		if err != nil {
			return nil, err
		}
		first := int(firstVal)
		if first > len(decoded) {
			return nil, errors.New("invalid /ObjStm /First offset")
		}
		offsets := make(map[int]int, int(nVal))
		sc := newScanner(decoded[:first])
		for i := 0; i < int(nVal); i++ {
			numTok, ok1 := sc.nextToken()
			offTok, ok2 := sc.nextToken()
			if !ok1 || !ok2 {
				break
			}
			num, err1 := strconv.Atoi(numTok)
			off, err2 := strconv.Atoi(offTok)
			if err1 == nil && err2 == nil && off >= 0 {
				offsets[num] = off
			}
		}
		stm = &parsedObjStm{first: first, offsets: offsets, data: decoded}
		p.objStmData[objStmNum] = stm
	}

	relOff, ok := stm.offsets[targetObjNum]
	if !ok || stm.first+relOff >= len(stm.data) {
		return nil, fmt.Errorf("object %d not in /ObjStm %d", targetObjNum, objStmNum)
	}
	sc := newScanner(stm.data[stm.first+relOff:])
	return sc.parseValue(0)
}

// readStreamAt reads an indirect stream object's dictionary and raw encoded
// stream bytes (capped at maxBytes). Only ever called for /XRef and /ObjStm.
func (p *reader) readStreamAt(offset, maxBytes int64) (pdfDict, []byte, error) {
	if offset < 0 || offset >= p.size {
		return nil, nil, errors.New("stream offset out of range")
	}
	hdrSize := min(int64(16384), p.size-offset)
	hdr := make([]byte, hdrSize)
	if _, err := readAtFull(p.r, hdr, offset); err != nil {
		return nil, nil, err
	}
	sc := newScanner(hdr)
	if _, ok := sc.nextToken(); !ok {
		return nil, nil, errors.New("missing stream obj number")
	}
	if _, ok := sc.nextToken(); !ok {
		return nil, nil, errors.New("missing stream obj gen")
	}
	kw, ok := sc.nextToken()
	if !ok || kw != "obj" {
		return nil, nil, errors.New("missing stream obj keyword")
	}
	val, err := sc.parseValue(0)
	if err != nil {
		return nil, nil, err
	}
	dict, ok := val.(pdfDict)
	if !ok {
		return nil, nil, errors.New("stream object is not a dict")
	}
	kw, ok = sc.nextToken()
	if !ok || kw != "stream" {
		return nil, nil, errors.New("missing stream keyword")
	}
	// PDF spec: "stream" is followed by \r\n or \n (single EOL).
	streamStart := sc.pos
	if streamStart < len(hdr) && hdr[streamStart] == '\r' {
		streamStart++
	}
	if streamStart < len(hdr) && hdr[streamStart] == '\n' {
		streamStart++
	}

	length, ok := p.resolveInt64(dict["Length"], 0)
	if !ok || length < 0 {
		return nil, nil, errors.New("missing or invalid stream /Length")
	}
	if length > maxBytes {
		return nil, nil, ErrLimitReached
	}
	absStart := offset + int64(streamStart)
	if absStart+length > p.size {
		return nil, nil, errors.New("stream exceeds file size")
	}
	raw := make([]byte, length)
	if _, err := readAtFull(p.r, raw, absStart); err != nil {
		return nil, nil, err
	}
	return dict, raw, nil
}

func (p *reader) resolveInt64(val any, depth int) (int64, bool) {
	v, err := p.resolve(val, depth)
	if err != nil {
		return 0, false
	}
	return asInt64(v)
}

// ---------------------------------------------------------------------------
// Stream decoding (/FlateDecode + PNG/TIFF predictors)
// ---------------------------------------------------------------------------

func decodeStreamData(raw []byte, dict pdfDict, maxOut int64) ([]byte, error) {
	var filters []string
	switch f := dict["Filter"].(type) {
	case pdfName:
		filters = []string{string(f)}
	case pdfArray:
		for _, item := range f {
			if n, ok := item.(pdfName); ok {
				filters = append(filters, string(n))
			}
		}
	}

	data := raw
	for _, f := range filters {
		switch f {
		case "FlateDecode", "Fl":
			zr, err := zlib.NewReader(bytes.NewReader(data))
			if err != nil {
				return nil, err
			}
			out, err := io.ReadAll(io.LimitReader(zr, maxOut+1))
			_ = zr.Close()
			if err != nil {
				return nil, err
			}
			if int64(len(out)) > maxOut {
				return nil, ErrLimitReached
			}
			data = out
		default:
			return nil, fmt.Errorf("unsupported stream filter %q", f)
		}
	}

	// Apply /DecodeParms predictor if present.
	var parms pdfDict
	switch dp := dict["DecodeParms"].(type) {
	case pdfDict:
		parms = dp
	case pdfArray:
		if len(dp) > 0 {
			parms, _ = dp[0].(pdfDict)
		}
	}
	if parms != nil {
		pred, _ := asInt64(parms["Predictor"])
		if pred > 1 {
			if pred > 15 {
				return nil, fmt.Errorf("unsupported predictor %d", pred)
			}
			cols, _ := asInt64(parms["Columns"])
			if cols <= 0 {
				cols = 1
			}
			colors, _ := asInt64(parms["Colors"])
			if colors <= 0 {
				colors = 1
			}
			bpc, _ := asInt64(parms["BitsPerComponent"])
			if bpc <= 0 {
				bpc = 8
			}
			if bpc != 8 {
				return nil, fmt.Errorf("unsupported BitsPerComponent %d", bpc)
			}
			if cols > math.MaxInt32 || colors > math.MaxInt32 || cols > maxOut || colors > maxOut || cols > maxOut/colors {
				return nil, errors.New("invalid predictor row width")
			}
			var err error
			data, err = applyPredictor(data, int(pred), int(cols), int(colors), int(bpc))
			if err != nil {
				return nil, err
			}
		}
	}

	return data, nil
}

func applyPredictor(data []byte, predictor, columns, colors, bpc int) ([]byte, error) {
	if bpc != 8 {
		return nil, fmt.Errorf("unsupported BitsPerComponent %d", bpc)
	}
	bpp := colors // bytes per pixel (since bpc == 8)
	rowBytes := columns * bpp
	if rowBytes <= 0 {
		return nil, errors.New("invalid predictor row width")
	}
	if len(data) == 0 {
		return data, nil
	}
	if rowBytes > len(data) {
		return nil, errors.New("predictor row width exceeds data length")
	}

	if predictor == 2 {
		// TIFF Predictor 2: horizontal differencing.
		if len(data)%rowBytes != 0 {
			return nil, errors.New("TIFF predictor data length mismatch")
		}
		out := make([]byte, len(data))
		copy(out, data)
		for row := 0; row < len(out); row += rowBytes {
			for i := bpp; i < rowBytes; i++ {
				out[row+i] += out[row+i-bpp]
			}
		}
		return out, nil
	}

	if predictor >= 10 && predictor <= 15 {
		// PNG predictors: each row has a 1-byte filter-type prefix.
		inRow := rowBytes + 1
		if len(data)%inRow != 0 {
			return nil, errors.New("PNG predictor data length mismatch")
		}
		rows := len(data) / inRow
		out := make([]byte, rows*rowBytes)
		prev := make([]byte, rowBytes)
		for r := 0; r < rows; r++ {
			src := data[r*inRow : (r+1)*inRow]
			dst := out[r*rowBytes : (r+1)*rowBytes]
			filter := src[0]
			row := src[1:]
			switch filter {
			case 0: // None
				copy(dst, row)
			case 1: // Sub
				for i := 0; i < rowBytes; i++ {
					var left byte
					if i >= bpp {
						left = dst[i-bpp]
					}
					dst[i] = row[i] + left
				}
			case 2: // Up
				for i := 0; i < rowBytes; i++ {
					dst[i] = row[i] + prev[i]
				}
			case 3: // Average
				for i := 0; i < rowBytes; i++ {
					var left int
					if i >= bpp {
						left = int(dst[i-bpp])
					}
					dst[i] = row[i] + byte((left+int(prev[i]))/2)
				}
			case 4: // Paeth
				for i := 0; i < rowBytes; i++ {
					var a, c byte
					if i >= bpp {
						a = dst[i-bpp]
						c = prev[i-bpp]
					}
					dst[i] = row[i] + paethPredictor(a, prev[i], c)
				}
			default:
				return nil, fmt.Errorf("unknown PNG predictor filter %d", filter)
			}
			copy(prev, dst)
		}
		return out, nil
	}

	return nil, fmt.Errorf("unsupported predictor %d", predictor)
}

func paethPredictor(a, b, c byte) byte {
	ia, ib, ic := int(a), int(b), int(c)
	p := ia + ib - ic
	pa := absInt(p - ia)
	pb := absInt(p - ib)
	pc := absInt(p - ic)
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// ---------------------------------------------------------------------------
// Minimal PDF object scanner & parser
// ---------------------------------------------------------------------------

type (
	pdfName   string
	pdfString struct{ raw []byte }
	pdfRef    struct{ obj, gen int }
	pdfArray  []any
	pdfDict   map[string]any
)

type scanner struct {
	data []byte
	pos  int
}

func newScanner(data []byte) *scanner {
	return &scanner{data: data}
}

func (s *scanner) skipWS() {
	for s.pos < len(s.data) {
		c := s.data[s.pos]
		if isWhitespace(c) {
			s.pos++
			continue
		}
		if c == '%' {
			for s.pos < len(s.data) && s.data[s.pos] != '\n' && s.data[s.pos] != '\r' {
				s.pos++
			}
			continue
		}
		break
	}
}

func (s *scanner) nextToken() (string, bool) {
	s.skipWS()
	if s.pos >= len(s.data) {
		return "", false
	}
	start := s.pos
	for s.pos < len(s.data) && !isWhitespace(s.data[s.pos]) && !isDelimiter(s.data[s.pos]) {
		s.pos++
	}
	if s.pos == start {
		s.pos++
	}
	return string(s.data[start:s.pos]), true
}

func (s *scanner) parseValue(depth int) (any, error) {
	if depth > maxDictDepth {
		return nil, ErrLimitReached
	}
	s.skipWS()
	if s.pos >= len(s.data) {
		return nil, io.ErrUnexpectedEOF
	}

	c := s.data[s.pos]
	switch c {
	case '<':
		if s.pos+1 < len(s.data) && s.data[s.pos+1] == '<' {
			return s.parseDict(depth + 1)
		}
		return s.parseHexString()
	case '[':
		return s.parseArray(depth + 1)
	case '(':
		return s.parseLiteralString()
	case '/':
		return s.parseName()
	default:
		return s.parseAtom()
	}
}

func (s *scanner) parseDict(depth int) (pdfDict, error) {
	s.pos += 2 // skip "<<"
	d := make(pdfDict)
	for {
		s.skipWS()
		if s.pos >= len(s.data) {
			return nil, io.ErrUnexpectedEOF
		}
		if s.pos+1 < len(s.data) && s.data[s.pos] == '>' && s.data[s.pos+1] == '>' {
			s.pos += 2
			return d, nil
		}
		if s.data[s.pos] != '/' {
			return nil, errors.New("expected name key in dict")
		}
		key, err := s.parseName()
		if err != nil {
			return nil, err
		}
		val, err := s.parseValue(depth)
		if err != nil {
			return nil, err
		}
		d[string(key)] = val
	}
}

func (s *scanner) parseArray(depth int) (pdfArray, error) {
	s.pos++ // skip '['
	var arr pdfArray
	for {
		s.skipWS()
		if s.pos >= len(s.data) {
			return nil, io.ErrUnexpectedEOF
		}
		if s.data[s.pos] == ']' {
			s.pos++
			return arr, nil
		}
		val, err := s.parseValue(depth)
		if err != nil {
			return nil, err
		}
		arr = append(arr, val)
	}
}

func (s *scanner) parseName() (pdfName, error) {
	s.pos++ // skip '/'
	var out []byte
	for s.pos < len(s.data) {
		c := s.data[s.pos]
		if isWhitespace(c) || isDelimiter(c) {
			break
		}
		if c == '#' && s.pos+2 < len(s.data) {
			if hi, ok1 := hexVal(s.data[s.pos+1]); ok1 {
				if lo, ok2 := hexVal(s.data[s.pos+2]); ok2 {
					out = append(out, hi<<4|lo)
					s.pos += 3
					continue
				}
			}
		}
		out = append(out, c)
		s.pos++
	}
	return pdfName(out), nil
}

func (s *scanner) parseLiteralString() (pdfString, error) {
	s.pos++ // skip '('
	var out []byte
	parens := 1
	for s.pos < len(s.data) {
		c := s.data[s.pos]
		s.pos++
		switch c {
		case '(':
			parens++
			out = append(out, c)
		case ')':
			parens--
			if parens == 0 {
				return pdfString{raw: out}, nil
			}
			out = append(out, c)
		case '\\':
			if s.pos >= len(s.data) {
				return pdfString{}, io.ErrUnexpectedEOF
			}
			esc := s.data[s.pos]
			s.pos++
			switch esc {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case '(', ')', '\\':
				out = append(out, esc)
			case '\r':
				if s.pos < len(s.data) && s.data[s.pos] == '\n' {
					s.pos++
				}
			case '\n':
				// line continuation
			default:
				if esc >= '0' && esc <= '7' {
					val := int(esc - '0')
					for i := 0; i < 2 && s.pos < len(s.data); i++ {
						d := s.data[s.pos]
						if d < '0' || d > '7' {
							break
						}
						val = val*8 + int(d-'0')
						s.pos++
					}
					out = append(out, byte(val))
				} else {
					out = append(out, esc)
				}
			}
		default:
			out = append(out, c)
		}
	}
	return pdfString{}, io.ErrUnexpectedEOF
}

func (s *scanner) parseHexString() (pdfString, error) {
	s.pos++ // skip '<'
	var out []byte
	var hi byte
	hasHi := false
	for s.pos < len(s.data) {
		c := s.data[s.pos]
		s.pos++
		if c == '>' {
			if hasHi {
				out = append(out, hi<<4)
			}
			return pdfString{raw: out}, nil
		}
		if isWhitespace(c) {
			continue
		}
		v, ok := hexVal(c)
		if !ok {
			return pdfString{}, errors.New("invalid hex string")
		}
		if !hasHi {
			hi = v
			hasHi = true
		} else {
			out = append(out, hi<<4|v)
			hasHi = false
		}
	}
	return pdfString{}, io.ErrUnexpectedEOF
}

func (s *scanner) parseAtom() (any, error) {
	start := s.pos
	for s.pos < len(s.data) && !isWhitespace(s.data[s.pos]) && !isDelimiter(s.data[s.pos]) {
		s.pos++
	}
	tok := string(s.data[start:s.pos])
	if tok == "" {
		return nil, fmt.Errorf("unexpected delimiter %q", s.data[s.pos])
	}
	switch tok {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null":
		return nil, nil
	}
	if n, err := strconv.ParseInt(tok, 10, 64); err == nil {
		// Check for indirect reference: "N G R"
		if n >= 0 && n <= math.MaxInt32 {
			saved := s.pos
			if genTok, ok1 := s.nextToken(); ok1 {
				if gen, errG := strconv.Atoi(genTok); errG == nil && gen >= 0 {
					if rTok, ok2 := s.nextToken(); ok2 && rTok == "R" {
						return pdfRef{obj: int(n), gen: gen}, nil
					}
				}
			}
			s.pos = saved
		}
		return n, nil
	}
	if f, err := strconv.ParseFloat(tok, 64); err == nil {
		return f, nil
	}
	return tok, nil
}

// ---------------------------------------------------------------------------
// String & byte helpers
// ---------------------------------------------------------------------------

func decodePDFString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	// UTF-16BE BOM
	if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		return decodeUTF16(b[2:], binary.BigEndian)
	}
	// UTF-16LE BOM
	if len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE {
		return decodeUTF16(b[2:], binary.LittleEndian)
	}
	// UTF-8 BOM
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return strings.TrimSpace(string(b[3:]))
	}
	// If valid UTF-8 with non-ASCII bytes, preserve it directly (common in modern producers).
	if utf8.Valid(b) && hasHighByte(b) {
		return strings.TrimSpace(string(b))
	}
	// PDFDocEncoding
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		sb.WriteRune(pdfDocEncodingRune(c))
	}
	return strings.TrimSpace(sb.String())
}

func decodeUTF16(b []byte, order binary.ByteOrder) string {
	n := len(b) / 2
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		u16[i] = order.Uint16(b[i*2 : i*2+2])
	}
	return strings.TrimSpace(string(utf16.Decode(u16)))
}

func hasHighByte(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 {
			return true
		}
	}
	return false
}

// pdfDocEncoding80ToA0 maps bytes 0x80..0xA0 in PDFDocEncoding (PDF 32000-1 Annex D.2).
var pdfDocEncoding80ToA0 = [33]rune{
	0x2022, 0x2020, 0x2021, 0x2026, 0x2014, 0x2013, 0x0192, 0x2044, // 0x80..0x87
	0x2039, 0x203A, 0x2212, 0x2030, 0x201E, 0x201C, 0x201D, 0x2018, // 0x88..0x8F
	0x2019, 0x201A, 0x2122, 0xFB01, 0xFB02, 0x0141, 0x0152, 0x0160, // 0x90..0x97
	0x0178, 0x017D, 0x0131, 0x0142, 0x0153, 0x0161, 0x017E, 0xFFFD, // 0x98..0x9F
	0x20AC, // 0xA0 (€)
}

func pdfDocEncodingRune(c byte) rune {
	if c >= 0x80 && c <= 0xA0 {
		return pdfDocEncoding80ToA0[c-0x80]
	}
	return rune(c)
}

func readBigEndianUint(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = (v << 8) | uint64(c)
	}
	return v
}

func asInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	default:
		return 0, false
	}
}

func isWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == 0
}

func isDelimiter(c byte) bool {
	return c == '(' || c == ')' || c == '<' || c == '>' || c == '[' || c == ']' || c == '{' || c == '}' || c == '/' || c == '%'
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

func findKeyword(b []byte, kw string) int {
	kb := []byte(kw)
	start := 0
	for {
		idx := bytes.Index(b[start:], kb)
		if idx < 0 {
			return -1
		}
		abs := start + idx
		beforeOK := abs == 0 || isWhitespace(b[abs-1]) || isDelimiter(b[abs-1])
		after := abs + len(kb)
		afterOK := after == len(b) || isWhitespace(b[after]) || isDelimiter(b[after])
		if beforeOK && afterOK {
			return abs
		}
		start = abs + len(kb)
	}
}

func readAtFull(r io.ReaderAt, p []byte, off int64) (int, error) {
	n, err := r.ReadAt(p, off)
	if err == io.EOF && n == len(p) {
		return n, nil
	}
	return n, err
}
