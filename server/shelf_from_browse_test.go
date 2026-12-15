package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// calibreNames: the fixture books a Calibre search finds, sorted.
func calibreNames(t *testing.T, ids map[string]string, q string, owner sql.NullInt64) []string {
	t.Helper()
	cq, err := compileShelfQuery(q, owner, "")
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	byUUID := map[string]string{}
	for k, v := range ids {
		byUUID[v] = k
	}
	c := currentCatalog()
	got := []string{}
	for _, s := range evalCalibreQuery(c, cq) {
		got = append(got, byUUID[c.books[s].UUID])
	}
	slices.Sort(got)
	return got
}

// The rail's choices, as a Calibre search, find the books the rail shows.
func TestBrowseToCalibreQuery(t *testing.T) {
	setupTestAppDB(t)
	ids := searchFixture(t)
	for _, q := range []string{
		"author=Terry+Pratchett",
		"author=Terry+Pratchett&author=Jean-Jacques+Rousseau",
		"tag=Fantasy&series=Discworld",
		"tag=Fantasy&tag=Humour&author=J.+R.+R.+Tolkien",
		"publisher=Gollancz",
		"lang=fra",
		"format=pdf",
		"format=.PDF&q=pratchett",
		"q=tolkien&series=Middle-earth",
		"q=hobbit",
		`q="colour of"`,
		"q=author:tolkien+-title:towers",
		"q=tag:humour",
		"q=format:epub",
		"author=Nobody",
		"rating=4",
		"added=7d",
	} {
		params, _ := url.ParseQuery(q)
		cq, left := browseToCalibreQuery(currentCatalog(), params, sql.NullInt64{})
		if len(left) > 0 {
			t.Errorf("%s: left out %v", q, left)
		}
		want := sortedNames(browseNames(t, ids, q, nil))
		if got := calibreNames(t, ids, cq, sql.NullInt64{}); !slices.Equal(got, want) {
			t.Errorf("%s → %s: %v, want %v", q, cq, got, want)
		}
	}
}

// Only leaving out: CalibreFast's search shows nothing for it, where the
// shelf keeps every book without the word, as Calibre would.
func TestBrowseToCalibreQueryOnlyNot(t *testing.T) {
	setupTestAppDB(t)
	ids := searchFixture(t)
	cq, _ := browseToCalibreQuery(currentCatalog(), url.Values{"q": {"-pratchett"}}, sql.NullInt64{})
	if got := calibreNames(t, ids, cq, sql.NullInt64{}); slices.Contains(got, "mort") || !slices.Contains(got, "hobbit") {
		t.Fatalf("%s: %v", cq, got)
	}
}

// A category page's scope, a group of its values among them.
func TestBrowseToCalibreQueryScope(t *testing.T) {
	ids := scopeFixture(t)
	for _, q := range []string{
		"scope=lang&scope_value=English",
		"scope=lang&scope_value=English&tag=Fantasy",
		"scope=author&scope_value=Terry+Pratchett&q=mort",
	} {
		params, _ := url.ParseQuery(q)
		cq, _ := browseToCalibreQuery(currentCatalog(), params, sql.NullInt64{})
		want := sortedNames(browseNames(t, ids, q, nil))
		if got := calibreNames(t, ids, cq, sql.NullInt64{}); !slices.Equal(got, want) {
			t.Errorf("%s → %s: %v, want %v", q, cq, got, want)
		}
	}
}

// Values that would read as Calibre syntax are quoted to mean themselves.
func TestCalibreQuote(t *testing.T) {
	for _, v := range []string{`plain`, `say "hi"`, `back\slash`, `=equals`, `~tilde`, `\lead`, `true`, `FALSE`, `a or b`, `(x)`} {
		q := "title:" + cqQuote("", v)
		cq, err := compileCalibreQuery(q, cqResolver{})
		if err != nil {
			t.Errorf("%s: %v", q, err)
			continue
		}
		term, ok := cq.root.(*cqTextTerm)
		if !ok || term.t.mode != cqContains || term.t.s != cqFold(v) {
			t.Errorf("%q → %s: %#v", v, q, cq.root)
		}
		q = "title:" + cqQuote("=", v)
		if cq, err = compileCalibreQuery(q, cqResolver{}); err != nil {
			t.Errorf("%s: %v", q, err)
		} else if term, ok := cq.root.(*cqTextTerm); !ok || term.t.mode != cqExact || term.t.s != cqFold(v) {
			t.Errorf("%q → %s: %#v", v, q, cq.root)
		}
	}
}

func TestShelfFromBrowseHandler(t *testing.T) {
	setupTestAppDB(t)
	searchFixture(t)
	alice, _ := createUser("alice", "longenough-pw", false)
	mux := dynamicMux()
	mux.HandleFunc("GET /api/shelves/from-browse", requireUser(shelfFromBrowseHandler))
	type answer struct {
		Query   string   `json:"query"`
		Name    string   `json:"name"`
		LeftOut []string `json:"left_out"`
		Count   *int     `json:"count"`
		Error   string   `json:"error"`
	}
	get := func(q string) answer {
		t.Helper()
		rec := call(t, mux, alice, "GET", "/api/shelves/from-browse?"+q, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", q, rec.Code, rec.Body)
		}
		var a answer
		_ = json.Unmarshal(rec.Body.Bytes(), &a)
		return a
	}
	if a := get("series=Discworld"); a.Query != `series:"=Discworld"` || a.Name != "Discworld" || a.Count == nil || *a.Count != 2 || len(a.LeftOut) != 0 {
		t.Fatalf("series: %+v", a)
	}
	if a := get(""); a.Error == "" || a.Count != nil {
		t.Fatalf("nothing chosen: %+v", a)
	}

	// Personal filters: a dynamic shelf of hers becomes vl:, the rest is left out.
	disc := Shelf{}
	_ = json.Unmarshal(call(t, mux, alice, "POST", "/api/shelves", `{"name":"Disc \"world\"","query":"series:\"=Discworld\""}`).Body.Bytes(), &disc)
	plain := Shelf{}
	_ = json.Unmarshal(call(t, mux, alice, "POST", "/api/shelves", `{"name":"Plain"}`).Body.Bytes(), &plain)
	a := get("shelf=" + itoa(disc.ID) + "&tag=Humour")
	if a.Query != `tags:"=Humour" and vl:"Disc \"world\""` || a.Count == nil || *a.Count != 1 || len(a.LeftOut) != 0 {
		t.Fatalf("dynamic shelf filter: %+v", a)
	}
	a = get("shelf=" + itoa(plain.ID) + "&status=reading&tag=Humour")
	if a.Query != `tags:"=Humour"` || !slices.Equal(a.LeftOut, []string{"reading status", "shelves"}) {
		t.Fatalf("personal filters: %+v", a)
	}

	// Saved, it's a dynamic shelf like any other.
	rec := call(t, mux, alice, "POST", "/api/shelves", `{"name":"Funny","query":`+strings.TrimSpace(string(mustJSONBytes(a.Query)))+`}`)
	var s Shelf
	_ = json.Unmarshal(rec.Body.Bytes(), &s)
	if rec.Code != http.StatusCreated || !s.Dynamic || s.Count != 1 {
		t.Fatalf("saved: %d %s", rec.Code, rec.Body)
	}

	// Signed out: no.
	if rec := call(t, mux, nil, "GET", "/api/shelves/from-browse?tag=Humour", ""); rec.Code == http.StatusOK {
		t.Fatalf("signed out: %d", rec.Code)
	}
}
