package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/iotku/CalibreFast/pkg/opf"
	_ "github.com/mattn/go-sqlite3"
)

func setupTestDB(t testing.TB) (*sql.DB, string) {
	t.Helper()
	registerCalibreDriver()
	tempDir := t.TempDir()

	dbPath := filepath.Join(tempDir, "metadata.db")
	db, err := sql.Open("sqlite3_calibre", dbPath)
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	schema := `
	CREATE TABLE authors (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL COLLATE NOCASE,
		sort TEXT COLLATE NOCASE,
		link TEXT NOT NULL DEFAULT "",
		UNIQUE(name)
	);
	CREATE TABLE books (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		title TEXT NOT NULL DEFAULT 'Unknown' COLLATE NOCASE,
		sort TEXT COLLATE NOCASE,
		timestamp TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		pubdate TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		series_index REAL NOT NULL DEFAULT 1.0,
		author_sort TEXT COLLATE NOCASE,
		path TEXT NOT NULL DEFAULT "",
		uuid TEXT,
		has_cover BOOL DEFAULT 0,
		last_modified TIMESTAMP NOT NULL DEFAULT "2000-01-01 00:00:00+00:00"
	);
	CREATE TABLE books_authors_link (
		id INTEGER PRIMARY KEY,
		book INTEGER NOT NULL,
		author INTEGER NOT NULL,
		UNIQUE(book, author)
	);
	CREATE TABLE books_languages_link (
		id INTEGER PRIMARY KEY,
		book INTEGER NOT NULL,
		lang_code INTEGER NOT NULL,
		item_order INTEGER NOT NULL DEFAULT 0,
		UNIQUE(book, lang_code)
	);
	CREATE TABLE books_publishers_link (
		id INTEGER PRIMARY KEY,
		book INTEGER NOT NULL,
		publisher INTEGER NOT NULL,
		UNIQUE(book)
	);
	CREATE TABLE books_ratings_link (
		id INTEGER PRIMARY KEY,
		book INTEGER NOT NULL,
		rating INTEGER NOT NULL,
		UNIQUE(book, rating)
	);
	CREATE TABLE books_series_link (
		id INTEGER PRIMARY KEY,
		book INTEGER NOT NULL,
		series INTEGER NOT NULL,
		UNIQUE(book)
	);
	CREATE TABLE books_tags_link (
		id INTEGER PRIMARY KEY,
		book INTEGER NOT NULL,
		tag INTEGER NOT NULL,
		UNIQUE(book, tag)
	);
	CREATE TABLE comments (
		id INTEGER PRIMARY KEY,
		book INTEGER NOT NULL,
		text TEXT NOT NULL COLLATE NOCASE,
		UNIQUE(book)
	);
	CREATE TABLE identifiers (
		id INTEGER PRIMARY KEY,
		book INTEGER NOT NULL,
		type TEXT NOT NULL DEFAULT "isbn" COLLATE NOCASE,
		val TEXT NOT NULL COLLATE NOCASE,
		UNIQUE(book, type)
	);
	CREATE TABLE languages (
		id INTEGER PRIMARY KEY,
		lang_code TEXT NOT NULL COLLATE NOCASE,
		link TEXT NOT NULL DEFAULT '',
		UNIQUE(lang_code)
	);
	CREATE TABLE publishers (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL COLLATE NOCASE,
		sort TEXT COLLATE NOCASE,
		link TEXT NOT NULL DEFAULT '',
		UNIQUE(name)
	);
	CREATE TABLE ratings (
		id INTEGER PRIMARY KEY,
		rating INTEGER CHECK(rating > -1 AND rating < 11),
		link TEXT NOT NULL DEFAULT '',
		UNIQUE(rating)
	);
	CREATE TABLE series (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL COLLATE NOCASE,
		sort TEXT COLLATE NOCASE,
		link TEXT NOT NULL DEFAULT '',
		UNIQUE(name)
	);
	CREATE TABLE tags (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL COLLATE NOCASE,
		link TEXT NOT NULL DEFAULT '',
		UNIQUE(name)
	);
	CREATE TABLE data (
		id INTEGER PRIMARY KEY,
		book INTEGER NOT NULL,
		format TEXT NOT NULL COLLATE NOCASE,
		uncompressed_size INTEGER NOT NULL,
		name TEXT NOT NULL,
		UNIQUE(book, format)
	);

	CREATE TRIGGER books_insert_trg AFTER INSERT ON books
	BEGIN
		UPDATE books
		SET sort = title_sort(NEW.title),
			uuid = uuid4()
		WHERE id = NEW.id;
	END;

	CREATE TRIGGER fkc_delete_on_authors
	BEFORE DELETE ON authors
	BEGIN
		SELECT CASE
			WHEN (SELECT COUNT(id) FROM books_authors_link WHERE author=OLD.id) > 0
			THEN RAISE(ABORT, 'Foreign key violation: authors is still referenced')
		END;
	END;

	CREATE TRIGGER fkc_delete_on_publishers
	BEFORE DELETE ON publishers
	BEGIN
		SELECT CASE
			WHEN (SELECT COUNT(id) FROM books_publishers_link WHERE publisher=OLD.id) > 0
			THEN RAISE(ABORT, 'Foreign key violation: publishers is still referenced')
		END;
	END;

	CREATE TRIGGER fkc_delete_on_tags
	BEFORE DELETE ON tags
	BEGIN
		SELECT CASE
			WHEN (SELECT COUNT(id) FROM books_tags_link WHERE tag=OLD.id) > 0
			THEN RAISE(ABORT, 'Foreign key violation: tags is still referenced')
		END;
	END;

	CREATE TRIGGER fkc_delete_on_languages
	BEFORE DELETE ON languages
	BEGIN
		SELECT CASE
			WHEN (SELECT COUNT(id) FROM books_languages_link WHERE lang_code=OLD.id) > 0
			THEN RAISE(ABORT, 'Foreign key violation: language is still referenced')
		END;
	END;
	`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("failed to create schema: %v", err)
	}

	return db, tempDir
}

