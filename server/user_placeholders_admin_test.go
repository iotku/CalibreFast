package main

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const upD = "dddddddd-0000-4000-8000-000000000004"

func adminUserPHMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /missing", requireEditor(missingPageHandler))
	mux.HandleFunc("GET /missing/users/{key}", requireAdminUser(missingUsersPageHandler))
	mux.HandleFunc("POST /api/admin/user-placeholders/fill", requireAdminUser(adminUserPHFillHandler))
	mux.HandleFunc("POST /api/admin/user-placeholders/promote", requireAdminUser(adminUserPHPromoteHandler))
	mux.HandleFunc("GET /admin/users", requireAdminUser(adminUsersPage))
	mux.HandleFunc("POST /api/admin/users/{id}/import-allowance/reset", requireAdminUser(adminImportAllowanceResetHandler))
	return mux
}

// staffUsers: an admin and an editor besides setupLibraryAndUser's reader.
func staffUsers(t *testing.T) (admin, editor *User) {
	t.Helper()
	admin, err := createUser("boss", "longenough-pw", true)
	if err != nil {
		t.Fatal(err)
	}
	editor, err = createUser("editor", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appDB.Exec(`UPDATE users SET is_editor = 1 WHERE id = ?`, editor.ID); err != nil {
		t.Fatal(err)
	}
	editor.IsEditor = true
	return admin, editor
}

func addAnnotation(t *testing.T, uid int64, uuid, client, text string) {
	t.Helper()
	if _, err := appDB.Exec(`INSERT INTO annotations (user_id, book_uuid, client_id, format, anchor, text, note, created_at, updated_at)
		VALUES (?, ?, ?, 'epub', 'cfi', ?, 'a note', 1000, 1000)`, uid, uuid, client, text); err != nil {
		t.Fatal(err)
	}
}

func findGroup(t *testing.T, title string) userPHGroup {
	t.Helper()
	gs, err := userPlaceholderGroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range gs {
		if g.Title == title {
			return g
		}
	}
	t.Fatalf("no group %q in %+v", title, gs)
	return userPHGroup{}
}

func TestAdminUserPlaceholders(t *testing.T) {
	u, b := setupLibraryAndUser(t, 3)
	admin, editor := staffUsers(t)
	other, err := createUser("other", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	origWrites, origData := allowWrites, dataDir
	allowWrites, dataDir = true, t.TempDir()
	placeholdersChanged()
	t.Cleanup(func() { allowWrites, dataDir = origWrites, origData; placeholdersChanged() })

	// The same ISBN, under other titles and uuids: one group.
	mustSaveUserPlaceholder(t, u.ID, upA, userPlaceholderMeta{Title: "Shared Edition", Authors: []string{"Zed"}, ISBNs: []string{"9780306406157"}})
	mustSaveUserPlaceholder(t, other.ID, upB, userPlaceholderMeta{Title: "Shared Edition (Reissue)", ISBNs: []string{"0-306-40615-2"}})
	// No ISBN: the same title by the same author, named two ways.
	mustSaveUserPlaceholder(t, u.ID, upC, userPlaceholderMeta{Title: "Lonely Road", Authors: []string{"Ashton, Hugh"}, Series: "Roads", SeriesIndex: 2})
	mustSaveUserPlaceholder(t, other.ID, upD, userPlaceholderMeta{Title: "Lonely Road", Authors: []string{"Hugh Ashton"}, Publisher: "Pub"})
	// The same title by someone else: a group of its own.
	mustSaveUserPlaceholder(t, other.ID, "eeeeeeee-0000-4000-8000-000000000005", userPlaceholderMeta{Title: "Lonely Road", Authors: []string{"Nobody Else"}})

	// Saved, in each user's order, around the placeholders.
	setWanted(t, u.ID, b[0], 0, 100)
	setWanted(t, u.ID, upA, 1, 101)
	setWanted(t, u.ID, b[1], 2, 102)
	setWanted(t, other.ID, upB, 0, 100)
	setWanted(t, other.ID, b[0], 1, 101)
	addAnnotation(t, u.ID, upA, "u-a", "<script>alert(1)</script>")
	addAnnotation(t, other.ID, upB, "o-b", "theirs")
	addAnnotation(t, u.ID, upC, "u-c", "road words")
	addAnnotation(t, other.ID, upD, "o-d", "more road")

	isbnGroup := findGroup(t, "Shared Edition")
	if len(isbnGroup.Members) != 2 || !slices.Equal(isbnGroup.ISBNs, []string{"9780306406157"}) {
		t.Fatalf("ISBN group: %+v", isbnGroup)
	}
	if m := isbnGroup.Members[0]; m.Username != "other" || m.Status != "wanted" || m.Annotations != 1 {
		t.Errorf("member: %+v", m)
	}
	titleGroup := findGroup(t, "Lonely Road")
	if len(titleGroup.Members) != 2 {
		t.Fatalf("title group: %+v", titleGroup)
	}
	gs, _ := userPlaceholderGroups()
	if len(gs) != 3 {
		t.Errorf("%d groups, want 3", len(gs))
	}
	keys := map[string]bool{}
	for _, g := range gs {
		if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(g.Key) || keys[g.Key] {
			t.Errorf("group key %q", g.Key)
		}
		keys[g.Key] = true
	}

	mux := adminUserPHMux()
	// The section: admins only.
	page := call(t, mux, admin, "GET", "/missing", "").Body.String()
	if !strings.Contains(page, "Users' books not in the library") || !strings.Contains(page, isbnGroup.Href()) || !strings.Contains(page, ">other<") {
		t.Error("the admin's /missing lacks the users' section")
	}
	if page := call(t, mux, editor, "GET", "/missing", "").Body.String(); strings.Contains(page, "Users' books") || strings.Contains(page, "Shared Edition") {
		t.Error("an editor sees users' books")
	}
	if rec := call(t, mux, u, "GET", "/missing", ""); rec.Code != http.StatusNotFound {
		t.Errorf("a reader's /missing: %d", rec.Code)
	}
	// The group's page.
	detail := "/missing/users/" + isbnGroup.Key
	rec := call(t, mux, admin, "GET", detail, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "&lt;script&gt;alert(1)&lt;/script&gt;") || !strings.Contains(rec.Body.String(), "a note") {
		t.Errorf("detail: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "<script>alert(1)") {
		t.Error("an annotation's text unescaped")
	}
	if rec := call(t, mux, admin, "GET", "/missing/users/"+strings.Repeat("0", 32), ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown group: %d", rec.Code)
	}
	fillBody := `{"key":"` + isbnGroup.Key + `","book_uuid":"` + b[2] + `"}`
	promoteBody := `{"key":"` + titleGroup.Key + `"}`
	for _, who := range []*User{editor, u} {
		if rec := call(t, mux, who, "GET", detail, ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: detail %d", who.Username, rec.Code)
		}
		if rec := call(t, mux, who, "POST", "/api/admin/user-placeholders/fill", fillBody); rec.Code != http.StatusNotFound {
			t.Errorf("%s: fill %d", who.Username, rec.Code)
		}
		if rec := call(t, mux, who, "POST", "/api/admin/user-placeholders/promote", promoteBody); rec.Code != http.StatusNotFound {
			t.Errorf("%s: promote %d", who.Username, rec.Code)
		}
	}
	for _, path := range []string{"/api/admin/user-placeholders/fill", "/api/admin/user-placeholders/promote"} {
		if rec := call(t, mux, admin, "GET", path, ""); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: %d", path, rec.Code)
		}
	}
	for _, bad := range []string{`{"key":"` + isbnGroup.Key + `","book_uuid":"nope"}`, `{"key":"` + isbnGroup.Key + `","book_uuid":"` + upC + `"}`, `[`} {
		if rec := call(t, mux, admin, "POST", "/api/admin/user-placeholders/fill", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("fill %s: %d", bad, rec.Code)
		}
	}
	if rec := call(t, mux, admin, "POST", "/api/admin/user-placeholders/fill", `{"key":"../x","book_uuid":"`+b[2]+`"}`); rec.Code != http.StatusNotFound {
		t.Errorf("fill a bad key: %d", rec.Code)
	}

	// Fill with a library book: both users' rows move, in their order.
	rec = call(t, mux, admin, "POST", "/api/admin/user-placeholders/fill", fillBody)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"filled":2`) {
		t.Fatalf("fill: %d %s", rec.Code, rec.Body)
	}
	if userPlaceholder(u.ID, upA) != nil || userPlaceholder(other.ID, upB) != nil {
		t.Error("filled, yet still there")
	}
	if got, _ := wantedInOrder(u); !slices.Equal(got, []string{b[0], b[2], b[1]}) {
		t.Errorf("u's Saved: %v", got)
	}
	if got, _ := wantedInOrder(other); !slices.Equal(got, []string{b[2], b[0]}) {
		t.Errorf("other's Saved: %v", got)
	}
	for _, uid := range []int64{u.ID, other.ID} {
		if n := userBookCounts(t, uid, b[2])["annotations"]; n != 1 {
			t.Errorf("user %d: %d annotations on the book", uid, n)
		}
		ns, err := userNotifications(uid)
		if err != nil || len(ns) != 1 || ns[0].Kind != notifyUserPlaceholderFilled || ns[0].BookUUID != b[2] {
			t.Errorf("user %d's notifications: %+v %v", uid, ns, err)
		}
	}
	var logged int
	if err := appDB.QueryRow(`SELECT COUNT(*) FROM edit_log WHERE kind = ? AND target = ? AND user_id = ?`, logKindUserPlaceholder, b[2], admin.ID).Scan(&logged); err != nil || logged != 1 {
		t.Errorf("edit log: %d %v", logged, err)
	}
	if rec := call(t, mux, admin, "POST", "/api/admin/user-placeholders/fill", fillBody); rec.Code != http.StatusNotFound {
		t.Errorf("fill again: %d", rec.Code)
	}

	// Promote: one global placeholder, which the users' data follows to the
	// library book when it comes.
	// Like POST /api/placeholders, it doesn't need -allow-writes.
	allowWrites = false
	rec = call(t, mux, admin, "POST", "/api/admin/user-placeholders/promote", promoteBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("promote: %d %s", rec.Code, rec.Body)
	}
	var ans struct {
		Filled int    `json:"filled"`
		UUID   string `json:"uuid"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || ans.Filled != 2 {
		t.Fatalf("promote: %s %v", rec.Body, err)
	}
	var made []*placeholder
	for _, p := range allPlaceholders() {
		if p.Meta.Title == "Lonely Road" {
			made = append(made, p)
		}
	}
	if len(made) != 1 || made[0].UUID != ans.UUID || made[0].Meta.Series != "Roads" || made[0].Meta.SeriesIndex != "2" || made[0].Meta.Publisher != "Pub" {
		t.Fatalf("placeholders made: %+v", made)
	}
	if err := appDB.QueryRow(`SELECT COUNT(*) FROM edit_log WHERE user_id = ? AND ((kind = ? AND action = 'add placeholder') OR kind = ?) AND target = ?`,
		admin.ID, logKindPlaceholder, logKindUserPlaceholder, ans.UUID).Scan(&logged); err != nil || logged != 2 {
		t.Errorf("promote's edit log: %d %v", logged, err)
	}
	allowWrites = true
	// The users are told it's listed as missing, not that it's here.
	for _, uid := range []int64{u.ID, other.ID} {
		ns, err := userNotifications(uid)
		if err != nil || len(ns) != 2 || ns[0].Kind != notifyUserPlaceholderListed || ns[0].BookUUID != ans.UUID || ns[0].Href != "/missing/"+ans.UUID {
			t.Errorf("user %d's notifications after promote: %+v %v", uid, ns, err)
		}
	}
	if userPlaceholder(other.ID, "eeeeeeee-0000-4000-8000-000000000005") == nil {
		t.Error("another author's book was promoted too")
	}
	_, entries := newUpload(t)
	got, _, err := addBookToLibrary(&UploadedBookMeta{OPFMetadata: OPFMetadata{Title: "Lonely Road", Creators: []string{"Hugh Ashton"}}}, entries)
	if err != nil {
		t.Fatal(err)
	}
	if placeholderByUUID(ans.UUID) != nil {
		t.Fatal("the library book didn't replace the placeholder")
	}
	for _, uid := range []int64{u.ID, other.ID} {
		if n := userBookCounts(t, uid, got)["annotations"]; n != 1 {
			t.Errorf("user %d: %d annotations on the library book", uid, n)
		}
	}

	// Admins have no route to delete a user's placeholder.
	src, err := os.ReadFile("server/routes.go")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`"DELETE /api/admin/user-placeholders`).Match(src) {
		t.Error("an admin delete route for users' placeholders")
	}
}

// An admin resets a user's import allowance; nobody else can.
func TestAdminImportAllowanceReset(t *testing.T) {
	u, _ := setupLibraryAndUser(t, 0)
	admin, editor := staffUsers(t)
	if _, err := appDB.Exec(`INSERT INTO account_import_usage (user_id, bytes, imports, last_at) VALUES (?, 5000, 2, 1)`, u.ID); err != nil {
		t.Fatal(err)
	}
	mux := adminUserPHMux()
	path := "/api/admin/users/" + itoa(u.ID) + "/import-allowance/reset"
	if page := call(t, mux, admin, "GET", "/admin/users", "").Body.String(); !strings.Contains(page, "4 KB") || !strings.Contains(page, `data-action="import-reset"`) {
		t.Error("the admin user page doesn't show what was imported")
	}
	for _, who := range []*User{editor, u} {
		if rec := call(t, mux, who, "POST", path, ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", who.Username, rec.Code)
		}
	}
	if rec := call(t, mux, admin, "GET", path, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", rec.Code)
	}
	if rec := call(t, mux, admin, "POST", "/api/admin/users/999/import-allowance/reset", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown user: %d", rec.Code)
	}
	if rec := call(t, mux, admin, "POST", path, ""); rec.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body)
	}
	var bytes, imports int64
	if err := appDB.QueryRow(`SELECT bytes, imports FROM account_import_usage WHERE user_id = ?`, u.ID).Scan(&bytes, &imports); err != nil || bytes != 0 || imports != 2 {
		t.Errorf("after the reset: %d %d %v", bytes, imports, err)
	}
	var logged int
	if err := appDB.QueryRow(`SELECT COUNT(*) FROM edit_log WHERE kind = ? AND target = ? AND user_id = ?`, logKindAccount, itoa(u.ID), admin.ID).Scan(&logged); err != nil || logged != 1 {
		t.Errorf("edit log: %d %v", logged, err)
	}
}

