package main

import (
	"bytes"
	"database/sql"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iotku/CalibreFast/pkg/kosync"
)

// opdsFixture: a library with a few books (one with an EPUB file on disk), a
// reader with a sync key, and the full handler stack (withAuth and routes).
type opdsFixture struct {
	srv          http.Handler
	reader, boss *User
	key          string
	epubUUID     string
	epubBytes    []byte
}

func newOPDSFixture(t *testing.T) *opdsFixture {
	t.Helper()
	db := catalogFixture(t)
	setupTestAppDB(t)
	f := &opdsFixture{}

	f.epubUUID = addTestBook(t, db, `Plants <&> "Weeds"`, []string{"Battey, Nick", "Mark Fellowes"}, []string{"botany"}, "Green Things", "epub")
	addTestBook(t, db, "Second", []string{"Mark Fellowes"}, nil, "Green Things", "pdf")
	var dir string
	if err := db.QueryRow(`SELECT path FROM books WHERE uuid = ?`, f.epubUUID).Scan(&dir); err != nil {
		t.Fatal(err)
	}
	f.epubBytes = bytes.Repeat([]byte("PK fake epub "), 4000)
	if err := os.MkdirAll(filepath.Join(baseDir, dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseDir, dir, `Plants <&> "Weeds".epub`), f.epubBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	useCatalogOf(t, db)

	var err error
	if f.reader, err = createUser("reader1", "correct horse battery", false); err != nil {
		t.Fatal(err)
	}
	if f.boss, err = createUser("boss1", "correct horse battery", true); err != nil {
		t.Fatal(err)
	}
	if f.key, err = newSyncKey(f.reader.ID); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	orig := http.DefaultServeMux
	http.DefaultServeMux = mux
	registerOPDSRoutes()
	http.HandleFunc("GET /admin/server", requireAdminUser(serverPage))
	http.HandleFunc("PUT /api/admin/tts", requireAdminUser(ttsSettingsPutHandler))
	http.HandleFunc("/download/", requireReader(downloadHandler))
	http.DefaultServeMux = orig
	f.srv = withAuth(mux)
	kosyncGuesses = kosync.NewGuessLimiter(10, 15*60*1e9)
	return f
}

func useCatalogOf(t *testing.T, db *sql.DB) {
	t.Helper()
	c, err := buildCatalog(db)
	if err != nil {
		t.Fatal(err)
	}
	libraryCatalog.Store(c)
}

func (f *opdsFixture) get(t *testing.T, path, user, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if user != "" {
		req.SetBasicAuth(user, key)
	}
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec
}

func parseFeed(t *testing.T, body []byte) atomFeed {
	t.Helper()
	var feed atomFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		t.Fatalf("not XML: %v\n%s", err, body)
	}
	return feed
}

func TestOPDSSignIn(t *testing.T) {
	f := newOPDSFixture(t)

	if rec := f.get(t, "/opds", "reader1", f.key); rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/atom+xml") {
		t.Fatalf("with the sync key: %d %s", rec.Code, rec.Body)
	}
	for name, c := range map[string][2]string{
		"no credentials": {"", ""},
		"wrong key":      {"reader1", "WRONGWRONGWRONGW"},
		"password":       {"reader1", "correct horse battery"}, // the account password isn't the key
		"other user":     {"boss1", f.key},
	} {
		rec := f.get(t, "/opds", c[0], c[1])
		if rec.Code != http.StatusUnauthorized || !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Basic ") {
			t.Errorf("%s: %d %q", name, rec.Code, rec.Header().Get("WWW-Authenticate"))
		}
	}

	// Replacing the key cuts off the old one; revoking cuts off all.
	newKey, err := newSyncKey(f.reader.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec := f.get(t, "/opds", "reader1", f.key); rec.Code != http.StatusUnauthorized {
		t.Errorf("replaced key: %d", rec.Code)
	}
	if rec := f.get(t, "/opds", "reader1", newKey); rec.Code != http.StatusOK {
		t.Errorf("new key: %d", rec.Code)
	}
	if err := revokeSyncKey(f.reader.ID); err != nil {
		t.Fatal(err)
	}
	if rec := f.get(t, "/opds", "reader1", newKey); rec.Code != http.StatusUnauthorized {
		t.Errorf("revoked key: %d", rec.Code)
	}

	// Guessing is limited.
	for i := range 12 {
		f.get(t, "/opds", "reader1", "guess"+itoa(int64(i))) // repeating one guess counts once
	}
	if rec := f.get(t, "/opds", "reader1", newKey); rec.Code != http.StatusTooManyRequests {
		t.Errorf("after many guesses: %d", rec.Code)
	}
}

