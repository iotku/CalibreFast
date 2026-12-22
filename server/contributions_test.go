package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/iotku/CalibreFast/pkg/opf"
)

// contributionMux: the routes as registerContributionRoutes has them.
func contributionMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /me/contributions", requireUser(myContributionsPage))
	mux.HandleFunc("GET /api/me/contributions", requireUser(myContributionsHandler))
	mux.HandleFunc("POST /api/me/contributions/{kind}/{id}/{action}", requireUser(myContributionActionHandler))
	mux.HandleFunc("POST /api/books/{uuid}/reports", requireUser(reportCreateHandler))
	mux.HandleFunc("POST /api/books/{uuid}/suggestions", requireUser(suggestionCreateHandler))
	mux.HandleFunc("POST /api/me/requests", requireUser(requestCreateHandler))
	mux.HandleFunc("GET /review", requireReviewer(reviewPage))
	mux.HandleFunc("GET /api/review/reports", requireReviewer(reviewReportsHandler))
	mux.HandleFunc("POST /api/review/reports/{id}", requireReviewer(reviewReportHandler))
	mux.HandleFunc("GET /api/review/suggestions", requireReviewer(reviewSuggestionsHandler))
	mux.HandleFunc("POST /api/review/suggestions/{id}", requireReviewer(reviewSuggestionHandler))
	mux.HandleFunc("GET /api/review/requests", requireReviewer(reviewRequestsHandler))
	mux.HandleFunc("POST /api/review/requests/fill", requireReviewer(reviewRequestFillHandler))
	mux.HandleFunc("POST /api/review/requests/promote", requireReviewer(reviewRequestPromoteHandler))
	mux.HandleFunc("POST /api/review/requests/decline", requireReviewer(reviewRequestDeclineHandler))
	return mux
}

// noticeKinds: the kinds of userID's notifications, oldest first.
func noticeKinds(t *testing.T, userID int64) []string {
	t.Helper()
	rows, err := appDB.Query(`SELECT e.kind || ':' || e.subject FROM user_notifications n JOIN notification_events e ON e.id = n.event_id WHERE n.user_id = ? ORDER BY e.id`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		out = append(out, k)
	}
	return out
}

// Staff see each reporter's role as it is now, and none once the account is gone.
func TestReportUserRole(t *testing.T) {
	u, b := setupLibraryAndUser(t, 1)
	admin, editor := staffUsers(t)
	useCatalog(t)
	mux := contributionMux()
	for _, who := range []*User{u, editor, admin} {
		if rec := call(t, mux, who, "POST", "/api/books/"+b[0]+"/reports", `{"reason":"scan"}`); rec.Code >= 300 {
			t.Fatalf("%s: %d %s", who.Username, rec.Code, rec.Body)
		}
	}
	roles := func() map[string]string {
		t.Helper()
		var reports []bookReport
		rec := call(t, mux, editor, "GET", "/api/review/reports?status=open", "")
		if err := json.Unmarshal(rec.Body.Bytes(), &reports); err != nil {
			t.Fatalf("%v %s", err, rec.Body)
		}
		out := map[string]string{}
		for _, r := range reports {
			out[r.User] = r.UserRole
		}
		return out
	}
	if got, want := roles(), map[string]string{"reader": "reader", "editor": "editor", "boss": "admin"}; !maps.Equal(got, want) {
		t.Errorf("roles %v, want %v", got, want)
	}
	mustExec(t, appDB, `UPDATE users SET is_editor = 1 WHERE id = ?`, u.ID)
	mustExec(t, appDB, `UPDATE book_reports SET user_id = NULL WHERE user_id = ?`, admin.ID)
	if got, want := roles(), map[string]string{"reader": "editor", "editor": "editor", "": ""}; !maps.Equal(got, want) {
		t.Errorf("roles after changes %v, want %v", got, want)
	}
}

func TestContributionGuards(t *testing.T) {
	u, b := setupLibraryAndUser(t, 1)
	_, editor := staffUsers(t)
	useCatalog(t)
	mux := contributionMux()
	for _, path := range []string{"/review", "/api/review/reports", "/api/review/suggestions", "/api/review/requests"} {
		if rec := call(t, mux, u, "GET", path, ""); rec.Code != http.StatusNotFound {
			t.Errorf("reader GET %s: %d", path, rec.Code)
		}
		if rec := call(t, mux, nil, "GET", path, ""); rec.Code == http.StatusOK {
			t.Errorf("anonymous GET %s: %d", path, rec.Code)
		}
		if rec := call(t, mux, editor, "GET", path, ""); rec.Code != http.StatusOK {
			t.Errorf("editor GET %s: %d %s", path, rec.Code, rec.Body)
		}
	}
	for _, path := range []string{"/api/review/reports/1", "/api/review/suggestions/1", "/api/review/requests/fill", "/api/review/requests/promote", "/api/review/requests/decline"} {
		if rec := call(t, mux, u, "POST", path, `{}`); rec.Code != http.StatusNotFound {
			t.Errorf("reader POST %s: %d", path, rec.Code)
		}
	}
	// Submitting: signed in only, and never by GET.
	if rec := call(t, mux, nil, "POST", "/api/books/"+b[0]+"/reports", `{"reason":"scan"}`); rec.Code == http.StatusOK || rec.Code == http.StatusNoContent {
		t.Errorf("anonymous report: %d", rec.Code)
	}
	if rec := call(t, mux, u, "GET", "/api/books/"+b[0]+"/reports", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET on the report route: %d", rec.Code)
	}
}

