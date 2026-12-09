package main

// Undoing changes to shelves.
//
//   - Deleted shelves aren't gone at once: a deleted shelf, with its books,
//     series, helpers and pins, is kept in deleted_shelves for
//     shelfRestoreWindow. Its owner (a personal one) or an admin or editor
//     (a global one) restores it from /shelves, under the same id, so links
//     to it work again. After the window only a tombstone stays (snap
//     NULL), so a new shelf never takes its id.
//   - The edit log (editlog.go, kind "shelf") records changes made to a
//     global shelf (by admins, editors, helpers or its former owner),
//     making one global, and anything a helper does on someone's personal
//     shelf: what an admin may want to undo at /admin/activity, alone or
//     with everything else one account did. A reader's changes to their
//     own personal shelf aren't logged: deleting one is undone by
//     restoring it.
//   - An entry keeps the shelf's settings and helpers before and after
//     (shelfState), and of its entries (books and series) only those the
//     change touched, so adding one book to a big shelf logs one row's
//     worth. Undoing checks the shelf is still as the entry left it (those
//     settings, helpers and touched entries), then puts back what was
//     before; a shelf deleted since is a conflict, as is one changed by
//     someone else (changedSinceByOthers).

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"
)

const (
	logKindShelf = "shelf"
	// shelfRestoreWindow: how long a deleted shelf can be restored from
	// /shelves. An admin can still undo a logged deletion later, from the
	// log's copy (without its pins).
	shelfRestoreWindow = 30 * 24 * time.Hour
)

// shelfEntrySnap: one shelf_books row (a book or a whole series).
type shelfEntrySnap struct {
	Pos   *int64 `json:"pos,omitempty"`
	Added int64  `json:"added"`
}

// shelfState: a shelf as the log and deleted_shelves keep it. Entries, by
// key (a book's uuid or "series:<name>"): in a full state all of them; in a
// log entry only those the change touched, nil for "not on the shelf".
type shelfState struct {
	Name        string                     `json:"name"`
	Description string                     `json:"description"`
	Owner       int64                      `json:"owner,omitempty"` // 0: global
	FormerOwner int64                      `json:"former_owner,omitempty"`
	Shared      bool                       `json:"shared,omitempty"`
	Private     bool                       `json:"private,omitempty"`
	Members     []int64                    `json:"members"`
	Entries     map[string]*shelfEntrySnap `json:"entries,omitempty"`
}

// shelfExtra: what a deleted shelf had besides its state, for a restore.
type shelfExtra struct {
	CreatedAt   int64       `json:"created_at"`
	Position    *int64      `json:"position,omitempty"`
	FeaturedPos *int64      `json:"featured_pos,omitempty"`
	Pins        []shelfPinS `json:"pins,omitempty"`
}

type shelfPinS struct {
	User     int64  `json:"user"`
	Pinned   bool   `json:"pinned"`
	Position *int64 `json:"position,omitempty"`
}

// querier: *sql.DB or *sql.Tx.
type querier interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
}

