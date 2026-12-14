package main

// How far a user is through their books, from whichever saved last: the web
// readers or a KOReader device. The library grid marks the books being read
// with it, and the book popup says where you are ("Page 5 of 25 · synced 2
// minutes ago from Kobo Clara").

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iotku/CalibreFast/pkg/koreader"
	"github.com/iotku/CalibreFast/pkg/pdfmeta"
	pdfapi "github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

// bookProgress is a user's latest position in a book.
type bookProgress struct {
	Format    string
	Position  string // a page number for PDFs
	Percent   float64
	UpdatedAt int64  // ms
	Device    string // KOReader device; "" for the web readers
}

// latestProgress returns the user's newest position in each book, or in
// only that book when only isn't "". Device positions count when their
// document is already matched to a library file; nothing is hashed here.
func latestProgress(userID int64, only string) map[string]bookProgress {
	return latestProgressExcept(userID, only, nil)
}

// latestProgressExcept is latestProgress leaving out places in the formats
// skip says (nil: none).
func latestProgressExcept(userID int64, only string, skip func(format string) bool) map[string]bookProgress {
	out := map[string]bookProgress{}
	eachProgress(userID, only, func(uuid string, p bookProgress) {
		if skip != nil && skip(p.Format) {
			return
		}
		if cur, ok := out[uuid]; !ok || p.UpdatedAt > cur.UpdatedAt {
			out[uuid] = p
		}
	})
	return out
}

// formatProgress is how far (0..100, rounded down) the user is through
// each format of one book, from the newest place saved in it: the book
// popup's Read buttons show it. Formats never opened are left out.
func formatProgress(userID int64, uuid string) map[string]int {
	newest := map[string]bookProgress{}
	eachProgress(userID, uuid, func(_ string, p bookProgress) {
		if cur, ok := newest[p.Format]; !ok || p.UpdatedAt > cur.UpdatedAt {
			newest[p.Format] = p
		}
	})
	out := make(map[string]int, len(newest))
	for f, p := range newest {
		if f == "" {
			continue
		}
		out[f] = int(math.Floor(clamp01(p.Percent) * 100))
	}
	return out
}

// eachProgress calls fn with every place the user has saved: the web
// readers' and those of KOReader devices whose document is already matched
// to a library file (nothing is hashed here). Only the book only is read
// when only isn't "".
func eachProgress(userID int64, only string, fn func(uuid string, p bookProgress)) {
	keep := func(uuid string, p bookProgress) {
		if only != "" && uuid != only {
			return
		}
		fn(uuid, p)
	}

	q := `SELECT book_uuid, format, position, percent, updated_at FROM reading_progress WHERE user_id = ?`
	args := []any{userID}
	if only != "" {
		q += ` AND book_uuid = ?`
		args = append(args, only)
	}
	if rows, err := appDB.Query(q, args...); err == nil {
		for rows.Next() {
			var uuid string
			var p bookProgress
			if rows.Scan(&uuid, &p.Format, &p.Position, &p.Percent, &p.UpdatedAt) == nil {
				keep(uuid, p)
			}
		}
		rows.Close()
	}

	type deviceRow struct {
		document string
		book     bookFile
		p        bookProgress
	}
	var devices []deviceRow
	if rows, err := appDB.Query(`SELECT p.document, p.progress, p.percentage, p.device, p.updated_at,
			COALESCE(d.book_uuid, ''), COALESCE(d.format, '')
		FROM device_progress p LEFT JOIN book_digests d ON d.digest = p.document
		WHERE p.user_id = ?`, userID); err == nil {
		for rows.Next() {
			var r deviceRow
			if rows.Scan(&r.document, &r.p.Position, &r.p.Percent, &r.p.Device, &r.p.UpdatedAt, &r.book.UUID, &r.book.Format) == nil {
				devices = append(devices, r)
			}
		}
		rows.Close()
	}
	for _, r := range devices {
		if r.book.UUID == "" {
			var ok bool
			if r.book, ok = libraryNames.lookup(r.document); !ok {
				continue
			}
		}
		r.p.Format = r.book.Format
		r.p.Percent = clamp01(r.p.Percent)
		keep(r.book.UUID, r.p)
	}
}

// readingMarks is what the library grid marks on the user's cards: the
// books being read and how far along each is (0..1, null when no position
// is known), where to resume each, and the books that are favorites, wanted
// ("want to read") or finished. The username says whose answer a browser
// has cached.
type readingMarks struct {
	User      string              `json:"user"`
	Reading   map[string]*float64 `json:"reading"`
	Resume    map[string]string   `json:"resume"`
	Wanted    []string            `json:"wanted"`
	Paused    []string            `json:"paused"`
	Finished  []string            `json:"finished"`
	Dropped   []string            `json:"dropped"`
	Favorites []string            `json:"favorites"`
}

