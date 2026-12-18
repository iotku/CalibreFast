package opf

import (
	"strconv"
	"strings"
	"testing"
)

// FillSeries reads hostile meta as Calibre's OPF 3 reader does.
func TestFillSeriesLikeCalibre(t *testing.T) {
	for _, c := range []struct {
		name        string
		meta        []Meta
		series, idx string
	}{
		{"EPUB 3 before Calibre's", []Meta{
			{Name: "calibre:series", Content: "Calibre"}, {Name: "calibre:series_index", Content: "5"},
			{Property: "belongs-to-collection", ID: "c", Value: "EPUB"},
			{Property: "group-position", Refines: "#c", Value: "2"},
		}, "EPUB", "2"},
		{"a collection without an id isn't a series", []Meta{
			{Property: "belongs-to-collection", Value: "No Id"},
			{Name: "calibre:series", Content: "Calibre"},
		}, "Calibre", ""},
		{"first non-empty calibre:series", []Meta{
			{Name: "calibre:series", Content: " \t "}, {Name: "calibre:series", Content: "Second"},
		}, "Second", ""},
		{"index out of range", []Meta{
			{Name: "calibre:series", Content: "S"}, {Name: "calibre:series_index", Content: "-0.5"},
		}, "S", ""},
		{"index Inf", []Meta{
			{Name: "calibre:series", Content: "S"}, {Name: "calibre:series_index", Content: "Inf"},
		}, "S", ""},
		{"index 0", []Meta{
			{Name: "calibre:series", Content: "S"}, {Name: "calibre:series_index", Content: "0"},
		}, "S", "0"},
		{"index 2.50", []Meta{
			{Name: "calibre:series", Content: "S"}, {Name: "calibre:series_index", Content: " 2.50 "},
		}, "S", "2.5"},
	} {
		m := Metadata{Meta: c.meta}
		m.FillSeries()
		if m.Series != c.series || m.SeriesIndex != c.idx {
			t.Errorf("%s: %q #%q, want %q #%q", c.name, m.Series, m.SeriesIndex, c.series, c.idx)
		}
	}
}

func TestSanitizeSeries(t *testing.T) {
	for _, c := range []struct {
		name, index, wantName string
		want                  float64
	}{
		{"", "3", "", 1},
		{"  ", "3", "", 1},
		{"Dune", "", "Dune", 1},
		{"Dune", "garbage", "Dune", 1},
		{"Dune", "-2", "Dune", 1},
		{"Dune", "2000000", "Dune", 1},
		{"Dune", "3.25", "Dune", 3.25},
		{"a\n\tb", "1", "a b", 1},
		{strings.Repeat("日", 300), "1", strings.Repeat("日", MaxSeriesName), 1},
	} {
		name, f := SanitizeSeries(c.name, c.index)
		if name != c.wantName || f != c.want {
			t.Errorf("SanitizeSeries(%q, %q) = %q, %v", c.name, c.index, name, f)
		}
	}
	// What it gives, CleanSeries takes.
	name, f := SanitizeSeries(strings.Repeat("x ", 400), "1e300")
	if _, _, err := CleanSeries(name, strconv.FormatFloat(f, 'f', -1, 64)); err != nil {
		t.Error(err)
	}
}
