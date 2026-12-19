package main

// Reading comics (CBZ, CBR) in the comic reader (/read-comic?uuid=…&format=cbz,
// web/reader-comic.ts).
//
// GET /book/comic/{uuid}/{format} is the book's comic as a zip (and
// GET /import/{id}/comic/{format} a waiting book's, for the import review), which the
// reader opens in the browser a page at a time (web/epub-source.ts reads zip
// files by HTTP Range): a CBZ as it is, and a CBR (a RAR archive) repacked
// as a zip of its pictures, made once and kept in the cache folder as
// convert_read.go keeps converted Kindle books. Files are often misnamed (a
// .cbr that is really a zip, or the other way round), so what a file is
// decides, not its extension. Nothing from inside a comic is served by our
// origin: the browser unzips it and shows its pictures from blob: URLs.
//
// A comic's place is its page number, as a PDF's. It isn't shared with
// KOReader (whose page list for an archive may differ from ours) or sent to
// Hardcover (a comic's pages aren't an edition's): noteReading, progress.go.

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/nwaples/rardecode/v2"
)

// comicFormats: the formats the comic reader opens.
var comicFormats = []string{"cbz", "cbr"}

func isComicFormat(f string) bool {
	for _, c := range comicFormats {
		if f == c {
			return true
		}
	}
	return false
}

// comicImageExts: the pictures a comic's pages can be, as browsers show them
// (web/comic-source.ts takes the same).
var comicImageExts = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".avif": true, ".bmp": true}

// isComicPage reports whether a file in a comic's archive is a page: a
// picture, not in a folder of macOS's metadata ("__MACOSX/") or hidden.
func isComicPage(name string) bool {
	if !comicImageExts[strings.ToLower(path.Ext(name))] {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") || part == "__MACOSX" {
			return false
		}
	}
	return true
}

// comicMaxTotalBytes: the most a RAR repacked as a zip may unpack, pages and
// skipped files together (a variable for tests).
var comicMaxTotalBytes int64 = 2<<30 - 1

// Limits on a RAR repacked as a zip: what the browser's reader takes (a
// picture up to 64 MB, as web/epub-source.ts's MAX_ENTRY), and few enough
// pages and bytes that the zip needs no ZIP64, which it doesn't read.
const (
	comicMaxEntry   = 64 << 20
	comicMaxEntries = 20000
	// Everything else in the archive, skipped: in a solid RAR each must still
	// be unpacked to reach the next, so it counts towards comicMaxTotal too.
	comicMaxSkipped = 20000
	// RAR's decoder allocates its dictionary as the archive says: comics
	// are packed with far smaller ones (RAR 5's default is 32 MB).
	comicMaxDictionary = 256 << 20
)

var errNotComic = errors.New("not a zip or RAR archive")

// comicKind is "zip" or "rar" by the file's first bytes, or "".
func comicKind(file string) string {
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	head := make([]byte, 8)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x05\x06")):
		return "zip"
	case bytes.HasPrefix(head, []byte("Rar!\x1a\x07")):
		return "rar"
	}
	return ""
}

func comicHandler(w http.ResponseWriter, r *http.Request) {
	uuid := r.PathValue("uuid")
	format := strings.ToLower(r.PathValue("format"))
	if !isSafeUUIDComponent(uuid) || !isComicFormat(format) {
		http.NotFound(w, r)
		return
	}
	src, err := bookFilePath(uuid, format)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	serveComicZip(w, r, uuid, format, src)
}

// importComicHandler: a waiting book's comic as a zip, for the import
// review's Show Book (/read-comic?import=…).
func importComicHandler(w http.ResponseWriter, r *http.Request) {
	it := importFromRequest(w, r)
	if it == nil {
		return
	}
	format := strings.ToLower(r.PathValue("format"))
	if !isComicFormat(format) {
		http.NotFound(w, r)
		return
	}
	for _, f := range it.Files {
		if f.Format == format {
			// Cached under "import-<id>", apart from library books' uuids.
			serveComicZip(w, r, "import-"+it.ID, format, filepath.Join(imports.itemDir(it.ID), f.Name))
			return
		}
	}
	http.NotFound(w, r)
}

// serveComicZip answers with src as a zip (comicZip), a RAR's repacked
// copy cached under ref (the book's uuid, or "import-" and the item's id).
func serveComicZip(w http.ResponseWriter, r *http.Request, ref, format, src string) {
	file, err := comicZip(ref, format, src)
	switch {
	case errors.Is(err, rardecode.ErrArchiveEncrypted), errors.Is(err, rardecode.ErrArchivedFileEncrypted):
		http.Error(w, "this comic is password-protected and can't be read here", http.StatusUnprocessableEntity)
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "comic", "book", logsafe.Text(ref), "format", logsafe.Text(format), "err", logsafe.Text(err)) // names from inside the archive
		http.Error(w, "this comic's file couldn't be opened for reading", http.StatusUnprocessableEntity)
		return
	}
	name := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src)) + ".cbz"
	w.Header().Set("Content-Type", "application/vnd.comicbook+zip")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, file) // Range and If-Range, as /download
}

// comicZip is the path of a comic as a zip: the file itself, or its RAR
// repacked (cached under uuid and format).
func comicZip(uuid, format, src string) (string, error) {
	switch comicKind(src) {
	case "zip":
		return src, nil
	case "rar":
		return repackedComic(uuid, format, src)
	}
	return "", errNotComic
}

// repackVersion names the cached zips: raise it when repacking changes.
const repackVersion = 1

var repackMu sync.Mutex

