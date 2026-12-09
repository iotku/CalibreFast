package main

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Thousands of placeholders under one title, each by someone else: grouped
// without comparing every pair, and still matched where they should be.
func TestUserPlaceholderGroupsManySameTitle(t *testing.T) {
	setupTestAppDB(t)
	makeUsers(t, 1, 2)
	const n = 5000
	tx, err := appDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		uuid := fmt.Sprintf("%08x-0000-4000-8000-000000000000", i+1)
		if _, err := saveUserPlaceholder(tx, 1, uuid, userPlaceholderMeta{Title: "Untitled", Authors: []string{"Author Number" + strconv.Itoa(i)}}, ""); err != nil {
			t.Fatal(err)
		}
	}
	// Two that join a group: "Number0, Author" by the comma form, and a
	// subtitle on one side only.
	if _, err := saveUserPlaceholder(tx, 2, "ffffffff-0000-4000-8000-000000000001", userPlaceholderMeta{Title: "Untitled", Authors: []string{"Number0, Author"}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := saveUserPlaceholder(tx, 2, "ffffffff-0000-4000-8000-000000000002", userPlaceholderMeta{Title: "Untitled: A Story", Authors: []string{"Author Number1"}}, ""); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	userPlaceholdersChanged()
	start := time.Now()
	gs, err := userPlaceholderGroups()
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("grouping %d took %s", n, took)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != n {
		t.Errorf("%d groups, want %d", len(gs), n)
	}
	sizes := map[int]int{}
	for _, g := range gs {
		sizes[len(g.Members)]++
	}
	if sizes[2] != 2 || sizes[1] != n-2 {
		t.Errorf("group sizes %v", sizes)
	}
}

// A placeholder whose user turned a book down isn't filled with it by
// itself, though it is with another; by hand, it still can be.
func TestUserPlaceholderRefused(t *testing.T) {
	setupTestAppDB(t)
	makeUsers(t, 1)
	const (
		refused = "11111111-2222-4333-8444-555555555555"
		other   = "66666666-2222-4333-8444-555555555555"
	)
	m := userPlaceholderMeta{Title: "Road", Authors: []string{"Hugh Ashton"}, ISBNs: []string{"9780306406157"}}
	refuseUserPlaceholderTarget(&m, refused)
	mustSaveUserPlaceholder(t, 1, upA, m)
	if p := userPlaceholder(1, upA); p == nil || !slices.Equal(p.Meta.Refused, []string{refused}) {
		t.Fatalf("stored: %+v", p)
	}
	book := func(uuid string, isbn bool) userPHLibBook {
		b := userPHLibBook{uuid: uuid, title: "Road", authors: []string{"Ashton, Hugh"}, isbns: map[string]bool{}}
		if isbn {
			b.isbns["9780306406157"] = true
		}
		return b
	}
	resolveUserPlaceholdersFor([]userPHLibBook{book(refused, true), book(refused, false)})
	if userPlaceholder(1, upA) == nil {
		t.Fatal("filled with a book its user turned down")
	}
	resolveUserPlaceholdersFor([]userPHLibBook{book(other, false)})
	if userPlaceholder(1, upA) != nil {
		t.Fatal("not filled with another by title and author")
	}

	mustSaveUserPlaceholder(t, 1, upB, m)
	if err := fillUserPlaceholder(1, upB, refused, false); err != nil {
		t.Errorf("filling by hand with a refused book: %v", err)
	}
}

func TestCleanUserPlaceholderRefused(t *testing.T) {
	var in []string
	for i := range 30 {
		in = append(in, fmt.Sprintf("%08x-0000-4000-8000-000000000000", i))
	}
	in = append(in, "../x", "", in[0]) // bad ones, and the first again: now the latest
	got := cleanUserPlaceholderMeta(userPlaceholderMeta{Title: "x", Refused: in}).Refused
	if len(got) != maxUPRefused || got[len(got)-1] != in[0] || slices.Contains(got, in[1]) || slices.Contains(got, "../x") {
		t.Errorf("refused: %v", got)
	}
}

// A set read before a change, stored after it was announced, isn't used.
func TestUserPlaceholderCacheGeneration(t *testing.T) {
	setupTestAppDB(t)
	makeUsers(t, 1)
	userPlaceholdersChanged()
	once := true
	userPlaceholdersReadHook = func() {
		if once {
			once = false
			// A change commits after the loader has read the table.
			if _, err := saveUserPlaceholder(appDB, 1, upA, userPlaceholderMeta{Title: "Late"}, ""); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { userPlaceholdersReadHook = nil })
	if n := len(allUserPlaceholders()); n != 0 {
		t.Fatalf("first read saw %d", n)
	}
	if userPlaceholder(1, upA) == nil {
		t.Error("a stale set was kept after the change")
	}
}

// hide_user_placeholders applies to Favorites and to the year's finished
// books on the stats page.
func TestHideUserPlaceholdersFavoritesAndStats(t *testing.T) {
	u, books := setupLibraryAndUser(t, 1)
	mustSaveUserPlaceholder(t, u.ID, upA, userPlaceholderMeta{Title: "Brought"})
	for _, id := range []string{books[0], upA} {
		if _, err := appDB.Exec(`INSERT INTO favorites (user_id, book_uuid, created_at) VALUES (?, ?, 1)`, u.ID, id); err != nil {
			t.Fatal(err)
		}
		if _, err := appDB.Exec(`INSERT INTO reading_events (user_id, book_uuid, kind, at) VALUES (?, ?, 'finished', ?)`, u.ID, id, time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
	}
	mux := userPlaceholderMux()
	for _, hide := range []bool{false, true} {
		if rec := call(t, mux, u, "PUT", "/api/me/prefs", `{"hide_user_placeholders":`+strconv.FormatBool(hide)+`}`); rec.Code != http.StatusNoContent {
			t.Fatalf("prefs: %d %s", rec.Code, rec.Body)
		}
		want := []string{books[0], upA}
		if hide {
			want = []string{books[0]}
		}
		got := myListUUIDs(t, mux, u, "/me/favorites?api=1&page=1")
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("hide %v: favorites %v, want %v", hide, got, want)
		}
		ans, err := userStats(u, time.Now(), 0)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, b := range ans.Year.Books {
			ids = append(ids, b.UUID)
		}
		slices.Sort(ids)
		if !slices.Equal(ids, want) || ans.Year.Finished != 2 {
			t.Errorf("hide %v: stats books %v (%d finished), want %v", hide, ids, ans.Year.Finished, want)
		}
	}
}

// A book that left the library is exported as the recycling bin keeps it,
// or as the placeholder it was; one nothing is known of only when the
// user's reading is on it.
func TestAccountExportGoneBooks(t *testing.T) {
	db := setupRecycleLibrary(t)
	gone := addRecycleTestBook(t, db, "Gone Book", []string{"Ashton, Hugh"}, nil)
	if err := catalogFlush(); err != nil {
		t.Fatal(err)
	}
	u, err := createUser("reader", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	const (
		oldPH      = "77777777-0000-4000-8000-000000000001"
		unknownFav = "77777777-0000-4000-8000-000000000002"
		unknownRd  = "77777777-0000-4000-8000-000000000003"
	)
	if _, err := appDB.Exec(`INSERT INTO placeholders (uuid, meta, created_at, updated_at, deleted_at, replaced_by) VALUES (?, ?, 1, 1, 2, 'a-book-since-gone')`,
		oldPH, `{"title":"Was A Placeholder","creators":["Someone"]}`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{gone.uuid, oldPH, unknownFav} {
		if _, err := appDB.Exec(`INSERT INTO favorites (user_id, book_uuid, created_at) VALUES (?, ?, 1)`, u.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := appDB.Exec(`INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at) VALUES (?, ?, 'finished', 'manual', 1)`, u.ID, unknownRd); err != nil {
		t.Fatal(err)
	}
	if _, err := recycleBooks([]string{gone.uuid}, "admin"); err != nil {
		t.Fatal(err)
	}
	if bookExists(gone.uuid) {
		t.Fatal("still in the library")
	}
	d, err := readAccountData(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*accountBook{}
	for _, b := range d.books {
		got[b.UUID] = b
	}
	if b := got[gone.uuid]; b == nil || b.Kind != "book" || b.Identity.Title != "Gone Book" ||
		!slices.Equal(b.Identity.Authors, []string{"Ashton, Hugh"}) || b.Identity.Publisher != "Pub Gone Book" {
		t.Errorf("recycled book: %+v", b)
	}
	if b := got[oldPH]; b == nil || b.Kind != "placeholder" || b.Identity.Title != "Was A Placeholder" || !slices.Equal(b.Identity.Authors, []string{"Someone"}) {
		t.Errorf("replaced placeholder: %+v", b)
	}
	if b := got[unknownFav]; b != nil {
		t.Errorf("an unknown book with only a favorite: %+v", b)
	}
	if b := got[unknownRd]; b == nil || b.Kind != accountKindUnknown || b.Identity.Title != unknownBookTitle {
		t.Errorf("an unknown book with a status: %+v", b)
	}
}

// The user placeholder's Refused stays on this server.
func TestAccountExportNoRefused(t *testing.T) {
	setupTestAppDB(t)
	makeUsers(t, 1)
	m := userPlaceholderMeta{Title: "Mine"}
	refuseUserPlaceholderTarget(&m, "11111111-2222-4333-8444-555555555555")
	mustSaveUserPlaceholder(t, 1, upA, m)
	d, err := readAccountData(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.books) != 1 || d.books[0].Kind != "user_placeholder" || len(d.books[0].Identity.Refused) != 0 {
		t.Errorf("exported: %+v", d.books)
	}
	if strings.Contains(fmt.Sprint(d.books[0].Identity), "11111111") {
		t.Error("refused uuid exported")
	}
}