// loadShelfState: shelf id as it is now, all of it; nil if there's none.
func loadShelfState(q querier, id int64) (*shelfState, error) {
	var s shelfState
	var owner, former sql.NullInt64
	err := q.QueryRow(`SELECT name, description, owner_id, former_owner_id, shared, private FROM shelves WHERE id = ?`, id).
		Scan(&s.Name, &s.Description, &owner, &former, &s.Shared, &s.Private)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.Owner, s.FormerOwner = owner.Int64, former.Int64
	s.Members = []int64{}
	rows, err := q.Query(`SELECT user_id FROM shelf_members WHERE shelf_id = ? ORDER BY user_id`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var m int64
		if err := rows.Scan(&m); err != nil {
			rows.Close()
			return nil, err
		}
		s.Members = append(s.Members, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.Entries = map[string]*shelfEntrySnap{}
	rows, err = q.Query(`SELECT book_uuid, position, added_at FROM shelf_books WHERE shelf_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var pos sql.NullInt64
		e := &shelfEntrySnap{}
		if err := rows.Scan(&key, &pos, &e.Added); err != nil {
			return nil, err
		}
		if pos.Valid {
			e.Pos = &pos.Int64
		}
		s.Entries[key] = e
	}
	return &s, rows.Err()
}

func sameEntry(a, b *shelfEntrySnap) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Added != b.Added || (a.Pos == nil) != (b.Pos == nil) {
		return false
	}
	return a.Pos == nil || *a.Pos == *b.Pos
}

// sameHead: the same settings and helpers (entries aside).
func sameHead(a, b *shelfState) bool {
	return a.Name == b.Name && a.Description == b.Description && a.Owner == b.Owner && a.FormerOwner == b.FormerOwner &&
		a.Shared == b.Shared && a.Private == b.Private && slices.Equal(a.Members, b.Members)
}

// diffShelfStates: what to log of a change from full state b to full state
// a (either nil: none), with only the touched entries; changed false if
// nothing changed.
func diffShelfStates(b, a *shelfState) (before, after *shelfState, changed bool) {
	if b == nil && a == nil {
		return nil, nil, false
	}
	keys := map[string]bool{}
	if b != nil {
		for k := range b.Entries {
			keys[k] = true
		}
	}
	if a != nil {
		for k := range a.Entries {
			keys[k] = true
		}
	}
	touched := []string{}
	for k := range keys {
		var be, ae *shelfEntrySnap
		if b != nil {
			be = b.Entries[k]
		}
		if a != nil {
			ae = a.Entries[k]
		}
		if !sameEntry(be, ae) {
			touched = append(touched, k)
		}
	}
	if b != nil && a != nil && len(touched) == 0 && sameHead(b, a) {
		return nil, nil, false
	}
	pick := func(s *shelfState) *shelfState {
		if s == nil {
			return nil
		}
		c := *s
		c.Entries = make(map[string]*shelfEntrySnap, len(touched))
		for _, k := range touched {
			c.Entries[k] = s.Entries[k]
		}
		return &c
	}
	return pick(b), pick(a), true
}

// shouldLogShelf: a change by u from b to a (full states) goes in the edit
// log: it touches a global shelf (before or after), or u isn't the owner.
func shouldLogShelf(u *User, b, a *shelfState) bool {
	if (b != nil && b.Owner == 0) || (a != nil && a.Owner == 0) {
		return true
	}
	owner := int64(0)
	if b != nil {
		owner = b.Owner
	} else if a != nil {
		owner = a.Owner
	}
	return u == nil || u.ID != owner
}

// logShelfChange logs a change by u from full state b to a, if it's one to
// log (shouldLogShelf) and something changed.
func logShelfChange(u *User, action string, id int64, b, a *shelfState) {
	if !shouldLogShelf(u, b, a) {
		return
	}
	before, after, changed := diffShelfStates(b, a)
	if !changed {
		return
	}
	title := ""
	if b != nil {
		title = b.Name
	} else if a != nil {
		title = a.Name
	}
	// A nil pointer in an interface isn't nil: pass an untyped nil.
	var bv, av any
	if before != nil {
		bv = before
	}
	if after != nil {
		av = after
	}
	logEdit(u, action, logKindShelf, itoa(id), title, bv, av)
}

// statusWriter remembers the status a handler answered with.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// shelfLogged wraps a handler that changes shelf {id}: if it succeeds, the
// change is logged (logShelfChange) as action.
func shelfLogged(action string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || appDB == nil {
			h(w, r)
			return
		}
		before, err := loadShelfState(appDB, id)
		if err != nil || before == nil {
			h(w, r)
			return
		}
		rec := &statusWriter{ResponseWriter: w}
		h(rec, r)
		if rec.status >= 300 {
			return
		}
		after, err := loadShelfState(appDB, id)
		if err != nil {
			log.Printf("shelf log: %v", err)
			return
		}
		logShelfChange(currentUser(r), action, id, before, after)
	}
}

// ---------------------------------------------------------------------------
// Deleting and restoring
// ---------------------------------------------------------------------------

// nextShelfIDSQL: an id no shelf, live or deleted, ever had (deleted
// shelves keep a tombstone row), so a restored shelf keeps its own.
const nextShelfIDSQL = `(SELECT COALESCE(MAX(id), 0) + 1 FROM (SELECT id FROM shelves UNION ALL SELECT id FROM deleted_shelves))`

// archiveShelf moves shelf id, all of it, to deleted_shelves; by: who
// deleted it. Its rows (books, helpers, pins) go with the shelf.
func archiveShelf(tx *sql.Tx, id int64, by string) (*shelfState, error) {
	st, err := loadShelfState(tx, id)
	if err != nil || st == nil {
		return st, err
	}
	var ex shelfExtra
	var pos, fpos sql.NullInt64
	if err := tx.QueryRow(`SELECT created_at, position, featured_pos FROM shelves WHERE id = ?`, id).Scan(&ex.CreatedAt, &pos, &fpos); err != nil {
		return nil, err
	}
	if pos.Valid {
		ex.Position = &pos.Int64
	}
	if fpos.Valid {
		ex.FeaturedPos = &fpos.Int64
	}
	rows, err := tx.Query(`SELECT user_id, pinned, position FROM shelf_pins WHERE shelf_id = ?`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p shelfPinS
		var pp sql.NullInt64
		if err := rows.Scan(&p.User, &p.Pinned, &pp); err != nil {
			rows.Close()
			return nil, err
		}
		if pp.Valid {
			p.Position = &pp.Int64
		}
		ex.Pins = append(ex.Pins, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var owner any
	if st.Owner != 0 {
		owner = st.Owner
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO deleted_shelves (id, owner_id, name, deleted_at, deleted_by, snap, extra) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, owner, st.Name, nowUnix(), by, string(mustJSONBytes(st)), string(mustJSONBytes(ex))); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM shelves WHERE id = ?`, id); err != nil {
		return nil, err
	}
	return st, nil
}

// errShelfOwnerGone: the account a shelf would go back to is gone.
var errShelfOwnerGone = errors.New("its owner's account is gone")

func userExists(q querier, id int64) bool {
	var one int
	return q.QueryRow(`SELECT 1 FROM users WHERE id = ?`, id).Scan(&one) == nil
}

// putShelfState makes shelf id as st has it (st's entries only: others are
// left alone), creating the row if it's gone (with ex's extras, if any).
// Helpers whose accounts are gone are left out; a former owner whose
// account is gone is too.
func putShelfState(tx *sql.Tx, id int64, st *shelfState, ex *shelfExtra) error {
	var owner, former any
	if st.Owner != 0 {
		if !userExists(tx, st.Owner) {
			return errShelfOwnerGone
		}
		owner = st.Owner
	}
	if st.FormerOwner != 0 && userExists(tx, st.FormerOwner) {
		former = st.FormerOwner
	}
	now := nowUnix()
	var exists int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM shelves WHERE id = ?`, id).Scan(&exists)
	if exists == 0 {
		if ex == nil {
			ex = &shelfExtra{CreatedAt: now}
		}
		var fpos any
		if ex.FeaturedPos != nil && st.Owner == 0 {
			fpos = ex.FeaturedPos
		}
		var pos any
		if ex.Position != nil {
			pos = *ex.Position
		}
		if _, err := tx.Exec(`INSERT INTO shelves (id, owner_id, name, description, created_at, updated_at, position, featured_pos) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, owner, st.Name, st.Description, ex.CreatedAt, now, pos, fpos); err != nil {
			return err
		}
		for _, p := range ex.Pins {
			var pp any
			if p.Position != nil {
				pp = *p.Position
			}
			if _, err := tx.Exec(`INSERT OR IGNORE INTO shelf_pins (user_id, shelf_id, pinned, position) SELECT ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM users WHERE id = ?)`,
				p.User, id, p.Pinned, pp, p.User); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM deleted_shelves WHERE id = ?`, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE shelves SET name = ?, description = ?, owner_id = ?, former_owner_id = ?, shared = ?, private = ?, updated_at = ? WHERE id = ?`,
		st.Name, st.Description, owner, former, st.Shared, st.Private, now, id); err != nil {
		return err
	}
	if st.Owner != 0 {
		_, _ = tx.Exec(`UPDATE shelves SET featured_pos = NULL WHERE id = ?`, id) // only global shelves are featured
	}
	if _, err := tx.Exec(`DELETE FROM shelf_members WHERE shelf_id = ?`, id); err != nil {
		return err
	}
	for _, m := range st.Members {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO shelf_members (shelf_id, user_id, created_at) SELECT ?, ?, ? WHERE EXISTS (SELECT 1 FROM users WHERE id = ?)`,
			id, m, now, m); err != nil {
			return err
		}
	}
	for _, k := range slices.Sorted(maps.Keys(st.Entries)) {
		e := st.Entries[k]
		if e == nil {
			if _, err := tx.Exec(`DELETE FROM shelf_books WHERE shelf_id = ? AND book_uuid = ?`, id, k); err != nil {
				return err
			}
			continue
		}
		var pos any
		if e.Pos != nil {
			pos = *e.Pos
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO shelf_books (shelf_id, book_uuid, added_at, position) VALUES (?, ?, ?, ?)`, id, k, e.Added, pos); err != nil {
			return err
		}
	}
	return nil
}