func TestInsertBookIntoCalibreDB_UUIDMatchesDatabase(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer db.Close()

	meta := &UploadedBookMeta{
		OPFMetadata: OPFMetadata{
			Title:    "Test Book With Multiple Formats",
			Creators: []string{"Multi Author"},
		},
	}
	formats := []formatEntry{
		{Ext: "epub", Filename: "book.epub", Size: 1024},
		{Ext: "pdf", Filename: "book.pdf", Size: 2048},
	}

	bookID, bookUUID, bookPath, err := insertBookIntoCalibreDB(db, meta, formats)
	if err != nil {
		t.Fatalf("insert book failed: %v", err)
	}

	if bookUUID == "" {
		t.Fatalf("expected non-empty bookUUID")
	}

	// Verify that the returned bookUUID matches what is actually stored in the database
	var dbUUID string
	err = db.QueryRow("SELECT uuid FROM books WHERE id = ?", bookID).Scan(&dbUUID)
	if err != nil {
		t.Fatalf("failed to query uuid from books table: %v", err)
	}

	if bookUUID != dbUUID {
		t.Errorf("returned bookUUID %q does not match database uuid %q", bookUUID, dbUUID)
	}

	// Verify that updateBookInCalibreDB succeeds with this returned bookUUID
	fullBookDir := filepath.Join(tempDir, bookPath)
	_ = os.MkdirAll(fullBookDir, 0755)

	updateMeta := &OPFMetadata{
		Title:    "Updated Multi Title",
		Creators: []string{"Multi Author"},
	}
	_, err = updateBookInCalibreDB(db, tempDir, bookUUID, updateMeta)
	if err != nil {
		t.Fatalf("updateBookInCalibreDB failed with returned bookUUID: %v", err)
	}
}

func TestUpdateBookInCalibreDB_OrphanAuthorCleanup(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer db.Close()

	// Insert a single book with author "Unique Author"
	meta := &UploadedBookMeta{
		OPFMetadata: OPFMetadata{
			Title:    "Original Title",
			Creators: []string{"Unique Author"},
		},
	}
	formats := []formatEntry{}
	_, bookUUID, bookPath, err := insertBookIntoCalibreDB(db, meta, formats)
	if err != nil {
		t.Fatalf("insert book failed: %v", err)
	}

	// Create directory and dummy metadata.opf
	fullBookDir := filepath.Join(tempDir, bookPath)
	_ = os.MkdirAll(fullBookDir, 0755)

	// Verify "Unique Author" exists in authors
	var authorCount int
	err = db.QueryRow("SELECT COUNT(*) FROM authors WHERE name = 'Unique Author'").Scan(&authorCount)
	if err != nil || authorCount != 1 {
		t.Fatalf("expected 1 author 'Unique Author', got count %d, err: %v", authorCount, err)
	}

	// Update metadata: change author to "New Author"
	updateMeta := &OPFMetadata{
		Title:    "Updated Title",
		Creators: []string{"New Author"},
	}
	_, err = updateBookInCalibreDB(db, tempDir, bookUUID, updateMeta)
	if err != nil {
		t.Fatalf("updateBookInCalibreDB failed: %v", err)
	}

	// Verify "Unique Author" was cleanly deleted since no other book references it
	err = db.QueryRow("SELECT COUNT(*) FROM authors WHERE name = 'Unique Author'").Scan(&authorCount)
	if err != nil || authorCount != 0 {
		t.Errorf("expected 0 'Unique Author' (orphan deleted), got count %d", authorCount)
	}

	// Verify "New Author" exists
	err = db.QueryRow("SELECT COUNT(*) FROM authors WHERE name = 'New Author'").Scan(&authorCount)
	if err != nil || authorCount != 1 {
		t.Errorf("expected 1 'New Author', got count %d", authorCount)
	}

	// Verify books table has updated title and author_sort
	var title, authorSort string
	err = db.QueryRow("SELECT title, author_sort FROM books WHERE uuid = ?", bookUUID).Scan(&title, &authorSort)
	if err != nil {
		t.Fatalf("query books failed: %v", err)
	}
	if title != "Updated Title" {
		t.Errorf("expected title 'Updated Title', got %q", title)
	}
	if authorSort != "Author, New" {
		t.Errorf("expected authorSort 'Author, New', got %q", authorSort)
	}
}

