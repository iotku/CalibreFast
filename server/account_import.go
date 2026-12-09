package main

// Importing an account: the other half of account_export.go. A user who
// exported their account on another CalibreFast server (or this one) brings
// it here a part at a time (account_format.go), each one its own request:
//
//   GET  /account/move: the page (templates/account-move.html,
//     web/account-move.ts): export, and import with a preview.
//   POST /api/me/account-import/preview: one part (its JSON as the body);
//     answers what each book is here (the tiers below), what would be
//     written and what's refused. Nothing is kept: the import is run in a
//     transaction that is rolled back.
//   POST /api/me/account-import {"part": …, "overrides": {uuid: uuid|""}}:
//     the same, kept. overrides: the user's choices from the preview (a
//     title match unticked, a candidate picked for an ambiguous book).
//
// Each book in a part is matched to a book here, first hit wins:
//
//   same        its uuid is a library book here (the same library)
//   merged      … one since merged into another (book_redirects.go)
//   placeholder its uuid is a global placeholder here
//   digest      one of its files is a library file here (book_digests)
//   isbn        one of its ISBNs is one library book's (or placeholder's)
//   title       its title and an author are one library book's
//   ambiguous   several books could be it: the user picks, or it's kept apart
//   none        not here: a user placeholder (user_placeholders.go) keeps
//               the user's data about it under its own uuid
//
// The first four are exact: the same book or file, so reading positions are
// kept. A book matched otherwise keeps its percentage but not its position,
// as moveUserBookData does. Rows are written straight onto the book they end
// up on, with moveUserBookData's merge rules: favorites a union; the newer
// status and progress win; bookmarks and highlights added unless their
// client id is there (a tombstone wins); reading activity and events added
// once (a second import adds nothing, rather than counting twice);
// not-interested, dismissed and mark changes kept. (Writing under the old
// uuid and then moving would count a re-import as new writes, and sum the
// reading time twice.)
//
// Account settings (part 1): preferences only where the user has none of
// their own for that key; the time zone and Home layout only if unset;
// hidden tags, pins and favorite authors, series, … added (a favorite the
// user removed here stays removed). Shelves are matched by name among the
// user's own, or made.
//
// Order (list_order.go): imported positions go in unchanged into a list
// the user hasn't arranged; into one they have, after their own, shifted by
// the list's MAX(position)+1, worked out once per list per export and kept
// in account_imports.order_shift so every part of an export uses the same.
//
// Limits (flags in main.go, accountMove): the body is at most
// -account-import-part-mb; each user may store at most -account-import-max-mb
// through imports in all (counted from the rows actually written, so a
// re-import costs nothing; lifetime: deleting doesn't give it back), and
// have at most -account-import-max-placeholders user placeholders; one
// import at a time per user, 30 applies an hour. Caps that don't depend on
// size (books per part, rows per book, string lengths, shelves) are checked
// as the part is read: rows past them are refused, and the preview lists
// them.
//
// The file is hostile: every uuid is checked (validImportUUID), every value
// against an allow-list or a length, identities cleaned
// (cleanUserPlaceholderMeta) before they're stored; the page shows it all
// through DOM text only.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/iotku/CalibreFast/pkg/isbn"
	"github.com/iotku/CalibreFast/pkg/textkey"
)

// Caps on one part, whatever its size.
const (
	maxImportBooks       = 50000 // books in one part
	maxImportProgress    = 50    // reading positions per book (one per format)
	maxImportActivity    = 20000 // reading activity rows per book (days × browsers)
	maxImportEvents      = 1000  // started/finished events per book
	maxImportMarks       = 2     // mark_changes per book: favorite, status
	maxImportHiddenTags  = 1000
	maxImportClientID    = 64
	maxImportPrefsBytes  = 4 << 10
	maxImportLayoutBytes = 128 << 10
	maxImportPosition    = 1_000_000_000 // a list position, either way
	maxImportDayPages    = 100_000       // pages per day, book and browser
	maxImportDaySeconds  = 24 * 60 * 60
	maxImportRefusals    = 20 // refusal messages kept per book
	maxImportCandidates  = 10 // books offered for an ambiguous one
	// importOverridesSlack: room for the apply request's overrides, next to
	// the part itself (the page sends only the choices the user changed).
	importOverridesSlack = 8 << 20
	// importClockSkew: how far ahead of ours the other server's clock may be.
	importClockSkew = 24 * 60 * 60 * 1000
)

var (
	accountImportsRunning = newOneAtATime()
	// accountImportLimiter: applies per user per hour.
	accountImportLimiter = &limiter{hits: map[string][]time.Time{}, max: 30, window: time.Hour, nowFunc: time.Now}
	// accountPreviewLimiter: previews per user per hour: each runs the
	// import (and throws it away).
	accountPreviewLimiter = &limiter{hits: map[string][]time.Time{}, max: 120, window: time.Hour, nowFunc: time.Now}
)

var exportIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// The tiers, as the preview names them.
const (
	tierSame        = "same"
	tierMerged      = "merged"
	tierPlaceholder = "placeholder"
	tierDigest      = "digest"
	tierISBN        = "isbn"
	tierTitle       = "title"
	tierAmbiguous   = "ambiguous"
	tierNone        = "none"
)

// ---------------------------------------------------------------------------
// Reading a part
// ---------------------------------------------------------------------------

// importPart: a part as read and checked: only what may be written is left.
type importPart struct {
	head     accountPart // the header (no books, no settings)
	account  *importSettings
	shelves  []accountShelf // checked, by Key
	shelfKey map[int]int    // Key -> index in shelves
	books    []importBook
	refused  []string // what isn't about one book
	worst    int64    // the most the part could store, in bytes
}

// importSettings: part 1's account settings, checked.
type importSettings struct {
	prefs      map[string]json.RawMessage // known keys only, each valid alone
	timeZone   string
	homeLayout *homeLayout
	hiddenTags []string
	tagPins    []accountPin
	seriesPins []accountPin
	aggFavs    []accountAggFavorite
}

// importBook: one book, checked. bad: refused whole.
type importBook struct {
	accountBook
	refused []string
	bad     bool
}

func (b *importBook) refuse(format string, args ...any) {
	if len(b.refused) < maxImportRefusals {
		b.refused = append(b.refused, fmt.Sprintf(format, args...))
	} else if len(b.refused) == maxImportRefusals {
		b.refused = append(b.refused, "… and more")
	}
}

// importErr: a request the part can't be read from, with its status.
type importErr struct {
	code int
	msg  string
}

func (e *importErr) Error() string { return e.msg }

// importTimeOK: a timestamp from the file (seconds or milliseconds) that
// could be one: not negative, not in the future.
func importTimeOK(t, nowMS int64) bool { return t >= 0 && t <= nowMS+importClockSkew }

func importPosOK(p *int64) bool {
	return p == nil || (*p >= -maxImportPosition && *p <= maxImportPosition)
}

func clientIDOK(id string) bool { return id != "" && len(id) <= maxImportClientID && utf8Clean(id) }

// utf8Clean: s is valid UTF-8 without control characters (but line breaks
// and tabs).
func utf8Clean(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return r != '\n' && r != '\t' && unicode.IsControl(r)
	})
}

