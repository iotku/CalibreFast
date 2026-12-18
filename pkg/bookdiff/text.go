package bookdiff

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Section is one part of a book's text: an EPUB spine document or a PDF
// page. Its Label names it where a change is shown ("chapter3.xhtml",
// "Page 12").
type Section struct {
	Label string `json:"label"`
	Text  string `json:"text"`
}

// Op is one run of words in a hunk: kept ("="), only in A ("-") or only in
// B ("+").
type Op struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// Hunk is one place the texts differ, with a few words of context on each
// side. LabelA and LabelB name the sections it is in.
type Hunk struct {
	LabelA string `json:"labelA"`
	LabelB string `json:"labelB"`
	Ops    []Op   `json:"ops"`
}

// TextDiff is what changed between two texts, word by word.
type TextDiff struct {
	// Same: the same words in the same order. Whitespace, paragraph and
	// section breaks, Unicode compatibility forms (ligatures), curly or
	// straight quotes, soft hyphens and zero-width characters don't count.
	Same     bool   `json:"same"`
	WordsA   int    `json:"wordsA"`
	WordsB   int    `json:"wordsB"`
	Deleted  int    `json:"deleted"`  // words only in A
	Inserted int    `json:"inserted"` // words only in B
	Changes  int    `json:"changes"`  // places they differ
	Hunks    []Hunk `json:"hunks"`
	// HunksCut: there were more hunks than MaxHunks; the rest aren't listed.
	HunksCut bool `json:"hunksCut,omitempty"`
	// TooDifferent: more than MaxEdits words differ, so the texts weren't
	// compared word by word. Common estimates how alike they are instead:
	// the share of words (counted with repeats) they have in common.
	TooDifferent bool    `json:"tooDifferent,omitempty"`
	Common       float64 `json:"common"`
	// OnlyA and OnlyB, when TooDifferent: the words one text has more of
	// than the other, most first (at most MaxWords each). Stray pieces of
	// words from bad formatting stand out here even when the texts are
	// too far apart to line up. OnlyACut and OnlyBCut: there were more.
	OnlyA    []WordCount `json:"onlyA,omitempty"`
	OnlyB    []WordCount `json:"onlyB,omitempty"`
	OnlyACut bool        `json:"onlyACut,omitempty"`
	OnlyBCut bool        `json:"onlyBCut,omitempty"`
}

