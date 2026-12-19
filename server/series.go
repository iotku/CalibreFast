package main

// Series: shown on a book's page, browsed at /series/<name> (in series
// order), and edited in the metadata editor (single book, import queue,
// merge). In metadata.db a book has at most one series (books_series_link)
// and a number in it (books.series_index); in its metadata.opf they're the
// calibre:series and calibre:series_index meta, as Calibre writes them.
// "Next in series" (recommend.go) depends on both being right.

import (
	"cmp"
	"database/sql"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/opf"
)

// setBookSeries replaces a book's series in metadata.db: its link and
// books.series_index (1 without a series, as Calibre).
func setBookSeries(tx *sql.Tx, bookID int64, name string, index float64) error {
	if _, err := tx.Exec(`DELETE FROM books_series_link WHERE book = ?`, bookID); err != nil {
		return err
	}
	if name != "" {
		id, err := upsertSimpleEntity(tx, "series", name)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO books_series_link (book, series) VALUES (?, ?)`, bookID, id); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`UPDATE books SET series_index = ? WHERE id = ?`, index, bookID)
	return err
}

// seriesIndex scans books.series_index. Calibre stores a number there, but
// other tools (and older CalibreFast uploads) left text such as "two", and a
// column without Calibre's NOT NULL can hold NULL: scanned into a float64,
// one such row failed the whole catalog. Text that is a number the editor
// would take (opf.CleanSeries: 0 to a million) is that number; anything else
// (other text, NULL, a blob, an infinity) is 1, as opf.SanitizeSeries reads
// a file's, with Bad set and Raw what was stored, for seriesIndexFallbacks.
// metadata.db is never repaired here: the admin decides.
type seriesIndex struct {
	F   float64
	Bad bool
	Raw any
}

func (s *seriesIndex) Scan(src any) error {
	switch v := src.(type) {
	case float64: // the usual case first: no allocation, no parsing
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			*s = seriesIndex{F: v}
			return nil
		}
	case int64:
		*s = seriesIndex{F: float64(v)}
		return nil
	case string:
		if strings.TrimSpace(v) != "" {
			if _, f, err := opf.CleanSeries("x", v); err == nil {
				*s = seriesIndex{F: f}
				return nil
			}
		}
	}
	*s = seriesIndex{F: 1, Bad: true, Raw: src}
	return nil
}

// seriesIndexLogMax: how many books one read logs by name before it only
// counts them.
const seriesIndexLogMax = 20

// seriesIndexFindSQL finds every book whose series_index isn't a number.
const seriesIndexFindSQL = `SELECT id, title, series_index FROM books WHERE typeof(series_index) NOT IN ('real','integer') OR abs(series_index) = 9e999`

// seriesIndexFallbacks logs the books one read of metadata.db took 1 for
// (seriesIndex.Bad): the first seriesIndexLogMax one per line, then how
// many more, and the query that finds them all. where names the read.
type seriesIndexFallbacks struct {
	where string
	n     int
}

func (f *seriesIndexFallbacks) note(id int64, title string, s seriesIndex) {
	if !s.Bad {
		return
	}
	f.n++
	if f.n <= seriesIndexLogMax {
		// The title is the book's (hostile): as an attribute it's quoted
		// when it needs to be, so it stays on its line.
		slog.Info("series_index isn't a number; read as 1", "where", logsafe.Text(f.where), "book", id, "title", logsafe.Text(title), "series_index", logsafe.Text(seriesIndexRaw(s.Raw)))
	}
}

// done ends the read: the count past seriesIndexLogMax and the hint.
func (f *seriesIndexFallbacks) done() {
	if f.n == 0 {
		return
	}
	if more := f.n - seriesIndexLogMax; more > 0 {
		slog.Info("more books with a series_index that isn't a number, read as 1", "where", logsafe.Text(f.where), "books", more)
	}
	slog.Info("to list every book with a series_index that isn't a number (fix them in Calibre): sqlite3 metadata.db with this query", "where", logsafe.Text(f.where), "query", seriesIndexFindSQL)
}

// seriesIndexRaw is a stored series_index for the log (an attribute, which
// the handler quotes when it needs to).
func seriesIndexRaw(v any) string {
	switch v := v.(type) {
	case nil:
		return "NULL"
	case string:
		return v
	case []byte:
		return fmt.Sprintf("(a blob of %d bytes)", len(v))
	default:
		return fmt.Sprint(v)
	}
}

// librarySeries: a library book's series as metadata.db has it (from the
// catalog), for the editor's "current" values and the book page.
func librarySeries(uuid string) (name string, index float64, ok bool) {
	c := currentCatalog()
	b, found := c.lookup(uuid)
	if !found || b.Series == 0 {
		return "", 0, false
	}
	return c.seriesNames[b.Series], b.SeriesIndex, true
}

// librarySeriesFields: librarySeries as the editor's fields ("" without one).
func librarySeriesFields(uuid string) (name, index string) {
	if n, i, ok := librarySeries(uuid); ok {
		return n, strconv.FormatFloat(i, 'f', -1, 64)
	}
	return "", ""
}

// The order a series reads in, everywhere it's listed (its page, a pinned
// series on Home, On Deck, Next in series): by number; books with the same
// number (a series numbered all 1, or not numbered at all) oldest
// publication first, an unknown date after the known ones; then by title
// as sorted. seriesOrderSQL is the same for metadata.db (alias b).
const seriesOrderSQL = `b.series_index, (b.pubdate IS NULL OR substr(b.pubdate, 1, 10) < '0102'), substr(b.pubdate, 1, 10), b.sort, b.id`

// seriesDate: a pubdate's day ("2005-06-01"), "" when unknown (Calibre's
// "undefined" date is in the year 101).
func seriesDate(pubdate string) string {
	if len(pubdate) < 10 || pubdate < "0102" {
		return ""
	}
	return pubdate[:10]
}

// seriesCompare orders two books of a series (see seriesOrderSQL).
func seriesCompare(a, b *catalogBook) int {
	if c := cmp.Compare(a.SeriesIndex, b.SeriesIndex); c != 0 {
		return c
	}
	da, db := seriesDate(a.PubDate), seriesDate(b.PubDate)
	if (da == "") != (db == "") {
		if da == "" {
			return 1
		}
		return -1
	}
	if c := strings.Compare(da, db); c != 0 {
		return c
	}
	if c := strings.Compare(a.Sort, b.Sort); c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}

// seriesLess: whether a comes before b in their series.
func seriesLess(a, b *catalogBook) bool { return seriesCompare(a, b) < 0 }

// sortSeries puts slots of c in series order.
func sortSeries(c *catalog, slots []int32) {
	slices.SortStableFunc(slots, func(a, b int32) int { return seriesCompare(&c.books[a], &c.books[b]) })
}

// seriesEntity: a series as browsed (its group's name, when it's in one).
func seriesEntity(name string) string {
	n, _, _ := groups.resolve("series", name)
	return n
}

// seriesBooks: the books of a series as browsed (a group: every member's),
// in series order, from the catalog.
func seriesBooks(ix *recIndex, name string) []int32 {
	_, members, _ := groups.resolve("series", name)
	want := map[string]bool{}
	for _, m := range members {
		want[strings.ToLower(m)] = true
	}
	var slots []int32
	for id, n := range ix.cat.seriesNames {
		if want[strings.ToLower(n)] {
			slots = append(slots, ix.series[id]...)
		}
	}
	sortSeries(ix.cat, slots)
	return slots
}
