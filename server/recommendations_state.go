package main

// The user's side of "Recommended for you" (recommend.go):
//
//   - Not interested: PUT /api/me/books/{uuid}/not-interested
//     {"not_interested": bool}. The book never comes up in the user's
//     recommendations again, until they take it back: at once on its card,
//     or later on /me/not-interested, which lists them all.
//   - The row stays the same from load to load: it's kept as last shown
//     (rec_state.shown). A book that can't stay (marked since, hidden, or
//     gone from the library) is replaced where it was by the next of the
//     ranked list, so marking one doesn't change the others, though the
//     marks change the ranking. The list's randomness comes from a seed
//     kept for the user, and fills come from the page they're on.
//   - POST /api/me/recommended/next: a new row from the next page, and
//     after the last back to the first with a new seed.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

// recPickSlack: books looked at past those a row needs, for ones that
// keep it within the author cap.
const recPickSlack = 4 * recRowMax

// recShown: a book of the row as last shown, and why it was there.
type recShown struct {
	UUID    string `json:"u"`
	Kind    string `json:"k"`
	Because string `json:"b,omitempty"`
}

// recState: the user's seed, page and row as last shown (their id, the
// first page and no row until they first see one).
func recState(u *User) (seed uint64, page int, shown []recShown, err error) {
	var s int64
	var row sql.NullString
	err = appDB.QueryRow(`SELECT seed, page, shown FROM rec_state WHERE user_id = ?`, u.ID).Scan(&s, &page, &row)
	if errors.Is(err, sql.ErrNoRows) {
		return uint64(u.ID), 0, nil, nil
	}
	if err != nil {
		return 0, 0, nil, err
	}
	if row.Valid {
		shown = []recShown{}
		_ = json.Unmarshal([]byte(row.String), &shown) // unreadable: a fresh row
	}
	return uint64(s), page, shown, nil
}

func saveRecState(u *User, seed uint64, page int, recs []recBook) error {
	row := make([]recShown, len(recs))
	for i, r := range recs {
		row[i] = recShown{r.Book.UUID, r.Kind, r.Because}
	}
	js, err := json.Marshal(row)
	if err != nil {
		return err
	}
	_, err = appDB.Exec(`INSERT INTO rec_state (user_id, seed, page, shown) VALUES (?, ?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET seed = excluded.seed, page = excluded.page, shown = excluded.shown`,
		u.ID, int64(seed), page, string(js))
	return err
}

// notInterested: the books the user said they aren't interested in.
func notInterested(u *User) (map[string]bool, error) {
	uuids, err := scanStrings(appDB.Query(`SELECT book_uuid FROM not_interested WHERE user_id = ?`, u.ID))
	out := make(map[string]bool, len(uuids))
	for _, id := range uuids {
		out[id] = true
	}
	return out, err
}

// stillRecommended: whether a book of the row as shown can stay: in the
// library, not hidden, and not marked since (a next in series may be on
// the want-to-read list, as recommend allows).
func stillRecommended(c *catalog, s recShown, m readingMarks, hide map[string]bool) (catalogBook, bool) {
	b, ok := c.lookup(s.UUID)
	if !ok || hide[s.UUID] {
		return b, false
	}
	_, reading := m.Reading[s.UUID]
	if reading || slices.Contains(m.Finished, s.UUID) || slices.Contains(m.Paused, s.UUID) ||
		slices.Contains(m.Dropped, s.UUID) || slices.Contains(m.Favorites, s.UUID) {
		return b, false
	}
	return b, s.Kind == "series" || !slices.Contains(m.Wanted, s.UUID)
}

// settleRow: the row as shown, with each book that can't stay replaced
// where it was by the next of the list (from the page the user is on) not
// already in it, and topped up to a full row. changed: it isn't the row
// as shown.
func settleRow(c *catalog, shown []recShown, l recList, page int, m readingMarks, hide map[string]bool) (row []recBook, changed bool) {
	row = make([]recBook, len(shown))
	in := map[string]bool{}
	gaps := 0
	for i, s := range shown {
		if b, ok := stillRecommended(c, s, m, hide); ok {
			row[i] = recBook{Book: b.Book, Kind: s.Kind, Because: s.Because}
			in[s.UUID] = true
		} else {
			gaps++
		}
	}
	need := gaps + max(0, recRowMax-len(shown))
	var fill []recBook
	if n := l.len(); n > 0 && need > 0 {
		// The kept books' authors count toward the row's author cap.
		counts := rowAuthors{}
		for i := range row {
			if row[i].Book.UUID != "" && l.ix != nil {
				if at, ok := c.byUUID[row[i].Book.UUID]; ok {
					counts.add(l.ix.authorKeys(&c.books[at]))
				}
			}
		}
		from := (max(0, page) * recRowMax) % n
		var order []int
		for k := 0; k < n && len(order) < need+recPickSlack; k++ {
			i := (from + k) % n
			if u := l.uuid(i); !in[u] {
				in[u] = true
				order = append(order, i)
			}
		}
		for _, i := range l.pick(order, need, counts) {
			fill = append(fill, l.at(i))
		}
	}
	out := []recBook{}
	for i := range row {
		switch {
		case row[i].Book.UUID != "":
			out = append(out, row[i])
		case len(fill) > 0:
			out, fill = append(out, fill[0]), fill[1:]
		}
	}
	out = append(out, fill...)
	return out, gaps > 0 || len(out) != len(shown)
}

