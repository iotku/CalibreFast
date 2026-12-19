package main

// Per-user reading data: favorites ("starred" books) and reading status.
// Everything here lives in the app database and needs a signed-in user;
// none of it touches Calibre's metadata.db or the library folder.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

// ---------------------------------------------------------------------------
// Book lookups (app DB stores UUIDs; details come from metadata.db)
// ---------------------------------------------------------------------------

// bookExists reports whether a UUID is in the Calibre library.
func bookExists(uuid string) bool {
	if _, ok := currentCatalog().lookup(uuid); ok {
		return true
	}
	var one int
	return calibreDB.QueryRow(`SELECT 1 FROM books WHERE uuid = ?`, uuid).Scan(&one) == nil
}

// booksByUUIDs returns grid entries for uuids, in the same order. Books no
// longer in the library are skipped. From the catalog; only books it doesn't
// have yet (added a moment ago) are read from metadata.db, and that read is
// a scan of the whole books table (no index on uuid), so a uuid it didn't
// have either isn't asked about again until the catalog changes
// (notInLibrary): a list holding a book long gone would otherwise pay for
// one on every request. A
// shelf's series keys are series cards (shelf_series.go).
func booksByUUIDs(uuids []string) ([]Book, error) { return booksByUUIDsFor(nil, uuids) }

// booksByUUIDsFor is booksByUUIDs for viewer u (nil: nobody in particular):
// u's own placeholders, books they brought from another server, are shown
// to them too (user_placeholders.go), and only to them.
func booksByUUIDsFor(viewer *User, uuids []string) ([]Book, error) {
	out := make([]Book, 0, len(uuids))
	if len(uuids) == 0 {
		return out, nil
	}
	cat := currentCatalog()
	var missing, seriesKeys []string
	var phs map[string]*placeholder // books not in the library yet that were saved (notifications.go)
	for _, u := range uuids {
		if _, ok := shelfSeriesName(u); ok {
			seriesKeys = append(seriesKeys, u)
		} else if _, ok := cat.lookup(u); !ok {
			if phs == nil {
				phs = map[string]*placeholder{}
				for _, p := range allPlaceholders() {
					phs[p.UUID] = p
				}
			}
			// Not a removed book (its row is gone), nor one just asked about.
			if phs[u] == nil && !cat.known(u) && !notInLibrary.has(u) && !isUserPlaceholderOf(viewer, u) {
				missing = append(missing, u)
			}
		}
	}
	series := seriesEntries(cat, seriesKeys)
	byUUID := map[string]Book{}
	if len(missing) > 0 {
		var err error
		if byUUID, err = booksByUUIDsFromDB(missing); err != nil {
			return nil, err
		}
		for _, u := range missing {
			if _, ok := byUUID[u]; !ok {
				notInLibrary.add(u)
			}
		}
	}
	for _, u := range uuids {
		if b, ok := series[u]; ok {
			out = append(out, b)
		} else if b, ok := cat.lookup(u); ok {
			out = append(out, b.Book)
		} else if p := phs[u]; p != nil {
			out = append(out, p.book())
		} else if b, ok := byUUID[u]; ok {
			out = append(out, b)
		} else if viewer != nil {
			if p := userPlaceholder(viewer.ID, u); p != nil {
				out = append(out, p.book())
			}
		}
	}
	return out, nil
}

// notInLibrary: uuids metadata.db was asked about and didn't have, so
// booksByUUIDs skips them until the catalog knows of more books than it
// did. Only a book that turns up in the library (added, or restored here)
// can make one of them found, and it grows the catalog; edits and removals
// don't, so they don't make a gone book in someone's Reading or Saved list
// cost a scan of the whole books table again (a second or more on a large
// library, after every merge). Changes made outside CalibreFast are read at
// the next start, which forgets them too.
var notInLibrary = &missingUUIDs{}

type missingUUIDs struct {
	mu    sync.Mutex
	known int // the books the catalog knew of (catalogKnown) when they were noted
	seen  map[string]bool
}