func TestReports(t *testing.T) {
	u, b := setupLibraryAndUser(t, 3)
	_, editor := staffUsers(t)
	useCatalog(t)
	mux := contributionMux()

	if rec := call(t, mux, u, "POST", "/api/books/"+b[0]+"/reports", `{"reason":"nonsense"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("bad reason: %d", rec.Code)
	}
	if rec := call(t, mux, u, "POST", "/api/books/"+b[0]+"/reports", `{"reason":"scan","format":"exe"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("a format the book lacks: %d", rec.Code)
	}

	// A cover report has no format, and a new cover marks it, not a file.
	if rec := call(t, mux, u, "POST", "/api/books/"+b[2]+"/reports", `{"reason":"cover","format":"exe"}`); rec.Code >= 300 {
		t.Fatalf("cover report: %d %s", rec.Code, rec.Body)
	}
	covers, _ := queryReports(`r.book_uuid = ? AND r.status = 'open'`, b[2])
	if len(covers) != 1 || covers[0].Format != "" || covers[0].Label != "Wrong or poor cover" {
		t.Fatalf("cover report: %+v", covers)
	}
	if covers[0].Cover != "" { // the test library's books have no cover
		t.Errorf("a cover for a book without one: %q", covers[0].Cover)
	}
	if _, err := calibreDB.Exec(`UPDATE books SET has_cover = 1 WHERE uuid = ?`, b[2]); err != nil {
		t.Fatal(err)
	}
	useCatalog(t)
	if covers, _ = queryReports(`r.id = ?`, covers[0].ID); !strings.HasPrefix(covers[0].Cover, "/cover/"+b[2]) {
		t.Errorf("cover report's cover: %q", covers[0].Cover)
	}
	if others, _ := queryReports(`r.book_uuid = ? AND r.reason <> 'cover'`, b[0]); len(others) > 0 && others[0].Cover != "" {
		t.Errorf("a cover on another kind of report: %+v", others[0])
	}
	reportedFilesChanged(b[2])
	if covers, _ = queryReports(`r.id = ?`, covers[0].ID); covers[0].FilesChangedAt != 0 {
		t.Error("a file change marked the cover report")
	}
	coverChanged(b[2])
	if covers, _ = queryReports(`r.id = ?`, covers[0].ID); covers[0].FilesChangedAt == 0 {
		t.Error("a new cover didn't mark the cover report")
	}
	if rec := call(t, mux, u, "POST", "/api/me/contributions/report/"+itoa(covers[0].ID)+"/withdraw", ""); rec.Code >= 300 {
		t.Fatalf("withdraw: %d", rec.Code)
	}
	if rec := call(t, mux, u, "POST", "/api/books/not-a-book/reports", `{"reason":"scan"}`); rec.Code < 400 {
		t.Errorf("no such book: %d", rec.Code)
	}
	note := `<img src=x onerror=alert(1)>`
	for range 2 { // the second replaces the first: one open report per user and book
		if rec := call(t, mux, u, "POST", "/api/books/"+b[0]+"/reports", `{"reason":"pages","note":`+jsonString(note)+`}`); rec.Code >= 300 {
			t.Fatalf("report: %d %s", rec.Code, rec.Body)
		}
	}
	if n := openReportCount(b[0]); n != 1 {
		t.Fatalf("%d open reports, want 1", n)
	}

	rec := call(t, mux, editor, "GET", "/api/review/reports?status=open", "")
	var reports []bookReport
	if err := json.Unmarshal(rec.Body.Bytes(), &reports); err != nil || len(reports) != 1 {
		t.Fatalf("staff list: %v %s", err, rec.Body)
	}
	r := reports[0]
	if r.Note != note || r.User != "reader" || r.Reason != "pages" || r.Book.UUID != b[0] {
		t.Errorf("report: %+v", r)
	}

	// Better copy wanted: kept, not closed, no notice yet.
	if rec := call(t, mux, editor, "POST", "/api/review/reports/"+itoa(r.ID), `{"status":"wanted"}`); rec.Code >= 300 {
		t.Fatalf("wanted: %d %s", rec.Code, rec.Body)
	}
	if k := noticeKinds(t, u.ID); len(k) != 0 {
		t.Errorf("notified on wanted: %v", k)
	}
	// Files changed on a reported book: marked.
	reportedFilesChanged(b[0])
	rec = call(t, mux, editor, "GET", "/api/review/reports?status=wanted", "")
	reports = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &reports)
	if len(reports) != 1 || reports[0].FilesChangedAt == 0 {
		t.Errorf("wanted list after a file change: %s", rec.Body)
	}
	if rec := call(t, mux, editor, "POST", "/api/review/reports/"+itoa(r.ID), `{"status":"resolved","reply":"new copy"}`); rec.Code >= 300 {
		t.Fatalf("resolve: %d %s", rec.Code, rec.Body)
	}
	if k := noticeKinds(t, u.ID); len(k) != 1 || k[0] != notifyReportReviewed+":resolved" {
		t.Errorf("notices: %v", k)
	}

	// Withdraw and restore one's own; someone else's is not found.
	if rec := call(t, mux, u, "POST", "/api/books/"+b[1]+"/reports", `{"reason":"broken"}`); rec.Code >= 300 {
		t.Fatal(rec.Body)
	}
	mine, _ := queryReports(`r.user_id = ? AND r.book_uuid = ?`, u.ID, b[1])
	if len(mine) != 1 {
		t.Fatalf("mine: %+v", mine)
	}
	id := itoa(mine[0].ID)
	if rec := call(t, mux, editor, "POST", "/api/me/contributions/report/"+id+"/withdraw", ""); rec.Code != http.StatusNotFound {
		t.Errorf("someone else's withdraw: %d", rec.Code)
	}
	if rec := call(t, mux, u, "POST", "/api/me/contributions/report/"+id+"/withdraw", ""); rec.Code >= 300 {
		t.Errorf("withdraw: %d %s", rec.Code, rec.Body)
	}
	if openReportCount(b[1]) != 0 {
		t.Error("withdrawn report still open")
	}
	if rec := call(t, mux, u, "POST", "/api/me/contributions/report/"+id+"/restore", ""); rec.Code >= 300 || openReportCount(b[1]) != 1 {
		t.Errorf("restore: %d", rec.Code)
	}
}

