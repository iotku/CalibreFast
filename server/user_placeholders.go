package main

// User placeholders: a book a user brought from another server (an account
// import, account_import.go) that this library doesn't have. Their reading
// data keeps the other server's uuid, and the user_placeholders row (appdb.go
// migration 62) says what the book is (userPlaceholderMeta). Only its owner
// sees it (and admins, on /missing):
//
//   - In the owner's lists it's a card like a global placeholder's, marked
//     "Not in this library" (booksByUUIDsFor), linking to its page,
//     /me/missing/{uuid}; anyone else gets a 404 there.
//   - The owner can change its marks (knownToUser): status, favorite, their
//     own shelves, On Deck.
//   - Hidden on request (hide_user_placeholders, prefs.go), separately from
//     global placeholders: a book the user wanted matters more than one the
//     server merely lacks.
//   - Saved sorts them after the books in the library, in their own order
//     (wantedOrder, list_order.go).
//   - It is filled with a library book (or a global placeholder) by hand on
//     /me/unmatched or its page, or by itself when the library gets the book
//     (resolveUserPlaceholders: same ISBN, else same title and author, and
//     only when exactly one of the user's placeholders matches). Filling
//     moves the user's rows to the book (moveUserBookData), so the book
//     takes the placeholder's place in their lists.
//   - Deleting one deletes the user's data about it (deleteUserBookData).
//
// Everything in meta came from a file: hostile. It is cleaned before it's
// stored (cleanUserPlaceholderMeta) and only ever shown through
// html/template or DOM APIs.

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/iotku/CalibreFast/pkg/isbn"
	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/textkey"
)

// userBookPlaceholder is one user's book not in this library.
type userBookPlaceholder struct {
	UserID    int64
	UUID      string // the source server's book uuid; the user's rows keep it
	Meta      userPlaceholderMeta
	Origin    string // where it came from (a server or library label), for the owner
	CreatedAt int64
}

// validImportUUIDRe: what a book uuid from a file may be: it becomes a key
// and a URL path segment.
var validImportUUIDRe = regexp.MustCompile(`^[0-9a-fA-F-]{8,64}$`)

// validImportUUID: uuid can be a book uuid from another server.
func validImportUUID(uuid string) bool { return validImportUUIDRe.MatchString(uuid) }

func (p *userBookPlaceholder) href() string { return "/me/missing/" + url.PathEscape(p.UUID) }

func (p *userBookPlaceholder) authors() string { return strings.Join(p.Meta.Authors, " & ") }

// number: its number in its series as shown ("3", "2.5"), or "".
func (p *userBookPlaceholder) number() string {
	if p.Meta.Series == "" || p.Meta.SeriesIndex == 0 {
		return ""
	}
	return strconv.FormatFloat(p.Meta.SeriesIndex, 'f', -1, 64)
}

// book is its grid entry, for its owner.
func (p *userBookPlaceholder) book() Book {
	idx := p.Meta.SeriesIndex
	if idx == 0 {
		idx = 1
	}
	return Book{
		UUID:         p.UUID,
		Title:        p.Meta.Title,
		Authors:      p.authors(),
		SeriesIndex:  idx,
		PubDate:      p.Meta.PubDate,
		LastModified: strconv.FormatInt(p.CreatedAt, 10),
		Placeholder:  &placeholderCard{Href: p.href(), Number: p.number(), Mine: true},
	}
}

// ---------------------------------------------------------------------------
// Store
// ---------------------------------------------------------------------------

// userPlaceholderSet: every user placeholder, loaded from db.
type userPlaceholderSet struct {
	db     *sql.DB
	gen    uint64 // userPlaceholderGen when its reading began
	all    []*userBookPlaceholder
	byUser map[int64]map[string]*userBookPlaceholder
}

var (
	// userPlaceholderCache: nil until loaded and after a change.
	userPlaceholderCache atomic.Pointer[userPlaceholderSet]
	// userPlaceholderGen counts changes. A set read before a change was
	// committed, and stored after it was announced, has an older gen and
	// is never used: it may lack the change.
	userPlaceholderGen atomic.Uint64
	// userPlaceholdersReadHook: tests only, run between reading the table
	// and storing what was read.
	userPlaceholdersReadHook func()
)