func TestUpdateBookInCalibreDB_SharedAuthorPreserved(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer db.Close()

	// Insert Book 1 with "Shared Author"
	meta1 := &UploadedBookMeta{
		OPFMetadata: OPFMetadata{
			Title:    "Book One",
			Creators: []string{"Shared Author"},
		},
	}
	_, uuid1, path1, err := insertBookIntoCalibreDB(db, meta1, nil)
	if err != nil {
		t.Fatalf("insert book 1 failed: %v", err)
	}
	_ = os.MkdirAll(filepath.Join(tempDir, path1), 0755)

	// Insert Book 2 with "Shared Author"
	meta2 := &UploadedBookMeta{
		OPFMetadata: OPFMetadata{
			Title:    "Book Two",
			Creators: []string{"Shared Author"},
		},
	}
	_, uuid2, path2, err := insertBookIntoCalibreDB(db, meta2, nil)
	if err != nil {
		t.Fatalf("insert book 2 failed: %v", err)
	}
	_ = os.MkdirAll(filepath.Join(tempDir, path2), 0755)

	// Verify "Shared Author" count is 1 in authors table, linked to 2 books
	var authorCount int
	_ = db.QueryRow("SELECT COUNT(*) FROM authors WHERE name = 'Shared Author'").Scan(&authorCount)
	if authorCount != 1 {
		t.Fatalf("expected 1 author record for 'Shared Author', got %d", authorCount)
	}

	// Update Book 1 to have "Solo Author" instead of "Shared Author"
	updateMeta := &OPFMetadata{
		Title:    "Book One Updated",
		Creators: []string{"Solo Author"},
	}
	_, err = updateBookInCalibreDB(db, tempDir, uuid1, updateMeta)
	if err != nil {
		t.Fatalf("update Book 1 failed: %v", err)
	}

	// Verify "Shared Author" is STILL PRESENT in authors because Book 2 is still linked to it!
	err = db.QueryRow("SELECT COUNT(*) FROM authors WHERE name = 'Shared Author'").Scan(&authorCount)
	if err != nil || authorCount != 1 {
		t.Errorf("expected 'Shared Author' to be preserved for Book 2, got count %d", authorCount)
	}

	// Verify "Solo Author" is created and linked to Book 1
	err = db.QueryRow("SELECT COUNT(*) FROM authors WHERE name = 'Solo Author'").Scan(&authorCount)
	if err != nil || authorCount != 1 {
		t.Errorf("expected 'Solo Author' to exist, got count %d", authorCount)
	}

	// Verify Book 2's link to Shared Author remains intact
	var b2Author string
	err = db.QueryRow(`
		SELECT a.name
		FROM books b
		JOIN books_authors_link bal ON bal.book = b.id
		JOIN authors a ON a.id = bal.author
		WHERE b.uuid = ?`, uuid2).Scan(&b2Author)
	if err != nil || b2Author != "Shared Author" {
		t.Errorf("expected Book 2 to still be linked to 'Shared Author', got %q (err: %v)", b2Author, err)
	}
}

func TestUpdateBookInCalibreDB_TagsPublishersCommentsIdentifiers(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer db.Close()

	meta := &UploadedBookMeta{
		OPFMetadata: OPFMetadata{
			Title:       "Original Title",
			Creators:    []string{"Author A"},
			Subjects:    []string{"TagToDrop", "TagToKeep"},
			Publisher:   "Old Publisher",
			Description: "<p>Original Description</p>",
			Languages:   []string{"eng"},
			Identifiers: []opfIdentifier{
				{Scheme: "isbn", Value: "9781234567890"},
			},
		},
	}
	_, bookUUID, bookPath, err := insertBookIntoCalibreDB(db, meta, nil)
	if err != nil {
		t.Fatalf("insert book failed: %v", err)
	}
	fullBookDir := filepath.Join(tempDir, bookPath)
	_ = os.MkdirAll(fullBookDir, 0755)

	// Update metadata
	updateMeta := &OPFMetadata{
		Title:       "New Title",
		Creators:    []string{"Author A", "Author B"},
		Subjects:    []string{"TagToKeep", "BrandNewTag"},
		Publisher:   "New Publisher",
		Description: "<p>Updated Description</p>",
		Languages:   []string{"spa"},
		Identifiers: []opfIdentifier{
			{Scheme: "isbn", Value: "9780987654321"},
			{Scheme: "google", Value: "google-id-123"},
		},
	}
	_, err = updateBookInCalibreDB(db, tempDir, bookUUID, updateMeta)
	if err != nil {
		t.Fatalf("updateBookInCalibreDB failed: %v", err)
	}

	// 1. Check orphan tag cleanup
	var tagCount int
	_ = db.QueryRow("SELECT COUNT(*) FROM tags WHERE name = 'TagToDrop'").Scan(&tagCount)
	if tagCount != 0 {
		t.Errorf("expected 'TagToDrop' to be deleted, got %d", tagCount)
	}
	_ = db.QueryRow("SELECT COUNT(*) FROM tags WHERE name = 'TagToKeep'").Scan(&tagCount)
	if tagCount != 1 {
		t.Errorf("expected 'TagToKeep' to exist, got %d", tagCount)
	}
	_ = db.QueryRow("SELECT COUNT(*) FROM tags WHERE name = 'BrandNewTag'").Scan(&tagCount)
	if tagCount != 1 {
		t.Errorf("expected 'BrandNewTag' to exist, got %d", tagCount)
	}

	// 2. Check publisher cleanup
	var pubCount int
	_ = db.QueryRow("SELECT COUNT(*) FROM publishers WHERE name = 'Old Publisher'").Scan(&pubCount)
	if pubCount != 0 {
		t.Errorf("expected 'Old Publisher' to be deleted, got %d", pubCount)
	}
	_ = db.QueryRow("SELECT COUNT(*) FROM publishers WHERE name = 'New Publisher'").Scan(&pubCount)
	if pubCount != 1 {
		t.Errorf("expected 'New Publisher' to exist, got %d", pubCount)
	}

	// 3. Check comments table
	var commentText string
	err = db.QueryRow(`
		SELECT text FROM comments c
		JOIN books b ON b.id = c.book
		WHERE b.uuid = ?`, bookUUID).Scan(&commentText)
	if err != nil || commentText != "<p>Updated Description</p>" {
		t.Errorf("expected comment '<p>Updated Description</p>', got %q (err: %v)", commentText, err)
	}

	// 4. Check identifiers
	var idCount int
	_ = db.QueryRow(`
		SELECT COUNT(*) FROM identifiers i
		JOIN books b ON b.id = i.book
		WHERE b.uuid = ?`, bookUUID).Scan(&idCount)
	if idCount != 2 {
		t.Errorf("expected 2 identifiers, got %d", idCount)
	}

	// 5. Check metadata.opf on disk
	opf, err := opf.Load(filepath.Join(tempDir, bookPath, "metadata.opf"))
	if err != nil {
		t.Fatalf("failed to read written metadata.opf: %v", err)
	}
	if opf.Metadata.Title != "New Title" {
		t.Errorf("expected OPF title 'New Title', got %q", opf.Metadata.Title)
	}
	if opf.Metadata.Publisher != "New Publisher" {
		t.Errorf("expected OPF publisher 'New Publisher', got %q", opf.Metadata.Publisher)
	}
}

