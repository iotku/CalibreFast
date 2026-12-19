package main

// Duplicate checks, before a book is added to the library (uploads and the
// import queue) and for the metadata editor's warning.
//
// The library is searched for books with the same main title (case aside,
// before a ":"; title_match.go). One with the same authors too, and no
// other subtitle or edition (a second edition isn't the first's duplicate),
// is a likely duplicate. Otherwise a book is a duplicate only if it holds a
// file identical (SHA-256) to one of the book's: two books can share a
// title. A likely duplicate can still be
// added if the admin says so (override); a file the library already holds,
// byte for byte, can't be added again.

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/iotku/CalibreFast/pkg/filehash"
	"github.com/iotku/CalibreFast/pkg/isbn"
)

// dupFile is one of the files of the book being checked.
type dupFile struct {
	Path   string // where it is now
	Format string // "epub", "pdf", … (lower case)
}

// duplicateBook is a library book that looks like the one being checked
// (TS: DuplicateBook in web/types.ts).
type duplicateBook struct {
	UUID    string   `json:"uuid"`
	Title   string   `json:"title"`
	Authors []string `json:"authors"`
	// SameAuthors: same title (title_match.go: sameBook) and authors. SameFile: it holds a file
	// identical to one of the checked book's. SameISBN: it has one of the
	// ISBNs asked about (findDuplicatesISBN).
	SameAuthors bool `json:"same_authors"`
	SameFile    bool `json:"same_file"`
	SameISBN    bool `json:"same_isbn,omitempty"`
	// SameFiles: which of the checked book's files (by base name) are
	// identical to one of this book's.
	SameFiles []string `json:"same_files,omitempty"`
	// Formats: the book's, upper case ("EPUB"), for comparing.
	Formats []string `json:"formats,omitempty"`
}

// duplicateCheck is what findDuplicates found (TS: DuplicateCheck).
type duplicateCheck struct {
	Books []duplicateBook `json:"books"`
}

func (c *duplicateCheck) found() bool { return c != nil && len(c.Books) > 0 }

// SameFile reports whether the library already holds one of the files:
// then no override adds the book.
func (c *duplicateCheck) SameFile() bool {
	if c == nil {
		return false
	}
	for _, b := range c.Books {
		if b.SameFile {
			return true
		}
	}
	return false
}

// blocks reports whether the check stops the book being added.
func (c *duplicateCheck) blocks(override bool) bool {
	return c.found() && (!override || c.SameFile())
}

// duplicateError is what adding a book that blocks answers.
type duplicateError struct{ check *duplicateCheck }

func (e *duplicateError) Error() string {
	b := e.check.Books[0]
	if e.check.SameFile() {
		for _, d := range e.check.Books {
			if d.SameFile {
				b = d
				break
			}
		}
		return fmt.Sprintf("the library already has this file: %q (%s)", b.Title, strings.Join(b.Authors, " & "))
	}
	return fmt.Sprintf("possibly already in the library: %q (%s)", b.Title, strings.Join(b.Authors, " & "))
}