func TestContributionDailyLimit(t *testing.T) {
	u, b := setupLibraryAndUser(t, 1)
	useCatalog(t)
	mux := contributionMux()
	for i := range contributionsPerDay {
		if rec := call(t, mux, u, "POST", "/api/books/"+b[0]+"/reports", `{"reason":"scan"}`); rec.Code >= 300 {
			t.Fatalf("report %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	rec := call(t, mux, u, "POST", "/api/books/"+b[0]+"/reports", `{"reason":"scan"}`)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "day") {
		t.Errorf("over the limit: %d %s", rec.Code, rec.Body)
	}
	long := strings.Repeat("x", contributionNoteMax*2)
	if _, err := appDB.Exec(`DELETE FROM contribution_usage`); err != nil {
		t.Fatal(err)
	}
	if rec := call(t, mux, u, "POST", "/api/books/"+b[0]+"/reports", `{"reason":"scan","note":"`+long+`"}`); rec.Code >= 300 {
		t.Fatal(rec.Body)
	}
	var n int
	_ = appDB.QueryRow(`SELECT length(note) FROM book_reports WHERE user_id = ? AND status = 'open'`, u.ID).Scan(&n)
	if n > contributionNoteMax {
		t.Errorf("note kept %d chars", n)
	}
}

func TestSuggestions(t *testing.T) {
	u, b := setupLibraryAndUser(t, 1)
	_, editor := staffUsers(t)
	writeOPFs(t, b...)
	useCatalog(t)
	mux := contributionMux()
	post := func(body string) (int, string) {
		rec := call(t, mux, u, "POST", "/api/books/"+b[0]+"/suggestions", body)
		return rec.Code, rec.Body.String()
	}

	if code, _ := post(`{"fields":{"title":"Book 0"}}`); code != http.StatusBadRequest {
		t.Errorf("nothing changed: %d", code)
	}
	if code, _ := post(`{"fields":{"isbn":"12345"}}`); code != http.StatusBadRequest {
		t.Errorf("bad ISBN: %d", code)
	}
	desc := "First line <script>alert(1)</script>\n\n<img src=x onerror=alert(2)>"
	body := `{"fields":{"title":"Better Title","authors":["Ashton, Hugh"],"description":` + jsonString(desc) + `,"isbn":"0-306-40615-2"},"note":"typo"}`
	if code, out := post(body); code >= 300 {
		t.Fatalf("suggest: %d %s", code, out)
	}
	ss, err := querySuggestions(`s.book_uuid = ? AND s.status = 'open'`, b[0])
	if err != nil || len(ss) != 1 {
		t.Fatalf("open: %v %+v", err, ss)
	}
	s := ss[0]
	if s.Proposed.Title == nil || *s.Proposed.Title != "Better Title" || s.Proposed.ISBN == nil || *s.Proposed.ISBN != "9780306406157" {
		t.Errorf("proposed: %+v", s.Proposed)
	}
	if s.Proposed.Authors == nil || len(*s.Proposed.Authors) != 1 || (*s.Proposed.Authors)[0] != "Ashton, Hugh" {
		t.Errorf("authors: %+v", s.Proposed.Authors)
	}
	if d := *s.Proposed.Description; strings.Contains(d, "<script") || strings.Contains(d, "<img") || strings.Contains(d, "onerror=") && !strings.Contains(d, "&lt;") {
		t.Errorf("description not escaped: %q", d)
	}
	if s.Base.Title == nil || *s.Base.Title != "Book 0" {
		t.Errorf("base: %+v", s.Base)
	}
	// A second replaces the first.
	if code, out := post(`{"fields":{"title":"Best Title"}}`); code >= 300 {
		t.Fatal(out)
	}
	ss, _ = querySuggestions(`s.book_uuid = ? AND s.status = 'open'`, b[0])
	if len(ss) != 1 || *ss[0].Proposed.Title != "Best Title" {
		t.Fatalf("replaced: %+v", ss)
	}
	s = ss[0]

	// The editor's source: only the proposed fields.
	src := suggestionSource(&s)
	if src.Title != "Best Title" || len(src.Creators) != 0 || src.Description != "" || !strings.Contains(src.Format, "reader") {
		t.Errorf("source: %+v", src)
	}

	// A save that took none of it leaves it open; one that took it settles it.
	if got := settleSuggestion(s.ID, b[0], editor); got != "" {
		t.Errorf("settled before any change: %q", got)
	}
	if _, err := calibreDB.Exec(`UPDATE books SET title = 'Best Title' WHERE uuid = ?`, b[0]); err != nil {
		t.Fatal(err)
	}
	writeOPFs(t, b[0]) // as the editor's save leaves it
	if got := settleSuggestion(s.ID, b[0], editor); got != "accepted" {
		t.Errorf("settle: %q", got)
	}
	if k := noticeKinds(t, u.ID); len(k) != 1 || k[0] != notifySuggestionReviewed+":accepted" {
		t.Errorf("notices: %v", k)
	}
	// Settled: not again, and not declined after.
	if got := settleSuggestion(s.ID, b[0], editor); got != "" {
		t.Errorf("settled twice: %q", got)
	}
	if rec := call(t, mux, editor, "POST", "/api/review/suggestions/"+itoa(s.ID), `{"status":"declined"}`); rec.Code != http.StatusConflict {
		t.Errorf("declining a settled one: %d", rec.Code)
	}

	// Partly: two fields proposed, one taken.
	if code, out := post(`{"fields":{"title":"Other","publisher":"Pub"}}`); code >= 300 {
		t.Fatal(out)
	}
	ss, _ = querySuggestions(`s.book_uuid = ? AND s.status = 'open'`, b[0])
	if _, err := calibreDB.Exec(`UPDATE books SET title = 'Other' WHERE uuid = ?`, b[0]); err != nil {
		t.Fatal(err)
	}
	writeOPFs(t, b[0]) // as the editor's save leaves it
	if got := settleSuggestion(ss[0].ID, b[0], editor); got != "partial" {
		t.Errorf("partial: %q", got)
	}

	// Declining, with a reply the reader reads.
	if code, out := post(`{"fields":{"title":"Third"}}`); code >= 300 {
		t.Fatal(out)
	}
	ss, _ = querySuggestions(`s.book_uuid = ? AND s.status = 'open'`, b[0])
	if rec := call(t, mux, u, "POST", "/api/review/suggestions/"+itoa(ss[0].ID), `{"status":"declined"}`); rec.Code != http.StatusNotFound {
		t.Errorf("reader declines: %d", rec.Code)
	}
	if rec := call(t, mux, editor, "POST", "/api/review/suggestions/"+itoa(ss[0].ID), `{"status":"declined","reply":"no"}`); rec.Code >= 300 {
		t.Fatalf("decline: %d %s", rec.Code, rec.Body)
	}
	if k := noticeKinds(t, u.ID); k[len(k)-1] != notifySuggestionReviewed+":declined" {
		t.Errorf("notices: %v", k)
	}
	var mine myContributions
	rec := call(t, mux, u, "GET", "/api/me/contributions", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &mine); err != nil || len(mine.Suggestions) != 3 {
		t.Fatalf("mine: %v %s", err, rec.Body)
	}
}

func TestContributionsFollowMerge(t *testing.T) {
	u, b := setupLibraryAndUser(t, 2)
	writeOPFs(t, b...)
	useCatalog(t)
	mux := contributionMux()
	if rec := call(t, mux, u, "POST", "/api/books/"+b[1]+"/reports", `{"reason":"scan"}`); rec.Code >= 300 {
		t.Fatal(rec.Body)
	}
	if rec := call(t, mux, u, "POST", "/api/books/"+b[1]+"/suggestions", `{"fields":{"title":"X"}}`); rec.Code >= 300 {
		t.Fatal(rec.Body)
	}
	tx, err := appDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := contributionsMerged(tx, b[0], []string{b[1]}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if openReportCount(b[0]) != 1 || openReportCount(b[1]) != 0 {
		t.Error("report not moved to the kept book")
	}
	if ss, _ := querySuggestions(`s.book_uuid = ?`, b[0]); len(ss) != 1 {
		t.Error("suggestion not moved to the kept book")
	}
}

func TestRequests(t *testing.T) {
	u, b := setupLibraryAndUser(t, 1)
	_, editor := staffUsers(t)
	other, err := createUser("other", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	useCatalog(t)
	mux := contributionMux()

	if rec := call(t, mux, u, "POST", "/api/me/requests", `{"title":"  "}`); rec.Code != http.StatusBadRequest {
		t.Errorf("no title: %d", rec.Code)
	}
	// Already in the library: refused, with the book.
	rec := call(t, mux, u, "POST", "/api/me/requests", `{"title":"Book 0","authors":["A"]}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), b[0]) {
		t.Errorf("one already here: %d %s", rec.Code, rec.Body)
	}
	note := "<b>please</b>"
	for _, who := range []*User{u, other} {
		rec := call(t, mux, who, "POST", "/api/me/requests", `{"title":"Wanted Book","authors":["Ashton, Hugh"],"isbn":"0-306-40615-2","note":`+jsonString(note)+`}`)
		if rec.Code >= 300 {
			t.Fatalf("request: %d %s", rec.Code, rec.Body)
		}
	}
	if rec := call(t, mux, u, "POST", "/api/me/requests", `{"title":"Wanted Book","authors":["Ashton, Hugh"]}`); rec.Code != http.StatusConflict {
		t.Errorf("asking twice: %d", rec.Code)
	}
	// Saved for the requester, private to them.
	reqs, _ := userRequests(u.ID)
	if len(reqs) != 1 {
		t.Fatalf("requests: %+v", reqs)
	}
	if s, _ := readStatus(u.ID, reqs[0].UUID); s != "wanted" {
		t.Errorf("status %q", s)
	}

	// Staff: one group, both requesters and their notes; an account
	// import's placeholder isn't shown to editors.
	mustSaveUserPlaceholder(t, other.ID, upA, userPlaceholderMeta{Title: "Imported Book"})
	rec = call(t, mux, editor, "GET", "/api/review/requests", "")
	var groups []requestGroup
	if err := json.Unmarshal(rec.Body.Bytes(), &groups); err != nil || len(groups) != 1 {
		t.Fatalf("groups: %v %s", err, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "Imported Book") {
		t.Error("an editor sees an account import's book")
	}
	g := groups[0]
	if len(g.Requesters) != 2 || g.Requesters[0].Note != note {
		t.Errorf("group: %+v", g)
	}

	// Fill with a library book: both told, both requests gone.
	rec = call(t, mux, editor, "POST", "/api/review/requests/fill", `{"key":"`+g.Key+`","book_uuid":"`+b[0]+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("fill: %d %s", rec.Code, rec.Body)
	}
	for _, who := range []*User{u, other} {
		if k := noticeKinds(t, who.ID); len(k) != 1 || !strings.HasPrefix(k[0], notifyRequestFilled+":") {
			t.Errorf("%s notices: %v", who.Username, k)
		}
		if reqs, _ := userRequests(who.ID); len(reqs) != 0 {
			t.Errorf("%s still has requests: %+v", who.Username, reqs)
		}
	}
	if s, _ := readStatus(u.ID, b[0]); s != "wanted" {
		t.Errorf("the library book isn't Saved for the requester: %q", s)
	}

	// Declined: deleted, told with the reply, logged.
	if rec := call(t, mux, u, "POST", "/api/me/requests", `{"title":"Never Coming"}`); rec.Code >= 300 {
		t.Fatal(rec.Body)
	}
	rec = call(t, mux, editor, "GET", "/api/review/requests", "")
	groups = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &groups)
	if len(groups) != 1 {
		t.Fatalf("groups: %s", rec.Body)
	}
	if rec := call(t, mux, editor, "POST", "/api/review/requests/decline", `{"key":"`+groups[0].Key+`","reply":"out of print"}`); rec.Code != http.StatusOK {
		t.Fatalf("decline: %d %s", rec.Code, rec.Body)
	}
	if k := noticeKinds(t, u.ID); k[len(k)-1] != notifyRequestDeclined+":out of print" {
		t.Errorf("notices: %v", k)
	}
	if reqs, _ := userRequests(u.ID); len(reqs) != 0 {
		t.Errorf("declined request kept: %+v", reqs)
	}
	var logged int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM edit_log WHERE kind = ?`, logKindRequest).Scan(&logged)
	if logged != 1 {
		t.Errorf("%d decline log entries", logged)
	}
	// The import placeholder is untouched by all this.
	if userPlaceholder(other.ID, upA) == nil {
		t.Error("account import placeholder removed")
	}
}

// A request fills itself when the book arrives (title and author, the
// author in the comma form), and the requester is told it's here.
func TestRequestFilledOnArrival(t *testing.T) {
	u, _ := setupLibraryAndUser(t, 1)
	useCatalog(t)
	mux := contributionMux()
	if rec := call(t, mux, u, "POST", "/api/me/requests", `{"title":"Arriving Book","authors":["Ashton, Hugh"]}`); rec.Code >= 300 {
		t.Fatalf("request: %d %s", rec.Code, rec.Body)
	}
	_, uuid, _, err := insertBookIntoCalibreDB(calibreDB, &UploadedBookMeta{OPFMetadata: OPFMetadata{Title: "Arriving Book", Creators: []string{"Ashton, Hugh"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	useCatalog(t)
	resolveUserPlaceholders(uuid)
	if reqs, _ := userRequests(u.ID); len(reqs) != 0 {
		t.Errorf("request not filled: %+v", reqs)
	}
	if s, _ := readStatus(u.ID, uuid); s != "wanted" {
		t.Errorf("arrived book not Saved: %q", s)
	}
	if k := noticeKinds(t, u.ID); len(k) != 1 || !strings.HasPrefix(k[0], notifyRequestFilled+":") {
		t.Errorf("notices: %v", k)
	}
}

// writeOPFs: a metadata.opf for each library book, as Calibre leaves one
// (the editor's current values are read from it).
func writeOPFs(t *testing.T, uuids ...string) {
	t.Helper()
	for _, uuid := range uuids {
		var title, path string
		if err := calibreDB.QueryRow(`SELECT title, path FROM books WHERE uuid = ?`, uuid).Scan(&title, &path); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(baseDir, path)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := &opf.Package{Metadata: opf.Metadata{Title: title, Creators: []string{"A"}}}
		if err := opf.Write(p, filepath.Join(dir, "metadata.opf"), uuid); err != nil {
			t.Fatal(err)
		}
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Files uploaded for a request wait in the import queue with what the
// reader asked for; adding the book fills the request even when the review
// renamed it, and nothing is listed for everyone meanwhile.
func TestRequestFilesFillOnAdd(t *testing.T) {
	withTestLibrary(t)
	setupTestAppDB(t)
	w, _ := newTestWatcher(t)
	origImports, origWrites := imports, allowWrites
	imports, allowWrites = w.inbox, true
	t.Cleanup(func() { imports, allowWrites = origImports, origWrites })
	useCatalog(t)
	u, err := createUser("reader", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	_, editor := staffUsers(t)
	mux := contributionMux()
	mux.HandleFunc("POST /api/review/requests/{key}/files", requireEditor(reviewRequestFilesHandler))
	if rec := call(t, mux, u, "POST", "/api/me/requests", `{"title":"Wanted Thing","authors":["Ashton, Hugh"],"note":"please"}`); rec.Code >= 300 {
		t.Fatalf("request: %d %s", rec.Code, rec.Body)
	}
	var groups []requestGroup
	_ = json.Unmarshal(call(t, mux, editor, "GET", "/api/review/requests", "").Body.Bytes(), &groups)
	if len(groups) != 1 {
		t.Fatalf("groups: %+v", groups)
	}

	upload := func(who *User) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, _ := mw.CreateFormFile("files", "book.epub")
		_, _ = fw.Write(importTestEPUB(t))
		_ = mw.Close()
		req := httptest.NewRequest("POST", "/api/review/requests/"+groups[0].Key+"/files", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, asUser(req, who))
		return rec
	}
	if rec := upload(u); rec.Code != http.StatusNotFound {
		t.Errorf("a reader uploads: %d", rec.Code)
	}
	rec := upload(editor)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var out struct{ URL string }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	id := strings.TrimPrefix(out.URL, "/import/")
	it := imports.get(id)
	if it == nil || len(it.Requests) != 1 || it.Merged.Title != "Wanted Thing" {
		t.Fatalf("queued: %+v", it)
	}
	if n := len(allPlaceholders()); n != 0 {
		t.Errorf("%d placeholders listed for everyone", n)
	}

	meta := it.Merged.OPFMetadata
	meta.Title = "Renamed In Review"
	bookUUID, err := imports.approveWith(id, meta, true, "", editor)
	if err != nil {
		t.Fatal(err)
	}
	if reqs, _ := userRequests(u.ID); len(reqs) != 0 {
		t.Errorf("request not filled: %+v", reqs)
	}
	if s, _ := readStatus(u.ID, bookUUID); s != "wanted" {
		t.Errorf("the added book isn't Saved for the reader: %q", s)
	}
	if k := noticeKinds(t, u.ID); len(k) != 1 || !strings.HasPrefix(k[0], notifyRequestFilled+":") {
		t.Errorf("notices: %v", k)
	}

	// The same file for another request: the library has it byte for
	// byte, so it's discarded, and the book holding it fills the request.
	if rec := call(t, mux, u, "POST", "/api/me/requests", `{"title":"Second Want"}`); rec.Code >= 300 {
		t.Fatalf("request: %d %s", rec.Code, rec.Body)
	}
	groups = nil
	_ = json.Unmarshal(call(t, mux, editor, "GET", "/api/review/requests", "").Body.Bytes(), &groups)
	if len(groups) != 1 {
		t.Fatalf("groups: %+v", groups)
	}
	rec = upload(editor)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	it = imports.get(strings.TrimPrefix(out.URL, "/import/"))
	if it == nil {
		t.Fatal("not queued")
	}
	if res, err := discardIdentical(it, meta.Title, meta.Creators, editor); err != nil || res.Files != 1 {
		t.Fatalf("discard identical: %+v %v", res, err)
	}
	if reqs, _ := userRequests(u.ID); len(reqs) != 0 {
		t.Errorf("request not filled by the identical book: %+v", reqs)
	}
	if k := noticeKinds(t, u.ID); len(k) != 2 {
		t.Errorf("notices: %v", k)
	}
}

// The suggest page is the metadata editor in its suggest mode: its sources
// are the book's values and the reader's open suggestion, and its form is
// sent as the editor sends it (HTML description, "A & B" authors).
func TestSuggestFromEditor(t *testing.T) {
	u, b := setupLibraryAndUser(t, 1)
	writeOPFs(t, b...)
	useCatalog(t)
	mux := contributionMux()
	mux.HandleFunc("GET /book/suggest/{uuid}", requireUser(suggestPage))
	mux.HandleFunc("GET /api/books/{uuid}/suggest/sources", requireUser(suggestSourcesHandler))
	mux.HandleFunc("POST /api/books/{uuid}/suggestions/form", requireUser(suggestionFormHandler))

	page := call(t, mux, u, "GET", "/book/suggest/"+b[0], "")
	if page.Code != http.StatusOK {
		t.Fatalf("page: %d %s", page.Code, page.Body)
	}
	for _, want := range []string{`id="metadata-form"`, "Send suggestion", `name="note"`, "suggestBook"} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// metadata.ts fills the ISBN field only when the identifiers list is
	// there (populateIdentifiers): hidden, not left out.
	if !strings.Contains(page.Body.String(), `id="custom-identifiers-list" class="identifiers-container identifiers-list" hidden`) {
		t.Error("the identifiers list isn't on the page, hidden: the ISBN would stay empty")
	}
	for _, unwanted := range []string{`id="cover-dialog"`, `id="edit-cover-btn"`, `id="btn-find-isbns"`, `id="edit-rating-stars"`} {
		if strings.Contains(page.Body.String(), unwanted) {
			t.Errorf("page has %q", unwanted)
		}
	}
	if rec := call(t, mux, u, "GET", "/book/suggest/no-such-book", ""); rec.Code != http.StatusNotFound {
		t.Errorf("missing book: %d", rec.Code)
	}

	sources := func() []UploadedBookMeta {
		t.Helper()
		var ms []UploadedBookMeta
		rec := call(t, mux, u, "GET", "/api/books/"+b[0]+"/suggest/sources", "")
		if err := json.Unmarshal(rec.Body.Bytes(), &ms); err != nil {
			t.Fatalf("sources: %v %s", err, rec.Body)
		}
		return ms
	}
	if ms := sources(); len(ms) != 1 || ms[0].Format != "current" || ms[0].Title != "Book 0" {
		t.Fatalf("sources before: %+v", ms)
	}

	form := func(fields string) (int, string) {
		rec := call(t, mux, u, "POST", "/api/books/"+b[0]+"/suggestions/form", fields)
		return rec.Code, rec.Body.String()
	}
	cur, err := currentSuggestionFields(b[0])
	if err != nil {
		t.Fatal(err)
	}
	same := `"title":"Book 0","creators":` + jsonString(strings.Join(*cur.Authors, " & ")) + `,"description":` + jsonString(*cur.Description) +
		`,"languages":` + jsonString(strings.Join(*cur.Languages, ", ")) + `,"subjects":` + jsonString(strings.Join(*cur.Tags, ", ")) +
		`,"publisher":` + jsonString(*cur.Publisher) + `,"date":` + jsonString(*cur.PubDate) + `,"series":` + jsonString(*cur.Series) +
		`,"series_index":"1","rating":"8","identifiers":[]`
	if code, out := form(`{` + same + `}`); code != http.StatusBadRequest {
		t.Errorf("the book's own values: %d %s", code, out)
	}
	desc := `<p>Better <b>words</b></p><script>alert(1)</script><img src=x onerror=alert(2)>`
	body := strings.Replace(`{`+same+`,"note":"typo"}`, `"title":"Book 0"`, `"title":"Better Title"`, 1)
	body = strings.Replace(body, `"description":`+jsonString(*cur.Description), `"description":`+jsonString(desc), 1)
	body = strings.Replace(body, `"identifiers":[]`, `"identifiers":[{"scheme":"isbn","value":"0-306-40615-2"},{"scheme":"goodreads","value":"1"}]`, 1)
	if code, out := form(body); code >= 300 {
		t.Fatalf("suggest: %d %s", code, out)
	}
	ss, err := querySuggestions(`s.book_uuid = ? AND s.status = 'open'`, b[0])
	if err != nil || len(ss) != 1 {
		t.Fatalf("open: %v %+v", err, ss)
	}
	p := ss[0].Proposed
	if p.Title == nil || *p.Title != "Better Title" || p.ISBN == nil || *p.ISBN != "9780306406157" || p.Authors != nil || p.Tags != nil || p.SeriesIndex != nil {
		t.Errorf("proposed: %+v", p)
	}
	if p.Description == nil || !strings.Contains(*p.Description, "<b>words</b>") || strings.Contains(*p.Description, "<script") || strings.Contains(*p.Description, "onerror") {
		t.Errorf("description: %v", p.Description)
	}
	if ss[0].Note != "typo" {
		t.Errorf("note: %q", ss[0].Note)
	}
	if ms := sources(); len(ms) != 2 || ms[1].Format != "Your suggestion" || ms[1].Title != "Better Title" {
		t.Errorf("sources after: %+v", ms)
	}
	if page := call(t, mux, u, "GET", "/book/suggest/"+b[0], ""); !strings.Contains(page.Body.String(), "You suggested changes to this book already") || !strings.Contains(page.Body.String(), ">typo</textarea>") {
		t.Error("the page doesn't offer the open suggestion and its note")
	}
}

// The editor joins tags with ", ": a tag of the book's that holds a comma
// stays one tag, so it isn't read as changed.
func TestSplitFormTags(t *testing.T) {
	known := []string{"Holmes, Sherlock (Fictitious character) -- Fiction", "Fiction", "England -- Fiction"}
	for in, want := range map[string][]string{
		"Holmes, Sherlock (Fictitious character) -- Fiction, Fiction":      {"Holmes, Sherlock (Fictitious character) -- Fiction", "Fiction"},
		"Fiction, Holmes, Sherlock (Fictitious character) -- Fiction, New": {"Fiction", "Holmes, Sherlock (Fictitious character) -- Fiction", "New"},
		"Holmes, Watson": {"Holmes", "Watson"},
		" a ,  b ,, a ":  {"a", "b"},
		"":               nil,
	} {
		if got := splitFormTags(in, known); !slices.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// An ISBN the book has under another spelling ("urn:isbn:…", or no scheme,
// as EPUBs often have it) goes in the suggest page's ISBN box: its sources
// label it "isbn" (the box takes only that: metadata.ts), and a form sent
// without changing it isn't read as removing it.
func TestSuggestUnlabeledISBN(t *testing.T) {
	u, b := setupLibraryAndUser(t, 1)
	useCatalog(t)
	var title, path string
	if err := calibreDB.QueryRow(`SELECT title, path FROM books WHERE uuid = ?`, b[0]).Scan(&title, &path); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(baseDir, path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := &opf.Package{Metadata: opf.Metadata{Title: title, Creators: []string{"A"},
		Identifiers: []opf.Identifier{{Scheme: "goodreads", Value: "7"}, {Value: "urn:isbn:9780306406157"}}}}
	if err := opf.Write(p, filepath.Join(dir, "metadata.opf"), b[0]); err != nil {
		t.Fatal(err)
	}
	mux := contributionMux()
	mux.HandleFunc("GET /api/books/{uuid}/suggest/sources", requireUser(suggestSourcesHandler))
	mux.HandleFunc("POST /api/books/{uuid}/suggestions/form", requireUser(suggestionFormHandler))

	var ms []UploadedBookMeta
	if err := json.Unmarshal(call(t, mux, u, "GET", "/api/books/"+b[0]+"/suggest/sources", "").Body.Bytes(), &ms); err != nil || len(ms) == 0 {
		t.Fatalf("sources: %v %+v", err, ms)
	}
	isbns := 0
	for _, id := range ms[0].Identifiers {
		if strings.EqualFold(id.Scheme, "isbn") {
			isbns++
			if id.Value != "9780306406157" {
				t.Errorf("ISBN: %q", id.Value)
			}
		} else if strings.Contains(id.Value, "isbn") {
			t.Errorf("the unlabeled ISBN is still there: %+v", id)
		}
	}
	if isbns != 1 {
		t.Errorf("%d ISBNs labelled isbn in %+v", isbns, ms[0].Identifiers)
	}

	// The form as the page sends it untouched, but for the title.
	cur, err := currentSuggestionFields(b[0])
	if err != nil || *cur.ISBN != "9780306406157" {
		t.Fatalf("current: %v %+v", err, cur)
	}
	form := `{"title":"Changed","creators":"A","identifiers":[{"scheme":"isbn","value":"9780306406157"},{"scheme":"goodreads","value":"7"}],"languages":"","subjects":"","description":""}`
	if rec := call(t, mux, u, "POST", "/api/books/"+b[0]+"/suggestions/form", form); rec.Code >= 300 {
		t.Fatalf("suggest: %d %s", rec.Code, rec.Body)
	}
	ss, _ := querySuggestions(`s.book_uuid = ? AND s.status = 'open'`, b[0])
	if len(ss) != 1 || ss[0].Proposed.ISBN != nil {
		t.Errorf("the ISBN reads as changed: %+v", ss)
	}
}

// A reader can correct a book's ISBN but not remove it; a book without one
// can still be sent with the box empty.
func TestSuggestNoISBNRemoval(t *testing.T) {
	cur := &suggestionFields{}
	isbn13, none, title := "9780306406157", "", "Book"
	cur.ISBN, cur.Title = &isbn13, &title
	if _, err := cleanSuggestion(suggestionFields{ISBN: &none}, cur, false); err == nil || !strings.Contains(err.Error(), "can't be removed") {
		t.Errorf("removing the ISBN: %v", err)
	}
	other := "0-306-40615-2" // the same book's ISBN-10: unchanged
	if _, err := cleanSuggestion(suggestionFields{ISBN: &other}, cur, false); err == nil || !strings.Contains(err.Error(), "Nothing's different") {
		t.Errorf("the same ISBN another way: %v", err)
	}
	fixed := "9780134190440"
	if out, err := cleanSuggestion(suggestionFields{ISBN: &fixed}, cur, false); err != nil || out.ISBN == nil || *out.ISBN != fixed {
		t.Errorf("a corrected ISBN: %+v %v", out, err)
	}
	noISBN := &suggestionFields{ISBN: &none, Title: &title}
	newTitle := "Better"
	if out, err := cleanSuggestion(suggestionFields{ISBN: &none, Title: &newTitle}, noISBN, false); err != nil || out.ISBN != nil {
		t.Errorf("a book without an ISBN: %+v %v", out, err)
	}
}

// Language tags as Calibre keeps them from EPUBs ("en-US") pass, as in the
// editor; text that isn't a language code doesn't.
func TestSuggestLanguageTags(t *testing.T) {
	title := "Book"
	cur := &suggestionFields{Title: &title, Languages: &[]string{"en-US"}}
	for _, ok := range [][]string{{"en-US"}, {"eng"}, {"en-US", "fra"}, {"zh-Hant-TW"}} {
		newTitle := "Better"
		if _, err := cleanSuggestion(suggestionFields{Title: &newTitle, Languages: &ok}, cur, false); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	for _, bad := range [][]string{{"English"}, {"e"}, {"en_US"}, {"<b>"}} {
		if _, err := cleanSuggestion(suggestionFields{Languages: &bad}, cur, false); err == nil {
			t.Errorf("%v passed", bad)
		}
	}
}

func TestSuggestionAccept(t *testing.T) {
	u, b := setupLibraryAndUser(t, 1)
	_, editor := staffUsers(t)
	writeOPFs(t, b...)
	useCatalog(t)
	oldAllowWrites := allowWrites
	allowWrites = true
	t.Cleanup(func() { allowWrites = oldAllowWrites })

	mux := contributionMux()
	mux.HandleFunc("POST /api/review/suggestions/{id}/accept", requireEditor(reviewSuggestionAcceptHandler))

	// Reader suggests splitting a multi-tag into individual tags.
	rec := call(t, mux, u, "POST", "/api/books/"+b[0]+"/suggestions", `{"fields":{"tags":["Sci-Fi","Space Opera"]},"note":"split multi-tag"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create suggestion: %d %s", rec.Code, rec.Body.String())
	}
	ss, _ := querySuggestions("s.status = 'open'")
	if len(ss) != 1 {
		t.Fatalf("open suggestions = %d", len(ss))
	}
	s := ss[0]

	// DiffRows and SourceFormat for the editor's suggestion card.
	if got := s.SourceFormat(); !strings.HasPrefix(got, "Suggestion (") {
		t.Errorf("SourceFormat = %q", got)
	}
	if rows := s.DiffRows(); len(rows) != 1 || rows[0].Label != "Tags" || rows[0].Proposed != "Sci-Fi, Space Opera" {
		t.Errorf("DiffRows = %+v", rows)
	}

	acceptURL := fmt.Sprintf("/api/review/suggestions/%d/accept", s.ID)

	// Regular user cannot accept (staff routes answer 404).
	if rec := call(t, mux, u, "POST", acceptURL, `{}`); rec.Code != http.StatusNotFound {
		t.Errorf("user accept: %d", rec.Code)
	}

	// Editor accepts directly from /review.
	rec = call(t, mux, editor, "POST", acceptURL, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("accept suggestion: %d %s", rec.Code, rec.Body.String())
	}
	cur, err := currentSuggestionFields(b[0])
	if err != nil {
		t.Fatal(err)
	}
	if cur.Tags == nil || len(*cur.Tags) != 2 || (*cur.Tags)[0] != "Sci-Fi" || (*cur.Tags)[1] != "Space Opera" {
		t.Errorf("tags after accept = %v", cur.Tags)
	}
	got, _ := suggestionByID(s.ID)
	if got == nil || got.Status != "accepted" {
		t.Errorf("status after accept = %+v", got)
	}

	// Accepting again returns 409 Conflict.
	if rec := call(t, mux, editor, "POST", acceptURL, `{}`); rec.Code != http.StatusConflict {
		t.Errorf("second accept: %d", rec.Code)
	}
}
