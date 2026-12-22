package main

// Reports of a poor copy of a book (contributions.go has the rules they
// share with suggestions and requests). Any signed-in user reports from the
// book popup; editors and admins decide each on /review: resolved,
// dismissed, or kept on the "better copy wanted" list (status wanted)
// until a better copy comes. A file added to or replaced in the book marks
// its open reports (files_changed_at), so the staff can check the new one;
// for a report about the cover (reason "cover", no format) a new cover
// does, not a file.
//
// Routes:
//   POST /api/books/{uuid}/reports       {reason, format, note}: report (replaces the user's open one)
//   GET  /api/review/reports?status=     open (default), wanted or closed
//   POST /api/review/reports/{id}        {status, reply}: decide

import (
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

// reportReasons: what a report may say is wrong, and how it reads.
var reportReasons = map[string]string{
	"scan":       "Bad scan or OCR",
	"pages":      "Missing or out-of-order pages",
	"formatting": "Broken formatting",
	"wrong":      "Wrong book in the file",
	"cover":      "Wrong or poor cover",
	"broken":     "Won't open, or has DRM",
	"other":      "Something else",
}

// reportStatuses a reviewer may set, and what the reporter is told.
var reportDecisions = map[string]string{
	"open":      "",
	"wanted":    "",
	"resolved":  "resolved",
	"dismissed": "dismissed",
}

type bookReport struct {
	ID     int64            `json:"id"`
	Book   contributionBook `json:"book"`
	Format string           `json:"format"`
	Reason string           `json:"reason"`
	Label  string           `json:"label"`
	Note   string           `json:"note"`
	Status string           `json:"status"`
	Reply  string           `json:"reply"`
	User   string           `json:"user,omitempty"`
	// UserRole: the reporter's role now (userRole); "" for a deleted account.
	UserRole string `json:"user_role,omitempty"`
	Reviewer string `json:"reviewer,omitempty"`
	// FilesChangedAt: when the book's files changed after the report, or
	// for a cover report its cover (unix seconds; 0: they haven't).
	FilesChangedAt int64 `json:"files_changed_at"`
	CreatedAt      int64 `json:"created_at"`
	ReviewedAt     int64 `json:"reviewed_at"`
	// Cover: for a cover report, the book's cover as it is now (a path we
	// built, stamped so a new cover shows); "" when it has none or is gone.
	Cover      string `json:"cover,omitempty"`
	userID     int64
	reviewerID int64
}

// queryReports: reports matching where (a fixed string from this file,
// never data), args its values.
func queryReports(where string, args ...any) ([]bookReport, error) {
	rows, err := appDB.Query(`SELECT r.id, r.user_id, r.book_uuid, r.format, r.reason, r.note, r.status, r.reply,
		r.reviewer_id, r.files_changed_at, r.created_at, r.reviewed_at,
		u.is_admin, u.is_editor
		FROM book_reports r LEFT JOIN users u ON u.id = r.user_id WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []bookReport{}
	var ids []int64
	for rows.Next() {
		var rp bookReport
		var uid, rid sql.NullInt64
		var admin, editor sql.NullBool // NULL: the account is gone
		var uuid string
		if err := rows.Scan(&rp.ID, &uid, &uuid, &rp.Format, &rp.Reason, &rp.Note, &rp.Status, &rp.Reply,
			&rid, &rp.FilesChangedAt, &rp.CreatedAt, &rp.ReviewedAt, &admin, &editor); err != nil {
			return nil, err
		}
		rp.userID = nullInt64(uid)
		if admin.Valid {
			rp.UserRole = userRole(&User{IsAdmin: admin.Bool, IsEditor: editor.Bool})
		}
		rp.Book = bookForContribution(uuid)
		rp.Label = reportReasons[rp.Reason]
		if rp.Reason == "cover" {
			rp.Cover = reportCoverURL(uuid)
		}
		if rp.userID != 0 {
			ids = append(ids, rp.userID)
		}
		if rp.reviewerID = nullInt64(rid); rp.reviewerID != 0 {
			ids = append(ids, rp.reviewerID)
		}
		out = append(out, rp)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	names := usernamesByID(ids)
	for i := range out {
		out[i].User, out[i].Reviewer = names[out[i].userID], names[out[i].reviewerID]
	}
	return out, nil
}

// openReportCount: how many reports about uuid wait or want a better copy
// (the book popup's Admin section, for editors).
func openReportCount(uuid string) int {
	if appDB == nil {
		return 0
	}
	var n int
	if err := appDB.QueryRow(`SELECT COUNT(*) FROM book_reports WHERE book_uuid = ? AND status IN ('open', 'wanted')`, uuid).Scan(&n); err != nil {
		slog.Error("reports: count", "err", logsafe.Text(err))
	}
	return n
}

// POST /api/books/{uuid}/reports
func reportCreateHandler(w http.ResponseWriter, r *http.Request) {
	uuid := r.PathValue("uuid")
	u := currentUser(r)
	var req struct {
		Reason string `json:"reason"`
		Format string `json:"format"`
		Note   string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if _, ok := reportReasons[req.Reason]; !ok {
		http.Error(w, "Choose what's wrong with it.", http.StatusBadRequest)
		return
	}
	book := bookForContribution(uuid)
	if !book.InLibrary {
		http.Error(w, "That book isn't in the library.", http.StatusNotFound)
		return
	}
	req.Format = strings.ToLower(strings.TrimSpace(req.Format))
	if req.Reason == "cover" {
		req.Format = "" // the book's cover, not a file's
	}
	if req.Format != "" && !slices.Contains(book.Formats, req.Format) {
		http.Error(w, "The book has no file in that format.", http.StatusBadRequest)
		return
	}
	note := cleanUPText(req.Note, contributionNoteMax)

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
	// One open report per user and book: a new one replaces what it said.
	res, err := tx.Exec(`UPDATE book_reports SET format = ?, reason = ?, note = ?, created_at = ?
		WHERE user_id = ? AND book_uuid = ? AND status = 'open'`, req.Format, req.Reason, note, nowUnix(), u.ID, uuid)
	var id int64
	if err == nil {
		if n, _ := res.RowsAffected(); n == 0 {
			res, err = tx.Exec(`INSERT INTO book_reports (user_id, book_uuid, format, reason, note, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
				u.ID, uuid, req.Format, req.Reason, note, nowUnix())
			if err == nil {
				id, _ = res.LastInsertId()
			}
		} else {
			err = tx.QueryRow(`SELECT id FROM book_reports WHERE user_id = ? AND book_uuid = ? AND status = 'open'`, u.ID, uuid).Scan(&id)
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "reports: save", "err", logsafe.Text(err))
		http.Error(w, "save failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

// GET /api/review/reports?status=open|wanted|closed
func reviewReportsHandler(w http.ResponseWriter, r *http.Request) {
	var where string
	switch r.URL.Query().Get("status") {
	case "", "open":
		where = `r.status = 'open' ORDER BY r.created_at, r.id`
	case "wanted":
		where = `r.status = 'wanted' ORDER BY r.reviewed_at DESC, r.id DESC`
	case "closed":
		where = `r.status IN ('resolved', 'dismissed') ORDER BY r.reviewed_at DESC, r.id DESC LIMIT 200`
	default:
		http.Error(w, "unknown status", http.StatusBadRequest)
		return
	}
	reports, err := queryReports(where)
	if err != nil {
		slog.ErrorContext(r.Context(), "reports", "err", logsafe.Text(err))
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, reports)
}

// POST /api/review/reports/{id} {status, reply}
func reviewReportHandler(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Status string `json:"status"`
		Reply  string `json:"reply"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	outcome, ok := reportDecisions[req.Status]
	if !ok {
		http.Error(w, "unknown status", http.StatusBadRequest)
		return
	}
	reply := cleanUPText(req.Reply, contributionReplyMax)
	reports, err := queryReports(`r.id = ?`, id)
	if err != nil || len(reports) == 0 || reports[0].Status == "withdrawn" {
		http.NotFound(w, r)
		return
	}
	rp := reports[0]
	var reviewer, at any
	if req.Status != "open" {
		reviewer, at = currentUser(r).ID, nowUnix()
	} else {
		at = 0
	}
	if _, err := appDB.Exec(`UPDATE book_reports SET status = ?, reply = ?, reviewer_id = ?, reviewed_at = ? WHERE id = ?`,
		req.Status, reply, reviewer, at, id); err != nil {
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}
	// Told once, when it's closed.
	if outcome != "" && rp.Status != req.Status {
		notifyContributor(rp.userID, notifyReportReviewed, rp.Book.Title, rp.Book.Authors, outcome)
	}
	reports, _ = queryReports(`r.id = ?`, id)
	if len(reports) == 0 {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, reports[0])
}

// reportCoverURL: the book's cover for the staff to judge a cover report
// by, or "" when the book has none or isn't in the library.
func reportCoverURL(uuid string) string {
	if b, ok := currentCatalog().lookup(uuid); ok && !b.Removed && b.HasCover {
		return bookCoverURL(uuid)
	}
	return ""
}
