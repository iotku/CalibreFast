package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// accountImportMux: the import routes as routes.go registers them, and the
// pages the imported data shows on.
func accountImportMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /account/move", requireUser(accountMovePage))
	mux.HandleFunc("POST /api/me/account-import/preview", requireUser(accountImportHandler(false)))
	mux.HandleFunc("POST /api/me/account-import", requireUser(accountImportHandler(true)))
	mux.HandleFunc("GET /me/{list}", requireUser(meListHandler))
	mux.HandleFunc("GET /me/missing/{uuid}", requireUser(userMissingPageHandler))
	mux.HandleFunc("GET /api/me/stats", requireUser(statsHandler))
	return mux
}

// freshImportLimits: the import limits as configured, and empty limiters,
// for this test.
func freshImportLimits(t *testing.T) {
	t.Helper()
	origRun, origLim, origPrev, origServer, origWait := accountImportsRunning, accountImportLimiter, accountPreviewLimiter, accountImportServer, accountImportServerWait
	origMove, origMB, origData := accountMove, accountMB, dataDir
	accountImportsRunning, accountImportServer, dataDir = newOneAtATime(), make(chan struct{}, 1), t.TempDir()
	accountImportLimiter = &limiter{hits: map[string][]time.Time{}, max: 30, window: time.Hour, nowFunc: time.Now}
	accountPreviewLimiter = &limiter{hits: map[string][]time.Time{}, max: 1000, window: time.Hour, nowFunc: time.Now}
	t.Cleanup(func() {
		accountImportsRunning, accountImportLimiter, accountPreviewLimiter, accountImportServer, accountImportServerWait = origRun, origLim, origPrev, origServer, origWait
		accountMove, accountMB, dataDir = origMove, origMB, origData
	})
	placeholdersChanged()
	userPlaceholdersChanged()
	t.Cleanup(placeholdersChanged)
	t.Cleanup(userPlaceholdersChanged)
}

// exportOf: uid's account as parts of at most limit bytes.
func exportOf(t *testing.T, uid int64, limit int64) [][]byte {
	t.Helper()
	e, err := buildAccountExport(uid, limit)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for i := range e.count() {
		out = append(out, e.partJSON(i))
	}
	return out
}

func previewImport(t *testing.T, u *User, body []byte) (int, *importReport) {
	t.Helper()
	rec := call(t, accountImportMux(), u, "POST", "/api/me/account-import/preview", string(body))
	if rec.Code != http.StatusOK {
		return rec.Code, nil
	}
	var rep importReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	return rec.Code, &rep
}

// slowImport starts an apply whose body arrives slowly: the first byte now,
// the rest of part (and the end) when the returned writer is closed. The
// response comes on the channel.
func slowImport(t *testing.T, u *User, part []byte) (io.WriteCloser, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	pr, pw := io.Pipe()
	req := asUser(httptest.NewRequest("POST", "/api/me/account-import", pr), u)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		accountImportMux().ServeHTTP(rec, req)
		pr.Close()
		done <- rec
	}()
	head := `{"overrides":{},"part":`
	go func() {
		pw.Write([]byte(head[:1]))
	}()
	rest := &slowRest{w: pw, rest: append([]byte(head[1:]), append(part, '}')...)}
	return rest, done
}

// slowRest: closing it sends the rest of a slow body and ends it.
type slowRest struct {
	w    *io.PipeWriter
	rest []byte
}

func (s *slowRest) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s *slowRest) Close() error {
	go func() {
		s.w.Write(s.rest)
		s.w.Close()
	}()
	return nil
}

// applyImport: POST /api/me/account-import with part and overrides; the
// status, the report (on 200) or the message.
func applyImport(t *testing.T, u *User, part []byte, overrides map[string]string) (int, *importReport, string) {
	t.Helper()
	ov, _ := json.Marshal(overrides)
	body := `{"overrides":` + string(ov) + `,"part":` + string(part) + `}`
	rec := call(t, accountImportMux(), u, "POST", "/api/me/account-import", body)
	if rec.Code != http.StatusOK {
		return rec.Code, nil, rec.Body.String()
	}
	var rep importReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	return rec.Code, &rep, ""
}

func mustApply(t *testing.T, u *User, part []byte, overrides map[string]string) *importReport {
	t.Helper()
	code, rep, msg := applyImport(t, u, part, overrides)
	if code != http.StatusOK {
		t.Fatalf("import: %d %s", code, msg)
	}
	return rep
}

// rowsOf: a query's rows, each as one string, sorted.
func rowsOf(t *testing.T, q string, args ...any) []string {
	t.Helper()
	rows, err := appDB.Query(q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		var parts []string
		for i, v := range vals {
			if cols[i] == "user_id" || cols[i] == "owner_id" {
				continue
			}
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			parts = append(parts, fmt.Sprintf("%s=%v", cols[i], v))
		}
		out = append(out, strings.Join(parts, " "))
	}
	slices.Sort(out)
	return out
}

// accountSnapshot: everything an import writes for uid, comparable across
// users (shelves by name, not id).
func accountSnapshot(t *testing.T, uid int64) map[string][]string {
	t.Helper()
	s := map[string][]string{}
	for _, tb := range userBookTables {
		if tb.Name == "shelf_books" {
			s[tb.Name] = rowsOf(t, `SELECT s.name, b.book_uuid, b.added_at, b.position FROM shelf_books b JOIN shelves s ON s.id = b.shelf_id WHERE s.owner_id = ?`, uid)
			continue
		}
		s[tb.Name] = rowsOf(t, `SELECT * FROM `+quoteIdent(tb.Name)+` WHERE user_id = ?`, uid)
	}
	var prefs string
	_ = appDB.QueryRow(`SELECT prefs FROM user_prefs WHERE user_id = ?`, uid).Scan(&prefs)
	var m map[string]any
	_ = json.Unmarshal([]byte(prefs), &m)
	for k := range m {
		if !prefKeys[k] {
			delete(m, k) // not imported: this server has no such preference
		}
	}
	canon, _ := json.Marshal(m)
	s["prefs"] = []string{string(canon)}
	s["time_zone"] = rowsOf(t, `SELECT zone FROM user_time_zones WHERE user_id = ?`, uid)
	s["home_layout"] = rowsOf(t, `SELECT layout FROM home_layout WHERE user_id = ?`, uid)
	s["hidden_tags"] = rowsOf(t, `SELECT name FROM hidden_tags WHERE user_id = ?`, uid)
	s["tag_pins"] = rowsOf(t, `SELECT name, position FROM tag_pins WHERE user_id = ?`, uid)
	s["series_pins"] = rowsOf(t, `SELECT name, position, show_finished FROM series_pins WHERE user_id = ?`, uid)
	s["aggregate_favorites"] = rowsOf(t, `SELECT kind, name, created_at, position FROM aggregate_favorites WHERE user_id = ? AND removed_at IS NULL`, uid)
	s["shelves"] = rowsOf(t, `SELECT name, description, private, position, created_at FROM shelves WHERE owner_id = ?`, uid)
	s["shelf_pins"] = rowsOf(t, `SELECT s.name, p.pinned, p.position FROM shelf_pins p JOIN shelves s ON s.id = p.shelf_id WHERE p.user_id = ?`, uid)
	return s
}

func diffSnapshots(t *testing.T, what string, a, b map[string][]string) {
	t.Helper()
	for k, av := range a {
		if bv := b[k]; !slices.Equal(av, bv) {
			t.Errorf("%s: %s differ:\n  %q\n  %q", what, k, av, bv)
		}
	}
}

func importUsage(t *testing.T, uid int64) int64 {
	t.Helper()
	var n int64
	_ = appDB.QueryRow(`SELECT bytes FROM account_import_usage WHERE user_id = ?`, uid).Scan(&n)
	return n
}

