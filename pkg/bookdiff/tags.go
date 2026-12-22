package bookdiff

import (
	"fmt"
	"math"
	"strings"
)

// Tag is a few words on how one file differs from another, to show next
// to it: "Calibre bookmarks", "Different cover", "120 fewer words than A".
type Tag struct {
	Text string `json:"text"`
	// Kind, for its look: TagSame (nothing to choose between them on this
	// count), TagHas (something this file has that the other doesn't),
	// TagUnwanted (something it has that it's better without) or TagDiffers.
	Kind string `json:"kind"`
	// Title: a longer explanation, for a tooltip ("" for none).
	Title string `json:"title,omitempty"`
}

const (
	TagSame    = "same"
	TagHas     = "has"
	TagDiffers = "differs"
	// TagUnwanted: something this file has that's better left out, as
	// Calibre's viewer's bookmarks are: no reader but Calibre's uses them.
	TagUnwanted = "unwanted"
)

// Tags are the tags for each of two EPUBs, named la and lb, compared.
// forB describes B against A: everything that differs. forA only what A
// has or holds more of (Calibre's bookmarks, a cover) and its word count, so that
// A, compared with several others, isn't given the same "Different cover"
// once for each.
func (d *EPUBDiff) Tags(la, lb string) (forA, forB []Tag) {
	add := func(to *[]Tag, kind, text, title string) {
		*to = append(*to, Tag{Text: text, Kind: kind, Title: title})
	}

	if t := d.Text; t != nil && t.Same {
		add(&forB, TagSame, "Same text as "+la, "The same words in the same order (spacing, line and chapter breaks, ligatures and quotes aside)")
	} else if t != nil {
		title := fmt.Sprintf("%s: %d words only in %s, %d only in %s", plural(t.Changes, "place differs", "places differ"), t.Deleted, la, t.Inserted, lb)
		if t.TooDifferent {
			title = fmt.Sprintf("Too different to compare word by word: about %d%% of the words are shared", int(math.Floor(t.Common*100)))
			add(&forB, TagDiffers, "Mostly different text", title)
		}
		switch n := t.WordsB - t.WordsA; {
		case n > 0:
			add(&forB, TagHas, wordCount(n, "more")+" than "+la, title)
			add(&forA, TagDiffers, wordCount(n, "fewer")+" than "+lb, title)
		case n < 0:
			add(&forB, TagDiffers, wordCount(-n, "fewer")+" than "+la, title)
			add(&forA, TagHas, wordCount(-n, "more")+" than "+lb, title)
		case !t.TooDifferent:
			add(&forB, TagDiffers, "Text differs from "+la, title)
		}
	} else if d.TextError != "" {
		add(&forB, TagDiffers, "Text not compared", d.TextError)
	}

	changed := map[Kind]int{}
	textFilesDiffer := false
	for _, e := range d.Entries {
		if e.State == Same {
			continue
		}
		if e.Kind == KindCalibre {
			switch e.State {
			case OnlyA:
				add(&forA, TagUnwanted, "Calibre bookmarks", calibreTitle(e.Name, lb))
			case OnlyB:
				add(&forB, TagUnwanted, "Calibre bookmarks", calibreTitle(e.Name, la))
			default:
				add(&forB, TagUnwanted, "Other Calibre bookmarks", "Both have Calibre's viewer's bookmarks saved in them, not the same ones")
			}
			continue
		}
		changed[e.Kind]++
		if e.Kind == KindText {
			textFilesDiffer = true
		}
	}

	switch {
	case d.CoverA != "" && d.CoverB == "":
		add(&forA, TagHas, "Cover", lb+" declares no cover image")
		add(&forB, TagDiffers, "No cover", la+" declares a cover image; this one doesn't")
	case d.CoverA == "" && d.CoverB != "":
		add(&forB, TagHas, "Cover", la+" declares no cover image")
	case changed[KindCover] > 0 || d.CoverA != d.CoverB && d.CoverA != "":
		add(&forB, TagDiffers, "Different cover", "")
	}
	if n := changed[KindImage]; n > 0 {
		add(&forB, TagDiffers, plural(n, "image differs", "images differ"), "")
	}
	if changed[KindStyle] > 0 {
		add(&forB, TagDiffers, "Different styles", "Its stylesheets (CSS) differ: the same book, formatted differently")
	}
	if changed[KindFont] > 0 {
		add(&forB, TagDiffers, "Different fonts", "")
	}
	if d.Text != nil && d.Text.Same && textFilesDiffer {
		add(&forB, TagDiffers, "Different markup", "The same text, in different HTML")
	}
	switch n := len(d.Metadata); {
	case n == 1 || n == 2:
		for _, f := range d.Metadata {
			add(&forB, TagDiffers, "Different "+strings.ToLower(f.Name), la+": "+short(f.A)+"\n"+lb+": "+short(f.B))
		}
	case n > 2:
		var names []string
		for _, f := range d.Metadata {
			names = append(names, f.Name)
		}
		add(&forB, TagDiffers, "Different metadata", strings.Join(names, ", "))
	}
	if changed[KindPackage] > 0 && len(d.Metadata) == 0 && !(d.Text != nil && d.Text.Same && textFilesDiffer) {
		add(&forB, TagDiffers, "Different package files", "The package document, table of contents or container differ")
	}
	if n := changed[KindOther]; n > 0 {
		add(&forB, TagDiffers, plural(n, "other file differs", "other files differ"), "")
	}
	if len(forB) == 1 && forB[0].Kind == TagSame && len(forA) == 0 {
		add(&forB, TagSame, "Repacked", "Every file inside is the same; only the zip around them differs (compression, order or dates)")
	}
	return forA, forB
}

func calibreTitle(name, other string) string {
	return "Calibre's viewer saved its bookmarks into this file (" + name + "); " + other + " has none. Only Calibre reads them, so a copy without them is better, and is chosen when that's the only difference"
}

// BookmarksOnly says which of the two EPUBs has Calibre's viewer's
// bookmarks in it, when that's the only difference between their files:
// every other file inside is the same. Both false otherwise.
func (d *EPUBDiff) BookmarksOnly() (inA, inB bool) {
	for _, e := range d.Entries {
		switch {
		case e.State == Same:
		case e.Kind != KindCalibre:
			return false, false
		case e.State == OnlyA:
			inA = true
		case e.State == OnlyB:
			inB = true
		default:
			inA, inB = true, true
		}
	}
	if inA && inB {
		return false, false
	}
	return inA, inB
}

// wordCount: "1 more word", "1,204 fewer words".
func wordCount(n int, comparative string) string {
	if n == 1 {
		return "1 " + comparative + " word"
	}
	return thousands(n) + " " + comparative + " words"
}

func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// short: a metadata value cut for a tooltip.
func short(s string) string {
	if s == "" {
		return "(none)"
	}
	if r := []rune(s); len(r) > 120 {
		return string(r[:120]) + "…"
	}
	return s
}
