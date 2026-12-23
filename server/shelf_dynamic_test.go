package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func dynamicMux() *http.ServeMux {
	mux := shelfMux()
	mux.HandleFunc("POST /api/shelves/{id}/books", requireUser(shelfAddBooksHandler))
	mux.HandleFunc("POST /api/shelves/{id}/invites", requireUser(shelfInviteHandler))
	mux.HandleFunc("GET /api/shelves/query-check", requireUser(shelfQueryCheckHandler))
	mux.HandleFunc("POST /api/shelves/{id}/copy", requireUser(shelfCopyHandler))
	mux.HandleFunc("GET /api/admin/calibre-vls", requireAdminUser(calibreVLsHandler))
	mux.HandleFunc("POST /api/admin/calibre-vls/import", requireAdminUser(calibreVLImportHandler))
	mux.HandleFunc("POST /api/admin/calibre-vls/export", requireWrites(calibreVLExportHandler))
	return mux
}

func shelfTitles(t *testing.T, mux http.Handler, u *User, id int64) []string {
	t.Helper()
	rec := call(t, mux, u, "GET", "/shelf/"+itoa(id)+"?api=1&page=1&sort=title", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("shelf %d: %d %s", id, rec.Code, rec.Body)
	}
	var books []Book
	_ = json.Unmarshal(rec.Body.Bytes(), &books)
	out := []string{}
	for _, b := range books {
		out = append(out, b.Title)
	}
	return out
}