// Hex uuids from "another server": validImportUUID takes only these.
const (
	srcGone = "dddddddd-0000-4000-8000-00000000000d"
	srcUP   = "eeeeeeee-0000-4000-8000-00000000000e"
)

// seedImportSource: user a with a little of everything: on a library
// book, a global placeholder, their own placeholder and a book that left.
func seedImportSource(t *testing.T) (a *User, book, ph string) {
	t.Helper()
	a, books := setupLibraryAndUser(t, 1)
	book = books[0]
	p := &placeholder{Meta: OPFMetadata{Title: "Wanted", Creators: []string{"B"}}}
	if err := savePlaceholder(p, nil); err != nil {
		t.Fatal(err)
	}
	ph = p.UUID
	userBookFixture(t, a.ID, book, "a", 100)
	userBookFixture(t, a.ID, ph, "c", 120)
	userBookFixture(t, a.ID, srcUP, "d", 130)
	userBookFixture(t, a.ID, srcGone, "e", 140)
	mustSaveUserPlaceholder(t, a.ID, srcUP, userPlaceholderMeta{Title: "Elsewhere", Authors: []string{"C"}})
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS library_id (id INTEGER PRIMARY KEY, uuid TEXT NOT NULL UNIQUE)`,
		`INSERT INTO library_id (uuid) VALUES ('lib-1234')`,
	} {
		mustExec(t, calibreDB, q)
	}
	for _, q := range []string{
		`INSERT INTO user_prefs (user_id, prefs) VALUES (?, '{"format":"pdf","daily_pages":20,"unknown_key":1}')`,
		`INSERT INTO user_time_zones (user_id, zone) VALUES (?, 'Europe/Paris')`,
		`INSERT INTO home_layout (user_id, layout) VALUES (?, '{"order":["k:wanted","t:Fantasy"],"hidden":["shuffle"]}')`,
		`INSERT INTO hidden_tags (user_id, name) VALUES (?, 'Spoilers')`,
		`INSERT INTO tag_pins (user_id, name, position) VALUES (?, 'Fantasy', 2)`,
		`INSERT INTO series_pins (user_id, name, position, show_finished) VALUES (?, 'Saga', 1, 1)`,
		`INSERT INTO aggregate_favorites (user_id, kind, name, created_at, position) VALUES (?, 'author', 'Ashton, Hugh', 5, 3)`,
		`UPDATE shelves SET position = 7, private = 1, description = 'my shelf' WHERE owner_id = ?`,
		`INSERT INTO shelf_pins (user_id, shelf_id, pinned, position) SELECT owner_id, id, 1, 9 FROM shelves WHERE owner_id = ?`,
	} {
		mustExecApp(t, q, a.ID)
	}
	return a, book, ph
}

// Export user A, import as user B on the same library: B has all A had;
// importing again changes nothing.
func TestAccountImportRoundTrip(t *testing.T) {
	a, book, ph := seedImportSource(t)
	freshImportLimits(t)
	b, err := createUser("bee", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	parts := exportOf(t, a.ID, 95*accountMB)
	if len(parts) != 1 {
		t.Fatalf("%d parts", len(parts))
	}
	code, prev := previewImport(t, b, parts[0])
	if code != http.StatusOK {
		t.Fatalf("preview: %d", code)
	}
	if !prev.SameLibrary || prev.Applied || prev.Counts[tierSame] != 1 || prev.Counts[tierPlaceholder] != 1 || prev.Counts[tierNone] != 1 || prev.Counts[tierUnknown] != 1 {
		t.Errorf("preview: same library %v, counts %v", prev.SameLibrary, prev.Counts)
	}
	if prev.Account == nil || prev.Account.Prefs != 2 || !prev.Account.TimeZone || prev.Account.Shelves != 1 || prev.Account.AggregateFavorites != 1 {
		t.Errorf("preview account: %+v", prev.Account)
	}
	if !slices.ContainsFunc(prev.Refused, func(s string) bool { return strings.Contains(s, "unknown_key") }) {
		t.Errorf("an unknown preference isn't reported refused: %q", prev.Refused)
	}
	if n := len(accountSnapshot(t, b.ID)["favorites"]); n != 0 || importUsage(t, b.ID) != 0 || userPlaceholder(b.ID, srcGone) != nil {
		t.Fatalf("preview wrote: %d favorites, %d bytes", n, importUsage(t, b.ID))
	}

	rep := mustApply(t, b, parts[0], nil)
	if !rep.Applied || rep.Matched != 2 || rep.Placeholders != 1 || rep.StatsOnly != 1 || rep.NewPlaceholds != 1 || rep.RowsWritten == 0 {
		t.Errorf("apply: %+v", rep)
	}
	sa, sb := accountSnapshot(t, a.ID), accountSnapshot(t, b.ID)
	diffSnapshots(t, "round trip", sa, sb)
	for _, tb := range userBookTables {
		if len(sb[tb.Name]) == 0 {
			t.Errorf("nothing in %s", tb.Name)
		}
	}
	// A book the source no longer knew comes over as stats only (its rows
	// are in the snapshot above), with no placeholder.
	if userPlaceholder(b.ID, srcUP) == nil || userPlaceholder(b.ID, srcGone) != nil || userPlaceholder(b.ID, book) != nil || userPlaceholder(b.ID, ph) != nil {
		t.Error("user placeholders: only the known books not here")
	}
	if p := userPlaceholder(b.ID, srcUP); p == nil || p.Meta.Title != "Elsewhere" || !strings.HasPrefix(p.Origin, "another server") {
		t.Errorf("user placeholder: %+v", p)
	}
	used := importUsage(t, b.ID)
	if used <= 0 {
		t.Error("usage not counted")
	}

	// Again: nothing changes, nothing is counted.
	rep = mustApply(t, b, parts[0], nil)
	if rep.RowsWritten != 0 || rep.BytesWritten != 0 || rep.NewPlaceholds != 0 {
		t.Errorf("re-import wrote %d rows, %d bytes", rep.RowsWritten, rep.BytesWritten)
	}
	diffSnapshots(t, "re-import", sb, accountSnapshot(t, b.ID))
	if importUsage(t, b.ID) != used {
		t.Error("re-import used allowance")
	}
}

// matchPart: a part from another library, holding books.
func matchPart(exportID string, part, of int, books ...accountBook) []byte {
	p := accountPart{Format: accountFileFormat, Version: accountFileVersion, ExportID: exportID, Part: part, Of: of,
		ExportedAt: time.Now().Unix(), LibraryID: "another-library", Books: books}
	b, _ := json.Marshal(p)
	return b
}

func srcUUID(n int) string { return fmt.Sprintf("%08x-1111-4111-8111-%012x", n, n) }

// A different library: each tier, and the user's choices.
func TestAccountImportMatching(t *testing.T) {
	u, _ := setupLibraryAndUser(t, 0)
	freshImportLimits(t)
	other, err := createUser("someone", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	add := func(title string, authors []string, ids ...opfIdentifier) string {
		_, id, _, err := insertBookIntoCalibreDB(calibreDB, &UploadedBookMeta{OPFMetadata: OPFMetadata{Title: title, Creators: authors, Identifiers: ids}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	dune := add("Dune", []string{"Frank Herbert"}, opfIdentifier{Scheme: "isbn", Value: "978-0-441-01359-3"})
	plants := add("Plants", []string{"Ashton, Hugh"})
	twin1 := add("Twin", []string{"Same Author"})
	twin2 := add("Twin", []string{"Same Author"})
	filed := add("Filed", []string{"F"})
	kept := add("Kept", []string{"K"})
	here := add("Here", []string{"H"})
	mustExecApp(t, `INSERT INTO book_digests (book_uuid, format, digest, size, mtime) VALUES (?, 'epub', '0123456789abcdef0123456789abcdef', 1, 1)`, filed)
	mustExecApp(t, `INSERT INTO book_redirects (old_uuid, new_uuid, created_at) VALUES (?, ?, 1)`, srcUUID(6), kept)
	gp := &placeholder{Meta: OPFMetadata{Title: "Soon", Creators: []string{"S"}}}
	if err := savePlaceholder(gp, nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	nowMS := now.UnixMilli()
	today := now.Format(dayLayout)
	prog := func(pos string, pct float64) []accountProgress {
		return []accountProgress{{Format: "epub", Position: pos, Percent: pct, UpdatedAt: nowMS - 1000}}
	}
	books := []accountBook{
		{UUID: srcUUID(1), Kind: "book", Identity: userPlaceholderMeta{Title: "Dune (Special Edition)", Authors: []string{"Someone Else"}, ISBNs: []string{"0441013597"}},
			Progress: prog("epubcfi(/6/8)", 0.4)},
		{UUID: srcUUID(2), Kind: "book", Identity: userPlaceholderMeta{Title: "Plants", Authors: []string{"Ashton, Hugh"}},
			Status: &accountStatus{Status: "reading", Source: "manual", UpdatedAt: 50}},
		{UUID: srcUUID(3), Kind: "book", Identity: userPlaceholderMeta{Title: "Twin", Authors: []string{"Same Author"}},
			Favorite: &accountFavorite{CreatedAt: 10}},
		{UUID: srcUUID(4), Kind: "book", Identity: userPlaceholderMeta{Title: "Nowhere", Authors: []string{"Nobody"}},
			Status:   &accountStatus{Status: "finished", Source: "manual", UpdatedAt: 60},
			Activity: []accountActivity{{Day: today, ClientID: "web", Pages: 33, Seconds: 900, UpdatedAt: 70}},
			Events:   []accountEvent{{Kind: "finished", At: now.Unix()}},
			Progress: prog("epubcfi(/6/2)", 1)},
		{UUID: srcUUID(5), Kind: "book", Identity: userPlaceholderMeta{Title: "Other name", Digests: []string{"0123456789ABCDEF0123456789ABCDEF"}},
			Progress: prog("epubcfi(/6/10)", 0.7)},
		{UUID: srcUUID(6), Kind: "book", Identity: userPlaceholderMeta{Title: "Old Kept"}, Favorite: &accountFavorite{CreatedAt: 11}},
		{UUID: gp.UUID, Kind: "placeholder", Identity: userPlaceholderMeta{Title: "Soon"}, Favorite: &accountFavorite{CreatedAt: 12}},
		{UUID: here, Kind: "book", Identity: userPlaceholderMeta{Title: "Here"}, Favorite: &accountFavorite{CreatedAt: 13}},
		{UUID: srcUUID(9), Kind: "book", Identity: userPlaceholderMeta{Title: "Twin", Authors: []string{"Same Author"}},
			Favorite: &accountFavorite{CreatedAt: 14}},
	}
	part := matchPart("other-export", 1, 1, books...)

	code, prev := previewImport(t, u, part)
	if code != http.StatusOK {
		t.Fatalf("preview %d", code)
	}
	want := map[string]struct {
		tier   string
		target string
		exact  bool
	}{
		srcUUID(1): {tierISBN, dune, false},
		srcUUID(2): {tierTitle, plants, false},
		srcUUID(3): {tierAmbiguous, "", false},
		srcUUID(4): {tierNone, "", false},
		srcUUID(5): {tierDigest, filed, true},
		srcUUID(6): {tierMerged, kept, true},
		gp.UUID:    {tierPlaceholder, gp.UUID, true},
		here:       {tierSame, here, true},
	}
	for _, b := range prev.Books {
		w, ok := want[b.UUID]
		if !ok {
			continue
		}
		got := ""
		if b.Match != nil {
			got = b.Match.UUID
		}
		if b.Tier != w.tier || got != w.target || b.Exact != w.exact {
			t.Errorf("%s (%s): tier %s → %s exact %v; want %s → %s %v", b.UUID, b.Title, b.Tier, got, b.Exact, w.tier, w.target, w.exact)
		}
		if b.UUID == srcUUID(3) && (len(b.Candidates) != 2 || !slices.ContainsFunc(b.Candidates, func(c importBookRef) bool { return c.UUID == twin1 }) ||
			!slices.ContainsFunc(b.Candidates, func(c importBookRef) bool { return c.UUID == twin2 })) {
			t.Errorf("ambiguous candidates: %+v", b.Candidates)
		}
		if b.UUID == srcUUID(2) && b.Match != nil && b.Match.Authors != "Ashton, Hugh" {
			t.Errorf("the match's authors in the comma form: %q", b.Match.Authors)
		}
	}
	if prev.SameLibrary {
		t.Error("another library reported as the same")
	}

	// A bad choice: a book that isn't here.
	if code, _, _ := applyImport(t, u, part, map[string]string{srcUUID(3): srcUUID(99)}); code != http.StatusBadRequest {
		t.Errorf("override to no book: %d", code)
	}
	// Pick the first twin for one, keep the other apart (the default).
	rep := mustApply(t, u, part, map[string]string{srcUUID(3): twin1})
	if rep.Matched != 7 || rep.Placeholders != 2 {
		t.Errorf("matched %d, placeholders %d", rep.Matched, rep.Placeholders)
	}

	// ISBN: another file: the position goes, the percentage stays.
	var pos string
	var pct float64
	if err := appDB.QueryRow(`SELECT position, percent FROM reading_progress WHERE user_id = ? AND book_uuid = ?`, u.ID, dune).Scan(&pos, &pct); err != nil || pos != "" || pct != 0.4 {
		t.Errorf("isbn match progress: %q %v %v", pos, pct, err)
	}
	// The same file: kept.
	if err := appDB.QueryRow(`SELECT position FROM reading_progress WHERE user_id = ? AND book_uuid = ?`, u.ID, filed).Scan(&pos); err != nil || pos != "epubcfi(/6/10)" {
		t.Errorf("digest match progress: %q %v", pos, err)
	}
	if s, _ := readStatus(u.ID, plants); s != "reading" {
		t.Errorf("title match (Ashton, Hugh): status %q", s)
	}
	for _, uuid := range []string{twin1, kept, gp.UUID, here} {
		if !isFavorite(u.ID, uuid) {
			t.Errorf("favorite on %s missing", uuid)
		}
	}
	if isFavorite(u.ID, twin2) || !isFavorite(u.ID, srcUUID(9)) || userPlaceholder(u.ID, srcUUID(9)) == nil {
		t.Error("ambiguous: the one not chosen is kept apart")
	}
	for _, src := range []string{srcUUID(1), srcUUID(2), srcUUID(3), srcUUID(5), srcUUID(6)} {
		if n := userBookCounts(t, u.ID, src); n["favorites"]+n["reading_status"]+n["reading_progress"] != 0 {
			t.Errorf("rows left under the source uuid %s: %v", src, n)
		}
	}

	// Not found: a user placeholder, in their lists and stats, nobody else's.
	if userPlaceholder(u.ID, srcUUID(4)) == nil {
		t.Fatal("no user placeholder for the book not found")
	}
	mux := accountImportMux()
	if ids := myListUUIDs(t, mux, u, "/me/finished?api=1&page=1"); !slices.Contains(ids, srcUUID(4)) {
		t.Errorf("finished: %v", ids)
	}
	st := getStats(t, mux, u, today)
	if st.Totals.Pages < 33 || st.Totals.Finished < 1 {
		t.Errorf("stats: pages %d finished %d", st.Totals.Pages, st.Totals.Finished)
	}
	if rec := call(t, mux, u, "GET", "/me/missing/"+srcUUID(4), ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Nowhere") {
		t.Errorf("own page: %d", rec.Code)
	}
	if rec := call(t, mux, other, "GET", "/me/missing/"+srcUUID(4), ""); rec.Code != http.StatusNotFound {
		t.Errorf("another user's: %d", rec.Code)
	}

	// Unticking a title match keeps it apart.
	rep = mustApply(t, other, part, map[string]string{srcUUID(2): ""})
	if userPlaceholder(other.ID, srcUUID(2)) == nil {
		t.Error("unticked title match: no user placeholder")
	}
	if s, _ := readStatus(other.ID, srcUUID(2)); s != "reading" {
		t.Errorf("unticked: status %q under the source uuid", s)
	}
	// …and stays apart: the next reread of the book it turned down doesn't
	// fill it with that book; the file can't set what's refused.
	var refusedTarget string
	for _, b := range rep.Books {
		if b.UUID == srcUUID(2) && b.Match != nil {
			refusedTarget = b.Match.UUID
		}
	}
	if refusedTarget == "" {
		t.Fatal("unticked title match: no match reported")
	}
	if p := userPlaceholder(other.ID, srcUUID(2)); p == nil || !slices.Contains(p.Meta.Refused, refusedTarget) {
		t.Fatalf("the turned-down book isn't recorded: %+v", p)
	}
	resolveUserPlaceholders(refusedTarget)
	if userPlaceholder(other.ID, srcUUID(2)) == nil {
		t.Error("auto-fill filled an unticked match with the book the user turned down")
	}
}

// listUUIDs: uid's books on a list, in its order (list_order.go).
func importListUUIDs(t *testing.T, q string, args ...any) []string {
	t.Helper()
	out, err := scanStrings(appDB.Query(q, args...))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func favoritesInOrder(t *testing.T, uid int64) []string {
	return importListUUIDs(t, `SELECT book_uuid FROM favorites WHERE user_id = ? `+favoritesOrder, uid)
}

func shelfInOrder(t *testing.T, uid int64, name string) []string {
	return importListUUIDs(t, `SELECT b.book_uuid FROM shelf_books b JOIN shelves s ON s.id = b.shelf_id WHERE s.owner_id = ? AND s.name = ? ORDER BY b.position IS NULL, b.position, b.added_at, b.book_uuid`, uid, name)
}

// Every list the user arranged keeps its order; in an arranged list
// already there, the imported books follow the user's own.
func TestAccountImportOrder(t *testing.T) {
	a, L := setupLibraryAndUser(t, 8)
	freshImportLimits(t)
	b, _ := createUser("bee", "longenough-pw", false)
	c, _ := createUser("cee", "longenough-pw", false)
	var G []string
	for _, title := range []string{"G1", "G2"} {
		p := &placeholder{Meta: OPFMetadata{Title: title, Creators: []string{"P"}}}
		if err := savePlaceholder(p, nil); err != nil {
			t.Fatal(err)
		}
		G = append(G, p.UUID)
	}
	M := []string{srcUUID(101), srcUUID(102), srcUUID(103), srcUUID(104)}
	for i, m := range M {
		mustSaveUserPlaceholder(t, a.ID, m, userPlaceholderMeta{Title: fmt.Sprintf("Missing %d", i+1), Authors: []string{"Nobody"}})
	}
	pos := func(table, extra string, uuids ...string) {
		for i, u := range uuids {
			mustExecApp(t, `INSERT INTO `+table+` VALUES (?, ?, ?, `+extra+`)`, a.ID, u, i)
		}
	}
	pos("favorites (user_id, book_uuid, position, created_at)", "100", M[0], L[1], G[0], L[0], M[1])
	pos("reading_status (user_id, book_uuid, position, status, source, updated_at)", "'wanted', 'manual', 100", L[2], M[2], G[1], L[3])
	pos("reading_status (user_id, book_uuid, position, status, source, updated_at)", "'finished', 'manual', 100", L[4], M[3], L[5])
	shelf := func(name string, position int, uuids ...string) int64 {
		res, err := appDB.Exec(`INSERT INTO shelves (owner_id, name, position, created_at, updated_at) VALUES (?, ?, ?, 1, 1)`, a.ID, name, position)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		for i, u := range uuids {
			mustExecApp(t, `INSERT INTO shelf_books (shelf_id, book_uuid, added_at, position) VALUES (?, ?, 1, ?)`, id, u, i)
		}
		return id
	}
	s1 := shelf("Shelf One", 1, L[0], M[0], G[0])
	shelf("Shelf Two", 0, M[1], L[1])
	for _, q := range []string{
		`INSERT INTO aggregate_favorites (user_id, kind, name, created_at, position) VALUES (?, 'author', 'Zed', 1, 1)`,
		`INSERT INTO aggregate_favorites (user_id, kind, name, created_at, position) VALUES (?, 'author', 'Amy', 1, 0)`,
		`INSERT INTO aggregate_favorites (user_id, kind, name, created_at, position) VALUES (?, 'series', 'Saga', 1, 0)`,
		`INSERT INTO tag_pins (user_id, name, position) VALUES (?, 'Fantasy', 0)`,
		`INSERT INTO series_pins (user_id, name, position) VALUES (?, 'Saga', 2)`,
	} {
		mustExecApp(t, q, a.ID)
	}
	mustExecApp(t, `INSERT INTO shelf_pins (user_id, shelf_id, pinned, position) VALUES (?, ?, 1, 1)`, a.ID, s1)

	parts := exportOf(t, a.ID, 95*accountMB)
	mustApply(t, b, parts[0], nil)
	mux := accountImportMux()
	for _, list := range []string{"favorites", "saved", "finished"} {
		path := "/me/" + list + "?api=1&page=1"
		if ga, gb := myListUUIDs(t, mux, a, path), myListUUIDs(t, mux, b, path); !slices.Equal(ga, gb) {
			t.Errorf("%s: source %v, imported %v", list, ga, gb)
		}
	}
	wa, _ := wantedInOrder(a)
	wb, _ := wantedInOrder(b)
	if !slices.Equal(wa, wb) || !slices.Equal(wb, []string{L[2], L[3], M[2], G[1]}) {
		t.Errorf("saved in order: source %v, imported %v", wa, wb)
	}
	for _, name := range []string{"Shelf One", "Shelf Two"} {
		if sa, sb := shelfInOrder(t, a.ID, name), shelfInOrder(t, b.ID, name); !slices.Equal(sa, sb) || len(sa) == 0 {
			t.Errorf("%s: %v, imported %v", name, sa, sb)
		}
	}
	diffSnapshots(t, "order", accountSnapshot(t, a.ID), accountSnapshot(t, b.ID))

	// Filled: back in its place among the books found.
	if err := fillUserPlaceholder(b.ID, M[2], L[6], false); err != nil {
		t.Fatal(err)
	}
	if wb, _ := wantedInOrder(b); !slices.Equal(wb, []string{L[2], L[6], L[3], G[1]}) {
		t.Errorf("after filling: %v", wb)
	}
	// Deleted: the rest keep their order.
	if err := deleteUserPlaceholder(b.ID, M[0]); err != nil {
		t.Fatal(err)
	}
	if fb := favoritesInOrder(t, b.ID); !slices.Equal(fb, []string{L[1], G[0], L[0], M[1]}) {
		t.Errorf("favorites after a delete: %v", fb)
	}

	// Into an account with its own arranged Favorites, in several parts
	// (backwards): the imported ones follow, in their own order.
	mustExecApp(t, `INSERT INTO favorites (user_id, book_uuid, created_at, position) VALUES (?, ?, 1, 0)`, c.ID, L[7])
	mustExecApp(t, `INSERT INTO favorites (user_id, book_uuid, created_at, position) VALUES (?, ?, 1, 1)`, c.ID, L[6])
	small := smallParts(t, a.ID)
	if len(small) < 3 {
		t.Fatalf("%d parts", len(small))
	}
	for i := len(small) - 1; i >= 0; i-- {
		mustApply(t, c, small[i], nil)
	}
	if fc := favoritesInOrder(t, c.ID); !slices.Equal(fc, []string{L[7], L[6], M[0], L[1], G[0], L[0], M[1]}) {
		t.Errorf("favorites into an arranged list: %v", fc)
	}

	// Into lists with books already, placed or not (sorted by date): the
	// imported ones follow them, in Favorites (no place first), Saved and on
	// a shelf (no place last).
	in := orderPart("into-lists", "Mine", L[6], L[7])
	for _, placed := range []bool{false, true} {
		d, _ := createUser(fmt.Sprintf("dee-%v", placed), "longenough-pw", false)
		res, err := appDB.Exec(`INSERT INTO shelves (owner_id, name, created_at, updated_at) VALUES (?, 'Mine', 1, 1)`, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		mine, _ := res.LastInsertId()
		posOf := func(i int) any {
			if placed {
				return i
			}
			return nil
		}
		// Placed in the opposite order to their dates.
		mustExecApp(t, `INSERT INTO favorites (user_id, book_uuid, created_at, position) VALUES (?, ?, 100, ?), (?, ?, 200, ?)`, d.ID, L[0], posOf(1), d.ID, L[1], posOf(0))
		mustExecApp(t, `INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at, position) VALUES (?, ?, 'wanted', 'manual', 100, ?), (?, ?, 'wanted', 'manual', 200, ?)`,
			d.ID, L[2], posOf(1), d.ID, L[3], posOf(0))
		mustExecApp(t, `INSERT INTO shelf_books (shelf_id, book_uuid, added_at, position) VALUES (?, ?, 100, ?), (?, ?, 200, ?)`, mine, L[4], posOf(1), mine, L[5], posOf(0))
		before := map[string][]string{
			"favorites": favoritesInOrder(t, d.ID),
			"saved":     must(wantedInOrder(d)),
			"shelf":     shelfInOrder(t, d.ID, "Mine"),
		}
		mustApply(t, d, in, nil)
		after := map[string][]string{
			"favorites": favoritesInOrder(t, d.ID),
			"saved":     must(wantedInOrder(d)),
			"shelf":     shelfInOrder(t, d.ID, "Mine"),
		}
		for list, was := range before {
			if want := append(slices.Clone(was), L[6], L[7]); !slices.Equal(after[list], want) {
				t.Errorf("placed %v: %s %v, want %v", placed, list, after[list], want)
			}
		}
		// And again: nothing moves, nothing is written.
		if rep := mustApply(t, d, in, nil); rep.RowsWritten != 0 {
			t.Errorf("placed %v: again wrote %d rows", placed, rep.RowsWritten)
		}
		if got := favoritesInOrder(t, d.ID); !slices.Equal(got, after["favorites"]) {
			t.Errorf("placed %v: again: %v", placed, got)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// orderPart: a part (with account settings: part 1) with uuids, in that
// order, on Favorites, Saved and the shelf named shelf.
func orderPart(exportID, shelf string, uuids ...string) []byte {
	p := accountPart{Format: accountFileFormat, Version: accountFileVersion, ExportID: exportID, Part: 1, Of: 1,
		ExportedAt: time.Now().Unix(), LibraryID: "another-library", Shelves: []accountShelf{{Key: 1, Name: shelf, CreatedAt: 1}}}
	for i, u := range uuids {
		pos := int64(i)
		p.Books = append(p.Books, accountBook{UUID: u, Kind: "book", Identity: userPlaceholderMeta{Title: "Book " + u},
			Favorite: &accountFavorite{CreatedAt: 1, Position: &pos},
			Status:   &accountStatus{Status: "wanted", Source: "manual", UpdatedAt: 1, Position: &pos},
			Shelves:  []accountShelfEntry{{Shelf: 1, AddedAt: 1, Position: &pos}}})
	}
	b, _ := json.Marshal(p)
	return b
}

// smallParts: uid's export in the smallest parts it can be made in.
func smallParts(t *testing.T, uid int64) [][]byte {
	t.Helper()
	for limit := int64(1500); limit < 100000; limit += 250 {
		e, err := buildAccountExport(uid, limit)
		if err != nil {
			continue
		}
		var out [][]byte
		for i := range e.count() {
			p := e.partJSON(i)
			if int64(len(p)) > limit {
				t.Fatalf("part %d is %d bytes, over %d", i+1, len(p), limit)
			}
			out = append(out, p)
		}
		return out
	}
	t.Fatal("no part size worked")
	return nil
}

// Parts: in any order, any number of times, the same as one.
func TestAccountImportParts(t *testing.T) {
	a, _, _ := seedImportSource(t)
	freshImportLimits(t)
	for i := range 12 {
		userBookFixture(t, a.ID, srcUUID(200+i), fmt.Sprintf("f%02d", i), int64(200+i))
	}
	one, _ := createUser("one", "longenough-pw", false)
	many, _ := createUser("many", "longenough-pw", false)
	whole := exportOf(t, a.ID, 95*accountMB)
	mustApply(t, one, whole[0], nil)

	parts := smallParts(t, a.ID)
	if len(parts) < 3 {
		t.Fatalf("%d parts", len(parts))
	}
	order := []int{}
	for i := len(parts) - 1; i >= 0; i-- {
		order = append(order, i)
	}
	order = append(order, 1) // one twice
	for _, i := range order {
		mustApply(t, many, parts[i], nil)
	}
	diffSnapshots(t, "parts", accountSnapshot(t, one.ID), accountSnapshot(t, many.ID))
	var n int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM account_imports WHERE user_id = ?`, many.ID).Scan(&n)
	if n != len(parts) {
		t.Errorf("%d account_imports rows for %d parts", n, len(parts))
	}
}

