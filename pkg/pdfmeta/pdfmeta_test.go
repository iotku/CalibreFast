package pdfmeta

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// buildClassicPDF builds a valid PDF with a classic xref table, n pages, and optional Info entries.
func buildClassicPDF(n int, infoDict string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := []int{0}
	addObj := func(body string) int {
		offsets = append(offsets, b.Len())
		num := len(offsets) - 1
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", num, body)
		return num
	}

	addObj("<< /Type /Catalog /Pages 2 0 R >>")
	var kids strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&kids, "%d 0 R ", 3+i)
	}
	addObj(fmt.Sprintf("<< /Type /Pages /Count %d /Kids [ %s] >>", n, kids.String()))
	for i := 0; i < n; i++ {
		addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>")
	}
	infoNum := 0
	if infoDict != "" {
		infoNum = addObj(infoDict)
	}

	xrefOff := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for _, off := range offsets[1:] {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	infoRef := ""
	if infoNum > 0 {
		infoRef = fmt.Sprintf(" /Info %d 0 R", infoNum)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R%s >>\nstartxref\n%d\n%%%%EOF\n",
		len(offsets), infoRef, xrefOff)
	return b.Bytes()
}

func TestInspectClassicPDF(t *testing.T) {
	// Title in UTF-16BE with BOM ("Café"), Author with escaped parens, Hex Subject, Keywords, CreationDate.
	infoDict := "<< /Title <FEFF00430061006600E9> /Author (Jane \\(J.\\) Doe) /Subject <48656C6C6F> /Keywords (go, pdf; streaming) /CreationDate (D:20260115120000Z) >>"
	pdf := buildClassicPDF(42, infoDict)

	info, err := Inspect(bytes.NewReader(pdf), int64(len(pdf)))
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if info.PageCount != 42 {
		t.Errorf("PageCount = %d, want 42", info.PageCount)
	}
	if info.Title != "Café" {
		t.Errorf("Title = %q, want %q", info.Title, "Café")
	}
	if info.Author != "Jane (J.) Doe" {
		t.Errorf("Author = %q, want %q", info.Author, "Jane (J.) Doe")
	}
	if info.Subject != "Hello" {
		t.Errorf("Subject = %q, want %q", info.Subject, "Hello")
	}
	if info.CreationDate != "D:20260115120000Z" {
		t.Errorf("CreationDate = %q, want %q", info.CreationDate, "D:20260115120000Z")
	}
	if want := []string{"go", "pdf", "streaming"}; !slices.Equal(info.Keywords, want) {
		t.Errorf("Keywords = %v, want %v", info.Keywords, want)
	}
}

