package bookdiff

import (
	"fmt"
	"math"
	"strings"
)

// Verdict says in one line how two EPUBs differ, naming them la and lb
// ("A", "B"): "Same text; B has Calibre bookmarks; different cover".
func (d *EPUBDiff) Verdict(la, lb string) string {
	var parts []string
	if d.Text != nil {
		parts = append(parts, d.Text.Verdict(la, lb))
	} else if d.TextError != "" {
		parts = append(parts, "text not compared")
	}

	changed := map[Kind]int{}
	var calibreA, calibreB, calibreChanged bool
	textFilesDiffer := false
	for _, e := range d.Entries {
		if e.State == Same {
			continue
		}
		if e.Kind == KindCalibre {
			switch e.State {
			case OnlyA:
				calibreA = true
			case OnlyB:
				calibreB = true
			default:
				calibreChanged = true
			}
			continue
		}
		changed[e.Kind]++
		if e.Kind == KindText {
			textFilesDiffer = true
		}
	}
	switch {
	case calibreA && !calibreB:
		parts = append(parts, la+" has Calibre bookmarks")
	case calibreB && !calibreA:
		parts = append(parts, lb+" has Calibre bookmarks")
	case calibreA || calibreB || calibreChanged:
		parts = append(parts, "Calibre bookmarks differ")
	}
	if changed[KindCover] > 0 || (d.CoverA == "") != (d.CoverB == "") {
		switch {
		case d.CoverA == "":
			parts = append(parts, "only "+lb+" has a cover")
		case d.CoverB == "":
			parts = append(parts, "only "+la+" has a cover")
		default:
			parts = append(parts, "different cover")
		}
	}
	if n := changed[KindImage]; n > 0 {
		parts = append(parts, plural(n, "other image differs", "other images differ"))
	}
	if changed[KindStyle] > 0 {
		parts = append(parts, "different styles")
	}
	if changed[KindFont] > 0 {
		parts = append(parts, "different fonts")
	}
	if d.Text != nil && d.Text.Same && textFilesDiffer {
		parts = append(parts, "different markup")
	}
	if len(d.Metadata) > 0 {
		var names []string
		for i, f := range d.Metadata {
			if i == 3 {
				names = append(names, "…")
				break
			}
			names = append(names, strings.ToLower(f.Name))
		}
		parts = append(parts, "metadata differs ("+strings.Join(names, ", ")+")")
	}
	if changed[KindOther] > 0 {
		parts = append(parts, plural(changed[KindOther], "other file differs", "other files differ"))
	}
	if len(parts) == 1 && d.Text != nil && d.Text.Same {
		// Nothing but the zip itself: compression, order or timestamps.
		if changed[KindPackage] > 0 {
			return "Same text; package files differ (structure or table of contents)"
		}
		return "Same contents, packed differently (only the zip's compression, order or dates differ)"
	}
	if len(parts) == 0 {
		switch {
		case changed[KindText] > 0:
			return "Text documents differ"
		case changed[KindPackage] > 0:
			return "Package files differ"
		}
		return "Same files inside, packed differently"
	}
	s := strings.Join(parts, "; ")
	return strings.ToUpper(s[:1]) + s[1:]
}

// Verdict says in a few words how two texts, named la and lb, differ.
func (t *TextDiff) Verdict(la, lb string) string {
	switch {
	case t.Same:
		return "same text"
	case t.TooDifferent:
		return fmt.Sprintf("text differs a lot (%d%% of words in common)", int(math.Floor(t.Common*100)))
	}
	return fmt.Sprintf("text differs: %s (%d words only in %s, %d only in %s)", plural(t.Changes, "change", "changes"), t.Deleted, la, t.Inserted, lb)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
