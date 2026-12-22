package main

// A book in the library edited to be a placeholder's book replaces it: when
// the catalog rereads changed books (catalogFlush: the metadata editor,
// bulk edits, reverts, Calibre's own changes), a placeholder is deleted if
// one of them now has
//   - its title by one of its authors (placeholderTitleMatch),
//   - its ISBN, or
//   - its title, series and number.
// and didn't before the change: one it already matched was left on purpose
// (not ticked when the book was added, or restored since), and saving a
// cover or a tag doesn't undo that.
// The deletion is in the edit log, so it can be undone. A book just added
// isn't matched here: the add decided (placeholdersToReplace).
// Users' own placeholders are matched too (resolveUserPlaceholdersFor).

import (
	"log/slog"
	"strings"

	"github.com/iotku/CalibreFast/pkg/isbn"
	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/textkey"
)

// placeholderEditedBook is what a library book is matched against
// placeholders by.
type placeholderEditedBook struct {
	title   string
	authors []string
	series  string
	index   float64
	isbns   map[string]bool // ISBN-13s
}

// placeholderMatchesEdited: b is now p's book.
func placeholderMatchesEdited(p *placeholder, b placeholderEditedBook) bool {
	if placeholderTitleMatch(p, b.title, b.authors) {
		return true
	}
	if n := isbn.Normalize(placeholderISBN(p.Meta)); n != "" && b.isbns[n] {
		return true
	}
	return b.series != "" && strings.EqualFold(strings.TrimSpace(p.Meta.Series), b.series) && p.index() == b.index &&
		textkey.FullTitle(p.Meta.Title) != "" && (textkey.FullTitle(p.Meta.Title) == textkey.FullTitle(b.title) ||
		textkey.Title(b.title) == textkey.FullTitle(p.Meta.Title) || textkey.Title(p.Meta.Title) == textkey.FullTitle(b.title))
}

// placeholderBookIn is book u as catalog c (may be nil) has it, without its
// ISBNs, which the catalog doesn't hold; false when it isn't there.
func placeholderBookIn(c *catalog, u string) (b placeholderEditedBook, id int64, ok bool) {
	if c == nil {
		return b, 0, false
	}
	cb, ok := c.lookup(u)
	if !ok || cb.Removed {
		return b, 0, false
	}
	b = placeholderEditedBook{title: cb.Title, isbns: map[string]bool{}}
	for _, a := range cb.AuthorIDs {
		b.authors = append(b.authors, c.authorNames[a])
	}
	if cb.Series != 0 {
		b.series = strings.TrimSpace(c.seriesNames[cb.Series])
		b.index = cb.SeriesIndex
	}
	return b, cb.ID, true
}

// placeholdersCatalogChanged: next rereads the books in uuids, which old
// had as they were; a placeholder any of them now stands for, and didn't in
// old, is deleted.
func placeholdersCatalogChanged(old, next *catalog, uuids []string) {
	if appDB == nil || next == nil || len(uuids) == 0 {
		return
	}
	phs := allPlaceholders()
	if len(phs) == 0 && len(allUserPlaceholders()) == 0 {
		return
	}
	var books []placeholderEditedBook
	var bookUUIDs []string
	byID := map[int64]int{}
	for _, u := range uuids {
		if _, added := placeholdersSettled.LoadAndDelete(u); added {
			continue // just added: the add said what it replaces
		}
		b, id, ok := placeholderBookIn(next, u)
		if !ok {
			continue
		}
		byID[id] = len(books)
		books = append(books, b)
		bookUUIDs = append(bookUUIDs, u)
	}
	if len(books) == 0 {
		return
	}
	if calibreDB != nil {
		ids := make([]any, 0, len(byID))
		for id := range byID {
			ids = append(ids, id)
		}
		rows, err := calibreDB.Query(`SELECT book, val FROM identifiers WHERE type = 'isbn' AND book IN (?`+
			strings.Repeat(",?", len(ids)-1)+`)`, ids...)
		if err != nil {
			slog.Error("placeholders: reading ISBNs", "err", logsafe.Text(err))
		} else {
			for rows.Next() {
				var id int64
				var val string
				if rows.Scan(&id, &val) == nil {
					if n := isbn.Normalize(val); n != "" {
						books[byID[id]].isbns[n] = true
					}
				}
			}
			rows.Close()
		}
	}
	for _, p := range phs {
		for i, b := range books {
			if !placeholderMatchesEdited(p, b) {
				continue
			}
			if was, _, ok := placeholderBookIn(old, bookUUIDs[i]); ok && placeholderMatchesEdited(p, was) {
				continue // it matched already: left on purpose
			}
			if err := replacePlaceholderLogged(p, bookUUIDs[i], whyEdited, nil); err != nil {
				slog.Error("placeholder", "uuid", logsafe.Text(p.UUID), "err", logsafe.Text(err))
			}
			break
		}
	}
	// Users' own placeholders (user_placeholders.go): an edit that gives a
	// book an ISBN, say, fills one.
	userBooks := make([]userPHLibBook, len(books))
	for i, b := range books {
		userBooks[i] = userPHLibBook{uuid: bookUUIDs[i], title: b.title, authors: b.authors, isbns: b.isbns}
	}
	resolveUserPlaceholdersFor(userBooks)
}
