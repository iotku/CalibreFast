package main

// Saving over a change another program made. CalibreFast shares
// metadata.db with Calibre desktop and calibre-server, which are meant to be
// closed while it edits (docs/SECURITY.md, "Writes can conflict with Calibre
// itself"). If one isn't, an editor opened before it changed a book would
// save the form's older values over that change, without a word. This is the
// failsafe for that, built to cost nothing while nothing else writes:
//
//   - The metadata editor (and the merge and add-files editors, which are
//     it) is rendered with the book's last_modified as metadata.db has it
//     then (EditBookPageData.Modified, read before the form's values are),
//     and sends it back with the save (ApplyMetadataRequest.Modified).
//   - The save asks PRAGMA data_version, in the transaction it writes in.
//     calibreDB is one connection, and SQLite changes data_version only when
//     another connection commits, never for the connection's own commits. So
//     while it's the value it had at startup, nothing but CalibreFast has
//     written to metadata.db, every book is as CalibreFast left it, and the
//     save goes ahead as it always has: no extra read of the disk, one pragma
//     answered from memory (BenchmarkOtherWriterSeen: about a microsecond).
//   - Once it has changed, it's remembered for the rest of the run
//     (otherWriters.seen), and every save with a token is written only if
//     the book's last_modified is still that token: the books.last_modified
//     check of the UPDATE that writes the book (updateBookTx), so it's in the
//     same transaction as the write. A book changed since the editor opened
//     is refused (errChangedElsewhere, 409) with nothing written; the editor
//     keeps the form as it was, to try again after a reload.
//   - Remembered rather than rebaselined: data_version says that something
//     changed, not which books, so a later save of a book changed back then
//     must still be checked, however many saves of other books came between.
//     The catalog is stale from then on anyway (catalog_snapshot.go), until a
//     restart reads the library again.
//
// CalibreFast's own changes to a book while its editor is open (a cover
// saved from the editor) move last_modified too: the cover's answer says
// from what to what (coverChanged), and the editor takes the new value as its
// token only if the old one was its token, so a change made elsewhere before
// the cover isn't passed over. A cover changed in another window counts as
// changed elsewhere, as is safest.
//
// Not covered, and why (docs/ARCHITECTURE.md, "Writes"): the bulk editor's
// edits are changes to fields (add a tag, set the series) made to the book as
// it is when written, against its last_modified when queued (bulk_queue.go);
// undoing from Activity compares the book with the edit it undoes first
// (revertBook); covers are kept in the edit log when replaced; removed books
// go to the Recycling Bin with a copy of metadata.db.

import (
	"database/sql"
	"errors"
	"log"
	"sync/atomic"
)

var otherWriters struct {
	baseline atomic.Int64 // calibreDB's data_version at startup
	known    atomic.Bool  // baseline was read: until it is, every save is checked
	seen     atomic.Bool  // another program has committed to metadata.db this run
}

// watchOtherWriters notes calibreDB's PRAGMA data_version as the library
// unchanged by anything else. Call it once calibreDB is open, before any
// editor can be opened.
func watchOtherWriters() error {
	v, err := libraryDataVersion()
	if err != nil {
		otherWriters.known.Store(false)
		return err
	}
	otherWriters.baseline.Store(v)
	otherWriters.seen.Store(false)
	otherWriters.known.Store(true)
	return nil
}

// otherWriterSeen says whether a program other than CalibreFast has
// committed to metadata.db since watchOtherWriters, asked on q: calibreDB's
// one connection, or a transaction on it (then the pragma starts the
// transaction's read, so what it says holds for the writes that follow).
// True, to be safe, when that can't be told.
func otherWriterSeen(q interface {
	QueryRow(string, ...any) *sql.Row
}) bool {
	if otherWriters.seen.Load() {
		return true
	}
	if !otherWriters.known.Load() {
		return true
	}
	var v int64
	if err := q.QueryRow(`PRAGMA data_version`).Scan(&v); err == nil && v == otherWriters.baseline.Load() {
		return false
	} else if err != nil {
		log.Println("metadata.db: can't tell whether another program wrote to it, so saves are checked:", err)
	}
	if otherWriters.seen.CompareAndSwap(false, true) {
		log.Println("metadata.db was changed by another program (Calibre?): from now on the editor saves a book only if it wasn't changed since it was opened")
	}
	return true
}

// errChangedElsewhereMsg is what the editor shows for errChangedElsewhere.
const errChangedElsewhereMsg = "This book was changed elsewhere (in Calibre, or another window) since you opened it, so your changes weren't saved. Your edits are still in the form."

// checkOpened returns errChangedElsewhere if another program has written to
// metadata.db and the book's last_modified isn't opened, the one its editor
// was opened with ("": not checked). A first check, before work that
// writes more than the metadata (a merge's files); the metadata's own write
// checks again in its transaction.
func checkOpened(uuid, opened string) error {
	if opened == "" || !otherWriterSeen(calibreDB) {
		return nil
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