// WordCount is a word one text has Count more of than the other, with
// where it first appears: its section and the few words before and after.
type WordCount struct {
	Word   string `json:"word"`
	Count  int    `json:"count"`
	Label  string `json:"label"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// TextOptions bound a comparison.
type TextOptions struct {
	// MaxEdits: past this many differing words, give up on the word by
	// word comparison (TooDifferent). Time grows with words × edits.
	MaxEdits int
	// MaxHunks listed; Context words shown each side of a change.
	MaxHunks int
	Context  int
	// MaxWords listed each side when the texts are TooDifferent.
	MaxWords int
}

// DefaultTextOptions suit the full comparison page.
var DefaultTextOptions = TextOptions{MaxEdits: 3000, MaxHunks: 500, Context: 8, MaxWords: 80}

// QuickTextOptions suit a verdict computed while a page loads.
var QuickTextOptions = TextOptions{MaxEdits: 300, MaxHunks: 0, Context: 0}

type word struct {
	text string // as written
	key  string // what's compared
	sec  int    // index of its section
}

// Text compares two texts word by word.
func Text(a, b []Section, o TextOptions) TextDiff {
	wa, wb := words(a), words(b)
	d := TextDiff{WordsA: len(wa), WordsB: len(wb), Common: commonShare(wa, wb)}

	// The same start and end, which is most of two copies of one book,
	// are left out before the comparison proper.
	pre := 0
	for pre < len(wa) && pre < len(wb) && wa[pre].key == wb[pre].key {
		pre++
	}
	suf := 0
	for suf < len(wa)-pre && suf < len(wb)-pre && wa[len(wa)-1-suf].key == wb[len(wb)-1-suf].key {
		suf++
	}
	ma, mb := wa[pre:len(wa)-suf], wb[pre:len(wb)-suf]
	if len(ma) == 0 && len(mb) == 0 {
		d.Same = true
		d.Common = 1
		return d
	}
	edits, ok := myers(ma, mb, o.MaxEdits)
	if !ok {
		d.TooDifferent = true
		d.OnlyA, d.OnlyACut = extraWords(wa, wb, a, o)
		d.OnlyB, d.OnlyBCut = extraWords(wb, wa, b, o)
		return d
	}
	// edits over the middle, then shifted back to the whole texts.
	script := make([]byte, 0, len(wa)+len(wb))
	for range pre {
		script = append(script, '=')
	}
	script = append(script, edits...)
	for range suf {
		script = append(script, '=')
	}
	d.hunks(wa, wb, script, a, b, o)
	return d
}

// hunks walks the edit script ('=', '-', '+'), counting changes and
// grouping them with their context.
func (d *TextDiff) hunks(wa, wb []word, script []byte, a, b []Section, o TextOptions) {
	type pos struct{ s, i, j int } // index into script, wa, wb
	// Changes: runs of '-'/'+' separated by fewer than 2×Context kept words
	// are one hunk.
	var starts []pos
	i, j := 0, 0
	inChange := false
	for s, c := range script {
		switch c {
		case '=':
			inChange = false
			i++
			j++
		case '-':
			if !inChange {
				d.Changes++
				starts = append(starts, pos{s, i, j})
			}
			inChange = true
			d.Deleted++
			i++
		case '+':
			if !inChange {
				d.Changes++
				starts = append(starts, pos{s, i, j})
			}
			inChange = true
			d.Inserted++
			j++
		}
	}
	if o.MaxHunks <= 0 || len(starts) == 0 {
		d.HunksCut = o.MaxHunks <= 0 && len(starts) > 0
		return
	}
	ctx := max(o.Context, 0)
	s := 0
	i, j = 0, 0
	for s < len(script) {
		if script[s] == '=' {
			s, i, j = s+1, i+1, j+1
			continue
		}
		if len(d.Hunks) == o.MaxHunks {
			d.HunksCut = true
			return
		}
		// Back up over up to ctx kept words.
		back := 0
		for back < ctx && s-back-1 >= 0 && script[s-back-1] == '=' {
			back++
		}
		h := Hunk{LabelA: label(a, wa, i), LabelB: label(b, wb, j)}
		add := func(kind string, w string) {
			if n := len(h.Ops); n > 0 && h.Ops[n-1].Kind == kind {
				h.Ops[n-1].Text += " " + w
				return
			}
			h.Ops = append(h.Ops, Op{Kind: kind, Text: w})
		}
		for k := back; k > 0; k-- {
			add("=", wb[j-k].text)
		}
		// Changes and the kept words between them, until a run of more
		// than 2×ctx kept words (or the end).
		for s < len(script) {
			if script[s] == '=' {
				run := 0
				for s+run < len(script) && script[s+run] == '=' {
					run++
				}
				if run > 2*ctx || s+run == len(script) {
					for k := 0; k < min(ctx, run); k++ {
						add("=", wb[j+k].text)
					}
					s, i, j = s+run, i+run, j+run
					break
				}
				for k := 0; k < run; k++ {
					add("=", wb[j+k].text)
				}
				s, i, j = s+run, i+run, j+run
				continue
			}
			if script[s] == '-' {
				add("-", wa[i].text)
				i++
			} else {
				add("+", wb[j].text)
				j++
			}
			s++
		}
		d.Hunks = append(d.Hunks, h)
	}
}

// label names the section word i is in (the last section for the end).
func label(secs []Section, ws []word, i int) string {
	switch {
	case len(ws) == 0:
		return ""
	case i >= len(ws):
		return secs[ws[len(ws)-1].sec].Label
	}
	return secs[ws[i].sec].Label
}

func words(secs []Section) []word {
	var out []word
	for si, s := range secs {
		for _, w := range strings.Fields(s.Text) {
			if k := wordKey(w); k != "" {
				out = append(out, word{text: w, key: k, sec: si})
			}
		}
	}
	return out
}

// wordKey is the word as compared: NFKC (ligatures spelled out), quotes
// and apostrophes made straight, soft hyphens and zero-width characters
// dropped.
func wordKey(w string) string {
	w = norm.NFKC.String(w)
	return strings.Map(func(r rune) rune {
		switch r {
		case '\u2018', '\u2019', '\u201a', '\u201b', '\u2032':
			return '\''
		case '\u201c', '\u201d', '\u201e', '\u201f', '\u2033':
			return '"'
		case '\u00ad', '\u200b', '\u200c', '\u200d', '\u2060', '\ufeff':
			return -1
		}
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, w)
}

// commonShare: the words, counted with repeats, the texts have in common,
// as a share of the longer one.
func commonShare(a, b []word) float64 {
	n := max(len(a), len(b))
	if n == 0 {
		return 1
	}
	counts := make(map[string]int, len(a))
	for _, w := range a {
		counts[w.key]++
	}
	common := 0
	for _, w := range b {
		if counts[w.key] > 0 {
			counts[w.key]--
			common++
		}
	}
	return float64(common) / float64(n)
}

// extraWords: the words a has more of than b, most first, at most
// o.MaxWords of them, and whether there were more.
func extraWords(a, b []word, secs []Section, o TextOptions) ([]WordCount, bool) {
	if o.MaxWords <= 0 {
		return nil, false
	}
	counts := make(map[string]int, len(a))
	first := make(map[string]int, len(a))
	for i, w := range a {
		if _, ok := first[w.key]; !ok {
			first[w.key] = i
		}
		counts[w.key]++
	}
	for _, w := range b {
		if _, ok := counts[w.key]; ok {
			counts[w.key]--
		}
	}
	var keys []string
	for k, n := range counts {
		if n > 0 {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(x, y string) int {
		if c := cmp.Compare(counts[y], counts[x]); c != 0 {
			return c
		}
		return cmp.Compare(first[x], first[y])
	})
	cut := len(keys) > o.MaxWords
	if cut {
		keys = keys[:o.MaxWords]
	}
	ctx := o.Context
	if ctx <= 0 {
		ctx = 4
	}
	out := make([]WordCount, len(keys))
	for n, k := range keys {
		i := first[k]
		out[n] = WordCount{
			Word:   a[i].text,
			Count:  counts[k],
			Label:  secs[a[i].sec].Label,
			Before: joinText(a[max(i-ctx, 0):i]),
			After:  joinText(a[i+1 : min(i+1+ctx, len(a))]),
		}
	}
	return out, cut
}

func joinText(ws []word) string {
	s := make([]string, len(ws))
	for i, w := range ws {
		s[i] = w.text
	}
	return strings.Join(s, " ")
}

// myers is the shortest edit script from a to b ('=' kept, '-' deleted
// from a, '+' inserted from b), or false if it needs more than maxD edits.
// E. Myers, "An O(ND) Difference Algorithm and Its Variations" (1986).
func myers(a, b []word, maxD int) ([]byte, bool) {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		if n+m > maxD {
			return nil, false
		}
		out := make([]byte, 0, n+m)
		for range n {
			out = append(out, '-')
		}
		for range m {
			out = append(out, '+')
		}
		return out, true
	}
	limit := min(maxD, n+m)
	off := limit + 1
	v := make([]int32, 2*limit+3)
	// trace[d] is v[k] for k in -d..d after step d.
	var trace [][]int32
	for d := 0; d <= limit; d++ {
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				x = int(v[off+k+1])
			} else {
				x = int(v[off+k-1]) + 1
			}
			y := x - k
			for x < n && y < m && a[x].key == b[y].key {
				x++
				y++
			}
			v[off+k] = int32(x)
			if x >= n && y >= m {
				trace = append(trace, append([]int32(nil), v[off-d:off+d+1]...))
				return backtrack(trace, n, m), true
			}
		}
		trace = append(trace, append([]int32(nil), v[off-d:off+d+1]...))
	}
	return nil, false
}

func backtrack(trace [][]int32, n, m int) []byte {
	var rev []byte
	x, y := n, m
	at := func(d, k int) int { return int(trace[d][k+d]) }
	for d := len(trace) - 1; d > 0; d-- {
		k := x - y
		var pk int
		if k == -d || (k != d && at(d-1, k-1) < at(d-1, k+1)) {
			pk = k + 1
		} else {
			pk = k - 1
		}
		px := at(d-1, pk)
		py := px - pk
		for x > px && y > py {
			rev = append(rev, '=')
			x--
			y--
		}
		if x == px {
			rev = append(rev, '+')
		} else {
			rev = append(rev, '-')
		}
		x, y = px, py
	}
	for x > 0 && y > 0 {
		rev = append(rev, '=')
		x--
		y--
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}
