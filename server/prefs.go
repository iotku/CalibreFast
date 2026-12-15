package main

// Preferences (/preferences, web/preferences.ts). Those that follow the
// account to every device are kept here, in user_prefs, and sent with
// /api/me; those about one device (how long books stay in its storage, how
// much it may use) stay in that browser (web/prefs.ts).

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// userPrefs: the account's preferences, as JSON in user_prefs.prefs.
type userPrefs struct {
	// Format a book with both an EPUB and a PDF opens in: "last" (the one
	// last read), "epub" or "pdf".
	Format string `json:"format"`
	// TrackReading: record pages and time read per day (stats.go).
	TrackReading bool `json:"track_reading"`
	// DailyPages, YearlyBooks: reading goals (0: none), shown on the stats
	// page and the home page.
	DailyPages  int `json:"daily_pages"`
	YearlyBooks int `json:"yearly_books"`
	// GoalNotice: say so in the reader when the daily goal is reached. Off
	// unless asked for: nothing pops up while reading by default.
	GoalNotice bool `json:"goal_notice"`
	// PushDeclined: "No thanks" to system notifications (webpush.go). The
	// app doesn't offer them again, on any device; they can still be turned
	// on in preferences.
	PushDeclined bool `json:"push_declined"`
	// HidePlaceholders: don't show books that aren't in the library yet
	// (placeholders.go) on series, author and publisher pages, in search,
	// in On Deck, on shelves (their pages, counts and rows) or on the
	// Saved list, even ones the user saved.
	HidePlaceholders bool `json:"hide_placeholders"`
	// HideUserPlaceholders: don't show the user's own books that aren't in
	// this library (brought from another server, user_placeholders.go) in
	// their lists and on Home. Apart from HidePlaceholders: a book they
	// wanted matters more than one the server merely lacks.
	HideUserPlaceholders bool `json:"hide_user_placeholders"`
	// PdfFilter: default color filter for newly opened PDFs ("off", "auto",
	// "sepia", "dark", "black"); individual books can override it on the device.
	PdfFilter string `json:"pdf_filter"`
	// PdfFilterLightOnly: apply PdfFilter only to pages detected as mostly
	// light/white, leaving already-dark or image-heavy pages untouched.
	PdfFilterLightOnly bool `json:"pdf_filter_light_only"`
}

var prefFormats = []string{"last", "epub", "pdf"}
var prefPdfFilters = []string{"off", "auto", "sepia", "dark", "black"}

// maxGoal: the highest daily pages or yearly books goal.
const maxGoal = 1000

// hidesPlaceholders: u (nil: a guest) asked not to be shown placeholders.
func hidesPlaceholders(u *User) bool {
	if u == nil {
		return false
	}
	p, err := userPrefsFor(u)
	return err == nil && p.HidePlaceholders
}

// hidesUserPlaceholders: u (nil: a guest) asked not to be shown their own
// books not in this library (user_placeholders.go).
func hidesUserPlaceholders(u *User) bool {
	if u == nil {
		return false
	}
	p, err := userPrefsFor(u)
	return err == nil && p.HideUserPlaceholders
}

func defaultPrefs() userPrefs { return userPrefs{Format: "last", TrackReading: true, PdfFilter: "off"} }

func validPrefs(p userPrefs) bool {
	return slices.Contains(prefFormats, p.Format) &&
		slices.Contains(prefPdfFilters, p.PdfFilter) &&
		p.DailyPages >= 0 && p.DailyPages <= maxGoal && p.YearlyBooks >= 0 && p.YearlyBooks <= maxGoal
}

// userPrefsFor: u's preferences, the defaults where none are saved (or
// saved ones are no longer valid).
func userPrefsFor(u *User) (userPrefs, error) { return prefsOf(appDB, u.ID) }

// prefsOf: as userPrefsFor, by id and through q (a transaction's own
// connection: the app DB has only one).
func prefsOf(q rowQuerier, userID int64) (userPrefs, error) {
	var raw string
	err := q.QueryRow(`SELECT prefs FROM user_prefs WHERE user_id = ?`, userID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultPrefs(), nil
	}
	if err != nil {
		return defaultPrefs(), err
	}
	p := defaultPrefs()
	if json.Unmarshal([]byte(raw), &p) != nil || !validPrefs(p) {
		return defaultPrefs(), nil
	}
	return p, nil
}

