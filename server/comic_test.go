package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// tinyJPEG is enough of a JPEG for the server: it only looks at names.
var tinyJPEG = []byte("\xff\xd8\xff\xe0 not really a picture")

// makeRAR writes a RAR 4 archive with the files stored (not compressed), as
// the rar tool does with -m0: enough to test reading one without it.
func makeRAR(t *testing.T, files [][2]string) []byte {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("Rar!\x1a\x07\x00") // marker block
	block := func(typ byte, flags uint16, body []byte) {
		head := []byte{typ, byte(flags), byte(flags >> 8), 0, 0}
		binary.LittleEndian.PutUint16(head[3:], uint16(2+len(head)+len(body)))
		crc := crc32.ChecksumIEEE(append(head, body...))
		_ = binary.Write(&b, binary.LittleEndian, uint16(crc))
		b.Write(head)
		b.Write(body)
	}
	block(0x73, 0, make([]byte, 6)) // archive header
	for _, f := range files {
		name, data := f[0], f[1]
		var h bytes.Buffer
		le := func(v any) { _ = binary.Write(&h, binary.LittleEndian, v) }
		le(uint32(len(data)))                // packed size
		le(uint32(len(data)))                // unpacked size
		h.WriteByte(2)                       // host OS: Windows
		le(crc32.ChecksumIEEE([]byte(data))) // file CRC
		le(uint32(0x5a210000))               // DOS time
		h.WriteByte(20)                      // version to unpack
		h.WriteByte(0x30)                    // method: store
		le(uint16(len(name)))                // name size
		le(uint32(0x20))                     // attributes: archive
		h.WriteString(name)
		block(0x74, 0x8000, h.Bytes()) // file header, with data after it
		b.WriteString(data)
	}
	block(0x7b, 0x4000, nil) // end of archive
	return b.Bytes()
}

func zipNames(t *testing.T, file string) []string {
	t.Helper()
	zr, err := zip.OpenReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var names []string
	for _, f := range zr.File {
		if f.Method != zip.Store {
			t.Errorf("%s is compressed", f.Name)
		}
		names = append(names, f.Name)
	}
	return names
}

// A CBR is repacked as a zip of its pages and ComicInfo.xml: nothing else,
// and no name that climbs out of the archive.
func TestRepackRAR(t *testing.T) {
	rar := makeRAR(t, [][2]string{
		{`Chapter 1\2.jpg`, string(tinyJPEG)},
		{"Chapter 1/10.jpg", string(tinyJPEG)},
		{"ComicInfo.xml", "<ComicInfo><Manga>YesAndRightToLeft</Manga></ComicInfo>"},
		{"../escape.jpg", string(tinyJPEG)},
		{"notes.txt", "not a page"},
		{"__MACOSX/._1.jpg", "metadata"},
		{"Chapter 1/2.jpg", "a second copy of the same name"},
		{"Chapter 1/ComicInfo.xml", "<ComicInfo/>"},
	})
	src := filepath.Join(t.TempDir(), "comic.cbr")
	if err := os.WriteFile(src, rar, 0o644); err != nil {
		t.Fatal(err)
	}
	if k := comicKind(src); k != "rar" {
		t.Fatalf("kind %q", k)
	}
	out := filepath.Join(t.TempDir(), "out.cbz")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := repackRAR(src, f); err != nil {
		t.Fatal(err)
	}
	f.Close()
	got := zipNames(t, out)
	want := []string{"Chapter 1/2.jpg", "Chapter 1/10.jpg", "ComicInfo.xml", "Chapter 1/ComicInfo.xml"}
	if !slices.Equal(got, want) {
		t.Errorf("repacked %q, want %q", got, want)
	}

	// No pages: refused.
	empty := filepath.Join(t.TempDir(), "empty.cbr")
	_ = os.WriteFile(empty, makeRAR(t, [][2]string{{"readme.txt", "hi"}}), 0o644)
	if err := repackRAR(empty, &bytes.Buffer{}); err == nil {
		t.Error("an archive without pages was repacked")
	}
}

