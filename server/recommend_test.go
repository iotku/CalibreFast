package main

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
)

func TestRecommend(t *testing.T) {
	db := catalogFixture(t)
	setupTestAppDB(t)
	t.Chdir(t.TempDir())
	add := func(title string, author string, tags []string, series string, index float64) string {
		uuid := addTestBook(t, db, title, []string{author}, tags, series, "epub")
		if series != "" {
			mustExec(t, db, `UPDATE books SET series_index = ? WHERE uuid = ?`, index, uuid)
		}
		return uuid
	}
	// A series, read up to book 2; book 3 is next.
	dune1 := add("Dune", "Herbert", []string{"Fiction", "Desert Planets"}, "Dune", 1)
	dune2 := add("Dune Messiah", "Herbert", []string{"Fiction", "Desert Planets"}, "Dune", 2)
	dune3 := add("Children of Dune", "Herbert", []string{"Fiction", "Desert Planets"}, "Dune", 3)
	add("God Emperor of Dune", "Herbert", []string{"Fiction"}, "Dune", 4)
	// Sharing the rare tag ranks above sharing only "Fiction".
	arrakis := add("Sand Worlds", "Someone", []string{"Fiction", "Desert Planets"}, "", 0)
	other := add("A Herbert Novel", "Herbert", []string{"Fiction"}, "", 0)
	var plain []string
	for i := range 10 {
		plain = append(plain, add("Plain "+strconv.Itoa(i), "Nobody", []string{"Fiction"}, "", 0))
	}
	junk := add("Owned Thing", "Nobody", []string{"Owned"}, "", 0)
	if err := writeLibraryPages(); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(1, 2))

	// Nothing marked: nothing to go on.
	if recs, _, tags := recommend(readingMarks{Reading: map[string]*float64{}}, nil, rng, 0); len(recs) != 0 || len(tags) != 0 {
		t.Fatalf("no seeds: %v %v", recs, tags)
	}

	m := readingMarks{
		Reading:  map[string]*float64{dune2: nil},
		Finished: []string{dune1},
	}
	recs, _, tags := recommend(m, nil, rng, 0)
	// Everything not marked, apart from the Owned book (no shared tag),
	// which can only come up as a wildcard.
	var ranked []recBook
	for _, r := range recs {
		if r.Kind == "discover" {
			if r.Book.UUID != junk || r.Because != "" {
				t.Fatalf("wildcard: %+v", r)
			}
			continue
		}
		ranked = append(ranked, r)
	}
	if len(ranked) != 14 {
		t.Fatalf("recs: %+v", recs)
	}
	// Next in series first, after the furthest one read.
	if recs[0].Book.UUID != dune3 || recs[0].Kind != "series" || recs[0].Because != "Dune Messiah" {
		t.Fatalf("first: %+v", recs[0])
	}
	// Then the rare shared tag.
	if recs[1].Book.UUID != arrakis || recs[1].Kind != "tags" || recs[1].Because == "" {
		t.Fatalf("second: %+v", recs[1])
	}
	// No author more than twice until there's nothing else left: Herbert's
	// third book and Nobody's third wait for the end of the list.
	count := map[string]int{}
	for _, r := range recs[:5] {
		if count[r.Book.Authors]++; count[r.Book.Authors] > recAuthorPerRow {
			t.Fatalf("author over the cap: %+v", recs[:5])
		}
	}
	for _, r := range recs {
		if r.Book.UUID == dune1 || r.Book.UUID == dune2 || (r.Book.UUID == junk && r.Kind != "discover") {
			t.Fatalf("recommended a marked or unrelated book: %+v", r)
		}
	}
	// The rare tag first: it's on fewer books.
	if !slices.Equal(tags, []string{"Desert Planets", "Fiction"}) {
		t.Fatalf("tags: %q", tags)
	}

	// Marked books are never recommended; a wanted next-in-series still is.
	m.Wanted = []string{dune3, arrakis}
	recs, _, _ = recommend(m, nil, rng, 0)
	if recs[0].Book.UUID != dune3 {
		t.Fatalf("wanted next in series: %+v", recs[0])
	}
	for _, r := range recs[1:] {
		if r.Book.UUID == arrakis {
			t.Fatal("recommended a wanted book")
		}
	}
	_ = other

	// Paused and dropped books are marked too: never recommended. A paused
	// one is still read so far (its series goes on after it); a dropped one
	// isn't something to find more like.
	recs, _, _ = recommend(readingMarks{Reading: map[string]*float64{}, Paused: []string{dune2}, Dropped: []string{arrakis}}, nil, rng, 0)
	if len(recs) == 0 || recs[0].Book.UUID != dune3 {
		t.Fatalf("after a paused book: %+v", recs)
	}
	for _, r := range recs {
		if r.Book.UUID == dune2 || r.Book.UUID == arrakis {
			t.Fatalf("recommended a paused or dropped book: %+v", r)
		}
	}
	if recs, _, _ := recommend(readingMarks{Reading: map[string]*float64{}, Dropped: []string{dune1}}, nil, rng, 0); len(recs) != 0 {
		t.Fatalf("a dropped book alone seeded suggestions: %+v", recs)
	}

	// An excluded tag doesn't count.
	mustExecApp := func(q string, args ...any) {
		if _, err := appDB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExecApp(`INSERT INTO discover_tags (name, mode) VALUES ('Desert Planets', 'deny')`)
	tagSettingsVersion.Add(1)
	_, _, tags = recommend(m, nil, rng, 0)
	if slices.Contains(tags, "Desert Planets") {
		t.Fatalf("excluded tag scored: %q", tags)
	}
}