func TestOPDSKeyReachesNothingElse(t *testing.T) {
	f := newOPDSFixture(t)
	key, err := newSyncKey(f.boss.ID) // an admin's key
	if err != nil {
		t.Fatal(err)
	}
	if rec := f.get(t, "/opds", "boss1", key); rec.Code != http.StatusOK {
		t.Fatalf("admin's key in the catalog: %d", rec.Code)
	}
	for _, path := range []string{"/admin/server", "/download/" + f.epubUUID + "/epub"} {
		if rec := f.get(t, path, "boss1", key); rec.Code == http.StatusOK {
			t.Errorf("%s with the sync key: %d", path, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodPut, "/api/admin/tts", strings.NewReader(`{"url":"http://x/v1"}`))
	req.SetBasicAuth("boss1", key)
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Errorf("admin API with the sync key: %d", rec.Code)
	}
	// And the catalog itself takes no writes.
	req = httptest.NewRequest(http.MethodPost, "/opds", nil)
	req.SetBasicAuth("boss1", key)
	rec = httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /opds: %d", rec.Code)
	}
}

func TestOPDSPublicRead(t *testing.T) {
	f := newOPDSFixture(t)
	orig := publicRead
	t.Cleanup(func() { publicRead = orig })
	publicRead = true
	if rec := f.get(t, "/opds/new", "", ""); rec.Code != http.StatusOK {
		t.Errorf("anonymous with -public-read: %d", rec.Code)
	}
	if rec := f.get(t, "/opds", "", ""); strings.Contains(rec.Body.String(), "Continue reading") {
		t.Error("anonymous sees Continue reading")
	}
}

func TestOPDSFeeds(t *testing.T) {
	f := newOPDSFixture(t)
	get := func(path string) atomFeed {
		t.Helper()
		rec := f.get(t, path, "reader1", f.key)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return parseFeed(t, rec.Body.Bytes())
	}

	root := get("/opds")
	if len(root.Entries) < 5 {
		t.Errorf("root entries: %v", root.Entries)
	}

	recent := get("/opds/new")
	if len(recent.Entries) != 2 || recent.Entries[0].Title != "Second" {
		t.Fatalf("recent: %+v", recent.Entries)
	}
	plants := recent.Entries[1]
	// Escaped by the encoder, and back as it was.
	if plants.Title != `Plants <&> "Weeds"` {
		t.Errorf("title %q", plants.Title)
	}
	// Calibre's "Battey| Nick" comes out with its comma.
	if len(plants.Authors) != 2 || plants.Authors[0].Name != "Battey, Nick" {
		t.Errorf("authors %+v", plants.Authors)
	}
	var acq string
	for _, l := range plants.Links {
		if l.Rel == relAcquisition {
			acq = l.Href
			if l.Type != "application/epub+zip" {
				t.Errorf("acquisition type %q", l.Type)
			}
		}
	}
	if !strings.HasSuffix(acq, "/opds/download/"+f.epubUUID+"/epub") {
		t.Errorf("acquisition link %q", acq)
	}

	// The author's feed, from the entry's link: both books for Mark Fellowes.
	authors := get("/opds/authors")
	var fellowes string
	for _, e := range authors.Entries {
		if e.Title == "Mark Fellowes" {
			fellowes = e.Links[0].Href
		}
		if e.Title == "Battey| Nick" {
			t.Error("author listed in Calibre's stored form")
		}
	}
	if fellowes == "" {
		t.Fatalf("authors: %+v", authors.Entries)
	}
	if got := get(strings.TrimPrefix(fellowes, "http://example.com")); len(got.Entries) != 2 {
		t.Errorf("Mark Fellowes' books: %d", len(got.Entries))
	}
	series := get("/opds/series")
	if len(series.Entries) != 1 || series.Entries[0].Title != "Green Things" {
		t.Errorf("series: %+v", series.Entries)
	}

	if got := get("/opds/search?q=plants"); len(got.Entries) != 1 || got.Entries[0].ID != "urn:uuid:"+f.epubUUID {
		t.Errorf("search: %+v", got.Entries)
	}
	if rec := f.get(t, "/opds/search.xml", "reader1", f.key); !strings.Contains(rec.Body.String(), "/opds/search?q={searchTerms}") {
		t.Errorf("OpenSearch description: %s", rec.Body)
	}
	if rec := f.get(t, "/opds/authors/999999", "reader1", f.key); rec.Code != http.StatusNotFound {
		t.Errorf("unknown author: %d", rec.Code)
	}
}

