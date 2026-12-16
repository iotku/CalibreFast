package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// fixedList: a uuidList of these books, in this order, with a sort select.
func fixedList(uuids []string) uuidList {
	return uuidList{
		Title: "Fixed", BaseURL: "/me/fixed",
		Sort:  newGridSort("fixed", sortByTitle, []string{sortByTitle, sortByAdded}),
		Count: func() (int, error) { return len(uuids), nil },
		Page: func(limit, offset int) ([]string, error) {
			if offset >= len(uuids) {
				return []string{}, nil
			}
			return slices.Clone(uuids[offset:min(offset+limit, len(uuids))]), nil
		},
	}
}

func listRowsOf(t *testing.T, body []byte) []listBook {
	t.Helper()
	var rows []listBook
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Fatalf("rows: %v: %s", err, body)
	}
	return rows
}

// A list's API gives its rows (?fields=list) in its own order, with the
// catalog's columns, and the other way round with &rev=1.
func TestUUIDListRows(t *testing.T) {
	ids := sortFixture(t)
	order := []string{ids["mango"], ids["zebra"], ids["apple"]}
	l := fixedList(order)

	rec := httptest.NewRecorder()
	serveUUIDList(rec, httptest.NewRequest("GET", "/me/fixed?api=1&sort=title&fields=list&page=1", nil), l)
	rows := listRowsOf(t, rec.Body.Bytes())
	var got []string
	for _, r := range rows {
		got = append(got, r.UUID)
	}
	if !slices.Equal(got, order) {
		t.Fatalf("rows: %v, want the list's own order %v", names(ids, got), names(ids, order))
	}
	if rows[0].Series != "Alpha Cycle" || rows[0].Formats == nil || rows[0].Added == "" {
		t.Errorf("mango's row lacks its columns: %+v", rows[0])
	}

	rec = httptest.NewRecorder()
	serveUUIDList(rec, httptest.NewRequest("GET", "/me/fixed?api=1&sort=title&rev=1&fields=list&page=1", nil), l)
	got = got[:0]
	for _, r := range listRowsOf(t, rec.Body.Bytes()) {
		got = append(got, r.UUID)
	}
	want := slices.Clone(order)
	slices.Reverse(want)
	if !slices.Equal(got, want) {
		t.Errorf("rev=1: %v, want %v", names(ids, got), names(ids, want))
	}

	// The grid's entries are unchanged.
	rec = httptest.NewRecorder()
	serveUUIDList(rec, httptest.NewRequest("GET", "/me/fixed?api=1&sort=title&page=1", nil), l)
	if strings.Contains(rec.Body.String(), `"formats"`) {
		t.Errorf("grid entries carry list columns: %.200s", rec.Body.String())
	}
}

// Reversed pages: counted from the end, last first, the last page short.
func TestPageOfListReversed(t *testing.T) {
	uuids := []string{"a", "b", "c", "d", "e"}
	l := fixedList(uuids)
	for _, tc := range []struct {
		limit, offset int
		want          []string
	}{
		{2, 0, []string{"e", "d"}},
		{2, 2, []string{"c", "b"}},
		{2, 4, []string{"a"}},
		{2, 6, []string{}},
	} {
		got, err := pageOfList(l, tc.limit, tc.offset, true)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("limit %d offset %d: %v %v, want %v", tc.limit, tc.offset, got, err, tc.want)
		}
	}
}

// Every list page offers the list view: the switch, and in it the rows'
// URL (its own API with fields=list) and the details pane.
func TestUUIDListPageOffersList(t *testing.T) {
	sortFixture(t)
	l := fixedList(nil)
	req := httptest.NewRequest("GET", "/me/fixed?sort=title&rev=1", nil)
	rec := httptest.NewRecorder()
	serveUUIDList(rec, req, l)
	if out := rec.Body.String(); !strings.Contains(out, `class="view-switch"`) || strings.Contains(out, "data-list-url") {
		t.Errorf("grid view: want the switch and no list URL")
	}
	req.AddCookie(&http.Cookie{Name: listViewCookie, Value: "list"})
	rec = httptest.NewRecorder()
	serveUUIDList(rec, req, l)
	out := rec.Body.String()
	for _, want := range []string{
		`data-list-url="/me/fixed?api=1&amp;sort=title&amp;fields=list&amp;rev=1&page={n}"`,
		`id="book-pane"`,
		`class="book-list-head" role="row" data-reverse`,
		`class="view-list list-flow pane-open"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("list view lacks %s", want)
		}
	}
}

// Search's rows, in its sort, and the other way round.
func TestSearchListRows(t *testing.T) {
	ids := sortFixture(t)
	get := func(q string) []string {
		rec := httptest.NewRecorder()
		searchHandler(rec, httptest.NewRequest("GET", "/api/search?"+q, nil))
		var out []string
		for _, r := range listRowsOf(t, rec.Body.Bytes()) {
			if r.UUID == ids["mango"] && r.Series != "Alpha Cycle" {
				t.Errorf("mango's row lacks its series: %+v", r)
			}
			out = append(out, r.UUID)
		}
		return out
	}
	fwd := get("q=alpha&sort=title&fields=list")
	rev := get("q=alpha&sort=title&rev=1&fields=list")
	if len(fwd) != 2 || !slices.Equal(fwd, []string{rev[1], rev[0]}) {
		t.Errorf("title %v, reversed %v", names(ids, fwd), names(ids, rev))
	}
}
