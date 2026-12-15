package main

// Favorite authors, series, tags, publishers and languages: per user, by
// the name the value is browsed as (after groups), like tag and series pins.
//
//   - PUT / DELETE /api/me/favorites/{kind}/{name}: favorite or not. Only
//     values in the library can be favorited. A row whose value later
//     leaves the library (or came in an account import from a library
//     that had it) is kept: /me/favorites shows it "Not in this library"
//     (userAggFavoritesAll), everything else passes it by.
//   - PUT /api/me/favorites/order {"section": …, "order": [{kind, name}, …]}:
//     the order of one of /me/favorites' sections (aggFavOrderHandler).
//   - GET /api/me/favorites: the user's favorites with their links,
//     counts and pictures (image_url, initial), and aggregateGen as gen. Pages stay the same for everyone: the browser keeps this
//     list (web/favorites.ts) and asks again only when /api/me's `favs`
//     (users.favs_changed) differs from the one it kept.
//   - Favorites weigh in Recommended for you (recommend.go) and are shown
//     on the aggregate pages, /account and /me/favorites: authors (with
//     their pictures) and series (as a shelf shows a series: the first
//     book's cover under a "Series · N books" banner) each a carousel
//     above the favorite books, other kinds as chips under them.
//
// Rows imported from Hardcover (origin 'hardcover', not built yet) are
// tombstoned on removal (removed_at) so a later import doesn't add them
// again; favoriting one again clears it.

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const maxAggFavorites = 500

// aggFavorite is one of the user's favorites as listed.
type aggFavorite struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Label string `json:"label,omitempty"` // a language's display name
	Href  string `json:"href"`
	Count int    `json:"count"`
	// HCFollowed: an author the user follows on Hardcover, as far as is
	// known here (hcFollowedHere).
	HCFollowed bool `json:"hc_followed,omitempty"`
	// The carousels' picture (favImageURL; "" for none) and the letter
	// shown in its place (favInitial). Filled by withFavPictures only.
	ImageURL string `json:"image_url,omitempty"`
	Initial  string `json:"initial,omitempty"`
	// Missing: not in this library (userAggFavoritesAll only): no Href
	// or Count, Name as browsed (after groups).
	Missing bool `json:"missing,omitempty"`
	// arranged: given a place on /me/favorites (position not NULL).
	arranged bool
}

// aggValue: the library's value of category c browsed as raw (after
// groups), or ok false when there's none. From the aggregate cache: no
// library read.
func aggValue(c *category, raw string) (it AggregateItem, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxDiscoverTagNameLen || strings.ContainsRune(raw, 0) {
		return it, false
	}
	name, _, _ := groups.resolve(c.Key, raw)
	for _, v := range getAggregateData(c).All {
		if strings.EqualFold(v.Name, name) {
			return v, true
		}
	}
	return it, false
}

// aggFavNames: u's live rows of kind that are browsed as name (a raw name
// grouped since counts as its group).
func aggFavNames(u *User, kind, name string) ([]string, error) {
	rows, err := scanStrings(appDB.Query(`SELECT name FROM aggregate_favorites
		WHERE user_id = ? AND kind = ? AND removed_at IS NULL`, u.ID, kind))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range rows {
		if g, _, _ := groups.resolve(kind, strings.TrimSpace(n)); strings.EqualFold(g, name) {
			out = append(out, n)
		}
	}
	return out, nil
}

// userAggFavorites: u's favorites that are in the library, each value
// once: those not arranged first, newest first (as favorite books are),
// then the arranged ones in their places.
func userAggFavorites(u *User) ([]aggFavorite, error) {
	return listAggFavorites(u, false)
}

// userAggFavoritesAll: userAggFavorites, and in their places those not in
// this library (Missing), for /me/favorites to show and take off.
func userAggFavoritesAll(u *User) ([]aggFavorite, error) {
	return listAggFavorites(u, true)
}

