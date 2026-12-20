package main

// What readers send the staff: reports of a poor copy (reports.go),
// suggested metadata (suggestions.go) and requests for books the library
// doesn't have (requests.go). Readers can't change the library: these only
// write the app database, and only an editor's own save, through the
// metadata editor with its edit log and checks, changes a book. So they
// work without -allow-writes, and editors review them without it too
// (requireReviewer); filling a request with files or a book needs it.
//
// Everything a reader sends is attacker-controlled text: cleaned
// (cleanUPText), capped, stored as text and shown with html/template or
// textContent, never as HTML.
//
// Limits: contributionsPerDay submissions per user per UTC day across the
// three kinds (contribution_usage); one open report and one open
// suggestion per user and book, a new one replacing it; at most
// requestsOpenMax open requests per user.
//
// Routes (routes.go, registerContributionRoutes):
//   GET  /review                              the staff's page (review.html, web/review.ts)
//   GET  /me/contributions                    a user's own (me-contributions.html)
//   GET  /api/me/contributions                the same, as JSON
//   POST /api/me/contributions/{kind}/{id}/withdraw, …/restore   withdraw one, and Undo

import (
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

const (
	contributionsPerDay = 30
	requestsOpenMax     = 100
	contributionNoteMax = 2000
	// suggestionDescriptionMax: a suggested description's HTML, in bytes.
	suggestionDescriptionMax = 100 << 10
	contributionReplyMax     = 1000
)

// errContributionLimit: the user sent contributionsPerDay today.
var errContributionLimit = errors.New("you've sent as many suggestions, reports and requests as one person may today: try again tomorrow")

// requireReviewer: editors and admins, for reviewing what readers sent.
// Unlike requireEditor it doesn't need -allow-writes: deciding a report or
// declining a suggestion changes only the app database. Anyone else gets
// the same 404 as an unknown path.
func requireReviewer(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isEditor(currentUser(r)) {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}
}

// takeContribution counts one submission for userID today inside ex, or
// refuses with errContributionLimit when they've sent contributionsPerDay.
func takeContribution(ex execer, userID int64) error {
	day := time.Now().UTC().Unix() / 86400
	res, err := ex.Exec(`INSERT INTO contribution_usage (user_id, day, count) VALUES (?, ?, 1)
		ON CONFLICT (user_id, day) DO UPDATE SET count = count + 1 WHERE count < ?`, userID, day, contributionsPerDay)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errContributionLimit
	}
	// Older days aren't needed: the limit is per day.
	_, err = ex.Exec(`DELETE FROM contribution_usage WHERE user_id = ? AND day < ?`, userID, day-1)
	return err
}

// contributionBook: the book a report or suggestion is about, as lists show it.
type contributionBook struct {
	UUID         string `json:"uuid"`
	Title        string `json:"title"`
	Authors      string `json:"authors"`
	LastModified string `json:"last_modified"`
	// InLibrary: false once it's been removed (or merged into another
	// book whose redirect wasn't followed).
	InLibrary bool     `json:"in_library"`
	Formats   []string `json:"formats,omitempty"`
}

// bookForContribution: uuid as the catalog has it; a removed book keeps
// its uuid and nothing else.
func bookForContribution(uuid string) contributionBook {
	if b, ok := currentCatalog().lookup(uuid); ok && !b.Removed {
		return contributionBook{UUID: uuid, Title: b.Title, Authors: b.Authors, LastModified: b.LastModified, InLibrary: true, Formats: b.Formats}
	}
	return contributionBook{UUID: uuid, Title: "(removed from the library)"}
}