// A shelf's entries (its page, its card's covers and Home's row) show the
// viewer's own books not in the library, unless they hide them, and
// nobody else's.
func TestShelfShowsViewersOwnPlaceholders(t *testing.T) {
	u, b := setupLibraryAndUser(t, 1)
	mustSaveUserPlaceholder(t, u.ID, upA, userPlaceholderMeta{Title: "Brought Along"})
	res, err := appDB.Exec(`INSERT INTO shelves (owner_id, name, created_at, updated_at) VALUES (?, 'Mine', 0, 0)`, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	shelf, _ := res.LastInsertId()
	for i, id := range []string{upA, b[0]} {
		if _, err := appDB.Exec(`INSERT INTO shelf_books (shelf_id, book_uuid, added_at, position) VALUES (?, ?, ?, ?)`, shelf, id, i, i); err != nil {
			t.Fatal(err)
		}
	}
	uuids := func(viewer *User) []string {
		t.Helper()
		row := []homeShelf{{Kind: "shelf", ID: shelf}}
		if err := fillShelfBooksFor(viewer, row, false); err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, bk := range row[0].Books {
			out = append(out, bk.UUID)
		}
		return out
	}
	if got := uuids(u); !slices.Equal(got, []string{upA, b[0]}) {
		t.Errorf("the owner's row: %v", got)
	}
	if got := uuids(nil); !slices.Equal(got, []string{b[0]}) {
		t.Errorf("nobody's row: %v", got)
	}
	if _, err := appDB.Exec(`INSERT INTO user_prefs (user_id, prefs) VALUES (?, '{"format":"last","track_reading":true,"hide_user_placeholders":true}')`, u.ID); err != nil {
		t.Fatal(err)
	}
	if got := uuids(u); !slices.Equal(got, []string{b[0]}) {
		t.Errorf("hidden on request: %v", got)
	}
}
