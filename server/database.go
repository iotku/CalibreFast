package main

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/opf"
)

var titleSortRE = regexp.MustCompile(`(?i)^(a|an|the)\s+`)

func titleSort(title string) string {
	title = strings.TrimSpace(title)

	m := titleSortRE.FindStringSubmatch(title)
	if m == nil {
		return title
	}

	article := strings.TrimSpace(m[1])
	rest := strings.TrimSpace(title[len(m[0]):])

	if rest == "" {
		return title
	}

	article = strings.ToUpper(article[:1]) + strings.ToLower(article[1:])

	return rest + ", " + article
}

// bookFileStem is what a book's files are called in its folder, without
// the extension; data.name in metadata.db.
func bookFileStem(title string) string { return sanitizePath(title) }

func calibreDateTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05.000000-07:00")
}

// insertBookIntoCalibreDB inserts a book and all its formats into metadata.db,
// following Calibre's schema exactly so the library remains Calibre-compatible.
func insertBookIntoCalibreDB(db *sql.DB, meta *UploadedBookMeta, formats []formatEntry) (bookID int64, bookUUID string, bookPath string, retErr error) {
	return insertBookTx(db, meta, formats, nil)
}

// insertBookTx is insertBookIntoCalibreDB, calling beforeCommit (if not nil)
// with the new book's id, uuid and path just before the commit: an error
// from it rolls the insert back.
func insertBookTx(db *sql.DB, meta *UploadedBookMeta, formats []formatEntry, beforeCommit func(tx *sql.Tx, bookID int64, bookUUID, bookPath string) error) (bookID int64, bookUUID string, bookPath string, retErr error) {
	meta.Subjects = opf.UniqueTags(meta.Subjects)
	tx, err := db.Begin()
	if err != nil {
		return 0, "", "", fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if retErr != nil {
			tx.Rollback()
		}
	}()

	bookUUID = uuid.New().String()
	now := calibreDateTime(time.Now())

	authorDir := sanitizePath(meta.Creators[0])
	titleDir := sanitizePath(meta.Title)

	// The book's author_sort is set once its authors are linked, below.
	authorSort := authorSortKey(meta.Creators[0])
	// The series as Calibre reads it from the file's OPF (opf.FillSeries,
	// tidied by SanitizeSeries). books.series_index is 1 when there's no
	// series, as in Calibre, and always a number: a string there breaks
	// reading the library.
	meta.FillSeries()
	seriesName, seriesIndex := opf.SanitizeSeries(meta.Series, meta.SeriesIndex)

	pubDate := normalizeDate(meta.Date)
	tSort := titleSort(meta.Title)

	res, err := tx.Exec(`
		INSERT INTO books (title, sort, author_sort, timestamp, pubdate, series_index, path, uuid, has_cover, last_modified)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		meta.Title,
		tSort,
		authorSort,
		now,
		pubDate,
		seriesIndex,
		"", // We need the bookID to create the full path, we update that later
		bookUUID,
		now,
	)
	if err != nil {
		retErr = fmt.Errorf("insert book: %w", err)
		return
	}
	bookID, err = res.LastInsertId()
	if err != nil {
		retErr = fmt.Errorf("last insert id: %w", err)
		return
	}

	// Update the bookPath now that we have the database incremented ID
	bookPath = authorDir + "/" + titleDir + " (" + strconv.Itoa(int(bookID)) + ")"
	res, err = tx.Exec(`UPDATE books SET path = ? WHERE id = ?`, bookPath, bookID)
	if err != nil {
		retErr = fmt.Errorf("update bookPath: %w", err)
		println("failed to update bookpath:", retErr)
		return
	}

	// Fetch the actual UUID stored in the database. In a Calibre database,
	// the `books_insert_trg` trigger overwrites the `uuid` column with `uuid4()`.
	err = tx.QueryRow(`SELECT uuid FROM books WHERE id = ?`, bookID).Scan(&bookUUID)
	if err != nil {
		retErr = fmt.Errorf("fetch book uuid: %w", err)
		return
	}

	if _, authorSort, err = linkBookAuthors(tx, bookID, meta.Creators); err != nil {
		retErr = err
		return
	}
	if _, err = tx.Exec(`UPDATE books SET author_sort = ? WHERE id = ?`, authorSort, bookID); err != nil {
		retErr = fmt.Errorf("set author_sort: %w", err)
		return
	}

	for _, f := range formats {
		if _, fErr := tx.Exec(`
			INSERT INTO data (book, format, uncompressed_size, name)
			VALUES (?, ?, ?, ?)`,
			bookID,
			strings.ToUpper(f.Ext),
			f.Size,
			// The name the file gets in the book's folder (addBookToLibrary):
			// Calibre finds a format's file as <path>/<name>.<format>.
			cmp.Or(f.Stem, bookFileStem(meta.Title)),
		); fErr != nil {
			retErr = fmt.Errorf("insert format %s: %w", f.Ext, fErr)
			return
		}
	}

	if meta.Publisher != "" {
		pubID, pErr := upsertSimpleEntity(tx, "publishers", meta.Publisher)
		if pErr != nil {
			retErr = fmt.Errorf("upsert publisher: %w", pErr)
			return
		}
		if _, pErr = tx.Exec(`INSERT OR IGNORE INTO books_publishers_link (book, publisher) VALUES (?, ?)`, bookID, pubID); pErr != nil {
			retErr = fmt.Errorf("link publisher: %w", pErr)
			return
		}
	}

	for _, tag := range meta.Subjects {
		tagID, tErr := upsertSimpleEntity(tx, "tags", tag)
		if tErr != nil {
			retErr = fmt.Errorf("upsert tag %q: %w", tag, tErr)
			return
		}
		if _, tErr = tx.Exec(`INSERT OR IGNORE INTO books_tags_link (book, tag) VALUES (?, ?)`, bookID, tagID); tErr != nil {
			retErr = fmt.Errorf("link tag: %w", tErr)
			return
		}
	}

	if seriesName != "" {
		seriesID, sErr := upsertSimpleEntity(tx, "series", seriesName)
		if sErr != nil {
			retErr = fmt.Errorf("upsert series: %w", sErr)
			return
		}
		if _, sErr = tx.Exec(`INSERT OR IGNORE INTO books_series_link (book, series) VALUES (?, ?)`, bookID, seriesID); sErr != nil {
			retErr = fmt.Errorf("link series: %w", sErr)
			return
		}
	}

	// Language and identifier are best-effort; don't abort the whole insert on failure.
	for i, lang := range opf.CleanLanguages(meta.Languages) {
		if langID, lErr := upsertLanguage(tx, lang); lErr == nil {
			tx.Exec(`INSERT OR IGNORE INTO books_languages_link (book, lang_code, item_order) VALUES (?, ?, ?)`, bookID, langID, i)
		}
	}
	for _, id := range meta.Identifiers {
		if id.Value == "" {
			continue
		}
		idType, idVal := parseIdentifier(id)
		if idType == "" {
			continue // kept in metadata.opf; Calibre's table needs a type
		}
		tx.Exec(`INSERT OR IGNORE INTO identifiers (book, type, val) VALUES (?, ?, ?)`, bookID, idType, idVal)
	}

	// The rating: as the editor set it, or the file's calibre:rating.
	meta.FillRating()
	if r := opf.CleanRating(meta.Rating); r > 0 {
		if err = setBookRating(tx, bookID, r); err != nil {
			retErr = fmt.Errorf("rating: %w", err)
			return
		}
	}

	if beforeCommit != nil {
		if err = beforeCommit(tx, bookID, bookUUID, bookPath); err != nil {
			retErr = err
			return
		}
	}
	if err = tx.Commit(); err != nil {
		retErr = fmt.Errorf("commit: %w", err)
		return
	}

	return bookID, bookUUID, bookPath, nil
}

// deleteBookFromCalibreDB is in recycle.go.

// linkBookAuthors links the book to creators, in that order, replacing its
// links: Calibre lists a book's authors by link id, so links are rewritten
// rather than kept, or a reorder would show the old order. It returns the
// linked author ids and the book's author_sort, each author's stored sort
// ("Last, First", or what was set in Calibre) joined with " & " in the same
// order as the names. Blank and repeated names are skipped.
func linkBookAuthors(tx *sql.Tx, bookID int64, creators []string) ([]int64, string, error) {
	if _, err := tx.Exec(`DELETE FROM books_authors_link WHERE book = ?`, bookID); err != nil {
		return nil, "", fmt.Errorf("clear author links: %w", err)
	}
	var ids []int64
	var sorts []string
	seen := map[int64]bool{}
	for _, c := range creators {
		name := strings.TrimSpace(c)
		if name == "" {
			continue
		}
		id, err := upsertAuthor(tx, name)
		if err != nil {
			return nil, "", fmt.Errorf("upsert author %q: %w", name, err)
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if _, err = tx.Exec(`INSERT INTO books_authors_link (book, author) VALUES (?, ?)`, bookID, id); err != nil {
			return nil, "", fmt.Errorf("link author: %w", err)
		}
		var sort sql.NullString
		if err = tx.QueryRow(`SELECT sort FROM authors WHERE id = ?`, id).Scan(&sort); err != nil {
			return nil, "", fmt.Errorf("author sort %q: %w", name, err)
		}
		if s := strings.TrimSpace(sort.String); s != "" {
			sorts = append(sorts, s)
		} else {
			sorts = append(sorts, authorSortKey(name))
		}
		ids = append(ids, id)
	}
	return ids, strings.Join(sorts, " & "), nil
}

// updateBookInCalibreDB updates a book's metadata in the Calibre database and its on-disk metadata.opf.
// It ensures strict Calibre database compatibility, including cleaning up orphaned authors, tags,
// publishers, and languages when the edited book was the only book linked to them.
func updateBookInCalibreDB(db *sql.DB, baseDir string, bookUUID string, meta *OPFMetadata) (string, error) {
	path, _, err := updateBookIfUnchanged(db, baseDir, bookUUID, meta, "")
	return path, err
}

// errChangedElsewhere: the book's last_modified isn't the one the change
// was made against, so something else changed it meanwhile.
var errChangedElsewhere = errors.New("the book was changed elsewhere since this edit was made; nothing was written")

// bookModified is a book's last_modified, as stored (text, as Calibre
// writes it), "" if there's no such book.
func bookModified(q interface {
	QueryRow(string, ...any) *sql.Row
}, uuid string) (string, error) {
	var m sql.NullString
	err := q.QueryRow(`SELECT CAST(last_modified AS TEXT) FROM books WHERE uuid = ?`, uuid).Scan(&m)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return m.String, err
}

// updateBookIfUnchanged is updateBookInCalibreDB, written only if the
// book's last_modified is still expect ("": whatever it is), in the same
// transaction as the write: errChangedElsewhere if not. It answers the
// book's path and its new last_modified.
func updateBookIfUnchanged(db *sql.DB, baseDir string, bookUUID string, meta *OPFMetadata, expect string) (string, string, error) {
	var bookID int64
	var bookPath string
	where, args := bookWhere(bookUUID) // by id where known: by uuid it reads the whole table
	err := db.QueryRow(`SELECT b.id, b.path FROM books b WHERE `+where, args...).Scan(&bookID, &bookPath)
	if errors.Is(err, sql.ErrNoRows) && len(args) > 1 { // a hint gone stale
		err = db.QueryRow(`SELECT id, path FROM books WHERE uuid = ?`, bookUUID).Scan(&bookID, &bookPath)
	}
	if err != nil {
		return "", "", fmt.Errorf("book with uuid %s not found: %w", bookUUID, err)
	}

	// Checked before anything is written.
	if _, _, err := opf.CleanSeries(meta.Series, meta.SeriesIndex); meta.SeriesSet && err != nil {
		return "", "", err
	}

	tx, err := db.Begin()
	if err != nil {
		return "", "", fmt.Errorf("begin tx: %w", err)
	}
	up, err := updateBookTx(tx, bookID, bookUUID, meta, expect)
	if err != nil {
		tx.Rollback()
		return "", "", err
	}
	if err = tx.Commit(); err != nil {
		return "", "", fmt.Errorf("commit: %w", err)
	}

	// 8. Update metadata.opf on disk
	if baseDir != "" && bookPath != "" {
		if err := up.writeOPF(filepath.Join(baseDir, bookPath, "metadata.opf"), bookUUID, meta); err != nil {
			// metadata.db has the change. Listed as dirty, the editor starts
			// from metadata.db instead of the old OPF (foreign_writes.go), so
			// the next save doesn't undo this one, and Calibre rewrites the
			// file when it next runs.
			_, dErr := db.Exec(`INSERT OR IGNORE INTO metadata_dirtied (book) VALUES (?)`, bookID)
			slog.Error("edit: saved in metadata.db, but metadata.opf couldn't be written", "uuid", logsafe.Text(bookUUID), "err", logsafe.Text(err), "dirtied_err", logsafe.Text(dErr))
		}
	}

	uuidPathIndex.Store(bookUUID, bookPath)

	return bookPath, up.modified, nil
}

// bookUpdate is what updateBookTx wrote, for metadata.opf.
type bookUpdate struct {
	modified      string // the book's last_modified as stored
	editedIDs     []opf.Identifier
	customWritten map[string]opf.CustomValue
	customCols    []customColumn
}

// updateBookTx is updateBookIfUnchanged's writes to metadata.db, in tx:
// nothing is committed, and metadata.opf is left to writeOPF. An import
// (addBook) runs it in the transaction that adds the book, so the add is
// one commit.
func updateBookTx(tx *sql.Tx, bookID int64, bookUUID string, meta *OPFMetadata, expect string) (up bookUpdate, err error) {
	meta.Subjects = opf.UniqueTags(meta.Subjects)
	seriesName, seriesIndex, err := opf.CleanSeries(meta.Series, meta.SeriesIndex)
	if meta.SeriesSet && err != nil {
		return up, err
	}
	err = nil

	now := calibreDateTime(time.Now())
	tSort := titleSort(meta.Title)
	if meta.Title == "" {
		meta.Title = "Unknown"
		tSort = "Unknown"
	}
	// The sorts as stored: Calibre lets them be set by hand (a title sort
	// like "Hobbit, The", a book's own author sort), so they're recomputed
	// only when the title or the authors change, never by a save that
	// changed something else.
	var oldTitle, oldSort, oldAuthorSort sql.NullString
	if err = tx.QueryRow(`SELECT title, sort, author_sort FROM books WHERE id = ?`, bookID).Scan(&oldTitle, &oldSort, &oldAuthorSort); err != nil {
		return up, fmt.Errorf("fetch current sorts: %w", err)
	}
	if oldTitle.String == meta.Title && oldSort.Valid && oldSort.String != "" {
		tSort = oldSort.String
	}

	// Authors first: books.author_sort is built from the linked authors, in
	// the order they're linked, so the two always agree.
	var oldAuthorIDs []int64
	rows, err := tx.Query(`SELECT author FROM books_authors_link WHERE book = ? ORDER BY id`, bookID)
	if err != nil {
		return up, fmt.Errorf("fetch current authors: %w", err)
	}
	for rows.Next() {
		var aID int64
		if err := rows.Scan(&aID); err == nil {
			oldAuthorIDs = append(oldAuthorIDs, aID)
		}
	}
	rows.Close()

	newAuthorIDs, authorSort, err := linkBookAuthors(tx, bookID, meta.Creators)
	if err != nil {
		return up, err
	}
	newAuthorIDMap := make(map[int64]bool, len(newAuthorIDs))
	for _, id := range newAuthorIDs {
		newAuthorIDMap[id] = true
	}
	if authorSort == "" {
		authorSort = "Unknown"
	}
	if slices.Equal(oldAuthorIDs, newAuthorIDs) && oldAuthorSort.Valid && oldAuthorSort.String != "" {
		authorSort = oldAuthorSort.String
	}

	// metadata.opf may keep a date as written ("Spring 1987"); metadata.db
	// only ever gets one Calibre can parse (normalizeDate).
	pubDate := normalizeDate(meta.Date)

	// 1. Update books table
	var res sql.Result
	res, err = tx.Exec(`
		UPDATE books SET
			title = ?,
			sort = ?,
			author_sort = ?,
			pubdate = ?,
			last_modified = ?
		WHERE id = ? AND (? = '' OR CAST(last_modified AS TEXT) = ?)`,
		meta.Title,
		tSort,
		authorSort,
		pubDate,
		now,
		bookID,
		expect, expect,
	)
	if err == nil && expect != "" {
		// Not this one's last_modified: changed meanwhile. All undone.
		if n, rErr := res.RowsAffected(); rErr != nil || n != 1 {
			err = errChangedElsewhere
			return up, err
		}
	}
	if err != nil {
		return up, fmt.Errorf("update books table: %w", err)
	}

	// 2. Update comments (description)
	_, err = tx.Exec(`DELETE FROM comments WHERE book = ?`, bookID)
	if err != nil {
		return up, fmt.Errorf("delete comments: %w", err)
	}
	if strings.TrimSpace(meta.Description) != "" {
		_, err = tx.Exec(`INSERT INTO comments (book, text) VALUES (?, ?)`, bookID, meta.Description)
		if err != nil {
			return up, fmt.Errorf("insert comments: %w", err)
		}
	}

	// 3. Authors no longer on the book (linked above)
	for _, oldID := range oldAuthorIDs {
		if !newAuthorIDMap[oldID] {
			// Clean up orphan author ONLY if this book was the only book linked to that author
			var count int
			if cErr := tx.QueryRow(`SELECT COUNT(*) FROM books_authors_link WHERE author = ?`, oldID).Scan(&count); cErr == nil && count == 0 {
				if _, delErr := tx.Exec(`DELETE FROM authors WHERE id = ?`, oldID); delErr != nil {
					return up, fmt.Errorf("clean up orphan author %d: %w", oldID, delErr)
				}
			}
		}
	}

	// 4. Tags and books_tags_link
	var oldTagIDs []int64
	rows, err = tx.Query(`SELECT tag FROM books_tags_link WHERE book = ?`, bookID)
	if err != nil {
		return up, fmt.Errorf("fetch current tags: %w", err)
	}
	for rows.Next() {
		var tID int64
		if err := rows.Scan(&tID); err == nil {
			oldTagIDs = append(oldTagIDs, tID)
		}
	}
	rows.Close()

	newTagIDMap := make(map[int64]bool)
	for _, tagName := range meta.Subjects {
		trimmed := strings.TrimSpace(tagName)
		if trimmed == "" {
			continue
		}
		tID, tErr := upsertSimpleEntity(tx, "tags", trimmed)
		if tErr != nil {
			return up, fmt.Errorf("upsert tag %q: %w", trimmed, tErr)
		}
		newTagIDMap[tID] = true
		if _, tErr = tx.Exec(`INSERT OR IGNORE INTO books_tags_link (book, tag) VALUES (?, ?)`, bookID, tID); tErr != nil {
			return up, fmt.Errorf("link tag: %w", tErr)
		}
	}

	for _, oldID := range oldTagIDs {
		if !newTagIDMap[oldID] {
			if _, dErr := tx.Exec(`DELETE FROM books_tags_link WHERE book = ? AND tag = ?`, bookID, oldID); dErr != nil {
				return up, fmt.Errorf("unlink tag %d: %w", oldID, dErr)
			}
			var count int
			if cErr := tx.QueryRow(`SELECT COUNT(*) FROM books_tags_link WHERE tag = ?`, oldID).Scan(&count); cErr == nil && count == 0 {
				if _, delErr := tx.Exec(`DELETE FROM tags WHERE id = ?`, oldID); delErr != nil {
					return up, fmt.Errorf("clean up orphan tag %d: %w", oldID, delErr)
				}
			}
		}
	}

	// 5. Publishers and books_publishers_link
	var oldPubIDs []int64
	rows, err = tx.Query(`SELECT publisher FROM books_publishers_link WHERE book = ?`, bookID)
	if err != nil {
		return up, fmt.Errorf("fetch current publishers: %w", err)
	}
	for rows.Next() {
		var pID int64
		if err := rows.Scan(&pID); err == nil {
			oldPubIDs = append(oldPubIDs, pID)
		}
	}
	rows.Close()

	var newPubID int64
	pubTrimmed := strings.TrimSpace(meta.Publisher)
	if pubTrimmed != "" {
		newPubID, err = upsertSimpleEntity(tx, "publishers", pubTrimmed)
		if err != nil {
			return up, fmt.Errorf("upsert publisher %q: %w", pubTrimmed, err)
		}
	}

	// The old link goes before the new one is made: Calibre's
	// books_publishers_link is UNIQUE(book), so while it's there the new
	// link would be ignored, and the book left with no publisher.
	for _, oldID := range oldPubIDs {
		if oldID != newPubID {
			if _, dErr := tx.Exec(`DELETE FROM books_publishers_link WHERE book = ? AND publisher = ?`, bookID, oldID); dErr != nil {
				return up, fmt.Errorf("unlink publisher %d: %w", oldID, dErr)
			}
			var count int
			if cErr := tx.QueryRow(`SELECT COUNT(*) FROM books_publishers_link WHERE publisher = ?`, oldID).Scan(&count); cErr == nil && count == 0 {
				if _, delErr := tx.Exec(`DELETE FROM publishers WHERE id = ?`, oldID); delErr != nil {
					return up, fmt.Errorf("clean up orphan publisher %d: %w", oldID, delErr)
				}
			}
		}
	}
	if newPubID != 0 {
		if _, err = tx.Exec(`INSERT OR IGNORE INTO books_publishers_link (book, publisher) VALUES (?, ?)`, bookID, newPubID); err != nil {
			return up, fmt.Errorf("link publisher: %w", err)
		}
	}

	// 6. Languages and books_languages_link
	var oldLangIDs []int64
	rows, err = tx.Query(`SELECT lang_code FROM books_languages_link WHERE book = ?`, bookID)
	if err != nil {
		return up, fmt.Errorf("fetch current languages: %w", err)
	}
	for rows.Next() {
		var lID int64
		if err := rows.Scan(&lID); err == nil {
			oldLangIDs = append(oldLangIDs, lID)
		}
	}
	rows.Close()

	// A book can have several languages; keep all of them, in order.
	keepLang := map[int64]bool{}
	for i, lang := range opf.CleanLanguages(meta.Languages) {
		langID, lErr := upsertLanguage(tx, lang)
		if lErr != nil {
			return up, fmt.Errorf("upsert language %q: %w", lang, lErr)
		}
		keepLang[langID] = true
		if _, lErr = tx.Exec(`
			INSERT INTO books_languages_link (book, lang_code, item_order) VALUES (?, ?, ?)
			ON CONFLICT(book, lang_code) DO UPDATE SET item_order = excluded.item_order`,
			bookID, langID, i); lErr != nil {
			return up, fmt.Errorf("link language %q: %w", lang, lErr)
		}
	}

	for _, oldID := range oldLangIDs {
		if !keepLang[oldID] {
			tx.Exec(`DELETE FROM books_languages_link WHERE book = ? AND lang_code = ?`, bookID, oldID)
			var count int
			if cErr := tx.QueryRow(`SELECT COUNT(*) FROM books_languages_link WHERE lang_code = ?`, oldID).Scan(&count); cErr == nil && count == 0 {
				tx.Exec(`DELETE FROM languages WHERE id = ?`, oldID)
			}
		}
	}

	// 7. Identifiers. Library identifiers (calibre, uuid) aren't edited: the
	// book's rows stay, and any in meta are ignored.
	_, editedIDs := opf.SplitLibraryIdentifiers(meta.Identifiers)
	if _, err = tx.Exec(`DELETE FROM identifiers WHERE book = ? AND lower(type) NOT IN ('calibre', 'uuid')`, bookID); err != nil {
		return up, fmt.Errorf("delete old identifiers: %w", err)
	}
	// Calibre's identifiers table needs a type and holds one value per type,
	// so scheme-less (or duplicate-type) identifiers can't live there; they are
	// still written to metadata.opf below, which is the source of truth.
	for _, id := range editedIDs {
		if strings.TrimSpace(id.Value) == "" {
			continue
		}
		idType, idVal := parseIdentifier(id)
		if idType != "" && idVal != "" {
			if _, err = tx.Exec(`INSERT OR IGNORE INTO identifiers (book, type, val) VALUES (?, ?, ?)`, bookID, idType, idVal); err != nil {
				return up, fmt.Errorf("insert identifier %s=%s: %w", idType, idVal, err)
			}
		}
	}

	// The series, when the editor sent one (series.go); otherwise the book's
	// stays as it is.
	if meta.SeriesSet {
		if err = setBookSeries(tx, bookID, seriesName, seriesIndex); err != nil {
			return up, fmt.Errorf("series: %w", err)
		}
	}

	// The rating, when the editor sent one; otherwise the book's stays.
	if meta.RatingSet {
		if err = setBookRating(tx, bookID, opf.CleanRating(meta.Rating)); err != nil {
			return up, fmt.Errorf("rating: %w", err)
		}
	}

	// The custom columns the editor sent (custom_columns.go); the others
	// stay as they are.
	var customWritten map[string]opf.CustomValue
	var customCols []customColumn
	if customWritten, customCols, err = writeBookCustom(tx, bookID, meta.Custom); err != nil {
		return up, err
	}

	// As stored, to check the next change against. By id: metadata.db has
	// no index on books.uuid, so by uuid it reads the whole table.
	if err = tx.QueryRow(`SELECT CAST(last_modified AS TEXT) FROM books WHERE id = ?`, bookID).Scan(&up.modified); err != nil {
		return up, fmt.Errorf("read last_modified: %w", err)
	}
	up.editedIDs, up.customWritten, up.customCols = editedIDs, customWritten, customCols
	return up, nil
}

// writeOPF brings the metadata.opf at opfPath in line with meta, as
// updateBookTx wrote it to metadata.db.
func (up bookUpdate) writeOPF(opfPath, bookUUID string, meta *OPFMetadata) error {
	editedIDs, customCols, customWritten := up.editedIDs, up.customCols, up.customWritten
	existingOPF, lErr := opf.Load(opfPath)
	if lErr != nil || existingOPF == nil {
		existingOPF = &OPF{
			Metadata: *meta,
		}
		existingOPF.Metadata.Identifiers = editedIDs
		if meta.SeriesSet {
			existingOPF.Metadata.SyncSeriesMeta()
		}
		if meta.RatingSet {
			existingOPF.Metadata.SyncRatingMeta()
		}
	} else {
		if meta.RatingSet {
			existingOPF.Metadata.Rating = meta.Rating
			existingOPF.Metadata.SyncRatingMeta()
		}
		if meta.SeriesSet {
			existingOPF.Metadata.Series, existingOPF.Metadata.SeriesIndex = meta.Series, meta.SeriesIndex
			existingOPF.Metadata.SyncSeriesMeta()
		}
		existingOPF.Metadata.Title = meta.Title
		existingOPF.Metadata.Creators = meta.Creators
		existingOPF.Metadata.Publisher = meta.Publisher
		existingOPF.Metadata.Date = meta.Date
		existingOPF.Metadata.Languages = meta.Languages
		existingOPF.Metadata.Subjects = meta.Subjects
		existingOPF.Metadata.Description = meta.Description
		// The OPF's library identifiers stay as they were (ids too), first.
		libraryIDs, _ := opf.SplitLibraryIdentifiers(existingOPF.Metadata.Identifiers)
		existingOPF.Metadata.Identifiers = append(libraryIDs, editedIDs...)
	}
	syncCustomOPF(&existingOPF.Metadata, customCols, customWritten)
	return opf.Write(existingOPF, opfPath, bookUUID)
}
