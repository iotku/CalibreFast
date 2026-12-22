package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func statsMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/me/stats", requireUser(statsHandler))
	mux.HandleFunc("PUT /api/me/activity", requireUser(activityPutHandler))
	mux.HandleFunc("DELETE /api/me/activity", requireUser(activityDeleteHandler))
	mux.HandleFunc("PUT /api/me/prefs", requireUser(putPrefsHandler))
	return mux
}

func activityBody(client, day, uuid string, pages, seconds int) string {
	return fmt.Sprintf(`{"client_id":%q,"entries":[{"day":%q,"book_uuid":%q,"pages":%d,"seconds":%d}]}`, client, day, uuid, pages, seconds)
}

func getStats(t *testing.T, mux http.Handler, u *User, today string) statsAnswer {
	t.Helper()
	rec := call(t, mux, u, "GET", "/api/me/stats?today="+today+"&tz=0", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("stats: %d %s", rec.Code, rec.Body)
	}
	var s statsAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Totals per browser: sending again keeps the larger; browsers add up.
func TestActivityPut(t *testing.T) {
	u, books := setupLibraryAndUser(t, 1)
	mux := statsMux()
	today := time.Now().Format(dayLayout)
	put := func(body string) int { return call(t, mux, u, "PUT", "/api/me/activity", body).Code }

	for _, body := range []string{
		activityBody("phone", today, books[0], 5, 120),
		activityBody("phone", today, books[0], 5, 120), // repeated after a lost answer
		activityBody("phone", today, books[0], 3, 60),  // older, arriving late
		activityBody("laptop", today, books[0], 2, 30),
		activityBody("laptop", today, "no-such-book", 9, 9), // skipped
	} {
		if c := put(body); c != http.StatusNoContent {
			t.Fatalf("%s: %d", body, c)
		}
	}
	s := getStats(t, mux, u, today)
	if s.TodayPages != 7 || s.TodaySeconds != 150 || s.Totals.Pages != 7 {
		t.Errorf("today %d pages %d s, total %d; want 7, 150, 7", s.TodayPages, s.TodaySeconds, s.Totals.Pages)
	}
	if s.Streak.Current != 1 || len(s.Days) != 1 {
		t.Errorf("streak %+v, days %v", s.Streak, s.Days)
	}

	old := time.Now().AddDate(-2, 0, 0).Format(dayLayout)
	for _, body := range []string{
		`not json`,
		activityBody("", today, books[0], 1, 1),
		activityBody("bad id!", today, books[0], 1, 1),
		activityBody("phone", "2026-13-45", books[0], 1, 1),
		activityBody("phone", "yesterday", books[0], 1, 1),
		activityBody("phone", old, books[0], 1, 1),
		activityBody("phone", today, books[0], -1, 1),
		activityBody("phone", today, books[0], 1, 90000),
		activityBody("phone", today, books[0], 5000, 1),
	} {
		if c := put(body); c != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", body, c)
		}
	}
	if c := call(t, mux, u, "GET", "/api/me/activity", "").Code; c != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d, want 405", c)
	}
	if c := call(t, mux, nil, "PUT", "/api/me/activity", activityBody("x", today, books[0], 1, 1)).Code; c != http.StatusUnauthorized {
		t.Errorf("signed out: %d, want 401", c)
	}
	if c := call(t, mux, nil, "GET", "/api/me/stats?today="+today, "").Code; c != http.StatusUnauthorized {
		t.Errorf("signed out stats: %d, want 401", c)
	}
	if c := call(t, mux, u, "GET", "/api/me/stats?today=nope", "").Code; c != http.StatusBadRequest {
		t.Errorf("bad today: %d, want 400", c)
	}
}

