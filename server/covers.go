package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"image"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iotku/CalibreFast/pkg/imageutil"
	"github.com/iotku/CalibreFast/pkg/logsafe"
)

var uuidPathIndex stringMap[string] // uuid -> relative path to book dir
var modTimeCache stringMap[string]  // uuid -> last modified time of book from calibre database, used for cache-busting cover.jpg and cover-thumb.jpg
// noCover: uuid -> struct{}, books whose cover.jpg wasn't there when a
// thumbnail was asked for. Cleared by coverChanged and catalogChanged.
var noCover sync.Map

var formatCache sync.Map // map[string][]string uuid -> list of formats and their paths relative to the baseDir

// imageSem bounds cover-thumb requests in progress, across all clients: one
// per core, since generating a thumbnail is CPU-bound (~80 ms and ~30 MB for
// a typical cover). GOMAXPROCS is the core count, or the container's CPU
// limit when it's lower.
var imageSem = make(chan struct{}, runtime.GOMAXPROCS(0))

func coverHandler(w http.ResponseWriter, r *http.Request) {
	// uuid comes from URL: /cover/{uuid}
	uuid := filepath.Base(r.URL.Path)

	if uuid == "" {
		http.Error(w, "missing uuid", http.StatusBadRequest)
		return
	}

	bookPath, err := resolveBookPath(uuid)
	if err != nil {
		http.Error(w, "book not found", http.StatusNotFound)
		return
	}

	// Build safe path
	coverPath := filepath.Join(baseDir, bookPath, "cover.jpg")

	// prevent path traversal escape (extra safety)
	coverPath, err = filepath.Abs(coverPath)
	if err != nil {
		http.Error(w, "invalid path", 500)
		return
	}

	// ensure file exists
	f, err := libraryOpen(coverPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func(f *os.File) {
		logErr(f.Close(), "failed to close cover.jpg at "+coverPath)
	}(f)

	w.Header().Set("Cache-Control", "no-cache, must-revalidate")
	w.Header().Set("Content-Type", "image/jpeg")

	http.ServeContent(w, r, "cover.jpg", fileModTime(f), f)
}

var uuidComponentRe = regexp.MustCompile(`^[a-fA-F0-9-]+$`)

func isSafeUUIDComponent(s string) bool {
	if s == "" {
		return false
	}
	if strings.Contains(s, "/") || strings.Contains(s, "\\") || strings.Contains(s, "..") {
		return false
	}
	return uuidComponentRe.MatchString(s)
}

func ensureDir(path string) error {
	return os.MkdirAll(filepath.Dir(path), 0755)
}

// bookCoverStamp loads the modification timestamp (shared coverStamp format) from cache
// OR fallsbacks to os.stat if modTimeCache can't find the uuid
func bookCoverStamp(uuid string) (string, error) {
	// Prefer Calibre's cached modification timestamp.
	if lastModified, ok := modTimeCache.Load(uuid); ok {
		if stamp := coverStamp(lastModified); stamp != "" {
			return stamp, nil
		}
	}

	// Fallback: resolve the original cover's modification time.
	path, err := resolveBookPath(uuid)
	if err != nil {
		return "", err
	}

	origPath := filepath.Join(baseDir, path, "cover.jpg")
	info, err := libraryStat(origPath)
	if err != nil {
		return "", err
	}

	return info.ModTime().UTC().Format("20060102150405"), nil
}

func coverThumbHandler(w http.ResponseWriter, r *http.Request) {
	uuid := strings.TrimPrefix(r.URL.Path, "/cover-thumb/")
	if !isSafeUUIDComponent(uuid) {
		http.Error(w, "invalid cover id", http.StatusBadRequest)
		return
	}
	size := thumb1x
	if r.URL.Query().Get("s") == "2" {
		size = thumb2x
		lastThumb2x.Store(time.Now().UnixNano())
	}
	defer thumbRequestStarted()()

	ctx := r.Context()

	// Fast path: serve cached thumbnails without waiting for imageSem.
	if data, ok := readCachedThumb(uuid, size); ok {
		writeThumb(w, data, true)
		return
	}
	// No 2x yet: the 1x, if there is one, at once, and the 2x made later.
	if size == thumb2x && serveThumb1xFor2x(w, uuid) {
		return
	}
	// A book already found to have no cover isn't looked for again on the
	// library (which may be slow storage) until its cover or entry changes.
	if _, missing := noCover.Load(uuid); missing {
		noThumb(w, r)
		return
	}

	select {
	case imageSem <- struct{}{}:

	// A request the browser cancels (a cover scrolled away) stops before the
	// next expensive step and leaves its thumbnail to the idle-time backlog.
	case <-ctx.Done():
		backlogThumb(uuid, size)
		return
	}
	defer func() { <-imageSem }()

	// Another request may have generated the thumbnail while we waited.
	if data, ok := readCachedThumb(uuid, size); ok {
		writeThumb(w, data, true)
		return
	}

	data, _, err := loadThumb(uuid, size, ctx.Err)
	switch {
	case errors.Is(err, context.Canceled):
		backlogThumb(uuid, size)
	case err != nil:
		if errors.Is(err, fs.ErrNotExist) {
			noCover.Store(uuid, struct{}{})
			noThumb(w, r)
			return
		}
		http.NotFound(w, r)
	default:
		writeThumb(w, data, false)
	}
}

// loadThumb returns the book's cached thumbnail at size, first making it if
// it's missing or older than cover.jpg. abort is checked before each expensive
// step (reading and decoding the cover, scaling, encoding); its error stops
// the work and is returned.
func loadThumb(uuid string, size thumbSize, abort func() error) (data []byte, cacheHit bool, err error) {
	path, err := resolveBookPath(uuid)
	if err != nil {
		return nil, false, err
	}
	origPath := filepath.Join(baseDir, path, "cover.jpg")
	origStat, err := libraryStat(origPath)
	if err != nil {
		return nil, false, err
	}

	stamp, err := bookCoverStamp(uuid)
	if err != nil {
		return nil, false, err
	}

	thumbPath := thumbCachePath(uuid, stamp, size)
	if thumbStat, err := os.Stat(thumbPath); err == nil && !thumbStat.ModTime().Before(origStat.ModTime()) {
		if data, err := os.ReadFile(thumbPath); err == nil {
			return data, true, nil
		}
	}

	if err := abort(); err != nil {
		return nil, false, err
	}
	made := time.Now()
	orig, err := libraryReadFile(origPath)
	if err != nil {
		return nil, false, err
	}
	if data, err = imageutil.Thumb(orig, size.width(), thumbQuality, abort); err != nil {
		return nil, false, err
	}
	noteThumbMade(time.Since(made)) // health.go

	// The thumbnail takes the cover's modification time: it's stale once the
	// cover is newer.
	if err := writeThumbFile(thumbPath, data, origStat.ModTime()); err != nil {
		slog.Error("cover-thumb: failed to write thumbnail", "thumb_path", logsafe.Text(thumbPath), "err", logsafe.Text(err))
	}
	return data, false, nil
}

// writeThumbFile writes a thumbnail under a temporary name and renames it
// into place, so nobody reads half a file: not this server's requests, nor
// another process making thumbnails at the same time (-build-thumbnails).
func writeThumbFile(path string, data []byte, modTime time.Time) error {
	if err := ensureDir(path); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".thumb-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, 0o644)
	}
	if err == nil {
		_ = os.Chtimes(tmp, modTime, modTime)
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// thumbCached: the book's thumbnail at size for its current cover is in the
// cache (a stat, nothing read).
func thumbCached(uuid string, size thumbSize) bool {
	stamp, err := bookCoverStamp(uuid)
	if err != nil {
		return false
	}
	_, err = os.Stat(thumbCachePath(uuid, stamp, size))
	return err == nil
}

// thumbFallbackMaxAge: how long a browser keeps the 1x sent for a 2x that
// isn't made yet (serveThumb1xFor2x), so it asks again on a later view.
const thumbFallbackMaxAge = 60

// serveThumb1xFor2x answers a request for a 2x thumbnail that isn't cached
// with the 1x, when that one is, rather than making the 2x while the cover
// waits (reading cover.jpg from a library that may be on a slow disk). The
// 2x goes to the backlog; the browser keeps the 1x only briefly and gets
// the 2x on a later view. A 1x narrower than thumbWidth is the whole cover:
// the 2x would be the same, so it's sent to be kept like any thumbnail.
// false: no 1x either, and the caller makes the 2x now.
func serveThumb1xFor2x(w http.ResponseWriter, uuid string) bool {
	data, ok := readCachedThumb(uuid, thumb1x)
	if !ok {
		return false
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width < thumbWidth {
		writeThumb(w, data, true)
		return true
	}
	backlogThumb(uuid, thumb2x)
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(thumbFallbackMaxAge))
	w.Header().Set("X-Cache-Hit", "fallback")
	_, _ = w.Write(data)
	return true
}

// thumbSize is which of a cover's two thumbnails: 1x for most screens, 2x
// (?s=2, asked for by web/utils.ts coverUrl on high-density screens).
type thumbSize int

const (
	thumb1x thumbSize = iota
	thumb2x
)

// Thumbnails only need to look good at cover-card sizes (scales.css
// --cover-*: at most 280 CSS px, Large on a window 2880px wide). 400px
// covers that on a screen up to 1.5 device pixels per CSS pixel; 600px on
// a 2x screen. The full cover is shown in the book popup.
const (
	thumbWidth   = 400
	thumb2xWidth = 600
	thumbQuality = 80
)

// width is the thumbnail's width in pixels (a narrower cover is kept as it is).
func (s thumbSize) width() int {
	if s == thumb2x {
		return thumb2xWidth
	}
	return thumbWidth
}

// thumbCacheDir is where the thumbnails are.
func thumbCacheDir() string { return filepath.Join(cacheDir, "covers", "thumb") }

// thumbCachePath is the cached thumbnail for a book. Once we're production ready,
// consider changing the path name (e.g. thumb-v2) to ensure fresh generation
func thumbCachePath(uuid, stamp string, size thumbSize) string {
	name := uuid + "-" + stamp
	if size == thumb2x {
		name += "@2x"
	}
	return filepath.Join(thumbCacheDir(), name+".jpg")
}

// thumb2xCookie is set ("1") by web/utils.ts on a screen where coverUrl asks
// for the 2x thumbnail, so the pages the server draws (the book popup, the
// list's details pane) ask for the same one and reuse what the grid loaded.
const thumb2xCookie = "cf-thumb2x"

func wantsThumb2x(r *http.Request) bool { return cookieIs(r, thumb2xCookie, "1") }

// thumbSrc is a book's thumbnail URL as web/utils.ts coverUrl makes it, so
// the browser has it cached: modTime is the grid's ?t= stamp ("" for none).
func thumbSrc(uuid, modTime string, hi bool) string {
	src, sep := "/cover-thumb/"+url.PathEscape(uuid), "?"
	if modTime != "" {
		src, sep = src+"?t="+url.QueryEscape(modTime), "&"
	}
	if hi {
		src += sep + "s=2"
	}
	return src
}

// removeThumbs deletes a book's cached thumbnails (both sizes) for the cover
// stamp, when the cover changes. A thumbnail that isn't there is no error.
func removeThumbs(uuid, stamp string) error {
	var first error
	for _, size := range []thumbSize{thumb1x, thumb2x} {
		if err := os.Remove(thumbCachePath(uuid, stamp, size)); err != nil && !os.IsNotExist(err) && first == nil {
			first = err
		}
	}
	return first
}

// readCachedThumb returns the cached thumbnail for the book's current cover
// version without requiring the image generation semaphore. It uses Calibre's
// cached modification timestamp, falling back to the filesystem if unavailable.
func readCachedThumb(uuid string, size thumbSize) ([]byte, bool) {
	stamp, err := bookCoverStamp(uuid)
	if err != nil {
		return nil, false
	}

	data, err := os.ReadFile(thumbCachePath(uuid, stamp, size))
	return data, err == nil
}

func writeThumb(w http.ResponseWriter, data []byte, cacheHit bool) {
	w.Header().Set("Content-Type", http.DetectContentType(data)) // the original may be served as-is (not always JPEG)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Cache-Hit", strconv.FormatBool(cacheHit))
	_, _ = w.Write(data)
}

// noThumb answers for a book without a cover. The browser keeps the answer
// for a day, so a coverless card costs one request per day rather than one
// per view (or several on one page, where the book shows in more than one
// row). The URL carries the book's last_modified stamp, which a new cover
// changes, so the cover shows at once when one is added. A day, not a year:
// a library on a network mount that was briefly missing would otherwise
// leave covers blank for good.
func noThumb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.NotFound(w, r)
}

// coverChanged records a new cover.jpg in metadata.db, as Calibre does: the
// book has a cover and was modified now. It answers the book's
// last_modified before and after ("" if it couldn't be written), for an
// editor that's open to move its own on only if it was the one before
// (foreign_writes.go).
func coverChanged(uuid string) (prev, now string) {
	noCover.Delete(uuid)
	if err := func() error {
		tx, err := calibreDB.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var id int64
		var old sql.NullString
		where, args := bookWhere(uuid) // by id where known: by uuid it reads the whole table
		err = tx.QueryRow(`SELECT b.id, CAST(b.last_modified AS TEXT) FROM books b WHERE `+where, args...).Scan(&id, &old)
		if errors.Is(err, sql.ErrNoRows) && len(args) > 1 { // a hint gone stale
			err = tx.QueryRow(`SELECT id, CAST(last_modified AS TEXT) FROM books WHERE uuid = ?`, uuid).Scan(&id, &old)
		}
		if err != nil {
			return err
		}
		stamp := calibreDateTime(time.Now())
		if _, err := tx.Exec(`UPDATE books SET has_cover = 1, last_modified = ? WHERE id = ?`, stamp, id); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		prev, now = old.String, stamp
		return nil
	}(); err != nil {
		slog.Error("cover: failed to update metadata.db", "uuid", logsafe.Text(uuid), "err", logsafe.Text(err))
	}
	reportedCoverChanged(uuid)
	catalogChanged(uuid)
	// The page files carry the cover's stamp: the grid, Discover and
	// Shuffle ask for the new cover, not the one browsers cached.
	refreshPagesFor(uuid)
	return prev, now
}