// repackedComic is the path of a RAR comic repacked as a zip, repacking it
// unless a copy of the file as it is now is in the cache.
func repackedComic(uuid, format, src string) (string, error) {
	fi, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	dir := convertedDir()
	prefix := uuid + "." + format + "."
	dst := filepath.Join(dir, fmt.Sprintf("%s%d-%d-r%d.cbz", prefix, fi.Size(), fi.ModTime().UnixNano(), repackVersion))
	if _, err := os.Stat(dst); err == nil {
		return dst, nil
	}
	repackMu.Lock()
	defer repackMu.Unlock()
	if _, err := os.Stat(dst); err == nil {
		return dst, nil // made while this waited
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".repack-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) // after the rename, nothing
	if err := repackRAR(src, tmp); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return "", err
	}
	// Copies of the file as it was, or made by an older version.
	old, _ := filepath.Glob(filepath.Join(dir, prefix+"*.cbz"))
	for _, o := range old {
		if o != dst {
			_ = os.Remove(o)
		}
	}
	return dst, nil
}

// repackRAR writes the pages of a RAR comic (and its ComicInfo.xml) to out
// as a zip, stored: pictures are compressed already.
func repackRAR(src string, out io.Writer) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	rr, err := rardecode.NewReader(f, rardecode.MaxDictionarySize(comicMaxDictionary))
	if err != nil {
		return err
	}
	zw := zip.NewWriter(out)
	var total int64
	entries, skipped := 0, 0
	seen := map[string]bool{}
	for {
		h, err := rr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name, ok := comicEntryName(h.Name)
		if h.IsDir || !ok || seen[name] || !(isComicPage(name) || strings.EqualFold(path.Base(name), "ComicInfo.xml")) {
			// Unpacking these is the price of the next entry in a solid
			// archive: bounded like the pages, by what they say they hold.
			if !h.IsDir {
				if skipped++; skipped > comicMaxSkipped {
					return fmt.Errorf("more than %d files that aren't pages", comicMaxSkipped)
				}
				if h.UnKnownSize || h.UnPackedSize < 0 {
					return errors.New("a file of unknown size")
				}
				if total += h.UnPackedSize; total > comicMaxTotalBytes {
					return errors.New("the comic is larger than 2 GB")
				}
			}
			continue
		}
		if entries++; entries > comicMaxEntries {
			return fmt.Errorf("more than %d pages", comicMaxEntries)
		}
		seen[name] = true
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: h.ModificationTime})
		if err != nil {
			return err
		}
		// One byte past the limit tells a page too large from one just large enough.
		n, err := io.Copy(w, io.LimitReader(rr, comicMaxEntry+1))
		if err != nil {
			return err
		}
		if n > comicMaxEntry {
			return fmt.Errorf("%s is larger than %d MB", name, comicMaxEntry>>20)
		}
		if total += n; total > comicMaxTotalBytes {
			return errors.New("the comic is larger than 2 GB")
		}
	}
	if entries == 0 {
		return errors.New("no pages")
	}
	return zw.Close()
}

// comicEntryName is a name from an archive, cleaned for the zip: relative,
// with "/" between folders and nothing that climbs out ("..").
func comicEntryName(name string) (string, bool) {
	name = strings.ReplaceAll(name, "\\", "/")
	if name == "" || strings.ContainsRune(name, 0) {
		return "", false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", false
		}
	}
	clean := path.Clean("/" + name)[1:]
	return clean, clean != ""
}

// comicPageCounts caches page counts by file, while the file is unchanged.
var comicPageCounts = struct {
	sync.Mutex
	m map[string]pageCount
}{m: map[string]pageCount{}}

// comicPageCount is the number of pages in a book's comic, or 0 if unknown:
// counted in a zip's directory, or a RAR's copy repacked for reading (none
// is made here).
func comicPageCount(uuid, format string) int {
	src, err := bookFilePath(uuid, format)
	if err != nil {
		return 0
	}
	fi, err := os.Stat(src)
	if err != nil {
		return 0
	}
	comicPageCounts.Lock()
	c, ok := comicPageCounts.m[src]
	comicPageCounts.Unlock()
	if ok && c.size == fi.Size() && c.mtime == fi.ModTime().UnixNano() {
		return c.pages
	}
	file := src
	switch comicKind(src) {
	case "zip":
	case "rar":
		file = filepath.Join(convertedDir(), fmt.Sprintf("%s.%s.%d-%d-r%d.cbz", uuid, format, fi.Size(), fi.ModTime().UnixNano(), repackVersion))
		if _, err := os.Stat(file); err != nil {
			return 0 // not read here yet: not counted, and not cached
		}
	default:
		return 0
	}
	zr, err := zip.OpenReader(file)
	if err != nil {
		return 0
	}
	defer zr.Close()
	c = pageCount{size: fi.Size(), mtime: fi.ModTime().UnixNano()}
	seen := map[string]bool{}
	for _, f := range zr.File {
		// As the reader lists them (web/epub-source.ts): no leading "/", the
		// first of any name given twice.
		name := strings.TrimLeft(f.Name, "/")
		if strings.HasSuffix(name, "/") || seen[name] {
			continue
		}
		seen[name] = true
		if isComicPage(name) {
			c.pages++
		}
	}
	comicPageCounts.Lock()
	comicPageCounts.m[src] = c
	comicPageCounts.Unlock()
	return c.pages
}

// isMangaBook reports whether a book is tagged as manga ("Manga",
// "Manga - Shonen", …): the comic reader then opens it right to left, until
// the reader chooses otherwise for it.
func isMangaBook(uuid string) bool {
	c := currentCatalog()
	b, ok := c.lookup(uuid)
	if !ok {
		return false
	}
	for _, id := range b.TagIDs {
		if strings.HasPrefix(strings.ToLower(c.tagNames[id]), "manga") {
			return true
		}
	}
	return false
}
