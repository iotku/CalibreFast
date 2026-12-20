package main

import (
	"database/sql"
	"slices"
)

// One user's reading data about one book lives in the app tables below, all
// keyed by the book's uuid (a library book's, a placeholder's, or a user
// placeholder's: user_placeholders.go). Moving that data from one uuid to
// another (a user placeholder filled, a placeholder replaced, an imported
// book matched: account_import.go) and deleting it go through this one list,
// so a new table can't be forgotten: TestUserBookTablesComplete fails on an
// app table with a book_uuid column that is neither here nor in
// notUserBookTables.
//
// mergeReaderData (merge.go) is the all-users version used by merges.

// userBookTable: how one table's rows for (user, book) move and go.
type userBookTable struct {
	Name string
	// Move re-keys user's rows from one uuid to another inside tx. exact:
	// the same file or book, so reading positions still point at the right
	// place; otherwise the position is dropped and the percentage kept.
	Move func(tx *sql.Tx, userID int64, from, to string, exact bool) error
	// Delete removes the user's rows for uuid.
	Delete func(tx *sql.Tx, userID int64, uuid string) error
}

// simpleUserBookTable: a table keyed by (user_id, book_uuid, …) whose rows
// move with insertSQL (args: to, user, from) and then go from the old uuid.
func simpleUserBookTable(name, insertSQL string) userBookTable {
	return userBookTable{
		Name: name,
		Move: func(tx *sql.Tx, userID int64, from, to string, _ bool) error {
			if _, err := tx.Exec(insertSQL, to, userID, from); err != nil {
				return err
			}
			_, err := tx.Exec(`DELETE FROM `+quoteIdent(name)+` WHERE user_id = ? AND book_uuid = ?`, userID, from)
			return err
		},
		Delete: func(tx *sql.Tx, userID int64, uuid string) error {
			_, err := tx.Exec(`DELETE FROM `+quoteIdent(name)+` WHERE user_id = ? AND book_uuid = ?`, userID, uuid)
			return err
		},
	}
}

// clientIDUserBookTable: bookmarks and annotations, keyed by the reader's
// own id (user_id, client_id): the book is only a column, so the rows move
// in place, positions and anchors as they are (a highlight's text and note
// are worth keeping even where its anchor no longer finds the place).
func clientIDUserBookTable(name string) userBookTable {
	return userBookTable{
		Name: name,
		Move: func(tx *sql.Tx, userID int64, from, to string, _ bool) error {
			_, err := tx.Exec(`UPDATE `+quoteIdent(name)+` SET book_uuid = ? WHERE user_id = ? AND book_uuid = ?`, to, userID, from)
			return err
		},
		Delete: func(tx *sql.Tx, userID int64, uuid string) error {
			_, err := tx.Exec(`DELETE FROM `+quoteIdent(name)+` WHERE user_id = ? AND book_uuid = ?`, userID, uuid)
			return err
		},
	}
}

