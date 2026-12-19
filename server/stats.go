package main

// Reading stats: how much a user reads, day by day, to show them their
// progress and keep them going (the /me/stats page, web/stats.ts, and the
// card on the home page).
//
//   - reading_activity: pages turned and time spent reading, per day (the
//     reader's own local day), book and browser. The readers keep running
//     totals for the day (web/activity.ts) and send them as they are, so a
//     send repeated after a lost answer changes nothing: the server keeps
//     the larger of what it has and what it gets.
//   - reading_events: when books were started and finished, recorded as the
//     status changes (setStatus, setManualStatus). KOReader's progress
//     reaches these through setStatus.
//   - A book set to Not reading takes its pages of this read out of
//     reading_activity (recordStatusEvents); Paused, Dropped and Saved keep
//     theirs.
//   - KOReader's progress adds to reading_activity too (client "koreader",
//     recordDeviceActivity): the pages between where the book was and where
//     the device now is. It says where the reader is, not what was read
//     when, so this is an estimate, with no time spent. KOReader doesn't
//     say what time zone it's in, so the day is the user's day in the zone
//     their browser last gave (user_time_zones; the server's until then).
//
// Like the rest of a user's reading, these are theirs alone: no one else,
// admins included, sees them (docs/SECURITY.md). The user can stop the
// recording (track_reading, prefs.go) and delete what was recorded.