// usernamesByID: the names of ids, for showing who sent what to the staff.
func usernamesByID(ids []int64) map[int64]string {
	out := map[int64]string{}
	if len(ids) == 0 {
		return out
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := appDB.Query(`SELECT id, username FROM users WHERE id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		slog.Error("contributions: usernames", "err", logsafe.Text(err))
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if rows.Scan(&id, &name) == nil {
			out[id] = name
		}
	}
	return out
}

// contributionsMerged repoints reports and suggestions about books merged
// into keep (merge.go, through noteMerged), so they follow the kept book.
func contributionsMerged(ex execer, keep string, others []string) error {
	if len(others) == 0 {
		return nil
	}
	args := append([]any{keep}, toArgs(others)...)
	for _, table := range []string{"book_reports", "book_suggestions"} {
		if _, err := ex.Exec(`UPDATE `+table+` SET book_uuid = ? WHERE book_uuid IN (`+placeholders(len(others))+`)`, args...); err != nil {
			return err
		}
	}
	return nil
}

// reportedFilesChanged marks the open reports about uuid as made before its
// files changed (a file added or replaced: add_format.go and merge.go, both
// through mergeInto; a file restored from the Recycling Bin), so the
// staff can see whether the new copy fixed them. Cover reports wait for
// reportedCoverChanged.
func reportedFilesChanged(uuid string) {
	markReportsChanged(uuid, `reason <> 'cover'`, "files changed")
}

// reportedCoverChanged marks the open cover reports about uuid when it gets
// a new cover (or loses it): coverChanged, which every cover write calls.
func reportedCoverChanged(uuid string) {
	markReportsChanged(uuid, `reason = 'cover'`, "cover changed")
}

// markReportsChanged: files_changed_at on uuid's open reports that match
// which (a fixed condition, never data).
func markReportsChanged(uuid, which, what string) {
	if appDB == nil {
		return
	}
	if _, err := appDB.Exec(`UPDATE book_reports SET files_changed_at = ? WHERE book_uuid = ? AND status IN ('open', 'wanted') AND `+which, nowUnix(), uuid); err != nil {
		slog.Error("reports: "+what, "uuid", logsafe.Text(uuid), "err", logsafe.Text(err))
	}
}

// pendingReviews: how many reports, suggestions and requests wait for the
// staff (/api/me's pending_reviews, for the menu). Indexed counts.
func pendingReviews() int {
	var n int
	err := appDB.QueryRow(`SELECT
		(SELECT COUNT(*) FROM book_reports WHERE status = 'open') +
		(SELECT COUNT(*) FROM book_suggestions WHERE status = 'open') +
		(SELECT COUNT(*) FROM user_placeholder_requests)`).Scan(&n)
	if err != nil {
		slog.Error("contributions: pending", "err", logsafe.Text(err))
	}
	return n
}

// notifyContributor tells userID what became of what they sent (kind one
// of the notify* above). A failure is logged: the decision stands.
func notifyContributor(userID int64, kind, title, authors, outcome string) {
	if userID == 0 {
		return
	}
	tx, err := appDB.Begin()
	if err != nil {
		slog.Error("contributions: notify", "err", logsafe.Text(err))
		return
	}
	defer tx.Rollback()
	ev, err := addEvent(tx, notificationEvent{Kind: kind, Title: title, Authors: authors, Subject: outcome})
	if err == nil {
		err = deliver(tx, userID, ev, false)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		slog.Error("contributions: notify", "kind", kind, "err", logsafe.Text(err))
	}
}

// ---------------------------------------------------------------------------
// A user's own
// ---------------------------------------------------------------------------

// myContributions: everything userID sent that's still kept, newest first.
type myContributions struct {
	Suggestions []bookSuggestion `json:"suggestions"`
	Reports     []bookReport     `json:"reports"`
	Requests    []bookRequest    `json:"requests"`
}

func loadMyContributions(userID int64) (myContributions, error) {
	var out myContributions
	var err error
	if out.Suggestions, err = querySuggestions(`s.user_id = ? ORDER BY s.created_at DESC, s.id DESC LIMIT 200`, userID); err != nil {
		return out, err
	}
	for i := range out.Suggestions {
		out.Suggestions[i] = out.Suggestions[i].asText()
	}
	if out.Reports, err = queryReports(`r.user_id = ? ORDER BY r.created_at DESC, r.id DESC LIMIT 200`, userID); err != nil {
		return out, err
	}
	out.Requests, err = userRequests(userID)
	return out, err
}

// GET /me/contributions
func myContributionsPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	logErr(templates.ExecuteTemplate(w, "me-contributions.html", map[string]any{"Title": SiteTitle}), "render me-contributions")
}

// GET /api/me/contributions
func myContributionsHandler(w http.ResponseWriter, r *http.Request) {
	c, err := loadMyContributions(currentUser(r).ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "contributions", "err", logsafe.Text(err))
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// POST /api/me/contributions/{kind}/{id}/{action}: withdraw an open report
// or suggestion of the user's own, or restore one they withdrew (Undo).
func myContributionActionHandler(w http.ResponseWriter, r *http.Request) {
	table := map[string]string{"report": "book_reports", "suggestion": "book_suggestions"}[r.PathValue("kind")]
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if table == "" || err != nil {
		http.NotFound(w, r)
		return
	}
	from, to := "open", "withdrawn"
	switch r.PathValue("action") {
	case "withdraw":
	case "restore":
		from, to = to, from
	default:
		http.NotFound(w, r)
		return
	}
	res, err := appDB.Exec(`UPDATE `+table+` SET status = ? WHERE id = ? AND user_id = ? AND status = ?`, to, id, currentUser(r).ID, from)
	if err != nil {
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Someone else's, or none: not found, as for any other id.
		var mine bool
		_ = appDB.QueryRow(`SELECT 1 FROM `+table+` WHERE id = ? AND user_id = ?`, id, currentUser(r).ID).Scan(&mine)
		if !mine {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "It's no longer "+from+": reload the page.", http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": to})
}

// ---------------------------------------------------------------------------
// The staff's page
// ---------------------------------------------------------------------------

// GET /review
func reviewPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	logErr(templates.ExecuteTemplate(w, "review.html", map[string]any{
		"Title":    SiteTitle,
		"Writable": allowWrites,
	}), "render review")
}

// bookHref: a library book's page.
func bookHref(uuid string) string { return "/book/get/" + url.PathEscape(uuid) }

// nullInt64: an id column that may be NULL, as 0.
func nullInt64(n sql.NullInt64) int64 {
	if n.Valid {
		return n.Int64
	}
	return 0
}
