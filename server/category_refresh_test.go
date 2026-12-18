package main

// The category lists are rebuilt in the background after a change
// (refreshCategoriesSoon); tests read them right after, and swap the
// library's database between them, so here they're rebuilt at once.
func init() { categoryRefreshInline = true }
