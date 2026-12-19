package main

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode"
)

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

// The regular expressions splitTitle was first written with, kept as the
// reference its hand-written scanning must agree with.
var (
	oldEditionRe = regexp.MustCompile(`(?i)(\d+(?:st|nd|rd|th)|[\p{L}']+)\s+(?:edition\b|ed\.)`)
	oldBracketRe = regexp.MustCompile(`[(\[{][^)\]}]*[)\]}]`)
	oldOrdinalRe = regexp.MustCompile(`^(\d+)(?:st|nd|rd|th)$`)
)

func oldSplitTitle(title string) titleParts {
	var p titleParts
	if m := oldEditionRe.FindStringSubmatchIndex(title); m != nil {
		word := strings.ToLower(title[m[2]:m[3]])
		if n := oldOrdinalRe.FindStringSubmatch(word); n != nil {
			word = strings.TrimLeft(n[1], "0")
		} else if n, ok := ordinals[word]; ok {
			word = n
		}
		p.edition = word
		title = title[:m[0]] + " " + title[m[1]:]
	}
	title = oldBracketRe.ReplaceAllString(title, " ")
	main, sub, _ := strings.Cut(title, ":")
	p.main = oldTitleWords(main)
	for _, article := range []string{"the ", "a ", "an "} {
		if rest, ok := strings.CutPrefix(p.main, article); ok && rest != "" {
			p.main = rest
			break
		}
	}
	p.subtitle = oldTitleWords(sub)
	return p
}

func oldTitleWords(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}), " ")
}

func checkSameSplit(t *testing.T, title string) {
	t.Helper()
	want := oldSplitTitle(title)
	if got := splitTitle(title); got != want {
		t.Fatalf("splitTitle(%q) = %+v, the expressions give %+v", title, got, want)
	}
	if got := titleMain(title); got != want.main {
		t.Fatalf("titleMain(%q) = %q, want %q", title, got, want.main)
	}
}

func TestSplitTitleCases(t *testing.T) {
	for _, c := range []struct {
		title string
		want  titleParts
	}{
		{"", titleParts{}},
		{"   ", titleParts{}},
		{"The", titleParts{main: "the"}},
		{"The Hobbit", titleParts{main: "hobbit"}},
		{"A", titleParts{main: "a"}},
		{"An Ode", titleParts{main: "ode"}},
		{"Anode", titleParts{main: "anode"}},
		{"The The", titleParts{main: "the"}},
		{"THE   hobbit!!", titleParts{main: "hobbit"}},
		{"Linnet: A Romance", titleParts{main: "linnet", subtitle: "a romance"}},
		{"a: b: c", titleParts{main: "a", subtitle: "b c"}},
		{":", titleParts{}},
		{"Dune (2nd Edition)", titleParts{main: "dune", edition: "2"}},
		{"Dune, Second Edition", titleParts{main: "dune", edition: "2"}},
		{"Dune (2nd ed.)", titleParts{main: "dune", edition: "2"}},
		{"Dune (02nd edition)", titleParts{main: "dune", edition: "2"}},
		{"Dune 0th edition", titleParts{main: "dune"}},
		{"Dune: Revised Edition", titleParts{main: "dune", edition: "revised"}},
		{"Dune Kindle edition: x", titleParts{main: "dune", subtitle: "x", edition: "kindle"}},
		{"Dune 1ST EDITION", titleParts{main: "dune", edition: "1"}},
		{"Dune 1ſt edition", titleParts{main: "dune", edition: "1ſt"}},
		{"Dune x1stx edition", titleParts{main: "dune x1", edition: "stx"}},
		{"Dune editions", titleParts{main: "dune editions"}},
		{"Dune editionsed.", titleParts{main: "dune editionsed"}},
		{"Dune édition", titleParts{main: "dune édition"}},
		{"Dune editioné", titleParts{main: "é", edition: "dune"}},
		{"Dune edition_", titleParts{main: "dune edition"}},
		{"edition", titleParts{main: "edition"}},
		{"- edition", titleParts{main: "edition"}},
		{"Dune\t\n edition 2", titleParts{main: "2", edition: "dune"}},
		{"Dune's edition", titleParts{edition: "dune's"}},
		{"Dune (Dune Chronicles, #1)", titleParts{main: "dune"}},
		{"Dune ((a) b)", titleParts{main: "dune b"}},
		{"Dune (a: b) c", titleParts{main: "dune c"}},
		{"Dune (a: b", titleParts{main: "dune a", subtitle: "b"}},
		{"Dune [a} b] c", titleParts{main: "dune b c"}},
		{"Dune ) (", titleParts{main: "dune"}},
		{"Ünïcödé Straße", titleParts{main: "ünïcödé straße"}},
		{"Война и мир", titleParts{main: "война и мир"}},
		{"三体", titleParts{main: "三体"}},
		{"Ⅻ Ⓐ ½", titleParts{main: "ⅻ ½"}},
		{"bad \xff\xfe utf8", titleParts{main: "bad utf8"}},
		{"\x00nul\x00", titleParts{main: "nul"}},
	} {
		if got := splitTitle(c.title); got != c.want {
			t.Errorf("splitTitle(%q) = %+v, want %+v", c.title, got, c.want)
		}
		checkSameSplit(t, c.title)
	}
}