// PUT /api/me/prefs: change the account's preferences. Fields left out
// keep their saved values (pages that know only some of them send only
// those).
func putPrefsHandler(w http.ResponseWriter, r *http.Request) {
	p, err := userPrefsFor(currentUser(r))
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&p); err != nil || !validPrefs(p) {
		http.Error(w, "invalid preferences", http.StatusBadRequest)
		return
	}
	js, err := json.Marshal(p)
	if err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	if _, err := appDB.Exec(`INSERT INTO user_prefs (user_id, prefs) VALUES (?, ?)
		ON CONFLICT (user_id) DO UPDATE SET prefs = excluded.prefs`, currentUser(r).ID, string(js)); err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// savedBook: a book to download ahead of time: On Deck, or on the user's
// Saved list and when it was saved.
type savedBook struct {
	UUID    string `json:"uuid"`
	Title   string `json:"title"`
	Authors string `json:"authors"`
	SavedAt int64  `json:"saved_at,omitempty"` // unix ms; none for On Deck
	// OnDeck: the next book of a series the user finished one of
	// (series_pins.go), which has no status of its own.
	OnDeck bool `json:"on_deck,omitempty"`
}

// maxSavedBooks: the most /api/me/saved-books lists in one answer. Any
// number of books can be saved; a device only downloads a few (web/prefs.ts
// offers up to 50), so it asks for just those (?limit=).
const maxSavedBooks = 500

// GET /api/me/saved-books?limit=N: the first N books of Discover's "On deck
// / Saved for later" row, for the books kept on a device ahead of time
// (web/book-sync.ts): the On Deck books (the next in the series the user
// finished one of), then the Saved list in its page's order (oldest saved
// first unless arranged, list_order.go). Oldest, so saving more books later
// doesn't swap one download for another. Books not in the library yet
// (placeholders) are left out: nothing to download. Tagged: 304 when the
// device's copy is current.
func savedBooksHandler(w http.ResponseWriter, r *http.Request) {
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit < 1 || limit > maxSavedBooks {
		http.Error(w, "limit: 1 to "+strconv.Itoa(maxSavedBooks), http.StatusBadRequest)
		return
	}
	u := currentUser(r)
	// Statuses only: nothing here needs reading positions (userStatuses).
	done := timeStage(r, "marks")
	marks, active, err := userStatuses(u)
	done()
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	done = timeStage(r, "ondeck")
	deck, err := onDeck(u, marks, active)
	done()
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	out := make([]savedBook, 0, limit)
	listed := map[string]bool{}
	for _, b := range deck {
		if len(out) == limit {
			break
		}
		if b.Placeholder != nil || b.SeriesCard != nil {
			continue
		}
		listed[b.UUID] = true
		out = append(out, savedBook{UUID: b.UUID, Title: b.Title, Authors: b.Authors, OnDeck: true})
	}
	// The whole list, not just limit rows: placeholders, series and books
	// already On Deck are skipped, and mustn't take a download's place.
	done = timeStage(r, "saved")
	rows, err := appDB.Query(`SELECT book_uuid, updated_at FROM reading_status
		WHERE user_id = ? AND status = 'wanted' `+wantedOrder, u.ID)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	var uuids []string
	at := map[string]int64{}
	for rows.Next() {
		var uuid string
		var t int64
		if rows.Scan(&uuid, &t) == nil && !listed[uuid] {
			uuids = append(uuids, uuid)
			at[uuid] = t * 1000
		}
	}
	rows.Close()
	done()
	done = timeStage(r, "books")
	for len(out) < limit && len(uuids) > 0 {
		chunk := uuids[:min(len(uuids), limit)]
		uuids = uuids[len(chunk):]
		books, err := booksByUUIDs(chunk)
		if err != nil {
			http.Error(w, "query failed", http.StatusInternalServerError)
			return
		}
		for _, b := range books {
			if len(out) == limit {
				break
			}
			if b.Placeholder != nil || b.SeriesCard != nil {
				continue // nothing to download
			}
			out = append(out, savedBook{UUID: b.UUID, Title: b.Title, Authors: b.Authors, SavedAt: at[b.UUID]})
		}
	}
	done()
	writeJSONTagged(w, r, out)
}

// GET /preferences: the page; open to guests, whose preferences are all
// kept in their browser.
func preferencesPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	logErr(templates.ExecuteTemplate(w, "preferences.html", map[string]any{"Title": SiteTitle}), "render preferences")
}

// newAccountCookie marks a browser that has just made an account, so the
// preferences it had while signed out carry over to it (web/prefs.ts reads
// and clears it). Signing in to an existing account never sets it: that
// account's own preferences stand. Not a secret, so script may read it.
const newAccountCookie = "cf-new-account"

func markNewAccount(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: newAccountCookie, Value: "1", Path: "/", MaxAge: int((10 * time.Minute).Seconds()),
		Secure: secureCookies(r), SameSite: http.SameSiteLaxMode,
	})
}
