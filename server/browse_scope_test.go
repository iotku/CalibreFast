package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// scopeFixture: searchFixture with Mort in "en", and "English" grouping
// eng and en, as a library with both codes has it.
func scopeFixture(t *testing.T) map[string]string {
	t.Helper()
	setupTestAppDB(t)
	ids := searchFixture(t)
	mustExec(t, calibreDB, `INSERT INTO languages (lang_code) VALUES ('en')`)
	mustExec(t, calibreDB, `UPDATE books_languages_link SET lang_code = (SELECT id FROM languages WHERE lang_code = 'en')
		WHERE book = (SELECT id FROM books WHERE uuid = ?)`, ids["mort"])
	c, err := buildCatalog(calibreDB)
	if err != nil {
		t.Fatal(err)
	}
	libraryCatalog.Store(c)
	origGroups := groups
	groups = loadGroups(filepath.Join(t.TempDir(), groupsFileName))
	t.Cleanup(func() { groups = origGroups; refreshAllCaches() })
	if _, err := groups.set("language", "English", Group{Name: "English", Members: []string{"eng", "en"}}); err != nil {
		t.Fatal(err)
	}
	refreshAllCaches()
	return ids
}

func sortedNames(names []string) []string {
	slices.Sort(names)
	return names
}

// A category page's rail: its value (with a group's members) limits every
// result, and the rail's filters narrow within it.
func TestBrowseScope(t *testing.T) {
	ids := scopeFixture(t)
	english := []string{"colour", "fellow", "hobbit", "mort", "tolkienB", "towers"}
	cases := []struct {
		q    string
		want []string
	}{
		{"scope=lang&scope_value=English", english},
		{"scope=lang&scope_value=en", english}, // a member's page is its group's
		{"scope=lang&scope_value=English&lang=en", []string{"mort"}},
		{"scope=lang&scope_value=English&lang=eng&author=Terry+Pratchett", []string{"colour"}},
		{"scope=lang&scope_value=English&lang=fra", []string{}}, // never wider than the page
		{"scope=lang&scope_value=fra", []string{"emile"}},
		{"scope=tag&scope_value=Fantasy&author=Terry+Pratchett", []string{"colour", "mort"}},
		{"scope=author&scope_value=Terry+Pratchett&tag=Humour", []string{"colour"}},
		{"scope=series&scope_value=Discworld&q=mort", []string{"mort"}},
		{"scope=publisher&scope_value=Gollancz", []string{"colour"}},
		{"scope=tag&scope_value=Nobody", []string{}},
		{"scope=tag", nil},                  // no value: no scope
		{"scope=rating&scope_value=5", nil}, // not a scope: ignored
	}
	for _, c := range cases {
		want := c.want
		if want == nil { // every book
			for k := range ids {
				want = append(want, k)
			}
			want = sortedNames(want)
		}
		if got := sortedNames(browseNames(t, ids, c.q, nil)); !slices.Equal(got, want) {
			t.Errorf("browse %q = %v, want %v", c.q, got, want)
		}
	}
}

