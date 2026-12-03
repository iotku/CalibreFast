package main

import (
	"reflect"
	"testing"

	"github.com/iotku/CalibreFast/pkg/hardcover"
)

// The kept Hardcover reviews (hardcover_reviews.go) are worked out again
// only for the series a change could touch, and always equal a fresh
// review.
func TestHardcoverReviewsKept(t *testing.T) {
	db := catalogFixture(t)
	setupTestAppDB(t)
	t.Chdir(t.TempDir())
	placeholdersChanged()
	hcReviewsReset()
	t.Cleanup(func() { hcReviewsReset(); placeholdersChanged() })
	pratchett, herbert := []string{"Terry Pratchett"}, []string{"Frank Herbert"}
	addTestBook(t, db, "Mort", pratchett, nil, "Discworld", "epub")
	addTestBook(t, db, "Dune", herbert, nil, "Dune", "epub")
	if err := writeLibraryPages(); err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]*hardcover.SeriesDetail{
		"Discworld": {Series: hardcover.Series{ID: 9, Name: "Discworld", Slug: "discworld"}, Entries: []hardcover.Entry{
			{BookID: 1, Title: "Mort", Position: pos(1), Authors: pratchett},
			{BookID: 13, Title: "Small Gods", Position: pos(2), Authors: pratchett},
		}},
		"Dune": {Series: hardcover.Series{ID: 5, Name: "Dune", Slug: "dune"}, Entries: []hardcover.Entry{
			{BookID: 50, Title: "Dune", Position: pos(1), Authors: herbert},
			{BookID: 51, Title: "Dune Messiah", Position: pos(2), Authors: herbert},
		}},
	} {
		if err := hcLinks.SaveLink(name, d, 0); err != nil {
			t.Fatal(err)
		}
	}
	worked := func() int {
		hcReviews.Lock()
		defer hcReviews.Unlock()
		return hcReviews.worked
	}
	// check reads the kept reviews, wants n of them worked out again, and
	// each to equal a fresh one.
	check := func(step string, n int) map[string]*hcKeptReview {
		t.Helper()
		before := worked()
		rows := hcLinkedReviews()
		if got := worked() - before; got != n {
			t.Errorf("%s: %d reviews worked out, want %d", step, got, n)
		}
		out := map[string]*hcKeptReview{}
		for _, r := range rows {
			out[r.Link.Name] = &r
			s, _ := hcSeries(r.Link.Name)
			fresh, err := hcLinks.ReviewFor(s, r.Link)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(fresh, r.With) {
				t.Errorf("%s: %s kept %+v, fresh %+v", step, r.Link.Name, r.With, fresh)
			}
		}
		if len(out) != 2 {
			t.Fatalf("%s: %d reviews", step, len(out))
		}
		return out
	}
	revs := check("first", 2)
	if revs["Discworld"].With.Pending() != 1 || revs["Dune"].With.Pending() != 1 {
		t.Fatalf("pending: %d %d", revs["Discworld"].With.Pending(), revs["Dune"].With.Pending())
	}
	check("again", 0)

	// A book outside the series whose title is on Discworld's list.
	addTestBook(t, db, "Small Gods", pratchett, nil, "", "epub")
	flush := func(uuids ...string) {
		t.Helper()
		catalogChanged(uuids...)
		if err := catalogFlush(); err != nil {
			t.Fatal(err)
		}
	}
	var small string
	if err := db.QueryRow(`SELECT uuid FROM books WHERE title = 'Small Gods'`).Scan(&small); err != nil {
		t.Fatal(err)
	}
	flush(small)
	if revs = check("title match", 1); len(revs["Discworld"].With.Untagged) != 1 {
		t.Fatalf("untagged %+v", revs["Discworld"].With.Untagged)
	}
	// One that touches neither.
	flush(addTestBook(t, db, "Neuromancer", []string{"William Gibson"}, nil, "", "epub"))
	check("unrelated book", 0)
	// A book added to Dune's series.
	flush(addTestBook(t, db, "Children of Dune", herbert, nil, "Dune", "epub"))
	check("in series", 1)

	// A placeholder for Dune Messiah: Dune only, and it's no longer pending.
	if err := savePlaceholder(&placeholder{Meta: OPFMetadata{Title: "Dune Messiah", Creators: herbert, Series: "Dune", SeriesIndex: "2"}}, nil); err != nil {
		t.Fatal(err)
	}
	if revs = check("placeholder", 1); revs["Dune"].With.Pending() != 0 || revs["Dune"].Without.Pending() != 1 {
		t.Fatalf("with placeholders %d, without %d", revs["Dune"].With.Pending(), revs["Dune"].Without.Pending())
	}
	// A dismissal in Discworld: Discworld only.
	if _, err := hcLinks.Dismiss("Discworld", []int64{13}); err != nil {
		t.Fatal(err)
	}
	if revs = check("dismiss", 1); len(revs["Discworld"].With.Dismissed) != 1 {
		t.Fatalf("dismissed %+v", revs["Discworld"].With.Dismissed)
	}
	// Unlinked: gone.
	if err := hcLinks.Unlink("Dune"); err != nil {
		t.Fatal(err)
	}
	if rows := hcLinkedReviews(); len(rows) != 1 || rows[0].Link.Name != "Discworld" {
		t.Fatalf("after unlink: %+v", rows)
	}
}