// Every limit holds.
func TestAccountImportLimits(t *testing.T) {
	a, _, _ := seedImportSource(t)
	freshImportLimits(t)
	u, _ := createUser("importer", "longenough-pw", false)
	part := exportOf(t, a.ID, 95*accountMB)[0]

	// A body over -account-import-part-mb.
	accountMB = 1000
	accountMove.ImportPartMB = 1
	if code, _, msg := applyImport(t, u, part, nil); code != http.StatusRequestEntityTooLarge || !strings.Contains(msg, "1 MB") {
		t.Errorf("too big: %d %s", code, msg)
	}
	if code, _ := previewImport(t, u, part); code != http.StatusRequestEntityTooLarge {
		t.Errorf("too big a preview: %d", code)
	}
	accountMB = 1_000_000
	accountMove.ImportPartMB = 95

	// The same file ten times: no more stored, no more counted.
	mustApply(t, u, part, nil)
	used := importUsage(t, u.ID)
	snap := accountSnapshot(t, u.ID)
	accountImportLimiter.max = 100
	for range 9 {
		mustApply(t, u, part, nil)
	}
	if importUsage(t, u.ID) != used {
		t.Errorf("10 imports: usage %d, was %d", importUsage(t, u.ID), used)
	}
	diffSnapshots(t, "10 imports", snap, accountSnapshot(t, u.ID))

	// Another export id and part number: still nothing new.
	var p accountPart
	if err := json.Unmarshal(part, &p); err != nil {
		t.Fatal(err)
	}
	p.ExportID, p.Part, p.Of = "edited-id", 3, 7
	edited, _ := json.Marshal(p)
	mustApply(t, u, edited, nil)
	if importUsage(t, u.ID) != used {
		t.Error("an edited export id used allowance")
	}
	var records int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM account_imports WHERE user_id = ? AND export_id = 'edited-id'`, u.ID).Scan(&records)
	if records != 0 {
		t.Error("a part that wrote nothing was recorded")
	}

	// New client ids and uuids: new rows, counted; past the allowance, the
	// whole part is refused.
	fresh := func(tag string) []byte {
		q := p
		q.ExportID = "fresh-" + tag
		q.Books = nil
		for i, b := range p.Books {
			b.UUID = srcUUID(500 + i)
			if tag == "2" {
				b.UUID = srcUUID(600 + i)
			}
			for j := range b.Annotations {
				b.Annotations[j].ClientID += "-" + tag
			}
			for j := range b.Bookmarks {
				b.Bookmarks[j].ClientID += "-" + tag
			}
			b.Kind = "book"
			q.Books = append(q.Books, b)
		}
		out, _ := json.Marshal(q)
		return out
	}
	rep := mustApply(t, u, fresh("1"), nil)
	if rep.BytesWritten == 0 || importUsage(t, u.ID) <= used {
		t.Errorf("new rows not counted: %d", rep.BytesWritten)
	}
	used = importUsage(t, u.ID)
	accountMB = 1
	accountMove.ImportPartMB = 1 << 30
	// Room for less than the part's worst case, but more than it stores.
	var p2 accountPart
	if err := json.Unmarshal(fresh("2"), &p2); err != nil {
		t.Fatal(err)
	}
	ip2, err := cleanImportPart(&p2)
	if err != nil {
		t.Fatal(err)
	}
	accountMove.ImportMaxMB = int(used + ip2.worst - 1)
	snap = accountSnapshot(t, u.ID)
	if code, _, msg := applyImport(t, u, fresh("2"), nil); code != http.StatusRequestEntityTooLarge || !strings.Contains(msg, "left") {
		t.Errorf("past the allowance: %d %s", code, msg)
	}
	diffSnapshots(t, "refused part", snap, accountSnapshot(t, u.ID))
	if importUsage(t, u.ID) != used || userPlaceholder(u.ID, srcUUID(600)) != nil {
		t.Error("a refused part left something")
	}
	// The preview says so, and writes nothing.
	// It matches the books, but tries no write: it says what would be refused.
	if code, prev := previewImport(t, u, fresh("2")); code != http.StatusOK || !prev.Allowance.Over || prev.RowsWritten != 0 ||
		len(prev.Counts) == 0 || prev.Placeholders+prev.Matched+prev.StatsOnly != len(p.Books) || len(prev.Books) != len(p.Books) ||
		!slices.ContainsFunc(prev.Refused, func(s string) bool { return strings.Contains(s, "would be refused") }) {
		t.Errorf("preview past the allowance: %d %+v", code, prev)
	}
	diffSnapshots(t, "preview past the allowance", snap, accountSnapshot(t, u.ID))

	// Deleting doesn't give it back.
	deleted := 0
	for i := range p.Books {
		if userPlaceholder(u.ID, srcUUID(500+i)) != nil {
			if err := deleteUserPlaceholder(u.ID, srcUUID(500+i)); err != nil {
				t.Fatal(err)
			}
			deleted++
		}
	}
	if deleted == 0 {
		t.Fatal("no user placeholder to delete")
	}
	if importUsage(t, u.ID) != used {
		t.Error("a delete gave allowance back")
	}
	// An admin's reset does: the part refused above now goes in.
	admin, _ := staffUsers(t)
	if rec := call(t, adminUserPHMux(), admin, "POST", "/api/admin/users/"+itoa(u.ID)+"/import-allowance/reset", ""); rec.Code != http.StatusOK {
		t.Fatalf("admin reset: %d %s", rec.Code, rec.Body)
	}
	if importUsage(t, u.ID) != 0 {
		t.Error("the reset left usage")
	}
	if code, _, msg := applyImport(t, u, fresh("2"), nil); code != http.StatusOK {
		t.Errorf("after the reset, the refused part: %d %s", code, msg)
	}
	accountMB, accountMove.ImportMaxMB, accountMove.ImportPartMB = 1_000_000, 250, 95

	// One at a time.
	release, _ := accountImportsRunning.begin(u.ID)
	if code, _, _ := applyImport(t, u, part, nil); code != http.StatusConflict {
		t.Errorf("concurrent import: %d", code)
	}
	if code, _ := previewImport(t, u, part); code != http.StatusConflict {
		t.Errorf("concurrent preview: %d", code)
	}
	release()
	// One at a time on the server: another user's waits, without using up
	// their hourly count, and is told to try again if it waits too long.
	other, _ := createUser("other-importer", "longenough-pw", false)
	accountImportServerWait = 20 * time.Millisecond
	accountImportServer <- struct{}{}
	releaseServer := func() { <-accountImportServer }
	for range 3 {
		if code, _, msg := applyImport(t, other, part, nil); code != http.StatusConflict || !strings.Contains(msg, "busy with another import") {
			t.Errorf("import while another runs: %d %s", code, msg)
		}
		if code, _ := previewImport(t, other, part); code != http.StatusConflict {
			t.Errorf("preview while another runs: %d", code)
		}
	}
	if n := len(accountImportLimiter.hits["user:"+itoa(other.ID)]) + len(accountPreviewLimiter.hits["user:"+itoa(other.ID)]); n != 0 {
		t.Errorf("waiting used %d of the hourly count", n)
	}
	releaseServer()
	mustApply(t, other, part, nil)

	// A request whose upload is in waits for the slot rather than failing.
	accountImportServerWait = time.Minute
	accountImportServer <- struct{}{}
	done := make(chan int)
	go func() {
		code, _, _ := applyImport(t, other, part, nil)
		done <- code
	}()
	select {
	case code := <-done:
		t.Fatalf("ran while another import held the slot: %d", code)
	case <-time.After(50 * time.Millisecond):
	}
	releaseServer()
	if code := <-done; code != http.StatusOK {
		t.Errorf("after waiting for the slot: %d", code)
	}

	// A slow upload holds up no one: it doesn't take the server's slot (or
	// touch the database) until the whole file is in.
	slowW, slowDone := slowImport(t, u, part)
	mustApply(t, other, part, nil)
	if code, _ := previewImport(t, other, part); code != http.StatusOK {
		t.Errorf("preview during another user's slow upload: %d", code)
	}
	slowW.Close()
	if rec := <-slowDone; rec.Code != http.StatusOK {
		t.Errorf("the slow upload, once in: %d %s", rec.Code, rec.Body)
	}
	if left, _ := filepath.Glob(filepath.Join(dataDir, ".account-import-*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}

	// An upload over the limit is refused while it's read, and leaves nothing.
	accountMove.ImportPartMB = 1
	huge := `{"overrides":{},"part":{"format":"calibrefast-account","pad":"` + strings.Repeat("x", 2<<20) + `"}}`
	if rec := call(t, accountImportMux(), u, "POST", "/api/me/account-import/preview", huge); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("over the part limit: %d", rec.Code)
	}
	accountMove.ImportPartMB = 95
	if left, _ := filepath.Glob(filepath.Join(dataDir, ".account-import-*")); len(left) != 0 {
		t.Errorf("temporary files left after a refused upload: %v", left)
	}
	// Past the hourly count, refused before the upload is read.
	full := &limiter{hits: map[string][]time.Time{}, max: 0, window: time.Hour, nowFunc: time.Now}
	accountImportLimiter, full = full, accountImportLimiter
	slowW2, slowDone2 := slowImport(t, u, part)
	select {
	case rec := <-slowDone2:
		if rec.Code != http.StatusTooManyRequests {
			t.Errorf("past the hourly count, before the upload: %d", rec.Code)
		}
	case <-time.After(10 * time.Second):
		t.Error("past the hourly count, the upload was still read")
	}
	slowW2.Close()
	accountImportLimiter = full

	// The rate limit.
	accountImportLimiter = &limiter{hits: map[string][]time.Time{}, max: 2, window: time.Hour, nowFunc: time.Now}
	mustApply(t, u, part, nil)
	mustApply(t, u, part, nil)
	if code, _, _ := applyImport(t, u, part, nil); code != http.StatusTooManyRequests {
		t.Errorf("past the rate limit: %d", code)
	}
	accountImportLimiter.max = 100

	// The user placeholder cap.
	capped, _ := createUser("capped", "longenough-pw", false)
	accountMove.ImportMaxPlaceholders = 1
	threeMissing := matchPart("cap", 1, 1,
		accountBook{UUID: srcUUID(701), Kind: "book", Identity: userPlaceholderMeta{Title: "One"}, Favorite: &accountFavorite{CreatedAt: 1}},
		accountBook{UUID: srcUUID(702), Kind: "book", Identity: userPlaceholderMeta{Title: "Two"}, Favorite: &accountFavorite{CreatedAt: 1}},
		accountBook{UUID: srcUUID(703), Kind: "book", Identity: userPlaceholderMeta{Title: "Three"}, Favorite: &accountFavorite{CreatedAt: 1}},
	)
	if _, prev := previewImport(t, capped, threeMissing); prev == nil || prev.Placeholders != 1 || prev.RefusedBooks != 2 {
		t.Errorf("placeholder cap in the preview: %+v", prev)
	}
	rep = mustApply(t, capped, threeMissing, nil)
	if rep.Placeholders != 1 || rep.RefusedBooks != 2 || len(userPlaceholders(capped.ID)) != 1 || isFavorite(capped.ID, srcUUID(702)) {
		t.Errorf("placeholder cap: %+v", rep)
	}
	accountMove.ImportMaxPlaceholders = 20000

	// Rows past a cap, and strings too long: refused, and said so.
	var marks []accountBookmark
	for i := range maxBookmarksBook + 3 {
		marks = append(marks, accountBookmark{ClientID: fmt.Sprintf("bm-%d", i), Format: "epub", Position: "epubcfi(/6/2)", CreatedAt: 1})
	}
	big := matchPart("caps", 1, 1, accountBook{UUID: srcUUID(801), Kind: "book", Identity: userPlaceholderMeta{Title: "Capped"},
		Bookmarks: marks,
		Annotations: []accountAnnotation{
			{ClientID: "long", Format: "epub", Anchor: "x", Text: strings.Repeat("a", maxAnnotationText+1), CreatedAt: 1, UpdatedAt: 1},
			{ClientID: "colour", Format: "epub", Anchor: "x", Color: "javascript:", CreatedAt: 1, UpdatedAt: 1},
			{ClientID: "fine", Format: "epub", Anchor: "x", CreatedAt: 1, UpdatedAt: 1},
		},
		Status:   &accountStatus{Status: "bogus", Source: "manual", UpdatedAt: 1},
		Progress: []accountProgress{{Format: "exe", Position: "1", Percent: 0.5, UpdatedAt: 1}, {Format: "epub", Position: "1", Percent: 2, UpdatedAt: 1}},
		Events:   []accountEvent{{Kind: "finished", At: time.Now().Add(72 * time.Hour).UnixMilli()}},
	})
	_, prev := previewImport(t, capped, big)
	if prev == nil || len(prev.Books) != 1 || len(prev.Books[0].Refused) < 6 {
		t.Fatalf("caps not reported: %+v", prev)
	}
	rep = mustApply(t, capped, big, nil)
	var nb, na, ns, np, ne int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM bookmarks WHERE user_id = ?`, capped.ID).Scan(&nb)
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM annotations WHERE user_id = ?`, capped.ID).Scan(&na)
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM reading_status WHERE user_id = ?`, capped.ID).Scan(&ns)
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM reading_progress WHERE user_id = ?`, capped.ID).Scan(&np)
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM reading_events WHERE user_id = ?`, capped.ID).Scan(&ne)
	if nb != maxBookmarksBook || na != 1 || ns != 0 || np != 0 || ne != 0 {
		t.Errorf("caps: %d bookmarks, %d highlights, %d statuses, %d positions, %d events", nb, na, ns, np, ne)
	}

	// Import turned off: the routes are gone, the page says so.
	accountMove.Import = false
	if code, _, _ := applyImport(t, u, part, nil); code != http.StatusNotFound {
		t.Errorf("import off: apply %d", code)
	}
	if code, _ := previewImport(t, u, part); code != http.StatusNotFound {
		t.Errorf("import off: preview %d", code)
	}
	rec := call(t, accountImportMux(), u, "GET", "/account/move", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "allow importing account data") {
		t.Errorf("page with import off: %d", rec.Code)
	}
	accountMove.Import = true
	rec = call(t, accountImportMux(), u, "GET", "/account/move", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="move-files"`) {
		t.Errorf("page: %d", rec.Code)
	}
}

// Bad input: a bad uuid, another format or version, GET on the POST routes.
func TestAccountImportBadInput(t *testing.T) {
	u, _ := setupLibraryAndUser(t, 0)
	freshImportLimits(t)
	mux := accountImportMux()
	part := matchPart("bad", 1, 1,
		accountBook{UUID: "../../etc/passwd", Kind: "book", Identity: userPlaceholderMeta{Title: "Bad"}, Favorite: &accountFavorite{CreatedAt: 1}},
		accountBook{UUID: srcUUID(1), Kind: "weird", Identity: userPlaceholderMeta{Title: "Odd"}, Favorite: &accountFavorite{CreatedAt: 1}},
		accountBook{UUID: srcUUID(2), Kind: "book", Identity: userPlaceholderMeta{Title: "<script>alert(1)</script>"}, Favorite: &accountFavorite{CreatedAt: 1}},
	)
	rep := mustApply(t, u, part, nil)
	if rep.RefusedBooks != 2 || rep.Placeholders != 1 {
		t.Errorf("bad uuid and kind: %+v", rep)
	}
	var n int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM favorites WHERE user_id = ?`, u.ID).Scan(&n)
	if n != 1 {
		t.Errorf("%d favorites", n)
	}

	var p accountPart
	_ = json.Unmarshal(part, &p)
	for name, edit := range map[string]func(*accountPart){
		"format":    func(p *accountPart) { p.Format = "something-else" },
		"version":   func(p *accountPart) { p.Version = 2 },
		"no export": func(p *accountPart) { p.ExportID = "" },
		"export id": func(p *accountPart) { p.ExportID = "a b<c>" },
		"part":      func(p *accountPart) { p.Part, p.Of = 3, 2 },
	} {
		q := p
		edit(&q)
		b, _ := json.Marshal(q)
		if code, _, _ := applyImport(t, u, b, nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
		if code, _ := previewImport(t, u, b); code != http.StatusBadRequest {
			t.Errorf("%s preview: %d", name, code)
		}
	}
	if code, _ := previewImport(t, u, []byte("PK\x03\x04 a zip")); code != http.StatusBadRequest {
		t.Errorf("not JSON: %d", code)
	}
	for _, path := range []string{"/api/me/account-import", "/api/me/account-import/preview"} {
		if rec := call(t, mux, u, "GET", path, ""); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: %d", path, rec.Code)
		}
		if rec := call(t, mux, nil, "POST", path, string(part)); rec.Code != http.StatusUnauthorized {
			t.Errorf("signed out %s: %d", path, rec.Code)
		}
	}
	// An override with a bad uuid.
	if code, _, _ := applyImport(t, u, part, map[string]string{"not a uuid": ""}); code != http.StatusBadRequest {
		t.Errorf("bad override: %d", code)
	}
}