func TestOPDSShelves(t *testing.T) {
	f := newOPDSFixture(t)
	shelf := func(owner *User, name string) int64 {
		t.Helper()
		res, err := appDB.Exec(`INSERT INTO shelves (owner_id, name, created_at, updated_at) VALUES (?, ?, 0, 0)`, owner.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		mustExec(t, appDB, `INSERT INTO shelf_books (shelf_id, book_uuid, added_at) VALUES (?, ?, 0)`, id, f.epubUUID)
		return id
	}
	mine := shelf(f.reader, "To read")
	theirs := shelf(f.boss, "Boss's private")

	rec := f.get(t, "/opds/shelves", "reader1", f.key)
	if !strings.Contains(rec.Body.String(), "To read") || strings.Contains(rec.Body.String(), "private") {
		t.Errorf("shelves: %s", rec.Body)
	}
	if got := parseFeed(t, f.get(t, "/opds/shelves/"+itoa(mine), "reader1", f.key).Body.Bytes()); len(got.Entries) != 1 {
		t.Errorf("my shelf: %+v", got.Entries)
	}
	if rec := f.get(t, "/opds/shelves/"+itoa(theirs), "reader1", f.key); rec.Code != http.StatusNotFound {
		t.Errorf("someone else's private shelf: %d", rec.Code)
	}
}

func TestOPDSPaging(t *testing.T) {
	f := newOPDSFixture(t)
	db := calibreDB
	for i := range opdsPerPage {
		addTestBook(t, db, "Filler "+itoa(int64(i)), []string{"Someone"}, nil, "")
	}
	useCatalogOf(t, db)
	rec := f.get(t, "/opds/new", "reader1", f.key)
	feed := parseFeed(t, rec.Body.Bytes())
	var next string
	for _, l := range feed.Links {
		if l.Rel == "next" {
			next = l.Href
		}
	}
	if len(feed.Entries) != opdsPerPage || !strings.HasSuffix(next, "/opds/new?page=2") ||
		!strings.Contains(rec.Body.String(), "<opensearch:totalResults>"+itoa(opdsPerPage+2)+"</opensearch:totalResults>") {
		t.Fatalf("page 1: %d entries, next %q\n%.600s", len(feed.Entries), next, rec.Body)
	}
	page2 := parseFeed(t, f.get(t, "/opds/new?page=2", "reader1", f.key).Body.Bytes())
	if len(page2.Entries) != 2 {
		t.Errorf("page 2: %d entries", len(page2.Entries))
	}
}

// A book downloaded through the catalog is the library's file, byte for byte,
// and its fingerprint is known at once, so KOReader's Progress sync matches it.
func TestOPDSDownloadMatchesKOReader(t *testing.T) {
	f := newOPDSFixture(t)
	rec := f.get(t, "/opds/download/"+f.epubUUID+"/epub", "reader1", f.key)
	if rec.Code != http.StatusOK {
		t.Fatalf("download: %d %s", rec.Code, rec.Body)
	}
	body, _ := io.ReadAll(rec.Body)
	if !bytes.Equal(body, f.epubBytes) {
		t.Fatal("the download isn't the library's file")
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "Weeds") {
		t.Errorf("file name: %q", cd)
	}
	want, err := kosync.PartialMD5(bytes.NewReader(f.epubBytes))
	if err != nil {
		t.Fatal(err)
	}
	var cached string
	if err := appDB.QueryRow(`SELECT digest FROM book_digests WHERE book_uuid = ? AND format = 'epub'`, f.epubUUID).Scan(&cached); err != nil || cached != want {
		t.Errorf("digest after download: %q %v, want %q", cached, err, want)
	}
	if rec := f.get(t, "/opds/download/"+f.epubUUID+"/pdf", "reader1", f.key); rec.Code != http.StatusNotFound {
		t.Errorf("a format the book hasn't: %d", rec.Code)
	}
	if rec := f.get(t, "/opds/download/..%2f..%2fetc/epub", "reader1", f.key); rec.Code == http.StatusOK {
		t.Errorf("odd uuid: %d", rec.Code)
	}
}

// Continue reading leaves out books marked finished or dropped, whatever
// position they're at.
func TestOPDSReading(t *testing.T) {
	f := newOPDSFixture(t)
	if _, err := appDB.Exec(`INSERT INTO reading_progress (user_id, book_uuid, format, position, percent, updated_at) VALUES (?, ?, 'epub', 'x', 0.4, ?)`,
		f.reader.ID, f.epubUUID, nowUnix()); err != nil {
		t.Fatal(err)
	}
	for status, want := range map[string]int{"reading": 1, "paused": 1, "dropped": 0, "finished": 0} {
		if err := setStatus(f.reader.ID, f.epubUUID, status, "manual"); err != nil {
			t.Fatal(err)
		}
		if got := parseFeed(t, f.get(t, "/opds/reading", "reader1", f.key).Body.Bytes()); len(got.Entries) != want {
			t.Errorf("%s: %d books listed, want %d", status, len(got.Entries), want)
		}
	}
}
