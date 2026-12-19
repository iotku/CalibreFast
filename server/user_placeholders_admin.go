package main

// Admins and users' placeholders (user_placeholders.go): the books users
// brought from another server that this library doesn't have. Admins see
// them on /missing (the "Users' books" section), grouped across users
// (userPlaceholderGroups: the same ISBN, else the same title by a shared
// author), so they can find or add those books; editors and readers see
// only their own. For a group an admin can
//
//   - look at each user's data about it: GET /missing/users/{key};
//   - fill it with a library book or a global placeholder: every user's
//     placeholder in the group is filled (POST /api/admin/user-placeholders/fill);
//   - make a global placeholder of it, and fill the group with that: their
//     data follows it when the real book arrives (moveSavedPlaceholder), and
//     editors see it on /missing (POST /api/admin/user-placeholders/promote);
//   - add the book's files (a link to /upload): auto-fill does the rest
//     (resolveUserPlaceholders).
//
// Each fill or promote is in the edit log and tells each user whose
// placeholder was filled. Admins can't delete a user's placeholder or its
// data: only its owner can.
//
// A group's key is a hash of what grouped it, never its metadata: titles
// and authors came from a file (hostile), and stay out of URLs. Everything
// shown is rendered by html/template or as text by web/missing.ts.

import (
	"cmp"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

	"github.com/iotku/CalibreFast/pkg/hardcover"
	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/textkey"
)

// logKindUserPlaceholder: an admin filled users' placeholders (target: the
// book they were filled with). It isn't undone from the log: the users'
// data has moved, and their own later changes are mixed in with it.
const logKindUserPlaceholder = "user-placeholder"

// userPHMember: one user's placeholder in a group, with a summary of their
// data about it.
type userPHMember struct {
	UserID      int64
	Username    string
	UUID        string
	Origin      string
	Status      string
	Percent     int // furthest read, 0–100
	Annotations int // highlights and notes, live ones
	Bookmarks   int
	Favorite    bool
	OnShelf     bool // on one of their own shelves
	p           *userBookPlaceholder
}

// userPHGroup: the same book, as several users brought it.
type userPHGroup struct {
	Key     string // opaque: a hash, see userPHGroupKey
	Title   string
	Authors string
	Series  string
	Number  string
	ISBNs   []string
	Members []userPHMember
}

// Href: the group's page.
func (g userPHGroup) Href() string { return "/missing/users/" + url.PathEscape(g.Key) }

// userPHStat: what userPlaceholderGroups shows of a user's data about one
// of their placeholders.
type userPHStat struct {
	username               string
	status                 string
	percent                float64
	annotations, bookmarks int
	favorite, onShelf      bool
}