// userStatuses reads a user's reading statuses only: the marks' lists, the
// books being read (with no position), and when each book's status last
// changed (ms). No favorites, positions or resume links: those read every
// device's progress (latestProgress), which can mean rebuilding the
// library's file-name index. Enough for On Deck, whose order only uses
// finished books' times.
func userStatuses(u *User) (readingMarks, map[string]int64, error) {
	m := readingMarks{
		User: u.Username, Reading: map[string]*float64{}, Resume: map[string]string{},
		Wanted: []string{}, Paused: []string{}, Finished: []string{}, Dropped: []string{}, Favorites: []string{},
	}
	active := map[string]int64{}
	rows, err := appDB.Query(`SELECT book_uuid, status, updated_at FROM reading_status WHERE user_id = ?`, u.ID)
	if err != nil {
		return m, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uuid, status string
		var at int64
		if rows.Scan(&uuid, &status, &at) != nil {
			continue
		}
		active[uuid] = at * 1000 // seconds (nowUnix)
		switch status {
		case "reading":
			m.Reading[uuid] = nil
		case "wanted":
			m.Wanted = append(m.Wanted, uuid)
		case "paused":
			m.Paused = append(m.Paused, uuid)
		case "finished":
			m.Finished = append(m.Finished, uuid)
		case "dropped":
			m.Dropped = append(m.Dropped, uuid)
		}
	}
	return m, active, rows.Err()
}

// userReading reads a user's marks, and when each book's status last
// changed or it was last read (ms): the newer of the two.
func userReading(u *User) (readingMarks, map[string]int64, error) {
	m, active, _, err := userReadingProgress(u)
	return m, active, err
}

// userReadingProgress is userReading with each book's latest position
// (latestProgress, read once), for the Discover page's reading desk.
func userReadingProgress(u *User) (readingMarks, map[string]int64, map[string]bookProgress, error) {
	m, active, err := userStatuses(u)
	if err != nil {
		return m, nil, nil, err
	}
	favorites, err := scanStrings(appDB.Query(`SELECT book_uuid FROM favorites WHERE user_id = ?`, u.ID))
	if err != nil {
		return m, nil, nil, err
	}
	if favorites != nil {
		m.Favorites = favorites
	}

	progress := latestProgress(u.ID, "")
	for uuid := range m.Reading {
		p, ok := progress[uuid]
		if ok {
			pct := math.Round(p.Percent*1000) / 1000
			m.Reading[uuid] = &pct
			active[uuid] = max(active[uuid], p.UpdatedAt)
		}
		if url := resumeURL(uuid, p.Format); url != "" {
			m.Resume[uuid] = url
		}
	}
	return m, active, progress, nil
}

// readingHandler: GET /api/me/reading, the user's readingMarks.
func readingHandler(w http.ResponseWriter, r *http.Request) {
	m, _, err := userReading(currentUser(r))
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	writeJSONTagged(w, r, m) // 304 when the browser's copy is current (listtag.go)
}

// resumeURL is the web reader for a book, in the format last read when there
// is one (format: "epub", "pdf", "azw3", …, or a KOReader device's format),
// else the first of readerFormats it has. "" when no reader opens it.
func resumeURL(uuid, format string) string {
	if format != "" {
		if link := readerLink("uuid", uuid, format, ""); link != "" {
			return link
		}
	}
	first := func(has func(ext string) bool) string {
		for _, ext := range readerFormats {
			if has(ext) {
				return readerLink("uuid", uuid, ext, "")
			}
		}
		return ""
	}
	// The catalog knows the formats from metadata.db; the book's folder (on
	// the library's storage) is only listed for books with no data rows.
	if b, ok := currentCatalog().lookup(uuid); ok && len(b.Formats) > 0 {
		return first(func(ext string) bool { return slices.Contains(b.Formats, ext) })
	}
	path, err := resolveBookPath(uuid)
	if err != nil {
		return ""
	}
	files := resolveFormats(uuid, baseDir, path)
	return first(func(ext string) bool {
		for _, f := range files {
			if strings.EqualFold(filepath.Ext(f), "."+ext) {
				return true
			}
		}
		return false
	})
}

