package main

import "testing"

func TestTitleMatching(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"Dune", "dune", true},
		{"Dune", "  Dune ", true},
		// A subtitle on one side only: maybe the same book.
		{"Linnet: A Romance", "Linnet", true},
		{"Linnet: A Romance", "LINNET:  a romance.", true},
		{"The Hobbit", "Hobbit: or There and Back Again", true},
		// Different subtitles: different books.
		{"Dune: Part One", "Dune: Part Two", false},
		// Editions: one without is maybe the same book; two different aren't.
		{"Dune", "Dune (2nd Edition)", true},
		{"Dune, Second Edition", "Dune (2nd ed.)", true},
		{"Dune: Second Edition", "Dune [2nd edition]", true},
		{"Dune (2nd Edition)", "Dune (3rd Edition)", false},
		{"Dune: Revised Edition", "Dune: First Edition", false},
		{"Dune (02nd edition)", "Dune (Second Edition)", true},
		// Bracketed notes aside.
		{"Dune (Dune Chronicles, #1)", "Dune", true},
		{"Dune [Retail]", "Dune: A Novel", true},
		// Other books.
		{"Dune Messiah", "Dune", false},
		{"Dune", "Children of Dune", false},
		{"", "", false},
		{"The", "The", true},
	} {
		if got := splitTitle(c.a).sameBook(splitTitle(c.b)); got != c.same {
			t.Errorf("%q vs %q: same book %v, want %v (%+v, %+v)", c.a, c.b, got, c.same, splitTitle(c.a), splitTitle(c.b))
		}
		if got := splitTitle(c.b).sameBook(splitTitle(c.a)); got != c.same {
			t.Errorf("%q vs %q (swapped): same book %v, want %v", c.b, c.a, got, c.same)
		}
	}
}
