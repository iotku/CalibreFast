package main

// Exporting an account: GET /account/export writes the user's own data, as
// one or more parts (account_format.go), for POST /api/me/account-import on
// another server (or this one). A part is at most ?part_mb= megabytes, so
// each one can be uploaded through a proxy with a body limit (Cloudflare's
// free plan: 100 MB); several parts come as one .zip. The same export is
// served without a session from a deleted account's export link
// (account_delete.go).
//
// The file holds private data, and is its owner's: only theirs is ever read
// (every query below is by user_id, or by their own shelves). Never in it:
// the password, sessions, linked sign-ins, sync keys, Hardcover link and
// tokens, push subscriptions, notifications, recommendation state,
// KOReader's device_progress, or other users' shelves.

import (
	"archive/zip"
	"bytes"
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

// accountMoveConfig: what this server allows in moving accounts in and out
// (the flags in main.go). Import (account_import.go) reads the Import*
// values through importPartLimit and importAllowance.
type accountMoveConfig struct {
	Export                bool // -account-export
	Import                bool // -account-import
	ImportPartMB          int  // -account-import-part-mb: largest request body
	ImportMaxMB           int  // -account-import-max-mb: lifetime allowance per user
	ImportMaxPlaceholders int  // -account-import-max-placeholders: per user
}

var accountMove = accountMoveConfig{
	Export:                true,
	Import:                true,
	ImportPartMB:          95,
	ImportMaxMB:           250,
	ImportMaxPlaceholders: 20000,
}

// accountMB: bytes in the flags' and ?part_mb's megabyte (decimal: a
// proxy's "100 MB" is never less). A variable so tests can make parts small.
var accountMB int64 = 1_000_000

const (
	exportPartMBDefault = 50 // one file up to this, else a .zip of parts: fits any import limit
	exportPartMBMax     = 95
)

// importPartLimit: the largest account part (request body) import accepts.
func importPartLimit() int64 { return int64(accountMove.ImportPartMB) * accountMB }

// importAllowance: how much one user's imports may store, in all.
func importAllowance() int64 { return int64(accountMove.ImportMaxMB) * accountMB }

// accountExportClock: the time for exports and their links (tests move it).
var accountExportClock = time.Now

// ---------------------------------------------------------------------------
// Limits on the cost of exports (and, with their own values, imports)
// ---------------------------------------------------------------------------

// oneAtATime lets each user run one of something at a time.
type oneAtATime struct {
	mu   sync.Mutex
	busy map[int64]bool
}

func newOneAtATime() *oneAtATime { return &oneAtATime{busy: map[int64]bool{}} }

// begin reports false when userID already has one running; otherwise the
// caller runs it and calls release when done.
func (o *oneAtATime) begin(userID int64) (release func(), ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.busy[userID] {
		return nil, false
	}
	o.busy[userID] = true
	return func() {
		o.mu.Lock()
		delete(o.busy, userID)
		o.mu.Unlock()
	}, true
}

var (
	accountExportsRunning = newOneAtATime()
	// accountExportLimiter: at most 6 exports per user per hour; each reads
	// all of the account.
	accountExportLimiter = &limiter{hits: map[string][]time.Time{}, max: 6, window: time.Hour, nowFunc: time.Now}
	// accountExportLinkLimiter: a deleted account's export link, per
	// address: as strict as sign-ins (guessing a token is like guessing a
	// password), but its own count, so downloads don't block signing in.
	accountExportLinkLimiter = &limiter{hits: map[string][]time.Time{}, max: 10, window: 15 * time.Minute, nowFunc: time.Now}
)

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// accountExportHandler: GET /account/export?part_mb=N, the signed-in user's
// own account.
func accountExportHandler(w http.ResponseWriter, r *http.Request) {
	if !accountMove.Export {
		http.NotFound(w, r)
		return
	}
	serveAccountExport(w, r, currentUser(r))
}

// accountExportTokenHandler: GET /account/export/t/{token}, a deleted
// account's export link (account_delete.go): no session, the token is the
// key. 404 when it's unknown, expired, the account was restored or purged,
// or exports are off; limited per address like sign-ins, since a guess costs
// as much as a password guess.
func accountExportTokenHandler(w http.ResponseWriter, r *http.Request) {
	if !accountMove.Export {
		http.NotFound(w, r)
		return
	}
	if !accountExportLinkLimiter.allow("ip:" + clientIP(r)) {
		http.Error(w, "Too many attempts. Try again in a few minutes.", http.StatusTooManyRequests)
		return
	}
	u := accountExportTokenUser(r.PathValue("token"))
	if u == nil {
		http.NotFound(w, r)
		return
	}
	serveAccountExport(w, r, u)
}

// accountExportLinkPrefix: a deleted account's export link, before its token.
const accountExportLinkPrefix = "/account/export/t/"

// loggedPath: a request path as it may be logged: a secret in it (an
// export link's token, a one-time sign-in link's) is left out.
func loggedPath(p string) string {
	for _, prefix := range []string{accountExportLinkPrefix, "/l/"} {
		if strings.HasPrefix(p, prefix) {
			return prefix + "…"
		}
	}
	return p
}

// accountExportTokenUser: the deleted account a live export token is for,
// or nil.
func accountExportTokenUser(token string) *User {
	if token == "" || len(token) > 128 {
		return nil
	}
	var id int64
	err := appDB.QueryRow(`SELECT t.user_id FROM account_export_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = ? AND t.expires_at > ? AND u.deleted_at IS NOT NULL`,
		hashToken(token), accountExportClock().Unix()).Scan(&id)
	if err != nil {
		return nil
	}
	u, err := getUserByID(id)
	if err != nil {
		return nil
	}
	return u
}

// accountLimitsHandler: GET /api/me/account-import/limits: what this server
// allows, for the move page (and the user's own use of it so far).
func accountLimitsHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	out := accountMoveLimits{
		Export:          accountMove.Export,
		Import:          accountMove.Import,
		ExportPartMB:    exportPartMBDefault,
		PartMB:          accountMove.ImportPartMB,
		PartBytes:       importPartLimit(),
		MaxMB:           accountMove.ImportMaxMB,
		MaxBytes:        importAllowance(),
		MaxPlaceholders: accountMove.ImportMaxPlaceholders,
	}
	_ = appDB.QueryRow(`SELECT bytes FROM account_import_usage WHERE user_id = ?`, u.ID).Scan(&out.UsedBytes)
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM user_placeholders WHERE user_id = ?`, u.ID).Scan(&out.Placeholders)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

type accountMoveLimits struct {
	Export          bool  `json:"export"`
	Import          bool  `json:"import"`
	ExportPartMB    int   `json:"export_part_mb"` // the export's default part size
	PartMB          int   `json:"part_mb"`        // largest part import takes
	PartBytes       int64 `json:"part_bytes"`
	MaxMB           int   `json:"max_mb"` // lifetime allowance per user
	MaxBytes        int64 `json:"max_bytes"`
	MaxPlaceholders int   `json:"max_placeholders"`
	UsedBytes       int64 `json:"used_bytes"`   // this user's imports so far
	Placeholders    int   `json:"placeholders"` // this user's user placeholders
}

// exportPartBytes: ?part_mb in bytes: 50 MB by default, 1–95 (no page offers a choice).
func exportPartBytes(v string) int64 {
	mb, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		mb = exportPartMBDefault
	}
	return int64(min(max(mb, 1), exportPartMBMax)) * accountMB
}

// serveAccountExport writes u's export: one .json, or a .zip of its parts.
func serveAccountExport(w http.ResponseWriter, r *http.Request, u *User) {
	release, ok := accountExportsRunning.begin(u.ID)
	if !ok {
		http.Error(w, "An export of this account is already running. Wait for it to finish.", http.StatusConflict)
		return
	}
	defer release()
	if !accountExportLimiter.allow("user:" + strconv.FormatInt(u.ID, 10)) {
		w.Header().Set("Retry-After", "3600")
		http.Error(w, "This account was exported too often in the last hour. Try again later.", http.StatusTooManyRequests)
		return
	}
	e, err := buildAccountExport(u.ID, exportPartBytes(r.URL.Query().Get("part_mb")))
	if errors.Is(err, errAccountPartTooSmall) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "export account", "id", u.ID, "err", logsafe.Text(err))
		http.Error(w, "export failed", http.StatusInternalServerError)
		return
	}
	date := time.Unix(e.head.ExportedAt, 0).Format("2006-01-02")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Account-Parts", strconv.Itoa(e.count()))
	if e.count() == 1 {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment",
			map[string]string{"filename": "calibrefast-account-" + date + ".json"}))
		if err := e.writePart(w, 0); err != nil {
			slog.ErrorContext(r.Context(), "export account", "id", u.ID, "err", logsafe.Text(err))
		}
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment",
		map[string]string{"filename": "calibrefast-account-" + date + ".zip"}))
	zw := zip.NewWriter(w)
	for i := range e.count() {
		f, err := zw.CreateHeader(&zip.FileHeader{Name: e.partName(i, date), Method: zip.Deflate,
			Modified: time.Unix(e.head.ExportedAt, 0)})
		if err == nil {
			err = e.writePart(f, i)
		}
		if err != nil {
			slog.ErrorContext(r.Context(), "export account", "id", u.ID, "err", logsafe.Text(err))
			return
		}
	}
	if err := zw.Close(); err != nil {
		slog.ErrorContext(r.Context(), "export account", "id", u.ID, "err", logsafe.Text(err))
	}
}

// ---------------------------------------------------------------------------
// Building the parts
// ---------------------------------------------------------------------------

// accountExport: an export split into parts, ready to write.
type accountExport struct {
	head  accountPart // the header, shelves and (part 1's) account settings
	parts [][][]byte  // each part's books, each encoded
}

var errAccountPartTooSmall = errors.New("the part size is too small for this account: choose a larger one")

func (e *accountExport) count() int { return len(e.parts) }

// partName: part i's (0-based) file name in the .zip.
func (e *accountExport) partName(i int, date string) string {
	return fmt.Sprintf("calibrefast-account-%s-part-%02d-of-%02d.json", date, i+1, e.count())
}

// header: part i's (0-based) document without its books.
func (e *accountExport) header(i, of int) []byte {
	p := e.head
	p.Part, p.Of = i+1, of
	if i != 0 {
		p.Account = nil
	}
	p.Books = []accountBook{}
	b, err := json.Marshal(p)
	if err != nil {
		panic(err) // nothing in it can fail to encode
	}
	// "books" is accountPart's last field.
	return bytes.TrimSuffix(b, []byte(`[]}`))
}

// writePart writes part i (0-based): the header, then its books.
func (e *accountExport) writePart(w io.Writer, i int) error {
	if _, err := w.Write(e.header(i, e.count())); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "["); err != nil {
		return err
	}
	for j, b := range e.parts[i] {
		if j > 0 {
			if _, err := io.WriteString(w, ","); err != nil {
				return err
			}
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "]}")
	return err
}

// partJSON: part i (0-based) as one document.
func (e *accountExport) partJSON(i int) []byte {
	var buf bytes.Buffer
	_ = e.writePart(&buf, i)
	return buf.Bytes()
}

// buildAccountExport reads userID's account and splits it into parts of at
// most limit bytes each. Books go by uuid, whole, into the part they fit;
// one too big for a part alone has its rows spread over consecutive parts.
func buildAccountExport(userID int64, limit int64) (*accountExport, error) {
	data, err := readAccountData(userID)
	if err != nil {
		return nil, err
	}
	e := &accountExport{head: accountPart{
		Format:     accountFileFormat,
		Version:    accountFileVersion,
		ExportID:   randomToken(16),
		ExportedAt: accountExportClock().Unix(),
		LibraryID:  calibreLibraryID(),
		Account:    data.account,
		Shelves:    data.shelves,
	}}
	// Room for the header, as long as it can be (Part and Of at their widest).
	const wide = 999999
	first := int64(len(e.header(0, wide)) + len("[]}"))
	later := int64(len(e.header(1, wide)) + len("[]}"))
	budget := func(part int) int64 {
		if part == 0 {
			return limit - first
		}
		return limit - later
	}
	least := min(budget(0), budget(1))
	if least < 1024 {
		return nil, errAccountPartTooSmall
	}

	var entries [][]byte
	for _, b := range data.books {
		enc, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		if int64(len(enc)) <= least {
			entries = append(entries, enc)
			continue
		}
		chunks, err := splitAccountBook(*b, least)
		if err != nil {
			return nil, err
		}
		entries = append(entries, chunks...)
	}

	var cur [][]byte
	var size int64
	for _, enc := range entries {
		add := int64(len(enc))
		if len(cur) > 0 {
			add++ // the comma
		}
		if len(cur) > 0 && size+add > budget(len(e.parts)) {
			e.parts = append(e.parts, cur)
			cur, size, add = nil, 0, int64(len(enc))
		}
		if add > budget(len(e.parts)) {
			return nil, errAccountPartTooSmall
		}
		cur = append(cur, enc)
		size += add
	}
	e.parts = append(e.parts, cur)
	return e, nil
}

// splitAccountBook: a book too big for one part as several entries of at
// most budget bytes, each with its uuid, identity and kind and a share of
// its rows; the first also has what isn't a list (favorite, status, …).
// Each is filled before the next starts, so no two share a part.
func splitAccountBook(b accountBook, budget int64) ([][]byte, error) {
	type row struct {
		field string
		size  int64
		add   func(*accountBook)
	}
	var rows []row
	addRows := func(field string, n int, at func(i int) any, add func(*accountBook, int)) {
		for i := range n {
			enc, _ := json.Marshal(at(i))
			rows = append(rows, row{field, int64(len(enc)), func(c *accountBook) { add(c, i) }})
		}
	}
	addRows("progress", len(b.Progress), func(i int) any { return b.Progress[i] },
		func(c *accountBook, i int) { c.Progress = append(c.Progress, b.Progress[i]) })
	addRows("bookmarks", len(b.Bookmarks), func(i int) any { return b.Bookmarks[i] },
		func(c *accountBook, i int) { c.Bookmarks = append(c.Bookmarks, b.Bookmarks[i]) })
	addRows("annotations", len(b.Annotations), func(i int) any { return b.Annotations[i] },
		func(c *accountBook, i int) { c.Annotations = append(c.Annotations, b.Annotations[i]) })
	addRows("activity", len(b.Activity), func(i int) any { return b.Activity[i] },
		func(c *accountBook, i int) { c.Activity = append(c.Activity, b.Activity[i]) })
	addRows("events", len(b.Events), func(i int) any { return b.Events[i] },
		func(c *accountBook, i int) { c.Events = append(c.Events, b.Events[i]) })
	addRows("shelves", len(b.Shelves), func(i int) any { return b.Shelves[i] },
		func(c *accountBook, i int) { c.Shelves = append(c.Shelves, b.Shelves[i]) })
	addRows("mark_changes", len(b.MarkChanges), func(i int) any { return b.MarkChanges[i] },
		func(c *accountBook, i int) { c.MarkChanges = append(c.MarkChanges, b.MarkChanges[i]) })

	bare := accountBook{UUID: b.UUID, Identity: b.Identity, Kind: b.Kind}
	cur := bare
	cur.Favorite, cur.Status, cur.Rating, cur.NotInterested, cur.OnDeckDismiss = b.Favorite, b.Status, b.Rating, b.NotInterested, b.OnDeckDismiss
	var out [][]byte
	var size int64
	var fields map[string]bool
	start := func(c accountBook) error {
		enc, err := json.Marshal(c)
		if err != nil {
			return err
		}
		if int64(len(enc)) > budget {
			return errAccountPartTooSmall
		}
		cur, size, fields = c, int64(len(enc)), map[string]bool{}
		return nil
	}
	flush := func() error {
		enc, err := json.Marshal(cur)
		if err != nil {
			return err
		}
		if int64(len(enc)) > budget { // the estimate below is an upper bound
			return fmt.Errorf("export: book %s's share is %d bytes, over %d", b.UUID, len(enc), budget)
		}
		out = append(out, enc)
		return nil
	}
	if err := start(cur); err != nil {
		return nil, err
	}
	cost := func(r row) int64 {
		if fields[r.field] {
			return r.size + 1 // ,row
		}
		return r.size + int64(len(r.field)) + 6 // ,"field":[row]
	}
	for _, r := range rows {
		if size+cost(r) > budget {
			if err := flush(); err != nil {
				return nil, err
			}
			if err := start(bare); err != nil {
				return nil, err
			}
			if size+cost(r) > budget {
				return nil, errAccountPartTooSmall
			}
		}
		size += cost(r)
		fields[r.field] = true
		r.add(&cur)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

// calibreLibraryID: Calibre's id for this library (metadata.db library_id),
// or "".
func calibreLibraryID() string {
	if calibreDB == nil {
		return ""
	}
	var id string
	_ = calibreDB.QueryRow(`SELECT uuid FROM library_id LIMIT 1`).Scan(&id)
	return id
}

// ---------------------------------------------------------------------------
// Reading the account
// ---------------------------------------------------------------------------

type accountData struct {
	account *accountSettings
	shelves []accountShelf
	books   []*accountBook // by uuid
}

// readAccountData reads all of userID's account in one read transaction,
// so what's exported is one moment's, then finds each book's identity.
// Placeholders are loaded first: the app DB has one connection, which the
// transaction holds.
func readAccountData(userID int64) (*accountData, error) {
	allPlaceholders()
	tx, err := appDB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	d := &accountData{}
	books := map[string]*accountBook{}
	userMeta := map[string]userPlaceholderMeta{}
	if d.account, err = readAccountSettings(tx, userID); err != nil {
		return nil, err
	}
	shelfKeys := map[int64]int{}
	if d.shelves, err = readAccountShelves(tx, userID, shelfKeys); err != nil {
		return nil, err
	}
	if err := readAccountBooks(tx, userID, shelfKeys, books, userMeta); err != nil {
		return nil, err
	}
	digests := map[string][]string{}
	stmt, err := tx.Prepare(`SELECT digest FROM book_digests WHERE book_uuid = ? ORDER BY format`)
	if err != nil {
		return nil, err
	}
	for uuid := range books {
		if err := eachRow(stmt.Query(uuid))(func(rows *sql.Rows) error {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			digests[uuid] = append(digests[uuid], s)
			return nil
		}); err != nil {
			stmt.Close()
			return nil, err
		}
	}
	stmt.Close()
	if err := tx.Rollback(); err != nil {
		return nil, err
	}

	uuids := make([]string, 0, len(books))
	for uuid := range books {
		uuids = append(uuids, uuid)
	}
	slices.Sort(uuids)
	ids := bookIdentities(uuids, userMeta)
	c := currentCatalog()
	for _, uuid := range uuids {
		b := books[uuid]
		id := ids[uuid]
		// Merged into a book still here: what the merge copied onto that
		// book (mergeReaderData) goes with it, not again under this uuid,
		// where it could land first on the other server and take the
		// kept book's place in a list.
		if !inLibrary(c, uuid) {
			if to := mergedInto(uuid); to != "" && to != uuid {
				if inLibrary(c, to) {
					b.mergedAway(uuid, books[to])
					if b.empty() {
						continue
					}
				}
			}
		}
		if id.unknown && !b.worthKeepingUnknown() {
			continue // an "Unknown book" with only marks on it: nothing to find it by, nothing to lose
		}
		b.Identity, b.Kind = id.meta, id.kind
		b.Identity.Digests = digests[uuid]
		d.books = append(d.books, b)
	}
	return d, nil
}

// eachRow runs scan on every row of a query's result.
func eachRow(rows *sql.Rows, err error) func(scan func(*sql.Rows) error) error {
	return func(scan func(*sql.Rows) error) error {
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
}

func nullPos(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func readAccountSettings(tx *sql.Tx, uid int64) (*accountSettings, error) {
	s := &accountSettings{}
	var raw string
	if err := tx.QueryRow(`SELECT prefs FROM user_prefs WHERE user_id = ?`, uid).Scan(&raw); err == nil && json.Valid([]byte(raw)) {
		s.Prefs = json.RawMessage(raw)
	} else if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err := tx.QueryRow(`SELECT zone FROM user_time_zones WHERE user_id = ?`, uid).Scan(&s.TimeZone); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	raw = ""
	if err := tx.QueryRow(`SELECT layout FROM home_layout WHERE user_id = ?`, uid).Scan(&raw); err == nil && json.Valid([]byte(raw)) {
		s.HomeLayout = json.RawMessage(raw)
	} else if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err := eachRow(tx.Query(`SELECT name FROM hidden_tags WHERE user_id = ? ORDER BY name`, uid))(func(rows *sql.Rows) error {
		var n string
		err := rows.Scan(&n)
		s.HiddenTags = append(s.HiddenTags, n)
		return err
	}); err != nil {
		return nil, err
	}
	if err := eachRow(tx.Query(`SELECT name, position FROM tag_pins WHERE user_id = ? ORDER BY position, name`, uid))(func(rows *sql.Rows) error {
		var p accountPin
		var pos sql.NullInt64
		err := rows.Scan(&p.Name, &pos)
		p.Position = nullPos(pos)
		s.TagPins = append(s.TagPins, p)
		return err
	}); err != nil {
		return nil, err
	}
	if err := eachRow(tx.Query(`SELECT name, position, show_finished FROM series_pins WHERE user_id = ? ORDER BY position, name`, uid))(func(rows *sql.Rows) error {
		var p accountPin
		var pos sql.NullInt64
		err := rows.Scan(&p.Name, &pos, &p.ShowFinished)
		p.Position = nullPos(pos)
		s.SeriesPins = append(s.SeriesPins, p)
		return err
	}); err != nil {
		return nil, err
	}
	// Live favorites only: a removed one's tombstone is for Hardcover's sync.
	if err := eachRow(tx.Query(`SELECT kind, name, origin, created_at, position FROM aggregate_favorites
		WHERE user_id = ? AND removed_at IS NULL ORDER BY kind, position IS NULL, position, created_at, name`, uid))(func(rows *sql.Rows) error {
		var f accountAggFavorite
		var pos sql.NullInt64
		err := rows.Scan(&f.Kind, &f.Name, &f.Origin, &f.CreatedAt, &pos)
		f.Position = nullPos(pos)
		s.AggregateFavorites = append(s.AggregateFavorites, f)
		return err
	}); err != nil {
		return nil, err
	}
	return s, nil
}

// readAccountShelves: the user's own shelves, keyed 1, 2, … (keys: shelf id
// → key).
func readAccountShelves(tx *sql.Tx, uid int64, keys map[int64]int) ([]accountShelf, error) {
	var out []accountShelf
	err := eachRow(tx.Query(`SELECT s.id, s.name, s.description, s.private, s.position, s.created_at,
			COALESCE(p.pinned, 0), p.position, COALESCE(s.query, '')
		FROM shelves s LEFT JOIN shelf_pins p ON p.shelf_id = s.id AND p.user_id = s.owner_id
		WHERE s.owner_id = ? ORDER BY s.id`, uid))(func(rows *sql.Rows) error {
		var id int64
		var sh accountShelf
		var pos, pin sql.NullInt64
		if err := rows.Scan(&id, &sh.Name, &sh.Description, &sh.Private, &pos, &sh.CreatedAt, &sh.Pinned, &pin, &sh.Query); err != nil {
			return err
		}
		sh.Key = len(out) + 1
		sh.Position, sh.PinPosition = nullPos(pos), nullPos(pin)
		keys[id] = sh.Key
		out = append(out, sh)
		return nil
	})
	return out, err
}

// readAccountBooks: every userBookTables row of the user's (live
// annotations only), and their user placeholders, by book.
func readAccountBooks(tx *sql.Tx, uid int64, shelfKeys map[int64]int, books map[string]*accountBook, userMeta map[string]userPlaceholderMeta) error {
	get := func(uuid string) *accountBook {
		b := books[uuid]
		if b == nil {
			b = &accountBook{UUID: uuid}
			books[uuid] = b
		}
		return b
	}
	var uuid string
	var pos sql.NullInt64
	steps := []struct {
		q    string
		scan func(*sql.Rows) error
	}{
		{`SELECT book_uuid, created_at, position FROM favorites WHERE user_id = ?`, func(rows *sql.Rows) error {
			var f accountFavorite
			err := rows.Scan(&uuid, &f.CreatedAt, &pos)
			f.Position = nullPos(pos)
			get(uuid).Favorite = &f
			return err
		}},
		{`SELECT book_uuid, status, source, updated_at, position FROM reading_status WHERE user_id = ?`, func(rows *sql.Rows) error {
			var s accountStatus
			err := rows.Scan(&uuid, &s.Status, &s.Source, &s.UpdatedAt, &pos)
			s.Position = nullPos(pos)
			get(uuid).Status = &s
			return err
		}},
		{`SELECT book_uuid, rating, updated_at FROM user_ratings WHERE user_id = ?`, func(rows *sql.Rows) error {
			var r accountRating
			err := rows.Scan(&uuid, &r.Rating, &r.UpdatedAt)
			get(uuid).Rating = &r
			return err
		}},
		{`SELECT book_uuid, format, position, percent, updated_at FROM reading_progress WHERE user_id = ? ORDER BY format`, func(rows *sql.Rows) error {
			var p accountProgress
			err := rows.Scan(&uuid, &p.Format, &p.Position, &p.Percent, &p.UpdatedAt)
			b := get(uuid)
			b.Progress = append(b.Progress, p)
			return err
		}},
		{`SELECT book_uuid, client_id, format, position, label, created_at FROM bookmarks WHERE user_id = ? ORDER BY created_at, client_id`, func(rows *sql.Rows) error {
			var m accountBookmark
			err := rows.Scan(&uuid, &m.ClientID, &m.Format, &m.Position, &m.Label, &m.CreatedAt)
			b := get(uuid)
			b.Bookmarks = append(b.Bookmarks, m)
			return err
		}},
		{`SELECT book_uuid, client_id, format, anchor, text, note, color, chapter, page, created_at, updated_at
			FROM annotations WHERE user_id = ? AND deleted = 0 ORDER BY created_at, client_id`, func(rows *sql.Rows) error {
			var a accountAnnotation
			err := rows.Scan(&uuid, &a.ClientID, &a.Format, &a.Anchor, &a.Text, &a.Note, &a.Color, &a.Chapter, &a.Page, &a.CreatedAt, &a.UpdatedAt)
			b := get(uuid)
			b.Annotations = append(b.Annotations, a)
			return err
		}},
		{`SELECT book_uuid, day, client_id, pages, seconds, updated_at FROM reading_activity WHERE user_id = ? ORDER BY day, client_id`, func(rows *sql.Rows) error {
			var a accountActivity
			err := rows.Scan(&uuid, &a.Day, &a.ClientID, &a.Pages, &a.Seconds, &a.UpdatedAt)
			b := get(uuid)
			b.Activity = append(b.Activity, a)
			return err
		}},
		{`SELECT book_uuid, kind, at FROM reading_events WHERE user_id = ? ORDER BY at, kind`, func(rows *sql.Rows) error {
			var ev accountEvent
			err := rows.Scan(&uuid, &ev.Kind, &ev.At)
			b := get(uuid)
			b.Events = append(b.Events, ev)
			return err
		}},
		{`SELECT book_uuid, created_at FROM not_interested WHERE user_id = ?`, func(rows *sql.Rows) error {
			var at int64
			err := rows.Scan(&uuid, &at)
			get(uuid).NotInterested = max(at, 1)
			return err
		}},
		{`SELECT book_uuid, created_at FROM on_deck_dismissed WHERE user_id = ?`, func(rows *sql.Rows) error {
			var at int64
			err := rows.Scan(&uuid, &at)
			get(uuid).OnDeckDismiss = max(at, 1)
			return err
		}},
		{`SELECT book_uuid, field, changed_at FROM mark_changes WHERE user_id = ? ORDER BY field`, func(rows *sql.Rows) error {
			var m accountMarkChange
			err := rows.Scan(&uuid, &m.Field, &m.ChangedAt)
			b := get(uuid)
			b.MarkChanges = append(b.MarkChanges, m)
			return err
		}},
		// Only the user's own shelves: a book on someone else's is theirs.
		{`SELECT b.book_uuid, b.shelf_id, b.added_at, b.position FROM shelf_books b JOIN shelves s ON s.id = b.shelf_id
			WHERE s.owner_id = ? ORDER BY b.shelf_id`, func(rows *sql.Rows) error {
			var e accountShelfEntry
			var shelf int64
			err := rows.Scan(&uuid, &shelf, &e.AddedAt, &pos)
			e.Shelf, e.Position = shelfKeys[shelf], nullPos(pos)
			if e.Shelf != 0 {
				b := get(uuid)
				b.Shelves = append(b.Shelves, e)
			}
			return err
		}},
		{`SELECT uuid, meta FROM user_placeholders WHERE user_id = ?`, func(rows *sql.Rows) error {
			var meta string
			if err := rows.Scan(&uuid, &meta); err != nil {
				return err
			}
			var m userPlaceholderMeta
			_ = json.Unmarshal([]byte(meta), &m) // stored cleaned; a bad one exports bare
			userMeta[uuid] = m
			get(uuid)
			return nil
		}},
	}
	for _, s := range steps {
		if err := eachRow(tx.Query(s.q, uid))(s.scan); err != nil {
			return err
		}
	}
	return nil
}

type bookIdentity struct {
	meta    userPlaceholderMeta
	kind    string
	unknown bool // nothing is known of it: "Unknown book"
}

// unknownBookTitle: an exported book's title when nothing else is known.
const unknownBookTitle = "Unknown book"

// inLibrary: uuid is a book in the library (metadata.db, should the
// catalog not have it yet).
func inLibrary(c *catalog, uuid string) bool {
	if _, ok := c.lookup(uuid); ok {
		return true
	}
	return calibreDB != nil && bookExists(uuid)
}

// mergedAway drops from b (the user's rows about uuid, a book merged into
// kept's) what the merge copied onto kept: favorite, status, rating, progress,
// shelves and the mark changes about them (activity and events moved
// then), and the bookmarks and highlights kept has copies of (their
// client ids with "-m" and uuid's first 8 characters). Those it couldn't
// copy, from another file, stay: they may find that file elsewhere.
func (b *accountBook) mergedAway(uuid string, kept *accountBook) {
	b.Favorite, b.Status, b.Rating, b.Progress, b.Shelves, b.MarkChanges = nil, nil, nil, nil, nil, nil
	b.Activity, b.Events = nil, nil
	if kept == nil {
		return
	}
	suffix := "-m" + uuid[:min(8, len(uuid))]
	copied := map[string]bool{}
	for _, a := range kept.Annotations {
		copied["a "+a.ClientID] = true
	}
	for _, m := range kept.Bookmarks {
		copied["b "+m.ClientID] = true
	}
	b.Annotations = slices.DeleteFunc(b.Annotations, func(a accountAnnotation) bool { return copied["a "+a.ClientID+suffix] })
	b.Bookmarks = slices.DeleteFunc(b.Bookmarks, func(m accountBookmark) bool { return copied["b "+m.ClientID+suffix] })
}

// empty: nothing of the user's is left on b.
func (b *accountBook) empty() bool {
	return b.Favorite == nil && b.Status == nil && b.Rating == nil && len(b.Progress) == 0 && len(b.Bookmarks) == 0 && len(b.Annotations) == 0 &&
		len(b.Activity) == 0 && len(b.Events) == 0 && len(b.Shelves) == 0 && b.NotInterested == 0 && b.OnDeckDismiss == 0 &&
		len(b.MarkChanges) == 0
}

// worthKeepingUnknown: b, though nothing is known of what book it is,
// holds the user's own reading (highlights, bookmarks, a place, a status,
// a rating, or reading stats: the time spent and the books finished still count on
// the other server), so it's exported anyway.
func (b *accountBook) worthKeepingUnknown() bool {
	return len(b.Annotations) > 0 || len(b.Bookmarks) > 0 || len(b.Progress) > 0 || b.Status != nil ||
		b.Rating != nil || len(b.Activity) > 0 || len(b.Events) > 0
}

// bookIdentities: what each uuid is, so another server can find it: a
// library book (the catalog, or metadata.db for one it hasn't read yet), a
// global placeholder, or one of the user's own. A book that left the
// library: as the recycling bin keeps it (recycledIdentities), else as the
// placeholder it replaced was (replacedPlaceholderIdentities), else
// unknown.
func bookIdentities(uuids []string, userMeta map[string]userPlaceholderMeta) map[string]bookIdentity {
	out := map[string]bookIdentity{}
	c := currentCatalog()
	var rest []string
	for _, uuid := range uuids {
		if b, ok := c.lookup(uuid); ok {
			out[uuid] = bookIdentity{meta: catalogIdentity(c, &b), kind: "book"}
		} else {
			rest = append(rest, uuid)
		}
	}
	if calibreDB != nil {
		for chunk := range slices.Chunk(rest, 500) {
			names := newCatalog()
			found, err := loadCatalogBooks(calibreDB, chunk, names)
			if err != nil {
				slog.Error("export: reading books", "err", logsafe.Text(err))
				break
			}
			for i := range found {
				out[found[i].UUID] = bookIdentity{meta: catalogIdentity(names, &found[i]), kind: "book"}
			}
		}
	}
	var gone []string
	for _, uuid := range rest {
		if _, ok := out[uuid]; ok {
			continue
		}
		if p := placeholderByUUID(uuid); p != nil {
			out[uuid] = bookIdentity{meta: placeholderIdentity(p), kind: "placeholder"}
		} else if m, ok := userMeta[uuid]; ok {
			m.Digests = nil // the book's own, read again from book_digests
			m.Refused = nil // this server's uuids
			out[uuid] = bookIdentity{meta: m, kind: "user_placeholder"}
		} else {
			gone = append(gone, uuid)
		}
	}
	if len(gone) == 0 {
		return out
	}
	for uuid, m := range recycledIdentities(gone) {
		out[uuid] = bookIdentity{meta: m, kind: "book"}
	}
	gone = slices.DeleteFunc(gone, func(u string) bool { _, ok := out[u]; return ok })
	for uuid, m := range replacedPlaceholderIdentities(gone) {
		out[uuid] = bookIdentity{meta: m, kind: "placeholder"}
	}
	gone = slices.DeleteFunc(gone, func(u string) bool { _, ok := out[u]; return ok })
	for uuid, m := range editedBookIdentities(gone) {
		out[uuid] = bookIdentity{meta: m, kind: "book"}
	}
	for _, uuid := range gone {
		if _, ok := out[uuid]; !ok {
			out[uuid] = bookIdentity{meta: userPlaceholderMeta{Title: unknownBookTitle}, kind: accountKindUnknown, unknown: true}
		}
	}
	return out
}

// accountKindUnknown: an exported book nothing is known of any more; the
// importer keeps its reading stats and makes no placeholder of it.
const accountKindUnknown = "unknown"

// editedBookIdentities: the identities of uuids from the newest edit of
// each in the activity log (logBookEdit's snapshot), for books since gone
// from the library and the recycling bin.
func editedBookIdentities(uuids []string) map[string]userPlaceholderMeta {
	out := map[string]userPlaceholderMeta{}
	if appDB == nil {
		return out
	}
	for chunk := range slices.Chunk(uuids, 500) {
		if err := eachRow(appDB.Query(`SELECT target, title, COALESCE(after, before, '') FROM edit_log
			WHERE kind = ? AND target IN (`+placeholders(len(chunk))+`) ORDER BY at DESC, id DESC`,
			append([]any{logKindBook}, toArgs(chunk)...)...))(func(rows *sql.Rows) error {
			var uuid, title, snap string
			if err := rows.Scan(&uuid, &title, &snap); err != nil {
				return err
			}
			if _, done := out[uuid]; done {
				return nil
			}
			var s bookSnap
			_ = json.Unmarshal([]byte(snap), &s) // a bad one leaves the title
			p := placeholder{UUID: uuid}
			p.Meta.Title = cmp.Or(strings.TrimSpace(s.Title), strings.TrimSpace(title))
			if p.Meta.Title == "" {
				return nil
			}
			p.Meta.Creators, p.Meta.Identifiers, p.Meta.Languages = s.Creators, s.Identifiers, s.Languages
			p.Meta.Publisher, p.Meta.Date, p.Meta.Series = s.Publisher, s.Date, s.Series
			p.Meta.SeriesIndex = s.SeriesIndex
			out[uuid] = placeholderIdentity(&p)
			return nil
		}); err != nil {
			slog.Error("export: the activity log", "err", logsafe.Text(err))
			break
		}
	}
	return out
}

// recycledIdentities: the identities of the books in uuids that are in the
// recycling bin (recycle.go), from the newest batch that has each: as its
// metadata.db had them, else as its batch.json names them.
func recycledIdentities(uuids []string) map[string]userPlaceholderMeta {
	out := map[string]userPlaceholderMeta{}
	batches, err := listRecycleBatches() // newest first
	if err != nil {
		slog.Error("export: the recycling bin", "err", logsafe.Text(err))
		return out
	}
	want := map[string]bool{}
	for _, u := range uuids {
		want[u] = true
	}
	for _, batch := range batches {
		var here []recycledBook
		for _, b := range batch.Books {
			if want[b.UUID] {
				if _, done := out[b.UUID]; !done {
					here = append(here, b)
				}
			}
		}
		if len(here) == 0 {
			continue
		}
		ids := make([]string, len(here))
		for i, b := range here {
			ids[i] = b.UUID
		}
		for uuid, m := range recycledBatchIdentities(batch, ids) {
			out[uuid] = m
		}
		for _, b := range here {
			if _, ok := out[b.UUID]; !ok && strings.TrimSpace(b.Title) != "" {
				out[b.UUID] = userPlaceholderMeta{Title: b.Title, Authors: splitAuthors(b.Authors)}
			}
		}
	}
	return out
}

// recycledBatchIdentities: uuids' identities from batch's metadata.db (read
// only); none when it can't be read.
func recycledBatchIdentities(batch *recycleBatch, uuids []string) map[string]userPlaceholderMeta {
	out := map[string]userPlaceholderMeta{}
	path := filepath.Join(batch.dir(), recycleDBFile)
	if _, err := os.Stat(path); err != nil {
		return out
	}
	db, err := sql.Open("sqlite3", calibreDSN(path, true))
	if err != nil {
		slog.Error("export: recycling bin batch", "batch", logsafe.Text(batch.ID), "err", logsafe.Text(err))
		return out
	}
	defer db.Close()
	for chunk := range slices.Chunk(uuids, 500) {
		names := newCatalog()
		found, err := loadCatalogBooks(db, chunk, names)
		if err != nil {
			slog.Error("export: recycling bin batch", "batch", logsafe.Text(batch.ID), "err", logsafe.Text(err))
			return out
		}
		for i := range found {
			out[found[i].UUID] = catalogIdentity(names, &found[i])
		}
	}
	return out
}

// replacedPlaceholderIdentities: the identities of the uuids that were
// global placeholders, since replaced by a library book. One removed by
// hand (no book replaced it) is left out: its savers' marks stayed under
// it, out of every list here, and sent as a placeholder they'd come back
// on the other server, often beside the placeholder that took its place.
// It goes as unknown: its reading stats, if any, and nothing else.
func replacedPlaceholderIdentities(uuids []string) map[string]userPlaceholderMeta {
	out := map[string]userPlaceholderMeta{}
	if appDB == nil {
		return out
	}
	for chunk := range slices.Chunk(uuids, 500) {
		if err := eachRow(appDB.Query(`SELECT uuid, meta FROM placeholders WHERE deleted_at IS NOT NULL AND COALESCE(replaced_by, '') != '' AND uuid IN (`+
			placeholders(len(chunk))+`)`, toArgs(chunk)...))(func(rows *sql.Rows) error {
			var p placeholder
			var meta string
			if err := rows.Scan(&p.UUID, &meta); err != nil {
				return err
			}
			if json.Unmarshal([]byte(meta), &p.Meta) == nil && strings.TrimSpace(p.Meta.Title) != "" {
				out[p.UUID] = placeholderIdentity(&p)
			}
			return nil
		}); err != nil {
			slog.Error("export: removed placeholders", "err", logsafe.Text(err))
			break
		}
	}
	return out
}

// catalogIdentity: a library book's identity, authors in the comma form
// (authorNameSQL, as the catalog keeps them).
func catalogIdentity(names *catalog, b *catalogBook) userPlaceholderMeta {
	m := userPlaceholderMeta{
		Title:       b.Title,
		ISBNs:       slices.Clone(b.ISBNs),
		SeriesIndex: b.SeriesIndex,
		PubDate:     b.PubDate,
	}
	for _, id := range b.AuthorIDs {
		if n := names.authorNames[id]; n != "" {
			m.Authors = append(m.Authors, n)
		}
	}
	if b.Series != 0 {
		m.Series = names.seriesNames[b.Series]
	} else {
		m.SeriesIndex = 0
	}
	if b.Publisher != 0 {
		m.Publisher = names.publisherNames[b.Publisher]
	}
	for _, id := range b.LangIDs {
		if code := names.langCodes[id]; code != "" {
			m.Languages = append(m.Languages, code)
		}
	}
	for _, id := range b.Identifiers {
		typ, val, _ := strings.Cut(id, ":")
		hcIdentity(&m, typ, val)
	}
	return m
}

// hcIdentity sets m's Hardcover ids from an identifier, if it's one.
func hcIdentity(m *userPlaceholderMeta, typ, val string) {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "hardcover-id":
		m.HardcoverID = strings.TrimSpace(val)
	case "hardcover-edition":
		m.HardcoverEdition = strings.TrimSpace(val)
	}
}

// placeholderIdentity: a global placeholder's identity.
func placeholderIdentity(p *placeholder) userPlaceholderMeta {
	m := userPlaceholderMeta{
		Title:     p.Meta.Title,
		Authors:   slices.Clone(p.Meta.Creators),
		Languages: slices.Clone(p.Meta.Languages),
		Publisher: p.Meta.Publisher,
		PubDate:   p.Meta.Date,
	}
	if strings.TrimSpace(p.Meta.Series) != "" {
		m.Series = p.Meta.Series
		m.SeriesIndex = p.index()
	}
	for _, id := range p.Meta.Identifiers {
		if strings.EqualFold(strings.TrimSpace(id.Scheme), "isbn") {
			if n := normalizeISBN(id.Value); n != "" && !slices.Contains(m.ISBNs, n) {
				m.ISBNs = append(m.ISBNs, n)
			}
		}
		hcIdentity(&m, id.Scheme, id.Value)
	}
	return m
}
