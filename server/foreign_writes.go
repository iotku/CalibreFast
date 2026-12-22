package main

// Saving over a change made elsewhere. CalibreFast shares metadata.db with
// Calibre desktop and calibre-server, which are meant to be closed while it
// edits (docs/SECURITY.md, "Writes can conflict with Calibre itself"), and
// the same book can be open in two of CalibreFast's own editors (two windows,
// two people). Either way an editor opened before the other change would
// save the form's older values over it, without a word. Two failsafes:
//
// The token. The metadata editor (and the merge and add-files editors, which
// are it) is rendered with the book's last_modified as metadata.db has it
// then (EditBookPageData.Modified, read before the form's values are), and
// sends it back with the save (ApplyMetadataRequest.Modified). The save's
// UPDATE of the books row is made only if last_modified is still that value
// (updateBookIfUnchanged → updateBookTx), in the same transaction as the rest
// of the write: so it costs nothing, not even a query. If the book was
// changed meanwhile, the save is refused (errChangedElsewhere, 409
// changed_elsewhere) with nothing written, and the editor keeps the form.
// Merges and adding files check the kept book before moving any file
// (checkOpened), then again in the metadata's write.
//
// The editor's own changes move last_modified too, and must not stop its
// next save:
//   - a save: the answer carries the new last_modified (applyMetadataHandler),
//     which the editor takes (applyValues in web/metadata.ts), so a page kept
//     or brought back (the back button) saves against what it last wrote;
//   - a cover saved or reverted from the editor: the answer says from what to
//     what (coverChanged), and the editor takes the new value only if the old
//     one was its own (followModified in web/cover-sources.ts), so a change
//     made elsewhere before the cover still stops the save. A merge does the
//     same with the cover it writes.
// Nothing else the editor does writes the books row (removing or adding a
// file doesn't change last_modified). A cover changed in another window
// counts as changed elsewhere, as is safest.
//
// The stale OPF. The editor starts from the book's metadata.opf (and
// metadata.db for the series, rating and custom columns), which Calibre
// rewrites some time after it changes a book in metadata.db, listing the book
// in metadata_dirtied until it has. An editor opened in between would show
// the older values with a fresh token, and saving them would undo Calibre's
// change. So wherever a library book's OPF is read as the editor's starting
// point (loadEditorOPF: the editor, its "current" source, merges, the bulk
// editor's per-book write and the edit log's snapshots), a book that
// metadata_dirtied lists has the fields metadata.db holds read from there
// instead (overlayLibraryMetadata). The lookup is by metadata_dirtied's
// UNIQUE(book) index, made only on those paths, never for the catalog or
// grid. CalibreFast only adds to metadata_dirtied, when
// it couldn't write a metadata.opf itself: when it saves a book listed there
// it writes metadata.opf from the same values as metadata.db, and Calibre,
// when it next runs, rewrites the OPF from metadata.db as it always does
// (the same values), then clears the row itself.
//
// Not covered, and why (docs/ARCHITECTURE.md, "Writes"): the bulk editor's
// edits are changes to fields (add a tag, set the series) made to the book as
// it is when written, against its last_modified when queued (bulk_queue.go);
// undoing from Activity compares the book with the edit it undoes first
// (revertBook); covers are kept in the edit log when replaced; removed books
// go to the Recycling Bin with a copy of their rows.

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/opf"
)

// errChangedElsewhereMsg is what the editor shows for errChangedElsewhere.
const errChangedElsewhereMsg = "This book was changed elsewhere (in Calibre, or in another window) since you opened it, so your changes weren't saved. Your edits are still in the form."

// errNoToken: a save of a library book that didn't say which version of the
// book it was made from (an editor page from before this check, or one whose
// last_modified couldn't be read). It can't be checked, so it's refused
// rather than risk writing over a change unseen. It is an
// errChangedElsewhere, so every caller refuses it the same way.
var errNoToken = fmt.Errorf("%w (the editor didn't say which version it opened)", errChangedElsewhere)

const errNoTokenMsg = "This editor page is out of date, so your changes weren't saved. Copy anything you need from the form, then reload the page."

// writeRefusedSave answers a save refused by errChangedElsewhere or
// errNoToken.
func writeRefusedSave(w http.ResponseWriter, err error) {
	if errors.Is(err, errNoToken) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": errNoTokenMsg, "changed_elsewhere": true})
		return
	}
	writeChangedElsewhere(w)
}

// checkOpened returns errChangedElsewhere if the book's last_modified isn't
// opened, the one its editor was opened with, and errNoToken without one. A first
// check, before work that writes more than the metadata (a merge's files);
// the metadata's own write checks again in its transaction.
func checkOpened(uuid, opened string) error {
	if opened == "" {
		return errNoToken
	}
	cur, err := libraryBookModified(uuid)
	if err != nil {
		return err
	}
	if cur != opened {
		return errChangedElsewhere
	}
	return nil
}

