package main

import (
	"slices"
	"testing"
)

// Every app table with a book_uuid column is either one user's data about a
// book (userBookTables: moved and deleted with it) or listed as not.
func TestUserBookTablesComplete(t *testing.T) {
	setupTestAppDB(t)
	rows, err := appDB.Query(`SELECT m.name FROM sqlite_master m, pragma_table_info(m.name) c
		WHERE m.type = 'table' AND c.name = 'book_uuid' ORDER BY m.name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, tb := range userBookTables {
		listed[tb.Name] = true
		if !slices.Contains(names, tb.Name) {
			t.Errorf("userBookTables names %s, which has no book_uuid column", tb.Name)
		}
	}
	for _, n := range names {
		if _, not := notUserBookTables[n]; !listed[n] && !not {
			t.Errorf("table %s has a book_uuid column: add it to userBookTables (user_books.go), or to notUserBookTables with why", n)
		}
	}
}

// userBookFixture: user uid's data about uuid in every userBookTable, with
// timestamps at `at`.
func userBookFixture(t *testing.T, uid int64, uuid, client string, at int64) {
	t.Helper()
	var shelf int64
	if err := appDB.QueryRow(`SELECT id FROM shelves WHERE owner_id = ?`, uid).Scan(&shelf); err != nil {
		res, err := appDB.Exec(`INSERT INTO shelves (owner_id, name, created_at, updated_at) VALUES (?, 'Mine', 0, 0)`, uid)
		if err != nil {
			t.Fatal(err)
		}
		shelf, _ = res.LastInsertId()
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO favorites (user_id, book_uuid, created_at, position) VALUES (?, ?, ?, 3)`, []any{uid, uuid, at}},
		{`INSERT INTO reading_status (user_id, book_uuid, status, source, updated_at, position) VALUES (?, ?, 'finished', 'manual', ?, 2)`, []any{uid, uuid, at}},
		{`INSERT INTO user_ratings (user_id, book_uuid, rating, updated_at) VALUES (?, ?, 7, ?)`, []any{uid, uuid, at}},
		{`INSERT INTO reading_progress (user_id, book_uuid, format, position, percent, updated_at) VALUES (?, ?, 'epub', 'epubcfi(/6/4)', 0.5, ?)`, []any{uid, uuid, at}},
		{`INSERT INTO bookmarks (user_id, book_uuid, client_id, format, position, created_at) VALUES (?, ?, ?, 'epub', 'epubcfi(/6/2)', ?)`, []any{uid, uuid, "bm-" + client, at}},
		{`INSERT INTO annotations (user_id, book_uuid, client_id, format, anchor, text, created_at, updated_at) VALUES (?, ?, ?, 'epub', 'epubcfi(/6/2,/1:0,/1:4)', 'words', ?, ?)`, []any{uid, uuid, "an-" + client, at, at}},
		{`INSERT INTO reading_activity (user_id, day, book_uuid, client_id, pages, seconds, updated_at) VALUES (?, '2026-01-02', ?, 'web', 10, 600, ?)`, []any{uid, uuid, at}},
		{`INSERT INTO reading_events (user_id, book_uuid, kind, at) VALUES (?, ?, 'finished', ?)`, []any{uid, uuid, at}},
		{`INSERT INTO not_interested (user_id, book_uuid, created_at) VALUES (?, ?, ?)`, []any{uid, uuid, at}},
		{`INSERT INTO on_deck_dismissed (user_id, book_uuid, created_at) VALUES (?, ?, ?)`, []any{uid, uuid, at}},
		{`INSERT INTO mark_changes (user_id, book_uuid, field, changed_at) VALUES (?, ?, 'status', ?)`, []any{uid, uuid, at}},
		{`INSERT INTO shelf_books (shelf_id, book_uuid, added_at, position) VALUES (?, ?, ?, 4)`, []any{shelf, uuid, at}},
	} {
		if _, err := appDB.Exec(q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
}

// userBookCounts: how many rows user uid has about uuid, per table.
func userBookCounts(t *testing.T, uid int64, uuid string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, tb := range userBookTables {
		q := `SELECT COUNT(*) FROM ` + quoteIdent(tb.Name) + ` WHERE user_id = ? AND book_uuid = ?`
		args := []any{uid, uuid}
		if tb.Name == "shelf_books" {
			q = `SELECT COUNT(*) FROM shelf_books WHERE book_uuid = ? AND shelf_id IN (SELECT id FROM shelves WHERE owner_id = ?)`
			args = []any{uuid, uid}
		}
		var n int
		if err := appDB.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[tb.Name] = n
	}
	return out
}

func makeUsers(t *testing.T, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		if _, err := appDB.Exec(`INSERT INTO users (id, username, created_at) VALUES (?, ?, 0)`, id, "u"+itoa(id)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMoveUserBookData(t *testing.T) {
	setupTestAppDB(t)
	makeUsers(t, 1, 2)
	userBookFixture(t, 1, "old", "a", 100)
	userBookFixture(t, 2, "old", "b", 100) // someone else's: stays

	tx, err := appDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := moveUserBookData(tx, 1, "old", "new", false); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for table, n := range userBookCounts(t, 1, "old") {
		if n != 0 {
			t.Errorf("%s: %d rows left on the old uuid", table, n)
		}
	}
	for table, n := range userBookCounts(t, 1, "new") {
		if n != 1 {
			t.Errorf("%s: %d rows on the new uuid, want 1", table, n)
		}
	}
	for table, n := range userBookCounts(t, 2, "old") {
		if n != 1 {
			t.Errorf("another user's %s moved too (%d left)", table, n)
		}
	}
	// Not the same file: the position goes, the percentage stays.
	var pos string
	var pct float64
	if err := appDB.QueryRow(`SELECT position, percent FROM reading_progress WHERE user_id = 1 AND book_uuid = 'new'`).Scan(&pos, &pct); err != nil {
		t.Fatal(err)
	}
	if pos != "" || pct != 0.5 {
		t.Errorf("progress after an inexact move: %q %v", pos, pct)
	}
	// Order travels with the rows.
	var favPos, statusPos, shelfPos int
	if err := appDB.QueryRow(`SELECT f.position, s.position, b.position FROM favorites f, reading_status s, shelf_books b
		WHERE f.user_id = 1 AND f.book_uuid = 'new' AND s.user_id = 1 AND s.book_uuid = 'new' AND b.book_uuid = 'new'`).Scan(&favPos, &statusPos, &shelfPos); err != nil {
		t.Fatal(err)
	}
	if favPos != 3 || statusPos != 2 || shelfPos != 4 {
		t.Errorf("positions after the move: %d %d %d", favPos, statusPos, shelfPos)
	}

	// An exact move keeps the position; a newer status on the target wins.
	userBookFixture(t, 1, "src", "c", 50)
	if _, err := appDB.Exec(`UPDATE reading_status SET status = 'reading', updated_at = 500 WHERE user_id = 1 AND book_uuid = 'new'`); err != nil {
		t.Fatal(err)
	}
	if _, err := appDB.Exec(`DELETE FROM reading_progress WHERE user_id = 1 AND book_uuid = 'new'`); err != nil {
		t.Fatal(err)
	}
	tx, _ = appDB.Begin()
	if err := moveUserBookData(tx, 1, "src", "new", true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if s, _ := readStatus(1, "new"); s != "reading" {
		t.Errorf("the newer status on the target was overwritten: %q", s)
	}
	if err := appDB.QueryRow(`SELECT position FROM reading_progress WHERE user_id = 1 AND book_uuid = 'new'`).Scan(&pos); err != nil || pos != "epubcfi(/6/4)" {
		t.Errorf("exact move: position %q, %v", pos, err)
	}
	var pages int
	if err := appDB.QueryRow(`SELECT pages FROM reading_activity WHERE user_id = 1 AND book_uuid = 'new'`).Scan(&pages); err != nil || pages != 20 {
		t.Errorf("activity on the same day adds up: %d, %v", pages, err)
	}

	tx, _ = appDB.Begin()
	if err := deleteUserBookData(tx, 1, "new"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for table, n := range userBookCounts(t, 1, "new") {
		if n != 0 {
			t.Errorf("%s: %d rows left after delete", table, n)
		}
	}
	if n := userBookCounts(t, 2, "old")["favorites"]; n != 1 {
		t.Error("delete reached another user")
	}
}

// When a book replaces a placeholder, all its readers' data follows it, not
// only a Saved (data brought from another server can sit on a placeholder).
func TestPlaceholderReplacedMovesAllData(t *testing.T) {
	u, books := setupLibraryAndUser(t, 1)
	if _, err := appDB.Exec(`UPDATE users SET username = 'first' WHERE id = ?`, u.ID); err != nil { // mergeTestPlaceholder's user 7 is "reader"
		t.Fatal(err)
	}
	p := mergeTestPlaceholder(t, messiahMeta()) // user 7 saved it
	makeUsers(t, 8)
	userBookFixture(t, 8, p.UUID, "x", 100) // user 8 finished it, elsewhere
	if _, err := appDB.Exec(`INSERT INTO reading_progress (user_id, book_uuid, format, position, percent, updated_at) VALUES (7, ?, 'epub', 'cfi', 0.25, 9)`, p.UUID); err != nil {
		t.Fatal(err)
	}
	if err := removePlaceholder(p.UUID, books[0], whyEdited, nil); err != nil {
		t.Fatal(err)
	}
	for table, n := range userBookCounts(t, 8, p.UUID) {
		if n != 0 {
			t.Errorf("user 8: %s still on the placeholder (%d)", table, n)
		}
	}
	for table, n := range userBookCounts(t, 8, books[0]) {
		if n != 1 {
			t.Errorf("user 8: %s on the book: %d, want 1", table, n)
		}
	}
	var pct float64
	if err := appDB.QueryRow(`SELECT percent FROM reading_progress WHERE user_id = 7 AND book_uuid = ?`, books[0]).Scan(&pct); err != nil || pct != 0.25 {
		t.Errorf("the saver's progress didn't follow: %v %v", pct, err)
	}
	if s, _ := readStatus(7, books[0]); s != "wanted" {
		t.Errorf("the saver's Saved: %q", s)
	}
}
