package main

// Bookshelves: named lists of books.
//   - Personal shelves (owner_id = user): visible to and editable by their
//     owner only.
//   - Global shelves (owner_id NULL): visible to everyone who can browse,
//     created and edited by admins and editors (e.g. to showcase a
//     collection). Featuring one on Discover is for admins.
//   - Readers' shelves (listReaderShelves): admins and editors see other
//     users' personal shelves, read-only, so they can pick ones to make
//     global; editors not those marked private (shelves.private), admins
//     all of them (they can read the database anyway).
//   - Promoting: an admin or editor can make their own personal shelf
//     global, and an admin anyone's that isn't private
//     (shelfPromoteHandler). It keeps its id, books and order; its former
//     owner (former_owner_id) keeps editing it, and its members keep
//     helping; both are told (shelf_promoted). Admins and editors can
//     remove either, and add helpers to any global shelf (shelf_members.go).
//   - Shared shelves: a personal shelf its owner shared (shelves.shared).
//     Visible, read-only, to everyone who can browse, as long as the
//     owner's account is in use; still edited by its owner only.
//   - Members (shelf_members.go): users the owner of a shared shelf invited,
//     who accepted. They see the shelf (shared or not) and add, remove and
//     arrange its books; its name, sharing, members and deletion stay the
//     owner's.
// Stored in the app database; the library itself is never modified.

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

const (
	maxShelfName      = 100
	maxShelfDesc      = 1000
	maxShelvesPerUser = 200
	maxBooksPerShelf  = 10000
	maxBulkShelfAdd   = 500 // books per POST /api/shelves/{id}/books (and …/books/remove)
)

type Shelf struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Global      bool   `json:"global"`
	Count       int    `json:"count"` // entries: books and whole series
	// Series: how many of the entries are whole series (shelf_series.go).
	Series int `json:"series"`
	// CanEdit: may change the shelf itself (name, sharing, delete): its
	// owner, or for a global one admins, editors and its former owner. CanAdd: may change its books
	// (CanEdit, or a member).
	CanEdit bool `json:"can_edit"`
	CanAdd  bool `json:"can_add"`
	// Member: the current user helps with someone else's shelf.
	Member bool `json:"member,omitempty"`
	// Featured: a global shelf an admin put on everyone's Discover page.
	Featured bool `json:"featured"`
	// Pinned: on the current user's Discover page (featured ones are,
	// until the user unpins them). shelf_pins.go.
	Pinned bool `json:"pinned"`
	// Shared: a personal shelf its owner shared with everyone.
	Shared bool `json:"shared"`
	// Private: a personal shelf kept from editors, that no one else may
	// make global. Never shared.
	Private bool `json:"private"`
	// StaffView: someone else's personal shelf, shown to an admin or
	// editor only because they are one (canSee): read-only, no pinning.
	StaffView bool `json:"staff_view,omitempty"`
	// Owner: the owner's username, on a shelf shared by someone else.
	Owner string `json:"owner,omitempty"`
	// Covers: the first few entries, for the shelf's card (/shelves).
	Covers []Book `json:"covers,omitempty"`
	// Dynamic: its books are what Query, a Calibre search, matches
	// (shelf_dynamic.go); QueryError: why that can't be worked out.
	Dynamic    bool   `json:"dynamic,omitempty"`
	Query      string `json:"query,omitempty"`
	QueryError string `json:"query_error,omitempty"`
	// CalibreName: the Calibre virtual library a global one came from
	// (calibre_vls.go).
	CalibreName  string `json:"calibre_name,omitempty"`
	calibreQuery sql.NullString
	ownerID      sql.NullInt64
	// formerOwner: a promoted global shelf's former owner, who may edit it.
	formerOwner sql.NullInt64
	// public: shared, by an account that's in use (sharedVisibleSQL).
	public bool
}

// sharedVisibleSQL: shelf s (alias s) is shared, and its owner's account
// is in use (not disabled or deleted), so others can see it.
const sharedVisibleSQL = `(s.shared = 1 AND EXISTS (SELECT 1 FROM users o
	WHERE o.id = s.owner_id AND o.disabled = 0 AND o.deleted_at IS NULL))`

// memberOfSQL: user ?1 helps with shelf s (alias s; shelf_members.go).
const memberOfSQL = `EXISTS (SELECT 1 FROM shelf_members m WHERE m.shelf_id = s.id AND m.user_id = ?1)`

// shelfCovers: entries per shelf card on /shelves and Discover.
const shelfCovers = 4

// shelfMark: a shelf and whether a given book is on it (for the book popup).
type shelfMark struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Global  bool   `json:"global"`
	Has     bool   `json:"has"`
	CanEdit bool   `json:"can_edit"`
	// Owner: a shelf the user helps with, its owner's name.
	Owner string `json:"owner,omitempty"`
}

var errShelfNotFound = errors.New("no such shelf")

// BookCount: the entries that are single books (for "N books · M series").
func (s Shelf) BookCount() int { return s.Count - s.Series }

// ThumbURL: the entry's grid thumbnail (a series: its first book's), as
// web/utils.ts coverUrl makes it on most screens (always the 1x: the shelf
// cards' covers are small). For the shelf cards on /shelves.
func (b Book) ThumbURL() string {
	cover := b.UUID
	if b.SeriesCard != nil {
		cover = b.SeriesCard.Cover
	}
	return "/cover-thumb/" + url.PathEscape(cover) + "?t=" + url.QueryEscape(b.LastModified)
}