// normName is a title or author name for comparing: case and runs of
// spaces don't count.
func normName(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

func sameNames(a, b []string) bool {
	set := map[string]bool{}
	for _, n := range a {
		if n = normName(n); n != "" {
			set[n] = true
		}
	}
	seen := map[string]bool{}
	for _, n := range b {
		if n = normName(n); n != "" {
			if !set[n] {
				return false
			}
			seen[n] = true
		}
	}
	return len(seen) == len(set)
}

// findDuplicates looks in the library for books like one with this title,
// these authors and these files. The book with uuid exclude (itself, when it
// is in the library) is left out.
func findDuplicates(db *sql.DB, libDir, title string, authors []string, files []dupFile, exclude string) (*duplicateCheck, error) {
	return findDuplicatesISBN(db, libDir, title, authors, files, exclude, nil)
}

// findDuplicatesISBN is findDuplicates that also looks at the books with
// one of these ISBNs (any form: isbn.Normalize), whatever their titles.
func findDuplicatesISBN(db *sql.DB, libDir, title string, authors []string, files []dupFile, exclude string, isbns []string) (*duplicateCheck, error) {
	return findDuplicatesAmong(db, libDir, title, authors, files, exclude, isbns, nil)
}

// findDuplicatesAmong is findDuplicatesISBN among the books with these ids
// only (all of them when among is nil).
func findDuplicatesAmong(db *sql.DB, libDir, title string, authors []string, files []dupFile, exclude string, isbns []string, among []int64) (*duplicateCheck, error) {
	check := &duplicateCheck{Books: []duplicateBook{}}
	if among != nil && len(among) == 0 {
		return check, nil
	}
	title = strings.Join(strings.Fields(title), " ")
	if db == nil {
		return check, nil
	}
	type candidate struct {
		id                int64
		uuid, title, path string
		sameTitle         bool
		sameISBN          bool
	}
	var cands []*candidate
	byID := map[int64]*candidate{}
	want := splitTitle(title)
	// sameTitle: a title query's row is one only if its main title is the
	// same (its file may still be identical); sameBook says if it's the
	// same book's title (title_match.go).
	query := func(sameTitle bool, q string, args ...any) error {
		rows, err := db.Query(q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.id, &c.uuid, &c.title, &c.path); err != nil {
				return err
			}
			var parts titleParts
			if sameTitle {
				if parts = splitTitle(c.title); parts.main != want.main {
					continue
				}
			}
			p := byID[c.id]
			if p == nil {
				p = &c
				byID[c.id] = p
				cands = append(cands, p)
			}
			if sameTitle {
				p.sameTitle = parts.sameBook(want)
			} else {
				p.sameISBN = true
			}
		}
		return rows.Err()
	}
	if like := likeTitlePattern(want); like != "" {
		// LIKE: case aside (ASCII letters only, as Calibre's own title
		// column); the rows are narrowed to the same main title above.
		q, args := `SELECT id, COALESCE(uuid, ''), title, path FROM books WHERE title LIKE ? AND COALESCE(uuid, '') != ?`, []any{like, exclude}
		if among != nil {
			q += ` AND id IN (` + placeholders(len(among)) + `)`
			for _, id := range among {
				args = append(args, id)
			}
		}
		if err := query(true, q, args...); err != nil {
			return nil, err
		}
	}
	if forms := isbnForms(isbns); len(forms) > 0 && among == nil {
		if err := query(false, `SELECT b.id, COALESCE(b.uuid, ''), b.title, b.path FROM books b
			WHERE COALESCE(b.uuid, '') != ? AND b.id IN (SELECT book FROM identifiers WHERE lower(type) = 'isbn'
				AND upper(replace(replace(val, '-', ''), ' ', '')) IN (`+placeholders(len(forms))+`))`,
			append([]any{exclude}, toArgs(forms)...)...); err != nil {
			return nil, err
		}
	}

	for _, c := range cands {
		names, err := bookAuthorNames(db, c.id)
		if err != nil {
			return nil, err
		}
		d := duplicateBook{UUID: c.uuid, Title: c.title, Authors: names, SameAuthors: c.sameTitle && sameNames(names, authors), SameISBN: c.sameISBN}
		if d.SameFiles, err = sameFiles(db, libDir, c.id, c.path, files); err != nil {
			return nil, err
		}
		d.SameFile = len(d.SameFiles) > 0
		if d.SameAuthors || d.SameFile || d.SameISBN {
			if d.Formats, err = bookFormatsIn(db, c.id); err != nil {
				return nil, err
			}
			check.Books = append(check.Books, d)
		}
	}
	return check, nil
}

// isbnForms are the ways the ISBNs may be written in metadata.db's
// identifiers, without separators: ISBN-13, and ISBN-10 where there is one.
func isbnForms(isbns []string) []string {
	var out []string
	for _, s := range isbns {
		n := isbn.Normalize(s)
		if n == "" {
			continue
		}
		out = append(out, n)
		if strings.HasPrefix(n, "978") {
			core := n[3:12]
			sum := 0
			for i := 0; i < 9; i++ {
				sum += int(core[i]-'0') * (10 - i)
			}
			check := (11 - sum%11) % 11
			if check == 10 {
				out = append(out, core+"X")
			} else {
				out = append(out, core+strconv.Itoa(check))
			}
		}
	}
	return uniqueStrings(out)
}

