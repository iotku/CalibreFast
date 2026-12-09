package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// undoMux: the shelf routes as routes.go has them, logged (shelfLogged).
func undoMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/shelves", requireUser(shelfCreateHandler))
	mux.HandleFunc("PATCH /api/shelves/{id}", requireUser(shelfLogged("edit shelf", shelfUpdateHandler)))
	mux.HandleFunc("DELETE /api/shelves/{id}", requireUser(shelfLogged("delete shelf", shelfDeleteHandler)))
	mux.HandleFunc("POST /api/shelves/deleted/{id}/restore", requireUser(shelfRestoreHandler))
	mux.HandleFunc("POST /api/shelves/{id}/promote", requireUser(shelfLogged("make shelf global", shelfPromoteHandler)))
	mux.HandleFunc("PUT /api/shelves/{id}/books/{uuid}", requireUser(shelfLogged("add to shelf", shelfAddBookHandler)))
	mux.HandleFunc("DELETE /api/shelves/{id}/books/{uuid}", requireUser(shelfLogged("remove from shelf", shelfRemoveBookHandler)))
	mux.HandleFunc("POST /api/shelves/{id}/members", requireUser(shelfLogged("add helper", shelfAddMemberHandler)))
	mux.HandleFunc("PUT /api/me/pins/{id}", requireUser(pinHandler))
	return mux
}

func shelfKeys(t *testing.T, id int64) map[string]bool {
	t.Helper()
	st, err := loadShelfState(appDB, id)
	if err != nil || st == nil {
		t.Fatalf("shelf %d: %v %v", id, st, err)
	}
	m := map[string]bool{}
	for k := range st.Entries {
		m[k] = true
	}
	return m
}