func getShelf(id int64) (*Shelf, error) {
	var s Shelf
	err := appDB.QueryRow(`SELECT s.id, s.name, s.description, s.owner_id, s.former_owner_id, s.featured_pos IS NOT NULL,
			s.shared, s.private, `+sharedVisibleSQL+`, COALESCE((SELECT username FROM users WHERE id = s.owner_id), '')
		FROM shelves s WHERE s.id = ?`, id).Scan(&s.ID, &s.Name, &s.Description, &s.ownerID, &s.formerOwner, &s.Featured,
		&s.Shared, &s.Private, &s.public, &s.Owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errShelfNotFound
	}
	if err != nil {
		return nil, err
	}
	s.Global = !s.ownerID.Valid
	one := []Shelf{s}
	if err := countShelves(one); err != nil {
		return nil, err
	}
	return &one[0], nil
}

// liveShelfEntries returns each shelf's entries as its page shows them, in
// its order: books in the library (or saved placeholders) and whole series
// that have books. A shelf keeps its rows for books that left the library
// (recycled, merged into another, deleted in Calibre), so they're back if
// the book is (recycle_userdata.go), but they aren't shown or counted.
func liveShelfEntries(ids []int64) (map[int64][]Book, error) {
	return liveShelfEntriesFor(nil, ids, false)
}

// liveShelfEntriesFor is liveShelfEntries for viewer (nil: nobody in
// particular), whose own books not in the library (user_placeholders.go)
// are shown to them; noPlaceholders leaves out the global placeholders, for
// a viewer who'd rather not see them (prefs.go).
func liveShelfEntriesFor(viewer *User, ids []int64, noPlaceholders bool) (map[int64][]Book, error) {
	out, _, err := liveShelfEntriesDyn(viewer, ids, noPlaceholders)
	return out, err
}

// liveShelfEntriesDyn is liveShelfEntriesFor, and which of the shelves are
// dynamic: their books are what their searches match (shelf_dynamic.go).
func liveShelfEntriesDyn(viewer *User, ids []int64, noPlaceholders bool) (map[int64][]Book, map[int64]*dynShelf, error) {
	out := make(map[int64][]Book, len(ids))
	if len(ids) == 0 {
		return out, nil, nil
	}
	dyn, err := loadDynamicShelves(ids)
	if err != nil {
		return nil, nil, err
	}
	for id, d := range dyn {
		out[id] = dynamicEntries(d)
	}
	entries, err := listShelfEntries(viewer, ids, noPlaceholders)
	if err != nil {
		return nil, nil, err
	}
	for id, es := range entries {
		if dyn[id] == nil {
			out[id] = es
		}
	}
	return out, dyn, nil
}

