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
	"strings"
	"unicode"
	"unicode/utf8"
)

// titleParts is a title as duplicate checks compare it.
type titleParts struct {
	main     string // lower case, letters and digits in single-spaced words
	subtitle string // the same, after the first ":"; "" for none
	edition  string // "2" for "2nd edition" or "Second Edition", else the word before "edition"; "" for none
}

// The rules were first written as regular expressions; splitTitle scans by
// hand instead, as the duplicate index runs it on every title of the
// library after each change (≈12× faster). They match exactly what these
// would (title_match_test.go keeps them and checks):
//
//	edition: (?i)(\d+(?:st|nd|rd|th)|[\p{L}']+)\s+(?:edition\b|ed\.)
//	         ("2nd edition", "Second Edition", "Revised ed.", "Kindle edition"…)
//	bracket: [(\[{][^)\]}]*[)\]}]   ("(epub)", "[Retail]", "(Dune Chronicles, #1)")
//	ordinal: ^(\d+)(?:st|nd|rd|th)$ (on the edition's word, lower-cased)

var ordinals = map[string]string{
	"first": "1", "second": "2", "third": "3", "fourth": "4", "fifth": "5", "sixth": "6",
	"seventh": "7", "eighth": "8", "ninth": "9", "tenth": "10", "eleventh": "11", "twelfth": "12",
}

// splitTitle takes a title apart for duplicate checks.
func splitTitle(title string) titleParts {
	return splitTitleParts(title, true)
}

// titleMain is splitTitle(title).main, without the subtitle's work.
func titleMain(title string) string {
	return splitTitleParts(title, false).main
}

func splitTitleParts(title string, withSubtitle bool) titleParts {
	var p titleParts
	if start, end, word, ordinal, ok := findEdition(title); ok {
		word = strings.ToLower(word)
		if ordinal {
			word = strings.TrimLeft(word[:len(word)-2], "0")
		} else if n, ok := ordinals[word]; ok {
			word = n
		}
		p.edition = word
		title = title[:start] + " " + title[end:]
	}
	// The words go to main, then (after the first ":") to sub: cur.
	var mainBuf, subBuf [128]byte
	var main []byte
	cur := mainBuf[:0]
	inSub, space := false, false
	lastClose := strings.LastIndexAny(title, ")]}")
	for i := 0; i < len(title); {
		c := title[i]
		switch {
		case (c == '(' || c == '[' || c == '{') && i < lastClose:
			// A bracketed note, to its first closing bracket: a space.
			i += 1 + strings.IndexAny(title[i+1:], ")]}") + 1
			space = true
			continue
		case c == ':' && !inSub:
			if !withSubtitle {
				return finishMain(p, cur)
			}
			main, cur = cur, subBuf[:0]
			inSub, space = true, false
			i++
			continue
		}
		var r rune
		if c < utf8.RuneSelf {
			r = rune(c)
			i++
			if 'A' <= r && r <= 'Z' {
				r += 'a' - 'A'
			} else if !('a' <= r && r <= 'z' || '0' <= r && r <= '9') {
				space = true
				continue
			}
		} else {
			var n int
			r, n = utf8.DecodeRuneInString(title[i:])
			i += n
			if r == utf8.RuneError && n == 1 {
				space = true // strings.ToLower makes it U+FFFD: not a letter
				continue
			}
			if r = unicode.ToLower(r); !unicode.IsLetter(r) && !unicode.IsNumber(r) {
				space = true
				continue
			}
		}
		if space && len(cur) > 0 {
			cur = append(cur, ' ')
		}
		space = false
		if r < utf8.RuneSelf {
			cur = append(cur, byte(r))
		} else {
			cur = utf8.AppendRune(cur, r)
		}
	}
	if !inSub {
		return finishMain(p, cur)
	}
	p = finishMain(p, main)
	if len(cur) > 0 {
		p.subtitle = string(cur)
	}
	return p
}