// TestSplitTitleEveryRune puts every rune where it matters to each rule:
// in a word, in the edition's word, next to its suffix, after "edition",
// as whitespace, in and around brackets. Every rune of the planes with
// letters and digits (0–3, and 14's tags), a sample of the rest (private
// use, unassigned), the runes split between goroutines.
func TestSplitTitleEveryRune(t *testing.T) {
	var runes []rune
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if (r < 0xD800 || r > 0xDFFF) && (r < 0x40000 || r>>16 == 14 || r%97 == 0) {
			runes = append(runes, r)
		}
	}
	workers := runtime.GOMAXPROCS(0)
	var wg sync.WaitGroup
	errs := make(chan string, workers)
	for w := range workers {
		wg.Go(func() {
			for i := w; i < len(runes); i += workers {
				if msg := checkRune(runes[i]); msg != "" {
					errs <- msg
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
}

func checkRune(r rune) string {
	c := string(r)
	for _, title := range []string{
		c,
		"x" + c + "y edition",
		c + " edition",
		"1" + c + "t edition",
		"1s" + c + " edition",
		"2" + c + " ed.",
		"x edition" + c,
		"x" + c + "edition",
		"a (" + c + ") " + c + ": " + c,
		"The" + c + "x",
	} {
		want := oldSplitTitle(title)
		if got := splitTitle(title); got != want {
			return fmt.Sprintf("splitTitle(%q) = %+v, the expressions give %+v", title, got, want)
		}
	}
	return ""
}

// TestSplitTitleRandom compares splitTitle with the expressions on random
// titles made of the pieces the rules look for.
func TestSplitTitleRandom(t *testing.T) {
	pieces := []string{
		"The ", "the ", "A ", "a ", "An ", "an ", "THE", "Dune", "dune", "Ünï", "мир", "三体", "Straße",
		" ", "  ", "\t", "\n", "\f", "\r", "\v", "\u00a0", "\u2003",
		"edition", "Edition", "EDITION", "editions", "ed.", "Ed.", "ed", "ed,", "edition_", "editioné", "éd.",
		"1", "2", "02", "0", "13", "st", "nd", "rd", "th", "ST", "Th", "ſt", "ſ", "K", "\u0345",
		"second", "Second", "twelfth", "Revised", "Kindle", "x", "'", "’", "-", ",", ".", ":", "::",
		"(", ")", "[", "]", "{", "}", "#1", "(epub)", "[Retail]", "!", "_", "½", "Ⅻ", "Ⓐ",
		"\xff", "\xc3", "\xe2\x82", "\x00", "\ufffd", "é", "e\u0301", "İ", "ı",
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 200000 {
		var b strings.Builder
		for range rng.IntN(12) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		checkSameSplit(t, b.String())
	}
}

func FuzzSplitTitle(f *testing.F) {
	for _, s := range []string{"", "The Hobbit", "Dune (2nd Edition)", "Dune, Second Edition: x", "a (b: c) d", "1ſt ed.", "\xff edition"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, title string) { checkSameSplit(t, title) })
}

func BenchmarkSplitTitle(b *testing.B) {
	titles := []string{
		"The Silent River", "Dune (Dune Chronicles, #1)", "The Map of the Broken Tower: A Novel",
		"Dune, Second Edition", "Война и мир", "Hobbit: or There and Back Again", "Linnet",
		"The Name of the Wind (Kingkiller Chronicle, #1) [Retail]",
	}
	for _, c := range []struct {
		name string
		f    func(string) titleParts
	}{{"regexp", oldSplitTitle}, {"scan", splitTitle}, {"main only", func(s string) titleParts { return titleParts{main: titleMain(s)} }}} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				c.f(titles[i%len(titles)])
				i++
			}
		})
	}
}

// TestDupIndexReuse: the duplicate index of a changed catalog, built from
// the previous one's titles, is the one the expressions would build from
// scratch, through titles edited, books removed, added and slots emptied.
func TestDupIndexReuse(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	titles := []string{"Dune", "The Dune", "Dune (2nd ed.)", "Dune: Messiah", "A Hobbit", "Hobbit", "", "(x)", "Linnet", "linnet!", "Война и мир"}
	reference := func(cat *catalog) map[string][]int32 {
		m := map[string][]int32{}
		for i, b := range cat.books {
			if k := oldSplitTitle(b.Title).main; k != "" && !b.Removed && b.UUID != "" {
				m[k] = append(m[k], int32(i))
			}
		}
		return m
	}
	cat := &catalog{}
	for i := range 200 {
		cat.books = append(cat.books, catalogBook{Book: Book{UUID: fmt.Sprint("u", i), Title: titles[rng.IntN(len(titles))]}})
	}
	var idx *dupIndex
	for step := range 300 {
		next := &catalog{books: slices.Clone(cat.books)}
		for range rng.IntN(5) {
			b := &next.books[rng.IntN(len(next.books))]
			switch rng.IntN(4) {
			case 0:
				b.Removed = !b.Removed
			case 1:
				b.UUID = ""
			default:
				b.Title = titles[rng.IntN(len(titles))] + strings.Repeat(" x", rng.IntN(2))
			}
		}
		for range rng.IntN(3) {
			next.books = append(next.books, catalogBook{Book: Book{UUID: fmt.Sprint("n", step), Title: titles[rng.IntN(len(titles))]}})
		}
		if rng.IntN(20) == 0 { // a full read: other slots
			rng.Shuffle(len(next.books), func(i, j int) { next.books[i], next.books[j] = next.books[j], next.books[i] })
		}
		idx = buildDupIndex(next, idx)
		if want := reference(next); !maps.EqualFunc(idx.byTitle, want, slices.Equal) {
			t.Fatalf("step %d: index %v, want %v", step, idx.byTitle, want)
		}
		cat = next
	}
}
