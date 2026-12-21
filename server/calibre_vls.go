package main

// Calibre's virtual libraries, as global dynamic shelves (shelf_dynamic.go).
//
// Calibre keeps them in metadata.db's preferences table, row
// virtual_libraries: a JSON object of name → search (saved_searches, the
// same for the searches they may name with search:). An admin imports the
// ones they want (/shelves, "Calibre virtual libraries"): each becomes a
// global dynamic shelf, its saved searches put in, that remembers the
// library's name (shelves.calibre_name) and the search as imported
// (shelves.calibre_query). From then on it's CalibreFast's: changing it
// here leaves metadata.db alone, and a change in Calibre shows as one to
// import again.
//
// Writing back is separate and deliberate (an admin, with -allow-writes):
// the chosen global dynamic shelves are set in virtual_libraries, the rest
// of it kept as it is. It's in the edit log, and undone from there while
// the row is still as it was left. Personal shelves never go to Calibre.
//
// Names and searches from metadata.db are attacker-controlled like any of
// its data: they're only ever shown as text.

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

const (
	logKindCalibreVL  = "calibre-vl"
	calibreVLsKey     = "virtual_libraries"
	calibreSearchKey  = "saved_searches"
	maxCalibreVLs     = 500
	calibreVLTarget   = "virtual_libraries" // edit_log.target
	calibreVLsCardURL = "/shelves#calibre-vls"
)

// readCalibrePref: a preferences row of metadata.db as name → search; empty
// when there's none (or no preferences table, as in a bare test library).
func readCalibrePref(q rowQueryer, key string) (map[string]string, error) {
	var raw string
	err := q.QueryRow(`SELECT val FROM preferences WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || (err != nil && strings.Contains(err.Error(), "no such table")) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, errors.New("Calibre's " + key + " isn't readable")
	}
	if len(out) > maxCalibreVLs {
		return nil, errors.New("Calibre has too many " + key)
	}
	return out, nil
}

// calibreVL: one of Calibre's virtual libraries, and how it stands here.
type calibreVL struct {
	Name  string `json:"name"`
	Query string `json:"query"` // as Calibre has it
	// State: new (not imported), synced, calibre (changed in Calibre since
	// imported), here (changed here), both, unsupported, or gone (a shelf
	// imported from a library Calibre no longer has), or local (a global
	// dynamic shelf made here, not from Calibre).
	State   string `json:"state"`
	Problem string `json:"problem,omitempty"` // why it can't be imported
	ShelfID int64  `json:"shelf_id,omitempty"`
	// ShelfQuery: the shelf's search, where it differs from Calibre's.
	ShelfQuery string `json:"shelf_query,omitempty"`
}

type importedVL struct {
	id              int64
	name, query, as string
}

func importedVLs() (map[string]importedVL, error) {
	rows, err := appDB.Query(`SELECT id, name, query, calibre_name, COALESCE(calibre_query, '') FROM shelves
		WHERE owner_id IS NULL AND calibre_name IS NOT NULL AND query IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]importedVL{}
	for rows.Next() {
		var v importedVL
		var cn string
		if err := rows.Scan(&v.id, &v.name, &v.query, &cn, &v.as); err != nil {
			return nil, err
		}
		out[strings.ToLower(cn)] = v
	}
	return out, rows.Err()
}

// importQuery: a library's search as it would be stored here (saved
// searches put in), checked: vl: may name another of Calibre's libraries,
// or a global dynamic shelf.
func importQuery(q string, vls, saved map[string]string) (string, error) {
	exp, err := expandSavedSearches(q, saved)
	if err != nil {
		return "", errors.New(queryErrText(err))
	}
	_, err = compileCalibreQuery(exp, cqResolver{vl: func(name string) (string, bool) {
		if v, ok := lookupFold(vls, name); ok {
			e, err := expandSavedSearches(v, saved)
			return e, err == nil
		}
		var query string
		err := appDB.QueryRow(`SELECT query FROM shelves WHERE owner_id IS NULL AND query IS NOT NULL
			AND (name = ?1 COLLATE NOCASE OR calibre_name = ?1 COLLATE NOCASE) LIMIT 1`, name).Scan(&query)
		return query, err == nil
	}})
	if err != nil {
		return "", errors.New(queryErrText(err))
	}
	return exp, nil
}