// checkImportHeader: p is a part of an account file this server reads.
func checkImportHeader(p *accountPart) error {
	switch {
	case p.Format != accountFileFormat:
		return &importErr{http.StatusBadRequest, "This isn't a CalibreFast account file."}
	case p.Version > accountFileVersion:
		return &importErr{http.StatusBadRequest, fmt.Sprintf("This account file was made by a newer CalibreFast (format %d). Update this server, or export again from an older one.", p.Version)}
	case p.Version != accountFileVersion:
		return &importErr{http.StatusBadRequest, fmt.Sprintf("This account file's format (%d) isn't one this server reads.", p.Version)}
	case !exportIDRe.MatchString(p.ExportID):
		return &importErr{http.StatusBadRequest, "This account file has no valid export id."}
	case p.Part < 1 || p.Of < p.Part || p.Of > 9999:
		return &importErr{http.StatusBadRequest, "This account file's part number isn't valid."}
	}
	return nil
}

// cleanImportPart checks a decoded part, keeping what may be written and
// noting what's refused.
func cleanImportPart(p *accountPart) (*importPart, error) {
	if err := checkImportHeader(p); err != nil {
		return nil, err
	}
	nowMS := nowMilli()
	ip := &importPart{shelfKey: map[int]int{}}
	ip.head = accountPart{Format: p.Format, Version: p.Version, ExportID: p.ExportID, Part: p.Part, Of: p.Of,
		ExportedAt: p.ExportedAt, LibraryID: cleanUPText(p.LibraryID, maxUPShortTag)}
	if p.Account != nil {
		ip.account = cleanImportSettings(p.Account, nowMS, &ip.refused)
	}
	for _, s := range p.Shelves {
		name, desc, err := cleanShelfFields(cleanUPText(s.Name, maxShelfName*4), s.Description)
		switch {
		case s.Key <= 0:
			ip.refused = append(ip.refused, "a shelf without a key")
		case hasKey(ip.shelfKey, s.Key):
			ip.refused = append(ip.refused, fmt.Sprintf("shelf %q: listed twice", name))
		case err != nil:
			ip.refused = append(ip.refused, "a shelf: "+err.Error())
		case !utf8Clean(desc) && desc != "":
			ip.refused = append(ip.refused, fmt.Sprintf("shelf %q: its description isn't text", name))
		case !importPosOK(s.Position) || !importPosOK(s.PinPosition) || !importTimeOK(s.CreatedAt, nowMS):
			ip.refused = append(ip.refused, fmt.Sprintf("shelf %q: its place or date isn't valid", name))
		case len(ip.shelves) >= maxShelvesPerUser:
			ip.refused = append(ip.refused, fmt.Sprintf("shelf %q: more than %d shelves", name, maxShelvesPerUser))
		default:
			s.Name, s.Description = name, desc
			ip.shelfKey[s.Key] = len(ip.shelves)
			ip.shelves = append(ip.shelves, s)
		}
	}
	books := p.Books
	if len(books) > maxImportBooks {
		ip.refused = append(ip.refused, fmt.Sprintf("%d books past this server's limit of %d in one part: export again in smaller parts", len(books)-maxImportBooks, maxImportBooks))
		books = books[:maxImportBooks]
	}
	ip.books = make([]importBook, 0, len(books))
	for _, b := range books {
		ip.books = append(ip.books, cleanImportBook(b, ip.shelfKey, nowMS))
	}
	// The most it could store: every row it has left, encoded.
	enc, err := json.Marshal(struct {
		A *importSettings
		S []accountShelf
		B []importBook
	}{ip.account, ip.shelves, ip.books})
	if err != nil {
		return nil, err
	}
	ip.worst = int64(len(enc))
	if ip.account != nil {
		enc, _ := json.Marshal(ip.account.prefs)
		ip.worst += int64(len(enc))
		if ip.account.homeLayout != nil {
			enc, _ := json.Marshal(ip.account.homeLayout)
			ip.worst += int64(len(enc))
		}
		for _, list := range [][]accountPin{ip.account.tagPins, ip.account.seriesPins} {
			enc, _ := json.Marshal(list)
			ip.worst += int64(len(enc))
		}
		enc, _ = json.Marshal(ip.account.aggFavs)
		ip.worst += int64(len(enc)) + int64(len(ip.account.timeZone))
		for _, t := range ip.account.hiddenTags {
			ip.worst += int64(len(t))
		}
	}
	return ip, nil
}

// prefKeys: userPrefs' JSON keys: the only preferences imported.
var prefKeys = func() map[string]bool {
	out := map[string]bool{}
	t := reflect.TypeFor[userPrefs]()
	for i := range t.NumField() {
		if k, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); k != "" && k != "-" {
			out[k] = true
		}
	}
	return out
}()

func cleanImportSettings(a *accountSettings, nowMS int64, refused *[]string) *importSettings {
	s := &importSettings{prefs: map[string]json.RawMessage{}}
	refuse := func(format string, args ...any) {
		if len(*refused) < maxImportRefusals*5 {
			*refused = append(*refused, fmt.Sprintf(format, args...))
		}
	}
	if len(a.Prefs) > 0 {
		var m map[string]json.RawMessage
		if len(a.Prefs) > maxImportPrefsBytes || json.Unmarshal(a.Prefs, &m) != nil {
			refuse("preferences: not readable")
		}
		for k, v := range m {
			p := defaultPrefs()
			one, _ := json.Marshal(map[string]json.RawMessage{k: v})
			if !prefKeys[k] || json.Unmarshal(one, &p) != nil || !validPrefs(p) {
				refuse("preference %q: not one this server has, or not valid", cleanUPText(k, 64))
				continue
			}
			s.prefs[k] = v
		}
	}
	if a.TimeZone != "" {
		if _, ok := validZone(a.TimeZone); ok {
			s.timeZone = a.TimeZone
		} else {
			refuse("time zone %q: not one this server knows", cleanUPText(a.TimeZone, maxZoneLen))
		}
	}
	if len(a.HomeLayout) > 0 {
		var l homeLayout
		err := json.Unmarshal(a.HomeLayout, &l)
		l.Hidden = slices.DeleteFunc(l.Hidden, func(h string) bool { return h == "ondeck" })
		if l.Order == nil {
			l.Order = []string{}
		}
		if l.Hidden == nil {
			l.Hidden = []string{}
		}
		if len(a.HomeLayout) > maxImportLayoutBytes || err != nil || !validLayout(l) ||
			slices.ContainsFunc(l.Order, func(id string) bool { return !utf8Clean(id) }) {
			refuse("Home layout: not valid")
		} else {
			s.homeLayout = &l
		}
	}
	name := func(n string) (string, bool) {
		c := cleanUPText(n, maxDiscoverTagNameLen)
		return c, c != "" && c == strings.TrimSpace(n)
	}
	for _, t := range a.HiddenTags {
		if c, ok := name(t); !ok {
			refuse("hidden tag %q: not valid", c)
		} else if len(s.hiddenTags) >= maxImportHiddenTags {
			refuse("hidden tag %q: more than %d", c, maxImportHiddenTags)
		} else if !slices.ContainsFunc(s.hiddenTags, func(o string) bool { return strings.EqualFold(o, c) }) {
			s.hiddenTags = append(s.hiddenTags, c)
		}
	}
	pins := func(in []accountPin, what string) []accountPin {
		var out []accountPin
		for _, p := range in {
			c, ok := name(p.Name)
			switch {
			case !ok || !importPosOK(p.Position):
				refuse("%s %q: not valid", what, c)
			case len(out) >= maxOrderIDs:
				refuse("%s %q: more than %d", what, c, maxOrderIDs)
			case slices.ContainsFunc(out, func(o accountPin) bool { return strings.EqualFold(o.Name, c) }):
			default:
				p.Name = c
				out = append(out, p)
			}
		}
		return out
	}
	s.tagPins = pins(a.TagPins, "pinned tag")
	s.seriesPins = pins(a.SeriesPins, "pinned series")
	for _, f := range a.AggregateFavorites {
		c, ok := name(f.Name)
		switch {
		case categoryByKey(f.Kind) == nil:
			refuse("favorite %q: not a kind of favorite this server has", c)
		case !ok || !importPosOK(f.Position) || !importTimeOK(f.CreatedAt, nowMS):
			refuse("favorite %q: not valid", c)
		case len(s.aggFavs) >= maxAggFavorites:
			refuse("favorite %q: more than %d", c, maxAggFavorites)
		default:
			f.Name, f.Origin = c, ""
			s.aggFavs = append(s.aggFavs, f)
		}
	}
	return s
}

