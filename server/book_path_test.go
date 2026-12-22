package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// books.path comes from metadata.db, which may be damaged or someone else's:
// one that leaves the library gives no file and lets nothing be written.
func TestBookPathStaysInLibrary(t *testing.T) {
	_, books := setupLibraryAndUser(t, 1)
	uuid := books[0]
	outside := filepath.Join(filepath.Dir(baseDir), "outside-"+filepath.Base(baseDir))
	t.Cleanup(func() { _ = os.RemoveAll(outside); uuidPathIndex.Delete(uuid); formatCache.Delete(uuid) })
	writeTestFile(t, filepath.Join(outside, "Book.epub"), []byte("secret"))
	writeTestFile(t, filepath.Join(outside, "cover.jpg"), []byte("secret"))

	for _, path := range []string{"../" + filepath.Base(outside), "a/../../" + filepath.Base(outside), outside, "..", ""} {
		if _, err := calibreDB.Exec(`UPDATE books SET path = ? WHERE uuid = ?`, path, uuid); err != nil {
			t.Fatal(err)
		}
		for _, indexed := range []bool{false, true} { // read from metadata.db, or already in the index
			uuidPathIndex.Delete(uuid)
			if indexed {
				uuidPathIndex.Store(uuid, path)
			}
			formatCache.Delete(uuid)
			if p, err := resolveBookPath(uuid); err == nil {
				t.Errorf("%q (indexed %v): resolved to %q", path, indexed, p)
			}
			for url, h := range map[string]http.HandlerFunc{
				"/download/" + uuid + "/epub": downloadHandler,
				"/cover/" + uuid:              coverHandler,
				"/cover-thumb/" + uuid:        coverThumbHandler,
				"/book/get/" + uuid:           bookHandler,
			} {
				rec := httptest.NewRecorder()
				h(rec, httptest.NewRequest(http.MethodGet, url, nil))
				if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "secret") {
					t.Errorf("%q (indexed %v) %s: %d %q", path, indexed, url, rec.Code, rec.Body)
				}
			}
		}
	}
}

// A book page that can't be made doesn't show the server's folders: with
// -public anyone can ask for one.
func TestBookPageErrorHidesFolders(t *testing.T) {
	_, books := setupLibraryAndUser(t, 1)
	uuid := books[0]
	path, err := resolveBookPath(uuid)
	if err != nil {
		t.Fatal(err)
	}
	opfPath := filepath.Join(baseDir, path, "metadata.opf")
	for name, prepare := range map[string]func(){
		"missing": func() { _ = os.Remove(opfPath) },
		"damaged": func() { writeTestFile(t, opfPath, []byte("not xml <")) },
	} {
		prepare()
		rec := httptest.NewRecorder()
		bookHandler(rec, httptest.NewRequest(http.MethodGet, "/book/get/"+uuid, nil))
		body := rec.Body.String()
		if rec.Code != http.StatusInternalServerError || strings.Contains(body, baseDir) || strings.Contains(body, path) || !strings.Contains(body, "metadata.opf") {
			t.Errorf("%s: %d %q", name, rec.Code, body)
		}
		if rec.Header().Get("ETag") != "" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: the error would be cached: %v", name, rec.Header())
		}
	}
}

// Calibre changes a rating or series in metadata.db some time before it
// rewrites metadata.opf: the page's ETag follows last_modified too.
func TestBookPageETagFollowsLastModified(t *testing.T) {
	_, books := setupLibraryAndUser(t, 1)
	uuid := books[0]
	path, _ := resolveBookPath(uuid)
	writeTestFile(t, filepath.Join(baseDir, path, "metadata.opf"), []byte(`<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" version="2.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>T</dc:title></metadata></package>`))
	t.Cleanup(func() { modTimeCache.Delete(uuid) })
	get := func(match string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/book/get/"+uuid, nil)
		req.Header.Set("If-None-Match", match)
		rec := httptest.NewRecorder()
		bookHandler(rec, req)
		return rec
	}
	modTimeCache.Store(uuid, "1")
	tag := get("").Header().Get("ETag")
	if rec := get(tag); rec.Code != http.StatusNotModified {
		t.Fatalf("unchanged: %d", rec.Code)
	}
	modTimeCache.Store(uuid, "2")
	if rec := get(tag); rec.Code == http.StatusNotModified {
		t.Error("304 after last_modified changed")
	}
}
