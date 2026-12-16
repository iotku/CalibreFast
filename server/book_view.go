package main

import (
	"net/http"
	"net/url"
	"strings"
)

// BookView: what every page of books shares (templates/book-view.html):
// the cover grid or the list (web/app-htmx.ts, web/book-list.ts), the
// sort/view toolbar (grid-sort.html), the filter rail and the list's
// details pane (web/book-pane.ts). All books (IndexPageData), the category
// pages, shelves and lists (FilteredPageData) and search (SearchPageData)
// embed it.
type BookView struct {
	TotalBooks int
	// PageURL: where the grid's pages come from, its sort in it, before
	// &page={n}; "" for the page files in PagesDir (?v=Version).
	PageURL   string
	PagesDir  string // "/pages/", "/pages/shuffle/"
	Version   string // pagesVersion, so the files can be cached for good
	EmptyText string // shown when there are no books ("" for the default, "No books found.")
	Sort      gridSort
	// Rail: the filter rail (browse.go, templates/filter-rail.html); on a
	// category page scoped to its value; nil on pages without one.
	Rail *pageRail
	// ListView: the books as rows (listViewCookie), from ListURL (before
	// &page={n}); PaneClosed: the list's details pane closed.
	ListView   bool
	ListURL    string
	PaneClosed bool
	// ShelfBooks: a shelf's own books, for whoever may change it (shelves.go,
	// web/select-books.ts).
	ShelfBooks string
}

// addSort puts the page's sort into PageURL, which then has a query,
// when it offers any.
func (v *BookView) addSort() {
	if v.PageURL != "" && len(v.Sort.Options) > 0 {
		v.PageURL += "&sort=" + url.QueryEscape(v.Sort.Current)
	}
}

// listRow: b, the catalog's cb, as a list row (web/book-list.ts): the grid
// entry and its columns.
func listRow(c *catalog, b Book, cb *catalogBook) listBook {
	row := listBook{Book: b, Rating: cb.Rating, Formats: cb.Formats}
	if cb.Series != 0 {
		row.Series = c.seriesNames[cb.Series]
	}
	if cb.Publisher != 0 {
		row.Publisher = c.publisherNames[cb.Publisher]
	}
	for _, id := range cb.TagIDs {
		row.Tags = append(row.Tags, c.tagNames[id])
	}
	for _, id := range cb.LangIDs {
		row.Languages = append(row.Languages, languageLabel(c.langCodes[id]))
	}
	row.Added, _, _ = strings.Cut(cb.Timestamp, " ")
	row.Added, _, _ = strings.Cut(row.Added, "T")
	if row.Formats == nil {
		row.Formats = []string{}
	}
	return row
}

// listRows: a page of grid entries as list rows, in their order: the
// library's books with their columns from the catalog; the rest (a
// placeholder, a shelf's whole series) as they are, which the list shows
// as a link to their page.
func listRows(c *catalog, books []Book) []listBook {
	rows := make([]listBook, len(books))
	for i, b := range books {
		if j, ok := c.byUUID[b.UUID]; ok && b.Placeholder == nil && b.SeriesCard == nil {
			rows[i] = listRow(c, b, &c.books[j])
		} else {
			rows[i] = listBook{Book: b, Formats: []string{}}
		}
	}
	return rows
}

// wantsList: whether a page's API is asked for list rows (?fields=list)
// rather than grid entries.
func wantsList(r *http.Request) bool { return r.URL.Query().Get("fields") == "list" }

// setList: the list view for a page whose grid's API (PageURL, with its
// sort) also gives list rows (?fields=list), and turns its sort round
// (&rev=1): the grid/list switch, and in the list view, its rows' URL.
func (v *BookView) setList(r *http.Request) {
	v.Sort.List = true
	if v.ListView = listView(r); v.ListView {
		v.PaneClosed = paneClosed(r)
		v.ListURL = v.PageURL + "&fields=list"
		// A head turns its sort round (?rev=1), in the list only, as on a
		// category page (categoryList).
		if len(v.Sort.Options) > 0 && pickReverse(r, v.Sort.Current) {
			v.Sort.Reverse = true
			v.ListURL += "&rev=1"
		}
	}
}