// catalogKnown: how many books the catalog knows of, removed ones too; -1
// with no catalog (tests that don't build one), where nothing is kept.
func catalogKnown() int {
	if c := libraryCatalog.Load(); c != nil {
		return len(c.byUUID)
	}
	return -1
}

func (m *missingUUIDs) has(uuid string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := catalogKnown(); n < 0 || m.known != n {
		return false
	}
	return m.seen[uuid]
}

func (m *missingUUIDs) add(uuid string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := catalogKnown(); m.known != n || m.seen == nil {
		m.known, m.seen = n, map[string]bool{}
	}
	if len(m.seen) >= 10000 { // made-up ids: don't grow without end
		clear(m.seen)
	}
	m.seen[uuid] = true
}

func booksByUUIDsFromDB(uuids []string) (map[string]Book, error) {
	rows, err := calibreDB.Query(`
		SELECT b.uuid, b.title, `+bookAuthorsSQL+`,
		       b.pubdate, b.path, b.last_modified
		FROM books b
		WHERE b.uuid IN (`+placeholders(len(uuids))+`)`, toArgs(uuids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byUUID := map[string]Book{}
	for rows.Next() {
		var b Book
		if err := rows.Scan(&b.UUID, &b.Title, &b.Authors, &b.PubDate, &b.Path, &b.LastModified); err != nil {
			continue
		}
		b.LastModified = coverStamp(b.LastModified)
		uuidPathIndex.Store(b.UUID, b.Path)
		byUUID[b.UUID] = b
	}
	return byUUID, rows.Err()
}

// ---------------------------------------------------------------------------
// Book-list pages (favorites, reading, shelves…) on the shared grid
// ---------------------------------------------------------------------------

// uuidList is a paginated source of book UUIDs for one list.
type uuidList struct {
	Title     string
	Sub       string // small text next to the title
	EmptyText string
	BaseURL   string // the page's own path; ?api=1&page=N serves JSON
	PageURL   string // optional API URL override (when BaseURL carries extra query params)
	Count     func() (int, error)
	Page      func(limit, offset int) ([]string, error)
	Annotate  func(books []Book) // optional per-page book decoration (e.g. Why on /me/following)
	Extra     map[string]any     // template extras (e.g. shelf controls)
	Sort      gridSort           // the sort select; none when empty (most lists keep their order)
}

// serveUUIDList renders the grid page, or a JSON page of books with
// ?api=1: grid entries, or with &fields=list the list's rows (listRows),
// the other way round with &rev=1 (the list's heads) when the list has
// sorts.
func serveUUIDList(w http.ResponseWriter, r *http.Request, l uuidList) {
	if r.URL.Query().Get("api") == "1" {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		limit, offset := booksPerPage, (page-1)*booksPerPage
		all := r.URL.Query().Get("all") == "1"
		if all { // the whole list, to arrange (list_order.go)
			limit, offset = maxArrangeBooks, 0
		}
		rev := !all && len(l.Sort.Options) > 0 && pickReverse(r, l.Sort.Current)
		done := timeStage(r, "list")
		uuids, err := pageOfList(l, limit, offset, rev)
		done()
		if err != nil {
			http.Error(w, "query failed", http.StatusInternalServerError)
			return
		}
		done = timeStage(r, "books")
		books, err := booksByUUIDsFor(currentUser(r), uuids)
		done()
		if err != nil {
			http.Error(w, "query failed", http.StatusInternalServerError)
			return
		}
		if l.Annotate != nil {
			l.Annotate(books)
		}
		if wantsList(r) {
			writeJSONTagged(w, r, listRows(currentCatalog(), books))
			return
		}
		writeJSONTagged(w, r, books) // 304 when the browser's copy is current (the offline Reading list)
		return
	}
	n, err := l.Count()
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	pageURL := l.PageURL
	if pageURL == "" {
		pageURL = l.BaseURL + "?api=1"
	}
	w.Header().Set("Cache-Control", "private, no-store")
	data := FilteredPageData{
		Title:   SiteTitle,
		Name:    l.Title,
		Display: l.Title,
		Sub:     l.Sub,
		Active:  strings.TrimPrefix(l.BaseURL, "/me/"),
		Extra:   l.Extra,
		BookView: BookView{
			PageURL:    pageURL,
			TotalBooks: n,
			EmptyText:  l.EmptyText,
			Sort:       l.Sort,
		},
	}
	if s, ok := l.Extra["ShelfBooks"].(string); ok {
		data.ShelfBooks = s
	}
	data.addSort()
	data.setList(r)
	logErr(templates.ExecuteTemplate(w, "filtered.html", data), "render list page")
}

// pageOfList: limit of l's books from offset; with rev, counted from the
// end, last first.
func pageOfList(l uuidList, limit, offset int, rev bool) ([]string, error) {
	if !rev {
		return l.Page(limit, offset)
	}
	n, err := l.Count()
	if err != nil {
		return nil, err
	}
	end := n - offset
	if end <= 0 {
		return []string{}, nil
	}
	start := max(0, end-limit)
	uuids, err := l.Page(end-start, start)
	slices.Reverse(uuids)
	return uuids, err
}

func scanStrings(rows *sql.Rows, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// notPlaceholderSQL: the row's book_uuid isn't a placeholder's (a book not
// in the library yet).
const notPlaceholderSQL = `book_uuid NOT IN (SELECT uuid FROM placeholders WHERE deleted_at IS NULL)`

// notUserPlaceholderSQL: a reading_status row's book_uuid isn't one of its
// user's own placeholders (user_placeholders.go: a book they brought from
// another server).
const notUserPlaceholderSQL = `book_uuid NOT IN (SELECT uuid FROM user_placeholders WHERE user_id = reading_status.user_id)`

// notUserPlaceholderFavSQL: notUserPlaceholderSQL for a favorites row.
const notUserPlaceholderFavSQL = `book_uuid NOT IN (SELECT uuid FROM user_placeholders WHERE user_id = favorites.user_id)`

func countQuery(q string, args ...any) func() (int, error) {
	return func() (int, error) {
		var n int
		err := appDB.QueryRow(q, args...).Scan(&n)
		return n, err
	}
}

// favoritesList: u's favorites. Global placeholders stay (hide_placeholders
// covers Saved only); the user's own go when they'd rather not see them
// (hide_user_placeholders), as in statusList.
func favoritesList(u *User) uuidList {
	where := ""
	if hidesUserPlaceholders(u) {
		where = ` AND ` + notUserPlaceholderFavSQL
	}
	return uuidList{
		Title: "Favorites", EmptyText: "No favorites yet — star a book to add it here.", BaseURL: "/me/favorites",
		Extra: map[string]any{"Arrange": "/api/me/lists/favorites/order"},
		Count: countQuery(`SELECT COUNT(*) FROM favorites WHERE user_id = ?`+where, u.ID),
		Page: func(limit, offset int) ([]string, error) {
			return scanStrings(appDB.Query(`SELECT book_uuid FROM favorites WHERE user_id = ?`+where+` `+favoritesOrder+` LIMIT ? OFFSET ?`, u.ID, limit, offset))
		},
	}
}

// statusList: u's books with a status, listed at /me/<page>.
func statusList(u *User, status, page, title, empty string) uuidList {
	order := statusOrder
	if status == "wanted" { // oldest first, a queue (list_order.go)
		order = wantedOrder
	} else if status == "reading" { // most recently read first, always
		order = `ORDER BY updated_at DESC, book_uuid`
	}
	var extra map[string]any
	if arrangeable[status] {
		extra = map[string]any{"Arrange": "/api/me/lists/" + status + "/order"}
	}
	// Saved books not in the library yet, unless u would rather not see them (prefs.go).
	where := ""
	if status == "wanted" && hidesPlaceholders(u) {
		where = ` AND ` + notPlaceholderSQL
	}
	// The user's own (books brought from another server): in every list,
	// unless they'd rather not see them (prefs.go).
	if hidesUserPlaceholders(u) {
		where += ` AND ` + notUserPlaceholderSQL
	}
	return uuidList{
		Title: title, EmptyText: empty, BaseURL: "/me/" + page, Extra: extra,
		Count: countQuery(`SELECT COUNT(*) FROM reading_status WHERE user_id = ? AND status = ?`+where, u.ID, status),
		Page: func(limit, offset int) ([]string, error) {
			return scanStrings(appDB.Query(`SELECT book_uuid FROM reading_status WHERE user_id = ? AND status = ?`+where+` `+order+` LIMIT ? OFFSET ?`, u.ID, status, limit, offset))
		},
	}
}

func meListHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	switch r.PathValue("list") {
	case "favorites":
		l := favoritesList(u)
		if r.URL.Query().Get("api") != "1" {
			// The favorite authors and series, each a carousel above the
			// books, and the rest (tags, …: rarely a picture) as chips
			// (aggregate_favorites.go).
			if err := addFavSections(u, l.Extra); err != nil {
				http.Error(w, "query failed", http.StatusInternalServerError)
				return
			}
		}
		serveUUIDList(w, r, l)
	case "following":
		l, err := followingList(u, r)
		if err != nil {
			http.Error(w, "query failed", http.StatusInternalServerError)
			return
		}
		serveUUIDList(w, r, l)
	case "saved": // the "wanted" status
		serveUUIDList(w, r, statusList(u, "wanted", "saved", "Saved", "Nothing here yet. Save a book (the bookmark on its cover, or Save in its page) to add it."))
	case "reading":
		serveUUIDList(w, r, statusList(u, "reading", "reading", "Reading", "Nothing in progress. Books you open in the reader, or mark as reading, appear here."))
	case "paused":
		serveUUIDList(w, r, statusList(u, "paused", "paused", "Paused", "Nothing paused. Set a book's status to Paused to set it aside for now."))
	case "finished":
		serveUUIDList(w, r, statusList(u, "finished", "finished", "Finished", "No finished books yet."))
	case "dropped":
		serveUUIDList(w, r, statusList(u, "dropped", "dropped", "Dropped", "Nothing dropped. Books you stop reading for good (Dropped) are listed here."))
	case "wanted": // its old address
		target := "/me/saved"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
	default:
		http.NotFound(w, r)
	}
}

// ---------------------------------------------------------------------------
// Favorites and status
// ---------------------------------------------------------------------------

type bookState struct {
	Favorite     bool        `json:"favorite"`
	Status       string      `json:"status"`        // "", or a status (readingStatuses)
	StatusSource string      `json:"status_source"` // "manual" | "auto"
	Rating       int         `json:"rating"`        // the user's own, 1–10; 0: none (user_rating.go)
	Shelves      []shelfMark `json:"shelves"`
}

func readStatus(userID int64, uuid string) (status, source string) {
	_ = appDB.QueryRow(`SELECT status, source FROM reading_status WHERE user_id = ? AND book_uuid = ?`, userID, uuid).Scan(&status, &source)
	return
}

func bookStateHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	uuid := r.PathValue("uuid")
	var st bookState
	var one int
	st.Favorite = appDB.QueryRow(`SELECT 1 FROM favorites WHERE user_id = ? AND book_uuid = ?`, u.ID, uuid).Scan(&one) == nil
	st.Status, st.StatusSource = readStatus(u.ID, uuid)
	st.Rating = userRating(u.ID, uuid)
	st.Shelves = shelfMarks(u, uuid)
	writeJSON(w, http.StatusOK, st)
}

func requireBook(w http.ResponseWriter, r *http.Request) (string, bool) {
	uuid := r.PathValue("uuid")
	if uuid == "" || !bookExists(uuid) {
		http.Error(w, "no such book", http.StatusNotFound)
		return "", false
	}
	return uuid, true
}

// requireBookOrMine: the {uuid} of a library book, or of one of the
// signed-in user's own placeholders (user_placeholders.go); else 404.
func requireBookOrMine(w http.ResponseWriter, r *http.Request) (string, bool) {
	uuid := r.PathValue("uuid")
	if isUserPlaceholderOf(currentUser(r), uuid) {
		return uuid, true
	}
	return requireBook(w, r)
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// claimMarkChange records that a field ("favorite", "status") of a user's
// book changed at `at` (unix ms, the server's clock), unless a later change
// is recorded already: then it returns false, and the older change loses.
// One statement, so two changes racing can't both win.
func claimMarkChange(ex execer, userID int64, uuid, field string, at int64) (bool, error) {
	res, err := ex.Exec(`INSERT INTO mark_changes (user_id, book_uuid, field, changed_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id, book_uuid, field) DO UPDATE SET changed_at = excluded.changed_at
		WHERE excluded.changed_at >= mark_changes.changed_at`, userID, uuid, field, at)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// maxChangeAge bounds age_ms: a device offline longer than this is treated as
// if its change were made that long ago.
const maxChangeAge = 365 * 24 * time.Hour

// changeTime is when a change was made, on the server's clock. A device
// sending one it kept while offline says how long ago it was made (age_ms,
// measured by its own clock between the change and the send), so devices'
// clocks needn't agree. No age: made just now.
func changeTime(ageMS *int64) int64 {
	now := nowMilli()
	if ageMS == nil || *ageMS <= 0 {
		return now
	}
	return now - min(*ageMS, maxChangeAge.Milliseconds())
}

// isFavorite reports whether a user has favorited a book.
func isFavorite(userID int64, uuid string) bool {
	var one int
	return appDB.QueryRow(`SELECT 1 FROM favorites WHERE user_id = ? AND book_uuid = ?`, userID, uuid).Scan(&one) == nil
}

// setFavoriteHandler: PUT /api/me/books/{uuid}/favorite {favorite, age_ms?}.
// A change older than the last one recorded (made offline, sent later) is
// not applied; the answer says so (applied: false) and gives the favorite
// as it stands.
func setFavoriteHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	uuid, ok := requireBookOrMine(w, r)
	if !ok {
		return
	}
	var req struct {
		Favorite bool   `json:"favorite"`
		AgeMS    *int64 `json:"age_ms"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	applied, err := setFavorite(u.ID, uuid, req.Favorite, changeTime(req.AgeMS))
	if err != nil {
		slog.ErrorContext(r.Context(), "set favorite", "err", logsafe.Text(err))
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"favorite": isFavorite(u.ID, uuid), "applied": applied})
}

// setFavorite applies a favorite change made at `at` (unix ms), unless a
// later one is recorded. Whether it applied.
func setFavorite(userID int64, uuid string, on bool, at int64) (bool, error) {
	tx, err := appDB.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if ok, err := claimMarkChange(tx, userID, uuid, "favorite", at); err != nil || !ok {
		return false, err
	}
	if on {
		_, err = tx.Exec(`INSERT OR IGNORE INTO favorites (user_id, book_uuid, created_at) VALUES (?, ?, ?)`, userID, uuid, nowUnix())
	} else {
		_, err = tx.Exec(`DELETE FROM favorites WHERE user_id = ? AND book_uuid = ?`, userID, uuid)
	}
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}

var errBadStatus = errors.New(`status must be "", "wanted", "reading", "paused", "finished" or "dropped"`)

// readingStatuses: the statuses a book can have (reading_status). Paused and
// Dropped are Hardcover's Paused and Did Not Finish.
var readingStatuses = map[string]bool{"wanted": true, "reading": true, "paused": true, "finished": true, "dropped": true}

func validStatus(status string) bool { return status == "" || readingStatuses[status] }

// autoRank orders statuses for automatic changes (from reading): they only
// move a book forward. Paused ranks with not started, so reading a paused
// book resumes it. Dropped outranks them all: only the user takes a book
// off Dropped, however much of it is read afterwards.
var autoRank = map[string]int{"": 0, "wanted": 0, "paused": 0, "reading": 1, "finished": 2, "dropped": 3}

// setStatus records a status. Manual changes always apply. Automatic ones
// (from reader progress) only move forward: none, wanted or paused →
// reading → finished (autoRank), never off Dropped, and never override a
// status the user chose themselves for that stage. Starting a wanted book
// takes it off Saved; reading a paused one resumes it.
//
// Every change is recorded as made now (mark_changes), so a manual change
// made earlier on a device that was offline doesn't undo it (setManualStatus).
func setStatus(userID int64, uuid, status, source string) error {
	if !validStatus(status) {
		return errBadStatus
	}
	if source == "manual" {
		_, err := setManualStatus(userID, uuid, status, nowMilli())
		return err
	}
	return setAutoStatus(userID, uuid, status, true)
}

// setAutoStatus is setStatus's automatic change; hardcover: whether it goes
// to Hardcover too (not for reading a comic: noteReading, progress.go).
func setAutoStatus(userID int64, uuid, status string, hardcover bool) error {
	if !validStatus(status) {
		return errBadStatus
	}
	cur, _ := readStatus(userID, uuid)
	if autoRank[status] <= autoRank[cur] {
		// Not an advance. Still bump "reading" so recently read books sort first.
		if status == "reading" && cur == "reading" {
			_, _ = appDB.Exec(`UPDATE reading_status SET updated_at = ? WHERE user_id = ? AND book_uuid = ?`, nowUnix(), userID, uuid)
		}
		return nil
	}
	_, err := appDB.Exec(`INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at) VALUES (?, ?, ?, 'auto', ?)
		ON CONFLICT(user_id, book_uuid) DO UPDATE SET status = excluded.status, source = 'auto', updated_at = excluded.updated_at,
			position = CASE WHEN status = excluded.status THEN position END`,
		userID, uuid, status, nowUnix())
	if err != nil {
		return err
	}
	if err := recordStatusEvents(appDB, userID, uuid, cur, status); err != nil {
		return err
	}
	if _, err = claimMarkChange(appDB, userID, uuid, "status", nowMilli()); err != nil {
		return err
	}
	if hardcover {
		hcSync.Status(userID, uuid, status) // internal/hardcoversync/sync.go
	}
	return nil
}

// setManualStatus applies a status the user chose at `at` (unix ms), unless
// a later change is recorded (made elsewhere meanwhile). Whether it applied.
func setManualStatus(userID int64, uuid, status string, at int64) (bool, error) {
	if !validStatus(status) {
		return false, errBadStatus
	}
	tx, err := appDB.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if ok, err := claimMarkChange(tx, userID, uuid, "status", at); err != nil || !ok {
		return false, err
	}
	var cur string
	_ = tx.QueryRow(`SELECT status FROM reading_status WHERE user_id = ? AND book_uuid = ?`, userID, uuid).Scan(&cur)
	if err := recordStatusEvents(tx, userID, uuid, cur, status); err != nil {
		return false, err
	}
	if status == "" {
		_, err = tx.Exec(`DELETE FROM reading_status WHERE user_id = ? AND book_uuid = ?`, userID, uuid)
	} else {
		_, err = tx.Exec(`INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at) VALUES (?, ?, ?, 'manual', ?)
			ON CONFLICT(user_id, book_uuid) DO UPDATE SET status = excluded.status, source = 'manual', updated_at = excluded.updated_at,
				position = CASE WHEN status = excluded.status THEN position END`,
			userID, uuid, status, nowUnix())
	}
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	hcSync.Status(userID, uuid, status) // internal/hardcoversync/sync.go
	return true, nil
}

func setStatusHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	uuid := r.PathValue("uuid")
	// A book not in the library yet (a placeholder) can be Saved, or not:
	// nothing else (notifications.go). One the user brought from another
	// server (their own placeholder) keeps any status: they read it there.
	placeholder := uuid != "" && !bookExists(uuid) && placeholderByUUID(uuid) != nil
	if !placeholder {
		var ok bool
		if uuid, ok = requireBookOrMine(w, r); !ok {
			return
		}
	}
	var req struct {
		Status string `json:"status"`
		AgeMS  *int64 `json:"age_ms"` // a change kept offline: how long ago it was made (changeTime)
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	req.Status = strings.TrimSpace(req.Status)
	if placeholder && req.Status != "" && req.Status != "wanted" {
		http.Error(w, "this book isn't in the library yet: it can only be saved", http.StatusBadRequest)
		return
	}
	applied, err := setManualStatus(u.ID, uuid, req.Status, changeTime(req.AgeMS))
	if err != nil {
		if errors.Is(err, errBadStatus) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		slog.ErrorContext(r.Context(), "set status", "err", logsafe.Text(err))
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	// As it stands: a change older than the last one recorded isn't applied.
	status, source := readStatus(u.ID, uuid)
	writeJSON(w, http.StatusOK, map[string]any{"status": status, "status_source": source, "applied": applied})
}

// BookUserActionsData feeds the per-user controls fragment under a book's
// read/download buttons.
type BookUserActionsData struct {
	UUID         string
	SignedIn     bool
	Next         string
	Favorite     bool
	Status       string
	StatusSource string
	Rating       int    // the user's own rating, 1–10; 0: none (user_rating.go)
	Progress     string // where the user is, e.g. "Page 5 of 25 · synced 2 minutes ago" (bookprogress.go)
	// How far through each format they are (0..100), for the Read buttons'
	// bars (user.ts paints them); formats never opened are left out.
	FormatProgress map[string]int
	Shelves        []shelfMark
	OnShelves      int
	// Hardcover: whether the book is sent to the user's Hardcover account
	// (internal/hardcoversync/sync.go); nil when they haven't linked one.
	Hardcover *bookHardcover
}

type bookHardcover struct {
	Shared bool // this book is sent: chosen, or every book is and it wasn't left out
	All    bool // every book is shared
}

// bookUserActionsHandler: GET /book/me/{uuid} — the favorite / status /
// shelves controls as HTML, loaded (with a throbber) after the book page.
// Always 200: signed-out visitors get a sign-in hint, so a loading spinner
// is never left stuck on an error response.
func bookUserActionsHandler(w http.ResponseWriter, r *http.Request) {
	uuid := r.PathValue("uuid")
	data := BookUserActionsData{UUID: uuid, Next: "/book/get/" + uuid} // html/template escapes it for the URL
	if u := currentUser(r); u != nil {
		data.SignedIn = true
		var one int
		data.Favorite = appDB.QueryRow(`SELECT 1 FROM favorites WHERE user_id = ? AND book_uuid = ?`, u.ID, uuid).Scan(&one) == nil
		data.Status, data.StatusSource = readStatus(u.ID, uuid)
		data.Rating = userRating(u.ID, uuid)
		if p, ok := latestProgress(u.ID, uuid)[uuid]; ok {
			data.Progress = progressNote(uuid, p, time.Now())
		}
		data.FormatProgress = formatProgress(u.ID, uuid)
		// Not for a book of theirs this library doesn't have (user_placeholders.go).
		if hardcoverSyncEnabled() && hcSync.HasLink(u.ID) && !isUserPlaceholderOf(u, uuid) { // broken too: its status says so
			data.Hardcover = &bookHardcover{Shared: hcSync.Shared(u.ID, uuid), All: hcSync.LoadShare(u.ID).All}
		}
		data.Shelves = shelfMarks(u, uuid)
		for _, s := range data.Shelves {
			if s.Has {
				data.OnShelves++
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	logErr(templates.ExecuteTemplate(w, "book-user-actions", data), "render book user actions")
}
