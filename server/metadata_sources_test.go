package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// The metadata editor offers what the book's own files say, as the merge
// editor does: to editors, and a file that says nothing is left out.
func TestMetadataSourcesFromFiles(t *testing.T) {
	db := setupRecycleLibrary(t)
	a := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	if err := os.WriteFile(filepath.Join(baseDir, a.path, "Alpha.epub"), titledEPUB(t, "Alpha: The Full Title", "Ann Other", "From the file"), 0o644); err != nil {
		t.Fatal(err)
	}
	addFormat(t, a, "Alpha", "pdf", "not a real PDF") // says nothing
	// What the upload said about the EPUB is the file's, as read now.
	bookMetadataCache.Store(a.uuid, []*UploadedBookMeta{
		{OPFMetadata: OPFMetadata{Title: "Stale"}, Format: "epub", FileName: "Alpha.epub"},
		{OPFMetadata: OPFMetadata{Title: "Kept"}, Format: "Placeholder"},
	})
	t.Cleanup(func() { bookMetadataCache.Delete(a.uuid) })

	get := func(u *User) map[string]UploadedBookMeta {
		t.Helper()
		req := httptest.NewRequest("GET", "/metadata/"+a.uuid, nil)
		req.SetPathValue("uuid", a.uuid)
		if u != nil {
			req = req.WithContext(withUserCtx(req, u))
		}
		rec := httptest.NewRecorder()
		GetOptionsForBook(rec, req)
		var metas []UploadedBookMeta
		if err := json.Unmarshal(rec.Body.Bytes(), &metas); err != nil {
			t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
		}
		out := map[string]UploadedBookMeta{}
		for _, m := range metas {
			out[m.Format] = m
		}
		return out
	}

	got := get(&User{ID: 1, Username: "ed", IsEditor: true})
	if got["current"].Title != "Alpha" {
		t.Errorf("current %+v", got["current"])
	}
	if e := got["epub"]; e.Title != "Alpha: The Full Title" || e.Description != "From the file" || len(e.Creators) != 1 || e.Creators[0] != "Ann Other" || e.FileName != "" {
		t.Errorf("epub %+v", e)
	}
	if _, ok := got["pdf"]; ok {
		t.Error("a PDF without metadata is offered")
	}
	if got["Placeholder"].Title != "Kept" {
		t.Errorf("cached sources %+v", got)
	}
	if len(got) != 3 {
		t.Errorf("sources %+v", got)
	}

	// Not an editor: the files aren't read, the cached source stays.
	if e := get(nil)["epub"]; e.Title != "Stale" {
		t.Errorf("a non-editor got the files read: %+v", e)
	}
}