func TestApplyMetadataHandler_HTTP(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer db.Close()

	origDB := calibreDB
	origBaseDir := baseDir
	calibreDB = db
	baseDir = tempDir
	defer func() {
		calibreDB = origDB
		baseDir = origBaseDir
	}()

	meta := &UploadedBookMeta{
		OPFMetadata: OPFMetadata{
			Title:    "HTTP Test Title",
			Creators: []string{"HTTP Author"},
		},
	}
	_, bookUUID, bookPath, err := insertBookIntoCalibreDB(db, meta, nil)
	if err != nil {
		t.Fatalf("insert failed: %v", err)
	}
	_ = os.MkdirAll(filepath.Join(tempDir, bookPath), 0755)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /metadata/{uuid}/apply", applyMetadataHandler)
	mux.HandleFunc("GET /metadata/{uuid}", GetOptionsForBook)

	server := httptest.NewServer(mux)
	defer server.Close()

	// Apply updated metadata
	payload := `{
		"title": "Updated HTTP Title",
		"creators": "First New Author & Second New Author",
		"publisher": "New HTTP Publisher",
		"date": "2024-01-15",
		"language": "eng",
		"subjects": "Golang, HTTP, Testing",
		"identifiers": "isbn: 9781112223334",
		"description": "A comprehensive guide to HTTP testing."
	}`

	resp, err := http.Post(server.URL+"/metadata/"+bookUUID+"/apply", "application/json", strings.NewReader(withToken(t, bookUUID, payload)))
	if err != nil {
		t.Fatalf("POST request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected status 200, got %d", resp.StatusCode)
	}

	var resMap map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&resMap); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if resMap["success"] != true {
		t.Errorf("expected success: true, got %v", resMap["success"])
	}

	// Verify old author was cleaned up
	var count int
	_ = db.QueryRow("SELECT COUNT(*) FROM authors WHERE name = 'HTTP Author'").Scan(&count)
	if count != 0 {
		t.Errorf("expected old author 'HTTP Author' to be removed, count=%d", count)
	}

	// Verify new authors exist
	_ = db.QueryRow("SELECT COUNT(*) FROM authors WHERE name = 'First New Author'").Scan(&count)
	if count != 1 {
		t.Errorf("expected 'First New Author' to exist, count=%d", count)
	}

	// Verify GET /metadata/{uuid} returns the updated "current" metadata
	getResp, err := http.Get(server.URL + "/metadata/" + bookUUID)
	if err != nil {
		t.Fatalf("GET /metadata request failed: %v", err)
	}
	defer getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metadata expected status 200, got %d", getResp.StatusCode)
	}

	var metas []*UploadedBookMeta
	if err := json.NewDecoder(getResp.Body).Decode(&metas); err != nil {
		t.Fatalf("failed to decode GET /metadata: %v", err)
	}
	if len(metas) == 0 {
		t.Fatalf("expected at least 1 meta in response, got 0")
	}
	current := metas[0]
	if current.Title != "Updated HTTP Title" {
		t.Errorf("expected Title 'Updated HTTP Title', got %q", current.Title)
	}
	if current.Publisher != "New HTTP Publisher" {
		t.Errorf("expected Publisher 'New HTTP Publisher', got %q", current.Publisher)
	}
}

