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
	// One its owner keeps private isn't anyone else's to promote.
	private := create(bob, "Bob's private")
	do(bob, "PATCH", private, `{"private":true}`, http.StatusOK)
	do(admin, "POST", private+"/promote", "", http.StatusForbidden)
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

// Admins and editors see other readers' shelves (listReaderShelves, their
// pages read-only); an owner can keep one private: from editors, and from
// anyone else making it global. Admins still see it.
func TestReaderShelvesAndPrivate(t *testing.T) {
	alice, books := setupLibraryAndUser(t, 1) // "reader"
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
	var open, closed Shelf
	_ = json.Unmarshal(do(alice, "POST", "/api/shelves", `{"name":"Open"}`, http.StatusCreated).Body.Bytes(), &open)
	_ = json.Unmarshal(do(alice, "POST", "/api/shelves", `{"name":"Closed"}`, http.StatusCreated).Body.Bytes(), &closed)
	openAPI, closedAPI := "/api/shelves/"+itoa(open.ID), "/api/shelves/"+itoa(closed.ID)
	do(alice, "PUT", closedAPI+"/books/"+books[0], "", http.StatusNoContent)
	do(alice, "PATCH", closedAPI, `{"private":true}`, http.StatusOK)
	// Private and shared don't go together.
	do(alice, "PATCH", closedAPI, `{"shared":true}`, http.StatusBadRequest)
	do(alice, "PATCH", openAPI, `{"shared":true,"private":true}`, http.StatusBadRequest)

	ids := func(u *User) map[int64]bool {
		t.Helper()
		ss, err := listReaderShelves(u)
		if err != nil {
			t.Fatal(err)
		}
		m := map[int64]bool{}
		for _, s := range ss {
			if s.Owner != "reader" || !s.StaffView {
				t.Errorf("%s: reader shelf %+v", u.Username, s)
			}
			m[s.ID] = true
		}
		return m
	}
	if m := ids(ed); !m[open.ID] || m[closed.ID] {
		t.Errorf("editor sees %v; want Open, not Closed", m)
	}
	if m := ids(admin); !m[open.ID] || !m[closed.ID] {
		t.Errorf("admin sees %v; want both", m)
	}
	if m := ids(bob); len(m) != 0 {
		t.Errorf("a plain user sees readers' shelves: %v", m)
	}
	// Shared shelves are in their own list, not this one.
	do(alice, "PATCH", openAPI, `{"shared":true}`, http.StatusOK)
	if ids(ed)[open.ID] {
		t.Error("a shared shelf is also among readers' shelves")
	}
	do(alice, "PATCH", openAPI, `{"shared":false}`, http.StatusOK)

	// Pages: editors and admins read Open; Closed only admins; bob neither.
	page := func(who *User, s Shelf, want int) string {
		t.Helper()
		return do(who, "GET", "/shelf/"+itoa(s.ID), "", want).Body.String()
	}
	if p := page(ed, open, http.StatusOK); !strings.Contains(p, "reader&#39;s shelf") || strings.Contains(p, `data-shelf-action="pin"`) ||
		strings.Contains(p, `data-shelf-action="edit"`) || strings.Contains(p, `data-shelf-action="promote"`) {
		t.Error("editor's view of a reader's shelf: want read-only, no pin, no Make global")
	}
	page(ed, closed, http.StatusNotFound)
	page(bob, open, http.StatusNotFound)
	if p := page(admin, closed, http.StatusOK); !strings.Contains(p, "private") || strings.Contains(p, `data-shelf-action="promote"`) {
		t.Error("admin's view of a private shelf: want it marked private, without Make global")
	}
	if p := page(admin, open, http.StatusOK); !strings.Contains(p, `data-shelf-action="promote"`) {
		t.Error("admin's view of a reader's shelf: want Make global")
	}
	// Seeing isn't pinning, editing or adding books.
	do(ed, "PUT", "/api/me/pins/"+itoa(open.ID), "", http.StatusNotFound)
	do(ed, "PATCH", openAPI, `{"name":"x"}`, http.StatusNotFound)
	do(admin, "PUT", openAPI+"/books/"+books[0], "", http.StatusNotFound)

	// Promoting: not a private shelf, not even by an admin; nor by an
	// editor, not their own.
	do(admin, "POST", closedAPI+"/promote", "", http.StatusForbidden)
	do(ed, "POST", closedAPI+"/promote", "", http.StatusNotFound)
	do(ed, "POST", openAPI+"/promote", "", http.StatusForbidden)
	// An editor's own private shelf is theirs to promote; it's no longer private.
	var mine Shelf
	_ = json.Unmarshal(do(ed, "POST", "/api/shelves", `{"name":"Mine"}`, http.StatusCreated).Body.Bytes(), &mine)
	do(ed, "PATCH", "/api/shelves/"+itoa(mine.ID), `{"private":true}`, http.StatusOK)
	var got Shelf
	_ = json.Unmarshal(do(ed, "POST", "/api/shelves/"+itoa(mine.ID)+"/promote", "", http.StatusOK).Body.Bytes(), &got)
	if !got.Global || got.Private {
		t.Fatalf("promoted own private shelf: %+v", got)
	}
	do(ed, "PATCH", "/api/shelves/"+itoa(mine.ID), `{"private":true}`, http.StatusBadRequest)
	// The admin promotes Open; Alice keeps editing it.
	do(admin, "POST", openAPI+"/promote", "", http.StatusOK)
	do(alice, "PATCH", openAPI, `{"name":"Open to all"}`, http.StatusOK)
}