// With tracking off nothing is recorded; deleting forgets everything.
func TestActivityOptOut(t *testing.T) {
	u, books := setupLibraryAndUser(t, 1)
	mux := statsMux()
	today := time.Now().Format(dayLayout)
	if c := call(t, mux, u, "PUT", "/api/me/activity", activityBody("p", today, books[0], 4, 100)).Code; c != http.StatusNoContent {
		t.Fatal(c)
	}
	_ = setStatus(u.ID, books[0], "finished", "auto")
	if c := call(t, mux, u, "DELETE", "/api/me/activity", "").Code; c != http.StatusNoContent {
		t.Fatal(c)
	}
	if s := getStats(t, mux, u, today); s.Totals.Pages != 0 || s.Totals.Finished != 0 {
		t.Fatalf("after delete: %+v", s.Totals)
	}

	if c := call(t, mux, u, "PUT", "/api/me/prefs", `{"track_reading":false}`).Code; c != http.StatusNoContent {
		t.Fatal(c)
	}
	call(t, mux, u, "PUT", "/api/me/activity", activityBody("p", today, books[0], 4, 100))
	if _, err := setManualStatus(u.ID, books[0], "reading", nowMilli()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, appDB, `SELECT COUNT(*) FROM reading_activity`); n != 0 {
		t.Errorf("%d activity rows with tracking off", n)
	}
	if n := count(t, appDB, `SELECT COUNT(*) FROM reading_events`); n != 0 {
		t.Errorf("%d events with tracking off", n)
	}
	s := getStats(t, mux, u, today)
	if s.Tracking {
		t.Error("tracking still on")
	}
	// A partial PUT (as the guest-import one) keeps the opt-out.
	call(t, mux, u, "PUT", "/api/me/prefs", `{"format":"pdf"}`)
	if p, _ := userPrefsFor(u); p.TrackReading || p.Format != "pdf" {
		t.Errorf("prefs %+v", p)
	}
	for _, body := range []string{`{"daily_pages":-1}`, `{"yearly_books":5000}`} {
		if c := call(t, mux, u, "PUT", "/api/me/prefs", body).Code; c != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", body, c)
		}
	}
}

// Nothing pops up in the reader unless asked for.
func TestGoalNoticeOffByDefault(t *testing.T) {
	if defaultPrefs().GoalNotice {
		t.Fatal("goal_notice on by default")
	}
	u, _ := setupLibraryAndUser(t, 1)
	mux := statsMux()
	call(t, mux, u, "PUT", "/api/me/prefs", `{"daily_pages":10}`)
	if s := getStats(t, mux, u, time.Now().Format(dayLayout)); s.Goal.Notice || s.Goal.DailyPages != 10 {
		t.Errorf("goal %+v", s.Goal)
	}
	call(t, mux, u, "PUT", "/api/me/prefs", `{"goal_notice":true}`)
	if s := getStats(t, mux, u, time.Now().Format(dayLayout)); !s.Goal.Notice || s.Goal.DailyPages != 10 {
		t.Errorf("goal %+v after opting in", s.Goal)
	}
}