func TestComicEntryName(t *testing.T) {
	for in, want := range map[string]string{
		"a/b.jpg":        "a/b.jpg",
		`a\b.jpg`:        "a/b.jpg",
		"/abs/b.jpg":     "abs/b.jpg",
		"a/./b.jpg":      "a/b.jpg",
		"../b.jpg":       "",
		"a/../../b.jpg":  "",
		"a/b.jpg\x00.sh": "",
		"":               "",
	} {
		got, ok := comicEntryName(in)
		if got != want || ok != (want != "") {
			t.Errorf("comicEntryName(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for name, page := range map[string]bool{
		"001.jpg": true, "a/B.PNG": true, "x.webp": true, "ComicInfo.xml": false,
		"__MACOSX/a.jpg": false, ".hidden/a.jpg": false, "a/._b.jpg": false, "cover.svg": false,
	} {
		if isComicPage(name) != page {
			t.Errorf("isComicPage(%q) = %v", name, !page)
		}
	}
}

// /book/comic serves a CBZ as it is and a CBR repacked as a zip (made once,
// in the cache), whatever their extensions say; anything else is refused.
func TestComicHandler(t *testing.T) {
	u, books := setupLibraryAndUser(t, 4)
	origCache := cacheDir
	cacheDir = t.TempDir()
	t.Cleanup(func() { cacheDir = origCache })

	var cbz bytes.Buffer
	zw := zip.NewWriter(&cbz)
	for _, n := range []string{"1.jpg", "2.jpg", "3.png"} {
		w, _ := zw.Create(n)
		_, _ = w.Write(tinyJPEG)
	}
	_ = zw.Close()
	rar := makeRAR(t, [][2]string{{"1.jpg", string(tinyJPEG)}, {"2.jpg", string(tinyJPEG)}})

	put := func(uuid, name string, data []byte) {
		path, _ := resolveBookPath(uuid)
		dir := filepath.Join(baseDir, path)
		_ = os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		formatCache.Delete(uuid)
		t.Cleanup(func() { formatCache.Delete(uuid) })
	}
	put(books[0], "Comic.cbz", cbz.Bytes())
	put(books[1], "Comic.cbr", rar)
	put(books[2], "Comic.cbr", cbz.Bytes()) // a zip named .cbr
	put(books[3], "Comic.cbz", []byte("neither zip nor rar"))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /book/comic/{uuid}/{format}", requireReader(comicHandler))

	rec := call(t, mux, u, "GET", "/book/comic/"+books[0]+"/cbz", "")
	if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), cbz.Bytes()) {
		t.Fatalf("CBZ: %d", rec.Code)
	}
	h := rec.Header()
	if h.Get("Content-Type") != "application/vnd.comicbook+zip" || h.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(h.Get("Content-Disposition"), "attachment") {
		t.Errorf("CBZ headers: %v", h)
	}
	if rr := rangeCall(t, mux, u, "/book/comic/"+books[0]+"/cbz", "bytes=0-3"); rr.Code != http.StatusPartialContent || rr.Body.String() != "PK\x03\x04" {
		t.Errorf("Range: %d %q", rr.Code, rr.Body.String())
	}

	rec = call(t, mux, u, "GET", "/book/comic/"+books[1]+"/cbr", "")
	if rec.Code != 200 || !bytes.HasPrefix(rec.Body.Bytes(), []byte("PK\x03\x04")) {
		t.Fatalf("CBR: %d %q", rec.Code, rec.Body.String())
	}
	cached, _ := filepath.Glob(filepath.Join(cacheDir, "converted", books[1]+".cbr.*.cbz"))
	if len(cached) != 1 {
		t.Fatalf("cache: %v", cached)
	}
	if n := comicPageCount(books[1], "cbr"); n != 2 {
		t.Errorf("CBR pages: %d", n)
	}
	if n := comicPageCount(books[0], "cbz"); n != 3 {
		t.Errorf("CBZ pages: %d", n)
	}

	if rec := call(t, mux, u, "GET", "/book/comic/"+books[2]+"/cbr", ""); rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), cbz.Bytes()) {
		t.Errorf("a zip named .cbr: %d", rec.Code)
	}
	if rec := call(t, mux, u, "GET", "/book/comic/"+books[3]+"/cbz", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("not an archive: %d", rec.Code)
	}
	for _, path := range []string{"/book/comic/" + books[0] + "/epub", "/book/comic/" + books[0] + "/cb7", "/book/comic/nope/cbz"} {
		if rec := call(t, mux, u, "GET", path, ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

func TestComicReaderLinks(t *testing.T) {
	for _, tc := range []struct{ param, format, want string }{
		{"uuid", "cbz", "/read-comic?uuid=abc&format=cbz"},
		{"uuid", "CBR", "/read-comic?uuid=abc&format=cbr"},
		{"import", "cbz", "/read-comic?import=abc&format=cbz"}, // /import/{id}/comic/cbz
	} {
		if got := readerLink(tc.param, "abc", tc.format, ""); got != tc.want {
			t.Errorf("readerLink(%s, %s) = %q, want %q", tc.param, tc.format, got, tc.want)
		}
	}
	// EPUB, PDF and Kindle formats come first.
	if got := previewReadLink("uuid", "abc", []string{"cbz", "pdf"}); got != "/read-pdf?uuid=abc&preview=1" {
		t.Errorf("preview: %q", got)
	}
	if got := previewReadLink("uuid", "abc", []string{"cbr", "cbz"}); got != "/read-comic?uuid=abc&format=cbz&preview=1" {
		t.Errorf("preview: %q", got)
	}
	if !validFormat("cbz") || !validFormat("cbr") || pagedFormat("cbz") || pagedFormat("cbr") || !pagedFormat("pdf") {
		t.Error("comic formats")
	}

	// Comics are offered for offline caching (OfflineLink), while ReadLink keeps
	// Kindle formats ahead of comics when both exist.
	cbzOnly := BookPageData{UUID: "abc", Formats: []string{"cbz"}}
	if got := cbzOnly.OfflineLink(); got != "/read-comic?uuid=abc&format=cbz" {
		t.Errorf("cbz OfflineLink = %q", got)
	}
	cbrOnly := BookPageData{UUID: "abc", Formats: []string{"cbr"}}
	if got := cbrOnly.OfflineLink(); got != "/read-comic?uuid=abc&format=cbr" {
		t.Errorf("cbr OfflineLink = %q", got)
	}
	mixed := BookPageData{UUID: "abc", Formats: []string{"azw3", "cbz"}}
	if got := mixed.ReadLink(); got != "/read?uuid=abc&format=azw3" {
		t.Errorf("mixed ReadLink = %q, want kindle ahead of comic", got)
	}
	if got := mixed.OfflineLink(); got != "/read-comic?uuid=abc&format=cbz" {
		t.Errorf("mixed OfflineLink = %q", got)
	}
}

// Files that aren't pages count towards the size limit: a solid RAR must
// unpack them to reach the next page.
func TestRepackRARSkippedLimit(t *testing.T) {
	big := strings.Repeat("x", 4096)
	src := filepath.Join(t.TempDir(), "padded.cbr")
	_ = os.WriteFile(src, makeRAR(t, [][2]string{{"pad.bin", big}, {"1.jpg", string(tinyJPEG)}}), 0o644)
	if err := repackRAR(src, &bytes.Buffer{}); err != nil {
		t.Fatalf("a small padding file: %v", err)
	}
	if err := withComicMaxTotal(1024, func() error { return repackRAR(src, &bytes.Buffer{}) }); err == nil {
		t.Error("skipped files past the limit were unpacked")
	}
}

func withComicMaxTotal(n int64, f func() error) error {
	old := comicMaxTotalBytes
	comicMaxTotalBytes = n
	defer func() { comicMaxTotalBytes = old }()
	return f()
}

// Pages named with a leading "/", or twice, are counted as the reader lists them.
func TestComicPageCountNames(t *testing.T) {
	_, books := setupLibraryAndUser(t, 1)
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, n := range []string{"/1.jpg", "/2.jpg", "2.jpg", "dir/", "notes.txt"} {
		w, _ := zw.Create(n)
		_, _ = w.Write(tinyJPEG)
	}
	_ = zw.Close()
	path, _ := resolveBookPath(books[0])
	dir := filepath.Join(baseDir, path)
	_ = os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "C.cbz"), b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	formatCache.Delete(books[0])
	t.Cleanup(func() { formatCache.Delete(books[0]) })
	if n := comicPageCount(books[0], "cbz"); n != 2 {
		t.Errorf("pages: %d, want 2", n)
	}
}

// Reading a comic sets the reading status but sends nothing to Hardcover:
// no progress from a comic's place.
func TestComicProgressNotForHardcover(t *testing.T) {
	u, books := setupLibraryAndUser(t, 1)
	now := time.Now().UnixMilli()
	for _, r := range []struct {
		format  string
		percent float64
		at      int64
	}{{"epub", 0.25, now - 1000}, {"cbz", 0.9, now}} {
		if _, err := appDB.Exec(`INSERT INTO reading_progress (user_id, book_uuid, format, position, percent, updated_at) VALUES (?, ?, ?, '1', ?, ?)`,
			u.ID, books[0], r.format, r.percent, r.at); err != nil {
			t.Fatal(err)
		}
	}
	if p, _, ok := (hcHost{}).Progress(u.ID, books[0]); !ok || p != 0.25 {
		t.Errorf("Hardcover's progress: %v %v, want the EPUB's 0.25", p, ok)
	}
	if err := noteReading(u.ID, books[0], "cbz", 0.5); err != nil {
		t.Fatal(err)
	}
	if s, _ := readStatus(u.ID, books[0]); s != "reading" {
		t.Errorf("status %q, want reading", s)
	}
}