func TestInspectXRefStreamAndObjStm(t *testing.T) {
	// Build a PDF 1.5 with /ObjStm (obj 1) holding /Catalog (obj 2), /Pages (obj 3), and /Info (obj 4),
	// and a FlateDecode + PNG Up predictor (/Predictor 12) /XRef stream (obj 5).
	var b bytes.Buffer
	b.WriteString("%PDF-1.5\n")

	// Build /ObjStm content: header "2 0 3 <off3> 4 <off4> " + objects
	obj2 := "<< /Type /Catalog /Pages 3 0 R >>"
	obj3 := "<< /Type /Pages /Count 123 /Kids [] >>"
	obj4 := "<< /Title (Streamed Book) /Author (Ada Lovelace) >>"
	off2 := 0
	off3 := len(obj2) + 1
	off4 := off3 + len(obj3) + 1
	header := fmt.Sprintf("2 %d 3 %d 4 %d ", off2, off3, off4)
	rawObjStm := header + obj2 + "\n" + obj3 + "\n" + obj4

	var compObjStm bytes.Buffer
	zw := zlib.NewWriter(&compObjStm)
	_, _ = zw.Write([]byte(rawObjStm))
	_ = zw.Close()

	obj1Off := b.Len()
	fmt.Fprintf(&b, "1 0 obj\n<< /Type /ObjStm /N 3 /First %d /Filter /FlateDecode /Length %d >>\nstream\n", len(header), compObjStm.Len())
	b.Write(compObjStm.Bytes())
	b.WriteString("\nendstream\nendobj\n")

	xrefOff := b.Len()
	// XRef entries for objects 0..5 with /W [1 4 1] (6 bytes per row):
	// 0: free
	// 1: type 1, offset obj1Off, gen 0
	// 2: type 2, objStm 1, idx 0
	// 3: type 2, objStm 1, idx 1
	// 4: type 2, objStm 1, idx 2
	// 5: type 1, offset xrefOff, gen 0
	rows := [][6]byte{
		{0, 0, 0, 0, 0, 255},
		makeXRefRow(1, uint32(obj1Off), 0),
		makeXRefRow(2, 1, 0),
		makeXRefRow(2, 1, 1),
		makeXRefRow(2, 1, 2),
		makeXRefRow(1, uint32(xrefOff), 0),
	}
	// Apply PNG Up filter (filter byte 2) to each row.
	var pngData bytes.Buffer
	var prev [6]byte
	for _, row := range rows {
		pngData.WriteByte(2) // PNG Up
		for i := 0; i < 6; i++ {
			pngData.WriteByte(row[i] - prev[i])
		}
		prev = row
	}
	var compXRef bytes.Buffer
	zw2 := zlib.NewWriter(&compXRef)
	_, _ = zw2.Write(pngData.Bytes())
	_ = zw2.Close()

	fmt.Fprintf(&b, "5 0 obj\n<< /Type /XRef /Size 6 /W [1 4 1] /Root 2 0 R /Info 4 0 R /Filter /FlateDecode /DecodeParms << /Predictor 12 /Columns 6 >> /Length %d >>\nstream\n", compXRef.Len())
	b.Write(compXRef.Bytes())
	b.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(&b, "startxref\n%d\n%%%%EOF\n", xrefOff)

	pdf := b.Bytes()
	info, err := Inspect(bytes.NewReader(pdf), int64(len(pdf)))
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if info.PageCount != 123 {
		t.Errorf("PageCount = %d, want 123", info.PageCount)
	}
	if info.Title != "Streamed Book" {
		t.Errorf("Title = %q, want %q", info.Title, "Streamed Book")
	}
	if info.Author != "Ada Lovelace" {
		t.Errorf("Author = %q, want %q", info.Author, "Ada Lovelace")
	}
}

func makeXRefRow(typ byte, f2 uint32, f3 byte) [6]byte {
	var r [6]byte
	r[0] = typ
	binary.BigEndian.PutUint32(r[1:5], f2)
	r[5] = f3
	return r
}

func TestInspectIncrementalUpdatePrev(t *testing.T) {
	base := buildClassicPDF(5, "<< /Title (Old Title) >>")
	// Extract base startxref offset.
	idx := bytes.LastIndex(base, []byte("startxref\n"))
	prevOffStr := strings.Fields(string(base[idx+len("startxref\n"):]))[0]

	var b bytes.Buffer
	b.Write(base)
	// Update object 2 (/Pages) to have /Count 9 and add new /Info object.
	newPagesOff := b.Len()
	b.WriteString("2 0 obj\n<< /Type /Pages /Count 9 /Kids [] >>\nendobj\n")
	newInfoOff := b.Len()
	b.WriteString("9 0 obj\n<< /Title (Updated Title) >>\nendobj\n")
	newXRefOff := b.Len()
	fmt.Fprintf(&b, "xref\n2 1\n%010d 00000 n \n9 1\n%010d 00000 n \n", newPagesOff, newInfoOff)
	fmt.Fprintf(&b, "trailer\n<< /Size 10 /Root 1 0 R /Info 9 0 R /Prev %s >>\nstartxref\n%d\n%%%%EOF\n", prevOffStr, newXRefOff)

	pdf := b.Bytes()
	info, err := Inspect(bytes.NewReader(pdf), int64(len(pdf)))
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if info.PageCount != 9 {
		t.Errorf("PageCount = %d, want 9", info.PageCount)
	}
	if info.Title != "Updated Title" {
		t.Errorf("Title = %q, want %q", info.Title, "Updated Title")
	}
}

