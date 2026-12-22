//go:build sqlite_fts5 || fts5

package main

// The Lib benchmarks: what a large library costs, measured on a synthetic
// one (benchlib_test.go) through the server's own functions. Skipped unless
// CF_BENCH_BOOKS (or -benchlib) gives a size; tools/bench-library.sh runs
// them and prints a table. Results and how to read them:
// docs/notes/Performance.md.
//
//	CF_BENCH_BOOKS=100000 go test -tags sqlite_fts5 ./server -run '^$' -bench '^BenchmarkLib' -benchtime 5x
//
// The library is read through the OS's page cache after the first run, so
// the "cold" numbers are cold for CalibreFast (no snapshot, no catalog)
// but not for the disk.

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// benchLib installs the synthetic library as the server's (calibreDB,
// baseDir, a fresh cacheDir and app database), restoring everything when the
// benchmark ends. writable: a copy of metadata.db in a temporary folder,
// opened read-write, for benchmarks that edit (its book folders are made
// as needed; there are no covers); otherwise the cached library itself,
// read-only.
type benchLib struct {
	n   int
	dir string // the library (baseDir)
	db  *sql.DB
}

func setupBenchLib(b *testing.B, writable bool) *benchLib {
	b.Helper()
	n := benchLibBooks()
	if n <= 0 {
		b.Skip("set CF_BENCH_BOOKS (or -benchlib) to the library size, e.g. 10000")
	}
	atRoot(b)
	src := benchLibrary(b, n)
	dir := src
	if writable {
		dir = b.TempDir()
		data, err := os.ReadFile(filepath.Join(src, "metadata.db"))
		if err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "metadata.db"), data, 0o644); err != nil {
			b.Fatal(err)
		}
	}
	registerCalibreDriver()
	db, err := sql.Open("sqlite3_calibre", calibreDSN(filepath.Join(dir, "metadata.db"), !writable))
	if err != nil {
		b.Fatal(err)
	}
	db.SetMaxOpenConns(1)

	origDB, origBase, origCache, origWrites, origGroups, origInline := calibreDB, baseDir, cacheDir, allowWrites, groups, categoryRefreshInline
	calibreDB, baseDir, cacheDir, allowWrites = db, dir, b.TempDir(), writable
	categoryRefreshInline = false // as the server: category lists and tag rows after answering
	groups = loadGroups(filepath.Join(b.TempDir(), groupsFileName))
	libraryCatalog.Store(nil)
	pageStoreReset()
	setupTestAppDB(b)
	b.Cleanup(func() {
		_ = catalogFlush()
		waitCategoryRefreshes()
		snapshots.Lock()
		if snapshots.timer != nil {
			snapshots.timer.Stop()
		}
		snapshots.enabled, snapshots.stale, snapshots.timer = false, false, nil
		snapshots.Unlock()
		recIndexNow.Store(nil)
		libraryCatalog.Store(nil)
		pageStoreReset()
		calibreDB, baseDir, cacheDir, allowWrites, groups, categoryRefreshInline = origDB, origBase, origCache, origWrites, origGroups, origInline
		db.Close()
	})
	return &benchLib{n: n, dir: dir, db: db}
}

// catalog builds the library's catalog and installs it, with its pages, as
// a start does.
func (l *benchLib) catalog(b *testing.B) *catalog {
	b.Helper()
	c, err := buildCatalog(l.db)
	if err != nil {
		b.Fatal(err)
	}
	libraryCatalog.Store(c)
	pagesMu.Lock()
	_, err = writePagesFromCatalog(c)
	pagesMu.Unlock()
	if err != nil {
		b.Fatal(err)
	}
	return c
}

// sample is k books spread over the catalog, the same every run.
func (l *benchLib) sample(c *catalog, k int) []*catalogBook {
	var out []*catalogBook
	for i := 0; i < len(c.books) && len(out) < k; i += max(1, len(c.books)/k) {
		out = append(out, &c.books[i])
	}
	return out
}