func TestStatusEvents(t *testing.T) {
	u, books := setupLibraryAndUser(t, 2)
	b := books[0]
	events := func(kind string) int {
		return count(t, appDB, `SELECT COUNT(*) FROM reading_events WHERE book_uuid = ? AND kind = ?`, b, kind)
	}
	_ = setStatus(u.ID, b, "reading", "auto")
	_ = setStatus(u.ID, b, "reading", "auto") // no change
	if events("started") != 1 || events("finished") != 0 {
		t.Fatalf("started %d finished %d", events("started"), events("finished"))
	}
	_ = setStatus(u.ID, b, "finished", "auto")
	mustExecApp(t, `UPDATE reading_events SET at = at - 2 WHERE book_uuid = ?`, b) // events are to the second
	if _, err := setManualStatus(u.ID, b, "reading", nowMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := setManualStatus(u.ID, b, "finished", nowMilli()); err != nil {
		t.Fatal(err)
	}
	if events("started") != 2 || events("finished") != 2 {
		t.Errorf("re-read: started %d finished %d, want 2 and 2", events("started"), events("finished"))
	}
	// Taken off Finished (not to read again): the last finish is withdrawn,
	// the earlier one stays.
	if _, err := setManualStatus(u.ID, b, "", nowMilli()); err != nil {
		t.Fatal(err)
	}
	if events("finished") != 1 || events("started") != 2 {
		t.Errorf("un-finished: started %d finished %d, want 2 and 1", events("started"), events("finished"))
	}
	// Straight to finished (opened at the end): started too.
	_ = setStatus(u.ID, books[1], "finished", "auto")
	if n := count(t, appDB, `SELECT COUNT(*) FROM reading_events WHERE book_uuid = ?`, books[1]); n != 2 {
		t.Errorf("%d events for a book finished at once", n)
	}
	s := getStats(t, statsMux(), u, time.Now().Format(dayLayout))
	if s.Year.Finished != 2 || s.Totals.Finished != 2 || len(s.Year.Books) != 2 || s.Year.Started != 2 {
		t.Errorf("year %+v totals %+v: want 2 books started and finished, counted once each", s.Year, s.Totals)
	}
}

// A book marked finished by mistake and cleared leaves this year's list.
func TestUnfinishLeavesYear(t *testing.T) {
	u, books := setupLibraryAndUser(t, 1)
	mux := statsMux()
	today := time.Now().Format(dayLayout)
	if _, err := setManualStatus(u.ID, books[0], "finished", nowMilli()); err != nil {
		t.Fatal(err)
	}
	if s := getStats(t, mux, u, today); s.Year.Finished != 1 {
		t.Fatalf("finished %d, want 1", s.Year.Finished)
	}
	for _, next := range []string{"", "wanted"} {
		if _, err := setManualStatus(u.ID, books[0], "finished", nowMilli()); err != nil {
			t.Fatal(err)
		}
		if _, err := setManualStatus(u.ID, books[0], next, nowMilli()); err != nil {
			t.Fatal(err)
		}
		if s := getStats(t, mux, u, today); s.Year.Finished != 0 || len(s.Year.Books) != 0 || s.Totals.Finished != 0 {
			t.Errorf("finished -> %q: year %d books %d total %d, want 0", next, s.Year.Finished, len(s.Year.Books), s.Totals.Finished)
		}
	}
}

// A finish from an earlier year is settled: saving the book to read again
// doesn't take it off that year.
func TestUnfinishKeepsEarlierYears(t *testing.T) {
	u, books := setupLibraryAndUser(t, 1)
	b := books[0]
	if _, err := setManualStatus(u.ID, b, "finished", nowMilli()); err != nil {
		t.Fatal(err)
	}
	lastYear := time.Date(time.Now().Year()-1, 6, 1, 12, 0, 0, 0, time.Local).Unix()
	if _, err := appDB.Exec(`UPDATE reading_events SET at = ? WHERE book_uuid = ?`, lastYear, b); err != nil {
		t.Fatal(err)
	}
	if _, err := setManualStatus(u.ID, b, "wanted", nowMilli()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, appDB, `SELECT COUNT(*) FROM reading_events WHERE book_uuid = ? AND kind = 'finished'`, b); n != 1 {
		t.Errorf("last year's finish: %d events, want 1", n)
	}
}

// Not reading: the pages of the book's read no longer count; earlier reads,
// other books, and books paused or dropped keep theirs.
func TestNotReadingDropsPages(t *testing.T) {
	u, books := setupLibraryAndUser(t, 3)
	mux := statsMux()
	now := time.Now()
	today := now.Format(dayLayout)
	earlier := time.Date(now.Year()-1, 6, 1, 12, 0, 0, 0, time.Local).Format(dayLayout)
	add := func(uuid, day string, pages int) {
		t.Helper()
		if _, err := appDB.Exec(`INSERT INTO reading_activity (user_id, day, book_uuid, client_id, pages, seconds, updated_at)
			VALUES (?, ?, ?, 'phone', ?, 60, 0)`, u.ID, day, uuid, pages); err != nil {
			t.Fatal(err)
		}
	}
	pagesOf := func(uuid string) int {
		return count(t, appDB, `SELECT COALESCE(SUM(pages), 0) FROM reading_activity WHERE user_id = ? AND book_uuid = ?`, u.ID, uuid)
	}
	for _, b := range books {
		if _, err := setManualStatus(u.ID, b, "reading", nowMilli()); err != nil {
			t.Fatal(err)
		}
		add(b, today, 10)
	}
	add(books[0], earlier, 7) // an earlier read

	if _, err := setManualStatus(u.ID, books[0], "finished", nowMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := setManualStatus(u.ID, books[0], "", nowMilli()); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"paused", "dropped"} {
		b := books[1]
		if s == "dropped" {
			b = books[2]
		}
		if _, err := setManualStatus(u.ID, b, s, nowMilli()); err != nil {
			t.Fatal(err)
		}
	}
	if n := pagesOf(books[0]); n != 7 {
		t.Errorf("not reading: %d pages kept, want the earlier read's 7", n)
	}
	if a, b := pagesOf(books[1]), pagesOf(books[2]); a != 10 || b != 10 {
		t.Errorf("paused %d, dropped %d pages; want 10 each", a, b)
	}
	if s := getStats(t, mux, u, today); s.TodayPages != 20 || s.Year.Finished != 0 {
		t.Errorf("today %d pages, %d finished; want 20, 0", s.TodayPages, s.Year.Finished)
	}

	// Paused, then Not reading: dropped too.
	if _, err := setManualStatus(u.ID, books[1], "", nowMilli()); err != nil {
		t.Fatal(err)
	}
	if n := pagesOf(books[1]); n != 0 {
		t.Errorf("paused then not reading: %d pages, want 0", n)
	}
}

func TestMergeMovesActivity(t *testing.T) {
	u, books := setupLibraryAndUser(t, 2)
	mux := statsMux()
	today := time.Now().Format(dayLayout)
	call(t, mux, u, "PUT", "/api/me/activity", activityBody("p", today, books[0], 4, 100))
	call(t, mux, u, "PUT", "/api/me/activity", activityBody("p", today, books[1], 6, 50))
	_ = setStatus(u.ID, books[1], "finished", "auto")
	if _, err := mergeReaderData(books[0], []string{books[1]}, nil); err != nil {
		t.Fatal(err)
	}
	var pages, secs int
	if err := appDB.QueryRow(`SELECT pages, seconds FROM reading_activity WHERE book_uuid = ?`, books[0]).Scan(&pages, &secs); err != nil {
		t.Fatal(err)
	}
	if pages != 10 || secs != 150 {
		t.Errorf("kept book: %d pages %d s, want 10, 150", pages, secs)
	}
	if n := count(t, appDB, `SELECT COUNT(*) FROM reading_activity WHERE book_uuid = ?`, books[1]) +
		count(t, appDB, `SELECT COUNT(*) FROM reading_events WHERE book_uuid = ?`, books[1]); n != 0 {
		t.Errorf("%d rows left on the merged book", n)
	}
	if n := count(t, appDB, `SELECT COUNT(*) FROM reading_events WHERE book_uuid = ? AND kind = 'finished'`, books[0]); n != 1 {
		t.Errorf("finished events on the kept book: %d", n)
	}
}

func TestStreaks(t *testing.T) {
	day := func(s string) time.Time { d, _ := time.Parse(dayLayout, s); return d }
	act := func(days ...string) []dayActivity {
		var out []dayActivity
		for _, d := range days {
			out = append(out, dayActivity{Day: d, Pages: 1})
		}
		return out
	}
	for _, c := range []struct {
		name  string
		days  []dayActivity
		today string
		want  streaks
	}{
		{"none", nil, "2026-03-01", streaks{}},
		{"today only", act("2026-03-01"), "2026-03-01", streaks{1, 1}},
		{"yesterday still counts", act("2026-02-27", "2026-02-28"), "2026-03-01", streaks{2, 2}},
		{"broken", act("2026-02-26", "2026-02-27"), "2026-03-01", streaks{0, 2}},
		{"over month and year ends", act("2025-12-30", "2025-12-31", "2026-01-01", "2026-01-02"), "2026-01-02", streaks{4, 4}},
		{"leap day", act("2028-02-28", "2028-02-29", "2028-03-01"), "2028-03-01", streaks{3, 3}},
		{"longest earlier", act("2026-01-01", "2026-01-02", "2026-01-03", "2026-02-28", "2026-03-01"), "2026-03-01", streaks{2, 3}},
		{"a few seconds isn't reading", []dayActivity{{Day: "2026-03-01", Seconds: 10}}, "2026-03-01", streaks{}},
		{"a minute is", []dayActivity{{Day: "2026-03-01", Seconds: 60}}, "2026-03-01", streaks{1, 1}},
	} {
		if got := streaksOf(c.days, day(c.today)); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	if got := heatmapStart(day("2026-11-20")).Format(dayLayout); got != "2025-11-16" { // a Friday; 52 weeks before its Sunday
		t.Errorf("heatmap start %s", got)
	}
}

// The browser's time zone is kept (valid ones only), puts KOReader's
// reading on the user's day, starts the user's year, and goes when the
// stats are deleted.
func TestReadingTimeZone(t *testing.T) {
	u, books := setupLibraryAndUser(t, 1)
	mux := statsMux()
	zone := func() string {
		t.Helper()
		var z string
		if err := appDB.QueryRow(`SELECT COALESCE((SELECT zone FROM user_time_zones WHERE user_id = ?), '')`, u.ID).Scan(&z); err != nil {
			t.Fatal(err)
		}
		return z
	}
	putZone := func(z string) {
		t.Helper()
		body := fmt.Sprintf(`{"client_id":"phone","time_zone":%q,"entries":[]}`, z)
		if c := call(t, mux, u, "PUT", "/api/me/activity", body).Code; c != http.StatusNoContent {
			t.Fatalf("PUT zone %q: %d", z, c)
		}
	}

	if loc := userLocation(appDB, u.ID); loc != time.Local {
		t.Errorf("no zone yet: %v, want the server's", loc)
	}
	putZone("America/Los_Angeles")
	for _, bad := range []string{"", "Local", "../../etc/passwd", "Not/AZone", strings.Repeat("A", 200)} {
		putZone(bad)
	}
	if z := zone(); z != "America/Los_Angeles" {
		t.Fatalf("zone %q, want America/Los_Angeles", z)
	}

	// KOReader's reading at 19:00 in Los Angeles is that day's, not the
	// next (03:00 UTC).
	_, _ = libraryBook(t, books[0], "Scan", "pdf", minimalPDF(100))
	now := time.Date(2026, 3, 2, 3, 0, 0, 0, time.UTC)
	before := &progressRec{Percent: 0.1, UpdatedAt: now.Add(-time.Hour).UnixMilli()}
	if err := recordDeviceActivity(u.ID, bookFile{UUID: books[0], Format: "pdf"}, before, 0.3, now); err != nil {
		t.Fatal(err)
	}
	var day string
	if err := appDB.QueryRow(`SELECT day FROM reading_activity WHERE user_id = ? AND client_id = 'koreader'`, u.ID).Scan(&day); err != nil {
		t.Fatal(err)
	}
	if day != "2026-03-01" {
		t.Errorf("KOReader day %s, want 2026-03-01", day)
	}

	// A finish at 05:00 UTC on 1 January was still last year in Los Angeles.
	la, _ := time.LoadLocation("America/Los_Angeles")
	today := time.Now().In(la)
	at := time.Date(today.Year(), 1, 1, 5, 0, 0, 0, time.UTC).Unix()
	if _, err := appDB.Exec(`INSERT INTO reading_events (user_id, book_uuid, kind, at) VALUES (?, ?, 'finished', ?)`, u.ID, books[0], at); err != nil {
		t.Fatal(err)
	}
	stats := func(q string) statsAnswer {
		t.Helper()
		rec := call(t, mux, u, "GET", "/api/me/stats?today="+today.Format(dayLayout)+q, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("stats%s: %d", q, rec.Code)
		}
		var s statsAnswer
		if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := stats("&zone=UTC&tz=0"); s.Year.Finished != 1 {
		t.Errorf("in UTC: finished %d this year, want 1", s.Year.Finished)
	}
	if z := zone(); z != "UTC" {
		t.Errorf("zone from stats %q, want UTC", z)
	}
	if s := stats("&zone=America/Los_Angeles&tz=0"); s.Year.Finished != 0 {
		t.Errorf("in Los Angeles: finished %d this year, want 0", s.Year.Finished)
	}
	if s := stats("&zone=Nope/Nope&tz=480"); s.Year.Finished != 0 {
		t.Errorf("unknown zone, tz 480: finished %d this year, want 0", s.Year.Finished)
	}
	if z := zone(); z != "America/Los_Angeles" {
		t.Errorf("zone after an unknown one %q, want America/Los_Angeles", z)
	}

	if c := call(t, mux, u, "DELETE", "/api/me/activity", "").Code; c != http.StatusNoContent {
		t.Fatalf("delete: %d", c)
	}
	if z := zone(); z != "" {
		t.Errorf("zone after deleting stats %q, want none", z)
	}
}

// The kept book takes a merged one's place in the user's arranged lists.
func TestMergeKeepsListPlaces(t *testing.T) {
	u, books := setupLibraryAndUser(t, 3)
	for i, q := range []string{
		`INSERT INTO favorites (user_id, book_uuid, created_at, position) VALUES (?, ?, 1, 0)`,
		`INSERT INTO favorites (user_id, book_uuid, created_at, position) VALUES (?, ?, 2, 1)`,
	} {
		if _, err := appDB.Exec(q, u.ID, books[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := appDB.Exec(`INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at, position) VALUES (?, ?, 'wanted', 'manual', 5, 7)`, u.ID, books[2]); err != nil {
		t.Fatal(err)
	}
	if _, err := mergeReaderData(books[0], []string{books[2]}, nil); err != nil {
		t.Fatal(err)
	}
	var fav, st sql.NullInt64
	if err := appDB.QueryRow(`SELECT position FROM favorites WHERE user_id = ? AND book_uuid = ?`, u.ID, books[0]).Scan(&fav); err != nil {
		t.Fatal(err)
	}
	if err := appDB.QueryRow(`SELECT position FROM reading_status WHERE user_id = ? AND book_uuid = ?`, u.ID, books[0]).Scan(&st); err != nil {
		t.Fatal(err)
	}
	if !fav.Valid || fav.Int64 != 1 || !st.Valid || st.Int64 != 7 {
		t.Errorf("kept book's places: favorite %v, saved %v; want 1, 7", fav, st)
	}
}
