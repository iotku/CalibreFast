package main

import "net/url"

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