// finishMain sets p.main to the main title's words, without a leading
// "the", "a" or "an" (unless that's all there is).
func finishMain(p titleParts, main []byte) titleParts {
	for _, article := range [...]string{"the ", "a ", "an "} {
		if len(main) > len(article) && string(main[:len(article)]) == article {
			main = main[len(article):]
			break
		}
	}
	if len(main) > 0 {
		p.main = string(main)
	}
	return p
}

// findEdition finds the leftmost match of the edition expression (above)
// in s: its bounds and its word (ordinal: digits and a 2-letter suffix).
//
// Each match ends in whitespace and "edition" or "ed." at some r, so the
// candidates are taken in order of r. The word is what runs back from the
// whitespace before r; a match at a later r starts after r, so the first r
// with a match has the leftmost one.
func findEdition(s string) (start, end int, word string, ordinal, ok bool) {
	for r := 1; r+1 < len(s); r++ {
		if s[r]|0x20 != 'e' || s[r+1]|0x20 != 'd' || !isRegexpSpace(s[r-1]) {
			continue
		}
		switch {
		case len(s) >= r+7 && strings.EqualFold(s[r:r+7], "edition") && !(r+7 < len(s) && isASCIIWord(s[r+7])):
			end = r + 7
		case r+2 < len(s) && s[r+2] == '.':
			end = r + 3
		default:
			continue
		}
		q := r - 1
		for q > 0 && isRegexpSpace(s[q-1]) {
			q--
		}
		if start, ordinal, ok = editionWordStart(s[:q]); ok {
			return start, end, s[start:q], ordinal, true
		}
	}
	return 0, 0, "", false, false
}

// editionWordStart is where the edition's word ending s starts: the
// leftmost of a run of digits and a (?i)st|nd|rd|th suffix (ordinal), and
// a run of letters and apostrophes.
func editionWordStart(s string) (start int, ordinal, ok bool) {
	// The suffix's two runes are letters, so they end the letter run too,
	// which a digit before them stops: the ordinal word starts earlier.
	t, n2 := utf8.DecodeLastRuneInString(s)
	c, n1 := utf8.DecodeLastRuneInString(s[:len(s)-n2])
	if d := len(s) - n2 - n1; n1 > 0 && d > 0 && isDigit(s[d-1]) && ordinalSuffix(c, t) {
		for d > 0 && isDigit(s[d-1]) {
			d--
		}
		// Lower-cased, a suffix with a long s ("ſt") stays as it is, so
		// only one in ASCII letters is an ordinal number.
		return d, n1 == 1, true
	}
	start = len(s)
	for start > 0 {
		r, n := utf8.DecodeLastRuneInString(s[:start])
		if !editionLetter(r) {
			break
		}
		start -= n
	}
	return start, false, start < len(s)
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// ordinalSuffix is whether c t is st, nd, rd or th in any case (the
// expression's (?i): 's' also matches 'ſ', U+017F).
func ordinalSuffix(c, t rune) bool {
	lower := func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		if r == 'ſ' {
			return 's'
		}
		return r
	}
	switch lower(c) {
	case 's':
		return lower(t) == 't'
	case 'n', 'r':
		return lower(t) == 'd'
	case 't':
		return lower(t) == 'h'
	}
	return false
}

// editionLetter is (?i)[\p{L}']: a letter, an apostrophe, or a rune that
// case-folds to a letter (U+0345, which folds to ι).
func editionLetter(r rune) bool {
	if r < utf8.RuneSelf {
		return 'a' <= r|0x20 && r|0x20 <= 'z' || r == '\''
	}
	if unicode.IsLetter(r) {
		return true
	}
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if unicode.IsLetter(f) {
			return true
		}
	}
	return false
}

// isRegexpSpace is the expression's \s: [\t\n\f\r ].
func isRegexpSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

// isASCIIWord is a word character for the expression's \b: [0-9A-Za-z_].
func isASCIIWord(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c|0x20 && c|0x20 <= 'z' || c == '_'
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