// userRecommend: the user's row, and their tags. The row stays as it was
// last shown, but for books that can't stay: each is replaced in its place.
func userRecommend(u *User, marks readingMarks) (recs []recBook, tags []string, rows []becauseRow, err error) {
	seed, page, shown, err := recState(u)
	if err != nil {
		return nil, nil, nil, err
	}
	hide, err := recHide(u, marks) // series_pins.go: not interested, and On Deck
	if err != nil {
		return nil, nil, nil, err
	}
	favs, err := userRecFavs(u) // aggregate_favorites.go
	if err != nil {
		return nil, nil, nil, err
	}
	l, tags := rankRecs(marks, favs, hide, rand.New(rand.NewPCG(seed, 0)))
	changed := true
	if shown == nil {
		recs = l.page(page)
	} else {
		recs, changed = settleRow(l.cat, shown, l, page, marks, hide)
	}
	if changed {
		err = saveRecState(u, seed, page, recs)
	}
	go warmThumbs(l.pageUUIDs(page + 1)...) // what Next shows
	// "Because you read X": from a finished book, a new one each day;
	// none of the row's books.
	finished := map[string]bool{}
	for _, uuid := range marks.Finished {
		finished[uuid] = true
	}
	inRow := map[string]bool{}
	for _, r := range recs {
		inRow[r.Book.UUID] = true
	}
	day := uint64(time.Now().Unix() / 86400)
	rows = l.becauseRows(finished, inRow, rand.New(rand.NewPCG(uint64(u.ID), day)))
	return recs, tags, rows, err
}

type recNextAnswer struct {
	Recommended []recBook `json:"recommended"`
}

// recNextHandler: the next page of the list, leaving out what's on screen
// where the list is long enough to.
func recNextHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	marks, _, err := userReading(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	seed, page, shown, err := recState(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	hide, err := recHide(u, marks)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	favs, err := userRecFavs(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	l, _ := rankRecs(marks, favs, hide, rand.New(rand.NewPCG(seed, 0)))
	page++
	if page >= l.pages() {
		// Past the last page: the first again, ranked with new randomness.
		page, seed = 0, rand.Uint64()>>1 // fits SQLite's signed integer
		l, _ = rankRecs(marks, favs, hide, rand.New(rand.NewPCG(seed, 0)))
	}
	// A blank row filled from the page: what was on screen comes last.
	onScreen := map[string]bool{}
	for _, s := range shown {
		onScreen[s.UUID] = true
	}
	// Those not on screen first, then those that are; no author over the
	// row's cap where the list allows (pick).
	var order, later []int
	for k := 0; k < l.len() && len(order) < recRowMax+recPickSlack; k++ {
		i := (page*recRowMax + k) % l.len()
		if onScreen[l.uuid(i)] {
			later = append(later, i)
			continue
		}
		order = append(order, i)
	}
	counts := rowAuthors{}
	picked := l.pick(order, recRowMax, counts)
	picked = append(picked, l.pick(later, recRowMax-len(picked), counts)...)
	recs := []recBook{}
	for _, i := range picked {
		recs = append(recs, l.at(i))
	}
	if err := saveRecState(u, seed, page, recs); err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, recNextAnswer{Recommended: recs})
	go warmThumbs(l.pageUUIDs(page + 1)...) // what Next shows after this
}

// hiddenBook is a book on /me/not-interested.
type hiddenBook struct {
	Book
	Since string // the day it was hidden, "2 Jan 2006"
}

// hiddenBooks: the books u isn't interested in, last hidden first. Ones no
// longer in the library are left out: there's nothing to recommend.
func hiddenBooks(u *User) ([]hiddenBook, error) {
	rows, err := appDB.Query(`SELECT book_uuid, created_at FROM not_interested WHERE user_id = ? ORDER BY created_at DESC, book_uuid`, u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var uuids []string
	at := map[string]int64{}
	for rows.Next() {
		var id string
		var t int64
		if err := rows.Scan(&id, &t); err != nil {
			return nil, err
		}
		uuids = append(uuids, id)
		at[id] = t
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	books, err := booksByUUIDsFor(u, uuids)
	if err != nil {
		return nil, err
	}
	out := make([]hiddenBook, len(books))
	for i, b := range books {
		out[i] = hiddenBook{b, time.Unix(at[b.UUID], 0).Format("2 Jan 2006")}
	}
	return out, nil
}

// notInterestedPage serves /me/not-interested: the books the user hid from
// their recommendations, each with Undo (web/not-interested.ts).
func notInterestedPage(w http.ResponseWriter, r *http.Request) {
	books, err := hiddenBooks(currentUser(r))
	if err != nil {
		slog.ErrorContext(r.Context(), "not interested", "err", logsafe.Text(err))
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	logErr(templates.ExecuteTemplate(w, "not-interested.html", map[string]any{"Title": SiteTitle, "Books": books}), "render not-interested")
}

func setNotInterestedHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var req struct {
		NotInterested bool `json:"not_interested"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	uuid := r.PathValue("uuid")
	if req.NotInterested { // taking it back works for a book that's gone since
		if _, ok := requireBook(w, r); !ok {
			return
		}
	}
	var err error
	if req.NotInterested {
		_, err = appDB.Exec(`INSERT OR IGNORE INTO not_interested (user_id, book_uuid, created_at) VALUES (?, ?, ?)`, u.ID, uuid, nowUnix())
	} else {
		_, err = appDB.Exec(`DELETE FROM not_interested WHERE user_id = ? AND book_uuid = ?`, u.ID, uuid)
	}
	if err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"not_interested": req.NotInterested})
}
