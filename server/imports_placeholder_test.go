package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

// The queue's list says which placeholder a waiting book would replace,
// and lists them all when it matches more than one.
func TestImportQueueShowsPlaceholders(t *testing.T) {
	withTestLibrary(t)
	setupTestAppDB(t)
	w, dir := newTestWatcher(t)
	origImports, origWrites := imports, allowWrites
	imports, allowWrites = w.inbox, true
	t.Cleanup(func() { imports, allowWrites = origImports, origWrites })
	admin, _ := createUser("phqueueadmin", "correct horse battery", true)

	writeTestFile(t, filepath.Join(dir, "Book.epub"), importTestEPUB(t)) // "Uploaded" by Some Author
	w.scan()
	w.scan()

	list := func() []importSummary {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/imports", nil)
		importQueueHandler(rec, req.WithContext(withUserCtx(req, admin)))
		if rec.Code != http.StatusOK {
			t.Fatalf("queue: %d", rec.Code)
		}
		var q importQueue
		if err := json.Unmarshal(rec.Body.Bytes(), &q); err != nil || len(q.Items) != 1 {
			t.Fatalf("queue: %v %s", err, rec.Body)
		}
		return q.Items
	}
	if ps := list()[0].Placeholders; len(ps) != 0 {
		t.Errorf("placeholders before any were made: %+v", ps)
	}

	newPH := func(title, series string) *placeholder {
		t.Helper()
		p := &placeholder{Meta: OPFMetadata{Title: title, Creators: []string{"Some Author"}, Series: series, SeriesIndex: "1"}}
		if err := savePlaceholder(p, nil); err != nil {
			t.Fatal(err)
		}
		return p
	}
	one := newPH("Uploaded", "First")
	if ps := list()[0].Placeholders; len(ps) != 1 || ps[0].UUID != one.UUID || ps[0].Why != whyTitle {
		t.Errorf("one placeholder: %+v", ps)
	}
	newPH("Uploaded", "Second")
	if ps := list()[0].Placeholders; len(ps) != 2 {
		t.Errorf("two placeholders: %+v", ps)
	}
}
