package main

// GET /api/me/home: what the Discover page shows a signed-in user that's
// theirs (docs/notes/Discover.md, section 4), in one request:
//   - marks: the same as /api/me/reading, for every card on the page;
//   - reading: every book being read, most recently active first (the newer
//     of the status change and the last position, from any device): the
//     desk scrolls through them all, as /me/reading lists them;
//   - wanted: every book saved to read, in its page's order (oldest first
//     unless arranged): Up next scrolls through them all;
//   - on_deck: the next book of each series the user finished one of
//     (series_pins.go), shown before wanted in Up next;
//   - progress: where each book being read or paused is up to, when, and on
//     what (the reading desk and Finish what you started);
//   - start: a reader link for each book Up next shows (on_deck, wanted);
//   - series: the series of each book of Up next that's in one;
//   Up next leaves out books not in the library yet (placeholders): it's
//   what to read next, from what's here;
//   - paused: the paused books, most recently paused first;
//   - because: "Because you read X" rows (recommend.go becauseRows);
//   - the page's layout and hidden tags (home_layout.go);
// each capped, with the full counts for "See all". Book details come from
// the catalog: nothing is read from the library.
//
// GET /api/books?uuids=a,b,…: grid entries for up to maxBookLookup books
// (the Discover page's "on this device" row for signed-out visitors).

import (
	"math"
	"net/http"
	"slices"
	"strings"
)

const (
	homeRowMax = 20
	// moreShelvesMax: shelves in Discover's "More shelves" row.
	moreShelvesMax = 12
	maxBookLookup  = 50
)

type homeAnswer struct {
	Marks        readingMarks `json:"marks"`
	Reading      []Book       `json:"reading"`
	ReadingCount int          `json:"reading_count"`
	Wanted       []Book       `json:"wanted"`
	WantedCount  int          `json:"wanted_count"`
	OnDeck       []Book       `json:"on_deck"`
	// Where each book being read or paused is up to (homeProgress).
	Progress map[string]homeProgress `json:"progress"`
	// A reader link for each book of Up next (on_deck, then wanted), its
	// first readable format; missing when no reader opens it.
	Start map[string]string `json:"start"`
	// The series of each book of Up next (and Reading) that's in one (uuid -> name).
	Series map[string]string `json:"series"`
	// In-memory catalog metadata for the hero book (tags, publisher).
	HeroTags      []string `json:"hero_tags,omitempty"`
	HeroPublisher string   `json:"hero_publisher,omitempty"`
	Paused        []Book   `json:"paused"`
	PausedCount int               `json:"paused_count"`
	// "Because you read X" rows, none of Recommended's books.
	Because []becauseRow `json:"because"`
	// The shelf rows: pinned ones, and featured ones not unpinned
	// (shelf_pins.go).
	Shelves []homeShelf `json:"shelves"`
	// More shelves: global and shared shelves not on the page, to find
	// (shelf_pins.go moreShelves).
	MoreShelves []homeShelf `json:"more_shelves"`
	// Recommended for you, and the user's strongest tags (recommend.go).
	Recommended []recBook `json:"recommended"`
	Tags        []string  `json:"tags"`
	// New from what you follow (aggregate_favorites.go), why each, and whether the
	// user follows any author or series (none: the row says how to).
	Followed    []Book            `json:"followed"`
	FollowedWhy map[string]string `json:"followed_why"` // uuid -> "author" or "series"
	Following   bool              `json:"following"`
	// How the user arranged the page, and the tags they want no "More in"
	// rows for (home_layout.go).
	Layout     homeLayout `json:"layout"`
	HiddenTags []string   `json:"hidden_tags"`
}

// homeProgress: a book's latest position, as the reading desk shows it.
type homeProgress struct {
	Percent float64 `json:"percent"`
	At      int64   `json:"at"`               // ms
	Device  string  `json:"device,omitempty"` // KOReader's; "" for the web readers
	Format  string  `json:"format,omitempty"`
}

// upNextMax: the books of Up next a start link is sent for (the spread's
// Start reading, with nothing being read, uses the first that has one).
const upNextMax = 8

