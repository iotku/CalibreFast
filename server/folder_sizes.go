package main

// How big each of CalibreFast's own folders is (backups, the Recycling Bin,
// the import queue, the caches…), for the Server page's storage bars
// (storage.go), with a warning past -backup-dir-warn-gb or
// -recycle-bin-warn-gb (docs/SECURITY.md: removing and restoring books over
// and over could fill the disk). Measuring walks the folders, so it never
// runs on a request: a page view reads the last measurement, and starts a
// new one in the background when it's older than folderSizeTTL.

import (
	"fmt"
	"path/filepath"
	"sync"
	"time"
)

var (
	backupWarnGB  = 20 // -backup-dir-warn-gb; 0: never warn
	recycleWarnGB = 50 // -recycle-bin-warn-gb; 0: never warn
)

// folderSizeTTL is how long a measurement stands.
const folderSizeTTL = 10 * time.Minute

const (
	backupsLabel    = "Backups"
	recycleBinLabel = "Recycling Bin"
	otherOursLabel  = "Other CalibreFast files"
)

// folderSize is one folder and what it holds. Folders with the same Label
// are one part of a storage bar.
type folderSize struct {
	Label string
	Class string // its color (preferences.css)
	Path  string // real path; never shown
	Bytes int64
}

var folderSizes struct {
	sync.Mutex
	at      time.Time
	running bool
	last    []folderSize // nil until measured
}

// measuredFolders are the folders to measure, in the order the bars show
// them, and the paths a walk leaves out because they're counted elsewhere:
// each other, the database, the library and the watched folder.
func measuredFolders() (folders []folderSize, skip map[string]bool) {
	skip = map[string]bool{}
	for _, suffix := range appDBSuffixes {
		skip[realPath(filepath.Join(dataDir, appDBFile+suffix))] = true
	}
	for _, p := range []string{baseDir, watchDir} {
		if p != "" {
			skip[realPath(p)] = true
		}
	}
	seen := map[string]bool{}
	add := func(label, class, path string) {
		path = realPath(path)
		if !seen[path] {
			seen[path] = true
			folders = append(folders, folderSize{Label: label, Class: class, Path: path})
		}
	}
	add(backupsLabel, "seg-backups", backupRoot())
	add(recycleBinLabel, "seg-recycle", recycleBinDir())
	add("Import queue and uploads", "seg-imports", importQueueDir())
	add("Import queue and uploads", "seg-imports", uploadSpoolDir())
	add("Cover thumbnails", "seg-thumbs", thumbCacheDir())
	add("Converted books", "seg-converted", convertedDir())
	add("Author, series and placeholder pictures", "seg-pictures", filepath.Join(dataDir, hcAuthorImagesDir))
	add("Author, series and placeholder pictures", "seg-pictures", filepath.Join(dataDir, aggregateImagesDir))
	add("Author, series and placeholder pictures", "seg-pictures", filepath.Join(dataDir, placeholderCoversDir))
	add("Edit history covers", "seg-edit-covers", filepath.Join(dataDir, editLogCoversDir))
	// What's left of the data and cache folders (the catalog snapshot, say),
	// unless one is the library or the watched folder itself.
	for _, p := range []string{dataDir, cacheDir} {
		if p != "" && !skip[realPath(p)] {
			add(otherOursLabel, "seg-other-ours", p)
		}
	}
	for p := range seen {
		skip[p] = true
	}
	return folders, skip
}

// checkFolderSizes starts a new measurement in the background when the last
// one is stale. It never waits for one.
func checkFolderSizes() {
	folderSizes.Lock()
	defer folderSizes.Unlock()
	if folderSizes.running || (folderSizes.last != nil && time.Since(folderSizes.at) < folderSizeTTL) {
		return
	}
	folderSizes.running = true
	folders, skip := measuredFolders()
	go func() {
		walkFolderSizes(folders, skip)
		folderSizes.Lock()
		folderSizes.last = folders
		folderSizes.at = time.Now()
		folderSizes.running = false
		folderSizes.Unlock()
		refreshStorage()
	}()
}

// lastFolderSizes is the last measurement, nil before the first. Not to be
// changed.
func lastFolderSizes() []folderSize {
	folderSizes.Lock()
	defer folderSizes.Unlock()
	return folderSizes.last
}

// refreshFolderSizes measures again soon (after a backup, say).
func refreshFolderSizes() {
	folderSizes.Lock()
	folderSizes.at = time.Time{}
	folderSizes.Unlock()
}

func walkFolderSizes(folders []folderSize, skip map[string]bool) {
	for i := range folders {
		folders[i].Bytes = dirSizeSkipping(folders[i].Path, skip) // recycle.go: what it can read
	}
}

// folderWarnings says which folders are past their limit.
func folderWarnings(folders []folderSize) []string {
	var out []string
	for _, f := range folders {
		var gb int
		var advice string
		switch f.Label {
		case backupsLabel:
			gb, advice = backupWarnGB, "Lower -backup-keep, or move -backup-dir to a bigger disk."
		case recycleBinLabel:
			gb, advice = recycleWarnGB, "Empty old batches with -empty-recycle-bin."
		}
		if gb > 0 && f.Bytes > int64(gb)<<30 {
			out = append(out, fmt.Sprintf("%s holds %s, more than %d GB: it could fill the disk. %s", f.Label, humanSize(f.Bytes), gb, advice))
		}
	}
	return out
}