// Cold start: no snapshot, every table read from metadata.db (buildCatalog);
// then what a cold start also does: save the snapshot.
func BenchmarkLibStartupCold(b *testing.B) {
	l := setupBenchLib(b, false)
	b.Run("read catalog", func(b *testing.B) {
		for b.Loop() {
			db, err := sql.Open("sqlite3", calibreDSN(filepath.Join(l.dir, "metadata.db"), true))
			if err != nil {
				b.Fatal(err)
			}
			if _, err := buildCatalog(db); err != nil {
				b.Fatal(err)
			}
			db.Close()
		}
	})
	c, err := buildCatalog(l.db)
	if err != nil {
		b.Fatal(err)
	}
	key, ok, err := currentLibraryKey()
	if err != nil || !ok {
		b.Fatal("library key", ok, err)
	}
	b.Run("save snapshot", func(b *testing.B) {
		for b.Loop() {
			if err := writeCatalogSnapshot(c, key); err != nil {
				b.Fatal(err)
			}
		}
	})
	if info, err := os.Stat(catalogSnapshotPath()); err == nil {
		b.Logf("catalog.snap: %.1f MB for %d books", float64(info.Size())/(1<<20), len(c.books))
	}
}

// Warm start: the catalog from its snapshot (metadata.db unchanged), and
// the whole startup page step (writeLibraryPages: snapshot, page files,
// featured shelves, tag rows).
func BenchmarkLibStartupSnapshot(b *testing.B) {
	l := setupBenchLib(b, false)
	c, err := buildCatalog(l.db)
	if err != nil {
		b.Fatal(err)
	}
	key, ok, err := currentLibraryKey()
	if err != nil || !ok {
		b.Fatal("library key", ok, err)
	}
	if err := writeCatalogSnapshot(c, key); err != nil {
		b.Fatal(err)
	}
	b.Run("load snapshot", func(b *testing.B) {
		for b.Loop() {
			if _, ok := loadCatalogSnapshot(key); !ok {
				b.Fatal("snapshot not used")
			}
		}
	})
	b.Run("writeLibraryPages", func(b *testing.B) {
		before := catalogBuilds.Load()
		for b.Loop() {
			if err := writeLibraryPages(); err != nil {
				b.Fatal(err)
			}
		}
		if catalogBuilds.Load() != before {
			b.Fatal("read the library instead of the snapshot")
		}
	})
}

