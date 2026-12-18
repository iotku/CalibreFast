package opf

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxSeriesName is the longest series name CleanSeries accepts, in runes.
const MaxSeriesName = 255

// FillSeries sets Series and SeriesIndex from the OPF's meta, unless
// they're set already, as Calibre reads them (ebooks/metadata/opf3.py,
// read_series): EPUB 3's first belongs-to-collection (with an id) whose
// collection-type is series or not given, with its group-position; else
// Calibre's calibre:series and calibre:series_index. The meta comes from
// book files, so it's hostile: names are tidied and bounded, and an index
// that isn't a number the editor would take is left out (1, as in Calibre).
func (m *Metadata) FillSeries() {
	if m.Series != "" {
		return
	}
	for _, c := range m.Meta {
		if c.Property != "belongs-to-collection" || c.ID == "" {
			continue
		}
		name := SeriesName(c.Value)
		if name == "" {
			continue
		}
		// A "set" is a collection too; a series is either untyped or typed so.
		kind, pos := "", ""
		for _, r := range m.Meta {
			if r.Refines != "#"+c.ID {
				continue
			}
			switch r.Property {
			case "collection-type":
				kind = strings.TrimSpace(r.Value)
			case "group-position":
				pos = r.Value
			}
		}
		if kind != "" && kind != "series" {
			continue
		}
		m.Series, m.SeriesIndex = name, FileSeriesIndex(pos)
		return
	}
	for _, c := range m.Meta {
		if c.Name != "calibre:series" {
			continue
		}
		if name := SeriesName(c.Content); name != "" {
			m.Series, m.SeriesIndex = name, FileSeriesIndex(m.GetMeta("calibre:series_index"))
			return
		}
	}
}

// SeriesName is a series name from a book's file, tidied as Calibre does
// (runs of whitespace, newlines included, become one space) and cut to
// MaxSeriesName runes.
func SeriesName(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > MaxSeriesName {
		s = strings.TrimSpace(string([]rune(s)[:MaxSeriesName]))
	}
	return s
}

// FileSeriesIndex is FormatSeriesIndex for an index from a book's file:
// "" (that is, 1) unless it's a number CleanSeries takes.
func FileSeriesIndex(s string) string {
	s = FormatSeriesIndex(s)
	if _, _, err := CleanSeries("x", s); err != nil {
		return ""
	}
	return s
}

// SanitizeSeries is CleanSeries for metadata from a file, which never
// fails: the name is tidied and cut (SeriesName), and an index it won't
// take is 1. No name, no series ("", 1: books.series_index is 1 then too,
// as Calibre has it).
func SanitizeSeries(name, index string) (string, float64) {
	name = SeriesName(name)
	if name == "" {
		return "", 1
	}
	_, f, err := CleanSeries(name, index)
	if err != nil {
		f = 1
	}
	return name, f
}

// FormatSeriesIndex: "2.0" -> "2", "2.50" -> "2.5"; "" or not a number -> "".
func FormatSeriesIndex(s string) string {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return ""
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// CleanSeries checks what the editor sent: a name (or none) and its
// number, which defaults to 1 as in Calibre.
func CleanSeries(name, index string) (string, float64, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return "", 1, nil
	}
	if utf8.RuneCountInString(name) > MaxSeriesName {
		return "", 0, errors.New("the series name is too long")
	}
	index = strings.TrimSpace(index)
	if index == "" {
		return name, 1, nil
	}
	f, err := strconv.ParseFloat(index, 64)
	if err != nil || f < 0 || f > 1e6 || math.IsNaN(f) || math.IsInf(f, 0) {
		return "", 0, errors.New("the number in the series must be a number, such as 2 or 2.5")
	}
	return name, f, nil
}

// SyncSeriesMeta writes Series and SeriesIndex into the OPF meta
// (calibre:series, calibre:series_index), replacing what was there, or
// removes them when there's no series. EPUB 3 series meta is removed too,
// so the file says one thing.
//
// What's there is kept as well as it can be (SanitizeSeries): a series
// with an index CleanSeries refuses keeps its name, at 1, rather than
// being dropped. Callers that take an editor's values check them first.
func (m *Metadata) SyncSeriesMeta() {
	name, index := SanitizeSeries(m.Series, m.SeriesIndex)
	collections := map[string]bool{}
	for _, c := range m.Meta {
		if c.Property == "belongs-to-collection" && c.ID != "" {
			collections["#"+c.ID] = true
		}
	}
	kept := m.Meta[:0:0]
	for _, c := range m.Meta {
		if c.Name == "calibre:series" || c.Name == "calibre:series_index" ||
			c.Property == "belongs-to-collection" || collections[c.Refines] {
			continue
		}
		kept = append(kept, c)
	}
	if name != "" {
		kept = append(kept,
			Meta{Name: "calibre:series", Content: name},
			Meta{Name: "calibre:series_index", Content: strconv.FormatFloat(index, 'f', -1, 64)})
	}
	m.Meta = kept
	m.Series, m.SeriesIndex = name, ""
	if name != "" {
		m.SeriesIndex = strconv.FormatFloat(index, 'f', -1, 64)
	}
}
