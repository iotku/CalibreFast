package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// browseNames: the books params selects for u, by fixture name, in order.
func browseNames(t *testing.T, ids map[string]string, query string, u *User) []string {
	t.Helper()
	params, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	p := browseParams(params)
	c := currentCatalog()
	bq, err := parseBrowse(context.Background(), c, p, u)
	if err != nil {
		t.Fatal(err)
	}
	key := sortByTitle
	if s := params.Get("sort"); s != "" {
		key = s
	}
	slots, err := bq.order(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	byUUID := map[string]string{}
	for k, v := range ids {
		byUUID[v] = k
	}
	got := []string{}
	for _, s := range slots {
		got = append(got, byUUID[c.books[s].UUID])
	}
	return got
}

func TestBrowseFilters(t *testing.T) {
	setupTestAppDB(t)
	ids := searchFixture(t)
	cases := []struct {
		q    string
		want []string
	}{
		{"author=Terry+Pratchett", []string{"colour", "mort"}},
		{"author=Terry+Pratchett&author=Jean-Jacques+Rousseau", []string{"colour", "emile", "mort"}}, // OR within
		{"tag=Fantasy&series=Discworld", []string{"colour", "mort"}},                                 // AND across
		{"tag=Fantasy&tag=Humour&author=J.+R.+R.+Tolkien", []string{"fellow", "hobbit", "towers"}},
		{"tag=Humour", []string{"colour"}},
		{"publisher=Gollancz", []string{"colour"}},
		{"lang=fra", []string{"emile"}},
		{"format=pdf", []string{"fellow", "mort"}},
		{"format=.PDF", []string{"fellow", "mort"}},
		{"format=pdf&q=pratchett", []string{"mort"}},
		{"q=tolkien&series=Middle-earth", []string{"hobbit"}},
		{"series=Discworld&sort=series", []string{"colour", "mort"}},
		// Names that aren't in the library match nothing; they never widen.
		{"author=Nobody", []string{}},
		{"author=Nobody&author=Terry+Pratchett", []string{"colour", "mort"}},
		{"rating=6", []string{}},
		{"added=forever", []string{}},
		{"added=7d", []string{}}, // the fixture's books were added in 2020
		// Signed out: per-user facets match nothing.
		{"status=none", []string{}},
		{"shelf=1", []string{}},
	}
	for _, c := range cases {
		if got := browseNames(t, ids, c.q, nil); !slices.Equal(got, c.want) {
			t.Errorf("browse %q = %v, want %v", c.q, got, c.want)
		}
	}
}

func TestBrowseUserFacets(t *testing.T) {
	setupTestAppDB(t)
	ids := searchFixture(t)
	me, err := createUser("reader", "correct horse battery", false)
	if err != nil {
		t.Fatal(err)
	}
	other, err := createUser("other", "correct horse battery", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := setStatus(me.ID, ids["mort"], "reading", "manual"); err != nil {
		t.Fatal(err)
	}
	if err := setStatus(me.ID, ids["hobbit"], "finished", "manual"); err != nil {
		t.Fatal(err)
	}
	if err := setStatus(other.ID, ids["colour"], "reading", "manual"); err != nil {
		t.Fatal(err)
	}
	shelf := func(owner *User, name string, books ...string) int64 {
		res, err := appDB.Exec(`INSERT INTO shelves (owner_id, name, created_at, updated_at) VALUES (?, ?, 0, 0)`, owner.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		for _, b := range books {
			if _, err := appDB.Exec(`INSERT INTO shelf_books (shelf_id, book_uuid, added_at) VALUES (?, ?, 0)`, id, ids[b]); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	mine := shelf(me, "To read", "emile", "towers")
	theirs := shelf(other, "Theirs", "colour")
	if _, err := appDB.Exec(`UPDATE shelves SET shared = 1 WHERE id = ?`, theirs); err != nil {
		t.Fatal(err)
	}
	q := func(s string, id int64) string { return s + "=" + strconv.FormatInt(id, 10) }

	cases := []struct {
		q    string
		u    *User
		want []string
	}{
		{"status=reading", me, []string{"mort"}},
		{"status=reading&status=finished", me, []string{"hobbit", "mort"}},
		{"status=none&author=Terry+Pratchett", me, []string{"colour"}},
		{"status=reading", other, []string{"colour"}},
		{q("shelf", mine), me, []string{"emile", "towers"}},
		// Another user's shelf, even shared: not a filter of yours.
		{q("shelf", theirs), me, []string{}},
		{q("shelf", mine), other, []string{}},
	}
	for _, c := range cases {
		if got := browseNames(t, ids, c.q, c.u); !slices.Equal(got, c.want) {
			t.Errorf("browse %q as %s = %v, want %v", c.q, c.u.Username, got, c.want)
		}
	}

	// Facet counts leave out their own facet: choosing Pratchett still
	// lists the other authors, with what they'd add.
	rec := httptest.NewRecorder()
	browseFacetsHandler(rec, asUser(httptest.NewRequest("GET", "/api/browse/facets?author=Terry+Pratchett&tag=Fantasy", nil), me))
	var res facetsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Total != 2 {
		t.Errorf("total %d, want 2", res.Total)
	}
	count := func(f, v string) (int, bool) {
		for _, x := range res.Facets[f].Values {
			if x.Value == v {
				return x.Count, x.Selected
			}
		}
		return -1, false
	}
	if n, sel := count(facetAuthor, "Terry Pratchett"); n != 2 || !sel {
		t.Errorf("Pratchett: %d %v", n, sel)
	}
	if n, _ := count(facetAuthor, "J. R. R. Tolkien"); n != 3 {
		t.Errorf("Tolkien (Fantasy, any author): %d, want 3", n)
	}
	if n, _ := count(facetTag, "Humour"); n != 1 {
		t.Errorf("Humour (Pratchett, any tag): %d, want 1", n)
	}
	if n, _ := count(facetStatus, "reading"); n != 1 {
		t.Errorf("reading: %d, want 1", n)
	}
	if _, ok := res.Facets[facetShelf]; !ok {
		t.Error("no shelf facet for a signed-in user")
	}
	for _, v := range res.Facets[facetShelf].Values {
		if v.Value == strconv.FormatInt(theirs, 10) {
			t.Error("another user's shelf listed")
		}
	}

	// Signed out: no per-user facets at all.
	rec = httptest.NewRecorder()
	browseFacetsHandler(rec, httptest.NewRequest("GET", "/api/browse/facets", nil))
	res = facetsResponse{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Facets[facetStatus]; ok {
		t.Error("status facet for a guest")
	}
	if res.Total != len(ids) {
		t.Errorf("total %d, want %d", res.Total, len(ids))
	}
}

func TestBrowseHandler(t *testing.T) {
	setupTestAppDB(t)
	ids := searchFixture(t)
	rec := httptest.NewRecorder()
	browseHandler(rec, httptest.NewRequest("GET", "/api/browse?series=Discworld&sort=series&fields=list", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var rows []listBook
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].UUID != ids["colour"] || rows[0].Series != "Discworld" || rows[1].Formats[0] != "pdf" || rows[0].Added == "" {
		t.Errorf("got %+v", rows)
	}
	// The list's other columns (book-list.ts): publisher, tags, languages by name.
	if rows[0].Publisher != "Gollancz" || !slices.Equal(rows[0].Tags, []string{"Fantasy", "Humour"}) && !slices.Equal(rows[0].Tags, []string{"Humour", "Fantasy"}) ||
		!slices.Equal(rows[0].Languages, []string{"English"}) {
		t.Errorf("columns: publisher %q, tags %q, languages %q", rows[0].Publisher, rows[0].Tags, rows[0].Languages)
	}
	rec = httptest.NewRecorder()
	browseHandler(rec, httptest.NewRequest("GET", "/api/browse?series=Discworld&page=2", nil))
	if rec.Body.String() != "[]\n" {
		t.Errorf("page past the end: %q", rec.Body)
	}

	// /books with a filter: its grid pages from /api/browse.
	rec = httptest.NewRecorder()
	latestHandler(rec, httptest.NewRequest("GET", "/books?tag=Humour", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `data-page-url="/api/browse?sort=added&amp;tag=Humour&page={n}"`) || !strings.Contains(body, `data-total-books="1"`) {
		t.Errorf("filtered Latest page: %s", body)
	}
}

// A language group (eng, en, en-US, all "English") is still chosen in the
// rail one code at a time: names more than one value shares carry the code.
func TestLabelLangCodes(t *testing.T) {
	vals := []facetValue{{Value: "eng", Name: "English"}, {Value: "en-US", Name: "English"}, {Value: "fr", Name: "French"}}
	labelLangCodes(vals)
	var got []string
	for _, v := range vals {
		got = append(got, v.Name)
	}
	if want := []string{"English (eng)", "English (en-US)", "French"}; !slices.Equal(got, want) {
		t.Errorf("labels: %v, want %v", got, want)
	}
}
