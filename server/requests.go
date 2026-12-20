package main

// Requests for books the library doesn't have (contributions.go has the
// rules shared with reports and suggestions). A request is one of the
// user's own placeholders (user_placeholders.go) with origin "request",
// plus their note (user_placeholder_requests), and Saved: so it's in their
// Saved list as their own "Not in this library" card, private to them,
// never a global placeholder in anyone else's grid, and it fills itself
// when the library gets the book (resolveUserPlaceholdersFor).
//
// Editors and admins see requests on /review, grouped across users as
// admins see users' placeholders (userPlaceholderGroups), but only their
// request members: who asked and their note, none of anyone's reading, and
// none of the books users brought from another server (those stay
// admins', on /missing). On a group they can
//
//   - fill it with a library book (a copy already here under another
//     entry): POST /api/review/requests/fill {key, book_uuid};
//   - make it a global placeholder, listed as coming for everyone, to which
//     files can then be added (its page's Add files): …/promote {key};
//   - decline it, with a reply: …/decline {key, reply}; each requester's
//     request (and its Saved status) goes.
//
// Each is in the edit log, and each requester is told.
//
// Routes:
//   GET    /me/requests/new                     the form (request-new.html, web/request-new.ts)
//   POST   /api/me/requests                     {title, authors, series, series_index, isbn, note}
//   GET    /api/review/requests                 the groups
//   POST   /api/review/requests/{fill,promote,decline}

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/iotku/CalibreFast/pkg/isbn"
	"github.com/iotku/CalibreFast/pkg/logsafe"
)

const (
	// requestOrigin: a user placeholder that's a request.
	requestOrigin = "request"
	// logKindRequest: a request declined (target: the requested title's
	// group key). Not undone from the log: the requests are gone.
	logKindRequest = "request"
)

// bookRequest: one of a user's requests, as they see it.
type bookRequest struct {
	UUID      string   `json:"uuid"`
	Title     string   `json:"title"`
	Authors   string   `json:"authors"`
	Series    string   `json:"series,omitempty"`
	Number    string   `json:"number,omitempty"`
	ISBNs     []string `json:"isbns,omitempty"`
	Note      string   `json:"note"`
	CreatedAt int64    `json:"created_at"`
	Href      string   `json:"href"`
}

// requestNotes: each request's note and date, by user and uuid.
func requestNotes(userID int64) (map[int64]map[string]bookRequest, error) {
	q := `SELECT user_id, uuid, note, created_at FROM user_placeholder_requests`
	var args []any
	if userID != 0 {
		q += ` WHERE user_id = ?`
		args = append(args, userID)
	}
	rows, err := appDB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[string]bookRequest{}
	for rows.Next() {
		var uid int64
		var r bookRequest
		if err := rows.Scan(&uid, &r.UUID, &r.Note, &r.CreatedAt); err != nil {
			return nil, err
		}
		if out[uid] == nil {
			out[uid] = map[string]bookRequest{}
		}
		out[uid][r.UUID] = r
	}
	return out, rows.Err()
}

// userRequests: userID's open requests, newest first.
func userRequests(userID int64) ([]bookRequest, error) {
	notes, err := requestNotes(userID)
	if err != nil {
		return nil, err
	}
	out := []bookRequest{}
	for _, p := range userPlaceholders(userID) {
		if p.Origin != requestOrigin {
			continue
		}
		r := notes[userID][p.UUID]
		r.UUID, r.Title, r.Authors, r.Series, r.Number, r.ISBNs, r.Href = p.UUID, p.Meta.Title, p.authors(), p.Meta.Series, p.number(), p.Meta.ISBNs, p.href()
		if r.CreatedAt == 0 {
			r.CreatedAt = p.CreatedAt
		}
		out = append(out, r)
	}
	slicesSortByCreated(out)
	return out, nil
}