// userBookTables: every app table holding a user's data about a book.
// Order, position and timestamps travel unchanged (a filled placeholder
// goes back to its place in the user's lists, list_order.go).
var userBookTables = []userBookTable{
	simpleUserBookTable("favorites", `INSERT OR IGNORE INTO favorites (user_id, book_uuid, created_at, position)
		SELECT user_id, ?, created_at, position FROM favorites WHERE user_id = ? AND book_uuid = ?`),
	// The newer status wins; the book's own place in a list goes with it.
	simpleUserBookTable("reading_status", `INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at, position)
		SELECT user_id, ?, status, source, updated_at, position FROM reading_status WHERE user_id = ? AND book_uuid = ? AND true
		ON CONFLICT (user_id, book_uuid) DO UPDATE SET status = excluded.status, source = excluded.source,
			updated_at = excluded.updated_at, position = COALESCE(excluded.position, reading_status.position)
		WHERE excluded.updated_at > reading_status.updated_at`),
	{
		Name: "reading_progress",
		Move: func(tx *sql.Tx, userID int64, from, to string, exact bool) error {
			pos := `position`
			if !exact {
				pos = `''` // another file: a CFI or page from it would open in the wrong place
			}
			if _, err := tx.Exec(`INSERT INTO reading_progress (user_id, book_uuid, format, position, percent, updated_at)
				SELECT user_id, ?, format, `+pos+`, percent, updated_at FROM reading_progress WHERE user_id = ? AND book_uuid = ? AND true
				ON CONFLICT (user_id, book_uuid, format) DO UPDATE SET position = excluded.position, percent = excluded.percent,
					updated_at = excluded.updated_at
				WHERE excluded.updated_at > reading_progress.updated_at`, to, userID, from); err != nil {
				return err
			}
			_, err := tx.Exec(`DELETE FROM reading_progress WHERE user_id = ? AND book_uuid = ?`, userID, from)
			return err
		},
		Delete: func(tx *sql.Tx, userID int64, uuid string) error {
			_, err := tx.Exec(`DELETE FROM reading_progress WHERE user_id = ? AND book_uuid = ?`, userID, uuid)
			return err
		},
	},
	clientIDUserBookTable("bookmarks"),
	clientIDUserBookTable("annotations"),
	// Reading stats move, not copy: left on both, they'd count twice.
	simpleUserBookTable("reading_activity", `INSERT INTO reading_activity (user_id, day, book_uuid, client_id, pages, seconds, updated_at)
		SELECT user_id, day, ?, client_id, pages, seconds, updated_at FROM reading_activity WHERE user_id = ? AND book_uuid = ? AND true
		ON CONFLICT (user_id, day, book_uuid, client_id) DO UPDATE SET pages = pages + excluded.pages,
			seconds = seconds + excluded.seconds, updated_at = MAX(updated_at, excluded.updated_at)`),
	simpleUserBookTable("reading_events", `INSERT OR IGNORE INTO reading_events (user_id, book_uuid, kind, at)
		SELECT user_id, ?, kind, at FROM reading_events WHERE user_id = ? AND book_uuid = ?`),
	simpleUserBookTable("not_interested", `INSERT OR IGNORE INTO not_interested (user_id, book_uuid, created_at)
		SELECT user_id, ?, created_at FROM not_interested WHERE user_id = ? AND book_uuid = ?`),
	simpleUserBookTable("on_deck_dismissed", `INSERT OR IGNORE INTO on_deck_dismissed (user_id, book_uuid, created_at)
		SELECT user_id, ?, created_at FROM on_deck_dismissed WHERE user_id = ? AND book_uuid = ?`),
	// The newer rating wins.
	simpleUserBookTable("user_ratings", `INSERT INTO user_ratings (user_id, book_uuid, rating, updated_at)
		SELECT user_id, ?, rating, updated_at FROM user_ratings WHERE user_id = ? AND book_uuid = ? AND true
		ON CONFLICT (user_id, book_uuid) DO UPDATE SET rating = excluded.rating, updated_at = excluded.updated_at
		WHERE excluded.updated_at > user_ratings.updated_at`),
	simpleUserBookTable("mark_changes", `INSERT INTO mark_changes (user_id, book_uuid, field, changed_at)
		SELECT user_id, ?, field, changed_at FROM mark_changes WHERE user_id = ? AND book_uuid = ? AND true
		ON CONFLICT (user_id, book_uuid, field) DO UPDATE SET changed_at = MAX(mark_changes.changed_at, excluded.changed_at)`),
	// Only the user's own shelves: a book on someone else's shelf is theirs.
	{
		Name: "shelf_books",
		Move: func(tx *sql.Tx, userID int64, from, to string, _ bool) error {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO shelf_books (shelf_id, book_uuid, added_at, position)
				SELECT shelf_id, ?, added_at, position FROM shelf_books
				WHERE book_uuid = ? AND shelf_id IN (SELECT id FROM shelves WHERE owner_id = ?)`, to, from, userID); err != nil {
				return err
			}
			_, err := tx.Exec(`DELETE FROM shelf_books WHERE book_uuid = ? AND shelf_id IN (SELECT id FROM shelves WHERE owner_id = ?)`, from, userID)
			return err
		},
		Delete: func(tx *sql.Tx, userID int64, uuid string) error {
			_, err := tx.Exec(`DELETE FROM shelf_books WHERE book_uuid = ? AND shelf_id IN (SELECT id FROM shelves WHERE owner_id = ?)`, uuid, userID)
			return err
		},
	},
}

// notUserBookTables: app tables with a book_uuid column that aren't one
// user's reading data about a book, and why (TestUserBookTablesComplete).
var notUserBookTables = map[string]string{
	"book_digests":         "a cache of library files' KOReader digests, for everyone",
	"book_reports":         "a reader's report to the staff about the library's copy: server-local, follows merges (contributions.go)",
	"book_suggestions":     "a reader's suggested metadata for the staff: server-local, follows merges (contributions.go)",
	"not_duplicate_books":  "an editor's decision about library books",
	"notification_events":  "an event shared by its recipients; user_notifications is per user",
	"hardcover_books":      "a cache of Hardcover's books, for everyone",
	"hardcover_shared":     "Hardcover sharing choices: not exported (hardcoversync re-keys them itself)",
	"hardcover_unshared":   "Hardcover sharing choices: not exported (hardcoversync re-keys them itself)",
	"hardcover_sync":       "Hardcover's sync queue: rebuilt by a sync",
	"hardcover_user_books": "the user's Hardcover edition match: made again on the new server",
}

// moveUserBookData moves all of userID's data about one book from one uuid to
// another inside tx (see userBookTables), leaving none on from. skip names
// tables the caller has moved itself.
func moveUserBookData(tx *sql.Tx, userID int64, from, to string, exact bool, skip ...string) error {
	if from == to || from == "" || to == "" {
		return nil
	}
	for _, t := range userBookTables {
		if slices.Contains(skip, t.Name) {
			continue
		}
		if err := t.Move(tx, userID, from, to, exact); err != nil {
			return &userBookTableError{t.Name, err}
		}
	}
	return nil
}

// deleteUserBookData deletes all of userID's data about one book inside tx.
func deleteUserBookData(tx *sql.Tx, userID int64, uuid string) error {
	for _, t := range userBookTables {
		if err := t.Delete(tx, userID, uuid); err != nil {
			return &userBookTableError{t.Name, err}
		}
	}
	return nil
}

// usersWithBookData: the users with any data about uuid in userBookTables.
func usersWithBookData(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, uuid string) ([]int64, error) {
	rows, err := q.Query(`
		SELECT user_id FROM favorites WHERE book_uuid = ?1
		UNION SELECT user_id FROM reading_status WHERE book_uuid = ?1
		UNION SELECT user_id FROM user_ratings WHERE book_uuid = ?1
		UNION SELECT user_id FROM reading_progress WHERE book_uuid = ?1
		UNION SELECT user_id FROM bookmarks WHERE book_uuid = ?1
		UNION SELECT user_id FROM annotations WHERE book_uuid = ?1
		UNION SELECT user_id FROM reading_activity WHERE book_uuid = ?1
		UNION SELECT user_id FROM reading_events WHERE book_uuid = ?1
		UNION SELECT user_id FROM not_interested WHERE book_uuid = ?1
		UNION SELECT user_id FROM on_deck_dismissed WHERE book_uuid = ?1
		UNION SELECT user_id FROM mark_changes WHERE book_uuid = ?1
		UNION SELECT s.owner_id FROM shelf_books b JOIN shelves s ON s.id = b.shelf_id WHERE b.book_uuid = ?1 AND s.owner_id IS NOT NULL`, uuid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

type userBookTableError struct {
	table string
	err   error
}

func (e *userBookTableError) Error() string { return e.table + ": " + e.err.Error() }
func (e *userBookTableError) Unwrap() error { return e.err }