func TestDynamicShelves(t *testing.T) {
	setupTestAppDB(t)
	ids := searchFixture(t)
	alice, _ := createUser("alice", "longenough-pw", false)
	bob, _ := createUser("bob", "longenough-pw", false)
	mux := dynamicMux()

	create := func(u *User, body string, want int) Shelf {
		t.Helper()
		rec := call(t, mux, u, "POST", "/api/shelves", body)
		if rec.Code != want {
			t.Fatalf("create %s: %d %s", body, rec.Code, rec.Body)
		}
		var s Shelf
		_ = json.Unmarshal(rec.Body.Bytes(), &s)
		return s
	}
	disc := create(alice, `{"name":"Discworld","query":"series:\"=Discworld\""}`, http.StatusCreated)
	if !disc.Dynamic || disc.Count != 2 {
		t.Fatalf("created: %+v", disc)
	}
	create(alice, `{"name":"Bad","query":"#genre:x"}`, http.StatusBadRequest)
	create(alice, `{"name":"Bad","query":"   "}`, http.StatusBadRequest)
	// vl: names the owner's own dynamic shelf.
	notPdf := create(alice, `{"name":"Disc, no PDF","query":"vl:discworld and not formats:pdf"}`, http.StatusCreated)

	if got := shelfTitles(t, mux, alice, disc.ID); !slices.Equal(got, []string{"The Colour of Magic", "Mort"}) {
		t.Fatalf("dynamic shelf page: %v", got)
	}
	if got := shelfTitles(t, mux, alice, notPdf.ID); !slices.Equal(got, []string{"The Colour of Magic"}) {
		t.Fatalf("vl: shelf: %v", got)
	}

	// Its books follow the library.
	addTestBook(t, calibreDB, "Guards! Guards!", []string{"Terry Pratchett"}, nil, "Discworld", "epub")
	c, err := buildCatalog(calibreDB)
	if err != nil {
		t.Fatal(err)
	}
	libraryCatalog.Store(c)
	if got := shelfTitles(t, mux, alice, disc.ID); len(got) != 3 {
		t.Fatalf("after a new book: %v", got)
	}

	path := "/api/shelves/" + itoa(disc.ID)
	for _, rq := range []struct{ method, path, body string }{
		{"PUT", path + "/books/" + ids["hobbit"], ""},
		{"DELETE", path + "/books/" + ids["mort"], ""},
		{"POST", path + "/books", `{"uuids":["` + ids["hobbit"] + `"]}`},
	} {
		if rec := call(t, mux, alice, rq.method, rq.path, rq.body); rec.Code != http.StatusConflict {
			t.Errorf("%s %s on a dynamic shelf: %d", rq.method, rq.path, rec.Code)
		}
	}
	if rec := call(t, mux, alice, "PATCH", path, `{"shared":true}`); rec.Code != http.StatusOK {
		t.Fatalf("share: %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, mux, alice, "POST", path+"/invites", `{"username":"bob"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("invite to a dynamic shelf: %d", rec.Code)
	}
	for _, m := range shelfMarks(alice, ids["mort"]) {
		if m.ID == disc.ID {
			t.Error("the book popup offers a dynamic shelf")
		}
	}

	// Its search: changed by its owner only, checked; an ordinary shelf has none.
	if rec := call(t, mux, bob, "PATCH", path, `{"query":"tags:x"}`); rec.Code != http.StatusForbidden {
		t.Errorf("someone else changing the search: %d", rec.Code)
	}
	if rec := call(t, mux, alice, "PATCH", path, `{"query":"comments:x"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unusable search: %d", rec.Code)
	}
	if rec := call(t, mux, alice, "PATCH", path, `{"query":"title:mort"}`); rec.Code != http.StatusOK {
		t.Fatalf("new search: %d %s", rec.Code, rec.Body)
	}
	if got := shelfTitles(t, mux, alice, disc.ID); !slices.Equal(got, []string{"Mort"}) {
		t.Fatalf("after a new search: %v", got)
	}
	plain := create(alice, `{"name":"Plain"}`, http.StatusCreated)
	if rec := call(t, mux, alice, "PATCH", "/api/shelves/"+itoa(plain.ID), `{"query":"title:x"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("a search on an ordinary shelf: %d", rec.Code)
	}

	// The live check.
	var check struct {
		Count int    `json:"count"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(call(t, mux, alice, "GET", "/api/shelves/query-check?q=authors%3Atolkien", "").Body.Bytes(), &check)
	if check.Count != 3 || check.Error != "" {
		t.Errorf("check: %+v", check)
	}
	_ = json.Unmarshal(call(t, mux, alice, "GET", "/api/shelves/query-check?q=tolkien", "").Body.Bytes(), &check)
	if !strings.Contains(check.Error, "plain words") {
		t.Errorf("check of a plain word: %+v", check)
	}

	// Copying: a shelf bob can see (shared), not one he can't.
	rec := call(t, mux, bob, "POST", path+"/copy", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("copy shared: %d %s", rec.Code, rec.Body)
	}
	var cp Shelf
	_ = json.Unmarshal(rec.Body.Bytes(), &cp)
	if !cp.Dynamic || cp.Query != "title:mort" || cp.Global || !cp.CanEdit {
		t.Fatalf("copy: %+v", cp)
	}
	if rec := call(t, mux, bob, "POST", "/api/shelves/"+itoa(notPdf.ID)+"/copy", ""); rec.Code != http.StatusNotFound {
		t.Errorf("copy of a private shelf: %d", rec.Code)
	}
	if rec := call(t, mux, alice, "POST", "/api/shelves/"+itoa(plain.ID)+"/copy", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("copy of an ordinary shelf: %d", rec.Code)
	}
	// vl: looks among bob's own shelves (and global ones), not alice's.
	if rec := call(t, mux, bob, "PATCH", "/api/shelves/"+itoa(cp.ID), `{"query":"vl:\"Disc, no PDF\""}`); rec.Code != http.StatusBadRequest {
		t.Errorf("vl: naming someone else's shelf: %d", rec.Code)
	}
	// A shelf can't name itself (bob's copy is called Discworld too).
	if rec := call(t, mux, bob, "PATCH", "/api/shelves/"+itoa(cp.ID), `{"query":"vl:discworld"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("vl: naming the shelf itself: %d %s", rec.Code, rec.Body)
	}
}

func TestCalibreVLImportExport(t *testing.T) {
	setupTestAppDB(t)
	searchFixture(t)
	admin, _ := createUser("boss", "longenough-pw", true)
	reader, _ := createUser("reader", "longenough-pw", false)
	mux := dynamicMux()
	db := calibreDB
	mustExec(t, db, `CREATE TABLE preferences (id INTEGER PRIMARY KEY, key TEXT NOT NULL, val TEXT NOT NULL, UNIQUE(key))`)
	mustExec(t, db, `INSERT INTO preferences (key, val) VALUES ('virtual_libraries', ?), ('saved_searches', ?)`,
		`{"Fantasy": "search:fan", "Pratchett": "authors:pratchett", "Genre": "#genre:x", "Both": "vl:Fantasy and vl:Pratchett"}`,
		`{"fan": "tags:\"=Fantasy\""}`)

	list := func() map[string]calibreVL {
		t.Helper()
		rec := call(t, mux, admin, "GET", "/api/admin/calibre-vls", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("list: %d %s", rec.Code, rec.Body)
		}
		var out struct{ Libraries []calibreVL }
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		m := map[string]calibreVL{}
		for _, v := range out.Libraries {
			m[v.Name] = v
		}
		return m
	}
	if rec := call(t, mux, reader, "GET", "/api/admin/calibre-vls", ""); rec.Code == http.StatusOK {
		t.Fatal("a reader lists Calibre's virtual libraries")
	}
	vls := list()
	if vls["Fantasy"].State != "new" || vls["Genre"].State != "unsupported" || !strings.Contains(vls["Genre"].Problem, "no custom column") {
		t.Fatalf("list: %+v", vls)
	}
	if vls["Both"].State != "new" {
		t.Fatalf("vl: to another of Calibre's libraries: %+v", vls["Both"])
	}

	rec := call(t, mux, admin, "POST", "/api/admin/calibre-vls/import", `{"names":["Fantasy","Pratchett","Genre","Both"]}`)
	var res struct {
		Imported int
		Skipped  []struct{ Name, Problem string }
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if rec.Code != http.StatusOK || res.Imported != 3 || len(res.Skipped) != 1 || res.Skipped[0].Name != "Genre" {
		t.Fatalf("import: %d %s", rec.Code, rec.Body)
	}
	vls = list()
	fan := vls["Fantasy"]
	if fan.State != "synced" || fan.ShelfID == 0 {
		t.Fatalf("after import: %+v", fan)
	}
	s, err := getShelf(fan.ShelfID)
	if err != nil || !s.Global || !s.Dynamic || s.Query != `(tags:"=Fantasy")` || s.Count != 5 {
		t.Fatalf("imported shelf: %+v %v", s, err)
	}
	if got := shelfTitles(t, mux, reader, vls["Both"].ShelfID); !slices.Equal(got, []string{"The Colour of Magic", "Mort"}) {
		t.Fatalf("vl: between imported shelves: %v", got)
	}

	// A change on each side.
	if rec := call(t, mux, admin, "PATCH", "/api/shelves/"+itoa(fan.ShelfID), `{"query":"tags:\"=Fantasy\" and formats:epub"}`); rec.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body)
	}
	mustExec(t, db, `UPDATE preferences SET val = ? WHERE key = 'virtual_libraries'`,
		`{"Fantasy": "search:fan", "Pratchett": "authors:\"=Terry Pratchett\"", "Genre": "#genre:x", "Both": "vl:Fantasy and vl:Pratchett", "Other": "title:x"}`)
	vls = list()
	if vls["Fantasy"].State != "here" || vls["Pratchett"].State != "calibre" || vls["Both"].State != "synced" {
		t.Fatalf("after changes: %+v", vls)
	}
	// Importing again leaves a shelf changed here alone, unless asked.
	_ = json.Unmarshal(call(t, mux, admin, "POST", "/api/admin/calibre-vls/import", `{"names":["Fantasy","Pratchett"]}`).Body.Bytes(), &res)
	if res.Imported != 1 || len(res.Skipped) != 1 {
		t.Fatalf("re-import: %+v", res)
	}
	if vls = list(); vls["Pratchett"].State != "synced" || vls["Fantasy"].State != "here" {
		t.Fatalf("after re-import: %+v", vls)
	}

	// Writing back: admins with writes on; the rest of the row kept.
	body := `{"ids":[` + itoa(fan.ShelfID) + `]}`
	if rec := call(t, mux, admin, "POST", "/api/admin/calibre-vls/export", body); rec.Code != http.StatusForbidden {
		t.Fatalf("export with writes off: %d", rec.Code)
	}
	orig := allowWrites
	allowWrites = true
	t.Cleanup(func() { allowWrites = orig })
	origNow := vlBackupNow
	tick := time.Now()
	vlBackupNow = func() time.Time {
		tick = tick.Add(time.Second)
		return tick
	}
	t.Cleanup(func() { vlBackupNow = origNow })
	if rec := call(t, mux, reader, "POST", "/api/admin/calibre-vls/export", body); rec.Code != http.StatusNotFound {
		t.Fatalf("export by a reader: %d", rec.Code)
	}
	if rec := call(t, mux, admin, "GET", "/api/admin/calibre-vls/export", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("export by GET: %d", rec.Code)
	}
	mine := call(t, mux, reader, "POST", "/api/shelves", `{"name":"Mine","query":"title:x"}`)
	var own Shelf
	_ = json.Unmarshal(mine.Body.Bytes(), &own)
	if rec := call(t, mux, admin, "POST", "/api/admin/calibre-vls/export", `{"ids":[`+itoa(own.ID)+`]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("export of a personal shelf: %d", rec.Code)
	}
	// No copy of metadata.db, no write.
	useTestBackups(t) // puts backupDir back, once the exports' checks are done
	backupKeep = 10   // more than are made here: none is pruned before its check
	backupDir = filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(backupDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := call(t, mux, admin, "POST", "/api/admin/calibre-vls/export", body); rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "nothing was written") {
		t.Fatalf("export without a backup: %d %s", rec.Code, rec.Body)
	}
	if now, _ := readCalibrePref(db, calibreVLsKey); now["Fantasy"] != "search:fan" {
		t.Fatalf("written without a backup: %v", now)
	}
	backupDir = t.TempDir()
	rec = call(t, mux, admin, "POST", "/api/admin/calibre-vls/export", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("export: %d %s", rec.Code, rec.Body)
	}
	var wrote struct {
		Written int
		Backup  string
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &wrote)
	if wrote.Written != 1 || !strings.HasPrefix(wrote.Backup, "library-") {
		t.Fatalf("export result: %s", rec.Body)
	}
	copyDB, err := sql.Open("sqlite3", filepath.Join(backupDir, wrote.Backup)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	if old, err := readCalibrePref(copyDB, calibreVLsKey); err != nil || old["Fantasy"] != "search:fan" {
		t.Fatalf("the backup has: %v %v", old, err)
	}
	now, err := readCalibrePref(db, calibreVLsKey)
	if err != nil {
		t.Fatal(err)
	}
	if now["Fantasy"] != `tags:"=Fantasy" and formats:epub` || now["Other"] != "title:x" || len(now) != 5 {
		t.Fatalf("written: %v", now)
	}
	if vls = list(); vls["Fantasy"].State != "synced" {
		t.Fatalf("after export: %+v", vls["Fantasy"])
	}

	// Undone from the edit log.
	entries, err := editLogQuery(0, 0, 10)
	if err != nil || len(entries) == 0 || entries[0].Kind != logKindCalibreVL {
		t.Fatalf("edit log: %+v %v", entries, err)
	}
	if r := revertEntries(entries[:1], admin); len(r) != 1 || !r[0].Done {
		t.Fatalf("undo: %+v", r)
	}
	if now, _ = readCalibrePref(db, calibreVLsKey); now["Fantasy"] != "search:fan" {
		t.Fatalf("after undo: %v", now)
	}
	// The panel reads as it did before the write: still changed here.
	if vls = list(); vls["Fantasy"].State != "here" {
		t.Fatalf("after undo: %+v", vls["Fantasy"])
	}
	// The undo saved its own copy first: the one with the write in it.
	backups, _ := listBackups()
	if len(backups) != 2 || backups[0].Name == wrote.Backup {
		t.Fatalf("backups after undo: %+v", backups)
	}

	// Undoing the undo writes it again, and links it again.
	entries, _ = editLogQuery(0, 0, 10)
	if r := revertEntries(entries[:1], admin); len(r) != 1 || !r[0].Done {
		t.Fatalf("redo: %+v", r)
	}
	if vls = list(); vls["Fantasy"].State != "synced" {
		t.Fatalf("after redo: %+v", vls["Fantasy"])
	}

	// A shelf made here: written, it's linked; undone, it's made here again;
	// undone again, linked again.
	var made Shelf
	_ = json.Unmarshal(call(t, mux, admin, "POST", "/api/shelves", `{"name":"Made here","global":true,"query":"title:mort"}`).Body.Bytes(), &made)
	if vls = list(); vls["Made here"].State != "local" {
		t.Fatalf("made here: %+v", vls["Made here"])
	}
	if rec := call(t, mux, admin, "POST", "/api/admin/calibre-vls/export", `{"ids":[`+itoa(made.ID)+`]}`); rec.Code != http.StatusOK {
		t.Fatalf("export made here: %d %s", rec.Code, rec.Body)
	}
	if vls = list(); vls["Made here"].State != "synced" {
		t.Fatalf("made here, written: %+v", vls["Made here"])
	}
	for _, want := range []string{"local", "synced"} {
		entries, _ = editLogQuery(0, 0, 10)
		if r := revertEntries(entries[:1], admin); len(r) != 1 || !r[0].Done {
			t.Fatalf("undo made here: %+v", r)
		}
		if vls = list(); vls["Made here"].State != want {
			t.Fatalf("made here, undone: %+v, want %s", vls["Made here"], want)
		}
	}
}

// A dynamic shelf moves with its account: it has no books to bring it along.
func TestDynamicShelfAccountMove(t *testing.T) {
	a, _ := setupLibraryAndUser(t, 0)
	freshImportLimits(t)
	b, err := createUser("bee", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	mustExecApp(t, `INSERT INTO shelves (owner_id, name, query, created_at, updated_at) VALUES (?, 'Fantasy', 'tags:"=Fantasy"', 1, 1)`, a.ID)
	parts := exportOf(t, a.ID, 95*accountMB)
	mustApply(t, b, parts[0], nil)
	var q string
	if err := appDB.QueryRow(`SELECT query FROM shelves WHERE owner_id = ? AND name = 'Fantasy'`, b.ID).Scan(&q); err != nil || q != `tags:"=Fantasy"` {
		t.Fatalf("moved shelf: %q %v", q, err)
	}
}

// Discover's "More shelves" offers dynamic shelves too, but for empty ones.
func TestMoreShelvesDynamic(t *testing.T) {
	db := catalogFixture(t)
	setupTestAppDB(t)
	addTestBook(t, db, "Mort", []string{"Terry Pratchett"}, nil, "Discworld", "epub")
	useCatalogOf(t, db)
	alice, _ := createUser("alice", "a long enough password", false)
	admin, _ := createUser("boss", "a long enough password", true)
	mux := dynamicMux()
	for _, body := range []string{`{"name":"Discworld","global":true,"query":"title:mort"}`, `{"name":"Nothing","global":true,"query":"title:zzzz"}`} {
		if rec := call(t, mux, admin, "POST", "/api/shelves", body); rec.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", body, rec.Code, rec.Body)
		}
	}
	got, err := moreShelves(alice, 12)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "Discworld" || got[0].Count != 1 {
		t.Errorf("more shelves: %+v", got)
	}
}