func homeHandler(w http.ResponseWriter, r *http.Request) {
	done := timeStage(r, "marks")
	marks, active, positions, err := userReadingProgress(currentUser(r))
	done()
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	newestFirst := func(uuids []string) []string {
		out := slices.Clone(uuids)
		slices.SortStableFunc(out, func(a, b string) int {
			if active[a] != active[b] {
				if active[a] > active[b] {
					return -1
				}
				return 1
			}
			return strings.Compare(a, b)
		})
		return out
	}
	reading := make([]string, 0, len(marks.Reading))
	for uuid := range marks.Reading {
		reading = append(reading, uuid)
	}
	reading = newestFirst(reading)
	done = timeStage(r, "saved")
	wanted, err := wantedInOrder(currentUser(r)) // as arranged on its page (list_order.go)
	done()
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	if hidesPlaceholders(currentUser(r)) { // books not in the library yet (prefs.go)
		wanted = slices.DeleteFunc(wanted, func(id string) bool { return placeholderByUUID(id) != nil })
	}
	if hidesUserPlaceholders(currentUser(r)) { // the user's own, brought from another server (user_placeholders.go)
		wanted = slices.DeleteFunc(wanted, func(id string) bool { return isUserPlaceholderOf(currentUser(r), id) })
	}

	paused := newestFirst(marks.Paused)
	ans := homeAnswer{Marks: marks, ReadingCount: len(reading), WantedCount: len(wanted), PausedCount: len(paused),
		Progress: map[string]homeProgress{}, Start: map[string]string{}, Series: map[string]string{}}
	for _, uuid := range append(slices.Clone(reading), paused...) {
		if p, ok := positions[uuid]; ok {
			ans.Progress[uuid] = homeProgress{Percent: math.Round(p.Percent*1000) / 1000, At: p.UpdatedAt, Device: p.Device, Format: p.Format}
		}
	}
	done = timeStage(r, "rows")
	if ans.Reading, err = booksByUUIDsFor(currentUser(r), reading); err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	if ans.Wanted, err = booksByUUIDsFor(currentUser(r), wanted); err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	if ans.Paused, err = booksByUUIDsFor(currentUser(r), paused[:min(len(paused), homeRowMax)]); err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	done()
	done = timeStage(r, "ondeck")
	ans.OnDeck, err = onDeck(currentUser(r), marks, active)
	done()
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	// Up next is what to read next from the library: no placeholders.
	notHere := func(b Book) bool { return b.Placeholder != nil || b.SeriesCard != nil }
	ans.OnDeck = slices.DeleteFunc(ans.OnDeck, notHere)
	ans.Wanted = slices.DeleteFunc(ans.Wanted, notHere)
	ans.WantedCount = len(ans.Wanted)
	c := currentCatalog()
	for _, b := range ans.Reading {
		if slot, ok := c.byUUID[b.UUID]; ok && c.books[slot].Series != 0 {
			if name := c.seriesNames[c.books[slot].Series]; name != "" {
				ans.Series[b.UUID] = name
			}
		}
	}
	for i, b := range append(slices.Clone(ans.OnDeck), ans.Wanted...) {
		if i < upNextMax {
			if url := resumeURL(b.UUID, ""); url != "" {
				ans.Start[b.UUID] = url
			}
		}
		if slot, ok := c.byUUID[b.UUID]; ok && c.books[slot].Series != 0 {
			if name := c.seriesNames[c.books[slot].Series]; name != "" {
				ans.Series[b.UUID] = name
			}
		}
	}
	heroUUID := ""
	if len(ans.Reading) > 0 {
		heroUUID = ans.Reading[0].UUID
	} else if len(ans.OnDeck) > 0 {
		heroUUID = ans.OnDeck[0].UUID
	} else if len(ans.Wanted) > 0 {
		heroUUID = ans.Wanted[0].UUID
	}
	if heroUUID != "" {
		if slot, ok := c.byUUID[heroUUID]; ok {
			cb := c.books[slot]
			if cb.Publisher != 0 {
				ans.HeroPublisher = c.publisherNames[cb.Publisher]
			}
			for _, tid := range cb.TagIDs {
				if name := c.tagNames[tid]; name != "" {
					ans.HeroTags = append(ans.HeroTags, name)
					if len(ans.HeroTags) >= 5 {
						break
					}
				}
			}
		}
	}
	done = timeStage(r, "recommend")
	ans.Recommended, ans.Tags, ans.Because, err = userRecommend(currentUser(r), marks)
	done()
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	done = timeStage(r, "followed")
	ans.Followed, ans.FollowedWhy, ans.Following, err = followedBooks(currentUser(r), marks, homeRowMax)
	done()
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	done = timeStage(r, "shelves")
	ans.Shelves, err = pinnedShelves(currentUser(r), shelfRowsMax)
	if err == nil {
		ans.MoreShelves, err = moreShelves(currentUser(r), moreShelvesMax)
	}
	done()
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	done = timeStage(r, "layout")
	ans.Layout, err = userHomeLayout(currentUser(r))
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	ans.HiddenTags, err = userHiddenTags(currentUser(r))
	done()
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, ans)
}

// booksHandler answers grid entries for the books named, in that order,
// skipping any the catalog doesn't have. Behind the catalog's own guard (withAuth:
// sign-in unless -public), like the page files it stands in for.
func booksHandler(w http.ResponseWriter, r *http.Request) {
	var uuids []string
	for _, u := range strings.Split(r.URL.Query().Get("uuids"), ",") {
		if u = strings.TrimSpace(u); u != "" && !slices.Contains(uuids, u) {
			uuids = append(uuids, u)
		}
	}
	if len(uuids) > maxBookLookup {
		http.Error(w, "too many books", http.StatusBadRequest)
		return
	}
	// From the catalog only: anyone who can browse may ask, and an unknown
	// id shouldn't cost a read of the library.
	c := currentCatalog()
	books := make([]Book, 0, len(uuids))
	for _, u := range uuids {
		if b, ok := c.lookup(u); ok {
			books = append(books, b.Book)
		}
	}
	w.Header().Set("Cache-Control", "private, max-age=60")
	writeJSON(w, http.StatusOK, books)
}