// userPlaceholdersChanged: call after writing user_placeholders (after the
// transaction commits).
func userPlaceholdersChanged() {
	userPlaceholderGen.Add(1)
	userPlaceholderCache.Store(nil)
}

func loadUserPlaceholders() *userPlaceholderSet {
	gen := userPlaceholderGen.Load()
	if s := userPlaceholderCache.Load(); s != nil && s.db == appDB && s.gen == gen {
		return s
	}
	s := &userPlaceholderSet{db: appDB, gen: gen, byUser: map[int64]map[string]*userBookPlaceholder{}}
	if appDB == nil {
		return s
	}
	if err := readUserPlaceholders(s); err != nil {
		slog.Error("user placeholders", "err", logsafe.Text(err))
		return s
	}
	slices.SortFunc(s.all, func(a, b *userBookPlaceholder) int {
		return cmp.Or(cmp.Compare(titleSort(a.Meta.Title), titleSort(b.Meta.Title)), cmp.Compare(a.UUID, b.UUID))
	})
	if userPlaceholdersReadHook != nil {
		userPlaceholdersReadHook()
	}
	// Kept only if nothing changed since gen was read; else the next call
	// reads again.
	if userPlaceholderGen.Load() == gen {
		userPlaceholderCache.Store(s)
	}
	return s
}

// readUserPlaceholders reads the table into s.
func readUserPlaceholders(s *userPlaceholderSet) error {
	rows, err := appDB.Query(`SELECT user_id, uuid, meta, origin, created_at FROM user_placeholders`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p userBookPlaceholder
		var meta string
		if err := rows.Scan(&p.UserID, &p.UUID, &meta, &p.Origin, &p.CreatedAt); err != nil {
			slog.Error("user placeholders", "err", logsafe.Text(err))
			continue
		}
		if err := json.Unmarshal([]byte(meta), &p.Meta); err != nil {
			slog.Error("user placeholder /", "user_id", p.UserID, "uuid", logsafe.Text(p.UUID), "err", logsafe.Text(err))
			continue
		}
		s.all = append(s.all, &p)
		if s.byUser[p.UserID] == nil {
			s.byUser[p.UserID] = map[string]*userBookPlaceholder{}
		}
		s.byUser[p.UserID][p.UUID] = &p
	}
	return rows.Err()
}

// allUserPlaceholders: every user's, by title.
func allUserPlaceholders() []*userBookPlaceholder { return loadUserPlaceholders().all }

// userPlaceholder: userID's placeholder uuid, or nil.
func userPlaceholder(userID int64, uuid string) *userBookPlaceholder {
	return loadUserPlaceholders().byUser[userID][uuid]
}

// userPlaceholders: userID's, by title.
func userPlaceholders(userID int64) []*userBookPlaceholder {
	var out []*userBookPlaceholder
	for _, p := range allUserPlaceholders() {
		if p.UserID == userID {
			out = append(out, p)
		}
	}
	return out
}

// isUserPlaceholderOf: uuid is one of u's placeholders (u nil: a guest's: no).
func isUserPlaceholderOf(u *User, uuid string) bool {
	return u != nil && uuid != "" && userPlaceholder(u.ID, uuid) != nil
}

// knownToUser: uuid is something u can keep marks on: a library book, a
// global placeholder, or one of u's own placeholders.
func knownToUser(u *User, uuid string) bool {
	if uuid == "" {
		return false
	}
	return isUserPlaceholderOf(u, uuid) || placeholderByUUID(uuid) != nil || bookExists(uuid)
}

// Caps on a user placeholder's meta (it came from a file).
const (
	maxUPTitle    = 1000
	maxUPName     = 300 // an author, series, publisher
	maxUPAuthors  = 50
	maxUPISBNs    = 20
	maxUPLangs    = 10
	maxUPDigests  = 20
	maxUPOrigin   = 200
	maxUPShortTag = 64 // a language, date, Hardcover id
	maxUPRefused  = 20 // Refused: the latest kept
)

var (
	hardcoverIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	digestRe      = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// cleanUPText: s as valid UTF-8 without control characters, trimmed, at
// most max bytes (cut at a character).
func cleanUPText(s string, max int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			if r == '\n' || r == '\t' {
				return ' '
			}
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut])
	}
	return s
}