// cleanImportBook: b with only the rows that may be written, the rest
// refused (and said why).
func cleanImportBook(in accountBook, shelfKey map[int]int, nowMS int64) importBook {
	b := importBook{accountBook: accountBook{UUID: in.UUID, Kind: in.Kind, Identity: cleanUserPlaceholderMeta(in.Identity)}}
	if !validImportUUID(in.UUID) {
		b.bad, b.UUID = true, ""
		b.refuse("a book with an id that isn't a book id")
		return b
	}
	if !slices.Contains([]string{"book", "placeholder", "user_placeholder"}, in.Kind) {
		b.bad = true
		b.refuse("not a kind of book this server knows")
		return b
	}
	timeOK := func(t int64) bool { return importTimeOK(t, nowMS) }

	if f := in.Favorite; f != nil {
		if timeOK(f.CreatedAt) && importPosOK(f.Position) {
			b.Favorite = f
		} else {
			b.refuse("favorite: its date or place isn't valid")
		}
	}
	if s := in.Status; s != nil {
		if readingStatuses[s.Status] && (s.Source == "manual" || s.Source == "auto") && timeOK(s.UpdatedAt) && importPosOK(s.Position) {
			b.Status = s
		} else {
			b.refuse("reading status: not valid")
		}
	}
	for _, p := range in.Progress {
		switch {
		case !validFormat(p.Format) || len(p.Position) > maxPositionLen || !utf8Clean(p.Position) ||
			math.IsNaN(p.Percent) || p.Percent < 0 || p.Percent > 1 || !timeOK(p.UpdatedAt):
			b.refuse("reading position (%s): not valid", cleanUPText(p.Format, 16))
		case slices.ContainsFunc(b.Progress, func(q accountProgress) bool { return q.Format == p.Format }):
			b.refuse("reading position (%s): listed twice", p.Format)
		case len(b.Progress) >= maxImportProgress:
			b.refuse("reading position (%s): more than %d", p.Format, maxImportProgress)
		default:
			b.Progress = append(b.Progress, p)
		}
	}
	for _, m := range in.Bookmarks {
		switch {
		case !clientIDOK(m.ClientID) || !validFormat(m.Format) || m.Position == "" || len(m.Position) > maxPositionLen ||
			!utf8Clean(m.Position) || len(m.Label) > maxLabelLen || !utf8Clean(m.Label) || !timeOK(m.CreatedAt):
			b.refuse("bookmark %q: not valid", cleanUPText(m.ClientID, maxImportClientID))
		case len(b.Bookmarks) >= maxBookmarksBook:
			b.refuse("bookmark %q: more than %d in one book", m.ClientID, maxBookmarksBook)
		default:
			b.Bookmarks = append(b.Bookmarks, m)
		}
	}
	for _, a := range in.Annotations {
		if a.Color == "" {
			a.Color = annotationColors[0]
		}
		switch {
		case !clientIDOK(a.ClientID) || !validFormat(a.Format) || a.Anchor == "" || len(a.Anchor) > maxAnchorLen ||
			!slices.Contains(annotationColors, a.Color) || a.Page < 0 || len(a.Chapter) > maxLabelLen ||
			!timeOK(a.CreatedAt) || !timeOK(a.UpdatedAt):
			b.refuse("highlight %q: not valid", cleanUPText(a.ClientID, maxImportClientID))
		case len(a.Text) > maxAnnotationText || len(a.Note) > maxAnnotationText:
			b.refuse("highlight %q: its text or note is longer than %d characters", a.ClientID, maxAnnotationText)
		case len(b.Annotations) >= maxAnnotationsBook:
			b.refuse("highlight %q: more than %d in one book", a.ClientID, maxAnnotationsBook)
		default:
			b.Annotations = append(b.Annotations, a)
		}
	}
	for _, a := range in.Activity {
		_, dayErr := time.Parse(dayLayout, a.Day)
		switch {
		case dayErr != nil || !clientIDOK(a.ClientID) || a.Pages < 0 || a.Pages > maxImportDayPages ||
			a.Seconds < 0 || a.Seconds > maxImportDaySeconds || !timeOK(a.UpdatedAt):
			b.refuse("reading activity on %q: not valid", cleanUPText(a.Day, 16))
		case len(b.Activity) >= maxImportActivity:
			b.refuse("reading activity on %q: more than %d days in one book", a.Day, maxImportActivity)
		default:
			b.Activity = append(b.Activity, a)
		}
	}
	for _, e := range in.Events {
		switch {
		case (e.Kind != "started" && e.Kind != "finished") || !timeOK(e.At):
			b.refuse("a started or finished date: not valid")
		case len(b.Events) >= maxImportEvents:
			b.refuse("started or finished dates: more than %d", maxImportEvents)
		default:
			b.Events = append(b.Events, e)
		}
	}
	for _, e := range in.Shelves {
		switch {
		case shelfKey == nil || !hasKey(shelfKey, e.Shelf) || !timeOK(e.AddedAt) || !importPosOK(e.Position):
			b.refuse("a place on a shelf: not valid, or the shelf isn't in this part")
		case slices.ContainsFunc(b.Shelves, func(o accountShelfEntry) bool { return o.Shelf == e.Shelf }):
		case len(b.Shelves) >= maxShelvesPerUser:
			b.refuse("shelves: more than %d", maxShelvesPerUser)
		default:
			b.Shelves = append(b.Shelves, e)
		}
	}
	if in.NotInterested != 0 {
		if timeOK(in.NotInterested) {
			b.NotInterested = in.NotInterested
		} else {
			b.refuse("not interested: its date isn't valid")
		}
	}
	if in.OnDeckDismiss != 0 {
		if timeOK(in.OnDeckDismiss) {
			b.OnDeckDismiss = in.OnDeckDismiss
		} else {
			b.refuse("dismissed from On deck: its date isn't valid")
		}
	}
	for _, m := range in.MarkChanges {
		switch {
		case (m.Field != "favorite" && m.Field != "status") || !timeOK(m.ChangedAt):
			b.refuse("a change date: not valid")
		case slices.ContainsFunc(b.MarkChanges, func(o accountMarkChange) bool { return o.Field == m.Field }),
			len(b.MarkChanges) >= maxImportMarks:
		default:
			b.MarkChanges = append(b.MarkChanges, m)
		}
	}
	return b
}

func hasKey(m map[int]int, k int) bool { _, ok := m[k]; return ok }

// ---------------------------------------------------------------------------
// Matching
// ---------------------------------------------------------------------------

// importLibBook: a library book or global placeholder, as matched against.
type importLibBook struct {
	UUID        string
	Title       string
	Authors     []string // comma form
	Placeholder bool
}

// importLibrary: this library, read once per request (metadata.db, and the
// global placeholders).
type importLibrary struct {
	books   map[string]*importLibBook
	isbns   map[string][]string         // ISBN-13 -> uuids that have it
	byFull  map[string][]*importLibBook // textkey.FullTitle -> library books
	byShort map[string][]*importLibBook // textkey.Title -> library books
	id      string                      // metadata.db library_id
}

