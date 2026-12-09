package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Promoting a personal shelf to a global one (shelfPromoteHandler): editors
// and admins their own, admins anyone's they can see. The shelf keeps its
// id and books; its former owner keeps editing it; members and sharing go.
func TestShelfPromote(t *testing.T) {
	alice, books := setupLibraryAndUser(t, 2) // "reader": a plain user
	bob, _ := createUser("bob", "longenough-pw", false)
	ed, _ := createUser("eddie", "longenough-pw", false)
	mustExec(t, appDB, `UPDATE users SET is_editor = 1 WHERE id = ?`, ed.ID)
	ed.IsEditor = true
	admin, _ := createUser("boss", "longenough-pw", true)
	mux := memberMux()
	mux.HandleFunc("POST /api/shelves/{id}/promote", requireUser(shelfPromoteHandler))
	do := func(who *User, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := call(t, mux, who, method, path, body)
		if rec.Code != want {
			t.Fatalf("%s %s %s: %d %s (want %d)", method, path, body, rec.Code, rec.Body, want)
		}
		return rec
	}
	create := func(who *User, name string) string {
		t.Helper()
		var s Shelf
		_ = json.Unmarshal(do(who, "POST", "/api/shelves", `{"name":"`+name+`"}`, http.StatusCreated).Body.Bytes(), &s)
		return "/api/shelves/" + itoa(s.ID)
	}

	// A plain user can't promote, not even their own; nor can an editor
	// someone else's.
	aPath := create(alice, "Alice's")
	do(alice, "PUT", aPath+"/books/"+books[0], "", http.StatusNoContent)
	do(alice, "PATCH", aPath, `{"shared":true}`, http.StatusOK)
	do(alice, "POST", aPath+"/promote", "", http.StatusForbidden)
	do(ed, "POST", aPath+"/promote", "", http.StatusForbidden)
	// A private shelf of someone else's doesn't exist, as far as others know.
	private := create(bob, "Bob's private")
	do(admin, "POST", private+"/promote", "", http.StatusNotFound)
	// GET is not a way to promote.
	do(admin, "GET", aPath+"/promote", "", http.StatusMethodNotAllowed)

	// An editor promotes their own; it keeps its id and books, and they
	// still edit it (as an editor anyway).
	ePath := create(ed, "Editor's")
	do(ed, "PUT", ePath+"/books/"+books[1], "", http.StatusNoContent)
	var got Shelf
	_ = json.Unmarshal(do(ed, "POST", ePath+"/promote", "", http.StatusOK).Body.Bytes(), &got)
	if !got.Global || "/api/shelves/"+itoa(got.ID) != ePath || got.Count != 1 || !got.CanEdit {
		t.Fatalf("promoted: %+v", got)
	}
	do(ed, "POST", ePath+"/promote", "", http.StatusConflict)
	// Editors edit every global shelf; featuring stays with admins.
	do(ed, "PATCH", ePath, `{"featured":true}`, http.StatusForbidden)
	do(admin, "PATCH", ePath, `{"featured":true}`, http.StatusOK)
	do(bob, "PATCH", ePath, `{"name":"Mine now"}`, http.StatusForbidden)

	// Bob helps with Alice's shelf; an invite to carol is pending.
	var inv shelfInvite
	_ = json.Unmarshal(do(alice, "POST", aPath+"/invites", `{"username":"bob"}`, http.StatusCreated).Body.Bytes(), &inv)
	do(bob, "POST", "/api/me/shelf-invites/"+itoa(inv.ID)+"/accept", "", http.StatusOK)
	_, _ = createUser("carol", "longenough-pw", false)
	do(alice, "POST", aPath+"/invites", `{"username":"carol"}`, http.StatusCreated)

	// An admin promotes Alice's shared shelf.
	_ = json.Unmarshal(do(admin, "POST", aPath+"/promote", "", http.StatusOK).Body.Bytes(), &got)
	if !got.Global || got.Shared || got.Count != 1 {
		t.Fatalf("promoted: %+v", got)
	}
	var n int
	_ = appDB.QueryRow(`SELECT (SELECT COUNT(*) FROM shelf_members WHERE shelf_id = ?1) +
		(SELECT COUNT(*) FROM shelf_invites WHERE shelf_id = ?1)`, got.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("%d members or invites left on a global shelf", n)
	}

	// Alice, a plain user, still edits it and its books; bob no longer can.
	do(alice, "PATCH", aPath, `{"name":"Alice's, for all"}`, http.StatusOK)
	do(alice, "DELETE", aPath+"/books/"+books[0], "", http.StatusNoContent)
	do(alice, "PATCH", aPath, `{"featured":true}`, http.StatusForbidden)
	do(bob, "PUT", aPath+"/books/"+books[0], "", http.StatusForbidden)
	// It's on everyone's list of global shelves, editable by Alice only
	// among the plain users.
	for _, c := range []struct {
		u    *User
		edit bool
	}{{alice, true}, {bob, false}, {ed, true}} {
		_, global, err := listShelves(c.u)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, s := range global {
			if s.ID == got.ID {
				found = true
				if s.CanEdit != c.edit {
					t.Errorf("%s: can_edit %v, want %v", c.u.Username, s.CanEdit, c.edit)
				}
			}
		}
		if !found {
			t.Errorf("%s doesn't see the promoted shelf among global ones", c.u.Username)
		}
	}
	for _, m := range shelfMarks(alice, books[0]) {
		if m.ID == got.ID && (!m.Global || !m.CanEdit) {
			t.Errorf("alice's book popup mark: %+v", m)
		}
	}
	// The shelf's page: same link, Make global gone.
	if page := do(alice, "GET", "/shelf/"+itoa(got.ID), "", http.StatusOK).Body.String(); strings.Contains(page, `data-shelf-action="promote"`) {
		t.Error("a global shelf's page offers Make global")
	}
	if page := do(admin, "GET", "/shelf/"+itoa(got.ID), "", http.StatusOK).Body.String(); !strings.Contains(page, "global shelf") {
		t.Error("the promoted shelf's page doesn't say it's global")
	}

	// Make global is offered to whoever may promote.
	other := create(ed, "Another")
	if page := do(ed, "GET", "/shelf/"+strings.TrimPrefix(other, "/api/shelves/"), "", http.StatusOK).Body.String(); !strings.Contains(page, `data-shelf-action="promote"`) {
		t.Error("an editor's own shelf page doesn't offer Make global")
	}

	// Editors create global shelves too.
	do(ed, "POST", "/api/shelves", `{"name":"Picks","global":true}`, http.StatusCreated)
	do(alice, "POST", "/api/shelves", `{"name":"Picks","global":true}`, http.StatusForbidden)
}
