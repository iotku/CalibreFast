package main

// Every linked series' Hardcover review, for /missing's Hardcover card
// (missingHardcover) and the series' statuses (hcStatuses).
//
// Matching a series' list against the library reads the whole catalog and
// asks metadata.db for ISBNs and identifiers, so it isn't done for every
// linked series at every view. Each review is kept and worked out again
// only when something it depends on changed:
//   - its link, dismissals or "Not a match"es (hcSeriesHost.StatusChanged);
//   - a library book it could match: one in the series, or sharing a
//     title, an ISBN or a Hardcover id with one of the list's books
//     (catalogFlush → hcReviewsCatalogChanged);
//   - a placeholder that could stand for one of its books (noticed by
//     comparing placeholders at each use);
//   - the series' groups (everything again), or a catalog it lost track of.
//
// When unsure, a series is worked out again: one too many costs one
// series, one too few leaves a stale count.

import (
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/iotku/CalibreFast/internal/hardcoverseries"
	"github.com/iotku/CalibreFast/pkg/isbn"
	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/textkey"
)

// hcReviewEntry is one linked series' kept review.
type hcReviewEntry struct {
	link *hardcoverseries.Link
	// keys: what a book or placeholder that could change its review has
	// in common with it (hcrBookKeys, hcrPlaceholderKeys).
	keys      map[string]bool
	info      hardcoverseries.SeriesInfo
	inLibrary bool                   // hcSeries found it
	failed    bool                   // the last try failed
	with      hardcoverseries.Review // with placeholders (/missing)
	without   hardcoverseries.Review // without (statuses)
}

var hcReviews struct {
	sync.Mutex
	svc    *hardcoverseries.Service  // the hcLinks they were read from
	links  map[string]*hcReviewEntry // by link name; nil until first used
	from   *catalog                  // the catalog the reviews reflect
	groups uint64                    // groups.currentVersion() they reflect
	phs    []hardcoverseries.Placeholder
	dirty  map[string]bool // reviews to work out again
	relink map[string]bool // links to read again
	worked int             // reviews worked out (tests)
}

// hcReviewsReset forgets everything (tests).
func hcReviewsReset() {
	hcReviews.Lock()
	defer hcReviews.Unlock()
	hcReviews.svc, hcReviews.links, hcReviews.from, hcReviews.phs, hcReviews.dirty, hcReviews.relink = nil, nil, nil, nil, nil, nil
}

// hcReviewsLinkChanged: series name's link, dismissals or refusals
// changed.
func hcReviewsLinkChanged(name string) {
	hcReviews.Lock()
	defer hcReviews.Unlock()
	if hcReviews.links == nil {
		return
	}
	if hcReviews.relink == nil {
		hcReviews.relink = map[string]bool{}
	}
	hcReviews.relink[name] = true
}

// hcReviewsCatalogChanged: catalogFlush made next from old, rereading or
// removing the books in uuids.
func hcReviewsCatalogChanged(old, next *catalog, uuids []string) {
	hcReviews.Lock()
	defer hcReviews.Unlock()
	switch hcReviews.from {
	case nil, next:
		return // nothing worked out yet, or worked out from next already
	case old:
	default:
		hcReviews.from = nil // lost track: all again at the next use
		return
	}
	keys := map[string]bool{}
	for _, u := range uuids {
		if b, ok := old.lookup(u); ok {
			hcrBookKeys(keys, old, &b)
		}
		if b, ok := next.lookup(u); ok {
			hcrBookKeys(keys, next, &b)
		}
	}
	hcReviewsMarkLocked(keys)
	hcReviews.from = next
}

func hcReviewsMarkLocked(keys map[string]bool) {
	if len(keys) == 0 {
		return
	}
	for name, e := range hcReviews.links {
		for k := range keys {
			if e.keys[k] {
				hcReviewsDirtyLocked(name)
				break
			}
		}
	}
}

func hcReviewsDirtyLocked(name string) {
	if hcReviews.dirty == nil {
		hcReviews.dirty = map[string]bool{}
	}
	hcReviews.dirty[name] = true
}

func hcrTitleKeys(keys map[string]bool, title string) {
	if title = strings.TrimSpace(title); title != "" {
		keys["t:"+textkey.FullTitle(title)] = true
		keys["t:"+textkey.Title(title)] = true
	}
}

// hcrBookKeys adds a library book's keys: its series, titles, ISBNs and
// identifiers (a Hardcover slug or id among them).
func hcrBookKeys(keys map[string]bool, c *catalog, b *catalogBook) {
	if b.Series != 0 {
		keys["s:"+strings.ToLower(c.seriesNames[b.Series])] = true
	}
	hcrTitleKeys(keys, b.Title)
	for _, n := range b.ISBNs {
		if n = isbn.Normalize(n); n != "" {
			keys["i:"+n] = true
		}
	}
	for _, id := range b.Identifiers {
		if _, v, ok := strings.Cut(id, ":"); ok && v != "" {
			keys["h:"+strings.ToLower(v)] = true
		}
	}
}

// hcrPlaceholderKeys adds what PlaceholderFor matches a placeholder by.
func hcrPlaceholderKeys(keys map[string]bool, p *hardcoverseries.Placeholder) {
	if p.HCID != "" {
		keys["h:"+strings.ToLower(p.HCID)] = true
	}
	if p.Series != "" {
		keys["s:"+strings.ToLower(p.Series)] = true
	}
	hcrTitleKeys(keys, p.Title)
}

