package main

// The category lists (refreshCategoriesSoon) and Discover's featured
// shelves and tag rows (refreshDiscoverSoon) are rebuilt in the background
// after a change; tests read them right after, and swap the library's
// database between them, so here they're rebuilt at once.
func init() { categoryRefreshInline = true }
