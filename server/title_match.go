package main

// How duplicate checks (duplicates.go) compare titles. Two titles are the
// same book's when their main titles (before a ":", without a bracketed
// note like "(Dune Chronicles, #1)" or a leading "The", "A" or "An") are
// the same, and neither their subtitles nor their editions tell them apart:
// both have one and they differ. One with a subtitle or an edition and one
// without may still be the same book.
//
//	"Linnet"               ~ "Linnet: A Romance"
//	"Dune"                 ~ "Dune (2nd Edition)"
//	"Dune, Second Edition" ~ "Dune (2nd ed.)"
//	"Dune (2nd Edition)"   ≁ "Dune (3rd Edition)"
//	"Dune: Part One"       ≁ "Dune: Part Two"
//
// The bulk editor's duplicates view groups books by the same rule
// (dupTitle in web/library-edit.ts).

import (
	"regexp"
	"strings"
	"unicode"
)

// titleParts is a title as duplicate checks compare it.
type titleParts struct {
	main     string // lower case, letters and digits in single-spaced words
	subtitle string // the same, after the first ":"; "" for none
	edition  string // "2" for "2nd edition" or "Second Edition", else the word before "edition"; "" for none
}

var (
	// "2nd edition", "Second Edition", "Revised ed.", "Kindle edition"…
	editionRe = regexp.MustCompile(`(?i)(\d+(?:st|nd|rd|th)|[\p{L}']+)\s+(?:edition\b|ed\.)`)
	// A bracketed note: "(epub)", "[Retail]", "(Dune Chronicles, #1)".
	bracketRe = regexp.MustCompile(`[(\[{][^)\]}]*[)\]}]`)
	ordinalRe = regexp.MustCompile(`^(\d+)(?:st|nd|rd|th)$`)
	ordinals  = map[string]string{
		"first": "1", "second": "2", "third": "3", "fourth": "4", "fifth": "5", "sixth": "6",
		"seventh": "7", "eighth": "8", "ninth": "9", "tenth": "10", "eleventh": "11", "twelfth": "12",
	}
)

// splitTitle takes a title apart for duplicate checks.
func splitTitle(title string) titleParts {
	var p titleParts
	if m := editionRe.FindStringSubmatchIndex(title); m != nil {
		word := strings.ToLower(title[m[2]:m[3]])
		if n := ordinalRe.FindStringSubmatch(word); n != nil {
			word = strings.TrimLeft(n[1], "0")
		} else if n, ok := ordinals[word]; ok {
			word = n
		}
		p.edition = word
		title = title[:m[0]] + " " + title[m[1]:]
	}
	title = bracketRe.ReplaceAllString(title, " ")
	main, sub, _ := strings.Cut(title, ":")
	p.main = titleWords(main)
	for _, article := range []string{"the ", "a ", "an "} {
		if rest, ok := strings.CutPrefix(p.main, article); ok && rest != "" {
			p.main = rest
			break
		}
	}
	p.subtitle = titleWords(sub)
	return p
}

// titleWords is s in lower case, its letters and digits in words joined by
// single spaces.
func titleWords(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}), " ")
}

// sameBook is whether two titles may be the same book's (see the top of
// the file).
func (a titleParts) sameBook(b titleParts) bool {
	compatible := func(x, y string) bool { return x == "" || y == "" || x == y }
	return a.main != "" && a.main == b.main && compatible(a.subtitle, b.subtitle) && compatible(a.edition, b.edition)
}

// likeTitlePattern is a LIKE pattern every title with this main title
// matches (and others: they're checked with sameBook): its words in
// order, anything around and between them. "" for none.
func likeTitlePattern(p titleParts) string {
	if p.main == "" {
		return ""
	}
	// main is letters, digits and spaces only: nothing to escape.
	return "%" + strings.ReplaceAll(p.main, " ", "%") + "%"
}