func listAggFavorites(u *User, missing bool) ([]aggFavorite, error) {
	rows, err := appDB.Query(`SELECT kind, name, position IS NOT NULL FROM aggregate_favorites
		WHERE user_id = ? AND removed_at IS NULL ORDER BY position IS NOT NULL, position, created_at DESC, name`, u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []aggFavorite{}
	seen := map[string]bool{}
	for rows.Next() {
		var kind, name string
		var arranged bool
		if err := rows.Scan(&kind, &name, &arranged); err != nil {
			return nil, err
		}
		c := categoryByKey(kind)
		if c == nil {
			continue
		}
		v, ok := aggValue(c, name)
		f := aggFavorite{Kind: kind, Name: v.Name, Label: v.Display, Href: c.href(v.Name), Count: v.Count, arranged: arranged}
		if !ok {
			raw := strings.TrimSpace(name)
			if !missing || raw == "" || strings.ContainsRune(raw, 0) {
				continue
			}
			g, _, _ := groups.resolve(kind, raw)
			f = aggFavorite{Kind: kind, Name: g, Label: g, Missing: true, arranged: arranged}
		}
		key := kind + "/" + strings.ToLower(f.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, f)
	}
	return out, rows.Err()
}

// favImageURL: a favorite's picture, a path on this site (aggregate_meta,
// else an author's from Hardcover); "" for none.
func favImageURL(kind, name string) string {
	if m, ok := aggregateMetaFor(kind, name); ok {
		if u := m.imageURL(); u != "" {
			return u
		}
	}
	if kind == "author" {
		return hcAuthorImageURL(hcAuthors.For(name))
	}
	return ""
}

// favInitial: the letter shown in place of label's picture.
func favInitial(label string) string {
	if r, _ := utf8.DecodeRuneInString(label); r != utf8.RuneError {
		return strings.ToUpper(string(r))
	}
	return ""
}

// withFavPictures fills favs' ImageURL and Initial.
func withFavPictures(favs []aggFavorite) {
	for i := range favs {
		f := &favs[i]
		f.ImageURL = favImageURL(f.Kind, f.Name)
		f.Initial = favInitial(cmp.Or(f.Label, f.Name))
	}
}

// favCard is a favorite in the carousel on /me/favorites (filtered.html).
type favCard struct {
	aggFavorite
	KindLabel string // "Author"
}

// userFavCards: u's favorites as cards: authors, then series, then the
// rest (the page's sections), each in userAggFavoritesAll's order (those
// not in this library too, Missing), except that
// the rest not arranged yet go by kind (tags, then publishers, …).
func userFavCards(u *User) ([]favCard, error) {
	favs, err := userAggFavoritesAll(u)
	if err != nil {
		return nil, err
	}
	withFavPictures(favs)
	out := make([]favCard, 0, len(favs))
	for _, f := range favs {
		c := categoryByKey(f.Kind)
		out = append(out, favCard{aggFavorite: f, KindLabel: strings.ToUpper(c.Label[:1]) + c.Label[1:]})
	}
	kindAt := func(k string) int { return slices.IndexFunc(categories, func(c *category) bool { return c.Key == k }) }
	rank := func(c favCard) (section, within int) {
		switch {
		case c.Kind == "author":
			return 0, 0
		case c.Kind == "series":
			return 1, 0
		case c.arranged:
			return 2, len(categories)
		}
		return 2, kindAt(c.Kind)
	}
	slices.SortStableFunc(out, func(a, b favCard) int {
		as, aw := rank(a)
		bs, bw := rank(b)
		return cmp.Or(as-bs, aw-bw)
	})
	return out, nil
}

// favSection: the kinds of a section of /me/favorites: "author", "series",
// or "other" (the chips: every other kind).
func favSection(section string) []string {
	switch section {
	case "author", "series":
		return []string{section}
	case "other":
		var kinds []string
		for _, c := range categories {
			if c.Key != "author" && c.Key != "series" {
				kinds = append(kinds, c.Key)
			}
		}
		return kinds
	}
	return nil
}

// PUT /api/me/favorites/order {"section": "author", "order": [{"kind":
// "author", "name": …}, …]}: one section of /me/favorites in the order the
// user gave it (Edit, web/list-edit.ts). Favorites of the section left out
// (starred since the page loaded) lose their place and go first, as a new
// one does. Names are as browsed: every row browsed as one (groups) takes
// its place.
func aggFavOrderHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Section string `json:"section"`
		Order   []struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"order"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || len(req.Order) > maxAggFavorites {
		http.Error(w, "invalid order", http.StatusBadRequest)
		return
	}
	kinds := favSection(req.Section)
	if kinds == nil {
		http.Error(w, "no such section", http.StatusBadRequest)
		return
	}
	u := currentUser(r)
	// The rows each entry stands for, read before the transaction: the app
	// database has one connection, which the transaction holds.
	rows := make([][]string, len(req.Order))
	for i, f := range req.Order {
		if !slices.Contains(kinds, f.Kind) || f.Name == "" || len(f.Name) > maxDiscoverTagNameLen {
			http.Error(w, "invalid order", http.StatusBadRequest)
			return
		}
		names, err := aggFavNames(u, f.Kind, f.Name)
		if err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		rows[i] = names
	}
	tx, err := appDB.Begin()
	if err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	for _, k := range kinds {
		if _, err := tx.Exec(`UPDATE aggregate_favorites SET position = NULL WHERE user_id = ? AND kind = ?`, u.ID, k); err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
	}
	for i, f := range req.Order {
		for _, n := range rows[i] {
			if _, err := tx.Exec(`UPDATE aggregate_favorites SET position = ? WHERE user_id = ? AND kind = ? AND name = ?`, i, u.ID, f.Kind, n); err != nil {
				http.Error(w, "could not save", http.StatusInternalServerError)
				return
			}
		}
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	bumpFavs(u.ID) // browsers' kept lists are in the old order
	w.WriteHeader(http.StatusNoContent)
}

// favRow is a carousel of favorite cards on /me/favorites: authors, or series.
type favRow struct {
	ID    string // "author": the row's element ids
	Title string // "Authors"
	Cards []favCard
	// Books: series rows only, the series' grid entries (seriesEntry, as a
	// shelf has them), and {"missing_series": name} for one not in this
	// library, as JSON, which the page draws as the grid draws a
	// shelf's series (bookCard in web/utils.ts) in place of Cards.
	Books string
}

// addFavSections puts u's favorites for /me/favorites in extra:
// FavRows (a carousel each for authors and series, those with any),
// FavChips (the other kinds) under the heading FavChipsTitle ("Tags &
// publishers"), and FavBooks when there's any of them, for a heading
// over the books.
func addFavSections(u *User, extra map[string]any) error {
	cards, err := userFavCards(u)
	if err != nil {
		return err
	}
	var rows []favRow
	var chips []favCard
	var chipKinds []string
	for _, key := range []string{"author", "series"} {
		row := favRow{ID: key, Title: categoryByKey(key).Title}
		for _, c := range cards {
			if c.Kind == key {
				row.Cards = append(row.Cards, c)
			}
		}
		if key == "series" {
			// Those not in this library in their places, as
			// {"missing_series": name} (drawn by web/aggregate-fav.ts).
			books := []any{}
			for _, c := range row.Cards {
				if c.Missing {
					books = append(books, map[string]string{"missing_series": c.Name})
				} else if b, ok := seriesEntry(c.Name); ok {
					books = append(books, b)
				}
			}
			js, err := json.Marshal(books)
			if err != nil {
				return err
			}
			row.Books = string(js)
		}
		if len(row.Cards) > 0 {
			rows = append(rows, row)
		}
	}
	for _, c := range cards {
		if c.Kind == "author" || c.Kind == "series" {
			continue
		}
		chips = append(chips, c)
		if t := categoryByKey(c.Kind).Title; !slices.Contains(chipKinds, t) {
			chipKinds = append(chipKinds, t)
		}
	}
	extra["FavRows"], extra["FavChips"] = rows, chips
	// "Tags", "Tags & publishers", "Tags, publishers & languages"
	for i := 1; i < len(chipKinds); i++ {
		chipKinds[i] = strings.ToLower(chipKinds[i])
	}
	switch n := len(chipKinds); n {
	case 0:
	case 1:
		extra["FavChipsTitle"] = chipKinds[0]
	default:
		extra["FavChipsTitle"] = strings.Join(chipKinds[:n-1], ", ") + " & " + chipKinds[n-1]
	}
	extra["FavBooks"] = len(cards) > 0
	// Edit arranges a section with two or more (web/list-edit.ts).
	arrange := len(chips) > 1
	for _, r := range rows {
		arrange = arrange || len(r.Cards) > 1
	}
	extra["FavArrange"] = arrange
	return nil
}

// followedFeed is a user's books from their favorite authors, series and tags,
// collected from the in-memory recIndex without touching metadata.db.
type followedFeed struct {
	cat       *catalog
	slots     []int32
	authors   map[int32]string // author id -> display name
	series    map[int32]string // series id -> display name
	tags      map[int32]string // tag entity -> display name
	tagMatch  map[int32]string // catalog slot -> matched favorite tag display name
	following bool
	hasDone   bool
	allCount  int
	counts    map[string]int // "author", "series", "tag"
}

func (f *followedFeed) reason(slot int32, kinds []string) (whyKind, label string) {
	b := &f.cat.books[slot]
	matchSeries := func() (string, string, bool) {
		if name := f.series[b.Series]; name != "" {
			return "series", "Favorite series · " + name, true
		}
		return "", "", false
	}
	matchAuthor := func() (string, string, bool) {
		for _, aid := range b.AuthorIDs {
			if name := f.authors[aid]; name != "" {
				return "author", "Favorite author · " + name, true
			}
		}
		return "", "", false
	}
	matchTag := func() (string, string, bool) {
		if name := f.tagMatch[slot]; name != "" {
			return "tag", "Favorite tag · " + name, true
		}
		return "", "", false
	}
	if len(kinds) > 0 {
		for _, k := range []string{"series", "author", "tag"} {
			if !slices.Contains(kinds, k) {
				continue
			}
			switch k {
			case "series":
				if wk, l, ok := matchSeries(); ok {
					return wk, l
				}
			case "author":
				if wk, l, ok := matchAuthor(); ok {
					return wk, l
				}
			case "tag":
				if wk, l, ok := matchTag(); ok {
					return wk, l
				}
			}
		}
	}
	if k, l, ok := matchSeries(); ok {
		return k, l
	}
	if k, l, ok := matchAuthor(); ok {
		return k, l
	}
	if k, l, ok := matchTag(); ok {
		return k, l
	}
	return "", ""
}

var followKindOrder = []string{"author", "series", "tag"}

// parseFollowKinds reads valid kind values from a query, deduplicated in canonical order.
func parseFollowKinds(vals []string) []string {
	var out []string
	for _, k := range followKindOrder {
		if slices.Contains(vals, k) {
			out = append(out, k)
		}
	}
	return out
}

// toggleFollowKind adds or removes target from kinds, keeping canonical order.
func toggleFollowKind(kinds []string, target string) []string {
	var out []string
	for _, k := range followKindOrder {
		has := slices.Contains(kinds, k)
		if k == target {
			has = !has
		}
		if has {
			out = append(out, k)
		}
	}
	return out
}

func collectFollowedFeed(u *User, m readingMarks, kinds []string, includeDone bool, sortKey string) (followedFeed, error) {
	favs, err := userRecFavs(u)
	if err != nil {
		return followedFeed{}, err
	}
	ix := currentRecIndex() // their books, indexed (recommend.go)
	c := ix.cat
	authors := ix.favIDNames(favs, "author")
	series := ix.favIDNames(favs, "series")
	tags := ix.favTagNames(favs)
	feed := followedFeed{
		cat:      c,
		authors:  authors,
		series:   series,
		tags:     tags,
		tagMatch: map[int32]string{},
		counts:   map[string]int{},
	}
	if len(authors) == 0 && len(series) == 0 && len(tags) == 0 {
		return feed, nil
	}
	feed.following = true

	done := map[string]bool{}
	for _, uuid := range slices.Concat(m.Finished, m.Dropped) {
		done[uuid] = true
	}

	collectKind := func(raw []int32) []int32 {
		seen := make(map[int32]bool, len(raw))
		out := make([]int32, 0, len(raw))
		for _, s := range raw {
			if seen[s] || ix.latestPos[s] < 0 {
				continue
			}
			seen[s] = true
			if done[c.books[s].UUID] {
				feed.hasDone = true
				if !includeDone {
					continue
				}
			}
			out = append(out, s)
		}
		return out
	}

	authorSet := make(map[int32]bool, len(authors))
	for id := range authors {
		authorSet[id] = true
	}
	authorSlots := collectKind(ix.favBooks(authorSet, nil, ix.latestPos))
	var rawSeries []int32
	for sid := range series {
		rawSeries = append(rawSeries, ix.series[sid]...)
	}
	seriesSlots := collectKind(rawSeries)
	var rawTags []int32
	for e, tagName := range tags {
		for _, s := range ix.postings[e] {
			rawTags = append(rawTags, s)
			if prev, ok := feed.tagMatch[s]; !ok || tagName < prev {
				feed.tagMatch[s] = tagName
			}
		}
	}
	tagSlots := collectKind(rawTags)

	feed.counts["author"] = len(authorSlots)
	feed.counts["series"] = len(seriesSlots)
	feed.counts["tag"] = len(tagSlots)

	allSeen := make(map[int32]bool, len(authorSlots)+len(seriesSlots)+len(tagSlots))
	allSlots := make([]int32, 0, len(authorSlots)+len(seriesSlots)+len(tagSlots))
	for _, group := range [][]int32{authorSlots, seriesSlots, tagSlots} {
		for _, s := range group {
			if !allSeen[s] {
				allSeen[s] = true
				allSlots = append(allSlots, s)
			}
		}
	}
	feed.allCount = len(allSlots)

	var slots []int32
	if len(kinds) == 0 {
		slots = allSlots
	} else {
		byKind := map[string][]int32{
			"author": authorSlots,
			"series": seriesSlots,
			"tag":    tagSlots,
		}
		seen := make(map[int32]bool)
		for _, k := range kinds {
			for _, s := range byKind[k] {
				if !seen[s] {
					seen[s] = true
					slots = append(slots, s)
				}
			}
		}
	}
	slices.SortFunc(slots, func(a, b int32) int { return cmp.Compare(ix.latestPos[a], ix.latestPos[b]) })
	sortSlots(c, slots, sortKey)
	feed.slots = slots
	return feed, nil
}

// followedBooks: Discover's "New from what you follow" (home.go): the
// newest added books by u's favorite authors, in u's favorite series and
// with u's favorite tags (after groups), the things u is told about
// (aggregate_favorites_notify.go), up to n, leaving out those u finished or
// dropped; why each is there, "series", "author" or "tag" (in that order, as
// the notifications choose); and whether u follows any author, series or
// tag in the library at all. From the catalog: no library read.
func followedBooks(u *User, m readingMarks, n int) (books []Book, why map[string]string, following bool, err error) {
	feed, err := collectFollowedFeed(u, m, nil, false, sortByAdded)
	if err != nil {
		return nil, nil, false, err
	}
	books, why = []Book{}, map[string]string{}
	if !feed.following {
		return books, why, false, nil
	}
	for _, slot := range feed.slots {
		if len(books) >= n {
			break
		}
		b := feed.cat.books[slot].Book
		k, label := feed.reason(slot, nil)
		b.Why = label
		books = append(books, b)
		why[b.UUID] = k
	}
	return books, why, true, nil
}

// followFilterChip is one filter or toggle chip on /me/following.
type followFilterChip struct {
	Kind     string // "", "author", "series", "tag" ("" for All / DoneToggle)
	Label    string
	Href     string
	Count    int
	Selected bool
}

// followFilters is Extra["FollowFilters"] on /me/following (filtered.html).
type followFilters struct {
	Kinds      []followFilterChip
	DoneToggle *followFilterChip
}

func followingPageHref(kinds []string, includeDone bool, sortKey string) string {
	q := url.Values{}
	if len(kinds) > 0 {
		q["kind"] = kinds
	}
	if includeDone {
		q.Set("done", "1")
	}
	if sortKey != "" && sortKey != latestSorts[0] {
		q.Set("sort", sortKey)
	}
	if enc := q.Encode(); enc != "" {
		return "/me/following?" + enc
	}
	return "/me/following"
}

func followingAPIHref(kinds []string, includeDone bool) string {
	q := url.Values{"api": {"1"}}
	if len(kinds) > 0 {
		q["kind"] = kinds
	}
	if includeDone {
		q.Set("done", "1")
	}
	return "/me/following?" + q.Encode()
}

// followingList builds the uuidList for GET /me/following (meListHandler).
func followingList(u *User, r *http.Request) (uuidList, error) {
	kinds := parseFollowKinds(r.URL.Query()["kind"])
	includeDone := r.URL.Query().Get("done") == "1"
	sortKey := pickSort(r, latestSorts)

	marks, _, err := userStatuses(u)
	if err != nil {
		return uuidList{}, err
	}
	feed, err := collectFollowedFeed(u, marks, kinds, includeDone, sortKey)
	if err != nil {
		return uuidList{}, err
	}

	emptyText := "Star an author, a series or a tag (the ★ by its name on its page) and its books appear here."
	if feed.following {
		if !includeDone && feed.hasDone {
			emptyText = "You've finished everything here — turn on Include finished to see them again."
		} else {
			emptyText = "No books match this filter yet."
		}
	}

	var extra map[string]any
	if feed.following && r.URL.Query().Get("api") != "1" {
		filters := &followFilters{
			Kinds: []followFilterChip{
				{
					Label:    "All",
					Href:     followingPageHref(nil, includeDone, sortKey),
					Count:    feed.allCount,
					Selected: len(kinds) == 0,
				},
			},
		}
		for _, k := range []struct {
			key, label string
			hasFav     bool
		}{
			{"author", "Authors", len(feed.authors) > 0},
			{"series", "Series", len(feed.series) > 0},
			{"tag", "Tags", len(feed.tags) > 0},
		} {
			selected := slices.Contains(kinds, k.key)
			if k.hasFav || selected {
				filters.Kinds = append(filters.Kinds, followFilterChip{
					Kind:     k.key,
					Label:    k.label,
					Href:     followingPageHref(toggleFollowKind(kinds, k.key), includeDone, sortKey),
					Count:    feed.counts[k.key],
					Selected: selected,
				})
			}
		}
		if feed.hasDone || includeDone {
			filters.DoneToggle = &followFilterChip{
				Label:    "Include finished",
				Href:     followingPageHref(kinds, !includeDone, sortKey),
				Selected: includeDone,
			}
		}
		extra = map[string]any{"FollowFilters": filters}
	}

	var pageSlots []int32
	return uuidList{
		Title:     "Following",
		EmptyText: emptyText,
		BaseURL:   "/me/following",
		PageURL:   followingAPIHref(kinds, includeDone),
		Extra:     extra,
		Sort:      newGridSort("following", sortKey, latestSorts),
		Count:     func() (int, error) { return len(feed.slots), nil },
		Page: func(limit, offset int) ([]string, error) {
			if offset >= len(feed.slots) {
				pageSlots = nil
				return []string{}, nil
			}
			end := min(offset+limit, len(feed.slots))
			pageSlots = feed.slots[offset:end]
			out := make([]string, 0, len(pageSlots))
			for _, slot := range pageSlots {
				out = append(out, feed.cat.books[slot].UUID)
			}
			return out, nil
		},
		Annotate: func(books []Book) {
			byUUID := make(map[string]int32, len(pageSlots))
			for _, slot := range pageSlots {
				byUUID[feed.cat.books[slot].UUID] = slot
			}
			for i := range books {
				if slot, ok := byUUID[books[i].UUID]; ok {
					_, books[i].Why = feed.reason(slot, kinds)
				}
			}
		},
	}, nil
}

// favsChanged: when u's favorites last changed (unix ms), for /api/me.
func favsChanged(u *User) int64 {
	var t int64
	_ = appDB.QueryRow(`SELECT favs_changed FROM users WHERE id = ?`, u.ID).Scan(&t)
	return t
}

// aggFavTarget: the request's category and value, or a 404 written.
func aggFavTarget(w http.ResponseWriter, r *http.Request) (*category, AggregateItem, bool) {
	c := categoryByKey(r.PathValue("kind"))
	if c == nil {
		http.Error(w, "no such kind", http.StatusNotFound)
		return nil, AggregateItem{}, false
	}
	v, ok := aggValue(c, r.PathValue("name"))
	if !ok {
		http.Error(w, "no such "+c.Label, http.StatusNotFound)
		return nil, AggregateItem{}, false
	}
	return c, v, true
}

// PUT /api/me/favorites/{kind}/{name}
func aggFavoriteHandler(w http.ResponseWriter, r *http.Request) {
	c, v, ok := aggFavTarget(w, r)
	if !ok {
		return
	}
	u := currentUser(r)
	have, err := aggFavNames(u, c.Key, v.Name)
	if err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	if len(have) > 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var n int
	if err := appDB.QueryRow(`SELECT COUNT(*) FROM aggregate_favorites WHERE user_id = ? AND removed_at IS NULL`, u.ID).Scan(&n); err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	if n >= maxAggFavorites {
		http.Error(w, "too many favorites", http.StatusConflict)
		return
	}
	now := time.Now().UnixMilli()
	tx, err := appDB.Begin()
	if err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO aggregate_favorites (user_id, kind, name, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (user_id, kind, name) DO UPDATE SET removed_at = NULL, created_at = excluded.created_at`,
		u.ID, c.Key, v.Name, now); err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	if err := touchFavs(tx, u.ID, now); err != nil || tx.Commit() != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	if c.Key == "author" {
		hcSync.QueueFollow(u.ID, v.Name, "follow", 0) // if they chose to (internal/hardcoversync/follow_push.go)
	}
	w.WriteHeader(http.StatusNoContent)
}

// DELETE /api/me/favorites/{kind}/{name}: under any name browsed as this
// one. Takes values no longer in the library too, so nothing is stuck.
// ?hardcover=1 (an author): also unfollow it on Hardcover, as the user
// ticked in the unstar dialog (internal/hardcoversync/follow_push.go).
func aggUnfavoriteHandler(w http.ResponseWriter, r *http.Request) {
	c := categoryByKey(r.PathValue("kind"))
	raw := strings.TrimSpace(r.PathValue("name"))
	if c == nil || raw == "" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	u := currentUser(r)
	name, _, _ := groups.resolve(c.Key, raw)
	names, err := aggFavNames(u, c.Key, name)
	if err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	if len(names) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	now := time.Now().UnixMilli()
	tx, err := appDB.Begin()
	if err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	var hcID int64 // the author's Hardcover id, if known, for unfollowing
	for _, n := range names {
		var id sql.NullInt64
		if err := tx.QueryRow(`SELECT hc_id FROM aggregate_favorites WHERE user_id = ? AND kind = ? AND name = ?`, u.ID, c.Key, n).Scan(&id); err == nil && id.Valid && hcID == 0 {
			hcID = id.Int64
		}
		// Imported rows are kept as tombstones; our own go.
		if _, err := tx.Exec(`UPDATE aggregate_favorites SET removed_at = ?
			WHERE user_id = ? AND kind = ? AND name = ? AND origin <> 'local'`, now, u.ID, c.Key, n); err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		if _, err := tx.Exec(`DELETE FROM aggregate_favorites
			WHERE user_id = ? AND kind = ? AND name = ? AND origin = 'local'`, u.ID, c.Key, n); err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
	}
	if err := touchFavs(tx, u.ID, now); err != nil || tx.Commit() != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	if c.Key == "author" && r.URL.Query().Get("hardcover") == "1" {
		hcSync.QueueFollow(u.ID, name, "unfollow", hcID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// touchFavs: u's favorites changed (and with them, their recommendations:
// the row as last shown is dropped so the next one is ranked afresh).
func touchFavs(tx *sql.Tx, userID, now int64) error {
	if _, err := tx.Exec(`UPDATE users SET favs_changed = MAX(favs_changed + 1, ?) WHERE id = ?`, now, userID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE rec_state SET shown = NULL WHERE user_id = ?`, userID)
	return err
}

// GET /api/me/favorites
func aggFavoritesHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	favs, err := userAggFavorites(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	// For the unstar dialog (internal/hardcoversync/follow_push.go): which authors are
	// followed on Hardcover, whether the user's link can unfollow, and
	// whether its box starts ticked.
	p := hcSync.LoadFollowPrefs(u.ID)
	if p.CanWrite {
		followed := hcSync.FollowedHere(u.ID)
		for i := range favs {
			favs[i].HCFollowed = favs[i].Kind == "author" && followed[strings.ToLower(favs[i].Name)]
		}
	}
	withFavPictures(favs)
	// gen: the aggregate pages' generation (aggregateGen, in their data-src),
	// for /authors' carousel (web/aggregate.ts) to tell when the counts or
	// pictures it kept may be out of date.
	writeJSON(w, http.StatusOK, map[string]any{"favs": favsChanged(u), "gen": aggregateGen.Load(), "favorites": favs,
		"hc_unfollow": p.CanWrite, "hc_unfollow_default": p.UnfollowDefault,
		// Authors starred here are followed there, if not yet (it's sent in
		// the background): the dialog asks for them too.
		"hc_follow_stars": p.CanWrite && p.Share})
}

// bumpFavs: something the favorites answer shows changed besides the
// stars (a follow on Hardcover, a setting): browsers ask for it again.
func bumpFavs(userID int64) {
	if _, err := appDB.Exec(`UPDATE users SET favs_changed = MAX(favs_changed + 1, ?) WHERE id = ?`, time.Now().UnixMilli(), userID); err != nil {
		log.Println("favorites:", err)
	}
}