// progressNote describes a position for the book popup, e.g. "Page 5 of 25 ·
// synced 2 minutes ago from Kobo Clara" or "42% · synced yesterday".
func progressNote(uuid string, p bookProgress, now time.Time) string {
	where := "Started"
	if page, err := strconv.Atoi(p.Position); (p.Format == "pdf" || isComicFormat(p.Format)) && err == nil && page > 0 {
		where = "Page " + strconv.Itoa(page)
		total := 0
		if p.Format == "pdf" {
			total = pdfPageCount(uuid)
		} else {
			total = comicPageCount(uuid, p.Format)
		}
		if total >= page {
			where += " of " + strconv.Itoa(total)
		}
	} else if pct := math.Round(p.Percent * 100); pct >= 1 {
		where = fmt.Sprintf("%.0f%%", pct)
	} else if p.Percent > 0 {
		where = "<1%"
	}
	note := where + " · synced " + timeAgo(now.Sub(time.UnixMilli(p.UpdatedAt)), time.UnixMilli(p.UpdatedAt))
	if p.Device != "" {
		note += " from " + p.Device
	}
	return note
}

// timeAgo: "just now", "5 seconds ago", "3 minutes ago", "yesterday", or the
// date for anything older than a month.
func timeAgo(d time.Duration, at time.Time) string {
	unit := func(n int, name string) string {
		if n == 1 {
			return "1 " + name + " ago"
		}
		return strconv.Itoa(n) + " " + name + "s ago"
	}
	switch {
	case d < 10*time.Second:
		return "just now"
	case d < time.Minute:
		return unit(int(d/time.Second), "second")
	case d < time.Hour:
		return unit(int(d/time.Minute), "minute")
	case d < 24*time.Hour:
		return unit(int(d/time.Hour), "hour")
	case d < 48*time.Hour:
		return "yesterday"
	case d < 30*24*time.Hour:
		return unit(int(d/(24*time.Hour)), "day")
	}
	return "on " + at.Format("2 Jan 2006")
}

// pageCounts caches PDF and EPUB page counts by file, while the file is
// unchanged.
var pageCounts = struct {
	sync.Mutex
	m map[string]pageCount
}{m: map[string]pageCount{}}

type pageCount struct {
	size, mtime int64
	pages       int
}

// cachedPageCount is count(path), from pageCounts while the file is unchanged.
func cachedPageCount(path string, count func(path string) int) int {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	pageCounts.Lock()
	c, ok := pageCounts.m[path]
	pageCounts.Unlock()
	if ok && c.size == fi.Size() && c.mtime == fi.ModTime().UnixNano() {
		return c.pages
	}
	c = pageCount{size: fi.Size(), mtime: fi.ModTime().UnixNano(), pages: count(path)}
	pageCounts.Lock()
	pageCounts.m[path] = c
	pageCounts.Unlock()
	return c.pages
}

// pdfcpuMaxInputBytes caps how large a PDF may be passed to pdfcpu.
// pdfcpu's ReadContext eagerly loads every stream object in the file into RAM,
// so handing it a multi-hundred-MB or multi-GB PDF spikes memory and OOMs.
// Large PDFs are inspected via pkg/pdfmeta, which seeks directly to the xref
// table and metadata dictionaries without reading stream bodies.
const pdfcpuMaxInputBytes int64 = 32 << 20

func pdfcpuConfig() *model.Configuration {
	conf := model.NewDefaultConfiguration()
	conf.Limits.MaxInputBytes = pdfcpuMaxInputBytes
	return conf
}

// pdfPageCount is the number of pages in a book's PDF, or 0 if unknown.
// Only the PDF's xref and page tree root are read, not every page or stream.
func pdfPageCount(uuid string) int {
	path, err := bookFilePath(uuid, "pdf")
	if err != nil {
		return 0
	}
	return cachedPageCount(path, func(path string) int {
		f, err := os.Open(path)
		if err != nil {
			return 0
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			return 0
		}
		if n, err := pdfmeta.PageCount(f, fi.Size()); err == nil && n > 0 {
			return n
		}
		if fi.Size() > pdfcpuMaxInputBytes {
			return 0
		}
		if ctx, err := pdfapi.ReadContext(context.Background(), f, pdfcpuConfig()); err == nil && ctx.EnsurePageCount() == nil {
			return ctx.PageCount
		}
		return 0
	})
}

// epubCharsPerPage: the web reader's page (CHARS_PER_PAGE, web/reader.ts).
const epubCharsPerPage = 1600

// epubPageCount is about how many pages the web reader shows a book's EPUB
// in, or 0 if unknown. It reads the text of every chapter.
func epubPageCount(uuid string) int {
	path, err := bookFilePath(uuid, "epub")
	if err != nil {
		return 0
	}
	return cachedPageCount(path, func(path string) int {
		n, _ := koreader.PageCount(path, epubCharsPerPage)
		return n
	})
}