func shelfLogCount(t *testing.T) int {
	t.Helper()
	var n int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM edit_log WHERE kind = 'shelf'`).Scan(&n)
	return n
}

func TestShelfUndo(t *testing.T) {
	alice, books := setupLibraryAndUser(t, 3) // "reader"
	ed, _ := createUser("eddie", "longenough-pw", false)
	mustExec(t, appDB, `UPDATE users SET is_editor = 1 WHERE id = ?`, ed.ID)
	ed.IsEditor = true
	admin, _ := createUser("boss", "longenough-pw", true)
	mux := undoMux()
	do := func(who *User, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := call(t, mux, who, method, path, body)
		if rec.Code != want {
			t.Fatalf("%s %s %s: %d %s (want %d)", method, path, body, rec.Code, rec.Body, want)
		}
		return rec
	}
	create := func(who *User, body string) int64 {
		t.Helper()
		var s Shelf
		_ = json.Unmarshal(do(who, "POST", "/api/shelves", body, http.StatusCreated).Body.Bytes(), &s)
		return s.ID
	}

	// A reader's own shelf: nothing logged; deleted, they restore it, at
	// the same id, with its book and their pin.
	mine := create(alice, `{"name":"Mine"}`)
	minePath := "/api/shelves/" + itoa(mine)
	do(alice, "PUT", minePath+"/books/"+books[0], "", http.StatusNoContent)
	do(alice, "PATCH", minePath, `{"name":"Still mine"}`, http.StatusOK)
	mustExec(t, appDB, `INSERT INTO shelf_pins (user_id, shelf_id, pinned, position) VALUES (?, ?, 1, 0)`, alice.ID, mine)
	do(alice, "DELETE", minePath, "", http.StatusNoContent)
	if n := shelfLogCount(t); n != 0 {
		t.Fatalf("a reader's own shelf: %d log entries, want none", n)
	}
	// A new shelf doesn't take its id.
	if other := create(alice, `{"name":"Other"}`); other == mine {
		t.Fatal("a new shelf took a deleted shelf's id")
	}
	ds, _ := deletedShelvesFor(alice)
	if len(ds) != 1 || ds[0].ID != mine || ds[0].Name != "Still mine" || ds[0].Count != 1 {
		t.Fatalf("alice's deleted shelves: %+v", ds)
	}
	if ds, _ := deletedShelvesFor(ed); len(ds) != 0 {
		t.Fatalf("an editor sees a reader's deleted shelf: %+v", ds)
	}
	do(ed, "POST", "/api/shelves/deleted/"+itoa(mine)+"/restore", "", http.StatusNotFound)
	do(alice, "POST", "/api/shelves/deleted/"+itoa(mine)+"/restore", "", http.StatusOK)
	if k := shelfKeys(t, mine); !k[books[0]] || len(k) != 1 {
		t.Fatalf("restored entries: %v", k)
	}
	var pins int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM shelf_pins WHERE user_id = ? AND shelf_id = ?`, alice.ID, mine).Scan(&pins)
	if pins != 1 {
		t.Error("the pin didn't come back")
	}
	do(alice, "POST", "/api/shelves/deleted/"+itoa(mine)+"/restore", "", http.StatusNotFound)

	// A global shelf an admin made, which a (compromised) editor wrecks:
	// renames, takes a book off, adds one, then deletes it.
	g := create(admin, `{"name":"Picks","global":true}`)
	gPath := "/api/shelves/" + itoa(g)
	do(admin, "PUT", gPath+"/books/"+books[0], "", http.StatusNoContent)
	do(admin, "PUT", gPath+"/books/"+books[1], "", http.StatusNoContent)
	since := time.Now().Unix()
	do(ed, "PATCH", gPath, `{"name":"lol"}`, http.StatusOK)
	do(ed, "DELETE", gPath+"/books/"+books[0], "", http.StatusNoContent)
	do(ed, "PUT", gPath+"/books/"+books[2], "", http.StatusNoContent)
	do(ed, "DELETE", gPath, "", http.StatusNoContent)
	// Editors see it among deleted shelves too.
	if ds, _ := deletedShelvesFor(ed); len(ds) != 1 || ds[0].ID != g || !ds[0].Global {
		t.Fatalf("eddie's deleted shelves: %+v", ds)
	}
	entries, _ := editLogQuery(ed.ID, since, 0)
	if len(entries) != 4 {
		t.Fatalf("eddie's log: %d entries, want 4: %+v", len(entries), entries)
	}
	// One book's change logs one entry's worth, not the whole shelf.
	for _, e := range entries {
		if e.Action == "remove from shelf" {
			var b shelfState
			_ = json.Unmarshal(e.Before, &b)
			if len(b.Entries) != 1 || b.Entries[books[0]] == nil {
				t.Errorf("remove from shelf logged entries %v", b.Entries)
			}
		}
		if e.Link() != "/shelf/"+itoa(g) {
			t.Errorf("link %q", e.Link())
		}
	}
	for _, r := range revertEntries(entries, admin) {
		if !r.Done {
			t.Errorf("undo #%d %s: %s", r.ID, r.Action, r.Error)
		}
	}
	s, err := getShelf(g)
	if err != nil || s.Name != "Picks" || !s.Global {
		t.Fatalf("after undoing: %+v %v", s, err)
	}
	if k := shelfKeys(t, g); !k[books[0]] || !k[books[1]] || k[books[2]] || len(k) != 2 {
		t.Fatalf("entries after undoing: %v", k)
	}

	// Someone else's change since is a conflict: eddie takes a book off,
	// the admin puts it back; undoing eddie's is refused.
	do(ed, "DELETE", gPath+"/books/"+books[1], "", http.StatusNoContent)
	do(admin, "PUT", gPath+"/books/"+books[1], "", http.StatusNoContent)
	last, _ := editLogQuery(ed.ID, 0, 1)
	if r := revertEntries(last, admin); r[0].Done {
		t.Error("undid an entry someone else changed since")
	}

	// Making a shelf global is undone: it's alice's again.
	do(alice, "PATCH", minePath, `{"shared":true}`, http.StatusOK)
	do(admin, "POST", minePath+"/promote", "", http.StatusOK)
	last, _ = editLogQuery(admin.ID, 0, 1)
	if last[0].Action != "make shelf global" {
		t.Fatalf("last admin entry: %+v", last[0])
	}
	if r := revertEntries(last, admin); !r[0].Done {
		t.Fatalf("undo promote: %s", r[0].Error)
	}
	if s, _ := getShelf(mine); s.Global || s.ownerID.Int64 != alice.ID || !s.Shared {
		t.Fatalf("after undoing promote: %+v", s)
	}

	// Past the window, only the tombstone stays: not restorable, id kept.
	do(alice, "DELETE", minePath, "", http.StatusNoContent)
	mustExec(t, appDB, `UPDATE deleted_shelves SET deleted_at = ? WHERE id = ?`, time.Now().Add(-shelfRestoreWindow-time.Hour).Unix(), mine)
	purgeDeletedShelves(time.Now())
	do(alice, "POST", "/api/shelves/deleted/"+itoa(mine)+"/restore", "", http.StatusNotFound)
	var tomb int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM deleted_shelves WHERE id = ? AND snap IS NULL`, mine).Scan(&tomb)
	if tomb != 1 {
		t.Error("no tombstone after the purge")
	}
}