func TestBecauseRows(t *testing.T) {
	db := catalogFixture(t)
	setupTestAppDB(t)
	t.Chdir(t.TempDir())
	n := 0
	add := func(title string, tags ...string) string {
		n++
		return addTestBook(t, db, title, []string{"Author " + strconv.Itoa(n)}, tags, "", "epub")
	}
	dune := add("Dune", "Desert")
	emma := add("Emma", "Regency")
	saved := add("Saved One", "Pirates")
	var desert, pirates []string
	for i := range 6 {
		desert = append(desert, add("Desert "+strconv.Itoa(i), "Desert"))
		pirates = append(pirates, add("Pirates "+strconv.Itoa(i), "Pirates"))
	}
	add("Regency 1", "Regency")
	add("Regency 2", "Regency")
	for i := range 20 {
		add("Filler "+strconv.Itoa(i), "Filler")
	}
	if err := writeLibraryPages(); err != nil {
		t.Fatal(err)
	}
	m := readingMarks{Reading: map[string]*float64{}, Finished: []string{dune, emma}, Wanted: []string{saved}}
	l, _ := rankRecs(m, nil, nil, rand.New(rand.NewPCG(1, 2)))
	finished := map[string]bool{dune: true, emma: true}

	// Whatever the pick, Dune is the one with enough (Emma has 2); the saved
	// book isn't finished, so Pirates never comes.
	for day := range uint64(5) {
		rows := l.becauseRows(finished, map[string]bool{desert[0]: true}, rand.New(rand.NewPCG(7, day)))
		if len(rows) != 1 || rows[0].Seed != "Dune" || rows[0].SeedUUID != dune {
			t.Fatalf("day %d: rows %+v", day, rows)
		}
		var got []string
		for _, r := range rows[0].Books {
			got = append(got, r.Book.UUID)
			if r.Because != "Dune" {
				t.Errorf("because %q", r.Because)
			}
		}
		slices.Sort(got)
		want := slices.Clone(desert[1:]) // desert[0] is in the Recommended row
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("books %v, want %v", got, want)
		}
	}
	// Finished books with too few: no row.
	if rows := l.becauseRows(map[string]bool{emma: true}, nil, rand.New(rand.NewPCG(1, 1))); len(rows) != 0 {
		t.Errorf("too few: %+v", rows)
	}
	if rows := l.becauseRows(nil, nil, rand.New(rand.NewPCG(1, 1))); len(rows) != 0 {
		t.Errorf("nothing finished: %+v", rows)
	}
	_ = pirates
}
