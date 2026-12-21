package main

import (
	"bytes"
	"fmt"
	"log"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/iotku/CalibreFast/pkg/opf"
)

func TestSeriesIndexScan(t *testing.T) {
	for _, c := range []struct {
		src  any
		want float64
		bad  bool
	}{
		{2.5, 2.5, false},
		{int64(3), 3, false},
		{-2.0, -2, false}, // a number as stored is kept (Calibre's own)
		{"2.5", 2.5, false},
		{" 4 ", 4, false},
		{"two", 1, true},
		{"", 1, true},
		{"1e400", 1, true},
		{"NaN", 1, true},
		{"-3", 1, true}, // text the editor wouldn't take
		{"2000000", 1, true},
		{nil, 1, true},
		{[]byte("2"), 1, true},
		{math.Inf(1), 1, true},
		{math.NaN(), 1, true},
	} {
		var s seriesIndex
		if err := s.Scan(c.src); err != nil {
			t.Fatal(err)
		}
		if s.F != c.want || s.Bad != c.bad {
			t.Errorf("Scan(%#v) = %v, bad %v; want %v, bad %v", c.src, s.F, s.Bad, c.want, c.bad)
		}
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

// A series_index that isn't a number (text from another tool, NULL where
// the column allows it, an infinity) reads as 1 everywhere metadata.db is
// read, and the log names the book and how to find the rest; nothing is
// written back.
func TestSeriesIndexNotANumber(t *testing.T) {
	db := setupRecycleLibrary(t)
	// Calibre's column is REAL NOT NULL, which keeps "two" as text and turns
	// '1e400' into an infinity. Other tools' tables may have no type and
	// allow NULL: there '2.5' and '1e400' stay text.
	mustExec(t, db, `ALTER TABLE books DROP COLUMN series_index`)
	mustExec(t, db, `ALTER TABLE books ADD COLUMN series_index`)
	values := []struct {
		title string
		raw   any
		want  float64
		bad   bool
	}{
		{"Text", "two", 1, true},
		{"Null", nil, 1, true},
		{"Huge", "1e400", 1, true},
		{"Half", "2.5", 2.5, false},
		{"Blob", []byte{1, 2}, 1, true},
		{"Fine", 3.0, 3, false},
		{"Evil\nTitle", "x\ny", 1, true},
	}
	ids := map[string]int64{}
	uuids := map[string]string{}
	for _, v := range values {
		b := addOPFTestBook(t, db, v.title, []string{"Ann"}, nil, nil)
		mustExec(t, db, `INSERT OR IGNORE INTO series (name) VALUES ('S')`)
		mustExec(t, db, `INSERT INTO books_series_link (book, series) SELECT ?, id FROM series WHERE name = 'S'`, b.id)
		mustExec(t, db, `UPDATE books SET series_index = ? WHERE id = ?`, v.raw, b.id)
		ids[v.title], uuids[v.title] = b.id, b.uuid
	}
	var typ string
	if err := db.QueryRow(`SELECT typeof(series_index) FROM books WHERE id = ?`, ids["Half"]).Scan(&typ); err != nil || typ != "text" {
		t.Fatalf("Half's series_index is %s (%v), want text", typ, err)
	}

	logs := captureLog(t)
	c, err := buildCatalog(db)
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	for _, v := range values {
		b, ok := c.lookup(uuids[v.title])
		if !ok || b.SeriesIndex != v.want {
			t.Errorf("%s: catalog series index %v (found %v), want %v", v.title, b.SeriesIndex, ok, v.want)
		}
		logged := strings.Contains(logs.String(), fmt.Sprintf("where=catalog book=%d title=", ids[v.title]))
		if logged != v.bad {
			t.Errorf("%s: logged %v, want %v:\n%s", v.title, logged, v.bad, logs)
		}
	}
	for _, s := range []string{"isn't a number; read as 1", `series_index=two`, `series_index=NULL`, `series_index=x\ny`, `title=Evil\nTitle`, "query="} {
		if !strings.Contains(logs.String(), s) {
			t.Errorf("log lacks %s:\n%s", s, logs)
		}
	}
	if strings.Contains(logs.String(), "Evil\nTitle") || strings.Contains(logs.String(), "x\ny") {
		t.Errorf("a title or value broke a log line:\n%s", logs)
	}

	// The other readers of metadata.db.
	logs.Reset()
	rows, err := tableBooks(db, nil)
	if err != nil {
		t.Fatalf("bulk editor: %v", err)
	}
	for _, r := range rows {
		for _, v := range values {
			if r.UUID == uuids[v.title] && r.SeriesIndex != v.want {
				t.Errorf("%s: bulk editor's series index %v, want %v", v.title, r.SeriesIndex, v.want)
			}
		}
	}
	if !strings.Contains(logs.String(), fmt.Sprintf("where=\"bulk editor\" book=%d", ids["Text"])) {
		t.Errorf("bulk editor didn't log:\n%s", logs)
	}
	for _, v := range values {
		m, err := bookEditMetadata(uuids[v.title])
		if err != nil {
			t.Fatalf("%s: editor: %v", v.title, err)
		}
		if want := opf.FormatSeriesIndex(fmt.Sprint(v.want)); m.Series != "S" || m.SeriesIndex != want {
			t.Errorf("%s: editor's series %q %q, want S %q", v.title, m.Series, m.SeriesIndex, want)
		}
	}
	page, err := filteredPageWithPlaceholders(categoryByKey("series"), []string{"S"}, "", nil, 1, sortBySeries)
	if err != nil || len(page) != len(values) {
		t.Fatalf("series page: %d books, %v", len(page), err)
	}
	writePage1FromDB()
	if p1, err := readPage(1); err != nil || len(p1) != len(values) {
		t.Errorf("page 1: %d books, %v", len(p1), err)
	}

	// Nothing repaired.
	if err := db.QueryRow(`SELECT typeof(series_index) FROM books WHERE id = ?`, ids["Text"]).Scan(&typ); err != nil || typ != "text" {
		t.Errorf("Text's series_index is %s (%v) after reading, want text as it was", typ, err)
	}
}

// Calibre's own column: "two" stays text in a REAL column, '1e400' is an
// infinity.
func TestSeriesIndexCalibreColumn(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Words", []string{"Ann"}, nil, nil)
	b := addOPFTestBook(t, db, "Huge", []string{"Ann"}, nil, nil)
	mustExec(t, db, `UPDATE books SET series_index = 'two' WHERE id = ?`, a.id)
	mustExec(t, db, `UPDATE books SET series_index = '1e400' WHERE id = ?`, b.id)
	logs := captureLog(t)
	c, err := buildCatalog(db)
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	for _, u := range []string{a.uuid, b.uuid} {
		if x, _ := c.lookup(u); x.SeriesIndex != 1 {
			t.Errorf("series index %v, want 1", x.SeriesIndex)
		}
	}
	if !strings.Contains(logs.String(), fmt.Sprintf("book=%d title=Huge series_index=+Inf", b.id)) {
		t.Errorf("log:\n%s", logs)
	}
}

// Past seriesIndexLogMax books, one read logs only a count.
func TestSeriesIndexLogLimit(t *testing.T) {
	logs := captureLog(t)
	f := seriesIndexFallbacks{where: "catalog"}
	for i := range 25 {
		f.note(int64(i), "T", seriesIndex{F: 1, Bad: true, Raw: "two"})
		f.note(int64(i+100), "T", seriesIndex{F: 2})
	}
	f.done()
	if n := strings.Count(logs.String(), "isn't a number; read as 1"); n != seriesIndexLogMax {
		t.Errorf("%d books logged, want %d", n, seriesIndexLogMax)
	}
	if !strings.Contains(logs.String(), "books=5") {
		t.Errorf("no count:\n%s", logs)
	}
}
