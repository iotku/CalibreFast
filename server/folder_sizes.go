package main

// How big the backups and the Recycling Bin are, for the Server page's
// storage bars (storage.go), with a warning past -backup-dir-warn-gb or
// -recycle-bin-warn-gb (docs/SECURITY.md: removing and restoring books over
// and over could fill the disk). No folder is walked: backups are a handful
// of files in one folder, and the bin's batches record their books' sizes.
// That still reads a small file per batch, so it never runs on a request: a
// page view reads the last figures, and gets new ones in the background when
// they're older than folderSizeTTL. The caches and the import queue aren't
// measured: that would take a stat of every file in them.

import (
	"fmt"
	"os"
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
)

// folderSize is one folder and what it holds.
type folderSize struct {
	Label string
	Class string // its color (preferences.css)
	Path  string // never shown
	Bytes int64
}

var folderSizes struct {
	sync.Mutex
	at      time.Time
	running bool
	last    []folderSize // nil until measured
}

func measureFolders() []folderSize {
	return []folderSize{
		{backupsLabel, "seg-backups", backupRoot(), backupsSize()},
		{recycleBinLabel, "seg-recycle", recycleBinDir(), recycleBinSize()},
	}
}

// backupsSize adds up the files in -backup-dir, not in folders under it.
func backupsSize() int64 {
	entries, _ := os.ReadDir(backupRoot())
	var n int64
	for _, e := range entries {
		if e.Type().IsRegular() {
			if info, err := e.Info(); err == nil {
				n += info.Size()
			}
		}
	}
	return n
}

// recycleBinSize is close to what the bin holds: the sizes its batches
// recorded for what hasn't been restored, and each one's copy of rows from
// metadata.db.
func recycleBinSize() int64 {
	batches, _ := listRecycleBatches()
	var n int64
	for _, b := range batches {
		if st, err := os.Stat(filepath.Join(b.dir(), recycleDBFile)); err == nil {
			n += st.Size()
		}
		for _, bk := range b.Books {
			if bk.RestoredAt == "" {
				n += bk.Size
			}
		}
		for _, f := range b.Formats {
			if f.RestoredAt == "" {
				n += f.Size
			}
		}
	}
	return n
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
	go func() {
		folders := measureFolders()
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