// libraryBookModified is the book's last_modified as stored, by id where
// the catalog knows it (metadata.db has no index on books.uuid), "" if
// there's no such book.
func libraryBookModified(uuid string) (string, error) {
	var m sql.NullString
	where, args := bookWhere(uuid)
	err := calibreDB.QueryRow(`SELECT CAST(b.last_modified AS TEXT) FROM books b WHERE `+where, args...).Scan(&m)
	if errors.Is(err, sql.ErrNoRows) && len(args) > 1 { // a hint gone stale
		return bookModified(calibreDB, uuid)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return m.String, err
}

// opfStaleBookID is the book's id, and whether its metadata.opf may be
// older than metadata.db: Calibre lists it in metadata_dirtied. A library
// without that table (not made by Calibre) has none.
func opfStaleBookID(uuid string) (id int64, stale bool, err error) {
	where, args := bookWhere(uuid)
	q := func(where string, args []any) error {
		return calibreDB.QueryRow(`SELECT b.id, EXISTS(SELECT 1 FROM metadata_dirtied d WHERE d.book = b.id) FROM books b WHERE `+where, args...).Scan(&id, &stale)
	}
	err = q(where, args)
	if errors.Is(err, sql.ErrNoRows) && len(args) > 1 { // a hint gone stale
		err = q("b.uuid = ?", []any{uuid})
	}
	if err != nil && strings.Contains(err.Error(), "no such table: metadata_dirtied") {
		return 0, false, nil
	}
	return id, stale, err
}

// loadEditorOPF is a library book's metadata.opf (in dir, its folder) as
// the editor starts from it: if Calibre changed the book in metadata.db and
// hasn't rewritten the OPF yet, with the fields metadata.db holds read from
// there (see the top of this file). The OPF is read either way: it holds
// what metadata.db doesn't.
func loadEditorOPF(uuid, dir string) (*OPF, error) {
	doc, err := opf.Load(filepath.Join(dir, "metadata.opf"))
	if err != nil {
		return nil, err
	}
	id, stale, err := opfStaleBookID(uuid)
	if err != nil {
		// Can't tell: metadata.db is what a save writes to, so its values
		// are the safe ones to start from, if they can be read.
		slog.Error("edit: metadata_dirtied", "uuid", logsafe.Text(uuid), "err", logsafe.Text(err))
		if id == 0 {
			return doc, nil
		}
		stale = true
	}
	if !stale {
		return doc, nil
	}
	if err := overlayLibraryMetadata(id, &doc.Metadata); err != nil {
		return nil, fmt.Errorf("metadata.opf is older than metadata.db (Calibre hasn't rewritten it yet), and metadata.db couldn't be read: %w", err)
	}
	return doc, nil
}

// overlayLibraryMetadata sets m's fields that metadata.db holds to
// metadata.db's values for the book: title, authors, description,
// publisher, date, languages, tags and identifiers (the series, rating and
// custom columns are read from metadata.db wherever the editor starts from
// anyway). Identifiers metadata.db can't hold (no scheme) and the library's
// own stay as the OPF has them.
func overlayLibraryMetadata(id int64, m *opf.Metadata) error {
	var title, pubdate string
	var desc, pub sql.NullString
	if err := calibreDB.QueryRow(`SELECT COALESCE(b.title, ''), COALESCE(CAST(b.pubdate AS TEXT), ''),
			(SELECT c.text FROM comments c WHERE c.book = b.id),
			(SELECT p.name FROM books_publishers_link x JOIN publishers p ON p.id = x.publisher WHERE x.book = b.id LIMIT 1)
		FROM books b WHERE b.id = ?`, id).Scan(&title, &pubdate, &desc, &pub); err != nil {
		return err
	}
	creators, err := queryStrings(`SELECT `+authorNameSQL+` FROM books_authors_link bal JOIN authors a ON a.id = bal.author WHERE bal.book = ? ORDER BY bal.id`, id)
	if err != nil {
		return err
	}
	tags, err := queryStrings(`SELECT t.name FROM books_tags_link x JOIN tags t ON t.id = x.tag WHERE x.book = ? ORDER BY x.id`, id)
	if err != nil {
		return err
	}
	langs, err := queryStrings(`SELECT l.lang_code FROM books_languages_link x JOIN languages l ON l.id = x.lang_code WHERE x.book = ? ORDER BY x.item_order, x.id`, id)
	if err != nil {
		return err
	}
	rows, err := calibreDB.Query(`SELECT type, val FROM identifiers WHERE book = ? AND lower(type) NOT IN ('calibre', 'uuid') ORDER BY id`, id)
	if err != nil {
		return err
	}
	var dbIDs []opf.Identifier
	for rows.Next() {
		var typ, val string
		if err := rows.Scan(&typ, &val); err != nil {
			rows.Close()
			return err
		}
		dbIDs = append(dbIDs, opf.Identifier{Scheme: typ, Value: val})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	m.Title = title
	m.Creators = creators
	m.Description = desc.String
	m.Publisher = pub.String
	if strings.HasPrefix(pubdate, "0101-01-01") { // Calibre's "no date"
		pubdate = ""
	}
	m.Date = pubdate
	m.Languages = langs
	m.Subjects = tags
	library, others := opf.SplitLibraryIdentifiers(m.Identifiers)
	ids := append(library, dbIDs...)
	for _, i := range others {
		if strings.TrimSpace(i.Scheme) == "" {
			ids = append(ids, i)
		}
	}
	m.Identifiers = ids
	return nil
}

// queryStrings is the first column of the rows q answers on calibreDB.
func queryStrings(q string, args ...any) ([]string, error) {
	rows, err := calibreDB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s.String)
	}
	return out, rows.Err()
}