// virtualLargePDF simulates a 2 GiB PDF where a single 2 GiB image stream sits
// between the header and the catalog/pages/xref at the end. It counts every
// byte read so the test can assert we never read the stream body.
type virtualLargePDF struct {
	header    []byte
	tail      []byte
	tailStart int64
	totalSize int64
	bytesRead atomic.Int64
}

func (v *virtualLargePDF) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= v.totalSize {
		return 0, io.EOF
	}
	v.bytesRead.Add(int64(len(p)))
	n := 0
	for n < len(p) && off+int64(n) < v.totalSize {
		pos := off + int64(n)
		switch {
		case pos < int64(len(v.header)):
			copied := copy(p[n:], v.header[pos:])
			n += copied
		case pos >= v.tailStart:
			copied := copy(p[n:], v.tail[pos-v.tailStart:])
			n += copied
		default:
			// Inside the 2 GiB image stream: fill zeros up to tailStart.
			avail := min(int64(len(p)-n), v.tailStart-pos)
			clear(p[n : n+int(avail)])
			n += int(avail)
		}
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func TestInspectTwoGigabytePDFReadsTinySlice(t *testing.T) {
	const twoGiB int64 = 2 << 30

	header := []byte("%PDF-1.4\n1 0 obj\n<< /Type /XObject /Subtype /Image /Length 2147483648 >>\nstream\n")
	tailStart := int64(len(header)) + twoGiB

	var tail bytes.Buffer
	tail.WriteString("\nendstream\nendobj\n")
	obj2Off := tailStart + int64(tail.Len())
	tail.WriteString("2 0 obj\n<< /Type /Catalog /Pages 3 0 R >>\nendobj\n")
	obj3Off := tailStart + int64(tail.Len())
	tail.WriteString("3 0 obj\n<< /Type /Pages /Count 777 /Kids [] >>\nendobj\n")
	obj4Off := tailStart + int64(tail.Len())
	tail.WriteString("4 0 obj\n<< /Title (Huge Scan) /Author (Scanner) >>\nendobj\n")
	xrefOff := tailStart + int64(tail.Len())
	fmt.Fprintf(&tail, "xref\n0 5\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n",
		9, obj2Off, obj3Off, obj4Off)
	fmt.Fprintf(&tail, "trailer\n<< /Size 5 /Root 2 0 R /Info 4 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOff)

	v := &virtualLargePDF{
		header:    header,
		tail:      tail.Bytes(),
		tailStart: tailStart,
		totalSize: tailStart + int64(tail.Len()),
	}

	info, err := Inspect(v, v.totalSize)
	if err != nil {
		t.Fatalf("Inspect on 2 GiB PDF failed: %v", err)
	}
	if info.PageCount != 777 {
		t.Errorf("PageCount = %d, want 777", info.PageCount)
	}
	if info.Title != "Huge Scan" || info.Author != "Scanner" {
		t.Errorf("Info = %+v, want Title='Huge Scan', Author='Scanner'", info)
	}
	// Must read a tiny fraction of the file (well under 256 KiB, nowhere near 2 GiB).
	if read := v.bytesRead.Load(); read > 256<<10 {
		t.Errorf("read %d bytes from 2 GiB PDF; expected <= 256 KiB", read)
	}
}

func TestInspectEncryptedSkipsInfoStrings(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	off1 := b.Len()
	b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	off2 := b.Len()
	b.WriteString("2 0 obj\n<< /Type /Pages /Count 11 /Kids [] >>\nendobj\n")
	off3 := b.Len()
	b.WriteString("3 0 obj\n<< /Title (ENCRYPTED_GARBAGE) >>\nendobj\n")
	xrefOff := b.Len()
	fmt.Fprintf(&b, "xref\n0 4\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n", off1, off2, off3)
	fmt.Fprintf(&b, "trailer\n<< /Size 4 /Root 1 0 R /Info 3 0 R /Encrypt << /V 2 >> >>\nstartxref\n%d\n%%%%EOF\n", xrefOff)

	pdf := b.Bytes()
	info, err := Inspect(bytes.NewReader(pdf), int64(len(pdf)))
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if info.PageCount != 11 {
		t.Errorf("PageCount = %d, want 11", info.PageCount)
	}
	if info.Title != "" {
		t.Errorf("Title = %q, want empty for encrypted PDF", info.Title)
	}
}

func TestInspectHostileInputs(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"not pdf", []byte("hello world")},
		{"no startxref", []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n")},
		{"cyclic prev", func() []byte {
			var b bytes.Buffer
			b.WriteString("%PDF-1.4\n")
			off := b.Len()
			fmt.Fprintf(&b, "xref\n0 1\n0000000000 65535 f \ntrailer\n<< /Size 1 /Prev %d >>\nstartxref\n%d\n%%%%EOF\n", off, off)
			return b.Bytes()
		}()},
		{"cyclic ref", func() []byte {
			var b bytes.Buffer
			b.WriteString("%PDF-1.4\n")
			off1 := b.Len()
			b.WriteString("1 0 obj\n1 0 R\nendobj\n")
			xrefOff := b.Len()
			fmt.Fprintf(&b, "xref\n0 2\n0000000000 65535 f \n%010d 00000 n \ntrailer\n<< /Size 2 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", off1, xrefOff)
			return b.Bytes()
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Must return cleanly without panicking or hanging.
			_, _ = Inspect(bytes.NewReader(tc.data), int64(len(tc.data)))
		})
	}
}

func TestIntegerBounds(t *testing.T) {
	t.Run("predictor huge columns on empty stream", func(t *testing.T) {
		dict := pdfDict{
			"DecodeParms": pdfDict{
				"Predictor": int64(12),
				"Columns":   int64(1 << 40),
			},
		}
		if _, err := decodeStreamData(nil, dict, maxXRefStreamBytes); err == nil {
			t.Fatal("expected error for oversized predictor Columns, got nil")
		}
	})

	t.Run("predictor columns times colors overflow", func(t *testing.T) {
		dict := pdfDict{
			"DecodeParms": pdfDict{
				"Predictor": int64(12),
				"Columns":   int64(1 << 20),
				"Colors":    int64(1 << 20),
			},
		}
		if _, err := decodeStreamData([]byte{0, 1, 2}, dict, maxXRefStreamBytes); err == nil {
			t.Fatal("expected error for oversized predictor row width, got nil")
		}
	})

	t.Run("predictor empty stream with valid columns", func(t *testing.T) {
		out, err := applyPredictor(nil, 12, 1024, 1, 8)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(out) != 0 {
			t.Fatalf("expected empty output, got %d bytes", len(out))
		}
	})

	t.Run("indirect ref object number overflow", func(t *testing.T) {
		sc := newScanner([]byte("9999999999999 0 R"))
		val, err := sc.parseValue(0)
		if err != nil {
			t.Fatalf("parseValue failed: %v", err)
		}
		if _, isRef := val.(pdfRef); isRef {
			t.Fatalf("expected oversized object number not to parse as pdfRef, got %#v", val)
		}
	})

	t.Run("xref stream huge index rejected", func(t *testing.T) {
		var b bytes.Buffer
		b.WriteString("%PDF-1.5\n")
		xrefOff := b.Len()
		fmt.Fprintf(&b, "1 0 obj\n<< /Type /XRef /Size 999999999999 /W [1 2 1] /Length 4 >>\nstream\n\x00\x00\x00\x00\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", xrefOff)
		pdf := b.Bytes()
		if _, err := Inspect(bytes.NewReader(pdf), int64(len(pdf))); err == nil {
			t.Fatal("expected error for oversized /Size in XRef stream, got nil")
		}
	})
}
