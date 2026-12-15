package main

// Dynamic shelves: a shelf whose books are those a Calibre search matches
// (shelves.query, calibre_query.go), worked out from the catalog whenever
// it's shown, rather than a list someone keeps. Global ones are mostly
// Calibre's virtual libraries, imported by an admin (calibre_vls.go);
// anyone can copy one into a shelf of their own and change its search.
//
// They are shelves in every other way (cards, pages, pinning, featuring,
// sharing, privacy, OPDS), but their books can't be added, removed or
// arranged by hand (shelfForBooks), and they take no helpers.
//
// vl:Name in a search names another dynamic shelf: its owner's own first,
// then a global one (by name, or by the virtual library it came from).
// It's looked up for the shelf's owner, not for whoever is looking, so a
// shelf lists the same books for everyone who can see it.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"
)

// dynShelf: a dynamic shelf's search, and what came of it.
type dynShelf struct {
	query        string
	name         string
	owner        sql.NullInt64
	calibreName  string
	calibreQuery sql.NullString
	slots        []int32
	err          string // why the search can't be evaluated ("": it can)
}

// loadDynamicShelves: those of ids that are dynamic, their books worked out.
func loadDynamicShelves(ids []int64) (map[int64]*dynShelf, error) {
	out := map[int64]*dynShelf{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := appDB.Query(`SELECT id, query, name, owner_id, COALESCE(calibre_name, ''), calibre_query FROM shelves
		WHERE query IS NOT NULL AND id IN (`+placeholders(len(ids))+`)`, int64Args(ids)...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		d := &dynShelf{}
		var id int64
		if err := rows.Scan(&id, &d.query, &d.name, &d.owner, &d.calibreName, &d.calibreQuery); err != nil {
			rows.Close()
			return nil, err
		}
		out[id] = d
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	c := currentCatalog()
	for _, d := range out {
		cq, err := compileShelfQuery(d.query, d.owner, d.name)
		if err != nil {
			d.err = queryErrText(err)
			continue
		}
		d.slots = evalCalibreQuery(c, cq)
	}
	return out, nil
}

// compileShelfQuery compiles a shelf's search, its vl: references looked
// up for owner (none: a global shelf).
func compileShelfQuery(q string, owner sql.NullInt64, self string) (*cqCompiled, error) {
	return compileCalibreQuery(q, cqResolver{self: self, vl: func(name string) (string, bool) {
		var query string
		err := appDB.QueryRow(`SELECT query FROM shelves
			WHERE query IS NOT NULL AND (owner_id = ?1 OR owner_id IS NULL)
			  AND (name = ?2 COLLATE NOCASE OR (owner_id IS NULL AND calibre_name = ?2 COLLATE NOCASE))
			ORDER BY owner_id IS NULL, calibre_name IS NULL, id LIMIT 1`, owner, name).Scan(&query)
		return query, err == nil
	}})
}

func queryErrText(err error) string {
	if ce, ok := errors.AsType[*cqError](err); ok {
		return ce.msg
	}
	return "the search couldn't be read"
}

// cleanShelfQuery checks a search typed into the shelf editor.
func cleanShelfQuery(q string, owner sql.NullInt64, self string) (string, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return "", errors.New("a dynamic shelf needs a search")
	}
	if utf8.RuneCountInString(q) > cqMaxEdit {
		return "", errors.New("the search must be at most 1000 characters")
	}
	if _, err := compileShelfQuery(q, owner, self); err != nil {
		return "", errors.New(queryErrText(err))
	}
	return q, nil
}

// dynamicEntries: a dynamic shelf's books, as the grid shows them.
func dynamicEntries(d *dynShelf) []Book {
	c := currentCatalog()
	out := make([]Book, 0, len(d.slots))
	for _, i := range d.slots {
		out = append(out, c.books[i].Book)
	}
	return out
}

// GET /api/shelves/query-check?q=…: how many books a search finds, or why
// it can't be used, for the shelf editor as it's typed.
func shelfQueryCheckHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	q := r.URL.Query().Get("q")
	owner := sql.NullInt64{Int64: u.ID, Valid: true}
	if r.URL.Query().Get("global") == "1" && isEditor(u) {
		owner = sql.NullInt64{}
	}
	self := r.URL.Query().Get("name")
	q, err := cleanShelfQuery(q, owner, self)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
		return
	}
	cq, err := compileShelfQuery(q, owner, self)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"error": queryErrText(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(evalCalibreQuery(currentCatalog(), cq))})
}

// POST /api/shelves/{id}/copy: a shelf of the user's own with a dynamic
// shelf's name, description and search, to change as they like.
func shelfCopyHandler(w http.ResponseWriter, r *http.Request) {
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
	if !s.Dynamic {
		http.Error(w, "only dynamic shelves can be copied", http.StatusBadRequest)
		return
	}
	var n int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM shelves WHERE owner_id = ?`, u.ID).Scan(&n)
	if n >= maxShelvesPerUser {
		http.Error(w, "too many shelves", http.StatusConflict)
		return
	}
	// vl: names are looked up for the copy's owner now: the search is
	// copied as it stands, and fixed in the editor if it no longer works.
	now := nowUnix()
	res, err := appDB.Exec(`INSERT INTO shelves (owner_id, name, description, query, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		u.ID, s.Name, s.Description, s.Query, now, now)
	if err != nil {
		http.Error(w, "could not copy", http.StatusInternalServerError)
		return
	}
	nid, _ := res.LastInsertId()
	c, err := getShelf(nid)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	c.CanEdit = true
	writeJSON(w, http.StatusCreated, c)
}

func int64Args(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// decodeShelfQuery: the search in a create or update request (nil: none).
func decodeShelfQuery(raw json.RawMessage) (*string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var q string
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, errors.New("invalid JSON")
	}
	return &q, nil
}