// listCalibreVLs: Calibre's virtual libraries by name, then the imported
// shelves whose library Calibre no longer has.
func listCalibreVLs() ([]calibreVL, error) {
	vls, err := readCalibrePref(calibreDB, calibreVLsKey)
	if err != nil {
		return nil, err
	}
	saved, err := readCalibrePref(calibreDB, calibreSearchKey)
	if err != nil {
		return nil, err
	}
	have, err := importedVLs()
	if err != nil {
		return nil, err
	}
	out := []calibreVL{}
	seen := map[string]bool{}
	for name, q := range vls {
		v := calibreVL{Name: name, Query: q, State: "new"}
		seen[strings.ToLower(name)] = true
		exp, err := importQuery(q, vls, saved)
		if err != nil {
			v.State, v.Problem = "unsupported", err.Error()
		}
		if s, ok := have[strings.ToLower(name)]; ok {
			v.ShelfID = s.id
			changedHere := s.query != s.as
			changedThere := err == nil && exp != s.as
			switch {
			case err != nil:
			case changedHere && changedThere:
				v.State = "both"
			case changedHere:
				v.State = "here"
			case changedThere:
				v.State = "calibre"
			default:
				v.State = "synced"
			}
			if s.query != exp {
				v.ShelfQuery = s.query
			}
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b calibreVL) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	var gone []calibreVL
	for k, s := range have {
		if !seen[k] {
			gone = append(gone, calibreVL{Name: s.name, State: "gone", ShelfID: s.id, ShelfQuery: s.query})
		}
	}
	// Global dynamic shelves made here, which could be written to Calibre.
	rows, err := appDB.Query(`SELECT id, name, query FROM shelves WHERE owner_id IS NULL AND query IS NOT NULL AND calibre_name IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		v := calibreVL{State: "local"}
		if err := rows.Scan(&v.ShelfID, &v.Name, &v.ShelfQuery); err != nil {
			return nil, err
		}
		gone = append(gone, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(gone, func(a, b calibreVL) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return append(out, gone...), nil
}

// GET /api/admin/calibre-vls
func calibreVLsHandler(w http.ResponseWriter, r *http.Request) {
	vls, err := listCalibreVLs()
	if err != nil {
		slog.ErrorContext(r.Context(), "calibre virtual libraries", "err", logsafe.Text(err))
		http.Error(w, "couldn't read Calibre's virtual libraries", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"libraries": vls, "can_write": allowWrites})
}

// POST /api/admin/calibre-vls/import {"names": […], "overwrite": bool}:
// each library becomes a global dynamic shelf, or its shelf takes
// Calibre's search again. A shelf changed here keeps its own search unless
// overwrite. Answers {"imported": n, "skipped": [{name, problem}]}.
func calibreVLImportHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Names     []string `json:"names"`
		Overwrite bool     `json:"overwrite"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if len(req.Names) == 0 || len(req.Names) > maxCalibreVLs {
		http.Error(w, "choose the libraries to import", http.StatusBadRequest)
		return
	}
	vls, err := readCalibrePref(calibreDB, calibreVLsKey)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	saved, err := readCalibrePref(calibreDB, calibreSearchKey)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	have, err := importedVLs()
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	type skip struct {
		Name    string `json:"name"`
		Problem string `json:"problem"`
	}
	skipped := []skip{}
	imported := 0
	now := nowUnix()
	u := currentUser(r)
	for _, name := range req.Names {
		q, ok := vls[name]
		if !ok {
			skipped = append(skipped, skip{name, "Calibre has no virtual library by that name"})
			continue
		}
		exp, err := importQuery(q, vls, saved)
		if err != nil {
			skipped = append(skipped, skip{name, err.Error()})
			continue
		}
		shelfName := strings.TrimSpace(name)
		if shelfName == "" || utf8.RuneCountInString(shelfName) > maxShelfName {
			skipped = append(skipped, skip{name, "its name doesn't fit a shelf (1–100 characters)"})
			continue
		}
		if s, ok := have[strings.ToLower(name)]; ok {
			if s.query != s.as && !req.Overwrite {
				skipped = append(skipped, skip{name, "its shelf's search was changed here"})
				continue
			}
			if _, err := appDB.Exec(`UPDATE shelves SET query = ?, calibre_query = ?, updated_at = ? WHERE id = ?`, exp, exp, now, s.id); err != nil {
				http.Error(w, "could not save", http.StatusInternalServerError)
				return
			}
		} else if _, err := appDB.Exec(`INSERT INTO shelves (owner_id, name, description, query, calibre_name, calibre_query, created_at, updated_at)
				VALUES (NULL, ?, '', ?, ?, ?, ?, ?)`, shelfName, exp, name, exp, now, now); err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		imported++
	}
	if imported > 0 {
		slog.InfoContext(r.Context(), "user imported Calibre virtual libraries", "user", logsafe.Text(u.Username), "imported", imported)
		refreshFeatured()
	}
	writeJSON(w, http.StatusOK, map[string]any{"imported": imported, "skipped": skipped})
}

// POST /api/admin/calibre-vls/export {"ids": […], "overwrite": bool}: the
// global dynamic shelves are set in Calibre's virtual_libraries, under the
// name of the library each came from, or its own. A library of that name
// that the shelf didn't come from is replaced only with overwrite. The
// rest of virtual_libraries is kept.
func calibreVLExportHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs       []int64 `json:"ids"`
		Overwrite bool    `json:"overwrite"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > maxCalibreVLs {
		http.Error(w, "choose the shelves to write", http.StatusBadRequest)
		return
	}
	type out struct {
		id          int64
		name, query string
	}
	var write []out
	for _, id := range req.IDs {
		s, err := getShelf(id)
		if err != nil || !s.Global || !s.Dynamic {
			http.Error(w, "only global dynamic shelves can be written to Calibre", http.StatusBadRequest)
			return
		}
		if s.QueryError != "" {
			http.Error(w, s.Name+": its search can't be used: "+s.QueryError, http.StatusBadRequest)
			return
		}
		name := s.CalibreName
		if name == "" {
			name = s.Name
		}
		write = append(write, out{s.ID, name, s.Query})
	}

	// A copy of metadata.db first, whatever -backups says: this is rare,
	// and it writes to Calibre's own data. No copy, no write.
	backup, err := backupBeforeVLWrite(vlBackupNow())
	if err != nil {
		slog.ErrorContext(r.Context(), "calibre-vls: backup before writing", "err", logsafe.Text(err))
		http.Error(w, "could not save a copy of metadata.db first, so nothing was written: "+err.Error(), http.StatusInternalServerError)
		return
	}

	tx, err := calibreDB.Begin()
	if err != nil {
		http.Error(w, "could not write to the library", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	before, err := readCalibrePref(tx, calibreVLsKey)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	after := make(map[string]string, len(before)+len(write))
	maps.Copy(after, before)
	for _, o := range write {
		var linked string
		_ = appDB.QueryRow(`SELECT COALESCE(calibre_name, '') FROM shelves WHERE id = ?`, o.id).Scan(&linked)
		if old, ok := after[o.name]; ok && old != o.query && linked != o.name && !req.Overwrite {
			http.Error(w, "Calibre already has a virtual library named "+o.name, http.StatusConflict)
			return
		}
		after[o.name] = o.query
	}
	if err := putCalibreVLs(tx, after); err != nil {
		http.Error(w, "could not write to the library", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "could not write to the library", http.StatusInternalServerError)
		return
	}
	for _, o := range write {
		_, _ = appDB.Exec(`UPDATE shelves SET calibre_name = ?, calibre_query = ? WHERE id = ?`, o.name, o.query, o.id)
	}
	u := currentUser(r)
	logEdit(u, "write virtual libraries to Calibre", logKindCalibreVL, calibreVLTarget, vlNames(write, func(o out) string { return o.name }), before, after)
	writeJSON(w, http.StatusOK, struct {
		Written int    `json:"written"`
		Backup  string `json:"backup"`
	}{len(write), backup})
}

// vlBackupNow is a var so tests can advance the clock instead of sleeping
// between back-to-back backups in the same second.
var vlBackupNow = time.Now

// backupBeforeVLWrite makes a library backup (backup.go) for a write to
// Calibre's virtual libraries and returns its name. When metadata.db hasn't
// changed since the newest library backup, that one already is the copy.
// Its check (quick_check) runs after, in the background: the request waits
// only for the copy.
func backupBeforeVLWrite(now time.Time) (string, error) {
	name, err := makeBackupQuick(backupLibrary, now, false)
	if errors.Is(err, errBackupExists) {
		// One made this same second, before the last write: wait for the
		// next second's name rather than skip the copy.
		time.Sleep(now.Truncate(time.Second).Add(time.Second).Sub(time.Now()))
		now = time.Now()
		name, err = makeBackupQuick(backupLibrary, now, false)
	}
	if err != nil || name != "" {
		return name, err
	}
	list, err := listBackups()
	if err != nil {
		return "", err
	}
	if last, ok := newestBackup(list, backupLibrary); ok {
		return last.Name, nil
	}
	return makeBackupQuick(backupLibrary, now, true) // unchanged, yet none kept: make one
}

func vlNames[T any](xs []T, name func(T) string) string {
	names := make([]string, 0, len(xs))
	for _, x := range xs {
		names = append(names, name(x))
	}
	return truncateRunes(strings.Join(names, ", "), 200)
}

// rowQueryer, execQueryer: a transaction or the database.
type rowQueryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

type execQueryer interface {
	rowQueryer
	Exec(query string, args ...any) (sql.Result, error)
}

func putCalibreVLs(ex execQueryer, vls map[string]string) error {
	// As Calibre writes it: "<" and ">" as they are, not \u003c.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(vls); err != nil {
		return err
	}
	_, err := ex.Exec(`INSERT INTO preferences (key, val) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET val = excluded.val`,
		calibreVLsKey, strings.TrimSpace(buf.String()))
	return err
}

// revertCalibreVLs undoes a write to Calibre's virtual libraries, if
// they're still as it left them.
func revertCalibreVLs(e *editLogEntry, by *User, undo string) error {
	var before, after map[string]string
	if err := json.Unmarshal(e.Before, &before); err != nil {
		return err
	}
	if err := json.Unmarshal(e.After, &after); err != nil {
		return err
	}
	// Undoing writes to metadata.db too: a copy first, as for the write.
	if _, err := backupBeforeVLWrite(vlBackupNow()); err != nil {
		return fmt.Errorf("could not save a copy of metadata.db first, so nothing was undone: %w", err)
	}
	tx, err := calibreDB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now, err := readCalibrePref(tx, calibreVLsKey)
	if err != nil {
		return err
	}
	if !maps.Equal(now, after) {
		return errRevertConflict
	}
	if err := putCalibreVLs(tx, before); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	relinkCalibreVLs(after, before)
	logEdit(by, undo, logKindCalibreVL, e.Target, e.Title, after, before)
	return nil
}

// relinkCalibreVLs: after Calibre's list went from `from` to `to` (an undo,
// or an undo of one), each shelf linked to a name that changed is compared
// with what Calibre has again, so the panel shows what it showed before.
// A name the undo took out of Calibre unlinks its shelf (one made here
// reads "made here" again); a name put back links the global dynamic shelf
// of that name and search, if it isn't linked to another.
func relinkCalibreVLs(from, to map[string]string) {
	saved, _ := readCalibrePref(calibreDB, calibreSearchKey)
	for name, q := range to {
		if from[name] == q {
			continue
		}
		as := q // as an import would have it: what the panel compares with
		if exp, err := importQuery(q, to, saved); err == nil {
			as = exp
		}
		res, err := appDB.Exec(`UPDATE shelves SET calibre_query = ? WHERE calibre_name = ?`, as, name)
		var n int64
		if err == nil {
			n, _ = res.RowsAffected()
		}
		if err == nil && n == 0 {
			_, err = appDB.Exec(`UPDATE shelves SET calibre_name = ?, calibre_query = ?
				WHERE id = (SELECT id FROM shelves WHERE owner_id IS NULL AND calibre_name IS NULL AND name = ? AND query = ? LIMIT 1)`, name, as, name, as)
		}
		logErr(err, "calibre-vls: relink "+logsafe.Text(name))
	}
	for name := range from {
		if _, ok := to[name]; !ok {
			_, err := appDB.Exec(`UPDATE shelves SET calibre_name = NULL, calibre_query = NULL WHERE calibre_name = ?`, name)
			logErr(err, "calibre-vls: unlink "+logsafe.Text(name))
		}
	}
}
