//go:build sqlite_fts5 || fts5

package main

import (
	"context"
	"database/sql"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// Custom columns, by datatype, on master's custom-column library
// (customLibrary: Moby Dick and Emma have values, Typee none).
func TestCalibreQueryCustomColumns(t *testing.T) {
	_, _, c := customLibrary(t)
	for q, want := range map[string][]string{
		`#genre:sea`:                    {"Moby Dick"},
		`#GENRE:"=classic"`:             {"Emma", "Moby Dick"},
		`#genre:"=Clas"`:                nil,
		`#genre:~^rom`:                  {"Emma"},
		`#genre:true`:                   {"Emma", "Moby Dick"},
		`#genre:false`:                  {"Typee"},
		`#read:yes`:                     {"Moby Dick"},
		`#read:false`:                   {"Emma"},
		`#read:empty`:                   {"Typee"},
		`not #read:yes`:                 {"Emma", "Typee"},
		`#pages:>300`:                   {"Moby Dick"},
		`#pages:>=300`:                  {"Emma", "Moby Dick"},
		`#pages:<1000`:                  {"Emma", "Moby Dick"}, // no value isn't 0
		`#pages:false`:                  {"Typee"},
		`#readon:2024`:                  {"Moby Dick"},
		`#readon:<2024-01`:              {"Emma"},
		`#readon:false`:                 {"Typee"},
		`#subseries:whales`:             {"Moby Dick"},
		`#stars:4`:                      {"Moby Dick"},
		`#stars:<1`:                     {"Emma", "Typee"}, // unrated counts as 0 stars, as rating: does
		`#status:"=Wanted"`:             {"Emma"},
		`#genre:classic and #read:true`: {"Moby Dick"},
	} {
		cq, err := compileCalibreQuery(q, cqResolver{})
		if err != nil {
			t.Errorf("%s: %v", q, err)
			continue
		}
		var got []string
		for _, s := range evalCalibreQuery(c, cq) {
			got = append(got, c.books[s].Title)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", q, got, want)
		}
	}
	for q, want := range map[string]string{
		`#nosuch:x`:    "no custom column #nosuch",
		`#note:whale`:  "long-text column",
		`#comp:x`:      "can't search (composite)",
		`#pages:lots`:  "takes a number",
		`#readon:soon`: "takes a date",
		`#read:maybe`:  "yes, no or empty",
	} {
		_, err := compileCalibreQuery(q, cqResolver{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", q, err, want)
		}
	}
}

// The rail's custom-column facets, as a Calibre search, find what the rail shows.
func TestBrowseToCalibreQueryCustom(t *testing.T) {
	_, _, c := customLibrary(t)
	for _, q := range []string{"%23genre=Classic", "%23genre=Sea&%23genre=Romance", "%23read=Yes", "%23read=No", "%23status=Wanted", "q=%23pages:>300"} {
		params, _ := url.ParseQuery(q)
		bq, err := parseBrowse(context.Background(), c, browseParams(params), nil)
		if err != nil {
			t.Fatal(err)
		}
		slots, _ := bq.order(context.Background(), sortByTitle)
		var want, got []string
		for _, s := range slots {
			want = append(want, c.books[s].Title)
		}
		cq, _ := browseToCalibreQuery(c, params, sql.NullInt64{})
		comp, err := compileCalibreQuery(cq, cqResolver{})
		if err != nil {
			t.Fatalf("%s → %s: %v", q, cq, err)
		}
		for _, s := range evalCalibreQuery(c, comp) {
			got = append(got, c.books[s].Title)
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) || len(want) == 0 {
			t.Errorf("%s → %s: %v, want %v", q, cq, got, want)
		}
	}
}