// userPHStats: each user placeholder's summary, by user and uuid; users
// whose accounts are deleted (awaiting purge) are left out.
func userPHStats() (map[int64]map[string]userPHStat, error) {
	rows, err := appDB.Query(`SELECT p.user_id, p.uuid, u.username,
			COALESCE((SELECT s.status FROM reading_status s WHERE s.user_id = p.user_id AND s.book_uuid = p.uuid), ''),
			COALESCE((SELECT MAX(g.percent) FROM reading_progress g WHERE g.user_id = p.user_id AND g.book_uuid = p.uuid), 0),
			(SELECT COUNT(*) FROM annotations a WHERE a.user_id = p.user_id AND a.book_uuid = p.uuid AND a.deleted = 0),
			(SELECT COUNT(*) FROM bookmarks b WHERE b.user_id = p.user_id AND b.book_uuid = p.uuid),
			EXISTS (SELECT 1 FROM favorites f WHERE f.user_id = p.user_id AND f.book_uuid = p.uuid),
			EXISTS (SELECT 1 FROM shelf_books sb JOIN shelves sh ON sh.id = sb.shelf_id WHERE sh.owner_id = p.user_id AND sb.book_uuid = p.uuid)
		FROM user_placeholders p JOIN users u ON u.id = p.user_id
		WHERE u.deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[string]userPHStat{}
	for rows.Next() {
		var uid int64
		var uuid string
		var s userPHStat
		if err := rows.Scan(&uid, &uuid, &s.username, &s.status, &s.percent, &s.annotations, &s.bookmarks, &s.favorite, &s.onShelf); err != nil {
			return nil, err
		}
		if out[uid] == nil {
			out[uid] = map[string]userPHStat{}
		}
		out[uid][uuid] = s
	}
	return out, rows.Err()
}

// percentOf: a reading_progress percent (0..1) as a whole percentage.
func percentOf(p float64) int { return int(math.Round(min(max(p, 0), 1) * 100)) }

// userPlaceholderGroups: every user placeholder, grouped across users: two
// are the same book when they share an ISBN, or when one's title is the
// other's by a shared author (titleAuthorMatch, as auto-fill matches), and
// so on transitively. Groups by title, members by username.
func userPlaceholderGroups() ([]userPHGroup, error) {
	stats, err := userPHStats()
	if err != nil {
		return nil, err
	}
	var ps []*userBookPlaceholder
	for _, p := range allUserPlaceholders() { // by title
		if _, ok := stats[p.UserID][p.UUID]; ok {
			ps = append(ps, p)
		}
	}
	// Union-find over ps.
	parent := make([]int, len(ps))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	union := func(a, b int) {
		if ra, rb := find(a), find(b); ra != rb {
			parent[max(ra, rb)] = min(ra, rb)
		}
	}
	// titleAuthorMatch pairs two when one's full title and an author
	// (titleNameKeys' full key) is the other's full or short key. Keyed so,
	// no pair is compared: everything under a full key is one group, with
	// everything whose short key it is. (Comparing every pair under one
	// title was quadratic: thousands of "Untitled" books.)
	byISBN := map[string]int{}
	byFull := map[titleNameKey]int{} // the first under each full key
	byShort := map[titleNameKey][]int{}
	for i, p := range ps {
		for _, n := range p.Meta.ISBNs {
			if j, ok := byISBN[n]; ok {
				union(i, j)
			} else {
				byISBN[n] = i
			}
		}
		full, short := titleNameKeys(p.Meta.Title, p.Meta.Authors)
		for _, k := range full {
			if j, ok := byFull[k]; ok {
				union(i, j)
			} else {
				byFull[k] = i
			}
		}
		for _, k := range short {
			byShort[k] = append(byShort[k], i)
		}
	}
	for k, is := range byShort {
		if j, ok := byFull[k]; ok {
			for _, i := range is {
				union(i, j)
			}
		}
	}
	members := map[int][]*userBookPlaceholder{}
	var roots []int // in title order: a group's root is its first member
	for i, p := range ps {
		r := find(i)
		if _, ok := members[r]; !ok {
			roots = append(roots, r)
		}
		members[r] = append(members[r], p)
	}
	out := make([]userPHGroup, 0, len(roots))
	keys := map[string]bool{}
	for _, r := range roots {
		g := newUserPHGroup(members[r], stats)
		g.Key = userPHGroupKey(members[r], false)
		if keys[g.Key] { // two groups that look alike: tell them apart
			g.Key = userPHGroupKey(members[r], true)
		}
		keys[g.Key] = true
		out = append(out, g)
	}
	return out, nil
}

// newUserPHGroup: the group of ps (in title order), shown as its first
// member, with every member's ISBNs.
func newUserPHGroup(ps []*userBookPlaceholder, stats map[int64]map[string]userPHStat) userPHGroup {
	first := ps[0]
	g := userPHGroup{Title: first.Meta.Title, Authors: first.authors()}
	for _, p := range ps {
		if g.Series == "" && p.Meta.Series != "" {
			g.Series, g.Number = p.Meta.Series, p.number()
		}
		for _, n := range p.Meta.ISBNs {
			if !slices.Contains(g.ISBNs, n) {
				g.ISBNs = append(g.ISBNs, n)
			}
		}
		s := stats[p.UserID][p.UUID]
		g.Members = append(g.Members, userPHMember{
			UserID: p.UserID, Username: s.username, UUID: p.UUID, Origin: p.Origin,
			Status: s.status, Percent: percentOf(s.percent), Annotations: s.annotations, Bookmarks: s.bookmarks,
			Favorite: s.favorite, OnShelf: s.onShelf, p: p,
		})
	}
	slices.Sort(g.ISBNs)
	slices.SortFunc(g.Members, func(a, b userPHMember) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Username), strings.ToLower(b.Username)), cmp.Compare(a.UserID, b.UserID), cmp.Compare(a.UUID, b.UUID))
	})
	return g
}

// userPHGroupKey: the group of ps's key: a hash of what makes it one book
// (its lowest ISBN, else its lowest title key and author), so it stays the
// same while users join or leave the group. byMember: from its members
// instead, for a group that would have another's key.
func userPHGroupKey(ps []*userBookPlaceholder, byMember bool) string {
	var key string
	switch {
	case byMember:
		ids := make([]string, 0, len(ps))
		for _, p := range ps {
			ids = append(ids, strconv.FormatInt(p.UserID, 10)+"/"+p.UUID)
		}
		key = "members:" + slices.Min(ids)
	default:
		var isbns, titles, names []string
		for _, p := range ps {
			isbns = append(isbns, p.Meta.ISBNs...)
			titles = append(titles, textkey.FullTitle(p.Meta.Title))
			for _, a := range p.Meta.Authors {
				names = append(names, textkey.Name(a))
			}
		}
		if len(isbns) > 0 {
			key = "isbn:" + slices.Min(isbns)
		} else {
			key = "title:" + slices.Min(titles)
			if len(names) > 0 {
				key += "\x00" + slices.Min(names)
			}
		}
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

var userPHKeyRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// userPlaceholderGroup: the group with key, or nil.
func userPlaceholderGroup(key string) (*userPHGroup, error) {
	if !userPHKeyRe.MatchString(key) {
		return nil, nil
	}
	gs, err := userPlaceholderGroups()
	if err != nil {
		return nil, err
	}
	for i := range gs {
		if gs[i].Key == key {
			return &gs[i], nil
		}
	}
	return nil, nil
}

// ---------------------------------------------------------------------------
// The group's page: each user's data in full
// ---------------------------------------------------------------------------

// userPHWhen: a time from the reading tables (unix seconds, or the
// readers' milliseconds) as shown; "" for none.
func userPHWhen(ts int64) string {
	if ts <= 0 {
		return ""
	}
	if ts > 1e11 {
		ts /= 1000
	}
	return formatDay(ts)
}

type userPHProgress struct {
	Format  string
	Percent int
	When    string
}

type userPHBookmark struct {
	Format, Position, Label, When string
}

type userPHAnnotation struct {
	Text, Note, Chapter, Color, When string
	Page                             int64
}

type userPHEvent struct{ Kind, When string }

// userPHMemberDetail: one user's placeholder and all their data about it.
type userPHMemberDetail struct {
	userPHMember
	Meta          userPlaceholderMeta
	Number        string
	Added         string
	StatusSince   string
	FavoriteSince string
	Shelves       []string
	Events        []userPHEvent
	Progress      []userPHProgress
	Bookmarks     []userPHBookmark
	Annotations   []userPHAnnotation
}

func userPHDetail(m userPHMember) (userPHMemberDetail, error) {
	d := userPHMemberDetail{userPHMember: m, Meta: m.p.Meta, Number: m.p.number(), Added: userPHWhen(m.p.CreatedAt)}
	uid, uuid := m.UserID, m.UUID
	var at int64
	if appDB.QueryRow(`SELECT updated_at FROM reading_status WHERE user_id = ? AND book_uuid = ?`, uid, uuid).Scan(&at) == nil {
		d.StatusSince = userPHWhen(at)
	}
	if appDB.QueryRow(`SELECT created_at FROM favorites WHERE user_id = ? AND book_uuid = ?`, uid, uuid).Scan(&at) == nil {
		d.FavoriteSince = userPHWhen(at)
	}
	var err error
	if d.Shelves, err = scanStrings(appDB.Query(`SELECT sh.name FROM shelf_books sb JOIN shelves sh ON sh.id = sb.shelf_id
		WHERE sh.owner_id = ? AND sb.book_uuid = ? ORDER BY sh.name COLLATE NOCASE`, uid, uuid)); err != nil {
		return d, err
	}
	rows, err := appDB.Query(`SELECT kind, at FROM reading_events WHERE user_id = ? AND book_uuid = ? ORDER BY at`, uid, uuid)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var e userPHEvent
		if err := rows.Scan(&e.Kind, &at); err != nil {
			rows.Close()
			return d, err
		}
		e.When = userPHWhen(at)
		d.Events = append(d.Events, e)
	}
	rows.Close()
	rows, err = appDB.Query(`SELECT format, percent, updated_at FROM reading_progress WHERE user_id = ? AND book_uuid = ? ORDER BY format`, uid, uuid)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var p userPHProgress
		var pct float64
		if err := rows.Scan(&p.Format, &pct, &at); err != nil {
			rows.Close()
			return d, err
		}
		p.Percent, p.When = percentOf(pct), userPHWhen(at)
		d.Progress = append(d.Progress, p)
	}
	rows.Close()
	rows, err = appDB.Query(`SELECT format, position, label, created_at FROM bookmarks WHERE user_id = ? AND book_uuid = ? ORDER BY created_at`, uid, uuid)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var b userPHBookmark
		if err := rows.Scan(&b.Format, &b.Position, &b.Label, &at); err != nil {
			rows.Close()
			return d, err
		}
		b.When = userPHWhen(at)
		d.Bookmarks = append(d.Bookmarks, b)
	}
	rows.Close()
	rows, err = appDB.Query(`SELECT text, note, chapter, color, page, updated_at FROM annotations
		WHERE user_id = ? AND book_uuid = ? AND deleted = 0 ORDER BY created_at`, uid, uuid)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var a userPHAnnotation
		if err := rows.Scan(&a.Text, &a.Note, &a.Chapter, &a.Color, &a.Page, &at); err != nil {
			return d, err
		}
		a.When = userPHWhen(at)
		d.Annotations = append(d.Annotations, a)
	}
	return d, rows.Err()
}

// GET /missing/users/{key} (requireAdminUser): a group of users'
// placeholders, and each user's data about it.
func missingUsersPageHandler(w http.ResponseWriter, r *http.Request) {
	g, err := userPlaceholderGroup(r.PathValue("key"))
	if err != nil {
		slog.ErrorContext(r.Context(), "users' placeholders", "err", logsafe.Text(err))
		http.Error(w, "could not read them", http.StatusInternalServerError)
		return
	}
	if g == nil {
		http.NotFound(w, r)
		return
	}
	details := make([]userPHMemberDetail, 0, len(g.Members))
	for _, m := range g.Members {
		d, err := userPHDetail(m)
		if err != nil {
			slog.ErrorContext(r.Context(), "users' placeholders", "err", logsafe.Text(err))
			http.Error(w, "could not read them", http.StatusInternalServerError)
			return
		}
		details = append(details, d)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	logErr(templates.ExecuteTemplate(w, "missing-users.html", map[string]any{
		"Title": "Users' books — " + SiteTitle, "Group": g, "Users": details, "Writable": allowWrites,
	}), "users' placeholders page")
}

// ---------------------------------------------------------------------------
// Filling a group
// ---------------------------------------------------------------------------

// userPHAction: a fill's or promote's request body.
type userPHAction struct {
	Key      string `json:"key"`
	BookUUID string `json:"book_uuid"`
}

// userPHGroupFromRequest decodes the body into req and finds its group;
// nil (with the answer written) when there's none.
func userPHGroupFromRequest(w http.ResponseWriter, r *http.Request, req *userPHAction) *userPHGroup {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return nil
	}
	g, err := userPlaceholderGroup(req.Key)
	if err != nil {
		slog.ErrorContext(r.Context(), "users' placeholders", "err", logsafe.Text(err))
		http.Error(w, "could not read them", http.StatusInternalServerError)
		return nil
	}
	if g == nil {
		http.Error(w, "no such book: it may have been filled already", http.StatusNotFound)
		return nil
	}
	return g
}

// userPHLogMember: one user's placeholder, as the edit log keeps it.
type userPHLogMember struct {
	UserID   int64  `json:"user_id"`
	Username string `json:"username"`
	UUID     string `json:"uuid"`
}

// fillUserPHGroup fills every placeholder in g with to (a library book or a
// global placeholder: title, authors "A & B" its own, for the users'
// notification), in the edit log as by. How many it filled (one filled
// meanwhile, by its owner or by itself, is skipped). Users are told their
// book is in the library, or, when to is a global placeholder
// (toPlaceholder), that it's listed as missing from it
// (notifyUserPlaceholderListed).
func fillUserPHGroup(g *userPHGroup, to, title, authors string, toPlaceholder bool, by *User) (int, error) {
	kind := notifyUserPlaceholderFilled
	if toPlaceholder {
		kind = notifyUserPlaceholderListed
	}
	event, err := addEvent(appDB, notificationEvent{Kind: kind, BookUUID: to, Title: title, Authors: authors})
	if err != nil {
		return 0, err
	}
	var filled []userPHLogMember
	for _, m := range g.Members {
		if m.UUID == to {
			continue
		}
		err := fillUserPlaceholderNotify(m.UserID, m.UUID, to, false, event)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			if len(filled) > 0 {
				logEdit(by, "fill users' books not in the library", logKindUserPlaceholder, to, title, filled, map[string]string{"book_uuid": to})
			}
			return len(filled), err
		}
		filled = append(filled, userPHLogMember{UserID: m.UserID, Username: m.Username, UUID: m.UUID})
		slog.Info("admin filled a user's book not in the library", "admin", logsafe.Text(by.Username), "user_id", m.UserID, "with", logsafe.Text(to))
	}
	if len(filled) > 0 {
		logEdit(by, "fill users' books not in the library", logKindUserPlaceholder, to, title, filled, map[string]string{"book_uuid": to})
	}
	return len(filled), nil
}

// POST /api/admin/user-placeholders/fill {"key", "book_uuid"}
// (requireAdminUser): every user's placeholder in the group is that book,
// a library book or a global placeholder.
func adminUserPHFillHandler(w http.ResponseWriter, r *http.Request) {
	var req userPHAction
	g := userPHGroupFromRequest(w, r, &req)
	if g == nil {
		return
	}
	to := strings.TrimSpace(req.BookUUID)
	var title, authors, href string
	toPlaceholder := false
	if p := placeholderByUUID(to); to != "" && p != nil {
		title, authors, href, toPlaceholder = p.Meta.Title, p.authors(), p.href(), true
	} else if len(to) <= 64 && bookExists(to) {
		if b, ok := libBookByUUID(to); ok {
			title, authors = b.title, strings.Join(b.authors, " & ")
		}
		href = "/book/get/" + url.PathEscape(to)
	} else {
		http.Error(w, "choose a book in the library", http.StatusBadRequest)
		return
	}
	n, err := fillUserPHGroup(g, to, title, authors, toPlaceholder, currentUser(r))
	if err != nil {
		slog.ErrorContext(r.Context(), "fill users' placeholders", "err", logsafe.Text(err))
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"filled": n, "book_uuid": to, "href": href})
}

// userPHPlaceholderMeta: a global placeholder's metadata for group g: its
// first member's, with what others know where it doesn't, and every ISBN.
func userPHPlaceholderMeta(g *userPHGroup) OPFMetadata {
	var m userPlaceholderMeta
	for _, mem := range g.Members {
		p := mem.p.Meta
		if m.Title == "" || m.Title == "Untitled" {
			m.Title = p.Title
		}
		if len(m.Authors) == 0 {
			m.Authors = p.Authors
		}
		if m.Series == "" && p.Series != "" {
			m.Series, m.SeriesIndex = p.Series, p.SeriesIndex
		}
		if len(m.Languages) == 0 {
			m.Languages = p.Languages
		}
		m.Publisher = cmp.Or(m.Publisher, p.Publisher)
		m.PubDate = cmp.Or(m.PubDate, p.PubDate)
		m.HardcoverID = cmp.Or(m.HardcoverID, p.HardcoverID)
	}
	if g.Title != "" && g.Title != "Untitled" && (m.Title == "" || m.Title == "Untitled") {
		m.Title = g.Title
	}
	out := OPFMetadata{
		Title:     m.Title,
		Creators:  slices.Clone(m.Authors),
		Series:    m.Series,
		Languages: slices.Clone(m.Languages),
		Publisher: m.Publisher,
		Date:      m.PubDate,
	}
	if m.Series != "" && m.SeriesIndex > 0 {
		out.SeriesIndex = strconv.FormatFloat(m.SeriesIndex, 'f', -1, 64)
	}
	for _, n := range g.ISBNs {
		out.Identifiers = append(out.Identifiers, opfIdentifier{Scheme: "ISBN", Value: n})
	}
	if m.HardcoverID != "" {
		if _, err := strconv.ParseInt(m.HardcoverID, 10, 64); err == nil {
			out.Identifiers = append(out.Identifiers, opfIdentifier{Scheme: hardcover.IDScheme, Value: m.HardcoverID})
		}
	}
	return out
}

// POST /api/admin/user-placeholders/promote {"key"} (requireAdminUser; as
// with POST /api/placeholders, not -allow-writes: no library file changes):
// a global placeholder made from the group's metadata,
// and every user's placeholder in it filled with that.
func adminUserPHPromoteHandler(w http.ResponseWriter, r *http.Request) {
	var req userPHAction
	g := userPHGroupFromRequest(w, r, &req)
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
	n, err := fillUserPHGroup(g, p.UUID, p.Meta.Title, p.authors(), true, by)
	if err != nil {
		slog.ErrorContext(r.Context(), "fill users' placeholders", "err", logsafe.Text(err))
		http.Error(w, "the placeholder was made, but the users' books could not all be moved to it", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"filled": n, "uuid": p.UUID, "href": p.href()})
}
