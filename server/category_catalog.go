package main

import (
	"cmp"
	"slices"

	"github.com/iotku/CalibreFast/pkg/langcodes"
)

// The category lists (the Authors, Tags… pages, aggregate.go) counted from
// the catalog in memory instead of metadata.db. They're what
// queryRawItemsSQL returns, item for item: the same names (an author's
// with its comma, as the catalog reads them through authorNameSQL), sort
// keys, counts and order. TestCategoryItemsMatchSQL holds them to it.

// catalogForCategories is the catalog to count the lists from, or nil when
// it may be behind metadata.db: not built yet, changes queued for it, or
// being changed (a flush or a reload holds catalogApplyMu). The lists then
// come from metadata.db, as before. The background rebuild flushes the
// catalog first (refreshCategoriesSoon), so that's rare there.
func catalogForCategories() *catalog {
	if libraryCatalog.Load() == nil {
		return nil
	}
	if !catalogApplyMu.TryLock() {
		return nil
	}
	defer catalogApplyMu.Unlock()
	catalogQueue.Lock()
	pending := len(catalogQueue.ops) > 0
	catalogQueue.Unlock()
	if pending {
		return nil
	}
	return libraryCatalog.Load()
}

// categorySorts: the catalog's sort keys for cat's values (Table's SortCol),
// nil for a category without one.
func (c *catalog) categorySorts(cat *category) map[int32]string {
	if cat.SortCol == "" {
		return nil
	}
	switch cat.Key {
	case "author":
		return c.authorSorts
	case "series":
		return c.seriesSorts
	case "publisher":
		return c.publisherSorts
	}
	return nil
}

// categoryItems lists every value of cat that books have, with how many
// (not removed) books have it: most first, ties by id, as
// queryRawItemsSQL's GROUP BY t.id ORDER BY count DESC, t.id has them.
// ok is false for a category the catalog doesn't hold.
func (c *catalog) categoryItems(cat *category) (items []AggregateItem, ok bool) {
	names := c.facetNames(cat.URLPrefix)
	if names == nil {
		return nil, false
	}
	var sorts map[int32]string
	if cat.SortCol != "" {
		if sorts = c.categorySorts(cat); sorts == nil {
			return nil, false // a sorted category added later: the SQL knows it
		}
	}
	// Counted in a slice by id where ids are dense (as metadata.db's
	// are), a map otherwise.
	var maxID int32
	for id := range names {
		maxID = max(maxID, id)
	}
	var dense []int32
	var sparse map[int32]int32
	if int(maxID) <= 4*len(names)+1024 {
		dense = make([]int32, int(maxID)+1)
	} else {
		sparse = make(map[int32]int32, len(names))
	}
	count := func(id int32) {
		if id <= 0 { // 0: no series or publisher
			return
		}
		if dense != nil {
			if int(id) < len(dense) {
				dense[id]++
			}
			return
		}
		sparse[id]++
	}
	for i := range c.books {
		b := &c.books[i]
		if b.Removed {
			continue
		}
		switch cat.URLPrefix {
		case facetAuthor:
			for _, id := range b.AuthorIDs {
				count(id)
			}
		case facetTag:
			for _, id := range b.TagIDs {
				count(id)
			}
		case facetLang:
			for _, id := range b.LangIDs {
				count(id)
			}
		case facetSeries:
			count(b.Series)
		case facetPublisher:
			count(b.Publisher)
		}
	}
	type counted struct{ id, n int32 }
	var found []counted
	if dense != nil {
		for id, n := range dense {
			if n > 0 {
				found = append(found, counted{int32(id), n})
			}
		}
	} else {
		for id, n := range sparse {
			found = append(found, counted{id, n})
		}
	}
	slices.SortFunc(found, func(a, b counted) int {
		return cmp.Or(cmp.Compare(b.n, a.n), cmp.Compare(a.id, b.id))
	})
	items = make([]AggregateItem, 0, len(found))
	for _, f := range found {
		name, known := names[f.id]
		if !known {
			continue // can't be: a book's id comes with its name
		}
		item := AggregateItem{Name: name, Slug: name, Count: int(f.n)}
		if sorts != nil && sorts[f.id] != name {
			item.Sort = sorts[f.id]
		}
		if cat.Key == "language" {
			if display, ok := langcodes.DisplayName(name); ok {
				item.Display = display
			}
		}
		items = append(items, item)
	}
	return items, true
}