// cleanUPList: each cleaned, the empty and repeated ones dropped, at most n.
func cleanUPList(in []string, max, n int, clean func(string) string) []string {
	var out []string
	for _, s := range in {
		if len(out) == n {
			break
		}
		if clean != nil {
			s = clean(s)
		} else {
			s = cleanUPText(s, max)
		}
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// cleanUserPlaceholderMeta: m made safe to store: valid UTF-8, no control
// characters, lengths and counts capped, ISBNs as ISBN-13s (invalid ones
// dropped), ids and digests only in their own shapes. A book with no title
// is "Untitled": its owner's data about it is still worth keeping.
func cleanUserPlaceholderMeta(m userPlaceholderMeta) userPlaceholderMeta {
	out := userPlaceholderMeta{
		Title:     cleanUPText(m.Title, maxUPTitle),
		Authors:   cleanUPList(m.Authors, maxUPName, maxUPAuthors, nil),
		ISBNs:     cleanUPList(m.ISBNs, 0, maxUPISBNs, func(s string) string { return isbn.Normalize(cleanUPText(s, maxUPShortTag)) }),
		Series:    cleanUPText(m.Series, maxUPName),
		Languages: cleanUPList(m.Languages, maxUPShortTag, maxUPLangs, nil),
		Publisher: cleanUPText(m.Publisher, maxUPName),
		PubDate:   cleanUPText(m.PubDate, maxUPShortTag),
		Digests: cleanUPList(m.Digests, 0, maxUPDigests, func(s string) string {
			if s = strings.ToLower(strings.TrimSpace(s)); digestRe.MatchString(s) {
				return s
			}
			return ""
		}),
	}
	out.Refused = cleanUPRefused(m.Refused)
	if out.Title == "" {
		out.Title = "Untitled"
	}
	if out.Series != "" && !math.IsNaN(m.SeriesIndex) && !math.IsInf(m.SeriesIndex, 0) && m.SeriesIndex >= 0 && m.SeriesIndex < 1e6 {
		out.SeriesIndex = m.SeriesIndex
	}
	if h := strings.TrimSpace(m.HardcoverID); hardcoverIDRe.MatchString(h) {
		out.HardcoverID = h
	}
	if h := strings.TrimSpace(m.HardcoverEdition); hardcoverIDRe.MatchString(h) {
		out.HardcoverEdition = h
	}
	return out
}

// cleanUPRefused: the valid uuids in refused, each once (where it last
// is), the last maxUPRefused of them.
func cleanUPRefused(refused []string) []string {
	var out []string
	for _, u := range refused {
		if u = strings.TrimSpace(u); !validImportUUID(u) {
			continue
		}
		out = slices.DeleteFunc(out, func(v string) bool { return v == u })
		out = append(out, u)
	}
	if len(out) > maxUPRefused {
		out = slices.Clone(out[len(out)-maxUPRefused:])
	}
	return out
}

// refuseUserPlaceholderTarget: m, never to be auto-filled with the book (or
// global placeholder) target: the user turned that match down. For an
// import, before saveUserPlaceholder.
func refuseUserPlaceholderTarget(m *userPlaceholderMeta, target string) {
	m.Refused = cleanUPRefused(append(slices.Clone(m.Refused), target))
}

// refuses: p is never to be auto-filled with target.
func (p *userBookPlaceholder) refuses(target string) bool {
	return slices.Contains(p.Meta.Refused, target)
}

var errBadUserPlaceholderUUID = errors.New("not a book uuid")

// saveUserPlaceholder stores userID's placeholder uuid with meta (cleaned
// here) through ex (a transaction, or appDB), unless they have it already:
// then nothing changes. Whether it was added. Call
// userPlaceholdersChanged once ex's transaction has committed.
func saveUserPlaceholder(ex execer, userID int64, uuid string, meta userPlaceholderMeta, origin string) (bool, error) {
	if !validImportUUID(uuid) {
		return false, errBadUserPlaceholderUUID
	}
	js, err := json.Marshal(cleanUserPlaceholderMeta(meta))
	if err != nil {
		return false, err
	}
	res, err := ex.Exec(`INSERT INTO user_placeholders (user_id, uuid, meta, origin, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (user_id, uuid) DO NOTHING`, userID, uuid, string(js), cleanUPText(origin, maxUPOrigin), nowUnix())
	if err != nil {
		return false, err
	}
	userPlaceholdersChanged()
	n, err := res.RowsAffected()
	return n > 0, err
}

// ---------------------------------------------------------------------------
// Filling and deleting
// ---------------------------------------------------------------------------

// fillUserPlaceholder: userID's placeholder from is the book to (a library
// book or a global placeholder): all their data about it moves there
// (moveUserBookData; exact: the same file, so reading positions are kept)
// and the placeholder goes, in one transaction. sql.ErrNoRows when they
// have no such placeholder.
func fillUserPlaceholder(userID int64, from, to string, exact bool) error {
	return fillUserPlaceholderNotify(userID, from, to, exact, 0)
}

// fillUserPlaceholderNotify is fillUserPlaceholder, also delivering event
// (userPlaceholderFilledEvent; 0: none) to the user in the same transaction.
func fillUserPlaceholderNotify(userID int64, from, to string, exact bool, event int64) error {
	if from == "" || to == "" || from == to {
		return errors.New("fill: no book to fill it with")
	}
	tx, err := appDB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM user_placeholders WHERE user_id = ? AND uuid = ?`, userID, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	if err := moveUserBookData(tx, userID, from, to, exact); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO user_placeholder_fills (user_id, uuid, to_uuid, filled_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (user_id, uuid) DO UPDATE SET to_uuid = excluded.to_uuid, filled_at = excluded.filled_at`,
		userID, from, to, time.Now().Unix()); err != nil {
		return err
	}
	if event != 0 {
		if err := deliver(tx, userID, event, false); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	userPlaceholdersChanged()
	return nil
}

// deleteUserPlaceholder deletes userID's placeholder uuid and all their
// data about it. sql.ErrNoRows when they have no such placeholder.
func deleteUserPlaceholder(userID int64, uuid string) error {
	tx, err := appDB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM user_placeholders WHERE user_id = ? AND uuid = ?`, userID, uuid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	if err := deleteUserBookData(tx, userID, uuid); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	userPlaceholdersChanged()
	return nil
}

// userPlaceholderFilledEvent stores the notification that library book
// bookUUID (title, authors "A & B") filled a user's placeholder, for deliver.
func userPlaceholderFilledEvent(bookUUID, title, authors string) (int64, error) {
	return addEvent(appDB, notificationEvent{Kind: notifyUserPlaceholderFilled, BookUUID: bookUUID, Title: title, Authors: authors})
}

// ---------------------------------------------------------------------------
// Filling by itself, when the library gets the book
// ---------------------------------------------------------------------------

// userPHLibBook: a library book, as user placeholders are matched against it.
type userPHLibBook struct {
	uuid    string
	title   string
	authors []string        // comma form
	isbns   map[string]bool // ISBN-13s
}

// userPlaceholderTitleMatch: p is the book with this title by these
// authors, by placeholderTitleMatch's rule.
func userPlaceholderTitleMatch(p *userBookPlaceholder, title string, authors []string) bool {
	return titleAuthorMatch(p.Meta.Title, p.Meta.Authors, title, authors)
}

// titleNameKey: a title key (textkey.FullTitle or Title) and an author's
// textkey.Name.
type titleNameKey struct{ title, name string }

// titleNameKeys: what titleAuthorMatch matches a book by, as map keys: its
// full title with each of its authors' names (full), and its short title
// (without the subtitle, when that differs) with each (short). Two books
// match by titleAuthorMatch exactly when one's full key is the other's
// full or short key.
func titleNameKeys(title string, authors []string) (full, short []titleNameKey) {
	ft := textkey.FullTitle(title)
	if ft == "" {
		return nil, nil
	}
	t := textkey.Title(title)
	if t == ft {
		t = ""
	}
	seen := map[string]bool{}
	for _, a := range authors {
		n := textkey.Name(a)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		full = append(full, titleNameKey{ft, n})
		if t != "" {
			short = append(short, titleNameKey{t, n})
		}
	}
	return full, short
}

// userPHIndex: user placeholders by what auto-fill finds them by.
type userPHIndex struct {
	byUUID  map[string][]*userBookPlaceholder
	byISBN  map[string][]*userBookPlaceholder
	byFull  map[titleNameKey][]*userBookPlaceholder
	byShort map[titleNameKey][]*userBookPlaceholder
}

func newUserPHIndex(all []*userBookPlaceholder) *userPHIndex {
	x := &userPHIndex{
		byUUID: map[string][]*userBookPlaceholder{}, byISBN: map[string][]*userBookPlaceholder{},
		byFull: map[titleNameKey][]*userBookPlaceholder{}, byShort: map[titleNameKey][]*userBookPlaceholder{},
	}
	for _, p := range all {
		x.byUUID[p.UUID] = append(x.byUUID[p.UUID], p)
		for _, n := range p.Meta.ISBNs {
			x.byISBN[n] = append(x.byISBN[n], p)
		}
		full, short := titleNameKeys(p.Meta.Title, p.Meta.Authors)
		for _, k := range full {
			x.byFull[k] = append(x.byFull[k], p)
		}
		for _, k := range short {
			x.byShort[k] = append(x.byShort[k], p)
		}
	}
	return x
}

// byTitle: the placeholders that are the book with this title by these
// authors (userPlaceholderTitleMatch).
func (x *userPHIndex) byTitle(title string, authors []string) []*userBookPlaceholder {
	full, short := titleNameKeys(title, authors)
	var out []*userBookPlaceholder
	seen := map[*userBookPlaceholder]bool{}
	add := func(ps []*userBookPlaceholder) {
		for _, p := range ps {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	for _, k := range full {
		add(x.byFull[k])  // the same full title
		add(x.byShort[k]) // theirs without its subtitle is this one's
	}
	for _, k := range short {
		add(x.byFull[k]) // this one's without its subtitle is theirs
	}
	return out
}

// libBookByUUID reads one library book from metadata.db (the catalog may
// not have it yet: just added).
func libBookByUUID(uuid string) (userPHLibBook, bool) {
	b := userPHLibBook{uuid: uuid, isbns: map[string]bool{}}
	if calibreDB == nil {
		return b, false
	}
	where, args := bookWhere(uuid)
	var id int64
	if err := calibreDB.QueryRow(`SELECT b.id, b.title FROM books b WHERE `+where, args...).Scan(&id, &b.title); err != nil {
		return b, false
	}
	if names, err := scanStrings(calibreDB.Query(`SELECT `+authorNameSQL+` FROM books_authors_link l JOIN authors a ON a.id = l.author
		WHERE l.book = ? ORDER BY l.id`, id)); err == nil {
		b.authors = names
	}
	if vals, err := scanStrings(calibreDB.Query(`SELECT val FROM identifiers WHERE book = ? AND type = 'isbn'`, id)); err == nil {
		for _, v := range vals {
			if n := isbn.Normalize(v); n != "" {
				b.isbns[n] = true
			}
		}
	}
	return b, true
}

// resolveUserPlaceholders: library book bookUUID was just added (or
// merged into): user placeholders it is fill themselves with it.
func resolveUserPlaceholders(bookUUID string) {
	if appDB == nil || bookUUID == "" || len(allUserPlaceholders()) == 0 {
		return
	}
	b, ok := libBookByUUID(bookUUID)
	if !ok {
		return
	}
	resolveUserPlaceholdersFor([]userPHLibBook{b})
}

// resolveUserPlaceholdersFor: user placeholders the library books in books
// now are. A placeholder whose uuid is a library book now just goes (the
// user's rows point at the book already). Otherwise, per user, the one
// placeholder of theirs with one of a book's ISBNs, or else the one with
// its title by one of its authors, is filled with it; none when more than
// one of theirs match, or when another library book matches as well. A
// placeholder never fills itself with a book its user turned down
// (userPlaceholderMeta.Refused).
func resolveUserPlaceholdersFor(books []userPHLibBook) {
	all := allUserPlaceholders()
	if len(all) == 0 || len(books) == 0 {
		return
	}
	// Indexed once: a reread can bring thousands of books.
	idx := newUserPHIndex(all)
	gone := map[*userBookPlaceholder]bool{} // filled or dropped for an earlier book
	var libISBNs map[string]int             // ISBN-13 -> how many library books have it; read once, when needed
	for _, b := range books {
		// The notification, made once per book and kind: a request's
		// (requests.go) says the book asked for is here.
		events := map[string]int64{}
		eventFor := func(p *userBookPlaceholder) int64 {
			kind := notifyUserPlaceholderFilled
			if p.Origin == requestOrigin {
				kind = notifyRequestFilled
			}
			if events[kind] == 0 {
				ev, err := addEvent(appDB, notificationEvent{Kind: kind, BookUUID: b.uuid, Title: b.title, Authors: strings.Join(b.authors, " & ")})
				if err != nil {
					slog.Error("user placeholders: its notification", "uuid", logsafe.Text(b.uuid), "err", logsafe.Text(err))
				}
				events[kind] = ev
			}
			return events[kind]
		}
		notify := func(p *userBookPlaceholder) {
			gone[p] = true
			event := eventFor(p)
			if err := fillUserPlaceholderNotify(p.UserID, p.UUID, b.uuid, false, event); err != nil && !errors.Is(err, sql.ErrNoRows) {
				slog.Error("user placeholder /", "user_id", p.UserID, "uuid", logsafe.Text(p.UUID), "err", logsafe.Text(err))
			}
		}
		// Its own uuid: the book is here now (the same library copied over).
		for _, p := range idx.byUUID[b.uuid] {
			if gone[p] {
				continue
			}
			gone[p] = true
			uid := p.UserID
			if _, err := appDB.Exec(`DELETE FROM user_placeholders WHERE user_id = ? AND uuid = ?`, uid, b.uuid); err != nil {
				slog.Error("user placeholder /", "uid", uid, "uuid", logsafe.Text(b.uuid), "err", logsafe.Text(err))
				continue
			}
			userPlaceholdersChanged()
			if event := eventFor(p); event != 0 {
				logErr(deliver(appDB, uid, event, false), "user placeholder: notification")
			}
		}
		// Per user: by ISBN, else by title and author.
		usable := func(p *userBookPlaceholder) bool { return !gone[p] && p.UUID != b.uuid && !p.refuses(b.uuid) }
		byISBN := map[int64][]*userBookPlaceholder{}
		matched := map[*userBookPlaceholder]bool{}
		for n := range b.isbns {
			for _, p := range idx.byISBN[n] {
				if usable(p) && !matched[p] {
					matched[p] = true
					byISBN[p.UserID] = append(byISBN[p.UserID], p)
				}
			}
		}
		byTitle := map[int64][]*userBookPlaceholder{}
		for _, p := range idx.byTitle(b.title, b.authors) {
			if usable(p) && !matched[p] && userPlaceholderTitleMatch(p, b.title, b.authors) {
				byTitle[p.UserID] = append(byTitle[p.UserID], p)
			}
		}
		users := map[int64]bool{}
		for uid := range byISBN {
			users[uid] = true
		}
		for uid := range byTitle {
			users[uid] = true
		}
		for uid := range users {
			if ps := byISBN[uid]; len(ps) > 0 {
				if len(ps) != 1 {
					continue // ambiguous: the user picks (/me/unmatched)
				}
				if libISBNs == nil {
					libISBNs = libraryISBNCounts()
				}
				if slices.ContainsFunc(ps[0].Meta.ISBNs, func(n string) bool { return libISBNs[n] > 1 }) {
					continue // another library book has its ISBN too
				}
				notify(ps[0])
				continue
			}
			if ps := byTitle[uid]; len(ps) == 1 && !otherLibraryBookTitled(ps[0], b.uuid) {
				notify(ps[0])
			}
		}
	}
}

// libraryISBNCounts: how many library books have each ISBN (as ISBN-13s).
func libraryISBNCounts() map[string]int {
	out := map[string]int{}
	if calibreDB == nil {
		return out
	}
	rows, err := calibreDB.Query(`SELECT book, val FROM identifiers WHERE type = 'isbn'`)
	if err != nil {
		slog.Error("user placeholders: reading ISBNs", "err", logsafe.Text(err))
		return out
	}
	defer rows.Close()
	seen := map[string]map[int64]bool{}
	for rows.Next() {
		var id int64
		var v string
		if rows.Scan(&id, &v) != nil {
			continue
		}
		if n := isbn.Normalize(v); n != "" {
			if seen[n] == nil {
				seen[n] = map[int64]bool{}
			}
			if !seen[n][id] {
				seen[n][id] = true
				out[n]++
			}
		}
	}
	return out
}

// otherLibraryBookTitled: a library book other than except is p's book by
// title and author too (then which one it is isn't for us to guess).
func otherLibraryBookTitled(p *userBookPlaceholder, except string) bool {
	c := currentCatalog()
	key := textkey.FullTitle(p.Meta.Title)
	if c == nil || key == "" {
		return false
	}
	for i := range c.books {
		cb := &c.books[i]
		if cb.Removed || cb.UUID == except {
			continue
		}
		bt := textkey.FullTitle(cb.Title)
		if bt != key && textkey.Title(cb.Title) != key && textkey.Title(p.Meta.Title) != bt {
			continue
		}
		authors := make([]string, 0, len(cb.AuthorIDs))
		for _, a := range cb.AuthorIDs {
			authors = append(authors, c.authorNames[a])
		}
		if userPlaceholderTitleMatch(p, cb.Title, authors) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// HTTP
// ---------------------------------------------------------------------------

// userPlaceholderView: one, as its page and /me/unmatched show it.
type userPlaceholderView struct {
	UUID      string   `json:"uuid"`
	Title     string   `json:"title"`
	Authors   string   `json:"authors,omitempty"`
	Series    string   `json:"series,omitempty"`
	Number    string   `json:"number,omitempty"`
	ISBNs     []string `json:"isbns,omitempty"`
	Publisher string   `json:"publisher,omitempty"`
	PubDate   string   `json:"pubdate,omitempty"`
	Origin    string   `json:"origin,omitempty"`
	Status    string   `json:"status,omitempty"`
	Percent   int      `json:"percent,omitempty"` // furthest read, 0–100
	Notes     int      `json:"notes,omitempty"`   // highlights and notes
	Href      string   `json:"href"`
	// Request: one the user asked the library for (requests.go), with
	// their note to the staff; not an account import's book.
	Request bool   `json:"request,omitempty"`
	Note    string `json:"note,omitempty"`
}

// statusLabel: a reading status as the lists name it ("wanted" is Saved).
func statusLabel(s string) string {
	switch s {
	case "wanted":
		return "Saved"
	case "reading":
		return "Reading"
	case "paused":
		return "Paused"
	case "finished":
		return "Finished"
	case "dropped":
		return "Dropped"
	}
	return s
}

// pubDay: a placeholder's publication date ("2005-07-01T00:00:00Z") as a
// day; anything that doesn't parse is shown as it is.
func pubDay(s string) string {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format("2 Jan 2006")
	}
	return s
}

func userPlaceholderViewOf(p *userBookPlaceholder) userPlaceholderView {
	v := userPlaceholderView{
		UUID: p.UUID, Title: p.Meta.Title, Authors: p.authors(), Series: p.Meta.Series, Number: p.number(),
		ISBNs: p.Meta.ISBNs, Publisher: p.Meta.Publisher, PubDate: p.Meta.PubDate, Origin: p.Origin, Href: p.href(),
	}
	v.Status, _ = readStatus(p.UserID, p.UUID)
	if p.Origin == requestOrigin {
		v.Request, v.Origin = true, ""
		_ = appDB.QueryRow(`SELECT note FROM user_placeholder_requests WHERE user_id = ? AND uuid = ?`, p.UserID, p.UUID).Scan(&v.Note)
	}
	var pct float64
	_ = appDB.QueryRow(`SELECT COALESCE(MAX(percent), 0) FROM reading_progress WHERE user_id = ? AND book_uuid = ?`, p.UserID, p.UUID).Scan(&pct)
	v.Percent = int(math.Round(min(max(pct, 0), 1) * 100))
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM annotations WHERE user_id = ? AND book_uuid = ? AND deleted = 0`, p.UserID, p.UUID).Scan(&v.Notes)
	return v
}

// userMissingPageData: templates/user-missing.html.
type userMissingPageData struct {
	Title string
	P     userPlaceholderView
	Hue   int
}

// GET /me/missing/{uuid}: one of the user's placeholders (requireUser).
// Anyone else's, or none: 404. An htmx request (the book popup stepping
// onto its card) gets the popup's view.
func userMissingPageHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	uuid := r.PathValue("uuid")
	p := userPlaceholder(u.ID, uuid)
	if p == nil {
		// Filled since: the page of the book it went to.
		if to := userPlaceholderFilledHref(u.ID, uuid); to != "" {
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		http.NotFound(w, r)
		return
	}
	d := userMissingPageData{Title: SiteTitle, P: userPlaceholderViewOf(p), Hue: coverHue(p.UUID)}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Vary", "HX-Request")
	if r.Header.Get("HX-Request") != "" {
		logErr(templates.ExecuteTemplate(w, "user-missing-popup", d), "user placeholder popup")
		return
	}
	logErr(templates.ExecuteTemplate(w, "user-missing.html", d), "user placeholder page")
}

// userPlaceholderFilledHref: where userID's placeholder uuid, filled since,
// is now: the library book (or the one it was merged into), or the global
// placeholder an admin made of it (its page sends on to the library book
// once it's replaced); "" if none of those is here any more.
func userPlaceholderFilledHref(userID int64, uuid string) string {
	to := uuid // the same library got the book: it's here under its own uuid
	var filled string
	if appDB.QueryRow(`SELECT to_uuid FROM user_placeholder_fills WHERE user_id = ? AND uuid = ?`, userID, uuid).Scan(&filled) == nil && filled != "" {
		to = filled
	}
	if bookExists(to) {
		return "/book/get/" + url.PathEscape(to)
	}
	if m := mergedInto(to); m != "" && bookExists(m) {
		return "/book/get/" + url.PathEscape(m)
	}
	if placeholderByUUID(to) != nil || placeholderReplacedBy(to) != "" {
		return "/missing/" + url.PathEscape(to)
	}
	return ""
}

// GET /me/unmatched: the user's placeholders, to fill or delete
// (web/user-unmatched.ts).
func userUnmatchedPageHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	ps := userPlaceholders(u.ID)
	views := make([]userPlaceholderView, 0, len(ps))
	for _, p := range ps {
		views = append(views, userPlaceholderViewOf(p))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	logErr(templates.ExecuteTemplate(w, "user-unmatched.html", map[string]any{"Title": SiteTitle, "Books": views}), "user unmatched page")
}

// POST /api/me/user-placeholders/{uuid}/fill {"book_uuid": …}: the user's
// placeholder is that book: a library book, or a global placeholder.
func userPlaceholderFillHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	uuid := r.PathValue("uuid")
	if userPlaceholder(u.ID, uuid) == nil {
		http.Error(w, "no such book", http.StatusNotFound)
		return
	}
	var req struct {
		BookUUID string `json:"book_uuid"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	to := strings.TrimSpace(req.BookUUID)
	if to == "" || len(to) > 64 || to == uuid || (placeholderByUUID(to) == nil && !bookExists(to)) {
		http.Error(w, "choose a book in the library", http.StatusBadRequest)
		return
	}
	if err := fillUserPlaceholder(u.ID, uuid, to, false); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "no such book", http.StatusNotFound)
			return
		}
		slog.ErrorContext(r.Context(), "fill user placeholder", "err", logsafe.Text(err))
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	href := "/book/get/" + url.PathEscape(to)
	if p := placeholderByUUID(to); p != nil {
		href = p.href()
	}
	writeJSON(w, http.StatusOK, map[string]string{"book_uuid": to, "href": href})
}

// DELETE /api/me/user-placeholders/{uuid}: the user's placeholder and all
// their data about it go.
func userPlaceholderDeleteHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if err := deleteUserPlaceholder(u.ID, r.PathValue("uuid")); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "no such book", http.StatusNotFound)
			return
		}
		slog.ErrorContext(r.Context(), "delete user placeholder", "err", logsafe.Text(err))
		http.Error(w, "could not delete", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