// listShelfEntries: the books kept on each (ordinary) shelf.
func listShelfEntries(viewer *User, ids []int64, noPlaceholders bool) (map[int64][]Book, error) {
	out := make(map[int64][]Book, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := appDB.Query(`SELECT shelf_id, book_uuid FROM shelf_books
		WHERE shelf_id IN (`+placeholders(len(ids))+`) ORDER BY shelf_id, `+strings.TrimPrefix(shelfOrder, "ORDER BY "), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var shelfOf []int64
	var keys, unique []string
	seen := map[string]bool{}
	for rows.Next() {
		var id int64
		var uuid string
		if err := rows.Scan(&id, &uuid); err != nil {
			return nil, err
		}
		shelfOf, keys = append(shelfOf, id), append(keys, uuid)
		if !seen[uuid] {
			seen[uuid] = true
			unique = append(unique, uuid)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The viewer's own books not in the library are shown to them (and
	// hidden on their own word: hide_user_placeholders).
	books, err := booksByUUIDsFor(viewer, unique)
	if err != nil {
		return nil, err
	}
	hideMine := hidesUserPlaceholders(viewer)
	live := make(map[string]Book, len(books))
	for _, b := range books {
		live[b.UUID] = b
	}
	hidden := func(b Book) bool {
		if b.Placeholder == nil {
			return false
		}
		if b.Placeholder.Mine {
			return hideMine
		}
		return noPlaceholders
	}
	for i, k := range keys {
		if b, ok := live[k]; ok && !hidden(b) {
			out[shelfOf[i]] = append(out[shelfOf[i]], b)
		}
	}
	return out, nil
}

// countShelves sets Count and Series on each shelf from its live entries.
func countShelves(shelves []Shelf) error { return countShelvesFor(nil, shelves, false) }

// countShelvesFor is countShelves for viewer (liveShelfEntriesFor);
// noPlaceholders: for a viewer who'd rather not see books not in the
// library yet (prefs.go).
func countShelvesFor(viewer *User, shelves []Shelf, noPlaceholders bool) error {
	ids := make([]int64, len(shelves))
	for i, s := range shelves {
		ids[i] = s.ID
	}
	entries, dyn, err := liveShelfEntriesDyn(viewer, ids, noPlaceholders)
	if err != nil {
		return err
	}
	for i := range shelves {
		if d := dyn[shelves[i].ID]; d != nil {
			s := &shelves[i]
			s.Dynamic, s.Query, s.QueryError = true, d.query, d.err
			s.CalibreName, s.calibreQuery = d.calibreName, d.calibreQuery
			s.CanAdd = false // its search picks its books
		}
		es := entries[shelves[i].ID]
		shelves[i].Count, shelves[i].Series = len(es), 0
		for _, b := range es {
			if b.SeriesCard != nil {
				shelves[i].Series++
			}
		}
		shelves[i].Covers = append([]Book{}, es[:min(len(es), shelfCovers)]...)
	}
	return nil
}

// canView: global shelves are public (to whoever can browse), and so are
// shared ones whose owner's account is in use; personal ones only to their
// owner.
func (s *Shelf) canView(u *User) bool {
	return s.Global || s.public || s.isOwner(u) || s.isMember(u)
}

// staffCanSee: u sees this personal shelf only for being an admin (any) or
// an editor (one that isn't private): its page, read-only, and promoting.
// Not pinning, OPDS or its members: those go by canView.
func (s *Shelf) staffCanSee(u *User) bool {
	if u == nil || s.Global || s.isOwner(u) {
		return false
	}
	return u.IsAdmin || (u.IsEditor && !s.Private)
}

// canSee: canView, or staffCanSee.
func (s *Shelf) canSee(u *User) bool {
	return s.canView(u) || s.staffCanSee(u)
}

// canAddBooks: may add, remove and arrange the shelf's books: whoever may
// edit it, and its members.
func (s *Shelf) canAddBooks(u *User) bool {
	return s.canEdit(u) || s.isMember(u)
}

// isMember: u helps with this shelf: invited, and accepted, or (a global
// one) kept on when it was made global, or added by an admin.
func (s *Shelf) isMember(u *User) bool {
	if u == nil {
		return false
	}
	var one int
	return appDB.QueryRow(`SELECT 1 FROM shelf_members WHERE shelf_id = ? AND user_id = ?`, s.ID, u.ID).Scan(&one) == nil
}

// isOwner: u owns this personal shelf.
func (s *Shelf) isOwner(u *User) bool {
	return u != nil && !s.Global && s.ownerID.Int64 == u.ID
}

// canEdit: owner for personal shelves; for global ones admins, editors and
// the former owner of a promoted one.
func (s *Shelf) canEdit(u *User) bool {
	if u == nil {
		return false
	}
	if s.Global {
		return globalShelfEditor(u, s.formerOwner)
	}
	return s.ownerID.Int64 == u.ID
}

// globalShelfEditor: u may edit a global shelf whose former owner (if it
// was promoted from a personal one) is former.
func globalShelfEditor(u *User, former sql.NullInt64) bool {
	return isEditor(u) || (former.Valid && former.Int64 == u.ID)
}

// canPromote: u may make this personal shelf global: an admin or editor
// their own (private or not), an admin anyone's that isn't private.
func (s *Shelf) canPromote(u *User) bool {
	if u == nil || s.Global {
		return false
	}
	if s.isOwner(u) {
		return isEditor(u)
	}
	return u.IsAdmin && !s.Private
}

// listShelves returns the user's own shelves, in their order (then by
// name), and all global shelves: featured ones in the featured order, then
// the rest by name.
func listShelves(u *User) (mine, global []Shelf, err error) {
	var uid int64 // 0 matches no pins and no owner
	if u != nil {
		uid = u.ID
	}
	rows, err := appDB.Query(`SELECT s.id, s.name, s.description, s.owner_id, s.former_owner_id, s.featured_pos IS NOT NULL,
			COALESCE(p.pinned, s.featured_pos IS NOT NULL), s.shared, s.private, `+memberOfSQL+`
		FROM shelves s LEFT JOIN shelf_pins p ON p.shelf_id = s.id AND p.user_id = ?1
		WHERE s.owner_id IS NULL OR s.owner_id = ?1
		ORDER BY s.position IS NULL, s.position, s.featured_pos IS NULL, s.featured_pos, s.name COLLATE NOCASE`, uid)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	mine, global = []Shelf{}, []Shelf{}
	for rows.Next() {
		var s Shelf
		if err := rows.Scan(&s.ID, &s.Name, &s.Description, &s.ownerID, &s.formerOwner, &s.Featured, &s.Pinned, &s.Shared, &s.Private, &s.Member); err != nil {
			return nil, nil, err
		}
		s.Pinned = s.Pinned && u != nil
		s.Global = !s.ownerID.Valid
		s.CanEdit = s.canEdit(u)
		s.CanAdd = s.CanEdit || s.Member
		s.Member = s.Member && !s.CanEdit // the card's Leave: helpers only
		if s.Global {
			global = append(global, s)
		} else {
			mine = append(mine, s)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	hide := hidesPlaceholders(u)
	if err := countShelvesFor(u, mine, hide); err != nil {
		return nil, nil, err
	}
	return mine, global, countShelvesFor(u, global, hide)
}

// listMemberShelves: the shelves u helps with (shelf_members.go), by name,
// with their owners' names.
func listMemberShelves(u *User) ([]Shelf, error) {
	out := []Shelf{}
	if u == nil {
		return out, nil
	}
	rows, err := appDB.Query(`SELECT s.id, s.name, s.description, s.owner_id, s.shared, COALESCE(p.pinned, 0),
			COALESCE((SELECT username FROM users WHERE id = s.owner_id), '')
		FROM shelves s JOIN shelf_members m ON m.shelf_id = s.id AND m.user_id = ?1
		LEFT JOIN shelf_pins p ON p.shelf_id = s.id AND p.user_id = ?1
		WHERE s.owner_id IS NOT NULL AND s.owner_id != ?1
		ORDER BY s.name COLLATE NOCASE, s.id`, u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		s := Shelf{Member: true, CanAdd: true}
		if err := rows.Scan(&s.ID, &s.Name, &s.Description, &s.ownerID, &s.Shared, &s.Pinned, &s.Owner); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, countShelvesFor(u, out, hidesPlaceholders(u))
}

// listSharedShelves: the shelves other users shared (whose accounts are in
// use), by name, with their owners' names. Signed out: all of them.
func listSharedShelves(u *User) ([]Shelf, error) {
	var uid int64
	if u != nil {
		uid = u.ID
	}
	rows, err := appDB.Query(`SELECT s.id, s.name, s.description, s.owner_id, COALESCE(p.pinned, 0),
			(SELECT username FROM users WHERE id = s.owner_id)
		FROM shelves s LEFT JOIN shelf_pins p ON p.shelf_id = s.id AND p.user_id = ?1
		WHERE s.owner_id IS NOT NULL AND s.owner_id != ?1 AND `+sharedVisibleSQL+`
		  AND NOT EXISTS (SELECT 1 FROM shelf_members m WHERE m.shelf_id = s.id AND m.user_id = ?1)
		ORDER BY s.name COLLATE NOCASE, s.id`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Shelf{}
	for rows.Next() {
		s := Shelf{Shared: true, public: true}
		if err := rows.Scan(&s.ID, &s.Name, &s.Description, &s.ownerID, &s.Pinned, &s.Owner); err != nil {
			return nil, err
		}
		s.Pinned = s.Pinned && u != nil
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, countShelvesFor(u, out, hidesPlaceholders(u))
}

// listReaderShelves: for an admin or editor, other users' personal shelves
// they see only for being one (staffCanSee: editors not private ones), by
// owner then name, so they can pick ones to make global. Not the shared
// ones or those they help with, which have their own lists. Nil for
// anyone else.
func listReaderShelves(u *User) ([]Shelf, error) {
	if !isEditor(u) {
		return nil, nil
	}
	rows, err := appDB.Query(`SELECT s.id, s.name, s.description, s.owner_id, s.private, o.username
		FROM shelves s JOIN users o ON o.id = s.owner_id
		WHERE s.owner_id != ?1 AND o.deleted_at IS NULL
		  AND NOT `+sharedVisibleSQL+` AND NOT `+memberOfSQL+`
		  AND (?2 OR s.private = 0)
		ORDER BY o.username COLLATE NOCASE, s.name COLLATE NOCASE`, u.ID, u.IsAdmin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Shelf{}
	for rows.Next() {
		s := Shelf{StaffView: true}
		if err := rows.Scan(&s.ID, &s.Name, &s.Description, &s.ownerID, &s.Private, &s.Owner); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, countShelvesFor(u, out, hidesPlaceholders(u))
}

// shelfMarks lists the shelves a user can add this book to (their own, the
// ones they help with, global ones they may edit), and whether it's on each.
func shelfMarks(u *User, uuid string) []shelfMark {
	out := []shelfMark{}
	rows, err := appDB.Query(`SELECT s.id, s.name, s.owner_id, s.former_owner_id,
			EXISTS(SELECT 1 FROM shelf_books b WHERE b.shelf_id = s.id AND b.book_uuid = ?1),
			m.user_id IS NOT NULL, COALESCE((SELECT username FROM users WHERE id = s.owner_id), '')
		FROM shelves s LEFT JOIN shelf_members m ON m.shelf_id = s.id AND m.user_id = ?2
		WHERE (s.owner_id = ?2 OR s.owner_id IS NULL OR m.user_id IS NOT NULL) AND s.query IS NULL
		ORDER BY s.owner_id IS NULL, m.user_id IS NOT NULL, s.name COLLATE NOCASE`, uuid, u.ID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var m shelfMark
		var owner, former sql.NullInt64
		var member bool
		var ownerName string
		if rows.Scan(&m.ID, &m.Name, &owner, &former, &m.Has, &member, &ownerName) != nil {
			continue
		}
		m.Global = !owner.Valid
		m.CanEdit = !m.Global || globalShelfEditor(u, former) || member
		if member && owner.Int64 != u.ID {
			m.Owner = ownerName
		}
		// Regular users only see global shelves this book is on (read-only).
		if m.Global && !m.CanEdit && !m.Has {
			continue
		}
		out = append(out, m)
	}
	return out
}

func cleanShelfFields(name, desc string) (string, string, error) {
	name, desc = strings.TrimSpace(name), strings.TrimSpace(desc)
	if name == "" || utf8.RuneCountInString(name) > maxShelfName {
		return "", "", errors.New("shelf name must be 1–100 characters")
	}
	if utf8.RuneCountInString(desc) > maxShelfDesc {
		return "", "", errors.New("description must be at most 1000 characters")
	}
	return name, desc, nil
}

// ---------------------------------------------------------------------------
// HTTP: JSON API
// ---------------------------------------------------------------------------

func shelvesListHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	mine, global, err := listShelves(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	shared, err := listSharedShelves(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	member, err := listMemberShelves(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mine": mine, "global": global, "shared": shared, "member": member})
}

func shelfCreateHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var req struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Global      bool            `json:"global"`
		Private     bool            `json:"private"` // not for admins' and editors' eyes either
		Query       json.RawMessage `json:"query"`   // a dynamic shelf's search
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	name, desc, err := cleanShelfFields(req.Name, req.Description)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.Private && req.Global {
		http.Error(w, "a global shelf can't be private", http.StatusBadRequest)
		return
	}
	var owner any = u.ID
	if req.Global {
		if !isEditor(u) {
			http.Error(w, "only admins and editors can create global shelves", http.StatusForbidden)
			return
		}
		owner = nil
	} else {
		var n int
		_ = appDB.QueryRow(`SELECT COUNT(*) FROM shelves WHERE owner_id = ?`, u.ID).Scan(&n)
		if n >= maxShelvesPerUser {
			http.Error(w, "too many shelves", http.StatusConflict)
			return
		}
	}
	var query any // NULL: an ordinary shelf
	if q, err := decodeShelfQuery(req.Query); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	} else if q != nil {
		ownerID := sql.NullInt64{}
		if !req.Global {
			ownerID = sql.NullInt64{Int64: u.ID, Valid: true}
		}
		clean, err := cleanShelfQuery(*q, ownerID, name)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		query = clean
	}
	now := nowUnix()
	res, err := appDB.Exec(`INSERT INTO shelves (owner_id, name, description, query, private, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		owner, name, desc, query, req.Private, now, now)
	if err != nil {
		http.Error(w, "could not create shelf", http.StatusInternalServerError)
		return
	}
	id, _ := res.LastInsertId()
	s, _ := getShelf(id)
	s.CanEdit = true
	writeJSON(w, http.StatusCreated, s)
}

// shelfForEdit loads a shelf the current user may edit (404 if they can't
// even see it, so private shelves don't leak their existence).
func shelfForEdit(w http.ResponseWriter, r *http.Request) (*Shelf, bool) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return nil, false
	}
	u := currentUser(r)
	s, err := getShelf(id)
	if err != nil || !s.canView(u) {
		http.Error(w, "no such shelf", http.StatusNotFound)
		return nil, false
	}
	if !s.canEdit(u) {
		http.Error(w, "you can't change this shelf", http.StatusForbidden)
		return nil, false
	}
	return s, true
}

// shelfForBooks loads a shelf whose books the current user may change: its
// editors and its members (404 if they can't see it, 403 if they can only
// look).
func shelfForBooks(w http.ResponseWriter, r *http.Request) (*Shelf, bool) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return nil, false
	}
	u := currentUser(r)
	s, err := getShelf(id)
	if err != nil || !s.canView(u) {
		http.Error(w, "no such shelf", http.StatusNotFound)
		return nil, false
	}
	if !s.canAddBooks(u) {
		http.Error(w, "you can't change this shelf", http.StatusForbidden)
		return nil, false
	}
	if s.Dynamic {
		http.Error(w, "a dynamic shelf's books are the ones its search finds: change the search instead", http.StatusConflict)
		return nil, false
	}
	return s, true
}

func shelfUpdateHandler(w http.ResponseWriter, r *http.Request) {
	s, ok := shelfForEdit(w, r)
	if !ok {
		return
	}
	var req struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		Featured    *bool   `json:"featured"`
		Shared      *bool   `json:"shared"`
		Private     *bool   `json:"private"`
		// Query: a dynamic shelf's new search. An ordinary shelf can't
		// take one, nor a dynamic one lose it: books would be lost.
		Query json.RawMessage `json:"query"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	// Sharing is for personal shelves: a global one is everyone's already.
	if req.Shared != nil && s.Global {
		http.Error(w, "global shelves are already shared", http.StatusBadRequest)
		return
	}
	if req.Private != nil && s.Global {
		http.Error(w, "global shelves can't be private", http.StatusBadRequest)
		return
	}
	// Featuring is for global shelves, by admins: a personal shelf is its
	// owner's alone.
	if req.Featured != nil && !s.Global {
		http.Error(w, "only global shelves can be featured", http.StatusBadRequest)
		return
	}
	if req.Featured != nil && !currentUser(r).IsAdmin {
		http.Error(w, "only admins can feature shelves", http.StatusForbidden)
		return
	}
	name, desc := s.Name, s.Description
	if req.Name != nil {
		name = *req.Name
	}
	if req.Description != nil {
		desc = *req.Description
	}
	name, desc, err := cleanShelfFields(name, desc)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	shared, private := s.Shared, s.Private
	if req.Shared != nil {
		shared = *req.Shared
	}
	if req.Private != nil {
		private = *req.Private
	}
	if shared && private {
		http.Error(w, "a private shelf can't be shared", http.StatusBadRequest)
		return
	}
	query := sql.NullString{String: s.Query, Valid: s.Dynamic}
	if q, err := decodeShelfQuery(req.Query); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	} else if q != nil {
		if !s.Dynamic {
			http.Error(w, "only a dynamic shelf has a search", http.StatusBadRequest)
			return
		}
		if *q != s.Query {
			clean, err := cleanShelfQuery(*q, s.ownerID, name)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			query.String = clean
		}
	}
	if _, err := appDB.Exec(`UPDATE shelves SET name = ?, description = ?, shared = ?, private = ?, query = ?, updated_at = ? WHERE id = ?`,
		name, desc, shared, private, query, nowUnix(), s.ID); err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	if req.Featured != nil {
		if err := setFeatured(s.ID, *req.Featured); err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
	}
	if s.Shared && !shared {
		// Invites are to a shared shelf: those not yet answered go (members stay).
		revokeShelfInvites(s, currentUser(r), "shelf no longer shared")
	}
	shelfChanged(s)
	s, _ = getShelf(s.ID)
	s.CanEdit, s.CanAdd = true, true
	writeJSON(w, http.StatusOK, s)
}

func shelfDeleteHandler(w http.ResponseWriter, r *http.Request) {
	s, ok := shelfForEdit(w, r)
	if !ok {
		return
	}
	revokeShelfInvites(s, currentUser(r), "shelf deleted")
	if _, err := appDB.Exec(`DELETE FROM shelves WHERE id = ?`, s.ID); err != nil {
		http.Error(w, "could not delete", http.StatusInternalServerError)
		return
	}
	shelfChanged(s)
	w.WriteHeader(http.StatusNoContent)
}

// shelfPromoteHandler: POST /api/shelves/{id}/promote makes a personal
// shelf global (canPromote). It keeps its id (so links to it still work),
// books, series and order; its owner becomes its former owner, who keeps
// editing it, and its members keep helping. Both are told, unless one of
// them made it global. Sharing goes (a global shelf is everyone's), and
// invites not yet answered are withdrawn (invites are to a shared shelf).
func shelfPromoteHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	u := currentUser(r)
	s, err := getShelf(id)
	if err != nil || !s.canSee(u) {
		http.Error(w, "no such shelf", http.StatusNotFound)
		return
	}
	if s.Global {
		http.Error(w, "this shelf is already global", http.StatusConflict)
		return
	}
	if !s.canPromote(u) {
		msg := "you can't make this shelf global"
		if s.Private && !s.isOwner(u) {
			msg = "its owner keeps this shelf private: it can't be made global"
		}
		http.Error(w, msg, http.StatusForbidden)
		return
	}
	revokeShelfInvites(s, u, "shelf made global")
	tx, err := appDB.Begin()
	if err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	// shelves.position is where it sat in the owner's list of their own
	// shelves; a global one has none (featured_pos is the featured order).
	// The order of its books (shelf_books.position) is kept.
	// private = 0 in the WHERE too: an owner may have made it private since.
	res, err := tx.Exec(`UPDATE shelves SET former_owner_id = owner_id, owner_id = NULL, shared = 0, private = 0,
			position = NULL, updated_at = ?2
		WHERE id = ?1 AND owner_id IS NOT NULL AND (private = 0 OR owner_id = ?3)`, s.ID, nowUnix(), u.ID)
	if err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Error(w, "this shelf is already global, or was made private", http.StatusConflict)
		return
	}
	if err := notifyShelfPeople(tx, s.ID, notificationEvent{Kind: notifyShelfPromoted, Title: u.Username, Subject: s.Name, ShelfID: s.ID}, u.ID); err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "user made shelf (owned by ) global", "user", logsafe.Text(u.Username), "shelf", s.ID, "owner", logsafe.Text(s.Owner))
	s, err = getShelf(s.ID)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	s.CanEdit, s.CanAdd = s.canEdit(u), s.canEdit(u)
	writeJSON(w, http.StatusOK, s)
}

func shelfAddBookHandler(w http.ResponseWriter, r *http.Request) {
	s, ok := shelfForBooks(w, r)
	if !ok {
		return
	}
	// A book of the user's this library doesn't have (user_placeholders.go)
	// goes only on their own shelves: nobody else would see it.
	uuid := r.PathValue("uuid")
	if u := currentUser(r); !s.Global && s.ownerID.Int64 == u.ID && isUserPlaceholderOf(u, uuid) {
		ok = true
	} else if uuid, ok = requireBook(w, r); !ok {
		return
	}
	if s.Count >= maxBooksPerShelf {
		http.Error(w, "this shelf is full", http.StatusConflict)
		return
	}
	if _, err := appDB.Exec(`INSERT OR IGNORE INTO shelf_books (shelf_id, book_uuid, added_at) VALUES (?, ?, ?)`, s.ID, uuid, nowUnix()); err != nil {
		http.Error(w, "could not add", http.StatusInternalServerError)
		return
	}
	_, _ = appDB.Exec(`UPDATE shelves SET updated_at = ? WHERE id = ?`, nowUnix(), s.ID)
	shelfChanged(s)
	w.WriteHeader(http.StatusNoContent)
}

// shelfAddBooksHandler: POST /api/shelves/{id}/books {"uuids": [...]}, the
// books chosen in a grid (web/select-books.ts). Books already on the shelf,
// and uuids that aren't books in the library, are skipped. Answers
// {"added": n}.
func shelfAddBooksHandler(w http.ResponseWriter, r *http.Request) {
	s, ok := shelfForBooks(w, r)
	if !ok {
		return
	}
	var req struct {
		UUIDs []string `json:"uuids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if len(req.UUIDs) == 0 || len(req.UUIDs) > maxBulkShelfAdd {
		http.Error(w, "choose 1–500 books", http.StatusBadRequest)
		return
	}
	seen := map[string]bool{}
	var uuids []string
	for _, u := range req.UUIDs {
		if u == "" || seen[u] || !bookExists(u) {
			continue
		}
		seen[u] = true
		uuids = append(uuids, u)
	}
	tx, err := appDB.Begin()
	if err != nil {
		http.Error(w, "could not add", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	var have int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM shelf_books WHERE shelf_id = ?`, s.ID).Scan(&have); err != nil {
		http.Error(w, "could not add", http.StatusInternalServerError)
		return
	}
	now, added := nowUnix(), 0
	for _, u := range uuids {
		if have >= maxBooksPerShelf {
			http.Error(w, "this shelf is full", http.StatusConflict)
			return
		}
		res, err := tx.Exec(`INSERT OR IGNORE INTO shelf_books (shelf_id, book_uuid, added_at) VALUES (?, ?, ?)`, s.ID, u, now)
		if err != nil {
			http.Error(w, "could not add", http.StatusInternalServerError)
			return
		}
		if n, _ := res.RowsAffected(); n > 0 {
			added++
			have++
		}
	}
	if _, err := tx.Exec(`UPDATE shelves SET updated_at = ? WHERE id = ?`, now, s.ID); err != nil {
		http.Error(w, "could not add", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "could not add", http.StatusInternalServerError)
		return
	}
	shelfChanged(s)
	writeJSON(w, http.StatusOK, map[string]int{"added": added})
}

// shelfRemoveBooksHandler: POST /api/shelves/{id}/books/remove, {"uuids": […]}
// — takes the books chosen in the shelf's grid off it (select-books.ts), in
// one go. Books not on the shelf are skipped; the answer counts the rest.
func shelfRemoveBooksHandler(w http.ResponseWriter, r *http.Request) {
	s, ok := shelfForBooks(w, r)
	if !ok {
		return
	}
	var req struct {
		UUIDs []string `json:"uuids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if len(req.UUIDs) == 0 || len(req.UUIDs) > maxBulkShelfAdd {
		http.Error(w, "choose 1–500 books", http.StatusBadRequest)
		return
	}
	tx, err := appDB.Begin()
	if err != nil {
		http.Error(w, "could not remove", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	removed := 0
	for _, u := range req.UUIDs {
		res, err := tx.Exec(`DELETE FROM shelf_books WHERE shelf_id = ? AND book_uuid = ?`, s.ID, u)
		if err != nil {
			http.Error(w, "could not remove", http.StatusInternalServerError)
			return
		}
		if n, _ := res.RowsAffected(); n > 0 {
			removed++
		}
	}
	if removed > 0 {
		if _, err := tx.Exec(`UPDATE shelves SET updated_at = ? WHERE id = ?`, nowUnix(), s.ID); err != nil {
			http.Error(w, "could not remove", http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "could not remove", http.StatusInternalServerError)
		return
	}
	shelfChanged(s)
	writeJSON(w, http.StatusOK, map[string]int{"removed": removed})
}

func shelfRemoveBookHandler(w http.ResponseWriter, r *http.Request) {
	s, ok := shelfForBooks(w, r)
	if !ok {
		return
	}
	if _, err := appDB.Exec(`DELETE FROM shelf_books WHERE shelf_id = ? AND book_uuid = ?`, s.ID, r.PathValue("uuid")); err != nil {
		http.Error(w, "could not remove", http.StatusInternalServerError)
		return
	}
	shelfChanged(s)
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------------------
// HTTP: pages
// ---------------------------------------------------------------------------

func shelvesPageHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	mine, global, err := listShelves(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	shared, err := listSharedShelves(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	member, err := listMemberShelves(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	readers, err := listReaderShelves(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	var invites []shelfInvite
	if u != nil {
		if invites, err = pendingInvites(u); err != nil {
			http.Error(w, "query failed", http.StatusInternalServerError)
			return
		}
	}
	featured := []Shelf{}
	for _, s := range global {
		if s.Featured {
			featured = append(featured, s)
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	logErr(templates.ExecuteTemplate(w, "shelves.html", map[string]any{
		"Title": SiteTitle, "User": u, "Mine": mine, "Global": global, "Shared": shared, "Featured": featured,
		"Member": member, "Invites": invites, "Readers": readers,
		"Total":    len(mine) + len(global) + len(shared) + len(member) + len(readers),
		"CanWrite": allowWrites,
	}), "render shelves")
}

// shelfPageHandler: GET /shelf/{id} — the shelf's books on the shared grid,
// in the order arranged or sorted (?sort=, shelfSorts).
func shelfPageHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	u := currentUser(r)
	s, err := getShelf(id)
	if err != nil || !s.canSee(u) {
		http.NotFound(w, r)
		return
	}
	member := s.isMember(u)
	s.StaffView = !s.canView(u)
	sub := "your shelf"
	switch {
	case s.Global && member:
		sub = "global shelf · you help with it"
	case s.Global:
		sub = "global shelf"
	case s.StaffView && s.Private:
		sub = s.Owner + "'s shelf · private"
	case s.StaffView:
		sub = s.Owner + "'s shelf"
	case member:
		sub = s.Owner + "'s shelf · you help with it"
	case !s.isOwner(u):
		sub = "shared by " + s.Owner
	case s.Shared:
		sub = "your shelf · shared"
	case s.Private:
		sub = "your shelf · private"
	}
	sorts := shelfSorts
	if s.Dynamic {
		// Its books come in the library's order: nothing was arranged or
		// added to it.
		sorts = latestSorts
		sub += " · dynamic"
	}
	key := pickSort(r, sorts)
	sort := newGridSort("shelf-"+itoa(s.ID), key, sorts)
	for i, o := range sort.Options {
		if o.Key == sortByAdded && !s.Dynamic {
			sort.Options[i].Label = "Recently added to shelf"
		}
	}
	extra := map[string]any{"ShelfDesc": s.Description}
	if s.Dynamic {
		extra["ShelfQuery"] = s.Query
		extra["ShelfQueryError"] = s.QueryError
		extra["ShelfCalibre"] = s.CalibreName
	}
	if u != nil {
		s.Pinned = shelfPinnedFor(u, s)
		extra["Shelf"] = s
		extra["CanFeature"] = s.Global && u.IsAdmin
		if s.canEdit(u) {
			extra["CanEditShelf"] = true
			extra["ManagePeople"] = s.Global && isEditor(u)
		}
		if s.canPromote(u) {
			extra["CanPromote"] = true
			extra["OwnShelf"] = s.isOwner(u)
		}
		if member {
			extra["ShelfMember"] = true
		}
		if s.Dynamic {
			extra["ShelfCopy"] = "/api/shelves/" + itoa(s.ID) + "/copy"
		} else if s.canEdit(u) || member {
			if key == sortByArranged {
				extra["Arrange"] = "/api/shelves/" + itoa(s.ID) + "/order"
				extra["ShelfRemove"] = "/api/shelves/" + itoa(s.ID)
			}
			// The selection bar's Remove from shelf, whatever the sort.
			extra["ShelfBooks"] = "/api/shelves/" + itoa(s.ID) + "/books"
		}
	}
	hide := hidesPlaceholders(u)
	entries := sync.OnceValues(func() ([]Book, error) {
		m, err := liveShelfEntriesFor(u, []int64{s.ID}, hide)
		if err != nil {
			return nil, err
		}
		return sortShelfEntries(s.ID, m[s.ID], key)
	})
	empty := "This shelf is empty. Add books from a book's Shelves menu, select several in any grid, or add a whole series from its page."
	if s.Dynamic {
		empty = "No books match this shelf's search."
		if s.QueryError != "" {
			empty = "This shelf's search can't be used: " + s.QueryError
		}
	}
	serveUUIDList(w, r, uuidList{
		Title: s.Name, Sub: sub, BaseURL: "/shelf/" + itoa(s.ID),
		EmptyText: empty,
		Extra:     extra,
		Sort:      sort,
		// Counted and paged over the entries shown, so a book that left
		// the library neither counts nor leaves a page short.
		Count: func() (int, error) {
			es, err := entries()
			return len(es), err
		},
		Page: func(limit, offset int) ([]string, error) {
			es, err := entries()
			if err != nil {
				return nil, err
			}
			out := []string{}
			for _, b := range es[min(offset, len(es)):min(offset+limit, len(es))] {
				out = append(out, b.UUID)
			}
			return out, nil
		},
	})
}

// sortShelfEntries orders a shelf's entries (in arranged order) by key:
// added to the shelf, newest first; or by the catalog's keys (title,
// author, …), with entries the catalog doesn't have (a whole series) after
// the books, as arranged. Stable: ties keep the arranged order.
func sortShelfEntries(shelfID int64, es []Book, key string) ([]Book, error) {
	if len(es) < 2 {
		return es, nil
	}
	if key == sortByAdded && shelfIsDynamic(shelfID) {
		return es, nil // already newest added to the library first
	}
	switch key {
	case sortByArranged:
		return es, nil
	case sortByAdded:
		added := map[string]int64{}
		rows, err := appDB.Query(`SELECT book_uuid, added_at FROM shelf_books WHERE shelf_id = ?`, shelfID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			var at int64
			if err := rows.Scan(&k, &at); err != nil {
				return nil, err
			}
			added[k] = at
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		out := slices.Clone(es)
		slices.SortStableFunc(out, func(a, b Book) int { return cmp.Compare(added[b.UUID], added[a.UUID]) })
		return out, nil
	}
	cat := currentCatalog()
	if cat == nil {
		return es, nil
	}
	byUUID := make(map[string]Book, len(es))
	var slots []int32
	var rest []Book
	for _, b := range es {
		if i, ok := cat.byUUID[b.UUID]; ok && b.SeriesCard == nil {
			slots = append(slots, i)
			byUUID[b.UUID] = b
		} else {
			rest = append(rest, b)
		}
	}
	sortSlots(cat, slots, key)
	out := make([]Book, 0, len(es))
	for _, i := range slots {
		out = append(out, byUUID[cat.books[i].UUID])
	}
	return append(out, rest...), nil
}

func shelfIsDynamic(id int64) bool {
	var dyn bool
	_ = appDB.QueryRow(`SELECT query IS NOT NULL FROM shelves WHERE id = ?`, id).Scan(&dyn)
	return dyn
}