func loadImportLibrary() (*importLibrary, error) {
	lib := &importLibrary{books: map[string]*importLibBook{}, isbns: map[string][]string{},
		byFull: map[string][]*importLibBook{}, byShort: map[string][]*importLibBook{}}
	addISBN := func(v, uuid string) {
		if n := isbn.Normalize(v); n != "" && !slices.Contains(lib.isbns[n], uuid) {
			lib.isbns[n] = append(lib.isbns[n], uuid)
		}
	}
	if calibreDB != nil {
		lib.id = calibreLibraryID()
		byID := map[int64]*importLibBook{}
		if err := eachRow(calibreDB.Query(`SELECT id, uuid, title FROM books`))(func(rows *sql.Rows) error {
			var id int64
			var b importLibBook
			var uuid sql.NullString
			if err := rows.Scan(&id, &uuid, &b.Title); err != nil {
				return err
			}
			if !uuid.Valid || uuid.String == "" {
				return nil
			}
			b.UUID = uuid.String
			byID[id] = &b
			lib.books[b.UUID] = &b
			return nil
		}); err != nil {
			return nil, err
		}
		if err := eachRow(calibreDB.Query(`SELECT l.book, ` + authorNameSQL + ` FROM books_authors_link l JOIN authors a ON a.id = l.author ORDER BY l.id`))(func(rows *sql.Rows) error {
			var id int64
			var name string
			if err := rows.Scan(&id, &name); err != nil {
				return err
			}
			if b := byID[id]; b != nil {
				b.Authors = append(b.Authors, name)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		if err := eachRow(calibreDB.Query(`SELECT book, val FROM identifiers WHERE type = 'isbn'`))(func(rows *sql.Rows) error {
			var id int64
			var v string
			if err := rows.Scan(&id, &v); err != nil {
				return err
			}
			if b := byID[id]; b != nil {
				addISBN(v, b.UUID)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		for _, b := range byID {
			if k := textkey.FullTitle(b.Title); k != "" {
				lib.byFull[k] = append(lib.byFull[k], b)
			}
			if k := textkey.Title(b.Title); k != "" {
				lib.byShort[k] = append(lib.byShort[k], b)
			}
		}
	}
	for _, p := range allPlaceholders() {
		if lib.books[p.UUID] != nil {
			continue
		}
		lib.books[p.UUID] = &importLibBook{UUID: p.UUID, Title: p.Meta.Title, Authors: p.Meta.Creators, Placeholder: true}
		for _, id := range p.Meta.Identifiers {
			if strings.EqualFold(strings.TrimSpace(id.Scheme), "isbn") {
				addISBN(id.Value, p.UUID)
			}
		}
	}
	return lib, nil
}

// titleMatches: the library books b could be by title and author
// (titleAuthorMatch, the placeholders' rule).
func (lib *importLibrary) titleMatches(m userPlaceholderMeta) []*importLibBook {
	full, short := textkey.FullTitle(m.Title), textkey.Title(m.Title)
	if full == "" || len(m.Authors) == 0 {
		return nil
	}
	var out []*importLibBook
	for _, list := range [][]*importLibBook{lib.byFull[full], lib.byShort[full], lib.byFull[short]} {
		for _, b := range list {
			if !slices.Contains(out, b) && titleAuthorMatch(m.Title, m.Authors, b.Title, b.Authors) {
				out = append(out, b)
			}
		}
	}
	slices.SortFunc(out, func(a, b *importLibBook) int { return strings.Compare(a.UUID, b.UUID) })
	return out
}

// importBookRef: a book here, as the preview shows it.
type importBookRef struct {
	UUID        string `json:"uuid"`
	Title       string `json:"title"`
	Authors     string `json:"authors,omitempty"`
	Placeholder bool   `json:"placeholder,omitempty"` // a global placeholder
	Href        string `json:"href"`
}

func (b *importLibBook) ref() importBookRef {
	href := "/book/get/" + url.PathEscape(b.UUID)
	if b.Placeholder {
		href = "/missing/" + url.PathEscape(b.UUID)
	}
	return importBookRef{UUID: b.UUID, Title: b.Title, Authors: strings.Join(b.Authors, " & "), Placeholder: b.Placeholder, Href: href}
}

// importMatch: what a book from the file is here.
type importMatch struct {
	tier       string
	exact      bool
	target     *importLibBook // nil: none here (or not chosen)
	candidates []*importLibBook
}

// matchImportBook finds b here (the tiers at the top). Reads the app DB:
// call it outside a transaction.
func matchImportBook(lib *importLibrary, b *accountBook) importMatch {
	if t := lib.books[b.UUID]; t != nil {
		if t.Placeholder {
			return importMatch{tier: tierPlaceholder, exact: true, target: t}
		}
		return importMatch{tier: tierSame, exact: true, target: t}
	}
	if to := mergedInto(b.UUID); to != "" {
		if t := lib.books[to]; t != nil && !t.Placeholder {
			return importMatch{tier: tierMerged, exact: true, target: t}
		}
	}
	var byDigest []*importLibBook
	for _, d := range b.Identity.Digests {
		uuids, err := scanStrings(appDB.Query(`SELECT DISTINCT book_uuid FROM book_digests WHERE digest = ?`, d))
		if err != nil {
			log.Println("account import: digests:", err)
			continue
		}
		for _, u := range uuids {
			if t := lib.books[u]; t != nil && !t.Placeholder && !slices.Contains(byDigest, t) {
				byDigest = append(byDigest, t)
			}
		}
	}
	if len(byDigest) == 1 {
		return importMatch{tier: tierDigest, exact: true, target: byDigest[0]}
	}
	var byISBN []*importLibBook
	for _, n := range b.Identity.ISBNs {
		if us := lib.isbns[n]; len(us) == 1 {
			if t := lib.books[us[0]]; t != nil && !slices.Contains(byISBN, t) {
				byISBN = append(byISBN, t)
			}
		}
	}
	if len(byISBN) == 1 {
		return importMatch{tier: tierISBN, target: byISBN[0]}
	}
	byTitle := lib.titleMatches(b.Identity)
	if len(byTitle) == 1 && len(byISBN) == 0 && len(byDigest) == 0 {
		return importMatch{tier: tierTitle, target: byTitle[0]}
	}
	var cands []*importLibBook
	for _, list := range [][]*importLibBook{byDigest, byISBN, byTitle} {
		for _, c := range list {
			if !slices.Contains(cands, c) && len(cands) < maxImportCandidates {
				cands = append(cands, c)
			}
		}
	}
	if len(cands) > 0 {
		return importMatch{tier: tierAmbiguous, candidates: cands}
	}
	return importMatch{tier: tierNone}
}

// ---------------------------------------------------------------------------
// Writing
// ---------------------------------------------------------------------------

// errImportAllowance: the part would take the user past their allowance.
var errImportAllowance = errors.New("import allowance used up")

// importWriter writes one part in one transaction, counting what it
// actually wrote.
type importWriter struct {
	tx     *sql.Tx
	uid    int64
	apply  bool  // false: a preview; the transaction is rolled back
	used   int64 // allowance used before this part
	limit  int64
	bytes  int64 // written by this part
	rows   int64
	shifts map[string]int64 // list -> position shift (account_imports.order_shift)
}

// rowSize: what a row from the file costs: its encoding (and its book's uuid).
func rowSize(v any, uuid string) int64 {
	b, _ := json.Marshal(v)
	return int64(len(b) + len(uuid))
}

// exec runs a write; a row it changed counts size against the allowance.
// Whether it changed one.
func (w *importWriter) exec(size int64, q string, args ...any) (bool, error) {
	res, err := w.tx.Exec(q, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	w.rows += n
	w.bytes += size
	if w.apply && w.used+w.bytes > w.limit {
		return true, errImportAllowance
	}
	return true, nil
}

// shift: list's position shift for this export: 0 when the user hasn't
// arranged it, else after their own (MAX(position)+1); worked out the
// first time it's needed and then kept. q gives the list's MAX(position).
func (w *importWriter) shift(list, q string, args ...any) (int64, error) {
	if s, ok := w.shifts[list]; ok {
		return s, nil
	}
	var m sql.NullInt64
	if err := w.tx.QueryRow(q, args...).Scan(&m); err != nil {
		return 0, err
	}
	s := int64(0)
	if m.Valid {
		s = m.Int64 + 1
	}
	w.shifts[list] = s
	return s, nil
}

func shiftPos(p *int64, s int64) any {
	if p == nil {
		return nil
	}
	return *p + s
}

// favSectionOf: the /me/favorites section kind is arranged in.
func favSectionOf(kind string) string {
	if kind == "author" || kind == "series" {
		return kind
	}
	return "other"
}

func (w *importWriter) pinsShift() (int64, error) {
	return w.shift("pins", `SELECT MAX(p) FROM (
		SELECT position AS p FROM shelf_pins WHERE user_id = ?1 AND pinned = 1
		UNION ALL SELECT position FROM tag_pins WHERE user_id = ?1
		UNION ALL SELECT position FROM series_pins WHERE user_id = ?1)`, w.uid)
}

// importAccountOut: what the account settings brought.
type importAccountOut struct {
	Prefs              int  `json:"prefs"` // preferences set
	TimeZone           bool `json:"time_zone"`
	HomeLayout         bool `json:"home_layout"`
	HiddenTags         int  `json:"hidden_tags"`
	TagPins            int  `json:"tag_pins"`
	SeriesPins         int  `json:"series_pins"`
	AggregateFavorites int  `json:"aggregate_favorites"`
	Shelves            int  `json:"shelves"` // made here
}

// writeSettings: part 1's account settings.
func (w *importWriter) writeSettings(s *importSettings, out *importAccountOut) error {
	if len(s.prefs) > 0 {
		var raw string
		err := w.tx.QueryRow(`SELECT prefs FROM user_prefs WHERE user_id = ?`, w.uid).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		have := map[string]json.RawMessage{}
		_ = json.Unmarshal([]byte(raw), &have) // unreadable: as none
		added := 0
		for k, v := range s.prefs {
			if _, ok := have[k]; !ok {
				have[k] = v
				added++
			}
		}
		p := defaultPrefs()
		js, _ := json.Marshal(have)
		if added > 0 && json.Unmarshal(js, &p) == nil && validPrefs(p) {
			if ok, err := w.exec(int64(len(js)), `INSERT INTO user_prefs (user_id, prefs) VALUES (?, ?)
				ON CONFLICT (user_id) DO UPDATE SET prefs = excluded.prefs WHERE prefs <> excluded.prefs`, w.uid, string(js)); err != nil {
				return err
			} else if ok {
				out.Prefs = added
			}
		}
	}
	if s.timeZone != "" {
		ok, err := w.exec(int64(len(s.timeZone)), `INSERT INTO user_time_zones (user_id, zone) VALUES (?, ?) ON CONFLICT (user_id) DO NOTHING`, w.uid, s.timeZone)
		if err != nil {
			return err
		}
		out.TimeZone = ok
	}
	if s.homeLayout != nil {
		js, _ := json.Marshal(s.homeLayout)
		ok, err := w.exec(int64(len(js)), `INSERT INTO home_layout (user_id, layout) VALUES (?, ?) ON CONFLICT (user_id) DO NOTHING`, w.uid, string(js))
		if err != nil {
			return err
		}
		out.HomeLayout = ok
	}
	for _, t := range s.hiddenTags {
		ok, err := w.exec(int64(len(t)), `INSERT INTO hidden_tags (user_id, name) VALUES (?, ?) ON CONFLICT DO NOTHING`, w.uid, t)
		if err != nil {
			return err
		}
		if ok {
			out.HiddenTags++
		}
	}
	for _, p := range s.tagPins {
		sh, err := w.pinsShift()
		if err != nil {
			return err
		}
		ok, err := w.exec(rowSize(p, ""), `INSERT INTO tag_pins (user_id, name, position) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
			w.uid, p.Name, shiftPos(posOrZero(p.Position), sh))
		if err != nil {
			return err
		}
		if ok {
			out.TagPins++
		}
	}
	for _, p := range s.seriesPins {
		sh, err := w.pinsShift()
		if err != nil {
			return err
		}
		ok, err := w.exec(rowSize(p, ""), `INSERT INTO series_pins (user_id, name, position, show_finished) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			w.uid, p.Name, shiftPos(posOrZero(p.Position), sh), p.ShowFinished)
		if err != nil {
			return err
		}
		if ok {
			out.SeriesPins++
		}
	}
	if len(s.aggFavs) > 0 {
		var live int
		if err := w.tx.QueryRow(`SELECT COUNT(*) FROM aggregate_favorites WHERE user_id = ? AND removed_at IS NULL`, w.uid).Scan(&live); err != nil {
			return err
		}
		for _, f := range s.aggFavs {
			if live >= maxAggFavorites {
				break // the rest: past the most a user may have
			}
			sec := favSectionOf(f.Kind)
			kinds := favSection(sec)
			q := `SELECT MAX(position) FROM aggregate_favorites WHERE user_id = ? AND kind IN (?` + strings.Repeat(",?", len(kinds)-1) + `)`
			args := []any{w.uid}
			for _, k := range kinds {
				args = append(args, k)
			}
			sh, err := w.shift("agg:"+sec, q, args...)
			if err != nil {
				return err
			}
			// A favorite removed here (a tombstone) stays removed.
			ok, err := w.exec(rowSize(f, ""), `INSERT INTO aggregate_favorites (user_id, kind, name, created_at, position) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT (user_id, kind, name) DO NOTHING`, w.uid, f.Kind, f.Name, f.CreatedAt, shiftPos(f.Position, sh))
			if err != nil {
				return err
			}
			if ok {
				out.AggregateFavorites++
				live++
			}
		}
		if out.AggregateFavorites > 0 {
			if err := touchFavs(w.tx, w.uid, nowMilli()); err != nil {
				return err
			}
		}
	}
	return nil
}

// posOrZero: p, or 0 for a pin without a place (pins always have one here).
func posOrZero(p *int64) *int64 {
	if p == nil {
		var z int64
		return &z
	}
	return p
}

// importShelves: the user's own shelves, matched by name, made as needed.
type importShelves struct {
	w      *importWriter
	part   *importPart
	byName map[string]int64 // lower-cased name -> id, the user's own
	byKey  map[int]int64    // the part's shelf key -> id here
	count  int
	made   int
	refuse func(string)
}

func newImportShelves(w *importWriter, part *importPart, refuse func(string)) (*importShelves, error) {
	s := &importShelves{w: w, part: part, byName: map[string]int64{}, byKey: map[int]int64{}, refuse: refuse}
	err := eachRow(w.tx.Query(`SELECT id, name FROM shelves WHERE owner_id = ? ORDER BY id`, w.uid))(func(rows *sql.Rows) error {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		s.count++
		if _, ok := s.byName[strings.ToLower(name)]; !ok {
			s.byName[strings.ToLower(name)] = id
		}
		return nil
	})
	return s, err
}

// id: the user's shelf for the part's shelf key: theirs by that name, or
// made now. 0 when it can't be (too many shelves).
func (s *importShelves) id(key int) (int64, error) {
	if id, ok := s.byKey[key]; ok {
		return id, nil
	}
	i, ok := s.part.shelfKey[key]
	if !ok {
		return 0, nil
	}
	sh := s.part.shelves[i]
	if id, ok := s.byName[strings.ToLower(sh.Name)]; ok {
		s.byKey[key] = id
		return id, nil
	}
	if s.count >= maxShelvesPerUser {
		s.refuse(fmt.Sprintf("shelf %q: you have %d shelves already, the most there can be", sh.Name, maxShelvesPerUser))
		s.byKey[key] = 0
		return 0, nil
	}
	sft, err := s.w.shift("shelves", `SELECT MAX(position) FROM shelves WHERE owner_id = ?`, s.w.uid)
	if err != nil {
		return 0, err
	}
	res, err := s.w.tx.Exec(`INSERT INTO shelves (owner_id, name, description, private, position, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		s.w.uid, sh.Name, sh.Description, sh.Private, shiftPos(sh.Position, sft), sh.CreatedAt, nowUnix())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	s.w.rows++
	s.w.bytes += rowSize(sh, "")
	if s.w.apply && s.w.used+s.w.bytes > s.w.limit {
		return 0, errImportAllowance
	}
	s.count++
	s.made++
	s.byName[strings.ToLower(sh.Name)] = id
	s.byKey[key] = id
	if sh.Pinned {
		ps, err := s.w.pinsShift()
		if err != nil {
			return 0, err
		}
		if _, err := s.w.exec(rowSize(sh.PinPosition, ""), `INSERT INTO shelf_pins (user_id, shelf_id, pinned, position) VALUES (?, ?, 1, ?)
			ON CONFLICT DO NOTHING`, s.w.uid, id, shiftPos(posOrZero(sh.PinPosition), ps)); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// writeBook writes b's rows onto uuid (b's own, or the book it matched;
// exact: the same book or file, so reading positions are kept). The rows
// it wrote.
func (w *importWriter) writeBook(b *importBook, uuid string, exact bool, shelves *importShelves) (int64, error) {
	before := w.rows
	uid := w.uid
	if f := b.Favorite; f != nil {
		sh, err := w.shift("favorites", `SELECT MAX(position) FROM favorites WHERE user_id = ?`, uid)
		if err != nil {
			return 0, err
		}
		if _, err := w.exec(rowSize(f, uuid), `INSERT INTO favorites (user_id, book_uuid, created_at, position) VALUES (?, ?, ?, ?)
			ON CONFLICT (user_id, book_uuid) DO NOTHING`, uid, uuid, f.CreatedAt, shiftPos(f.Position, sh)); err != nil {
			return 0, err
		}
	}
	if s := b.Status; s != nil {
		sh, err := w.shift("status:"+s.Status, `SELECT MAX(position) FROM reading_status WHERE user_id = ? AND status = ?`, uid, s.Status)
		if err != nil {
			return 0, err
		}
		if _, err := w.exec(rowSize(s, uuid), `INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at, position) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (user_id, book_uuid) DO UPDATE SET status = excluded.status, source = excluded.source,
				updated_at = excluded.updated_at, position = COALESCE(excluded.position, reading_status.position)
			WHERE excluded.updated_at > reading_status.updated_at`, uid, uuid, s.Status, s.Source, s.UpdatedAt, shiftPos(s.Position, sh)); err != nil {
			return 0, err
		}
	}
	for _, p := range b.Progress {
		pos := p.Position
		if !exact {
			pos = "" // another file: a CFI or page from it would open in the wrong place
		}
		if _, err := w.exec(rowSize(p, uuid), `INSERT INTO reading_progress (user_id, book_uuid, format, position, percent, updated_at) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (user_id, book_uuid, format) DO UPDATE SET position = excluded.position, percent = excluded.percent,
				updated_at = excluded.updated_at
			WHERE excluded.updated_at > reading_progress.updated_at`, uid, uuid, p.Format, pos, p.Percent, p.UpdatedAt); err != nil {
			return 0, err
		}
	}
	for _, m := range b.Bookmarks {
		if _, err := w.exec(rowSize(m, uuid), `INSERT INTO bookmarks (user_id, book_uuid, client_id, format, position, label, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (user_id, client_id) DO NOTHING`, uid, uuid, m.ClientID, m.Format, m.Position, m.Label, m.CreatedAt); err != nil {
			return 0, err
		}
	}
	for _, a := range b.Annotations {
		// A highlight already here, or deleted here (its tombstone), stays as it is.
		if _, err := w.exec(rowSize(a, uuid), `INSERT INTO annotations (user_id, book_uuid, client_id, format, anchor, text, note, color, chapter, page, created_at, updated_at, deleted)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0) ON CONFLICT (user_id, client_id) DO NOTHING`,
			uid, uuid, a.ClientID, a.Format, a.Anchor, a.Text, a.Note, a.Color, a.Chapter, a.Page, a.CreatedAt, a.UpdatedAt); err != nil {
			return 0, err
		}
	}
	for _, a := range b.Activity {
		if _, err := w.exec(rowSize(a, uuid), `INSERT INTO reading_activity (user_id, day, book_uuid, client_id, pages, seconds, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT DO NOTHING`, uid, a.Day, uuid, a.ClientID, a.Pages, a.Seconds, a.UpdatedAt); err != nil {
			return 0, err
		}
	}
	for _, e := range b.Events {
		if _, err := w.exec(rowSize(e, uuid), `INSERT OR IGNORE INTO reading_events (user_id, book_uuid, kind, at) VALUES (?, ?, ?, ?)`, uid, uuid, e.Kind, e.At); err != nil {
			return 0, err
		}
	}
	if b.NotInterested != 0 {
		if _, err := w.exec(rowSize(b.NotInterested, uuid), `INSERT OR IGNORE INTO not_interested (user_id, book_uuid, created_at) VALUES (?, ?, ?)`, uid, uuid, b.NotInterested); err != nil {
			return 0, err
		}
	}
	if b.OnDeckDismiss != 0 {
		if _, err := w.exec(rowSize(b.OnDeckDismiss, uuid), `INSERT OR IGNORE INTO on_deck_dismissed (user_id, book_uuid, created_at) VALUES (?, ?, ?)`, uid, uuid, b.OnDeckDismiss); err != nil {
			return 0, err
		}
	}
	for _, m := range b.MarkChanges {
		if _, err := w.exec(rowSize(m, uuid), `INSERT INTO mark_changes (user_id, book_uuid, field, changed_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (user_id, book_uuid, field) DO UPDATE SET changed_at = excluded.changed_at
			WHERE excluded.changed_at > mark_changes.changed_at`, uid, uuid, m.Field, m.ChangedAt); err != nil {
			return 0, err
		}
	}
	for _, e := range b.Shelves {
		id, err := shelves.id(e.Shelf)
		if err != nil {
			return 0, err
		}
		if id == 0 {
			continue
		}
		sh, err := w.shift("shelf:"+strconv.FormatInt(id, 10), `SELECT MAX(position) FROM shelf_books WHERE shelf_id = ?`, id)
		if err != nil {
			return 0, err
		}
		if _, err := w.exec(rowSize(e, uuid), `INSERT OR IGNORE INTO shelf_books (shelf_id, book_uuid, added_at, position) VALUES (?, ?, ?, ?)`,
			id, uuid, e.AddedAt, shiftPos(e.Position, sh)); err != nil {
			return 0, err
		}
	}
	return w.rows - before, nil
}

// ---------------------------------------------------------------------------
// Running an import
// ---------------------------------------------------------------------------

// importBookOut: one book in the answer.
type importBookOut struct {
	UUID       string          `json:"uuid"`
	Title      string          `json:"title"`
	Authors    string          `json:"authors,omitempty"`
	ISBNs      []string        `json:"isbns,omitempty"`
	Kind       string          `json:"kind"`
	Tier       string          `json:"tier"`
	Exact      bool            `json:"exact,omitempty"`
	Match      *importBookRef  `json:"match,omitempty"` // the book it matched (isbn, title, …)
	Candidates []importBookRef `json:"candidates,omitempty"`
	// Result: "matched" (onto a book here), "placeholder" (a user
	// placeholder), "refused".
	Result  string   `json:"result"`
	Target  string   `json:"target,omitempty"` // the uuid its data went onto
	Rows    int64    `json:"rows"`             // rows written (a preview: would be)
	Refused []string `json:"refused,omitempty"`
}

type importAllowanceOut struct {
	UsedBytes  int64 `json:"used_bytes"`  // before this part (a preview), after it (apply)
	LeftBytes  int64 `json:"left_bytes"`  // likewise
	LimitBytes int64 `json:"limit_bytes"` // the lifetime allowance
	Over       bool  `json:"over"`        // a preview: this part would go past it
}

// importReport: the answer to a preview or an apply.
type importReport struct {
	ExportID        string             `json:"export_id"`
	Part            int                `json:"part"`
	Of              int                `json:"of"`
	ExportedAt      int64              `json:"exported_at"`
	SameLibrary     bool               `json:"same_library"`
	Applied         bool               `json:"applied"`
	Books           []importBookOut    `json:"books"`
	Counts          map[string]int     `json:"counts"` // books per tier
	Matched         int                `json:"matched"`
	Placeholders    int                `json:"placeholders"`     // books kept as user placeholders
	NewPlaceholds   int                `json:"new_placeholders"` // of them, new here
	RefusedBooks    int                `json:"refused_books"`
	Account         *importAccountOut  `json:"account,omitempty"`
	Refused         []string           `json:"refused,omitempty"` // what isn't about one book
	RowsWritten     int64              `json:"rows_written"`
	BytesWritten    int64              `json:"bytes_written"`
	Allowance       importAllowanceOut `json:"allowance"`
	PlaceholderCap  int                `json:"placeholder_limit"`
	PlaceholderHave int                `json:"placeholders_have"` // the user's, before this part
	UnmatchedHref   string             `json:"unmatched_href"`
}

// errImportOverride: an override names a book that isn't one here.
var errImportOverride = errors.New("an override doesn't name a book in this library")

// importOrigin: what a user placeholder says it came from.
func importOrigin(p *accountPart) string {
	if p.ExportedAt > 0 {
		return "another server, exported " + time.Unix(p.ExportedAt, 0).UTC().Format("2006-01-02")
	}
	return "another server"
}

// runAccountImport imports part ip for u: matched, written and (apply)
// kept, or (a preview) rolled back. overrides: the user's choices, source
// uuid -> a book here, or "" for none (a user placeholder).
func runAccountImport(u *User, ip *importPart, overrides map[string]string, apply bool) (*importReport, error) {
	// Everything read from the app DB outside the transaction is read now:
	// it has one connection, which the transaction holds.
	lib, err := loadImportLibrary()
	if err != nil {
		return nil, err
	}
	matches := make([]importMatch, len(ip.books))
	for i := range ip.books {
		if !ip.books[i].bad {
			matches[i] = matchImportBook(lib, &ip.books[i].accountBook)
		}
	}
	for src, to := range overrides {
		if !validImportUUID(src) || (to != "" && lib.books[to] == nil) {
			return nil, errImportOverride
		}
	}
	mine := map[string]bool{}
	for _, p := range userPlaceholders(u.ID) {
		mine[p.UUID] = true
	}
	phHave := len(mine)
	var used int64
	if err := appDB.QueryRow(`SELECT COALESCE((SELECT bytes FROM account_import_usage WHERE user_id = ?), 0)`, u.ID).Scan(&used); err != nil {
		return nil, err
	}
	limit := importAllowance()
	if apply && used+ip.worst > limit {
		return nil, &importAllowanceErr{used: used, limit: limit, need: ip.worst}
	}
	var shiftRows []string
	if shiftRows, err = scanStrings(appDB.Query(`SELECT order_shift FROM account_imports WHERE user_id = ? AND export_id = ?`, u.ID, ip.head.ExportID)); err != nil {
		return nil, err
	}

	rep := &importReport{
		ExportID: ip.head.ExportID, Part: ip.head.Part, Of: ip.head.Of, ExportedAt: ip.head.ExportedAt,
		SameLibrary: ip.head.LibraryID != "" && ip.head.LibraryID == lib.id,
		Counts:      map[string]int{}, Refused: slices.Clone(ip.refused), Books: make([]importBookOut, 0, len(ip.books)),
		PlaceholderCap: accountMove.ImportMaxPlaceholders, PlaceholderHave: phHave, UnmatchedHref: "/me/unmatched",
	}

	tx, err := appDB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	w := &importWriter{tx: tx, uid: u.ID, apply: apply, used: used, limit: limit, shifts: map[string]int64{}}
	for _, s := range shiftRows {
		var m map[string]int64
		if json.Unmarshal([]byte(s), &m) == nil {
			for k, v := range m {
				if _, ok := w.shifts[k]; !ok {
					w.shifts[k] = v
				}
			}
		}
	}
	shelves, err := newImportShelves(w, ip, func(msg string) { rep.Refused = append(rep.Refused, msg) })
	if err != nil {
		return nil, err
	}
	if ip.account != nil {
		rep.Account = &importAccountOut{}
		if err := w.writeSettings(ip.account, rep.Account); err != nil {
			return nil, err
		}
		// Part 1 brings every shelf, empty ones too.
		for _, sh := range ip.shelves {
			if _, err := shelves.id(sh.Key); err != nil {
				return nil, err
			}
		}
	}

	origin := importOrigin(&ip.head)
	phCount := phHave
	for i := range ip.books {
		b := &ip.books[i]
		out := importBookOut{UUID: b.UUID, Title: b.Identity.Title, Authors: strings.Join(b.Identity.Authors, " & "),
			ISBNs: b.Identity.ISBNs, Kind: b.Kind, Refused: b.refused}
		if b.bad {
			out.Result, out.Tier = "refused", tierNone
			rep.RefusedBooks++
			rep.Books = append(rep.Books, out)
			continue
		}
		m := matches[i]
		out.Tier, out.Exact = m.tier, m.exact
		if m.target != nil {
			r := m.target.ref()
			out.Match = &r
		}
		for _, c := range m.candidates {
			out.Candidates = append(out.Candidates, c.ref())
		}
		rep.Counts[m.tier]++

		// Where its data goes: the match, unless the user chose otherwise
		// (only where the match isn't certain).
		target, exact := m.target, m.exact
		if to, ok := overrides[b.UUID]; ok && !m.exact {
			target, exact = lib.books[to], false // nil for "": a user placeholder
		}
		dest := b.UUID
		if target != nil {
			dest = target.UUID
		} else if !mine[b.UUID] {
			if phCount >= accountMove.ImportMaxPlaceholders {
				out.Result = "refused"
				out.Refused = append(out.Refused, fmt.Sprintf("not in this library, and you have %d books not in it already, the most there can be", accountMove.ImportMaxPlaceholders))
				rep.RefusedBooks++
				rep.Books = append(rep.Books, out)
				continue
			}
		}
		n, err := w.writeBook(b, dest, exact || dest == b.UUID, shelves)
		if err != nil {
			return nil, w.fail(err)
		}
		out.Rows, out.Target = n, dest
		if target != nil {
			out.Result = "matched"
			rep.Matched++
		} else {
			out.Result = "placeholder"
			rep.Placeholders++
			added, err := saveUserPlaceholder(tx, u.ID, b.UUID, b.Identity, origin)
			if err != nil {
				return nil, err
			}
			if added {
				js, _ := json.Marshal(b.Identity)
				w.rows++
				w.bytes += int64(len(js) + len(b.UUID))
				if apply && w.used+w.bytes > w.limit {
					return nil, w.fail(errImportAllowance)
				}
				out.Rows++
				phCount++
				mine[b.UUID] = true
				rep.NewPlaceholds++
			}
		}
		rep.Books = append(rep.Books, out)
	}

	shiftJS, _ := json.Marshal(w.shifts)
	now := nowUnix()
	if _, err := tx.Exec(`INSERT INTO account_imports (user_id, export_id, part, bytes_written, rows_written, order_shift, applied_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (user_id, export_id, part) DO UPDATE SET bytes_written = bytes_written + excluded.bytes_written,
			rows_written = rows_written + excluded.rows_written, order_shift = excluded.order_shift, applied_at = excluded.applied_at`,
		u.ID, ip.head.ExportID, ip.head.Part, w.bytes, w.rows, string(shiftJS), now); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`INSERT INTO account_import_usage (user_id, bytes, imports, last_at) VALUES (?, ?, 1, ?)
		ON CONFLICT (user_id) DO UPDATE SET bytes = bytes + excluded.bytes, imports = imports + 1, last_at = excluded.last_at`,
		u.ID, w.bytes, now); err != nil {
		return nil, err
	}
	rep.RowsWritten, rep.BytesWritten = w.rows, w.bytes
	if rep.Account != nil {
		rep.Account.Shelves = shelves.made
	}
	if apply {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		rep.Applied = true
		rep.Allowance = importAllowanceOut{UsedBytes: used + w.bytes, LeftBytes: max(0, limit-used-w.bytes), LimitBytes: limit}
	} else {
		rep.Allowance = importAllowanceOut{UsedBytes: used, LeftBytes: max(0, limit-used), LimitBytes: limit, Over: used+w.bytes > limit}
	}
	userPlaceholdersChanged()
	return rep, nil
}

// fail: err, as the allowance error with its figures when it's that.
func (w *importWriter) fail(err error) error {
	if errors.Is(err, errImportAllowance) {
		return &importAllowanceErr{used: w.used, limit: w.limit, need: w.bytes}
	}
	return err
}

// importAllowanceErr: the part would take the user past their allowance.
type importAllowanceErr struct{ used, limit, need int64 }

func (e *importAllowanceErr) Error() string {
	return fmt.Sprintf("This part could store up to %s, more than the %s left of your %s import allowance on this server (%s used). Nothing from it was stored. An admin can reset your allowance.",
		mbText(e.need), mbText(max(0, e.limit-e.used)), mbText(e.limit), mbText(e.used))
}

// mbText: n bytes as megabytes, as the flags count them.
func mbText(n int64) string {
	return strconv.FormatFloat(float64(n)/float64(accountMB), 'f', 1, 64) + " MB"
}

// ---------------------------------------------------------------------------
// HTTP
// ---------------------------------------------------------------------------

// accountMovePageData: templates/account-move.html.
type accountMovePageData struct {
	Title    string
	ExportOn bool
	ImportOn bool
}

// GET /account/move: export and import (web/account-move.ts). Loads with
// import off too, and says so.
func accountMovePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	logErr(templates.ExecuteTemplate(w, "account-move.html", accountMovePageData{
		Title: "Move your account — " + SiteTitle, ExportOn: accountMove.Export, ImportOn: accountMove.Import,
	}), "render account move page")
}

// readImportBody decodes the request: a part (preview) or {part,
// overrides} (apply), within the part limit.
func readImportBody(w http.ResponseWriter, r *http.Request, withOverrides bool) (*importPart, map[string]string, bool) {
	limit := importPartLimit()
	if withOverrides {
		limit += importOverridesSlack
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	var part accountPart
	var req struct {
		Part      json.RawMessage   `json:"part"`
		Overrides map[string]string `json:"overrides"`
	}
	var err error
	if withOverrides {
		// The part itself is held to the limit, the choices beside it aren't.
		if err = dec.Decode(&req); err == nil {
			if int64(len(req.Part)) > importPartLimit() {
				err = &http.MaxBytesError{Limit: importPartLimit()}
			} else if len(req.Part) == 0 {
				http.Error(w, "no part", http.StatusBadRequest)
				return nil, nil, false
			} else {
				err = json.Unmarshal(req.Part, &part)
			}
		}
	} else {
		err = dec.Decode(&part)
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, fmt.Sprintf("This part is larger than this server takes in one upload (%d MB). Export again with a smaller part size.", accountMove.ImportPartMB), http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "This isn't a CalibreFast account file (it isn't readable JSON). If it's a .zip, unzip it and choose the .json parts.", http.StatusBadRequest)
		}
		return nil, nil, false
	}
	req.Part = nil
	if len(req.Overrides) > maxImportBooks {
		http.Error(w, "too many choices", http.StatusBadRequest)
		return nil, nil, false
	}
	ip, err := cleanImportPart(&part)
	if err != nil {
		var ie *importErr
		if errors.As(err, &ie) {
			http.Error(w, ie.msg, ie.code)
		} else {
			log.Println("account import: reading a part:", err)
			http.Error(w, "could not read the file", http.StatusInternalServerError)
		}
		return nil, nil, false
	}
	return ip, req.Overrides, true
}

// accountImportHandler: POST /api/me/account-import/preview (apply false)
// and POST /api/me/account-import (apply true).
func accountImportHandler(apply bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !accountMove.Import {
			http.NotFound(w, r)
			return
		}
		u := currentUser(r)
		release, ok := accountImportsRunning.begin(u.ID)
		if !ok {
			http.Error(w, "An import into this account is already running. Wait for it to finish.", http.StatusConflict)
			return
		}
		defer release()
		lim := accountPreviewLimiter
		if apply {
			lim = accountImportLimiter
		}
		if !lim.allow("user:" + strconv.FormatInt(u.ID, 10)) {
			w.Header().Set("Retry-After", "3600")
			http.Error(w, "Too many imports in the last hour. Try again later.", http.StatusTooManyRequests)
			return
		}
		ip, overrides, ok := readImportBody(w, r, apply)
		if !ok {
			return
		}
		rep, err := runAccountImport(u, ip, overrides, apply)
		if err != nil {
			var over *importAllowanceErr
			switch {
			case errors.As(err, &over):
				http.Error(w, over.Error(), http.StatusRequestEntityTooLarge)
			case errors.Is(err, errImportOverride):
				http.Error(w, err.Error(), http.StatusBadRequest)
			default:
				log.Printf("account import (user %d): %v", u.ID, err)
				http.Error(w, "The import failed; nothing from this part was stored.", http.StatusInternalServerError)
			}
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, rep)
	}
}
