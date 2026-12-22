package main

// Following metadata.db when something else changes it: Calibre desktop or
// calibre-server managing the library while CalibreFast serves it (often
// read-only).
//
// The operating system reports writes to the file (fsnotify: inotify,
// kqueue, ReadDirectoryChangesW), so nothing runs while nothing is written:
// no timer, no polling. Only metadata.db itself (and its -wal, if the
// library is in WAL mode) is watched, not the library folder, whose watch
// would cost a file descriptor per author folder on kqueue.
//
// Writes come in bursts (Calibre commits a bulk edit book by book), so a
// check waits until the file has been quiet for libraryWatchSettle, or at
// most libraryWatchMaxWait into a long burst. The check is calibreDB's PRAGMA
// data_version (catalog_snapshot.go), which only moves for commits made by
// another connection: CalibreFast's own writes, which already update the
// catalog as they're made, cost one PRAGMA and nothing else.
//
// When it did move, the catalog is read again (reloadLibrary) and what's
// derived from it brought up to date.
//
// Mounts that don't report changes (NFS, SMB: a writer on another machine)
// can set -watch-library-poll to check data_version on a timer instead.

import (
	"database/sql"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/iotku/CalibreFast/pkg/logsafe"
)

var (
	// watchLibrary is -watch-library: follow changes others make to metadata.db.
	watchLibrary = true
	// libraryPollInterval is -watch-library-poll: also check on this timer
	// (0: only when the system reports a write).
	libraryPollInterval time.Duration
)

// Variables so tests can shorten them.
var (
	libraryWatchSettle  = 2 * time.Second
	libraryWatchMaxWait = 15 * time.Second
)

// startLibraryWatch follows metadata.db in the background (see above).
func startLibraryWatch() {
	if !watchLibrary {
		return
	}
	snapshots.Lock()
	tracking := snapshots.enabled
	snapshots.Unlock()
	if !tracking {
		// trackLibraryChanges failed at startup and logged why.
		slog.Warn("library watch: off, since changes to metadata.db can't be told apart from CalibreFast's own")
		setLibraryWatchState("Off: changes to metadata.db can't be told apart from CalibreFast's own (see the log at startup)", true)
		return
	}
	go runLibraryWatch(make(chan struct{}))
}

// runLibraryWatch watches until stop is closed.
func runLibraryWatch(stop <-chan struct{}) {
	db := filepath.Join(baseDir, "metadata.db")
	var events <-chan fsnotify.Event
	var errs <-chan error
	fsw, err := fsnotify.NewWatcher()
	if err == nil {
		if err = fsw.Add(db); err != nil {
			fsw.Close()
		}
	}
	if err != nil {
		if libraryPollInterval <= 0 {
			slog.Warn("library watch: can't watch; changes made by Calibre are read at the next start (or set -watch-library-poll)", "db", logsafe.Text(db), "err", logsafe.Text(err))
			setLibraryWatchState("Not watching: the system can't report changes to metadata.db; changes made by Calibre are read at the next start (or set -watch-library-poll)", true)
			return
		}
		slog.Warn("library watch: can't watch; checking on a timer instead", "db", logsafe.Text(db), "err", logsafe.Text(err), "every", libraryPollInterval)
		setLibraryWatchState("Checking metadata.db every "+libraryPollInterval.String()+" (the system can't report changes to it)", false)
	} else {
		defer fsw.Close()
		if _, err := os.Stat(db + "-wal"); err == nil {
			logErr(fsw.Add(db+"-wal"), "library watch: metadata.db-wal")
		}
		events, errs = fsw.Events, fsw.Errors
		slog.Info("library watch: following changes other programs make", "db", logsafe.Text(db))
		if libraryPollInterval > 0 {
			setLibraryWatchState("Watching metadata.db, and checking it every "+libraryPollInterval.String(), false)
		} else {
			setLibraryWatchState("Watching metadata.db for changes by other programs", false)
		}
	}

	var tick <-chan time.Time
	if libraryPollInterval > 0 {
		t := time.NewTicker(libraryPollInterval)
		defer t.Stop()
		tick = t.C
	}
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var burst time.Time // first write since the last check; zero: none pending
	schedule := func() {
		now := time.Now()
		if burst.IsZero() {
			burst = now
		}
		wait := libraryWatchSettle
		if left := libraryWatchMaxWait - now.Sub(burst); left < wait {
			wait = max(left, 0)
		}
		timer.Reset(wait)
	}
	for {
		select {
		case <-stop:
			return
		case ev, ok := <-events:
			if !ok {
				events = nil
				slog.Warn("library watch: the watcher stopped")
				if libraryPollInterval > 0 {
					setLibraryWatchState("Checking metadata.db every "+libraryPollInterval.String()+" (the system stopped reporting changes)", true)
				} else {
					setLibraryWatchState("Stopped: the system stopped reporting changes to metadata.db; changes made by Calibre are read at the next start", true)
				}
				continue
			}
			if ev.Name == db && ev.Has(fsnotify.Remove|fsnotify.Rename) {
				// Calibre's "Restore database" and some sync tools put a new
				// file in its place: calibreDB keeps the old one open.
				slog.Warn("library watch: metadata.db was replaced or removed; restart CalibreFast to serve the library as it is now")
				setLibraryWatchState("metadata.db was replaced or removed: restart CalibreFast to serve the library as it is now", true)
				continue
			}
			schedule()
		case err, ok := <-errs:
			if !ok {
				errs = nil
				continue
			}
			slog.Error("library watch", "err", logsafe.Text(err)) // typically events dropped: look
			schedule()
		case <-tick:
			checkLibraryChanged()
		case <-timer.C:
			burst = time.Time{}
			checkLibraryChanged()
		}
	}
}