// The scope's own facet: a group lists its members first, counted within
// the page; a single value, which every book has, isn't offered.
func TestBrowseScopeFacets(t *testing.T) {
	scopeFixture(t)
	facets := func(q string) facetsResponse {
		t.Helper()
		params, _ := url.ParseQuery(q)
		bq, err := parseBrowse(context.Background(), currentCatalog(), browseParams(params), nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := bq.facets("")
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := facets("scope=lang&scope_value=English")
	if res.Total != 6 {
		t.Errorf("English: %d books, want 6", res.Total)
	}
	var langs []string
	for _, v := range res.Facets[facetLang].Values {
		langs = append(langs, v.Value+":"+strconv.Itoa(v.Count))
	}
	if !slices.Equal(langs, []string{"eng:5", "en:1"}) {
		t.Errorf("English's languages = %v, want [eng:5 en:1]", langs)
	}
	for _, v := range res.Facets[facetAuthor].Values {
		if v.Value == "Jean-Jacques Rousseau" {
			t.Errorf("an author outside the scope is offered: %+v", v)
		}
	}
	// Narrowed to en, eng is still offered (OR within a facet), the rest follows.
	res = facets("scope=lang&scope_value=English&lang=en")
	if res.Total != 1 || len(res.Facets[facetLang].Values) != 2 || !res.Facets[facetLang].Values[0].Selected {
		t.Errorf("English, en: %+v", res)
	}
	// A tag's page: other tags are offered, not its own.
	res = facets("scope=tag&scope_value=Humour")
	if res.Total != 1 || slices.ContainsFunc(res.Facets[facetTag].Values, func(v facetValue) bool { return v.Value == "Humour" }) ||
		!slices.ContainsFunc(res.Facets[facetTag].Values, func(v facetValue) bool { return v.Value == "Fantasy" && v.Count == 1 }) {
		t.Errorf("Humour's tags: %+v", res.Facets[facetTag])
	}
	if n := scopeMemberCounts(currentCatalog(), facetLang, "English"); n["eng"] != 5 || n["en"] != 1 || len(n) != 2 {
		t.Errorf("member counts = %v", n)
	}
}

// The category page: the rail, scoped to it; the group's members as links;
// with a filter chosen, its books from /api/browse.
func TestCategoryPageRail(t *testing.T) {
	scopeFixture(t)
	lang := categoryByKey("language")
	get := func(target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		filteredPageHandler(lang)(rec, httptest.NewRequest("GET", target, nil))
		return rec.Body.String()
	}
	body := get("/lang/English")
	for _, want := range []string{
		`data-scope="lang" data-scope-value="English"`,
		`id="filter-rail-toggle"`,
		`href="/lang/English" aria-current="page">All</a>`,
		`href="/lang/English?lang=eng" data-member="eng" aria-pressed="false">eng<span class="agg-count">5</span>`,
		`href="/lang/English?lang=en" data-member="en" aria-pressed="false">en<span class="agg-count">1</span>`,
		`data-page-url="/lang/English?api=1&amp;sort=title&page={n}"`,
		`data-total-books="6"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/lang/English lacks %s", want)
		}
	}
	body = get("/lang/English?lang=en&sort=author")
	for _, want := range []string{
		`data-page-url="/api/browse?lang=en&amp;scope=lang&amp;scope_value=English&amp;sort=author&page={n}"`,
		`data-total-books="1"`,
		`class="agg-chip is-current" href="/lang/English?sort=author" data-member="en" aria-pressed="true">en`,
		`class="agg-chip" href="/lang/English?lang=en&amp;lang=eng&amp;sort=author" data-member="eng" aria-pressed="false">eng`,
		`href="/lang/English?sort=author">All</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/lang/English?lang=en lacks %s", want)
		}
	}
	body = get("/lang/English?lang=en&lang=eng")
	for _, want := range []string{
		`data-total-books="6"`,
		`class="agg-chip is-current" href="/lang/English?lang=eng" data-member="en" aria-pressed="true">en`,
		`class="agg-chip is-current" href="/lang/English?lang=en" data-member="eng" aria-pressed="true">eng`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/lang/English?lang=en&lang=eng lacks %s", want)
		}
	}
	// The page's scope is its path's, whatever the query says.
	body = get("/lang/English?lang=en&scope=tag&scope_value=Humour")
	if !strings.Contains(body, `data-total-books="1"`) || strings.Contains(body, "Humour") {
		t.Errorf("a scope in the query: %s", body)
	}
	// Its grid's pages: /api/browse with the scope.
	rec := httptest.NewRecorder()
	browseHandler(rec, httptest.NewRequest("GET", "/api/browse?lang=en&scope=lang&scope_value=English&sort=title&page=1", nil))
	if !strings.Contains(rec.Body.String(), `"Mort"`) || strings.Count(rec.Body.String(), `"uuid"`) != 1 {
		t.Errorf("scoped /api/browse: %s", rec.Body)
	}
}