// Books the other server no longer knew come over as reading stats only:
// no user placeholder, out of lists, in the stats; a uuid that's a book
// here still matches exactly; title and ISBN tiers never apply to them.
func TestAccountImportUnknownBooks(t *testing.T) {
	u, _ := setupLibraryAndUser(t, 0)
	freshImportLimits(t)
	add := func(title string, authors []string) string {
		_, id, _, err := insertBookIntoCalibreDB(calibreDB, &UploadedBookMeta{OPFMetadata: OPFMetadata{Title: title, Creators: authors}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	here := add("Here", []string{"H"})
	add(unknownBookTitle, []string{"Unknown"})
	now := time.Now()
	today := now.Format(dayLayout)
	stats := func(pages int64) []accountActivity {
		return []accountActivity{{Day: today, ClientID: "web", Pages: pages, Seconds: 60, UpdatedAt: now.UnixMilli() - 1000}}
	}
	finished := &accountStatus{Status: "finished", Source: "manual", UpdatedAt: now.Unix() - 10}
	unknown := userPlaceholderMeta{Title: unknownBookTitle}
	books := []accountBook{
		{UUID: srcUUID(21), Kind: accountKindUnknown, Identity: unknown, Status: finished, Activity: stats(10),
			Events: []accountEvent{{Kind: "finished", At: now.Unix() - 10}}},
		{UUID: srcUUID(22), Kind: "book", Identity: unknown, Activity: stats(5)}, // an export from before "unknown"
		{UUID: here, Kind: accountKindUnknown, Identity: unknown, Activity: stats(7)},
	}
	part := matchPart("unknown-export", 1, 1, books...)

	code, prev := previewImport(t, u, part)
	if code != http.StatusOK {
		t.Fatalf("preview %d", code)
	}
	want := map[string]struct{ tier, result string }{
		srcUUID(21): {tierUnknown, "stats"},
		srcUUID(22): {tierUnknown, "stats"},
		here:        {tierSame, "matched"},
	}
	for _, b := range prev.Books {
		if w := want[b.UUID]; b.Tier != w.tier || b.Result != w.result {
			t.Errorf("preview %s: %s/%s, want %s/%s", b.UUID, b.Tier, b.Result, w.tier, w.result)
		}
	}
	if prev.StatsOnly != 2 || prev.Placeholders != 0 || prev.Counts[tierUnknown] != 2 {
		t.Errorf("preview counts: stats %d, placeholders %d, %v", prev.StatsOnly, prev.Placeholders, prev.Counts)
	}

	// An override can't send one onto a book (the title "Unknown book" is one here).
	rep := mustApply(t, u, part, map[string]string{srcUUID(22): here})
	if rep.StatsOnly != 2 || rep.NewPlaceholds != 0 {
		t.Errorf("apply: stats %d, new placeholders %d", rep.StatsOnly, rep.NewPlaceholds)
	}
	if n := rowsOf(t, `SELECT uuid FROM user_placeholders WHERE user_id = ?`, u.ID); len(n) != 0 {
		t.Errorf("user placeholders made: %v", n)
	}
	if got := rowsOf(t, `SELECT book_uuid || ' ' || pages AS r FROM reading_activity WHERE user_id = ?`, u.ID); len(got) != 3 ||
		!slices.Contains(got, "r="+srcUUID(21)+" 10") || !slices.Contains(got, "r="+srcUUID(22)+" 5") || !slices.Contains(got, "r="+here+" 7") {
		t.Errorf("reading activity: %v", got)
	}
	if got := rowsOf(t, `SELECT book_uuid FROM reading_events WHERE user_id = ?`, u.ID); !slices.Equal(got, []string{"book_uuid=" + srcUUID(21)}) {
		t.Errorf("reading events: %v", got)
	}
	s := getStats(t, accountImportMux(), u, today)
	if s.TodayPages != 22 || s.Totals.Pages != 22 {
		t.Errorf("stats: today %d pages, total %d; want 22", s.TodayPages, s.Totals.Pages)
	}
	if s.Totals.Finished != 1 {
		t.Errorf("finished in stats: %d, want 1", s.Totals.Finished)
	}
	rec := call(t, accountImportMux(), u, "GET", "/me/finished?api=1", "")
	if strings.Contains(rec.Body.String(), srcUUID(21)) {
		t.Errorf("an unknown book is listed in Finished: %s", rec.Body)
	}
	if code, again := previewImport(t, u, part); code != http.StatusOK || again.StatsOnly != 2 {
		t.Errorf("preview again: %d", code)
	}
}

// Migration 65 drops the bare "Unknown book" placeholders earlier imports
// made, and nothing else; the user's rows under them stay.
func TestMigrationDropsUnknownPlaceholders(t *testing.T) {
	setupTestAppDB(t)
	makeUsers(t, 1)
	metas := map[string]string{
		"bare":     `{"title":"Unknown book"}`,
		"authored": `{"title":"Unknown book","authors":["Someone"]}`,
		"isbn":     `{"title":"Unknown book","isbns":["9780306406157"]}`,
		"real":     `{"title":"Real Book","authors":["A"]}`,
	}
	for uuid, m := range metas {
		mustExecApp(t, `INSERT INTO user_placeholders (user_id, uuid, meta, created_at) VALUES (1, ?, ?, 1)`, uuid, m)
	}
	mustExecApp(t, `INSERT INTO reading_events (user_id, book_uuid, kind, at) VALUES (1, 'bare', 'finished', 1)`)
	if _, err := appDB.Exec(migrations[64]); err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(t, `SELECT uuid FROM user_placeholders`); !slices.Equal(got, []string{"uuid=authored", "uuid=isbn", "uuid=real"}) {
		t.Errorf("left: %v", got)
	}
	if got := rowsOf(t, `SELECT book_uuid FROM reading_events`); !slices.Equal(got, []string{"book_uuid=bare"}) {
		t.Errorf("the user's rows: %v", got)
	}
}

// Two copies of a book not here (the same title and author) become one
// placeholder, under the one that says most about it; a book already one
// of the user's placeholders goes onto it. Different Hardcover ids stay apart.
func TestAccountImportSamePlaceholder(t *testing.T) {
	u, _ := setupLibraryAndUser(t, 0)
	freshImportLimits(t)
	at := time.Now().Unix() - 100
	wanted := func(d int64, pos int64) *accountStatus {
		return &accountStatus{Status: "wanted", Source: "manual", UpdatedAt: at + d, Position: &pos}
	}
	id := func(hc string) userPlaceholderMeta {
		return userPlaceholderMeta{Title: "The Post-American Internet", Authors: []string{"Cory Doctorow"}, HardcoverID: hc}
	}
	books := []accountBook{
		{UUID: srcUUID(31), Kind: "placeholder", Identity: id(""), Status: wanted(0, 0)},
		{UUID: srcUUID(32), Kind: "placeholder", Identity: id("3122477"), Status: wanted(10, 1)},
		{UUID: srcUUID(33), Kind: "placeholder", Identity: id("999"), Status: wanted(5, 2)},
	}
	code, rep, body := applyImport(t, u, matchPart("same-ph", 1, 1, books...), nil)
	if code != http.StatusOK {
		t.Fatalf("apply %d %s", code, body)
	}
	ups := userPlaceholders(u.ID)
	got := map[string]string{}
	for _, p := range ups {
		got[p.UUID] = p.Meta.HardcoverID
	}
	if len(ups) != 2 || got[srcUUID(32)] != "3122477" || got[srcUUID(33)] != "999" {
		t.Errorf("placeholders: %v (report: %d new)", got, rep.NewPlaceholds)
	}
	if n := count(t, appDB, `SELECT COUNT(*) FROM reading_status WHERE user_id = ? AND book_uuid = ?`, u.ID, srcUUID(31)); n != 0 {
		t.Errorf("the copy's status stayed under its own uuid")
	}
	var status string
	if err := appDB.QueryRow(`SELECT status FROM reading_status WHERE user_id = ? AND book_uuid = ?`, u.ID, srcUUID(32)).Scan(&status); err != nil || status != "wanted" {
		t.Errorf("kept placeholder's status: %q %v", status, err)
	}

	// Another export with a copy of it: onto the placeholder u has.
	more := accountBook{UUID: srcUUID(34), Kind: "placeholder", Identity: id(""), Favorite: &accountFavorite{CreatedAt: at}}
	if code, _, body := applyImport(t, u, matchPart("same-ph-2", 1, 1, more), nil); code != http.StatusOK {
		t.Fatalf("apply 2: %d %s", code, body)
	}
	if n := len(userPlaceholders(u.ID)); n != 2 {
		t.Errorf("after a second import: %d placeholders", n)
	}
	if n := count(t, appDB, `SELECT COUNT(*) FROM favorites WHERE user_id = ? AND book_uuid IN (?, ?)`, u.ID, srcUUID(32), srcUUID(33)); n != 1 {
		t.Errorf("favorite onto an existing placeholder: %d", n)
	}
}
