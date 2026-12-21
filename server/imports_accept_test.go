package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAcceptAllImports(t *testing.T) {
	db := withTestLibrary(t)
	setupTestAppDB(t)
	w, dir := newTestWatcher(t)
	origImports, origWrites := imports, allowWrites
	imports, allowWrites = w.inbox, true
	t.Cleanup(func() { imports, allowWrites = origImports, origWrites })
	admin, _ := createUser("massadmin", "correct horse battery", true)
	editor, _ := createUser("masseditor", "correct horse battery", false)
	mustExec(t, appDB, `UPDATE users SET is_editor = 1 WHERE id = ?`, editor.ID)
	editor, _ = getUserByID(editor.ID)

	epub := importTestEPUB(t)
	writeTestFile(t, filepath.Join(dir, "one", "Book.epub"), epub)
	writeTestFile(t, filepath.Join(dir, "two", "Other.pdf"), []byte("%PDF-1.4 other"))
	w.scan()
	w.scan()
	if w.inbox.count() != 2 {
		t.Fatalf("%d waiting", w.inbox.count())
	}

	accept := func(u *User, id string) (int, map[string]string) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/import/"+id+"/accept", nil)
		req.SetPathValue("id", id)
		requireWrites(importAcceptHandler)(rec, req.WithContext(withUserCtx(req, u)))
		var out map[string]string
		json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	// Pages are rewritten without being asked, after the last book: the
	// page may have gone.
	origDelay := acceptRefreshDelay
	acceptRefreshDelay = time.Hour
	t.Cleanup(func() { acceptRefreshDelay = origDelay })
	origCoalesce := catalogCoalesce
	catalogCoalesce = 10 * time.Millisecond
	t.Cleanup(func() { catalogCoalesce = origCoalesce })
	// The catalog is told of the added books with the pages, not one by one.
	c, err := buildCatalog(db)
	if err != nil {
		t.Fatal(err)
	}
	libraryCatalog.Store(c)
	t.Cleanup(func() { libraryCatalog.Store(nil) })
	items := w.inbox.list()
	if c, _ := accept(editor, items[0].ID); c != http.StatusNotFound {
		t.Errorf("an editor mass imported: %d", c)
	}
	for _, it := range items {
		c, out := accept(admin, it.ID)
		if c != http.StatusOK || out["uuid"] == "" || out["reason"] != "" {
			t.Fatalf("accept %q: %d %v", it.Merged.Title, c, out)
		}
		// Not in the catalog yet, but found by id, not by reading the whole
		// books table, and logged with its metadata.
		if where, _ := bookWhere(out["uuid"]); where != "b.id = ? AND b.uuid = ?" {
			t.Errorf("%q is looked up by %s", it.Merged.Title, where)
		}
		var after string
		appDB.QueryRow(`SELECT COALESCE(after, '') FROM edit_log WHERE action = 'import' AND target = ?`, out["uuid"]).Scan(&after)
		if !strings.Contains(after, `"title"`) {
			t.Errorf("%q: edit log %q", it.Merged.Title, after)
		}
	}
	time.Sleep(2 * catalogCoalesce)
	if n := len(currentCatalog().books); n != 0 {
		t.Errorf("%d books in the catalog before the pages were rewritten", n)
	}
	acceptRefresh.Lock()
	scheduled := acceptRefresh.timer != nil
	acceptRefresh.Unlock()
	if !scheduled {
		t.Error("no rewrite of the library's pages scheduled after a book was added")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/imports/accept-done", nil)
	requireWrites(importAcceptDoneHandler)(rec, req.WithContext(withUserCtx(req, admin)))
	if rec.Code != http.StatusNoContent {
		t.Errorf("done: %d", rec.Code)
	}
	acceptRefresh.Lock()
	scheduled = acceptRefresh.timer != nil
	acceptRefresh.Unlock()
	if scheduled {
		t.Error("the page asked for the rewrite, and it's still scheduled")
	}
	if n := len(currentCatalog().books); n != 2 {
		t.Errorf("%d books in the catalog after the rewrite, want 2", n)
	}
	var books int
	db.QueryRow(`SELECT COUNT(*) FROM books`).Scan(&books)
	if books != 2 || w.inbox.count() != 0 {
		t.Fatalf("%d books, %d waiting", books, w.inbox.count())
	}
	t.Cleanup(func() { uuidPathIndex.Clear(); bookMetadataCache.Clear() })

	// The same EPUB again: identical to a library file, so it stays, with why.
	writeTestFile(t, filepath.Join(dir, "three", "Again.epub"), epub)
	w.scan()
	w.scan()
	again := w.inbox.list()[0]
	if c, out := accept(admin, again.ID); c != http.StatusOK || out["uuid"] != "" || out["reason"] == "" || w.inbox.count() != 1 {
		t.Fatalf("duplicate: %d %v", c, out)
	}
}
