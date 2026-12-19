package main

// Metadata and covers of comics (CBZ, CBR) being added to the library, by
// upload or from the watch folder: what the comic's ComicInfo.xml says
// (title, series and number, writers, publisher, summary, year, manga), and
// its first page as the cover.
//
// A comic is hostile input, as any book file: ComicInfo.xml is read only up
// to comicInfoMaxBytes, a page only up to importCoverMaxBytes, a RAR is
// unpacked within the comic reader's limits (comic.go), and names from inside
// the archive are only compared, never used as paths.

import (
	"archive/zip"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/opf"
	"github.com/iotku/CalibreFast/pkg/xml11"
	"github.com/nwaples/rardecode/v2"
)

// comicInfoMaxBytes bounds the ComicInfo.xml read from a comic.
const comicInfoMaxBytes = 1 << 20

// comicInfo is the part of ComicInfo.xml (the Anansi Project's schema, as
// ComicRack and Komga write it) that a library book takes.
type comicInfo struct {
	Title       string `xml:"Title"`
	Series      string `xml:"Series"`
	Number      string `xml:"Number"`
	Summary     string `xml:"Summary"`
	Year        string `xml:"Year"`
	Month       string `xml:"Month"`
	Day         string `xml:"Day"`
	Writer      string `xml:"Writer"`
	Publisher   string `xml:"Publisher"`
	LanguageISO string `xml:"LanguageISO"`
	Manga       string `xml:"Manga"`
}

// comicArchive is what readComicArchive found: ComicInfo.xml's bytes (nil
// without one) and the first page's (nil when only the metadata was asked for).
type comicArchive struct {
	info  []byte
	cover []byte
}

// isComicInfo: the archive's ComicInfo.xml, in any folder and case.
func isComicInfo(name string) bool { return strings.EqualFold(path.Base(name), "ComicInfo.xml") }

// readComicArchive reads a comic's ComicInfo.xml and, with wantCover, its
// first page in name order (naturalLess, as the reader orders them). What
// the file is decides, not its extension (comicKind).
func readComicArchive(p string, wantCover bool) (*comicArchive, error) {
	switch comicKind(p) {
	case "zip":
		return readComicZip(p, wantCover)
	case "rar":
		return readComicRAR(p, wantCover)
	}
	return nil, errNotComic
}

func readComicZip(p string, wantCover bool) (*comicArchive, error) {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := &comicArchive{}
	var info, first *zip.File
	firstName, infoName := "", ""
	for _, f := range zr.File {
		name, ok := comicEntryName(f.Name)
		if !ok || strings.HasSuffix(f.Name, "/") {
			continue
		}
		// The outermost ComicInfo.xml, then the first by name.
		if isComicInfo(name) && (info == nil || strings.Count(name, "/") < strings.Count(infoName, "/")) {
			info, infoName = f, name
		}
		if wantCover && isComicPage(name) && (first == nil || naturalLess(name, firstName)) {
			first, firstName = f, name
		}
	}
	if info != nil {
		if out.info, err = readZipEntry(info, comicInfoMaxBytes); err != nil {
			return nil, fmt.Errorf("ComicInfo.xml: %w", err)
		}
	}
	if first != nil {
		if out.cover, err = readZipEntry(first, importCoverMaxBytes); err != nil {
			return nil, fmt.Errorf("first page: %w", err)
		}
	}
	return out, nil
}

// readZipEntry reads f, refusing more than limit bytes whatever its header says.
func readZipEntry(f *zip.File, limit int64) ([]byte, error) {
	if f.UncompressedSize64 > uint64(limit) {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return readLimited(rc, limit)
}

// readLimited reads r to its end, or fails past limit bytes.
func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	return data, nil
}

// readComicRAR reads a RAR comic in one pass, within repackRAR's limits: a
// page is kept only while it's the first by name so far.
func readComicRAR(p string, wantCover bool) (*comicArchive, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rr, err := rardecode.NewReader(f, rardecode.MaxDictionarySize(comicMaxDictionary))
	if err != nil {
		return nil, err
	}
	out := &comicArchive{}
	firstName, infoName := "", ""
	var total int64
	files := 0
	for {
		h, err := rr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.IsDir {
			continue
		}
		if files++; files > comicMaxEntries+comicMaxSkipped {
			return nil, fmt.Errorf("more than %d files", comicMaxEntries+comicMaxSkipped)
		}
		// Every file is unpacked to reach the next in a solid archive.
		if h.UnKnownSize || h.UnPackedSize < 0 {
			return nil, errors.New("a file of unknown size")
		}
		if total += h.UnPackedSize; total > comicMaxTotalBytes {
			return nil, errors.New("the comic is larger than 2 GB")
		}
		name, ok := comicEntryName(h.Name)
		if !ok {
			continue
		}
		switch {
		case isComicInfo(name) && (out.info == nil || strings.Count(name, "/") < strings.Count(infoName, "/")):
			data, err := readLimited(rr, comicInfoMaxBytes)
			if err != nil {
				return nil, fmt.Errorf("ComicInfo.xml: %w", err)
			}
			out.info, infoName = data, name
		case wantCover && isComicPage(name) && (out.cover == nil || naturalLess(name, firstName)):
			data, err := readLimited(rr, importCoverMaxBytes)
			if err != nil {
				return nil, fmt.Errorf("a page: %w", err)
			}
			out.cover, firstName = data, name
		}
	}
	return out, nil
}