// archivedShelf: a deleted shelf's row, if it can still be restored.
func archivedShelf(q querier, id int64) (st *shelfState, ex *shelfExtra, owner int64, err error) {
	var snap, extra sql.NullString
	var o sql.NullInt64
	err = q.QueryRow(`SELECT owner_id, snap, extra FROM deleted_shelves WHERE id = ?`, id).Scan(&o, &snap, &extra)
	if err != nil {
		return nil, nil, 0, err
	}
	if !snap.Valid {
		return nil, nil, o.Int64, sql.ErrNoRows
	}
	st, ex = &shelfState{}, &shelfExtra{}
	if err := json.Unmarshal([]byte(snap.String), st); err != nil {
		return nil, nil, 0, err
	}
	if extra.Valid {
		_ = json.Unmarshal([]byte(extra.String), ex)
	}
	return st, ex, o.Int64, nil
}

// revertShelf undoes a "shelf" edit log entry (editlog.go revertEntry).
func revertShelf(e *editLogEntry, by *User, undo string) error {
	id, err := strconv.ParseInt(e.Target, 10, 64)
	if err != nil {
		return err
	}
	var before, after *shelfState
	if len(e.Before) > 0 {
		before = &shelfState{}
		if err := json.Unmarshal(e.Before, before); err != nil {
			return err
		}
	}
	if len(e.After) > 0 {
		after = &shelfState{}
		if err := json.Unmarshal(e.After, after); err != nil {
			return err
		}
	}
	tx, err := appDB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cur, err := loadShelfState(tx, id)
	if err != nil {
		return err
	}
	// Still as the entry left it?
	switch {
	case after == nil && cur != nil:
		return errors.New("the shelf is back already")
	case after != nil && cur == nil:
		return errors.New("the shelf has been deleted since")
	case after != nil:
		if !sameHead(cur, after) {
			return errRevertConflict
		}
		for k, want := range after.Entries {
			if !sameEntry(cur.Entries[k], want) {
				return errRevertConflict
			}
		}
	}
	if before == nil {
		// It was created: delete it (restorable, as any deletion).
		if _, err := archiveShelf(tx, id, by.Username); err != nil {
			return err
		}
	} else {
		var ex *shelfExtra
		if cur == nil {
			// Deleted: back from deleted_shelves, as it was, if it's
			// still there; then as the entry had it before.
			if st, x, _, err := archivedShelf(tx, id); err == nil {
				if err := putShelfState(tx, id, st, x); err != nil {
					return err
				}
			} else {
				ex = &shelfExtra{CreatedAt: e.At}
			}
		}
		if err := putShelfState(tx, id, before, ex); err != nil {
			return err
		}
	}
	now, err := loadShelfState(tx, id)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	refreshFeatured()
	// The undo is logged like any change, so it too can be undone.
	b, a, changed := diffShelfStates(cur, now)
	if changed {
		var bv, av any
		if b != nil {
			bv = b
		}
		if a != nil {
			av = a
		}
		logEdit(by, undo, logKindShelf, e.Target, e.Title, bv, av)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Restoring from /shelves
// ---------------------------------------------------------------------------

// deletedShelf: a deleted shelf u may restore, as /shelves lists it.
type deletedShelf struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Global    bool   `json:"global"`
	DeletedBy string `json:"deleted_by"`
	DeletedAt int64  `json:"deleted_at"`
	Count     int    `json:"count"`
}

// When: the day it was deleted, for the template.
func (d deletedShelf) When() string { return formatDay(d.DeletedAt) }

// Until: the last day it can be restored, for the template.
func (d deletedShelf) Until() string {
	return formatDay(time.Unix(d.DeletedAt, 0).Add(shelfRestoreWindow).Unix())
}

// deletedShelvesFor: the deleted shelves u may restore, newest first: their
// own, and (admins and editors) global ones.
func deletedShelvesFor(u *User) ([]deletedShelf, error) {
	if u == nil {
		return nil, nil
	}
	rows, err := appDB.Query(`SELECT id, name, owner_id IS NULL, deleted_by, deleted_at, snap FROM deleted_shelves
		WHERE snap IS NOT NULL AND deleted_at > ? AND (owner_id = ? OR (owner_id IS NULL AND ?))
		ORDER BY deleted_at DESC, id DESC`, time.Now().Add(-shelfRestoreWindow).Unix(), u.ID, isEditor(u))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []deletedShelf{}
	for rows.Next() {
		var d deletedShelf
		var snap string
		if err := rows.Scan(&d.ID, &d.Name, &d.Global, &d.DeletedBy, &d.DeletedAt, &snap); err != nil {
			return nil, err
		}
		var st shelfState
		if json.Unmarshal([]byte(snap), &st) == nil {
			d.Count = len(st.Entries)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// POST /api/shelves/deleted/{id}/restore: its owner restores a deleted
// personal shelf; an admin or editor a global one. Same id, so links to it
// work again; its books, helpers and pins come back.
func shelfRestoreHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	u := currentUser(r)
	tx, err := appDB.Begin()
	if err != nil {
		http.Error(w, "could not restore", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	var deletedAt int64
	_ = tx.QueryRow(`SELECT deleted_at FROM deleted_shelves WHERE id = ?`, id).Scan(&deletedAt)
	st, ex, owner, err := archivedShelf(tx, id)
	allowed := err == nil && ((owner != 0 && owner == u.ID) || (owner == 0 && isEditor(u)))
	if !allowed || time.Since(time.Unix(deletedAt, 0)) > shelfRestoreWindow {
		http.Error(w, "no such deleted shelf", http.StatusNotFound)
		return
	}
	if owner != 0 {
		var n int
		_ = tx.QueryRow(`SELECT COUNT(*) FROM shelves WHERE owner_id = ?`, owner).Scan(&n)
		if n >= maxShelvesPerUser {
			http.Error(w, "too many shelves: delete one first", http.StatusConflict)
			return
		}
	}
	if err := putShelfState(tx, id, st, ex); err != nil {
		http.Error(w, "could not restore", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "could not restore", http.StatusInternalServerError)
		return
	}
	now, _ := loadShelfState(appDB, id)
	logShelfChange(u, "restore shelf", id, nil, now)
	refreshFeatured()
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "href": "/shelf/" + itoa(id)})
}

// purgeDeletedShelves: deleted shelves past shelfRestoreWindow, and those
// of accounts that are gone, keep only their tombstone (their id).
func purgeDeletedShelves(now time.Time) {
	if appDB == nil {
		return
	}
	if _, err := appDB.Exec(`UPDATE deleted_shelves SET snap = NULL, extra = NULL
		WHERE snap IS NOT NULL AND (deleted_at < ? OR (owner_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM users WHERE id = owner_id)))`,
		now.Add(-shelfRestoreWindow).Unix()); err != nil {
		log.Printf("deleted shelves: %v", err)
	}
}