// hcrLinkKeys: a link's keys: its series' members and its list's books.
func hcrLinkKeys(l *hardcoverseries.Link) map[string]bool {
	keys := map[string]bool{"s:" + strings.ToLower(l.Name): true}
	_, members, _ := groups.resolve("series", strings.Join(strings.Fields(l.Name), " "))
	for _, m := range members {
		keys["s:"+strings.ToLower(m)] = true
	}
	if l.Snapshot == nil {
		return keys
	}
	for i := range l.Snapshot.Entries {
		e := &l.Snapshot.Entries[i]
		hcrTitleKeys(keys, e.Title)
		if e.Subtitle != "" {
			hcrTitleKeys(keys, e.Title+": "+e.Subtitle)
		}
		for _, t := range e.AltTitles {
			hcrTitleKeys(keys, t)
		}
		for _, n := range e.ISBNs {
			if n = isbn.Normalize(n); n != "" {
				keys["i:"+n] = true
			}
		}
		for _, id := range e.IDs() {
			keys["h:"+strconv.FormatInt(id, 10)] = true
		}
		for _, s := range e.Slugs() {
			keys["h:"+strings.ToLower(s)] = true
		}
	}
	return keys
}

func samePlaceholderView(a, b *hardcoverseries.Placeholder) bool {
	return a.Title == b.Title && a.Series == b.Series && a.Index == b.Index && a.HCID == b.HCID && slices.Equal(a.Authors, b.Authors)
}

// hcReviewsLocked brings the reviews up to date; false without Hardcover
// links (or when they can't be read).
func hcReviewsLocked() bool {
	r := &hcReviews
	if hcLinks == nil {
		return false
	}
	cat, gv := currentCatalog(), groups.currentVersion()
	phs := hcPlaceholderViews(allPlaceholders())
	if r.svc != hcLinks {
		r.svc, r.links = hcLinks, nil
	}
	if r.links == nil {
		all, err := hcLinks.AllLinks()
		if err != nil {
			slog.Error("hardcover", "err", logsafe.Text(err))
			return false
		}
		r.links, r.dirty, r.relink = make(map[string]*hcReviewEntry, len(all)), nil, nil
		for _, l := range all {
			r.links[l.Name] = &hcReviewEntry{link: l, keys: hcrLinkKeys(l)}
			hcReviewsDirtyLocked(l.Name)
		}
		r.from, r.groups, r.phs = cat, gv, phs
	}
	if r.groups != gv { // members may differ: everything again
		for name, e := range r.links {
			e.keys = hcrLinkKeys(e.link)
			hcReviewsDirtyLocked(name)
		}
		r.groups = gv
	}
	if r.from != cat { // lost track of the catalog
		for name := range r.links {
			hcReviewsDirtyLocked(name)
		}
		r.from = cat
	}
	for name := range r.relink {
		l, err := hcLinks.LinkFor(name)
		switch {
		case err != nil:
			slog.Error("hardcover", "err", logsafe.Text(err))
			continue // stays to read again
		case l == nil:
			delete(r.links, name)
		default:
			r.links[name] = &hcReviewEntry{link: l, keys: hcrLinkKeys(l)}
			hcReviewsDirtyLocked(name)
		}
		delete(r.relink, name)
	}
	// Placeholders made, changed or removed since.
	if !slices.EqualFunc(r.phs, phs, func(a, b hardcoverseries.Placeholder) bool { return a.UUID == b.UUID && samePlaceholderView(&a, &b) }) {
		before := make(map[string]*hardcoverseries.Placeholder, len(r.phs))
		for i := range r.phs {
			before[r.phs[i].UUID] = &r.phs[i]
		}
		keys := map[string]bool{}
		for i := range phs {
			p := &phs[i]
			if o := before[p.UUID]; o == nil || !samePlaceholderView(o, p) {
				hcrPlaceholderKeys(keys, p)
				if o != nil {
					hcrPlaceholderKeys(keys, o)
				}
			}
			delete(before, p.UUID)
		}
		for _, o := range before { // removed
			hcrPlaceholderKeys(keys, o)
		}
		hcReviewsMarkLocked(keys)
		r.phs = phs
	}
	for name := range r.dirty {
		e := r.links[name]
		delete(r.dirty, name)
		if e == nil {
			continue
		}
		r.worked++
		e.info, e.inLibrary = hcSeries(name)
		e.with, e.without, e.failed = hardcoverseries.Review{}, hardcoverseries.Review{}, false
		if !e.inLibrary {
			continue
		}
		var err error
		if e.with, e.without, err = hcLinks.Reviews(e.info, e.link, phs); err != nil {
			slog.Error("hardcover", "err", logsafe.Text(err))
			e.failed = true
		}
	}
	return true
}

// hcKeptReview is a linked series' review, as kept.
type hcKeptReview struct {
	Link      *hardcoverseries.Link
	Info      hardcoverseries.SeriesInfo
	InLibrary bool
	Failed    bool
	With      hardcoverseries.Review
	Without   hardcoverseries.Review
}

// hcLinkedReviews: every linked series' review, by link name. Callers
// read them only: they are shared.
func hcLinkedReviews() []hcKeptReview {
	hcReviews.Lock()
	defer hcReviews.Unlock()
	if !hcReviewsLocked() {
		return nil
	}
	out := make([]hcKeptReview, 0, len(hcReviews.links))
	for _, name := range slices.Sorted(maps.Keys(hcReviews.links)) {
		e := hcReviews.links[name]
		out = append(out, hcKeptReview{Link: e.link, Info: e.info, InLibrary: e.inLibrary, Failed: e.failed, With: e.with, Without: e.without})
		if e.failed {
			hcReviewsDirtyLocked(name) // try again next time
		}
	}
	return out
}