// bookFormatsIn is a book's formats, upper case.
func bookFormatsIn(db *sql.DB, bookID int64) ([]string, error) {
	rows, err := db.Query(`SELECT upper(format) FROM data WHERE book = ? ORDER BY format`, bookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func bookAuthorNames(db *sql.DB, bookID int64) ([]string, error) {
	rows, err := db.Query(`SELECT `+authorNameSQL+` FROM books_authors_link l JOIN authors a ON a.id = l.author WHERE l.book = ? ORDER BY l.id`, bookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}

// sameFiles is which of files (by base name) the library book holds an
// identical copy of. Only files of the same format and size are hashed.
func sameFiles(db *sql.DB, libDir string, bookID int64, bookPath string, files []dupFile) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	lib, err := bookFiles(db, libDir, bookID, bookPath)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range files {
		fi, err := os.Stat(f.Path)
		if err != nil {
			continue
		}
		for _, l := range lib {
			if f.Format != l.Format {
				continue
			}
			li, err := os.Stat(l.Path)
			if err != nil || fi.Size() != li.Size() {
				continue
			}
			a, err := filehash.SHA256(f.Path, fi)
			if err != nil {
				return nil, err
			}
			b, err := filehash.SHA256(l.Path, li)
			if err != nil {
				return nil, err
			}
			if a == b {
				out = append(out, filepath.Base(f.Path))
				break
			}
		}
	}
	return out, nil
}

// bookFiles is a library book's files, one per format in metadata.db. A
// file isn't always named as data.name says (books added before that was
// kept right), so when that name is missing, any file in the book's folder
// with the format's extension stands in.
func bookFiles(db *sql.DB, libDir string, bookID int64, bookPath string) ([]dupFile, error) {
	rows, err := db.Query(`SELECT format, name FROM data WHERE book = ?`, bookID)
	if err != nil {
		return nil, err
	}
	type row struct{ format, name string }
	var data []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.format, &r.name); err != nil {
			rows.Close()
			return nil, err
		}
		data = append(data, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	dir := filepath.Join(libDir, bookPath)
	var entries []os.DirEntry
	listed := false
	var out []dupFile
	for _, r := range data {
		format := strings.ToLower(r.format)
		p := filepath.Join(dir, r.name+"."+format)
		if _, err := os.Stat(p); err == nil {
			out = append(out, dupFile{p, format})
			continue
		}
		if !listed {
			entries, _ = os.ReadDir(dir)
			listed = true
		}
		for _, e := range entries {
			if e.Type().IsRegular() && strings.EqualFold(filepath.Ext(e.Name()), "."+format) {
				out = append(out, dupFile{filepath.Join(dir, e.Name()), format})
			}
		}
	}
	return out, nil
}

// libraryBookDuplicates is findDuplicates for a book in the library: other
// books like it, for the metadata editor's warning.
func libraryBookDuplicates(db *sql.DB, libDir, uuid string) (*duplicateCheck, error) {
	return libraryBookDuplicatesAs(db, libDir, uuid, nil, nil)
}

// libraryBookDuplicatesAs is libraryBookDuplicates as if the book had this
// title and these authors (nil: its own), as the metadata editor's fields
// say before they're applied.
func libraryBookDuplicatesAs(db *sql.DB, libDir, uuid string, title *string, authors []string) (*duplicateCheck, error) {
	var id int64
	var ownTitle, path string
	if err := db.QueryRow(`SELECT id, title, path FROM books WHERE uuid = ?`, uuid).Scan(&id, &ownTitle, &path); err != nil {
		return nil, err
	}
	if title == nil {
		title = &ownTitle
	}
	if authors == nil {
		var err error
		if authors, err = bookAuthorNames(db, id); err != nil {
			return nil, err
		}
	}
	files, err := bookFiles(db, libDir, id, path)
	if err != nil {
		return nil, err
	}
	return findDuplicates(db, libDir, *title, authors, files, uuid)
}

// bookDuplicatesHandler answers the metadata editor's re-check as its title
// or authors change: GET /book/edit/{uuid}/duplicates?title=…&creators=…
// ("A & B", as the authors field holds them).
func bookDuplicatesHandler(w http.ResponseWriter, r *http.Request) {
	uuid := r.PathValue("uuid")
	q := r.URL.Query()
	title := q.Get("title")
	authors := splitAuthors(q.Get("creators"))
	check, err := libraryBookDuplicatesAs(calibreDB, baseDir, uuid, &title, authors)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "Book not found", http.StatusNotFound)
		return
	}
	if err != nil {
		logErr(err, "duplicate check for "+uuid)
		http.Error(w, "Couldn't check for duplicates", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, check)
}

// importDuplicatesHandler is bookDuplicatesHandler for a book in the
// import queue, as its review page edits it: GET
// /import/{id}/duplicates?title=…&creators=…. Against metadata.db, as
// adding it checks; not kept for the queue's list, which shows the book as
// its files say it is.
func importDuplicatesHandler(w http.ResponseWriter, r *http.Request) {
	it := importFromRequest(w, r)
	if it == nil {
		return
	}
	q := r.URL.Query()
	check, err := findDuplicates(calibreDB, baseDir, q.Get("title"), splitAuthors(q.Get("creators")), imports.dupFiles(it), "")
	if err != nil {
		logErr(err, "imports: duplicate check for "+it.ID)
		http.Error(w, "Couldn't check for duplicates", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, check)
}

// dupIndex finds library books by title in the catalog the server already
// holds in memory, so checking the queue's books doesn't scan metadata.db's
// books table once per book over its single connection. Nothing on disk is
// read to build it.
type dupIndex struct {
	cat     *catalog
	byTitle map[string][]int32 // main title (splitTitle) -> slots in cat.books, in order
	// keys: each slot's main title (removed books' too), which the next
	// catalog's index takes for every slot whose title is the same: a
	// catalog change keeps the slots (catalog.go) and touches few titles.
	keys []string
}

var dupIndexCache struct {
	sync.Mutex
	idx *dupIndex
}

// currentDupIndex is the index of the current catalog, built again when
// the catalog has changed; nil when there is no catalog yet.
func currentDupIndex() *dupIndex {
	cat := libraryCatalog.Load()
	if cat == nil {
		return nil
	}
	dupIndexCache.Lock()
	defer dupIndexCache.Unlock()
	if idx := dupIndexCache.idx; idx != nil && idx.cat == cat {
		return idx
	}
	idx := buildDupIndex(cat, dupIndexCache.idx)
	dupIndexCache.idx = idx
	return idx
}

// buildDupIndex is cat's index, taking the main titles of books whose
// title hasn't changed since prev (nil for none) from it.
func buildDupIndex(cat *catalog, prev *dupIndex) *dupIndex {
	idx := &dupIndex{cat: cat, byTitle: make(map[string][]int32, len(cat.books)), keys: make([]string, len(cat.books))}
	// Most titles are one book's: their one-slot lists share one array
	// instead of one allocation each (append copies a list that grows).
	slots := make([]int32, len(cat.books))
	for i := range cat.books {
		b := &cat.books[i]
		var k string
		if prev != nil && i < len(prev.keys) && prev.cat.books[i].Title == b.Title {
			k = prev.keys[i]
		} else {
			k = titleMain(b.Title)
		}
		idx.keys[i] = k
		if k == "" || b.Removed || b.UUID == "" {
			continue
		}
		if list, ok := idx.byTitle[k]; ok {
			idx.byTitle[k] = append(list, int32(i))
		} else {
			slots[i] = int32(i)
			idx.byTitle[k] = slots[i : i+1 : i+1]
		}
	}
	return idx
}

// find is findDuplicates (without ISBNs or an excluded book) from the
// index. Only the candidates' file lists come from metadata.db (by book
// id), and only their files of the same format and size are hashed.
func (x *dupIndex) find(libDir, title string, authors []string, files []dupFile) (*duplicateCheck, error) {
	check := &duplicateCheck{Books: []duplicateBook{}}
	want := splitTitle(title)
	if want.main == "" {
		return check, nil
	}
	for _, i := range x.byTitle[want.main] {
		b := &x.cat.books[i]
		names := make([]string, 0, len(b.AuthorIDs))
		for _, id := range b.AuthorIDs {
			names = append(names, x.cat.authorNames[id])
		}
		d := duplicateBook{UUID: b.UUID, Title: b.Title, Authors: names, SameAuthors: splitTitle(b.Title).sameBook(want) && sameNames(names, authors)}
		var err error
		if d.SameFiles, err = sameFiles(calibreDB, libDir, b.ID, b.Path, files); err != nil {
			return nil, err
		}
		d.SameFile = len(d.SameFiles) > 0
		if d.SameAuthors || d.SameFile {
			for _, f := range b.Formats {
				d.Formats = append(d.Formats, strings.ToUpper(f))
			}
			slices.Sort(d.Formats)
			check.Books = append(check.Books, d)
		}
	}
	return check, nil
}

// libraryDuplicates is findDuplicates (no ISBNs, nothing excluded) for a
// book about to be added. Where the in-memory catalog is known to hold
// metadata.db as it is, its title index answers (indexedDuplicates);
// otherwise metadata.db does, which on a large library on slow disks reads
// the whole books table (LIKE can't use an index) for every book added.
func libraryDuplicates(libDir, title string, authors []string, files []dupFile) (*duplicateCheck, error) {
	if check, ok, err := indexedDuplicates(libDir, title, authors, files); ok || err != nil {
		return check, err
	}
	return findDuplicates(calibreDB, libDir, title, authors, files, "")
}

// indexedDuplicates is findDuplicates from the catalog's title index, ok
// only when that finds what metadata.db would:
//   - nothing but CalibreFast has written to metadata.db since the catalog
//     was read (catalogMatchesLibrary: Calibre desktop, calibre-server);
//   - CalibreFast's own changes waiting to be applied to it are applied
//     first (catalogFlush);
//   - books added since that aren't in it yet (a mass import tells the
//     catalog only with the library's pages: imports_accept.go) are looked
//     at in metadata.db, by id.
func indexedDuplicates(libDir, title string, authors []string, files []dupFile) (check *duplicateCheck, ok bool, err error) {
	if calibreDB == nil || !catalogMatchesLibrary() {
		return nil, false, nil
	}
	if catalogFlush() != nil {
		return nil, false, nil
	}
	idx := currentDupIndex()
	if idx == nil {
		return nil, false, nil
	}
	if check, err = idx.find(libDir, title, authors, files); err != nil {
		return nil, false, err
	}
	among := []int64{}
	uuids := map[string]bool{}
	addedBookIDs.Range(func(uuid, id any) bool {
		if _, in := idx.cat.byUUID[uuid.(string)]; in {
			addedBookIDs.Delete(uuid) // the catalog has it now
		} else {
			among = append(among, id.(int64))
			uuids[uuid.(string)] = true
		}
		return true
	})
	more, err := findDuplicatesAmong(calibreDB, libDir, title, authors, files, "", nil, among)
	if err != nil {
		return nil, false, err
	}
	for _, d := range more.Books {
		if uuids[d.UUID] { // the id is that book's still (not one recycled and reused)
			check.Books = append(check.Books, d)
		}
	}
	return check, true, nil
}

// dupResult is a waiting book's check for the queue's list, and the
// catalog it was made against.
type dupResult struct {
	check *duplicateCheck
	cat   *catalog
	// it: the waiting book as it was checked. A quick edit puts a new copy
	// in the queue (imports_edit.go), so a check of the old one, finished
	// after the edit, is never taken for the new title's.
	it *pendingImport
}

// duplicates is findDuplicates for a waiting book as its files say it is,
// for the queue's list, kept while it waits. It is checked against the
// in-memory catalog (dupIndex), and again in the background whenever the
// catalog changes, the old result shown meanwhile. Adding a book checks it
// against metadata.db as it is (approve: libraryDuplicates), and its review page does too
// (recheckDuplicates), so a result a moment stale never lets a duplicate
// in: the list may only show a book as new that adding would stop.
func (b *importInbox) duplicates(it *pendingImport) *duplicateCheck {
	if c, ok, stale := b.cachedDuplicates(it); ok && !stale {
		return c
	}
	idx := currentDupIndex()
	if idx == nil { // no catalog yet (or in tests): metadata.db
		return b.recheckDuplicates(it)
	}
	check, err := idx.find(baseDir, it.Merged.Title, it.Merged.Creators, b.dupFiles(it))
	if err != nil {
		logErr(err, "imports: duplicate check for "+it.ID)
		return nil
	}
	b.keepDuplicates(it, check, idx.cat)
	return check
}

// recheckDuplicates is duplicates against metadata.db as it is now (the
// review page's), kept for the list.
func (b *importInbox) recheckDuplicates(it *pendingImport) *duplicateCheck {
	cat := libraryCatalog.Load()
	check, err := findDuplicates(calibreDB, baseDir, it.Merged.Title, it.Merged.Creators, b.dupFiles(it), "")
	if err != nil {
		logErr(err, "imports: duplicate check for "+it.ID)
		return nil
	}
	b.keepDuplicates(it, check, cat)
	return check
}

func (b *importInbox) keepDuplicates(it *pendingImport, check *duplicateCheck, cat *catalog) {
	if b.get(it.ID) != it {
		return // added, discarded or edited meanwhile
	}
	b.dupMu.Lock()
	if b.dups == nil {
		b.dups = map[string]dupResult{}
	}
	b.dups[it.ID] = dupResult{check, cat, it}
	b.dupMu.Unlock()
}

// forgetDuplicates drops the list's last check of a waiting book, whose
// title or authors have changed (imports_edit.go): the list shows it as
// being checked until it's checked again.
func (b *importInbox) forgetDuplicates(id string) {
	b.dupMu.Lock()
	delete(b.dups, id)
	b.dupMu.Unlock()
}

// cachedDuplicates is duplicates without checking: ok is false when the
// book hasn't been checked yet (as it is now), stale true when the library has changed
// since (the result is still the best there is to show).
func (b *importInbox) cachedDuplicates(it *pendingImport) (check *duplicateCheck, ok, stale bool) {
	b.dupMu.Lock()
	defer b.dupMu.Unlock()
	r, ok := b.dups[it.ID]
	if ok && r.it != it {
		return nil, false, false // made for it before a quick edit
	}
	return r.check, ok, ok && r.cat != libraryCatalog.Load()
}

// checkDuplicatesSoon has the waiting books not checked yet, or checked
// before the library last changed, checked in the background, one at a
// time, so the queue's list can answer at once and show each result on a
// later poll. Calls while a run is going on leave it to that run, which
// looks again before it stops.
func (b *importInbox) checkDuplicatesSoon() {
	b.dupMu.Lock()
	if b.dupRunning {
		b.dupAgain = true
		b.dupMu.Unlock()
		return
	}
	b.dupRunning = true
	b.dupMu.Unlock()
	go func() {
		for {
			for _, it := range b.list() {
				if it.Into != "" {
					continue // reviewed against its library book, not checked
				}
				if _, ok, stale := b.cachedDuplicates(it); (!ok || stale) && b.get(it.ID) != nil {
					b.duplicates(it)
				}
			}
			b.dupMu.Lock()
			if !b.dupAgain {
				b.dupRunning = false
				b.dupMu.Unlock()
				return
			}
			b.dupAgain = false
			b.dupMu.Unlock()
		}
	}()
}

func (b *importInbox) dupFiles(it *pendingImport) []dupFile {
	files := make([]dupFile, 0, len(it.Files))
	for _, f := range it.Files {
		files = append(files, dupFile{filepath.Join(b.itemDir(it.ID), f.Name), f.Format})
	}
	return files
}