func slicesSortByCreated(rs []bookRequest) {
	for i := 1; i < len(rs); i++ { // few: insertion sort, newest first
		for j := i; j > 0 && rs[j].CreatedAt > rs[j-1].CreatedAt; j-- {
			rs[j], rs[j-1] = rs[j-1], rs[j]
		}
	}
}

// newRequestUUID: a uuid for a request, in the form books' uuids take.
func newRequestUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// GET /me/requests/new
func requestNewPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	logErr(templates.ExecuteTemplate(w, "request-new.html", map[string]any{
		"Title": SiteTitle,
		"Query": cleanUPText(r.URL.Query().Get("q"), 500), // from search: the title to start with
	}), "render request-new")
}

// POST /api/me/requests
func requestCreateHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var req struct {
		Title       string   `json:"title"`
		Authors     []string `json:"authors"`
		Series      string   `json:"series"`
		SeriesIndex string   `json:"series_index"`
		ISBN        string   `json:"isbn"`
		Note        string   `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	meta := userPlaceholderMeta{
		Title:   cleanUPText(req.Title, 500),
		Authors: cleanUPList(req.Authors, 200, 20, func(s string) string { return cleanUPText(s, 200) }),
		Series:  cleanUPText(req.Series, 200),
	}
	if meta.Title == "" {
		http.Error(w, "Give the book's title.", http.StatusBadRequest)
		return
	}
	if s := strings.TrimSpace(req.SeriesIndex); s != "" && meta.Series != "" {
		n, err := strconv.ParseFloat(s, 64)
		if err != nil || n < 0 || n > 100000 {
			http.Error(w, "The number in the series should be a number, like 2 or 2.5.", http.StatusBadRequest)
			return
		}
		meta.SeriesIndex = n
	}
	if s := strings.TrimSpace(req.ISBN); s != "" {
		n := isbn.Normalize(s)
		if n == "" {
			http.Error(w, "That ISBN isn't valid: check its digits.", http.StatusBadRequest)
			return
		}
		meta.ISBNs = []string{n}
	}
	// Already here: the book itself, not a request.
	if b, ok := libraryBookFor(meta); ok {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "The library has this book already.", "book": b})
		return
	}
	n := 0
	for _, p := range userPlaceholders(u.ID) {
		if p.Origin == requestOrigin {
			n++
			if userPlaceholderTitleMatch(p, meta.Title, meta.Authors) || sharesISBN(p.Meta.ISBNs, meta.ISBNs) {
				http.Error(w, "You've asked for this book already.", http.StatusConflict)
				return
			}
		}
	}
	if n >= requestsOpenMax {
		http.Error(w, "You have as many open requests as one person may: withdraw one to ask for another.", http.StatusTooManyRequests)
		return
	}
	note := cleanUPText(req.Note, contributionNoteMax)

	uuid := newRequestUUID()
	tx, err := appDB.Begin()
	if err != nil {
		http.Error(w, "save failed", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if err := takeContribution(tx, u.ID); err != nil {
		if err == errContributionLimit {
			http.Error(w, err.Error(), http.StatusTooManyRequests)
			return
		}
		http.Error(w, "save failed", http.StatusInternalServerError)
		return
	}
	now := nowUnix()
	_, err = saveUserPlaceholder(tx, u.ID, uuid, meta, requestOrigin)
	if err == nil {
		_, err = tx.Exec(`INSERT INTO user_placeholder_requests (user_id, uuid, note, created_at) VALUES (?, ?, ?, ?)`, u.ID, uuid, note, now)
	}
	if err == nil {
		// Saved: in their Saved list, and Saved books are what arrivals
		// are told of.
		_, err = tx.Exec(`INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at) VALUES (?, ?, 'wanted', 'manual', ?)
			ON CONFLICT (user_id, book_uuid) DO NOTHING`, u.ID, uuid, now)
	}
	if err == nil {
		err = tx.Commit()
	}
	userPlaceholdersChanged()
	if err != nil {
		slog.ErrorContext(r.Context(), "request: save", "err", logsafe.Text(err))
		http.Error(w, "save failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"uuid": uuid, "href": "/me/missing/" + uuid})
}

// sharesISBN: a and b have an ISBN in common.
func sharesISBN(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

// libraryBookFor: a library book m names: one with its ISBN, or its title by
// one of its authors (as auto-fill would match it). From the catalog.
func libraryBookFor(m userPlaceholderMeta) (contributionBook, bool) {
	cat := currentCatalog()
	for i := range cat.books {
		b := &cat.books[i]
		if b.Removed {
			continue
		}
		hit := false
		for _, n := range b.ISBNs {
			if sharesISBN([]string{isbn.Normalize(n)}, m.ISBNs) {
				hit = true
				break
			}
		}
		if !hit && len(m.Authors) > 0 && titleAuthorMatch(m.Title, m.Authors, b.Title, splitAuthors(b.Authors)) {
			hit = true
		}
		if hit {
			return bookForContribution(b.UUID), true
		}
	}
	return contributionBook{}, false
}

// ---------------------------------------------------------------------------
// The staff's view
// ---------------------------------------------------------------------------

type requester struct {
	User      string `json:"user"`
	Note      string `json:"note"`
	CreatedAt int64  `json:"created_at"`
}

// requestGroup: one book asked for, by everyone who asked.
type requestGroup struct {
	Key        string      `json:"key"`
	Title      string      `json:"title"`
	Authors    string      `json:"authors"`
	Series     string      `json:"series,omitempty"`
	Number     string      `json:"number,omitempty"`
	ISBNs      []string    `json:"isbns,omitempty"`
	Requesters []requester `json:"requesters"`
	First      int64       `json:"first"` // when it was first asked for
	group      *userPHGroup
}

// requestGroups: every group of users' placeholders with a request in it,
// with only its request members (the rest is admins', on /missing),
// oldest request first.
func requestGroups() ([]requestGroup, error) {
	gs, err := userPlaceholderGroups()
	if err != nil {
		return nil, err
	}
	notes, err := requestNotes(0)
	if err != nil {
		return nil, err
	}
	out := []requestGroup{}
	for i := range gs {
		g := requestsOnly(&gs[i])
		if g == nil {
			continue
		}
		rg := requestGroup{Key: g.Key, Title: g.Title, Authors: g.Authors, Series: g.Series, Number: g.Number, ISBNs: g.ISBNs, group: g}
		for _, m := range g.Members {
			n := notes[m.UserID][m.UUID]
			if n.CreatedAt == 0 {
				n.CreatedAt = m.p.CreatedAt
			}
			rg.Requesters = append(rg.Requesters, requester{User: m.Username, Note: n.Note, CreatedAt: n.CreatedAt})
			if rg.First == 0 || n.CreatedAt < rg.First {
				rg.First = n.CreatedAt
			}
		}
		out = append(out, rg)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].First < out[j-1].First; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

// requestsOnly: g with only its request members, shown as the first of
// them; nil when it has none.
func requestsOnly(g *userPHGroup) *userPHGroup {
	var members []userPHMember
	for _, m := range g.Members {
		if m.Origin == requestOrigin {
			members = append(members, m)
		}
	}
	if len(members) == 0 {
		return nil
	}
	out := *g
	out.Members = members
	first := members[0].p
	out.Title, out.Authors = first.Meta.Title, first.authors()
	return &out
}

// GET /api/review/requests
func reviewRequestsHandler(w http.ResponseWriter, r *http.Request) {
	gs, err := requestGroups()
	if err != nil {
		slog.ErrorContext(r.Context(), "requests", "err", logsafe.Text(err))
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, gs)
}

// requestGroupFromRequest decodes the body into req and finds its group
// (request members only); nil, with the answer written, when there's none.
func requestGroupFromRequest(w http.ResponseWriter, r *http.Request, req any, key func() string) *userPHGroup {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return nil
	}
	g, err := userPlaceholderGroup(key())
	if err != nil {
		slog.ErrorContext(r.Context(), "requests", "err", logsafe.Text(err))
		http.Error(w, "could not read them", http.StatusInternalServerError)
		return nil
	}
	if g != nil {
		g = requestsOnly(g)
	}
	if g == nil {
		http.Error(w, "No such request: it may have been filled or withdrawn already. Reload the page.", http.StatusNotFound)
		return nil
	}
	return g
}

// fillRequests fills each request in g with to (a library book, or a
// global placeholder when toPlaceholder), telling each requester with a
// notification of kind; logged as by. How many it filled.
func fillRequests(g *userPHGroup, to, title, authors, kind string, by *User) (int, error) {
	event, err := addEvent(appDB, notificationEvent{Kind: kind, BookUUID: to, Title: title, Authors: authors})
	if err != nil {
		return 0, err
	}
	var filled []userPHLogMember
	var ferr error
	for _, m := range g.Members {
		if m.UUID == to {
			continue
		}
		err := fillUserPlaceholderNotify(m.UserID, m.UUID, to, false, event)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			ferr = err
			break
		}
		filled = append(filled, userPHLogMember{UserID: m.UserID, Username: m.Username, UUID: m.UUID})
	}
	if len(filled) > 0 {
		logEdit(by, "fill book requests", logKindUserPlaceholder, to, title, filled, map[string]string{"book_uuid": to})
	}
	return len(filled), ferr
}

// POST /api/review/requests/fill {key, book_uuid} (requireReviewer): the
// book asked for is this library book.
func reviewRequestFillHandler(w http.ResponseWriter, r *http.Request) {
	var req userPHAction
	g := requestGroupFromRequest(w, r, &req, func() string { return req.Key })
	if g == nil {
		return
	}
	to := strings.TrimSpace(req.BookUUID)
	if len(to) > 64 || !bookExists(to) {
		http.Error(w, "Choose a book in the library.", http.StatusBadRequest)
		return
	}
	b := bookForContribution(to)
	n, err := fillRequests(g, to, b.Title, b.Authors, notifyRequestFilled, currentUser(r))
	if err != nil {
		slog.ErrorContext(r.Context(), "fill requests", "err", logsafe.Text(err))
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"filled": n, "href": bookHref(to)})
}

// POST /api/review/requests/promote {key} (requireReviewer; as with POST
// /api/admin/user-placeholders/promote, no library file changes): a global
// placeholder made from the request, and the requests moved to it: their
// Saved status follows it, and they're told when the book arrives.
func reviewRequestPromoteHandler(w http.ResponseWriter, r *http.Request) {
	var req userPHAction
	g := requestGroupFromRequest(w, r, &req, func() string { return req.Key })
	if g == nil {
		return
	}
	m, err := cleanPlaceholderMeta(userPHPlaceholderMeta(g))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	by := currentUser(r)
	p := &placeholder{Meta: m}
	if err := savePlaceholder(p, by); err != nil {
		slog.ErrorContext(r.Context(), "placeholder", "err", logsafe.Text(err))
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	logEdit(by, "add placeholder", logKindPlaceholder, p.UUID, p.Meta.Title, nil, snapPlaceholder(p))
	n, err := fillRequests(g, p.UUID, p.Meta.Title, p.authors(), notifyRequestListed, by)
	if err != nil {
		slog.ErrorContext(r.Context(), "fill requests", "err", logsafe.Text(err))
		http.Error(w, "The placeholder was made, but the requests couldn't all be moved to it.", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"filled": n, "uuid": p.UUID, "href": p.href()})
}

// POST /api/review/requests/decline {key, reply} (requireReviewer): every
// request in the group goes, with its Saved status (that's all a request
// holds: deleteUserPlaceholder), and each requester is told, with the reply.
func reviewRequestDeclineHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key   string `json:"key"`
		Reply string `json:"reply"`
	}
	g := requestGroupFromRequest(w, r, &req, func() string { return req.Key })
	if g == nil {
		return
	}
	reply := cleanUPText(req.Reply, contributionReplyMax)
	by := currentUser(r)
	var declined []userPHLogMember
	for _, m := range g.Members {
		err := deleteUserPlaceholder(m.UserID, m.UUID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			slog.ErrorContext(r.Context(), "decline requests", "err", logsafe.Text(err))
			break
		}
		declined = append(declined, userPHLogMember{UserID: m.UserID, Username: m.Username, UUID: m.UUID})
		notifyContributor(m.UserID, notifyRequestDeclined, m.p.Meta.Title, m.p.authors(), reply)
	}
	if len(declined) == 0 {
		http.Error(w, "No such request: it may have been filled or withdrawn already. Reload the page.", http.StatusNotFound)
		return
	}
	logEdit(by, "decline book requests", logKindRequest, g.Key, g.Title, declined, map[string]string{"reply": reply})
	writeJSON(w, http.StatusOK, map[string]any{"declined": len(declined)})
}

// requestRef: one reader's request, by its user placeholder's key, as a
// waiting import remembers it (pendingImport.Requests).
type requestRef struct {
	UserID int64  `json:"user_id"`
	UUID   string `json:"uuid"`
}

// fillRequestRefs fills the requests refs that are still open with the
// library book to (added from files uploaded for them), tells each reader
// (request_filled) and logs it. One withdrawn or filled meanwhile is
// skipped. Failures are logged: the book is in either way.
func fillRequestRefs(refs []requestRef, to, title, authors string, by *User) {
	ev, err := addEvent(appDB, notificationEvent{Kind: notifyRequestFilled, BookUUID: to, Title: title, Authors: authors})
	if err != nil {
		slog.Error("requests: fill", "err", logsafe.Text(err))
		return
	}
	ids := make([]int64, 0, len(refs))
	for _, ref := range refs {
		ids = append(ids, ref.UserID)
	}
	names := usernamesByID(ids)
	var filled []userPHLogMember
	for _, ref := range refs {
		if ref.UUID == to {
			continue
		}
		if p := userPlaceholder(ref.UserID, ref.UUID); p == nil || p.Origin != requestOrigin {
			continue // withdrawn, declined or filled already
		}
		err := fillUserPlaceholderNotify(ref.UserID, ref.UUID, to, false, ev)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			slog.Error("requests: fill", "uuid", logsafe.Text(ref.UUID), "err", logsafe.Text(err))
			continue
		}
		filled = append(filled, userPHLogMember{UserID: ref.UserID, Username: names[ref.UserID], UUID: ref.UUID})
	}
	if len(filled) > 0 {
		logEdit(by, "fill book requests", logKindUserPlaceholder, to, title, filled, map[string]string{"book_uuid": to})
	}
}

// POST /api/review/requests/{key}/files (multipart "files", or a chunked
// upload's JSON): the book's files for a group of requests. They wait in
// the import queue with what the readers asked for as the metadata; adding
// the book fills the requests. The answer's url is the review page.
func reviewRequestFilesHandler(w http.ResponseWriter, r *http.Request) {
	g, err := userPlaceholderGroup(r.PathValue("key"))
	if err == nil && g != nil {
		g = requestsOnly(g)
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "requests", "err", logsafe.Text(err))
		http.Error(w, "could not read them", http.StatusInternalServerError)
		return
	}
	if g == nil {
		http.Error(w, "No such request: it may have been filled or withdrawn already. Reload the page.", http.StatusNotFound)
		return
	}
	receiveBookFiles(w, r, func(files []stagedBookFile) {
		paths, ok := stagedBookPaths(w, files)
		if !ok {
			return
		}
		it, err := imports.stageForRequests(paths, g)
		if err != nil {
			slog.ErrorContext(r.Context(), "request files", "err", logsafe.Text(err))
			http.Error(w, "couldn't queue the files: "+err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"url": "/import/" + it.ID})
	})
}
