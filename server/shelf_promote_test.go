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
	// Made private from the start, it's private too.
	var s Shelf
	_ = json.Unmarshal(do(bob, "POST", "/api/shelves", `{"name":"Born private","private":true}`, http.StatusCreated).Body.Bytes(), &s)
	if !s.Private {
		t.Error("\"private\" was ignored when making a shelf")
	}
	do(ed, "PATCH", "/api/shelves/"+itoa(s.ID), `{"name":"x"}`, http.StatusNotFound)
	do(admin, "POST", private+"/promote", "", http.StatusForbidden)
	// GET is not a way to promote.
	do(admin, "GET", aPath+"/promote", "", http.StatusMethodNotAllowed)

	// An editor promotes their own; it keeps its id and books, and they
	// still edit it (as an editor anyway).
	ePath := create(ed, "Editor's")
	do(ed, "PUT", ePath+"/books/"+books[0], "", http.StatusNoContent)
	do(ed, "PUT", ePath+"/books/"+books[1], "", http.StatusNoContent)
	// The owner's own order of its books (here the reverse of when they
	// were added) survives promotion.
	ePos := func() string {
		t.Helper()
		var order string
		if err := appDB.QueryRow(`SELECT group_concat(book_uuid, ',') FROM (SELECT book_uuid FROM shelf_books
			WHERE shelf_id = ? ORDER BY position)`, strings.TrimPrefix(ePath, "/api/shelves/")).Scan(&order); err != nil {
			t.Fatal(err)
		}
		return order
	}
	mustExec(t, appDB, `UPDATE shelf_books SET position = CASE book_uuid WHEN ?1 THEN 0 ELSE 1 END
		WHERE shelf_id = ?2`, books[1], strings.TrimPrefix(ePath, "/api/shelves/"))
	var got Shelf
	_ = json.Unmarshal(do(ed, "POST", ePath+"/promote", "", http.StatusOK).Body.Bytes(), &got)
	if !got.Global || "/api/shelves/"+itoa(got.ID) != ePath || got.Count != 2 || !got.CanEdit {
		t.Fatalf("promoted: %+v", got)
	}
	if o := ePos(); o != books[1]+","+books[0] {
		t.Fatalf("book order after promoting: %s, want %s,%s", o, books[1], books[0])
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
	var members, invites int
	_ = appDB.QueryRow(`SELECT (SELECT COUNT(*) FROM shelf_members WHERE shelf_id = ?1),
		(SELECT COUNT(*) FROM shelf_invites WHERE shelf_id = ?1)`, got.ID).Scan(&members, &invites)
	if members != 1 || invites != 0 {
		t.Fatalf("after promoting: %d members (want bob), %d invites (want none)", members, invites)
	}
	// Alice and bob are told; carol (only invited) isn't.
	for _, c := range []struct {
		name string
		id   int64
		want int
	}{{"reader", alice.ID, 1}, {"bob", bob.ID, 1}} {
		ns, _ := userNotifications(c.id)
		k := 0
		for _, n := range ns {
			if n.Kind == notifyShelfPromoted {
				k++
				if n.Subject != "Alice's" || n.Title != "boss" || n.Href != "/shelf/"+itoa(got.ID) {
					t.Errorf("%s's notification: %+v", c.name, n)
				}
			}
		}
		if k != c.want {
			t.Errorf("%s has %d shelf_promoted notifications, want %d", c.name, k, c.want)
		}
	}

	// Alice, a plain user, still edits it and its books; bob its books.
	do(alice, "PATCH", aPath, `{"name":"Alice's, for all"}`, http.StatusOK)
	do(alice, "DELETE", aPath+"/books/"+books[0], "", http.StatusNoContent)
	do(alice, "PATCH", aPath, `{"featured":true}`, http.StatusForbidden)
	do(bob, "PUT", aPath+"/books/"+books[0], "", http.StatusNoContent)
	do(bob, "PATCH", aPath, `{"name":"Bob's"}`, http.StatusForbidden)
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

// A global shelf's people (shelf_members.go): admins and editors add helpers
// (told at once) and remove them or the former owner; helpers and plain
// users can't; helpers and the former owner can leave.
func TestGlobalShelfPeople(t *testing.T) {
	alice, books := setupLibraryAndUser(t, 1) // "reader"
	bob, _ := createUser("bob", "longenough-pw", false)
	ed, _ := createUser("eddie", "longenough-pw", false)
	mustExec(t, appDB, `UPDATE users SET is_editor = 1 WHERE id = ?`, ed.ID)
	ed.IsEditor = true
	admin, _ := createUser("boss", "longenough-pw", true)
	mux := memberMux()
	mux.HandleFunc("POST /api/shelves/{id}/promote", requireUser(shelfPromoteHandler))
	mux.HandleFunc("POST /api/shelves/{id}/members", requireUser(shelfAddMemberHandler))
	do := func(who *User, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := call(t, mux, who, method, path, body)
		if rec.Code != want {
			t.Fatalf("%s %s %s: %d %s (want %d)", method, path, body, rec.Code, rec.Body, want)
		}
		return rec
	}
	var s Shelf
	_ = json.Unmarshal(do(alice, "POST", "/api/shelves", `{"name":"Hers"}`, http.StatusCreated).Body.Bytes(), &s)
	path := "/api/shelves/" + itoa(s.ID)
	// Not on a personal shelf: its owner invites.
	do(alice, "POST", path+"/members", `{"username":"bob"}`, http.StatusBadRequest)
	do(admin, "POST", path+"/promote", "", http.StatusOK)

	// Only admins and editors add, and only real accounts, once. Not the
	// former owner, a plain user.
	do(alice, "POST", path+"/members", `{"username":"bob"}`, http.StatusForbidden)
	carol, _ := createUser("carol", "longenough-pw", false)
	var added shelfMember
	_ = json.Unmarshal(do(ed, "POST", path+"/members", `{"username":"carol"}`, http.StatusCreated).Body.Bytes(), &added)
	if ns, _ := userNotifications(carol.ID); len(ns) != 1 || ns[0].Kind != notifyShelfHelperAdded || ns[0].Title != "eddie" {
		t.Fatalf("carol's notifications: %+v", ns)
	}
	do(bob, "POST", path+"/members", `{"username":"carol"}`, http.StatusForbidden)
	do(admin, "POST", path+"/members", `{"username":"nobody"}`, http.StatusNotFound)
	do(admin, "POST", path+"/members", `{"username":"reader"}`, http.StatusConflict) // edits it already
	do(admin, "POST", path+"/members", `{"username":"bob"}`, http.StatusCreated)
	do(admin, "POST", path+"/members", `{"username":"bob"}`, http.StatusConflict)
	ns, _ := userNotifications(bob.ID)
	if len(ns) != 1 || ns[0].Kind != notifyShelfHelperAdded || ns[0].Title != "boss" || ns[0].Subject != "Hers" || ns[0].Href != "/shelf/"+itoa(s.ID) {
		t.Fatalf("bob's notifications: %+v", ns)
	}
	do(bob, "PUT", path+"/books/"+books[0], "", http.StatusNoContent)
	if marks := shelfMarks(bob, books[0]); len(marks) != 1 || !marks[0].CanEdit || !marks[0].Has {
		t.Errorf("bob's book popup marks: %+v", marks)
	}

	// Who sees the list: the admin (with the former owner), alice, bob; not
	// an editor who isn't on it.
	var res struct {
		Members     []shelfMember `json:"members"`
		FormerOwner *shelfMember  `json:"former_owner"`
		CanManage   bool          `json:"can_manage"`
	}
	_ = json.Unmarshal(do(admin, "GET", path+"/members", "", http.StatusOK).Body.Bytes(), &res)
	if !res.CanManage || res.FormerOwner == nil || res.FormerOwner.Username != "reader" || len(res.Members) != 2 || res.Members[0].Username != "bob" {
		t.Fatalf("admin's members: %+v", res)
	}
	_ = json.Unmarshal(do(ed, "GET", path+"/members", "", http.StatusOK).Body.Bytes(), &res)
	if !res.CanManage {
		t.Error("an editor can't manage a global shelf's people")
	}
	res.CanManage = false
	_ = json.Unmarshal(do(bob, "GET", path+"/members", "", http.StatusOK).Body.Bytes(), &res)
	if res.CanManage {
		t.Error("a helper can manage a global shelf's people")
	}
	do(alice, "GET", path+"/members", "", http.StatusOK)
	stranger, _ := createUser("dave", "longenough-pw", false)
	do(stranger, "GET", path+"/members", "", http.StatusForbidden)

	// Removing: not by helpers; an editor takes carol off, the admin alice.
	do(bob, "DELETE", path+"/members/"+itoa(alice.ID), "", http.StatusForbidden)
	do(bob, "DELETE", path+"/members/"+itoa(carol.ID), "", http.StatusForbidden)
	do(ed, "DELETE", path+"/members/"+itoa(carol.ID), "", http.StatusNoContent)
	do(admin, "DELETE", path+"/members/"+itoa(alice.ID), "", http.StatusNoContent)
	do(alice, "PATCH", path, `{"name":"x"}`, http.StatusForbidden)
	do(alice, "PUT", path+"/books/"+books[0], "", http.StatusForbidden)
	// Bob leaves; his pin stays (it's still a shelf he sees).
	do(bob, "PUT", "/api/me/pins/"+itoa(s.ID), "", http.StatusNoContent)
	do(bob, "DELETE", path+"/members/"+itoa(bob.ID), "", http.StatusNoContent)
	do(bob, "PUT", path+"/books/"+books[0], "", http.StatusForbidden)
	var pinned int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM shelf_pins WHERE user_id = ? AND shelf_id = ?`, bob.ID, s.ID).Scan(&pinned)
	if pinned != 1 {
		t.Error("leaving a global shelf took its pin off")
	}

	// A former owner can leave too.
	var t2 Shelf
	_ = json.Unmarshal(do(ed, "POST", "/api/shelves", `{"name":"Eddie's"}`, http.StatusCreated).Body.Bytes(), &t2)
	do(ed, "POST", "/api/shelves/"+itoa(t2.ID)+"/promote", "", http.StatusOK)
	if ns, _ := userNotifications(ed.ID); len(ns) != 0 {
		t.Errorf("eddie was told about promoting his own shelf: %+v", ns)
	}
	do(ed, "DELETE", "/api/shelves/"+itoa(t2.ID)+"/members/"+itoa(ed.ID), "", http.StatusNoContent)
	if got, _ := getShelf(t2.ID); got.formerOwner.Valid {
		t.Error("former owner still set after leaving")
	}
}
