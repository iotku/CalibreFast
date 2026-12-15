package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// cqNames: the fixture books q matches, newest added first.
func cqNames(t *testing.T, ids map[string]string, q string, res cqResolver) []string {
	t.Helper()
	cq, err := compileCalibreQuery(q, res)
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
	return got
}

func TestCalibreQueryMatches(t *testing.T) {
	ids := searchFixture(t)
	db := calibreDB
	mustExec(t, db, `INSERT INTO tags (name) VALUES ('History'), ('History.Europe'), ('Historyish')`)
	for _, tag := range []string{"History", "History.Europe", "Historyish"} {
		mustExec(t, db, `INSERT INTO books_tags_link (book, tag) SELECT b.id, t.id FROM books b, tags t WHERE t.name = ? AND b.uuid = ?`, tag,
			map[string]string{"History": ids["emile"], "History.Europe": ids["tolkienB"], "Historyish": ids["pct"]}[tag])
	}
	mustExec(t, db, `INSERT INTO ratings (rating) VALUES (8), (6)`)
	mustExec(t, db, `INSERT INTO books_ratings_link (book, rating) SELECT b.id, r.id FROM books b, ratings r WHERE r.rating = 8 AND b.uuid = ?`, ids["hobbit"])
	mustExec(t, db, `INSERT INTO books_ratings_link (book, rating) SELECT b.id, r.id FROM books b, ratings r WHERE r.rating = 6 AND b.uuid = ?`, ids["mort"])
	mustExec(t, db, `UPDATE books SET pubdate = '1937-09-21 00:00:00+00:00' WHERE uuid = ?`, ids["hobbit"])
	mustExec(t, db, `UPDATE books SET pubdate = '1987-11-12 00:00:00+00:00' WHERE uuid = ?`, ids["mort"])
	mustExec(t, db, `UPDATE books SET pubdate = '0101-01-01 00:00:00+00:00' WHERE uuid NOT IN (?, ?)`, ids["hobbit"], ids["mort"])
	mustExec(t, db, `INSERT INTO authors (name, sort) VALUES ('Ashton| Hugh', 'Ashton, Hugh')`)
	mustExec(t, db, `INSERT INTO books_authors_link (book, author) SELECT b.id, a.id FROM books b, authors a WHERE a.name = 'Ashton| Hugh' AND b.uuid = ?`, ids["pct"])
	c, err := buildCatalog(db)
	if err != nil {
		t.Fatal(err)
	}
	libraryCatalog.Store(c)

	cases := []struct {
		q    string
		want []string
	}{
		{`tags:"=Fantasy"`, []string{"mort", "colour", "towers", "fellow", "hobbit"}},
		{`tags:"=fantasy" and not formats:pdf`, []string{"colour", "towers", "hobbit"}},
		{`tags:=Fantasy not formats:pdf`, []string{"colour", "towers", "hobbit"}},         // and is implied
		{`authors:pratchett or title:hobbit`, []string{"mort", "colour", "hobbit"}},       // contains
		{`authors:pratchett or title:hobbit and formats:pdf`, []string{"mort", "colour"}}, // and binds tighter
		{`(authors:pratchett or title:hobbit) and formats:pdf`, []string{"mort"}},         // parentheses
		{`title:emile`, []string{"emile"}},                                                // accents ignored
		{`title:"Émile, ou"`, []string{"emile"}},                                          // punctuation counts
		{`tags:"=.History"`, []string{"tolkienB", "emile"}},                               // hierarchy
		{`tags:"=History"`, []string{"emile"}},
		{`tags:History`, []string{"pct", "tolkienB", "emile"}},
		{`authors:"~^terry"`, []string{"mort", "colour"}}, // regex
		{`series:false`, []string{"pct", "tolkienB", "emile"}},
		{`series:"=Discworld" and series_index:>1`, []string{"mort"}},
		{`rating:>=4`, []string{"hobbit"}},
		{`rating:3`, []string{"mort"}},
		{`rating:true`, []string{"mort", "hobbit"}},
		{`publisher:"=Gollancz"`, []string{"colour"}},
		{`publisher:"Allen & Unwin"`, []string{"hobbit"}},
		{`languages:fra`, []string{"emile"}},
		{`languages:French`, []string{"emile"}},
		{`identifiers:isbn:`, []string{"mort", "hobbit"}},
		{`identifiers:=isbn:9780552131063`, []string{"mort"}},
		{`identifiers:amazon:0261`, []string{"towers"}},
		{`identifiers:false and tags:=Fantasy`, []string{"colour", "fellow"}},
		{`pubdate:1937`, []string{"hobbit"}},
		{`pubdate:<1950-01`, []string{"hobbit"}},
		{`pubdate:>=1950`, []string{"mort"}},
		{`pubdate:true`, []string{"mort", "hobbit"}},
		{`date:<2021 and title:mort`, []string{"mort"}},
		{`date:>2020`, nil},
		{`formats:true and not formats:epub`, []string{"mort"}},
		{`authors:"=Ashton, Hugh"`, []string{"pct"}}, // the comma form of "Ashton| Hugh"
		{``, []string{"pct", "tolkienB", "emile", "mort", "colour", "towers", "fellow", "hobbit"}},
	}
	for _, tc := range cases {
		got := cqNames(t, ids, tc.q, cqResolver{})
		if tc.want == nil {
			tc.want = []string{}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.q, got, tc.want)
		}
	}
}

