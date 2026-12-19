package main

// -build-thumbnails: make every cover thumbnail the cache doesn't have yet,
// then exit. The server only makes a thumbnail when someone first asks for
// it (or, when idle, ones it knows are coming: thumb_backlog.go), so a large
// library starts with most of them missing; this makes them all at once,
// ahead of time. Safe while the server runs: thumbnails are written whole
// (writeThumbFile), and either side finding one already there uses it.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"io/fs"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

type thumbBuildCounts struct {
	made, had, noCover, failed atomic.Int64 // books
	thumbs, bytes              atomic.Int64 // thumbnails made, and their size
}

// buildThumbnails makes the missing thumbnails of every book that has a
// cover, a few at a time (one per core). Stopping ctx stops it between
// thumbnails; what's made is kept.
func buildThumbnails(ctx context.Context, out io.Writer) error {
	rows, err := calibreDB.QueryContext(ctx, `SELECT uuid, path, last_modified FROM books WHERE has_cover = 1`)
	if err != nil {
		return err
	}
	var uuids []string
	for rows.Next() {
		var uuid, path, lastModified string
		if err := rows.Scan(&uuid, &path, &lastModified); err != nil {
			continue
		}
		// What the catalog keeps for each book, so loadThumb needn't ask metadata.db.
		uuidPathIndex.Store(uuid, path)
		modTimeCache.Store(uuid, coverStamp(lastModified))
		uuids = append(uuids, uuid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	dir, _ := filepath.Abs(filepath.Join(cacheDir, "covers", "thumb"))
	fmt.Fprintf(out, "%d books with a cover; thumbnails go in %s\n", len(uuids), dir)
	var n thumbBuildCounts
	start := time.Now()
	progress := func() {
		done := n.made.Load() + n.had.Load() + n.noCover.Load() + n.failed.Load()
		fmt.Fprintf(out, "%d/%d: %d made, %d already there, %d without cover.jpg, %d failed (%s)\n",
			done, len(uuids), n.made.Load(), n.had.Load(), n.noCover.Load(), n.failed.Load(), time.Since(start).Round(time.Second))
	}

	jobs := make(chan string)
	var wg sync.WaitGroup
	var outMu sync.Mutex
	for range runtime.GOMAXPROCS(0) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for uuid := range jobs {
				switch made, err := buildBookThumbs(ctx, uuid, &n.bytes); {
				case errors.Is(err, context.Canceled):
					continue
				case errors.Is(err, fs.ErrNotExist):
					n.noCover.Add(1)
				case err != nil:
					n.failed.Add(1)
					outMu.Lock()
					fmt.Fprintf(out, "%s: %v\n", uuid, err)
					outMu.Unlock()
				case made > 0:
					n.made.Add(1)
					n.thumbs.Add(int64(made))
				default:
					n.had.Add(1)
				}
				if done := n.made.Load() + n.had.Load() + n.noCover.Load() + n.failed.Load(); done%1000 == 0 {
					outMu.Lock()
					progress()
					outMu.Unlock()
				}
			}
		}()
	}
feed:
	for _, uuid := range uuids {
		select {
		case jobs <- uuid:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()

	progress()
	if made := n.thumbs.Load(); made > 0 {
		fmt.Fprintf(out, "made %d thumbnails, %.1f MB\n", made, float64(n.bytes.Load())/(1<<20))
	}
	return ctx.Err()
}

// buildBookThumbs makes whichever of the book's 1x and 2x thumbnails are
// missing, and says how many it made. The 2x is left out when the 1x is the
// whole cover (narrower than thumbWidth): the 2x would be the same, and
// serveThumb1xFor2x sends the 1x for it.
func buildBookThumbs(ctx context.Context, uuid string, bytesMade *atomic.Int64) (made int, err error) {
	build := func(size thumbSize) ([]byte, error) {
		data, hit, err := loadThumb(uuid, size, ctx.Err)
		if err == nil && !hit {
			made++
			bytesMade.Add(int64(len(data)))
		}
		return data, err
	}
	var data1x []byte
	if !thumbCached(uuid, thumb1x) {
		if data1x, err = build(thumb1x); err != nil {
			return made, err
		}
	}
	if thumbCached(uuid, thumb2x) {
		return made, nil
	}
	if data1x == nil {
		data1x, _ = readCachedThumb(uuid, thumb1x)
	}
	if thumbIsWholeCover(data1x) {
		return made, nil
	}
	_, err = build(thumb2x)
	return made, err
}

// thumbIsWholeCover: a 1x thumbnail narrower than thumbWidth is the cover at
// its own size, so a 2x would be no sharper.
func thumbIsWholeCover(data []byte) bool {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	return err == nil && cfg.Width < thumbWidth
}
