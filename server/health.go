package main

// The Health section of the Server page (/admin/server): how the server is
// doing, from what's already in memory or cheap to keep here. Nothing is
// measured for it: the catalog and thumbnail code record what they did
// (noteCatalogRead, noteThumbMade), the backups section is read anyway,
// and memory comes from runtime/metrics, which doesn't stop the world.
// It's part of the page's live sections (GET /admin/server/live, every
// serverRefresh), and GET /api/admin/health gives the same as JSON for a
// script. Both are admins' only (routes.go).

import (
	"encoding/json"
	"math"
	"net/http"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// Catalog reads
// ---------------------------------------------------------------------------

// catalogRead is the last time the whole catalog was read.
type catalogRead struct {
	At   time.Time
	Took time.Duration
	How  string // catalogFromSnapshot, catalogFullRead or catalogReread
}

const (
	catalogFromSnapshot = "snapshot"
	catalogFullRead     = "full read"
	catalogReread       = "read again after a change by another program"
)

var lastCatalogRead struct {
	sync.Mutex
	r catalogRead
}

// noteCatalogRead records a read of the whole catalog that started at start.
func noteCatalogRead(how string, start time.Time) {
	lastCatalogRead.Lock()
	lastCatalogRead.r = catalogRead{At: time.Now(), Took: time.Since(start), How: how}
	lastCatalogRead.Unlock()
}

func catalogReadInfo() catalogRead {
	lastCatalogRead.Lock()
	defer lastCatalogRead.Unlock()
	return lastCatalogRead.r
}

// ---------------------------------------------------------------------------
// Thumbnail times
// ---------------------------------------------------------------------------

// thumbTimesKept: how many of the latest thumbnails made are timed.
const thumbTimesKept = 256

// thumbTimes is a ring of how long the latest thumbnails took to make (not
// those served from the cache).
var thumbTimes struct {
	sync.Mutex
	d     [thumbTimesKept]time.Duration
	n     int // how many are in d (at most thumbTimesKept)
	next  int
	total int64
}

// noteThumbMade records a thumbnail that took d to make.
func noteThumbMade(d time.Duration) {
	thumbTimes.Lock()
	thumbTimes.d[thumbTimes.next] = d
	thumbTimes.next = (thumbTimes.next + 1) % thumbTimesKept
	thumbTimes.n = min(thumbTimes.n+1, thumbTimesKept)
	thumbTimes.total++
	thumbTimes.Unlock()
}

// thumbPercentiles: the median and 95th percentile of the timed thumbnails,
// how many those are, and how many were made since the start.
func thumbPercentiles() (p50, p95 time.Duration, n int, total int64) {
	thumbTimes.Lock()
	ds := slices.Clone(thumbTimes.d[:thumbTimes.n])
	total = thumbTimes.total
	thumbTimes.Unlock()
	if len(ds) == 0 {
		return 0, 0, 0, total
	}
	slices.Sort(ds)
	return percentile(ds, 50), percentile(ds, 95), len(ds), total
}

// percentile of sorted ds (nearest rank).
func percentile(ds []time.Duration, p int) time.Duration {
	i := (len(ds)*p + 99) / 100 // ceil(len*p/100)
	return ds[max(i-1, 0)]
}

// ---------------------------------------------------------------------------
// Library watch
// ---------------------------------------------------------------------------

// libraryWatchState says how changes other programs make to metadata.db
// are followed (library_watch.go sets it).
var libraryWatchState struct {
	sync.Mutex
	s    string
	warn bool // needs an admin: not followed, or metadata.db replaced
}

func setLibraryWatchState(s string, warn bool) {
	libraryWatchState.Lock()
	libraryWatchState.s, libraryWatchState.warn = s, warn
	libraryWatchState.Unlock()
}

func libraryWatchInfo() (string, bool) {
	libraryWatchState.Lock()
	defer libraryWatchState.Unlock()
	if libraryWatchState.s == "" {
		if !watchLibrary {
			return "Off (-watch-library=false): changes made by Calibre are read at the next start", false
		}
		return "Not started", false
	}
	return libraryWatchState.s, libraryWatchState.warn
}

// ---------------------------------------------------------------------------
// The view
// ---------------------------------------------------------------------------

// healthView is the Health section, and GET /api/admin/health.
type healthView struct {
	Uptime        string `json:"uptime"`
	UptimeSeconds int64  `json:"uptime_seconds"`

	CatalogBooks  int    `json:"catalog_books"`
	CatalogAt     string `json:"catalog_read_at,omitempty"` // RFC 3339; "" before the first read
	CatalogAgo    string `json:"-"`
	CatalogTook   string `json:"catalog_read_took,omitempty"`
	CatalogTookMS int64  `json:"catalog_read_took_ms"`
	CatalogHow    string `json:"catalog_read_how,omitempty"`

	ThumbBacklog    int     `json:"thumb_backlog"`
	ThumbBacklogMax int     `json:"thumb_backlog_max"`
	ThumbP50        string  `json:"thumb_p50,omitempty"`
	ThumbP95        string  `json:"thumb_p95,omitempty"`
	ThumbP50MS      float64 `json:"thumb_p50_ms"`
	ThumbP95MS      float64 `json:"thumb_p95_ms"`
	ThumbTimed      int     `json:"thumb_timed"` // of the latest thumbTimesKept
	ThumbsMade      int64   `json:"thumbs_made"` // since the start

	Backup *healthBackup `json:"backup,omitempty"` // nil: backups off

	Watch     string `json:"library_watch"`
	WatchWarn bool   `json:"library_watch_warn"`

	MemInUse      string  `json:"-"`
	MemInUseBytes uint64  `json:"memory_in_use_bytes"`
	MemLimit      string  `json:"-"`                    // "" when there's none
	MemLimitBytes int64   `json:"memory_limit_bytes"`   // 0: none
	MemPercent    float64 `json:"memory_limit_percent"` // of the limit; 0 when none
	MemAria       string  `json:"-"`
	Goroutines    int     `json:"goroutines"`
}

// healthBackup is the newest backup and how its check went.
type healthBackup struct {
	Name    string `json:"name,omitempty"` // "" when there's none yet
	Label   string `json:"label,omitempty"`
	When    string `json:"when,omitempty"`
	Checked bool   `json:"checked"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`      // its check's
	LastErr string `json:"last_error,omitempty"` // the last backup that couldn't be made
	Running string `json:"running,omitempty"`
	info    backupInfo
}

// Info is the backup, for the backup-check template.
func (b *healthBackup) Info() backupInfo { return b.info }

// healthData builds the Health section; backups is the page's Backups
// section, read anyway.
func healthData(now time.Time, backups backupView) healthView {
	started := time.Unix(0, serverStarted)
	up := now.Sub(started)
	v := healthView{
		Uptime:          up.Round(time.Second).String(),
		UptimeSeconds:   int64(up.Seconds()),
		ThumbBacklog:    len(thumbBacklog),
		ThumbBacklogMax: cap(thumbBacklog),
		Goroutines:      runtime.NumGoroutine(),
	}
	if c := libraryCatalog.Load(); c != nil {
		for i := range c.books {
			if !c.books[i].Removed { // tombstones until the next whole read
				v.CatalogBooks++
			}
		}
	}
	if r := catalogReadInfo(); !r.At.IsZero() {
		v.CatalogAt = r.At.Format(time.RFC3339)
		v.CatalogAgo = r.At.Local().Format("2006-01-02 15:04:05") + " (" + now.Sub(r.At).Round(time.Second).String() + " ago)"
		v.CatalogTook = r.Took.Round(time.Millisecond).String()
		v.CatalogTookMS = r.Took.Milliseconds()
		v.CatalogHow = r.How
	}
	if p50, p95, n, total := thumbPercentiles(); n > 0 {
		v.ThumbP50, v.ThumbP95 = roundDur(p50).String(), roundDur(p95).String()
		v.ThumbP50MS, v.ThumbP95MS = durMS(p50), durMS(p95)
		v.ThumbTimed, v.ThumbsMade = n, total
	} else {
		v.ThumbsMade = total
	}
	if backups.On {
		b := &healthBackup{LastErr: backups.Error, Running: backups.Running}
		var newest backupInfo
		for _, x := range backups.List {
			if x.At.After(newest.At) {
				newest = x
			}
		}
		if newest.Name != "" {
			b.Name, b.Label, b.When, b.info = newest.Name, newest.Label(), newest.When(), newest
			if newest.Check != nil {
				b.Checked, b.OK, b.Error = true, newest.Check.OK, newest.Check.Error
			}
		}
		v.Backup = b
	}
	v.Watch, v.WatchWarn = libraryWatchInfo()

	inUse, limit := goMemory()
	v.MemInUseBytes = inUse
	v.MemInUse = humanSize(int64(inUse))
	if limit > 0 {
		v.MemLimitBytes = limit
		v.MemLimit = humanSize(limit)
		v.MemPercent = math.Min(100, float64(inUse)*100/float64(limit))
		v.MemAria = v.MemInUse + " of the " + v.MemLimit + " limit"
	}
	return v
}

// roundDur rounds a thumbnail time for reading: ms, or 0.1 ms under 10 ms.
func roundDur(d time.Duration) time.Duration {
	if d < 10*time.Millisecond {
		return d.Round(100 * time.Microsecond)
	}
	return d.Round(time.Millisecond)
}

// goMemorySamples: what Go counts against its soft limit (GOMEMLIMIT) is
// all the memory it has mapped less what it gave back to the system.
var goMemorySamples = []metrics.Sample{
	{Name: "/memory/classes/total:bytes"},
	{Name: "/memory/classes/heap/released:bytes"},
}

var goMemoryMu sync.Mutex

// goMemory: the memory Go holds, as GOMEMLIMIT counts it, and the soft
// limit (0 when there's none).
func goMemory() (inUse uint64, limit int64) {
	goMemoryMu.Lock()
	metrics.Read(goMemorySamples)
	total, released := goMemorySamples[0].Value, goMemorySamples[1].Value
	goMemoryMu.Unlock()
	if total.Kind() == metrics.KindUint64 && released.Kind() == metrics.KindUint64 {
		inUse = total.Uint64() - released.Uint64()
	}
	limit = debug.SetMemoryLimit(-1) // -1: only read it
	if limit == math.MaxInt64 {
		limit = 0
	}
	return inUse, limit
}

// GET /api/admin/health: the Health section as JSON, for a script.
func healthHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(healthData(time.Now(), backupData()))
}
