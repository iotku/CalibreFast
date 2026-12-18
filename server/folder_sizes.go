package main

// How big -backup-dir and the Recycling Bin are, for the Server page's
// Storage card, with a warning past -backup-dir-warn-gb or
// -recycle-bin-warn-gb (docs/SECURITY.md: removing and restoring books over
// and over could fill the disk). Measuring walks the folders, so it never
// runs on a request: a page view reads the last measurement, and starts a
// new one in the background when it's older than folderSizeTTL.

import (
	"fmt"
	"sync"
	"time"
)

var (
	backupWarnGB  = 20 // -backup-dir-warn-gb; 0: never warn
	recycleWarnGB = 50 // -recycle-bin-warn-gb; 0: never warn
)

// folderSizeTTL is how long a measurement stands.
const folderSizeTTL = 10 * time.Minute

// folderSize is one folder's size, as the page shows it.
type folderSize struct {
	Name string
	Size string // "" while not measured yet
	Warn string // past its limit
}

type folderMeasure struct {
	name  string
	dir   func() string
	limit func() int // GB
}

var measuredFolders = []folderMeasure{
	{"Backups", backupRoot, func() int { return backupWarnGB }},
	{"Recycling Bin", recycleBinDir, func() int { return recycleWarnGB }},
}

var folderSizes struct {
	sync.Mutex
	at      time.Time
	running bool
	bytes   []int64 // per measuredFolders; nil until measured
}

// serverFolderSizes is the last measurement, starting a new one in the
// background when it's stale. It never waits for one.
func serverFolderSizes() []folderSize {
	folderSizes.Lock()
	if !folderSizes.running && (folderSizes.bytes == nil || time.Since(folderSizes.at) >= folderSizeTTL) {
		folderSizes.running = true
		go measureFolderSizes()
	}
	sizes := folderSizes.bytes
	folderSizes.Unlock()
	return folderSizeViews(sizes)
}

// refreshFolderSizes measures again soon (after a backup, say).
func refreshFolderSizes() {
	folderSizes.Lock()
	folderSizes.at = time.Time{}
	folderSizes.Unlock()
}

func measureFolderSizes() {
	sizes := make([]int64, len(measuredFolders))
	for i, f := range measuredFolders {
		sizes[i] = dirSize(f.dir()) // recycle.go: what it can read
	}
	folderSizes.Lock()
	folderSizes.bytes = sizes
	folderSizes.at = time.Now()
	folderSizes.running = false
	folderSizes.Unlock()
}

func folderSizeViews(sizes []int64) []folderSize {
	out := make([]folderSize, len(measuredFolders))
	for i, f := range measuredFolders {
		out[i].Name = f.name
		if sizes == nil {
			continue
		}
		out[i].Size = humanSize(sizes[i])
		if gb := f.limit(); gb > 0 && sizes[i] > int64(gb)<<30 {
			out[i].Warn = fmt.Sprintf("%s holds %s, more than %d GB: it could fill the disk.", f.name, humanSize(sizes[i]), gb)
			if f.name == "Recycling Bin" {
				out[i].Warn += " Empty old batches with -empty-recycle-bin."
			} else {
				out[i].Warn += " Lower -backup-keep, or move -backup-dir to a bigger disk."
			}
		}
	}
	return out
}