// The category page as a list (listViewCookie): its rows from /api/browse,
// scoped to it, in its sort (?rev=1 too); heads that sort only by the
// page's sorts; the details pane (unless closed); and the grid/list switch
// either way.
func TestCategoryPageList(t *testing.T) {
	scopeFixture(t)
	get := func(c *category, target string, list bool) string {
		t.Helper()
		req := httptest.NewRequest("GET", target, nil)
		if list {
			req.AddCookie(&http.Cookie{Name: listViewCookie, Value: "list"})
		}
		rec := httptest.NewRecorder()
		filteredPageHandler(c)(rec, req)
		return rec.Body.String()
	}
	lang := categoryByKey("language")
	body := get(lang, "/lang/English", false)
	if !strings.Contains(body, `class="view-switch"`) || strings.Contains(body, "data-list-url") || strings.Contains(body, `class="view-list`) || strings.Contains(body, `id="book-pane"`) {
		t.Errorf("/lang/English as covers: want the switch, no list")
	}
	body = get(lang, "/lang/English?lang=en&sort=author&rev=1", true)
	for _, want := range []string{
		`<body class="view-list pane-open">`,
		`<aside id="book-pane" class="book-pane"`,
		`class="pane-toggle"`,
		`data-list-url="/api/browse?fields=list&amp;lang=en&amp;rev=1&amp;scope=lang&amp;scope_value=English&amp;sort=author&page={n}"`,
		`<div class="book-list-head" role="row" data-reverse>`,
		`data-sort="author" aria-current="true">Author</button>`,
		`data-col="publisher"><span class="bl-head-label">Publisher</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/lang/English as a list lacks %s", want)
		}
	}
	// The details pane closed (paneClosedCookie): drawn so.
	req := httptest.NewRequest("GET", "/lang/English", nil)
	req.AddCookie(&http.Cookie{Name: listViewCookie, Value: "list"})
	req.AddCookie(&http.Cookie{Name: paneClosedCookie, Value: "1"})
	rec := httptest.NewRecorder()
	filteredPageHandler(lang)(rec, req)
	if !strings.Contains(rec.Body.String(), `<body class="view-list">`) {
		t.Errorf("/lang/English with the pane closed: want no pane-open")
	}
	// A series page doesn't sort by author: its Author head is only a name.
	series := categoryByKey("series")
	body = get(series, "/series/Discworld", true)
	if strings.Contains(body, `data-sort="author"`) || !strings.Contains(body, `data-col="author"><span class="bl-head-label">Author</span>`) {
		t.Errorf("/series/Discworld's Author head should not sort")
	}
}

// A series page: its books' authors as chips, which narrow it (a comma in a
// name kept as such, not metadata.db's "|"); one author is a link to their
// page; and the Hardcover series it is linked to, every part.
func TestSeriesPageAuthorsAndHardcover(t *testing.T) {
	ids := scopeFixture(t)
	series := categoryByKey("series")
	get := func(target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		filteredPageHandler(series)(rec, httptest.NewRequest("GET", target, nil))
		return rec.Body.String()
	}
	body := get("/series/Discworld")
	if want := `href="/author/Terry%20Pratchett">Terry Pratchett<span class="agg-count">2</span></a>`; !strings.Contains(body, want) {
		t.Errorf("one author: lacks %s", want)
	}
	if strings.Contains(body, `data-facet="author"`) {
		t.Error("one author is offered as a filter")
	}

	// A second author, with a comma, on one book.
	tx, err := calibreDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	aid, err := upsertAuthor(tx, "Ashton, Hugh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO books_authors_link (book, author) SELECT id, ? FROM books WHERE uuid = ?`, aid, ids["mort"]); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	c, err := buildCatalog(calibreDB)
	if err != nil {
		t.Fatal(err)
	}
	libraryCatalog.Store(c)
	refreshAllCaches()

	body = get("/series/Discworld")
	for _, want := range []string{
		`data-facet="author" aria-label="Authors in this series"`,
		`href="/series/Discworld" aria-current="page">All</a>`,
		`href="/series/Discworld?author=Terry&#43;Pratchett" data-member="Terry Pratchett" aria-pressed="false">Terry Pratchett<span class="agg-count">2</span>`,
		`href="/series/Discworld?author=Ashton%2C&#43;Hugh" data-member="Ashton, Hugh" aria-pressed="false">Ashton, Hugh<span class="agg-count">1</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/series/Discworld lacks %s", want)
		}
	}
	if strings.Index(body, ">Terry Pratchett<") > strings.Index(body, ">Ashton, Hugh<") {
		t.Error("authors aren't most books first")
	}
	body = get("/series/Discworld?author=Ashton%2C+Hugh")
	for _, want := range []string{
		`data-total-books="1"`,
		`class="agg-chip is-current" href="/series/Discworld" data-member="Ashton, Hugh" aria-pressed="true">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/series/Discworld?author=Ashton, Hugh lacks %s", want)
		}
	}
	if strings.Contains(body, "Ashton| Hugh") {
		t.Error(`an author's name in metadata.db's "|" form`)
	}

	// Linked to Hardcover in two parts.
	mustExec(t, appDB, `INSERT INTO hardcover_series (name, hc_id, hc_slug, hc_name, identified_at) VALUES ('Discworld', 1, 'discworld', 'Discworld', 1)`)
	mustExec(t, appDB, `INSERT INTO hardcover_series_parts (name, hc_id, hc_slug, hc_name, books) VALUES
		('Discworld', 1, 'discworld', 'Discworld', 41), ('Discworld', 2, 'discworld-companions', 'Discworld Companions', 5), ('Discworld', 3, 'bad slug"', 'Bad', 1)`)
	body = get("/series/Discworld")
	for _, want := range []string{
		`aria-label="This series on Hardcover"`,
		`href="https://hardcover.app/series/discworld" rel="noopener noreferrer" target="_blank" title="Discworld on Hardcover: 41 books">Discworld<span class="agg-count">41</span></a>`,
		`href="https://hardcover.app/series/discworld-companions"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Hardcover links: lacks %s", want)
		}
	}
	if strings.Contains(body, ">Bad<") {
		t.Error("a part with an invalid slug is linked")
	}
}

// Scoped /api/browse (list view and filtered rail): when scope_value names a
// specific member of a multi-member group rather than the group itself, that
// member's books lead in the chosen sort order, followed by the rest.
func TestBrowseScopeMemberFirst(t *testing.T) {
	ids := scopeFixture(t)
	byName := map[string]string{}
	for name, uuid := range ids {
		byName[uuid] = name
	}
	orderOf := func(q string) []string {
		t.Helper()
		params, _ := url.ParseQuery(q)
		sortKey := params.Get("sort")
		if params.Get("rev") == "1" {
			sortKey = orderKey(sortKey, true)
		}
		slots, c, err := browseOrder(context.Background(), browseParams(params), nil, sortKey)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(slots))
		for i, s := range slots {
			out[i] = byName[c.books[s].UUID]
		}
		return out
	}

	groupOrder := orderOf("scope=lang&scope_value=English&sort=title")
	if groupOrder[0] == "mort" {
		t.Fatalf("expected English group order not to start with mort, got %v", groupOrder)
	}
	memberOrder := orderOf("scope=lang&scope_value=en&sort=title")
	if memberOrder[0] != "mort" {
		t.Errorf("en member order = %v, want mort first", memberOrder)
	}
	// The rest of the group stays in title order after mort.
	var wantRest []string
	for _, n := range groupOrder {
		if n != "mort" {
			wantRest = append(wantRest, n)
		}
	}
	if !slices.Equal(memberOrder[1:], wantRest) {
		t.Errorf("en member rest = %v, want %v", memberOrder[1:], wantRest)
	}

	// Reversed sort still puts the focused member first, then the rest reversed.
	revMember := orderOf("scope=lang&scope_value=en&sort=title&rev=1")
	if revMember[0] != "mort" {
		t.Errorf("reversed en member order = %v, want mort first", revMember)
	}
	slices.Reverse(wantRest)
	if !slices.Equal(revMember[1:], wantRest) {
		t.Errorf("reversed en member rest = %v, want %v", revMember[1:], wantRest)
	}

	// Member page HTML: .rail-members shows both "All" and the focused member
	// as active, with the focused member right after "All" and linking back to
	// the full group page to return to normal ordering.
	lang := categoryByKey("language")
	get := func(target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		filteredPageHandler(lang)(rec, httptest.NewRequest("GET", target, nil))
		return rec.Body.String()
	}
	body := get("/lang/en")
	for _, want := range []string{
		`data-facet="lang" data-focus="en" data-group-name="English" data-group-href="/lang/English"`,
		`<a class="agg-chip is-current" href="/lang/English" aria-current="page">All</a>`,
		`<a class="agg-chip is-current is-focus" href="/lang/English" data-member="en" aria-pressed="true" title="Showing en first — click to show all in normal order">en<span class="agg-count">1</span></a>`,
		`<a class="agg-chip" href="/lang/en?lang=eng" data-member="eng" aria-pressed="false">eng<span class="agg-count">5</span></a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/lang/en lacks %s", want)
		}
	}
	if strings.Index(body, `data-member="en"`) > strings.Index(body, `data-member="eng"`) {
		t.Error("/lang/en: focused member should appear before other members")
	}

	// Explicitly filtering to another member clears the focus state.
	body = get("/lang/en?lang=eng")
	if strings.Contains(body, "is-focus") {
		t.Error("/lang/en?lang=eng should not mark en as focused")
	}
	if !strings.Contains(body, `<a class="agg-chip" href="/lang/English">All</a>`) {
		t.Error("/lang/en?lang=eng: All should link to /lang/English")
	}

	// Group page itself has no focus state.
	body = get("/lang/English")
	if strings.Contains(body, "data-focus=") || strings.Contains(body, "is-focus") {
		t.Error("/lang/English should not have focus attributes")
	}
}
