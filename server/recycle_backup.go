package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
)

// backupBooksDB writes, at path, what a restore of these books needs from
// metadata.db (restoreBookRows, recycledBatchIdentities): every table but
// the full-text ones, with the books' own rows only in books and the tables
// keyed by book, and the rest (authors, tags, series, custom columns'
// values, …) whole, for the items they link to.
//
// It used to be a whole copy (VACUUM INTO), seconds on a large library,
// on every removal or merge, for rows of one or two books. Each table is
// created from the library's columns (CREATE TABLE … AS), without its
// constraints, with an index on id where it has one: only restores read
// it, by id and uuid.
func backupBooksDB(path string, ids []int64) (err error) {
	ctx := context.Background()
	conn, err := calibreDB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS bin`, path); err != nil {
		return err
	}
	defer func() {
		if _, derr := conn.ExecContext(ctx, `DETACH DATABASE bin`); derr != nil && err == nil {
			err = derr
		}
	}()
	// One sync, of the finished file, below: a backup cut short is
	// abandoned with its batch.
	for _, p := range []string{`PRAGMA bin.journal_mode = OFF`, `PRAGMA bin.synchronous = OFF`} {
		if _, err := conn.ExecContext(ctx, p); err != nil {
			return err
		}
	}

	rows, err := conn.QueryContext(ctx, `SELECT name, sql LIKE 'CREATE VIRTUAL%' FROM main.sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`)
	if err != nil {
		return err
	}
	var tables, virtual []string
	for rows.Next() {
		var name string
		var isVirtual bool
		if err := rows.Scan(&name, &isVirtual); err != nil {
			rows.Close()
			return err
		}
		if isVirtual {
			virtual = append(virtual, name)
		} else {
			tables = append(tables, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	in := placeholders(len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tx.Rollback()
		}
	}()
	for _, name := range tables {
		if shadowTable(name, virtual) {
			continue // a full-text table's storage: rebuilt by the library's own
		}
		cols, err := tableColumns(ctx, tx, "main", name)
		if err != nil {
			return fmt.Errorf("columns of %s: %w", name, err)
		}
		q := `CREATE TABLE bin.` + quoteIdent(name) + ` AS SELECT * FROM main.` + quoteIdent(name)
		var qargs []any
		switch {
		case name == "books":
			q += ` WHERE id IN (` + in + `)`
			qargs = args
		case slices.Contains(cols, "book"):
			q += ` WHERE book IN (` + in + `)`
			qargs = args
		}
		if _, err := tx.ExecContext(ctx, q, qargs...); err != nil {
			return fmt.Errorf("copy %s: %w", name, err)
		}
		if slices.Contains(cols, "id") {
			if _, err := tx.ExecContext(ctx, `CREATE INDEX bin.`+quoteIdent(name+"_bin_id")+` ON `+quoteIdent(name)+` (id)`); err != nil {
				return fmt.Errorf("index %s: %w", name, err)
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// shadowTable: whether name is where one of the virtual (full-text) tables
// keeps its data, as annotations_fts_data is annotations_fts's.
func shadowTable(name string, virtual []string) bool {
	for _, v := range virtual {
		if strings.HasPrefix(name, v+"_") {
			return true
		}
	}
	return false
}