func TestNormalizeDate(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{
			input:    "2016-05-15 00:00:00+00:00",
			expected: "2016-05-15 00:00:00+00:00",
		},
		{
			input:    "D:20251006114506+00'00'",
			expected: "2025-10-06 11:45:06+00:00",
		},
		{
			input:    "2025-11-14 00:00:00.000000",
			expected: "2025-11-14 00:00:00+00:00",
		},
		{
			input:    "2025-11-14 00:00:00.000000+00:00",
			expected: "2025-11-14 00:00:00+00:00",
		},
		{
			input:    "2016-05-15",
			expected: "2016-05-15 00:00:00+00:00",
		},
		{
			input:    "2016-05-15T00:00:00Z",
			expected: "2016-05-15 00:00:00+00:00",
		},
		{
			input:    "2016-05-15T14:30:00+00:00",
			expected: "2016-05-15 14:30:00+00:00",
		},
		{
			input:    "2016",
			expected: "2016-01-01 00:00:00+00:00",
		},
		{
			input:    "",
			expected: "0101-01-01 00:00:00+00:00",
		},
		// ISO 8601's end-of-day midnight: Calibre can't open a library
		// holding hour 24, so it's stored as the next day's 00:00.
		{
			input:    "2009-11-24T24:00:00Z",
			expected: "2009-11-25 00:00:00+00:00",
		},
		{
			input:    "2009-12-31 24:00:00+00:00",
			expected: "2010-01-01 00:00:00+00:00",
		},
		// A time that can't be read keeps its day; text that isn't a date
		// is no date, never stored as it was.
		{
			input:    "2009-11-24T25:61:00Z",
			expected: "2009-11-24 00:00:00+00:00",
		},
		{ // seen in a real library: hour 24 with minutes, no seconds
			input:    "2012-07-18T24:44-06:00",
			expected: "2012-07-18 00:00:00+00:00",
		},
		{
			input:    "sometime in spring",
			expected: "0101-01-01 00:00:00+00:00",
		},
	}

	for _, tt := range tests {
		got := normalizeDate(tt.input)
		if got != tt.expected {
			t.Errorf("normalizeDate(%q) = %q, want %q", tt.input, got, tt.expected)
		}
	}
}

// Identifiers are curated user data: scheme-less ones, values containing
// separators, and OPF id attributes must all survive an editor save. Library
// identifiers (calibre, uuid) aren't shown in the editor and stay as they were.
func TestApplyMetadataHandler_PreservesIdentifiers(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer db.Close()

	origDB, origBaseDir := calibreDB, baseDir
	calibreDB, baseDir = db, tempDir
	defer func() { calibreDB, baseDir = origDB, origBaseDir }()

	bookID, bookUUID, bookPath, err := insertBookIntoCalibreDB(db, &UploadedBookMeta{
		OPFMetadata: OPFMetadata{Title: "Ids", Creators: []string{"A"}},
	}, nil)
	if err != nil {
		t.Fatalf("insert failed: %v", err)
	}
	opfPath := filepath.Join(tempDir, bookPath, "metadata.opf")
	_ = os.MkdirAll(filepath.Dir(opfPath), 0755)
	library := []opfIdentifier{
		{Scheme: "calibre", Value: "7", ID: "calibre_id"},
		{Scheme: "uuid", Value: bookUUID, ID: "uuid_id"},
		{Value: "urn:uuid:5a1d2c3e-1111-4222-8333-944455556666", ID: "uid"}, // an EPUB's package id
	}
	if err := opf.Write(&OPF{Metadata: OPFMetadata{
		Title: "Ids", Creators: []string{"A"},
		Identifiers: append(slices.Clone(library), opfIdentifier{Scheme: "isbn", Value: "9780000000002"}),
	}}, opfPath, bookUUID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO identifiers (book, type, val) VALUES (?, 'calibre', '7')`, bookID); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /metadata/{uuid}", GetOptionsForBook)
	mux.HandleFunc("POST /metadata/{uuid}/apply", applyMetadataHandler)
	server := httptest.NewServer(mux)
	defer server.Close()

	// The editor sees only the ISBN.
	getResp, err := http.Get(server.URL + "/metadata/" + bookUUID)
	if err != nil {
		t.Fatal(err)
	}
	var metas []UploadedBookMeta
	err = json.NewDecoder(getResp.Body).Decode(&metas)
	getResp.Body.Close()
	if err != nil || len(metas) == 0 {
		t.Fatalf("GET /metadata: %v %v", metas, err)
	}
	if want := []opfIdentifier{{Scheme: "isbn", Value: "9780000000002"}}; !slices.Equal(metas[0].Identifiers, want) {
		t.Errorf("editor's identifiers = %#v, want %#v", metas[0].Identifiers, want)
	}

	// A save carries the editor's identifiers. A uuid in it (typed by hand) is ignored.
	payload := `{
		"title": "Ids", "creators": "A",
		"identifiers": [
			{"scheme": "isbn", "value": "9781112223334"},
			{"scheme": "UUID", "value": "typed-by-hand"},
			{"scheme": "", "value": "http://example.com/a,b;c"},
			{"scheme": "", "value": "orphan-no-scheme"},
			{"scheme": "", "value": ""}
		]
	}`
	resp, err := http.Post(server.URL+"/metadata/"+bookUUID+"/apply", "application/json", strings.NewReader(withToken(t, bookUUID, payload)))
	if err != nil {
		t.Fatalf("POST failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	opf, err := opf.Load(opfPath)
	if err != nil {
		t.Fatalf("load opf: %v", err)
	}
	want := append(slices.Clone(library),
		opfIdentifier{Scheme: "isbn", Value: "9781112223334"},
		opfIdentifier{Scheme: "", Value: "http://example.com/a,b;c"},
		opfIdentifier{Scheme: "", Value: "orphan-no-scheme"},
	)
	if !slices.Equal(opf.Metadata.Identifiers, want) {
		t.Errorf("OPF identifiers:\n got %#v\nwant %#v", opf.Metadata.Identifiers, want)
	}

	// Scheme-less identifiers can't go in Calibre's table, but typed ones must;
	// the book's calibre row stays.
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM identifiers WHERE type = ''`).Scan(&n)
	if n != 0 {
		t.Errorf("expected no empty-type rows in DB, got %d", n)
	}
	rows, err := db.Query(`SELECT type || '=' || val FROM identifiers WHERE book = ? ORDER BY type`, bookID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var s string
		rows.Scan(&s)
		got = append(got, s)
	}
	if want := []string{"calibre=7", "isbn=9781112223334"}; !slices.Equal(got, want) {
		t.Errorf("DB identifiers = %q, want %q", got, want)
	}
}