func TestCalibreQueryRefuses(t *testing.T) {
	searchFixture(t)
	vls := map[string]string{"Loop": "vl:Loop2", "Loop2": "vl:Loop", "Fine": "tags:x"}
	res := cqResolver{vl: func(n string) (string, bool) { return lookupFold(vls, n) }}
	cases := map[string]string{
		`tolkien`:                                "plain words",
		`#genre:fantasy`:                         "no custom column #genre",
		`comments:dragons`:                       "descriptions",
		`marked:true`:                            "marked",
		`nonsense:x`:                             "unknown field",
		`title:"open`:                            "quote",
		`(title:x`:                               "parenthesis",
		`title:x or`:                             "ends too soon",
		`title:"~(?=x)"`:                         "RE2",
		`rating:lots`:                            "number",
		`date:last tuesday`:                      "date",
		`date:someday`:                           "date",
		`search:Foo`:                             "saved searches",
		`vl:Loop`:                                "refers back",
		`vl:Missing`:                             "no dynamic shelf",
		`title:x )`:                              "unexpected",
		`identifiers::x`:                         "needs a type",
		`title:` + strings.Repeat("a", cqMaxLen): "too long",
		strings.Repeat("(", 40) + "title:x" + strings.Repeat(")", 40): "nested",
	}
	for q, want := range cases {
		_, err := compileCalibreQuery(q, res)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.60s: got %v, want an error with %q", q, err, want)
		}
	}
	if _, err := compileCalibreQuery(`vl:fine and not vl:"Fine"`, res); err != nil {
		t.Errorf("vl: by name, any case: %v", err)
	}
}

func TestCalibreQueryRelativeDates(t *testing.T) {
	now := time.Date(2026, 3, 15, 12, 0, 0, 0, time.Local)
	book := func(ts string) *catalogBook { return &catalogBook{Timestamp: ts} }
	day := func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05+00:00") }
	cases := []struct {
		v    string
		ts   string
		want bool
	}{
		{"today", day(now), true},
		{"yesterday", day(now.AddDate(0, 0, -1)), true},
		{">30daysago", day(now.AddDate(0, 0, -10)), true},
		{">30daysago", day(now.AddDate(0, 0, -40)), false},
		{"thismonth", day(now.AddDate(0, 0, -3)), true},
		{"thismonth", day(now.AddDate(0, -1, 0)), false},
		{"!=2026", day(now), false},
		{"false", "", true},
		{"false", "0101-01-01 00:00:00+00:00", true},
	}
	for _, tc := range cases {
		n, err := newDateTerm("date", tc.v, now)
		if err != nil {
			t.Fatalf("%s: %v", tc.v, err)
		}
		if got := n.match(nil, book(tc.ts)); got != tc.want {
			t.Errorf("date:%s on %q: %v, want %v", tc.v, tc.ts, got, tc.want)
		}
	}
}

func TestExpandSavedSearches(t *testing.T) {
	saved := map[string]string{"Fantasy": `tags:"=Fantasy"`, "Long": `search:fantasy and formats:epub`}
	got, err := expandSavedSearches(`search:"Long" or title:"search:x"`, saved)
	if err != nil {
		t.Fatal(err)
	}
	if want := `((tags:"=Fantasy") and formats:epub) or title:"search:x"`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if _, err := expandSavedSearches(`search:nope`, saved); err == nil {
		t.Fatal("unknown saved search: no error")
	}
	if _, err := expandSavedSearches(`search:a`, map[string]string{"a": "search:a"}); err == nil {
		t.Fatal("a saved search naming itself: no error")
	}
}

// Custom columns, by datatype, on master's custom-column library
// (customLibrary: Moby Dick and Emma have values, Typee none).
func TestCalibreQueryCustomColumns(t *testing.T) {
	_, _, c := customLibrary(t)
	for q, want := range map[string][]string{
		`#genre:sea`:                    {"Moby Dick"},
		`#GENRE:"=classic"`:             {"Emma", "Moby Dick"},
		`#genre:"=Clas"`:                nil,
		`#genre:~^rom`:                  {"Emma"},
		`#genre:true`:                   {"Emma", "Moby Dick"},
		`#genre:false`:                  {"Typee"},
		`#read:yes`:                     {"Moby Dick"},
		`#read:false`:                   {"Emma"},
		`#read:empty`:                   {"Typee"},
		`not #read:yes`:                 {"Emma", "Typee"},
		`#pages:>300`:                   {"Moby Dick"},
		`#pages:>=300`:                  {"Emma", "Moby Dick"},
		`#pages:<1000`:                  {"Emma", "Moby Dick"}, // no value isn't 0
		`#pages:false`:                  {"Typee"},
		`#readon:2024`:                  {"Moby Dick"},
		`#readon:<2024-01`:              {"Emma"},
		`#readon:false`:                 {"Typee"},
		`#subseries:whales`:             {"Moby Dick"},
		`#stars:4`:                      {"Moby Dick"},
		`#stars:<1`:                     {"Emma", "Typee"}, // unrated counts as 0 stars, as rating: does
		`#status:"=Wanted"`:             {"Emma"},
		`#genre:classic and #read:true`: {"Moby Dick"},
	} {
		cq, err := compileCalibreQuery(q, cqResolver{})
		if err != nil {
			t.Errorf("%s: %v", q, err)
			continue
		}
		var got []string
		for _, s := range evalCalibreQuery(c, cq) {
			got = append(got, c.books[s].Title)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", q, got, want)
		}
	}
	for q, want := range map[string]string{
		`#nosuch:x`:    "no custom column #nosuch",
		`#note:whale`:  "long-text column",
		`#comp:x`:      "can't search (composite)",
		`#pages:lots`:  "takes a number",
		`#readon:soon`: "takes a date",
		`#read:maybe`:  "yes, no or empty",
	} {
		_, err := compileCalibreQuery(q, cqResolver{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", q, err, want)
		}
	}
}