// Every page file (Latest and Shuffle) from the catalog: from nothing, as
// at startup, and again unchanged (compared, not stored), as after an
// upload that changed nothing on most pages.
func BenchmarkLibWritePages(b *testing.B) {
	l := setupBenchLib(b, false)
	c := l.catalog(b)
	pagesMu.Lock()
	defer pagesMu.Unlock()
	b.Run("from scratch", func(b *testing.B) {
		for b.Loop() {
			pageStoreReset()
			if _, err := writePagesFromCatalog(c); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("unchanged", func(b *testing.B) {
		for b.Loop() {
			if _, err := writePagesFromCatalog(c); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// One book edited in metadata.db, then what the editor does after its
// write: catalogChanged + refreshPagesFor (the catalog's copy and re-read,
// the follow-ups, patching its Latest and Shuffle pages).
func BenchmarkLibRefreshPagesFor(b *testing.B) {
	l := setupBenchLib(b, true)
	c := l.catalog(b)
	books := l.sample(c, 64)
	i := 0
	for b.Loop() {
		bk := books[i%len(books)]
		i++
		b.StopTimer()
		if _, err := l.db.Exec(`UPDATE books SET title = ? WHERE id = ?`, fmt.Sprintf("Edited %d", i), bk.ID); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		catalogChanged(bk.UUID)
		refreshPagesFor(bk.UUID)
	}
}

// The editor's Apply for one book, through its handler: the edit-log
// snapshots, the write (metadata.db and metadata.opf), the catalog and the
// pages. The category lists and tag rows follow in the background, as they
// do, and are waited for between saves (untimed): a save made while they
// run waits for metadata.db's one connection (CategoryList/all).
func BenchmarkLibEditorSave(b *testing.B) {
	l := setupBenchLib(b, true)
	c := l.catalog(b)
	books := l.sample(c, 128)
	for _, bk := range books {
		if err := os.MkdirAll(filepath.Join(l.dir, bk.Path), 0o755); err != nil {
			b.Fatal(err)
		}
	}
	if err := trackLibraryChanges(); err != nil {
		b.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /metadata/{uuid}/apply", applyMetadataHandler)
	i := 0
	save := func(b *testing.B) {
		bk := books[i%len(books)]
		i++
		body := fmt.Sprintf(`{"title": %q, "creators": %q, "subjects": "Fantasy, Edited %d", "publisher": "Bench Press",
			"languages": "eng", "description": "<p>Edited %d</p>", "identifiers": [{"scheme": "isbn", "value": "9780261102217"}]}`,
			bk.Title+fmt.Sprintf(" (edited %d)", i), bk.Authors, i%7, i)
		b.StopTimer()
		body = withToken(b, bk.UUID, body) // as the editor page was made
		b.StartTimer()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/metadata/"+bk.UUID+"/apply", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			b.Fatalf("apply: %d %s", rec.Code, rec.Body)
		}
	}
	for b.Loop() {
		save(b)
		b.StopTimer()
		waitCategoryRefreshes()
		b.StartTimer()
	}
}

// Rebuilding a category's list (the Authors, Tags… pages), run after an
// edit that changed its names: counted from the catalog (categoryItems),
// checked first against metadata.db's lists; and, for comparison, all five
// through metadata.db as before (sql/all).
func BenchmarkLibCategoryList(b *testing.B) {
	l := setupBenchLib(b, false)
	cat := l.catalog(b)
	for _, c := range categories {
		got, ok := cat.categoryItems(c)
		if want := queryRawItemsSQL(c); !ok || !reflect.DeepEqual(got, want) {
			b.Fatalf("%s: the catalog's list (%d) isn't metadata.db's (%d)", c.Plural, len(got), len(want))
		}
	}
	if catalogForCategories() == nil {
		b.Fatal("the catalog isn't used")
	}
	for _, c := range categories {
		b.Run(c.Plural, func(b *testing.B) {
			for b.Loop() {
				refreshAggregateCache(c)
			}
		})
	}
	b.Run("all", func(b *testing.B) {
		for b.Loop() {
			for _, c := range categories {
				refreshAggregateCache(c)
			}
		}
	})
	b.Run("sql/all", func(b *testing.B) {
		for b.Loop() {
			for _, c := range categories {
				queryRawItemsSQL(c)
			}
		}
	})
}

// Recommended for a user with a few dozen marks: with the index made
// first (the first /api/me/home after a catalog change) and with it made.
func BenchmarkLibRecommend(b *testing.B) {
	l := setupBenchLib(b, false)
	c := l.catalog(b)
	books := l.sample(c, 60)
	var m readingMarks
	m.Reading = map[string]*float64{}
	for i, bk := range books {
		switch {
		case i < 3:
			p := 0.4
			m.Reading[bk.UUID] = &p
		case i < 25:
			m.Finished = append(m.Finished, bk.UUID)
		case i < 35:
			m.Wanted = append(m.Wanted, bk.UUID)
		case i < 40:
			m.Favorites = append(m.Favorites, bk.UUID)
		case i < 42:
			m.Dropped = append(m.Dropped, bk.UUID)
		}
	}
	rng := rand.New(rand.NewPCG(1, 2))
	b.Run("index+rank", func(b *testing.B) {
		for b.Loop() {
			recIndexNow.Store(nil)
			if l, _ := rankRecs(m, nil, nil, rng); l.len() == 0 {
				b.Fatal("no recommendations")
			}
		}
	})
	b.Run("rank", func(b *testing.B) {
		for b.Loop() {
			rankRecs(m, nil, nil, rng)
		}
	})
}

// Checking a book about to be added for duplicates: the upload path
// (findDuplicates: metadata.db, a LIKE over every title) and the queue's
// approve path (libraryDuplicates: the catalog's title index).
func BenchmarkLibDuplicateCheck(b *testing.B) {
	l := setupBenchLib(b, false)
	if err := trackLibraryChanges(); err != nil {
		b.Fatal(err)
	}
	c := l.catalog(b)
	books := l.sample(c, 32)
	tmp := filepath.Join(b.TempDir(), "new.epub")
	if err := os.WriteFile(tmp, []byte("not really an epub"), 0o644); err != nil {
		b.Fatal(err)
	}
	files := []dupFile{{Path: tmp, Format: "epub"}}
	authors := func(bk *catalogBook) []string { return splitAuthors(bk.Authors) }
	b.Run("build index", func(b *testing.B) {
		for b.Loop() {
			dupIndexCache.Lock()
			dupIndexCache.idx = nil
			dupIndexCache.Unlock()
			currentDupIndex()
		}
	})
	b.Run("rebuild index", func(b *testing.B) {
		// After one book's title is edited: the catalog's copy (as
		// applyCatalogChanges makes) and the index built again from the
		// last one's titles.
		prev := currentDupIndex()
		i := 0
		for b.Loop() {
			b.StopTimer()
			next := *prev.cat
			next.books = slices.Clone(prev.cat.books)
			next.books[i%len(next.books)].Title += " (edited)"
			i++
			b.StartTimer()
			buildDupIndex(&next, prev)
		}
	})
	b.Run("metadata.db", func(b *testing.B) {
		i := 0
		for b.Loop() {
			bk := books[i%len(books)]
			i++
			if _, err := findDuplicates(l.db, l.dir, bk.Title, authors(bk), files, ""); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("catalog index", func(b *testing.B) {
		currentDupIndex() // made once per catalog: "build index"
		i := 0
		for b.Loop() {
			bk := books[i%len(books)]
			i++
			check, err := libraryDuplicates(l.dir, bk.Title, authors(bk), files)
			if err != nil || !check.found() {
				b.Fatal("not found", err)
			}
		}
	})
}

// Thumbnail throughput with imageSem at different sizes: 32 requests at a
// time (a few browsers scrolling) for k full-size covers none of which has
// a thumbnail yet, through coverThumbHandler. The covers are read through
// the page cache after the first round, so this is the CPU side: a cold
// hard disk adds its seeks on top.
func BenchmarkLibThumbnails(b *testing.B) {
	if benchLibBooks() <= 0 {
		b.Skip("set CF_BENCH_BOOKS (or -benchlib) to run the Lib benchmarks")
	}
	atRoot(b)
	const k = 192
	dir := benchThumbCovers(b, k)
	origBase, origCache, origSem := baseDir, cacheDir, imageSem
	baseDir = dir
	b.Cleanup(func() { baseDir, cacheDir, imageSem = origBase, origCache, origSem })
	var uuids []string
	for i := range k {
		u := fmt.Sprintf("0b5e3c1e-0000-4000-8000-%012d", i)
		uuids = append(uuids, u)
		uuidPathIndex.Store(u, fmt.Sprintf("b%04d", i))
		modTimeCache.Store(u, "2026-01-01 00:00:00+00:00")
	}
	b.Cleanup(func() {
		for _, u := range uuids {
			forgetBook(u)
		}
	})
	sizes := []int{1, 4, 8, runtime.GOMAXPROCS(0), 16, 32}
	slices.Sort(sizes)
	sizes = slices.Compact(sizes) // GOMAXPROCS may be one of them
	for _, size := range sizes {
		b.Run(fmt.Sprintf("sem=%d", size), func(b *testing.B) {
			imageSem = make(chan struct{}, size)
			var total time.Duration
			for b.Loop() {
				b.StopTimer()
				cacheDir = b.TempDir()
				b.StartTimer()
				start := time.Now()
				jobs := make(chan string)
				var wg sync.WaitGroup
				for range 32 {
					wg.Go(func() {
						for u := range jobs {
							rec := httptest.NewRecorder()
							coverThumbHandler(rec, httptest.NewRequest(http.MethodGet, "/cover-thumb/"+u, nil).WithContext(context.Background()))
							if rec.Code != http.StatusOK {
								b.Errorf("%s: %d", u, rec.Code)
							}
							_, _ = io.Copy(io.Discard, bytes.NewReader(rec.Body.Bytes()))
						}
					})
				}
				for _, u := range uuids {
					jobs <- u
				}
				close(jobs)
				wg.Wait()
				total += time.Since(start)
			}
			b.ReportMetric(float64(k*b.N)/total.Seconds(), "thumbs/s")
		})
	}
}