// checkLibraryChanged reloads the library if something other than
// CalibreFast committed to metadata.db since the catalog was read.
func checkLibraryChanged() {
	snapshots.Lock()
	enabled, stale, baseline := snapshots.enabled, snapshots.stale, snapshots.baseline
	snapshots.Unlock()
	if !enabled {
		return
	}
	if !stale {
		v, err := libraryDataVersion()
		if err != nil {
			slog.Error("library watch: can't check metadata.db", "err", logsafe.Text(err))
			return
		}
		if v == baseline {
			return
		}
	}
	logErr(reloadLibrary(), "library watch: couldn't read the library again")
}

// libraryReloads counts reloadLibrary's reads (for tests).
var libraryReloads atomic.Int64

// reloadLibrary reads the catalog from metadata.db again after another
// program changed it, and brings what's derived from it up to date: the
// page files, the category lists, Discover, the bulk editor's rows, and the
// caches kept by book.
func reloadLibrary() error {
	start := time.Now()
	// No change of CalibreFast's own is applied to the old catalog while the
	// new one is read: it would be lost when the new one replaces it. Those
	// waiting are applied to the new one afterwards.
	catalogApplyMu.Lock()
	defer catalogApplyMu.Unlock()
	// The baseline before the read: a commit during it shows as a newer
	// data_version, and is read at the next check.
	if err := trackLibraryChanges(); err != nil {
		return err
	}
	// Its own read-only connection, so requests keep calibreDB meanwhile.
	db, err := sql.Open("sqlite3", calibreDSN(filepath.Join(baseDir, "metadata.db"), true))
	if err != nil {
		return err
	}
	next, err := buildCatalog(db)
	db.Close()
	if err != nil {
		// Read again at the next check, rather than never.
		snapshots.Lock()
		snapshots.stale = true
		snapshots.Unlock()
		return err
	}
	libraryReloads.Add(1)
	noteCatalogRead(catalogReread, start) // health.go
	old := libraryCatalog.Load()
	changed, removed := diffCatalogs(old, next)
	if old != nil {
		next.shuffle = carryShuffle(old, next)
	}

	formatCache.Clear() // a format added or removed doesn't always touch the book
	noCover.Clear()
	for _, u := range removed {
		uuidPathIndex.Delete(u)
		modTimeCache.Delete(u)
	}
	for _, u := range changed {
		uuidPathIndex.Delete(u) // moved folders: set again by the page write
	}

	pagesMu.Lock()
	libraryCatalog.Store(next)
	_, err = writePagesFromCatalog(next)
	pagesMu.Unlock()
	logErr(err, "library pages: couldn't write")

	all := slices.Concat(changed, removed)
	tableChanged(nil) // every row: a tag renamed changes rows no book's entry shows
	gapsReset()
	hcReviewsCatalogChanged(old, next, all)
	placeholdersCatalogChanged(old, next, changed)
	favoritesCatalogChanged(old, next, changed) // a book by a starred author added in Calibre is news too
	refreshAllCaches()
	refreshDiscoverSoon()
	go warmLatestRow()
	scheduleCatalogSnapshot()
	releaseMemorySoon()
	slog.Info("library watch: metadata.db was changed by another program; read again", "elapsed", time.Since(start).Round(time.Millisecond), "changed", len(changed), "removed", len(removed))
	return nil
}

// diffCatalogs: the books next adds or holds differently from old, and the
// ones old held (not as removed) that next doesn't.
func diffCatalogs(old, next *catalog) (changed, removed []string) {
	if old == nil {
		for i := range next.books {
			changed = append(changed, next.books[i].UUID)
		}
		return changed, nil
	}
	for i := range next.books {
		nb := &next.books[i]
		j, ok := old.byUUID[nb.UUID]
		if !ok || old.books[j].Removed || !reflect.DeepEqual(old.books[j], *nb) {
			changed = append(changed, nb.UUID)
		}
	}
	for i := range old.books {
		ob := &old.books[i]
		if _, ok := next.byUUID[ob.UUID]; !ok && !ob.Removed {
			removed = append(removed, ob.UUID)
		}
	}
	return changed, removed
}

// carryShuffle keeps Shuffle's order across a reload: the books old had,
// in its order, then the new ones in a random order at the end, so the
// shuffle pages before them don't change.
func carryShuffle(old, next *catalog) []int32 {
	order := make([]int32, 0, len(next.books))
	seen := make([]bool, len(next.books))
	for _, i := range old.shuffle {
		if j, ok := next.byUUID[old.books[i].UUID]; ok && !seen[j] {
			seen[j] = true
			order = append(order, j)
		}
	}
	tail := len(order)
	for j := range next.books {
		if !seen[j] {
			order = append(order, int32(j))
		}
	}
	rand.Shuffle(len(order)-tail, func(a, b int) { order[tail+a], order[tail+b] = order[tail+b], order[tail+a] })
	return order
}