// naturalLess orders names as the comic reader does (naturalCompare in
// web/comic-view.ts): ignoring case, with runs of digits compared as
// numbers ("2.jpg" before "10.jpg"), and byte order last.
func naturalLess(a, b string) bool {
	x, y := strings.ToLower(a), strings.ToLower(b)
	digit := func(s string, i int) bool { return i < len(s) && s[i] >= '0' && s[i] <= '9' }
	i, j := 0, 0
	for i < len(x) && j < len(y) {
		if digit(x, i) && digit(y, j) {
			si, sj := i, j
			for x[si] == '0' && digit(x, si+1) {
				si++
			}
			for y[sj] == '0' && digit(y, sj+1) {
				sj++
			}
			ei, ej := si, sj
			for digit(x, ei) {
				ei++
			}
			for digit(y, ej) {
				ej++
			}
			if ei-si != ej-sj {
				return ei-si < ej-sj
			}
			if n, m := x[si:ei], y[sj:ej]; n != m {
				return n < m
			}
			i, j = ei, ej
			continue
		}
		if x[i] != y[j] {
			return x[i] < y[j]
		}
		i++
		j++
	}
	if d := (len(x) - i) - (len(y) - j); d != 0 {
		return d < 0
	}
	return a < b
}

// extractComicMeta is the metadata in a comic's ComicInfo.xml: none (and no
// error) without one.
func extractComicMeta(p, name, format string) (*UploadedBookMeta, error) {
	meta := &UploadedBookMeta{Format: format, FileName: name}
	a, err := readComicArchive(p, false)
	if err != nil {
		return meta, err
	}
	if a.info == nil {
		return meta, nil
	}
	var ci comicInfo
	if err := xml11.Unmarshal(a.info, &ci); err != nil {
		return meta, fmt.Errorf("ComicInfo.xml: %w", err)
	}
	meta.OPFMetadata = ci.metadata()
	return meta, nil
}

// metadata is ci as a book's metadata.
func (ci *comicInfo) metadata() OPFMetadata {
	var m OPFMetadata
	m.Title = oneLine(ci.Title)
	m.Series = oneLine(ci.Series)
	number := oneLine(ci.Number)
	if m.Series != "" {
		m.SeriesIndex = opf.FileSeriesIndex(number)
		m.SyncSeriesMeta()
	}
	if m.Title == "" && m.Series != "" {
		// As Calibre names a comic without a title.
		m.Title = m.Series
		if number != "" {
			m.Title += " #" + number
		}
	}
	// Writers are a comma-separated list.
	for _, w := range strings.Split(ci.Writer, ",") {
		if w = oneLine(w); w != "" {
			m.Creators = append(m.Creators, w)
		}
	}
	m.Publisher = oneLine(ci.Publisher)
	m.Description = summaryHTML(ci.Summary)
	if y, err := strconv.Atoi(strings.TrimSpace(ci.Year)); err == nil && y > 0 && y < 10000 {
		mo, _ := strconv.Atoi(strings.TrimSpace(ci.Month))
		d, _ := strconv.Atoi(strings.TrimSpace(ci.Day))
		if mo < 1 || mo > 12 {
			mo, d = 1, 1
		}
		if d < 1 || d > 31 {
			d = 1
		}
		m.Date = fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	}
	if lang := oneLine(ci.LanguageISO); lang != "" {
		m.Languages = []string{lang}
	}
	// "Yes" or "YesAndRightToLeft": a tag isMangaBook knows.
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(ci.Manga)), "yes") {
		m.Subjects = []string{"Manga"}
	}
	return m
}

// oneLine is s with its runs of white space made single spaces.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// summaryHTML is ComicInfo's plain-text summary as a description: escaped,
// a paragraph per blank-line-separated block.
func summaryHTML(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n")
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, p := range strings.Split(s, "\n\n") {
		if p = strings.TrimSpace(p); p != "" {
			b.WriteString("<p>" + strings.ReplaceAll(html.EscapeString(p), "\n", "<br>") + "</p>")
		}
	}
	return b.String()
}

// readComicCover is a comic's first page, as it is in the archive.
func readComicCover(p string) ([]byte, error) {
	a, err := readComicArchive(p, true)
	if err != nil {
		return nil, err
	}
	if a.cover == nil {
		return nil, errors.New("no pages")
	}
	return a.cover, nil
}

// comicUploadCover writes the first page of the first comic among files as
// a cover.jpg in a temporary file, for addBook: its path, or "" (with
// nothing to remove) when there's none. An uploaded EPUB, PDF or Kindle
// file's cover is picked in the browser after the upload (cover-picker.ts),
// which can't read comics.
func comicUploadCover(files []stagedBookFile) string {
	for _, f := range files {
		if !isComicFormat(strings.ToLower(f.Ext)) {
			continue
		}
		data, err := readComicCover(f.Path)
		if err == nil {
			data, err = coverJPEG(data)
		}
		if err != nil {
			slog.Error("upload: no cover from", "name", logsafe.Text(f.Name), "err", logsafe.Text(err))
			continue
		}
		tmp, err := os.CreateTemp("", "calibrefast-cover-*.jpg")
		if err != nil {
			slog.Error("upload: cover", "err", logsafe.Text(err))
			return ""
		}
		_, err = tmp.Write(data)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(tmp.Name())
			slog.Error("upload: cover", "err", logsafe.Text(err))
			return ""
		}
		return tmp.Name()
	}
	return ""
}