// An unparseable stored date can't be shown in <input type="date">, so the
// editor submits "". That must not overwrite the stored value.
func TestApplyMetadataHandler_KeepsUnparseableDate(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer db.Close()

	origDB, origBaseDir := calibreDB, baseDir
	calibreDB, baseDir = db, tempDir
	defer func() { calibreDB, baseDir = origDB, origBaseDir }()

	_, bookUUID, bookPath, err := insertBookIntoCalibreDB(db, &UploadedBookMeta{
		OPFMetadata: OPFMetadata{Title: "Dates", Creators: []string{"A"}},
	}, nil)
	if err != nil {
		t.Fatalf("insert failed: %v", err)
	}
	dir := filepath.Join(tempDir, bookPath)
	_ = os.MkdirAll(dir, 0755)
	if err := opf.Write(&OPF{Metadata: OPFMetadata{Title: "Dates", Date: "Spring 1987"}}, filepath.Join(dir, "metadata.opf"), bookUUID); err != nil {
		t.Fatalf("write opf: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /metadata/{uuid}/apply", applyMetadataHandler)
	server := httptest.NewServer(mux)
	defer server.Close()

	post := func(date string) {
		resp, err := http.Post(server.URL+"/metadata/"+bookUUID+"/apply", "application/json",
			strings.NewReader(withToken(t, bookUUID, `{"title":"Dates","creators":"A","date":"`+date+`"}`)))
		if err != nil {
			t.Fatalf("POST failed: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
	}
	readDate := func() string {
		opf, err := opf.Load(filepath.Join(dir, "metadata.opf"))
		if err != nil {
			t.Fatalf("load opf: %v", err)
		}
		return opf.Metadata.Date
	}

	post("")
	if got := readDate(); got != "Spring 1987" {
		t.Errorf("empty submit overwrote unparseable date: got %q", got)
	}
	// metadata.db never gets it: Calibre can't open a library whose dates
	// it can't parse.
	var pub string
	if err := db.QueryRow(`SELECT CAST(pubdate AS TEXT) FROM books WHERE uuid = ?`, bookUUID).Scan(&pub); err != nil {
		t.Fatal(err)
	}
	if pub != calibreNoDate {
		t.Errorf("books.pubdate = %q, want Calibre's no date", pub)
	}

	post("1987-04-01") // an explicit new date still wins
	if got := readDate(); !strings.HasPrefix(got, "1987-04-01") {
		t.Errorf("explicit date not applied: got %q", got)
	}
}

// A book with several languages must keep all of them (in order) through an
// editor save, in both metadata.opf and Calibre's link table.
// Tags sent twice (in any case) are saved once, in the OPF and the database.
func TestApplyMetadataHandler_DedupesTags(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer db.Close()
	origDB, origBaseDir := calibreDB, baseDir
	calibreDB, baseDir = db, tempDir
	defer func() { calibreDB, baseDir = origDB, origBaseDir }()

	_, bookUUID, bookPath, err := insertBookIntoCalibreDB(db, &UploadedBookMeta{
		OPFMetadata: OPFMetadata{Title: "Tags", Creators: []string{"A"}, Subjects: []string{"Go", "go", " Go "}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(tempDir, bookPath), 0755)
	tagsOf := func() []string {
		rows, err := db.Query(`SELECT t.name FROM books_tags_link l JOIN tags t ON t.id = l.tag JOIN books b ON b.id = l.book WHERE b.uuid = ? ORDER BY t.name`, bookUUID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			rows.Scan(&s)
			out = append(out, s)
		}
		return out
	}
	if got := tagsOf(); !slices.Equal(got, []string{"Go"}) {
		t.Errorf("after upload: %q", got)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /metadata/{uuid}/apply", applyMetadataHandler)
	server := httptest.NewServer(mux)
	defer server.Close()
	payload := `{"title": "Tags", "creators": "A", "subjects": "Programming, Go, programming, GO, Fiction"}`
	resp, err := http.Post(server.URL+"/metadata/"+bookUUID+"/apply", "application/json", strings.NewReader(withToken(t, bookUUID, payload)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if got := tagsOf(); !slices.Equal(got, []string{"Fiction", "Go", "Programming"}) {
		t.Errorf("after save: %q", got)
	}
	opf, err := opf.Load(filepath.Join(tempDir, bookPath, "metadata.opf"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Programming", "Go", "Fiction"}; !slices.Equal(opf.Metadata.Subjects, want) {
		t.Errorf("OPF subjects = %q, want %q", opf.Metadata.Subjects, want)
	}
}

func TestApplyMetadataHandler_MultipleLanguages(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer db.Close()

	origDB, origBaseDir := calibreDB, baseDir
	calibreDB, baseDir = db, tempDir
	defer func() { calibreDB, baseDir = origDB, origBaseDir }()

	_, bookUUID, bookPath, err := insertBookIntoCalibreDB(db, &UploadedBookMeta{
		OPFMetadata: OPFMetadata{Title: "Bilingual", Creators: []string{"A"}, Languages: []string{"eng", "fra"}},
	}, nil)
	if err != nil {
		t.Fatalf("insert failed: %v", err)
	}
	dir := filepath.Join(tempDir, bookPath)
	_ = os.MkdirAll(dir, 0755)

	dbLangs := func() []string {
		rows, err := db.Query(`
			SELECT l.lang_code FROM books_languages_link x
			JOIN languages l ON l.id = x.lang_code
			JOIN books b ON b.id = x.book
			WHERE b.uuid = ? ORDER BY x.item_order`, bookUUID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var c string
			_ = rows.Scan(&c)
			out = append(out, c)
		}
		return out
	}
	if got := dbLangs(); !slices.Equal(got, []string{"eng", "fra"}) {
		t.Fatalf("after insert: %v", got)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /metadata/{uuid}/apply", applyMetadataHandler)
	server := httptest.NewServer(mux)
	defer server.Close()

	post := func(body string) {
		resp, err := http.Post(server.URL+"/metadata/"+bookUUID+"/apply", "application/json", strings.NewReader(withToken(t, bookUUID, body)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	opfLangs := func() []string {
		opf, err := opf.Load(filepath.Join(dir, "metadata.opf"))
		if err != nil {
			t.Fatal(err)
		}
		return opf.Metadata.Languages
	}

	// Reorder + add a third; duplicates and "und" are dropped.
	post(`{"title":"Bilingual","creators":"A","languages":"fra, eng; deu, ENG, und"}`)
	if got := dbLangs(); !slices.Equal(got, []string{"fra", "eng", "deu"}) {
		t.Errorf("DB languages: %v", got)
	}
	if got := opfLangs(); !slices.Equal(got, []string{"fra", "eng", "deu"}) {
		t.Errorf("OPF languages: %v", got)
	}

	// Removing one only unlinks that one.
	post(`{"title":"Bilingual","creators":"A","languages":"fra, deu"}`)
	if got := dbLangs(); !slices.Equal(got, []string{"fra", "deu"}) {
		t.Errorf("after removal: %v", got)
	}
	var orphan int
	_ = db.QueryRow(`SELECT COUNT(*) FROM languages WHERE lang_code = 'eng'`).Scan(&orphan)
	if orphan != 0 {
		t.Errorf("orphaned 'eng' language row not cleaned up")
	}

	// Legacy single-language payload still works.
	post(`{"title":"Bilingual","creators":"A","language":"spa"}`)
	if got := dbLangs(); !slices.Equal(got, []string{"spa"}) {
		t.Errorf("legacy field: %v", got)
	}
}

// A book's authors (shown in link order) and its author_sort must list the
// same people in the same order, after upload and after every edit.
func TestUpdateBookInCalibreDB_AuthorSortFollowsAuthorOrder(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer db.Close()

	meta := &UploadedBookMeta{OPFMetadata: OPFMetadata{
		Title:    "Shared Work",
		Creators: []string{"Alan Donovan", "Brian Kernighan"},
	}}
	_, bookUUID, bookPath, err := insertBookIntoCalibreDB(db, meta, nil)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	_ = os.MkdirAll(filepath.Join(tempDir, bookPath), 0755)

	check := func(step, wantNames, wantSort string) {
		t.Helper()
		var names, sort string
		err := db.QueryRow(`SELECT `+bookAuthorsSQL+`, b.author_sort FROM books b WHERE b.uuid = ?`, bookUUID).Scan(&names, &sort)
		if err != nil {
			t.Fatalf("%s: query: %v", step, err)
		}
		if names != wantNames || sort != wantSort {
			t.Errorf("%s: authors %q / author_sort %q, want %q / %q", step, names, sort, wantNames, wantSort)
		}
	}
	check("upload", "Alan Donovan & Brian Kernighan", "Donovan, Alan & Kernighan, Brian")

	edit := func(creators ...string) {
		t.Helper()
		if _, err := updateBookInCalibreDB(db, tempDir, bookUUID, &OPFMetadata{Title: "Shared Work", Creators: creators}); err != nil {
			t.Fatalf("update %v: %v", creators, err)
		}
	}

	edit("Brian Kernighan", "Alan Donovan")
	check("reorder", "Brian Kernighan & Alan Donovan", "Kernighan, Brian & Donovan, Alan")

	edit("Rob Pike", "Brian Kernighan", "Alan Donovan")
	check("add first", "Rob Pike & Brian Kernighan & Alan Donovan", "Pike, Rob & Kernighan, Brian & Donovan, Alan")

	edit("Alan Donovan", "Rob Pike", "Alan Donovan")
	check("drop and repeat", "Alan Donovan & Rob Pike", "Donovan, Alan & Pike, Rob")

	// A sort set in Calibre is kept, not re-guessed from the name.
	if _, err := db.Exec(`UPDATE authors SET sort = 'Pike, Robert' WHERE name = 'Rob Pike'`); err != nil {
		t.Fatal(err)
	}
	edit("Rob Pike", "Alan Donovan")
	check("stored sort", "Rob Pike & Alan Donovan", "Pike, Robert & Donovan, Alan")
}

// Saving in the editor rebuilds only the category lists (Authors, Tags…)
// whose names on the book changed, after answering.
func TestApplyMetadataRefreshesOnlyChangedCategories(t *testing.T) {
	db := withTestLibrary(t)
	_, bookUUID, bookPath, err := insertBookIntoCalibreDB(db, &UploadedBookMeta{
		OPFMetadata: OPFMetadata{Title: "Before", Creators: []string{"Old Author"}, Subjects: []string{"Kept"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(baseDir, bookPath)
	os.MkdirAll(dir, 0o755)
	if err := opf.Write(&OPF{Metadata: OPFMetadata{Title: "Before", Creators: []string{"Old Author"}, Subjects: []string{"Kept"}}}, filepath.Join(dir, "metadata.opf"), bookUUID); err != nil {
		t.Fatal(err)
	}
	preloadCaches()
	t.Cleanup(func() { aggregateJSONCache.Clear(); aggregateDisplayCache.Clear() })
	categoryRefreshInline = false // as the server does: after answering
	origRefreshDelay := categoryRefreshDelay
	categoryRefreshDelay = time.Millisecond
	t.Cleanup(func() {
		waitCategoryRefreshes()
		categoryRefreshInline = true
		categoryRefreshDelay = origRefreshDelay
	})

	apply := func(body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/metadata/"+bookUUID+"/apply", strings.NewReader(withToken(t, bookUUID, body)))
		req.SetPathValue("uuid", bookUUID)
		applyMetadataHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("apply: %d %s", rec.Code, rec.Body)
		}
		waitCategoryRefreshes()
	}
	gen := aggregateGen.Load()
	apply(`{"title":"After","creators":"Old Author","subjects":"Kept"}`)
	if aggregateGen.Load() != gen {
		t.Error("a title edit rebuilt category lists")
	}
	apply(`{"title":"After","creators":"New Author","subjects":"Kept"}`)
	if got := aggregateGen.Load() - gen; got != 1 {
		t.Errorf("an author edit rebuilt %d lists, want 1", got)
	}
	data, _ := aggregateJSONCache.Load("authors")
	if !strings.Contains(string(data.([]byte)), "New Author") || strings.Contains(string(data.([]byte)), "Old Author") {
		t.Errorf("authors list: %s", data)
	}
}

// A title sort or book author sort set by hand in Calibre survives a save
// that changes neither the title nor the authors, and is recomputed when
// they change.
func TestUpdateBookKeepsCalibreSorts(t *testing.T) {
	db, tempDir := setupTestDB(t)
	defer db.Close()

	meta := &UploadedBookMeta{OPFMetadata: OPFMetadata{Title: "The Hobbit", Creators: []string{"J. R. R. Tolkien", "Christopher Tolkien"}}}
	_, uuid, bookPath, err := insertBookIntoCalibreDB(db, meta, nil)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	_ = os.MkdirAll(filepath.Join(tempDir, bookPath), 0o755)
	if _, err := db.Exec(`UPDATE books SET sort = 'Hobbit (custom)', author_sort = 'Custom Sort' WHERE uuid = ?`, uuid); err != nil {
		t.Fatal(err)
	}
	sorts := func() (string, string) {
		t.Helper()
		var s, a string
		if err := db.QueryRow(`SELECT sort, author_sort FROM books WHERE uuid = ?`, uuid).Scan(&s, &a); err != nil {
			t.Fatal(err)
		}
		return s, a
	}
	save := func(m OPFMetadata) {
		t.Helper()
		if _, err := updateBookInCalibreDB(db, tempDir, uuid, &m); err != nil {
			t.Fatalf("save: %v", err)
		}
	}

	// Tags and identifiers only.
	save(OPFMetadata{Title: "The Hobbit", Creators: []string{"J. R. R. Tolkien", "Christopher Tolkien"}, Subjects: []string{"Fantasy"}, Identifiers: []opf.Identifier{{Scheme: "ISBN", Value: "9780261103344"}}})
	if s, a := sorts(); s != "Hobbit (custom)" || a != "Custom Sort" {
		t.Fatalf("tags-only save changed the sorts: %q, %q", s, a)
	}

	// Authors reordered: author_sort follows, title sort stays.
	save(OPFMetadata{Title: "The Hobbit", Creators: []string{"Christopher Tolkien", "J. R. R. Tolkien"}})
	if s, a := sorts(); s != "Hobbit (custom)" || a == "Custom Sort" {
		t.Fatalf("author change: sort %q (want kept), author_sort %q (want recomputed)", s, a)
	}

	// Title changed: title sort recomputed.
	save(OPFMetadata{Title: "The Lord of the Rings", Creators: []string{"Christopher Tolkien", "J. R. R. Tolkien"}})
	if s, _ := sorts(); s != titleSort("The Lord of the Rings") {
		t.Fatalf("title change: sort %q, want %q", s, titleSort("The Lord of the Rings"))
	}
}