import (
	"database/sql"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

const (
	dayLayout = "2006-01-02"
	// Bounds on what one activity send may carry.
	maxActivityEntries = 100
	maxActivityPages   = 2000
	maxActivitySeconds = 24 * 60 * 60
	// IANA names are far shorter ("America/Argentina/ComodRivadavia").
	maxZoneLen = 64
	// How far back a day may be sent (a device that was offline a long
	// time), and ahead (time zones ahead of the server's).
	activityMaxAge   = 400 * 24 * time.Hour
	activityMaxAhead = 2 * 24 * time.Hour
	// A day counts toward a streak with a page turned or a minute read.
	streakMinSeconds = 60
	// The heatmap: 52 weeks before this one, and this one so far.
	heatmapWeeks = 52
)

var (
	activityClientRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	activityDayRe    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

type rowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

type queryExecer interface {
	execer
	rowQuerier
}

// recordStatusEvents notes a book started or finished, as a status changes
// from prev to next, unless the user doesn't keep reading stats. Reading
// again after finishing (or dropping) is starting again; after pausing, it
// isn't. Dropping a book records nothing. A finished book taken off
// Finished other than to read it again (no status, or Saved) wasn't
// finished after all: its last finish no longer counts, if it was this
// year. Earlier years are settled: a book read last year and saved to read
// again stays read last year. A book set to Not reading (no status) wasn't
// read either, likely only flipped through: the pages of this read (since
// it was last started, at most this year) no longer count (dropBookPages).
func recordStatusEvents(q queryExecer, userID int64, uuid, prev, next string) error {
	if prev != "" && next == "" {
		if err := dropBookPages(q, userID, uuid); err != nil {
			return err
		}
	}
	if prev == "finished" && (next == "" || next == "wanted") {
		_, err := q.Exec(`DELETE FROM reading_events WHERE user_id = ? AND book_uuid = ? AND kind = 'finished' AND at >= ?
			AND at = (SELECT MAX(at) FROM reading_events WHERE user_id = ? AND book_uuid = ? AND kind = 'finished')`,
			userID, uuid, yearStartUnix(time.Now().In(userLocation(q, userID))), userID, uuid)
		return err
	}
	// Paused is still the same read: resuming it isn't starting again.
	inRead := prev == "reading" || prev == "paused"
	started := next == "reading" && !inRead ||
		next == "finished" && !inRead && prev != "finished"
	finished := next == "finished" && prev != "finished"
	if !started && !finished {
		return nil
	}
	if p, err := prefsOf(q, userID); err != nil || !p.TrackReading {
		return err
	}
	at := nowUnix()
	for _, ev := range []struct {
		kind string
		on   bool
	}{{"started", started}, {"finished", finished}} {
		if !ev.on {
			continue
		}
		if _, err := q.Exec(`INSERT OR IGNORE INTO reading_events (user_id, book_uuid, kind, at) VALUES (?, ?, ?, ?)`,
			userID, uuid, ev.kind, at); err != nil {
			return err
		}
	}
	return nil
}

// dropBookPages forgets the reading activity of the user's read of uuid:
// the days since it was last started, in the user's time zone, and this
// year's at most (earlier years are settled, as for finishes).
func dropBookPages(q queryExecer, userID int64, uuid string) error {
	loc := userLocation(q, userID)
	now := time.Now().In(loc)
	since := yearStartUnix(now)
	var started sql.NullInt64
	if err := q.QueryRow(`SELECT MAX(at) FROM reading_events WHERE user_id = ? AND book_uuid = ? AND kind = 'started'`,
		userID, uuid).Scan(&started); err != nil {
		return err
	}
	if started.Valid && started.Int64 > since {
		since = started.Int64
	}
	_, err := q.Exec(`DELETE FROM reading_activity WHERE user_id = ? AND book_uuid = ? AND day >= ?`,
		userID, uuid, time.Unix(since, 0).In(loc).Format(dayLayout))
	return err
}

// yearStartUnix: when now's year began, in now's time zone.
func yearStartUnix(now time.Time) int64 {
	return time.Date(now.Year(), 1, 1, 0, 0, 0, 0, now.Location()).Unix()
}

// A KOReader sync moving on faster than this, since the position before it,
// is taken as a jump, not reading: only this many pages count.
const devicePagesPerMinute = 10

// bookPageCount is the number of pages the web readers give a book format,
// or 0 if unknown.
func bookPageCount(uuid, format string) int {
	switch {
	case format == "epub":
		return epubPageCount(uuid)
	case format == "pdf":
		return pdfPageCount(uuid)
	case isComicFormat(format):
		return comicPageCount(uuid, format)
	}
	return 0
}

// recordDeviceActivity adds the pages a KOReader device read, from position
// before to percent (0–1) at now, to the user's reading activity, unless
// they don't keep reading stats. Only reading on counts, at most at
// devicePagesPerMinute since before was stored.
func recordDeviceActivity(userID int64, b bookFile, before *progressRec, percent float64, now time.Time) error {
	if percent <= before.Percent {
		return nil
	}
	total := bookPageCount(b.UUID, b.Format)
	pages := int(math.Round((clamp01(percent) - clamp01(before.Percent)) * float64(total)))
	minutes := int(math.Ceil(now.Sub(time.UnixMilli(before.UpdatedAt)).Minutes()))
	pages = min(pages, max(minutes, 1)*devicePagesPerMinute, maxActivityPages)
	if pages <= 0 {
		return nil
	}
	if p, err := prefsOf(appDB, userID); err != nil || !p.TrackReading {
		return err
	}
	// Each sync adds what it read: unlike a browser's running totals, a
	// repeated one finds the book already there and adds nothing.
	_, err := appDB.Exec(`INSERT INTO reading_activity (user_id, day, book_uuid, client_id, pages, seconds, updated_at)
		VALUES (?, ?, ?, 'koreader', ?, 0, ?)
		ON CONFLICT (user_id, day, book_uuid, client_id) DO UPDATE SET
			pages = MIN(pages + excluded.pages, ?), updated_at = excluded.updated_at`,
		userID, now.In(userLocation(appDB, userID)).Format(dayLayout), b.UUID, pages, now.UnixMilli(), maxActivityPages)
	return err
}

// validZone: the location of zone, an IANA time zone name from a browser
// (Intl.DateTimeFormat().resolvedOptions().timeZone), if it's one.
func validZone(zone string) (*time.Location, bool) {
	if zone == "" || zone == "Local" || len(zone) > maxZoneLen {
		return nil, false
	}
	loc, err := time.LoadLocation(zone)
	return loc, err == nil
}

// rememberZone keeps zone as the user's time zone, if it's a valid one.
func rememberZone(userID int64, zone string) {
	if _, ok := validZone(zone); !ok {
		return
	}
	if _, err := appDB.Exec(`INSERT INTO user_time_zones (user_id, zone) VALUES (?, ?)
		ON CONFLICT (user_id) DO UPDATE SET zone = excluded.zone WHERE zone <> excluded.zone`, userID, zone); err != nil {
		slog.Error("save time zone", "err", logsafe.Text(err))
	}
}

// userLocation: the user's time zone, as their browser last gave it; the
// server's until one has.
func userLocation(q rowQuerier, userID int64) *time.Location {
	var zone string
	if q.QueryRow(`SELECT zone FROM user_time_zones WHERE user_id = ?`, userID).Scan(&zone) == nil {
		if loc, ok := validZone(zone); ok {
			return loc
		}
	}
	return time.Local
}

type activityEntry struct {
	Day      string `json:"day"`
	BookUUID string `json:"book_uuid"`
	Pages    int    `json:"pages"`
	Seconds  int    `json:"seconds"`
}

// validDay: d is a date (YYYY-MM-DD) near enough to now.
func validDay(d string, now time.Time) bool {
	if !activityDayRe.MatchString(d) {
		return false
	}
	t, err := time.Parse(dayLayout, d)
	return err == nil && t.After(now.Add(-activityMaxAge)) && t.Before(now.Add(activityMaxAhead))
}

// PUT /api/me/activity: {client_id, time_zone, entries: [{day, book_uuid,
// pages, seconds}]}, a browser's totals for the days and books it has, and
// the IANA time zone it's in (optional; kept for KOReader's). Books no
// longer in the library are skipped (a device that kept them offline would
// otherwise send them forever).
func activityPutHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var req struct {
		ClientID string          `json:"client_id"`
		TimeZone string          `json:"time_zone"`
		Entries  []activityEntry `json:"entries"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if !activityClientRe.MatchString(req.ClientID) || len(req.Entries) > maxActivityEntries {
		http.Error(w, "invalid activity", http.StatusBadRequest)
		return
	}
	now := time.Now()
	for _, e := range req.Entries {
		if !validDay(e.Day, now) || e.BookUUID == "" || len(e.BookUUID) > 64 ||
			e.Pages < 0 || e.Pages > maxActivityPages || e.Seconds < 0 || e.Seconds > maxActivitySeconds {
			http.Error(w, "invalid activity", http.StatusBadRequest)
			return
		}
	}
	prefs, err := userPrefsFor(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	if !prefs.TrackReading {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	rememberZone(u.ID, req.TimeZone)
	tx, err := appDB.Begin()
	if err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	for _, e := range req.Entries {
		if (e.Pages == 0 && e.Seconds == 0) || !bookExists(e.BookUUID) {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO reading_activity (user_id, day, book_uuid, client_id, pages, seconds, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (user_id, day, book_uuid, client_id) DO UPDATE SET
				pages = MAX(pages, excluded.pages), seconds = MAX(seconds, excluded.seconds), updated_at = excluded.updated_at`,
			u.ID, e.Day, e.BookUUID, req.ClientID, e.Pages, e.Seconds, nowMilli()); err != nil {
			slog.ErrorContext(r.Context(), "save activity", "err", logsafe.Text(err))
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DELETE /api/me/activity: forget the user's reading stats.
func activityDeleteHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	for _, table := range []string{"reading_activity", "reading_events", "user_time_zones"} {
		if _, err := appDB.Exec(`DELETE FROM `+table+` WHERE user_id = ?`, u.ID); err != nil {
			http.Error(w, "could not delete", http.StatusInternalServerError)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

type dayActivity struct {
	Day     string `json:"day"`
	Pages   int    `json:"pages"`
	Seconds int    `json:"seconds"`
}

type streaks struct {
	Current int `json:"current"`
	Longest int `json:"longest"`
}

func (d dayActivity) active() bool { return d.Pages > 0 || d.Seconds >= streakMinSeconds }

// streaksOf: the runs of days in a row with reading in days (any order),
// as of today. The current run still stands on a day not read yet, as long
// as the day before was.
func streaksOf(days []dayActivity, today time.Time) streaks {
	read := map[string]bool{}
	for _, d := range days {
		if d.active() {
			read[d.Day] = true
		}
	}
	var s streaks
	for day := range read {
		t, err := time.Parse(dayLayout, day)
		if err != nil || read[t.AddDate(0, 0, -1).Format(dayLayout)] {
			continue // not the first day of a run
		}
		n := 1
		for read[t.AddDate(0, 0, n).Format(dayLayout)] {
			n++
		}
		s.Longest = max(s.Longest, n)
	}
	t := today
	if !read[t.Format(dayLayout)] {
		t = t.AddDate(0, 0, -1)
	}
	for read[t.Format(dayLayout)] {
		s.Current++
		t = t.AddDate(0, 0, -1)
	}
	return s
}

// heatmapStart: the Sunday 52 weeks before today's week; the heatmap's
// first column.
func heatmapStart(today time.Time) time.Time {
	return today.AddDate(0, 0, -int(today.Weekday())-7*heatmapWeeks)
}

type statsAnswer struct {
	Tracking bool          `json:"tracking"`
	Today    string        `json:"today"`
	From     string        `json:"from"`
	Days     []dayActivity `json:"days"` // From to Today, only days with any reading
	Streak   streaks       `json:"streak"`
	// Today's reading, and the week's (today and the 6 days before).
	TodayPages   int `json:"today_pages"`
	TodaySeconds int `json:"today_seconds"`
	WeekPages    int `json:"week_pages"`
	WeekSeconds  int `json:"week_seconds"`
	Goal         struct {
		DailyPages  int  `json:"daily_pages"`
		YearlyBooks int  `json:"yearly_books"`
		Notice      bool `json:"notice"` // goal_notice: told in the reader
	} `json:"goal"`
	Year struct {
		Year     int    `json:"year"`
		Started  int    `json:"started"`
		Finished int    `json:"finished"`
		Books    []Book `json:"books"` // finished this year, latest first
	} `json:"year"`
	Totals struct {
		Pages    int `json:"pages"`
		Seconds  int `json:"seconds"`
		Finished int `json:"finished"`
	} `json:"totals"`
}

// GET /api/me/stats?today=YYYY-MM-DD&zone=Z&tz=M: the user's reading stats,
// as of the day it is where they are (today), in IANA time zone Z (kept for
// KOReader's reading, and for when this year began there), whose clock is M
// minutes behind UTC (JavaScript's getTimezoneOffset; for this year's start
// when Z isn't a zone the server knows).
func statsHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	now := time.Now()
	todayStr := r.URL.Query().Get("today")
	if !validDay(todayStr, now) {
		http.Error(w, "today: YYYY-MM-DD", http.StatusBadRequest)
		return
	}
	today, _ := time.Parse(dayLayout, todayStr)
	tz, err := strconv.Atoi(r.URL.Query().Get("tz"))
	if err != nil || tz < -16*60 || tz > 16*60 {
		tz = 0
	}
	// Midnight on 1 January where the user is.
	yearStart := time.Date(today.Year(), 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(tz) * time.Minute).Unix()
	zone := r.URL.Query().Get("zone")
	if loc, ok := validZone(zone); ok {
		yearStart = time.Date(today.Year(), 1, 1, 0, 0, 0, 0, loc).Unix()
		if p, err := userPrefsFor(u); err == nil && p.TrackReading {
			rememberZone(u.ID, zone)
		}
	}
	ans, err := userStats(u, today, yearStart)
	if err != nil {
		slog.ErrorContext(r.Context(), "stats", "err", logsafe.Text(err))
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, ans)
}

// userStats: u's reading stats as of today, this year having begun at
// yearStart (unix seconds).
func userStats(u *User, today time.Time, yearStart int64) (*statsAnswer, error) {
	prefs, err := userPrefsFor(u)
	if err != nil {
		return nil, err
	}
	ans := &statsAnswer{Tracking: prefs.TrackReading, Today: today.Format(dayLayout), Days: []dayActivity{}}
	ans.Goal.DailyPages, ans.Goal.YearlyBooks, ans.Goal.Notice = prefs.DailyPages, prefs.YearlyBooks, prefs.GoalNotice
	from := heatmapStart(today)
	ans.From = from.Format(dayLayout)
	weekFrom := today.AddDate(0, 0, -6).Format(dayLayout)

	// Every day read (for the longest streak), with the heatmap's among them.
	rows, err := appDB.Query(`SELECT day, SUM(pages), SUM(seconds) FROM reading_activity
		WHERE user_id = ? AND day <= ? GROUP BY day ORDER BY day`, u.ID, ans.Today)
	if err != nil {
		return nil, err
	}
	var all []dayActivity
	for rows.Next() {
		var d dayActivity
		if err := rows.Scan(&d.Day, &d.Pages, &d.Seconds); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, d)
		ans.Totals.Pages += d.Pages
		ans.Totals.Seconds += d.Seconds
		if d.Day >= ans.From {
			ans.Days = append(ans.Days, d)
		}
		if d.Day >= weekFrom {
			ans.WeekPages += d.Pages
			ans.WeekSeconds += d.Seconds
		}
		if d.Day == ans.Today {
			ans.TodayPages, ans.TodaySeconds = d.Pages, d.Seconds
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ans.Streak = streaksOf(all, today)

	ans.Year.Year = today.Year()
	if err := appDB.QueryRow(`SELECT COUNT(DISTINCT book_uuid) FROM reading_events WHERE user_id = ? AND kind = 'started' AND at >= ?`,
		u.ID, yearStart).Scan(&ans.Year.Started); err != nil {
		return nil, err
	}
	if err := appDB.QueryRow(`SELECT COUNT(DISTINCT book_uuid) FROM reading_events WHERE user_id = ? AND kind = 'finished'`,
		u.ID).Scan(&ans.Totals.Finished); err != nil {
		return nil, err
	}
	rows, err = appDB.Query(`SELECT book_uuid FROM reading_events WHERE user_id = ? AND kind = 'finished' AND at >= ?
		GROUP BY book_uuid ORDER BY MAX(at) DESC`, u.ID, yearStart)
	if err != nil {
		return nil, err
	}
	var finished []string
	for rows.Next() {
		var uuid string
		if err := rows.Scan(&uuid); err != nil {
			rows.Close()
			return nil, err
		}
		finished = append(finished, uuid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ans.Year.Finished = len(finished)
	if ans.Year.Books, err = booksByUUIDsFor(u, finished); err != nil {
		return nil, err
	}
	// The user's own books not in this library, unless they'd rather not see
	// them (prefs.go); still counted: they were read. Global placeholders
	// stay, as in Favorites: hide_placeholders covers Saved only.
	if prefs.HideUserPlaceholders {
		ans.Year.Books = slices.DeleteFunc(ans.Year.Books, func(b Book) bool { return b.Placeholder != nil && b.Placeholder.Mine })
	}
	return ans, nil
}

// GET /me/stats: the page (web/stats.ts fills it).
func statsPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	logErr(templates.ExecuteTemplate(w, "stats.html", map[string]any{"Title": SiteTitle}), "render stats")
}
