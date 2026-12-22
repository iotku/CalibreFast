# Performance: measurements and decisions

How performance is measured, the numbers, and what was tried and settled. The targets, and whether they're met, are in [GOALS.md](../GOALS.md).

What the numbers don't show: the library is often on a hard disk that has gone to sleep (15 s to wake is common) and visitors may be on a phone network or behind an HTTP/1.1 proxy, which allows about six requests at once. That's why the catalog is held in memory, thumbnails are kept in a cache folder that should be on an SSD (`-cachedir`), and covers that scroll out of view are cancelled.

## Large-library benchmarks

`server/benchlib_bench_test.go` measures what a big library costs, through the server's own functions, on a synthetic library (`server/benchlib_test.go`): a `metadata.db` with Calibre's real schema (`TestData/calibre-schema.sql`) and N books. At 100k books that's about 27k authors (half the books by a few prolific ones, 2% of authors with a comma in their name, stored as `|`), 6.6k series with numbers, 12k tags (a long tail, 0–8 a book), 2.5k publishers, ten languages, ISBN-13s and other identifiers, formats, descriptions, ratings, and a small `cover.jpg` per book (`CF_BENCH_COVERS=0` leaves them out). The thumbnail benchmark has its own 192 full-size covers (1200×1800, ~600 KB each).

They never run in a normal `go test`: benchmarks need `-bench`, and these skip unless a size is given. The library is generated once per size (about 40 s at 100k books, 500 MB with covers) and kept in `CF_BENCH_DIR` (default: the user cache dir, `calibrefast-bench/`), named by size and `benchLibVersion`, so reruns start at once.

```sh
tools/bench-library.sh                  # 10k and 100k books, a table like the one below
tools/bench-library.sh 50000            # other sizes
BENCH='Lib(EditorSave|RefreshPagesFor)' BENCHTIME=20x tools/bench-library.sh 100000
# or directly (benchstat-friendly):
CF_BENCH_BOOKS=100000 go test -tags sqlite_fts5 ./server -run '^$' -bench '^BenchmarkLib' -benchtime 5x
```

Run it before and after a change that could slow any of these, at the library size you care about.

| Benchmark | What it measures |
|---|---|
| StartupCold/read catalog | `buildCatalog`: every table of `metadata.db`, no snapshot (a first start, or after Calibre changed the library) |
| StartupCold/save snapshot | `writeCatalogSnapshot`, which a cold start does after reading |
| StartupSnapshot/load snapshot | `loadCatalogSnapshot`: the catalog when `metadata.db` hasn't changed |
| StartupSnapshot/writeLibraryPages | the whole startup page step from the snapshot: catalog, page files, featured shelves, tag rows |
| WritePages/from scratch, unchanged | `writePagesFromCatalog`: every Latest and Shuffle page; again with nothing changed (compared, not stored) |
| RefreshPagesFor | one book edited in `metadata.db`, then `catalogChanged` + `refreshPagesFor`: the catalog's copy and re-read, patching its pages |
| EditorSave | the editor's Apply (`applyMetadataHandler`) for one book, to the answer: edit-log snapshots, the write, `metadata.opf`, catalog, pages. The category lists and tag rows follow in the background, untimed |
| CategoryList/… | `refreshAggregateCache` for each category (the Authors, Tags… lists), after an edit that changes its names: counted from the catalog, checked first against the SQL's lists; `sql/all` is the five through `metadata.db` (`queryRawItemsSQL`) |
| Recommend/index+rank, rank | `rankRecs` for a user with ~40 marks: the first `/api/me/home` after a catalog change (index built), and later ones |
| DuplicateCheck/build index, rebuild index, metadata.db, catalog index | `currentDupIndex` with no index before (a start); `buildDupIndex` after one book's title was edited (the last index's main titles taken for the rest); `findDuplicates` (uploads: a `LIKE` over every title); `libraryDuplicates` (approving from the queue) once the index is built |
| Thumbnails/sem=N | 32 requests at a time to `coverThumbHandler` for 192 covers with no thumbnail yet, `imageSem` sized N |

### Results, 2026-12-22

The same machine, libraries and method as below, with nothing else running (load average about 4), at the commit that added this table. The largest changes since the 2026-12-18 table: the category lists are counted from the catalog, and the duplicate index is built without regular expressions. Loading the snapshot is slower because it now packs the catalog to save memory.

| Benchmark | 10000 books | 100000 books | 2026-12-18, 100000 |
|---|---:|---:|---:|
| StartupCold/read catalog | 90 ms | 1038 ms | 1164 ms |
| StartupCold/save snapshot | 5 ms | 55 ms | 98 ms |
| StartupSnapshot/load snapshot | 9 ms | 108 ms | 87 ms |
| StartupSnapshot/writeLibraryPages | 21 ms | 263 ms | 298 ms |
| WritePages/from scratch | 9 ms | 122 ms | 186 ms |
| WritePages/unchanged | 8 ms | 107 ms | 144 ms |
| RefreshPagesFor | 1.3 ms | 11 ms | 13 ms |
| EditorSave | 8.1 ms | 13 ms | 12 ms |
| CategoryList/authors | 0.7 ms | 8.9 ms | 50 ms |
| CategoryList/tags | 0.4 ms | 5.6 ms | 167 ms |
| CategoryList/all | 1.6 ms | 20 ms | 246 ms |
| CategoryList/sql/all (the old way, for comparison) | 11 ms | 213 ms | – |
| Recommend/index+rank | 3.1 ms | 32 ms | 42 ms |
| Recommend/rank | 1.3 ms | 1.5 ms | 1.5 ms |
| DuplicateCheck/build index | 1.6 ms | 17 ms | 201 ms |
| DuplicateCheck/rebuild index | 0.3 ms | 6.3 ms | – |
| DuplicateCheck/catalog index | 0.1 ms | 0.3 ms | 0.3 ms |
| Thumbnails/sem=1 | 23/s | 23/s | 21/s |
| Thumbnails/sem=10 (`GOMAXPROCS`) | 138/s | 135/s | 116/s |
| Thumbnails/sem=32 | 141/s | 138/s | 104/s |

Five runs a row, so differences under about 20% are noise. EditorSave is from a separate run of the same day.

### Results, 2026-12-18

Apple M4 (4 performance and 6 efficiency cores, `GOMAXPROCS` 10), 16 GB, macOS 27.3, Go 1.27.4. Libraries, covers and caches on the internal SSD. `-benchtime 5x`. The machine was doing other work at the same time (load average 6–12): runs differed by up to ~20%, and the thumbnail rates above 8 slots by more, without a consistent order. Files were read through a warm page cache: the "cold" start is cold for CalibreFast (no snapshot), not for the disk, so a hard disk, above all one asleep, adds its seeks and spin-up on top. `metadata.db` is 12 MB at 10k books and 126 MB at 100k.

| Benchmark | 10000 books | 100000 books |
|---|---:|---:|
| StartupCold/read catalog | 88 ms | 1164 ms |
| StartupCold/save snapshot | 8 ms | 98 ms |
| StartupSnapshot/load snapshot | 7 ms | 87 ms |
| StartupSnapshot/writeLibraryPages | 23 ms | 298 ms |
| WritePages/from scratch | 12 ms | 186 ms |
| WritePages/unchanged | 9 ms | 144 ms |
| RefreshPagesFor | 0.9 ms | 13 ms |
| EditorSave | 3.5 ms | 12 ms |
| CategoryList/authors | 3.7 ms | 50 ms |
| CategoryList/publishers | 1.1 ms | 21 ms |
| CategoryList/tags | 5.9 ms | 167 ms |
| CategoryList/languages | 0.7 ms | 7 ms |
| CategoryList/series | 1.0 ms | 13 ms |
| CategoryList/all | 12 ms | 246 ms |
| Recommend/index+rank | 3.3 ms | 42 ms |
| Recommend/rank | 1.4 ms | 1.5 ms |
| DuplicateCheck/build index | 19 ms | 201 ms |
| DuplicateCheck/build index (since: `splitTitle` without regexps) | 1.8 ms | 20 ms |
| DuplicateCheck/rebuild index (since) | 0.3 ms | 5.6 ms |
| DuplicateCheck/metadata.db | 1.7 ms | 16 ms |
| DuplicateCheck/catalog index | 0.1 ms | 0.3 ms |
| Thumbnails/sem=1 | 22/s | 21/s |
| Thumbnails/sem=4 | 71/s | 73/s |
| Thumbnails/sem=8 | 110/s | 103/s |
| Thumbnails/sem=10 (`GOMAXPROCS`) | 116/s | 116/s |
| Thumbnails/sem=16 | 112/s | 108/s |
| Thumbnails/sem=32 | 114/s | 104/s |

What this answers:

- **`imageSem`: leave it at `GOMAXPROCS`.** Thumbnail throughput grows with slots up to the core count (21/s with one, 73/s with four, 116/s with ten) and stays flat above it (104–112/s at 16 and 32, within the noise). A thumbnail is ~45 ms of CPU (decode, scale, encode a 1200×1800 cover), and the read is a small part of it, so faster storage doesn't make more slots pay: the cores are the limit. On a hard disk more slots would only mean more seeking between covers at once. Not measured: a cold hard disk (to try it, put `CF_BENCH_DIR` on that disk and run `sudo purge` before `BENCH=LibThumbnails`).
- **Loading the database into memory** is what the catalog does, and it's what a large library needs: 1.2 s to read 100k books from `metadata.db` (warm page cache; much more from a sleeping disk), 87 ms from the snapshot, and the whole startup page step from the snapshot is 0.3 s. Page loads read nothing from the library.
- **Authors and tags are cached now** (the category lists, `aggregate.go`). Rebuilding all five after an edit that changes every kind of name was 0.25 s at 100k books, two thirds of it the tag list's query, over `metadata.db`'s one connection: a save or a filtered page in that quarter second waited for it. They're counted from the catalog now (see below).
- **Edits are cheap at 100k books:** the editor answers in ~12 ms, and patching the pages (`refreshPagesFor`) is ~13 ms, mostly copying the catalog.
- **The duplicate index was the slow part of an approve after a change:** 0.2 s at 100k books to rebuild `dupIndex`, nearly all of it `splitTitle`'s regular expressions on every title, paid by the first approve (or `/api/imports` recheck) after any catalog change. A check after that is 0.3 ms, against 16 ms through `metadata.db`. Fixed since (rows marked "since", same machine, measured the same day): `splitTitle` scans by hand (1.5 µs → 0.12 µs a title, 6 allocations → 1; `BenchmarkSplitTitle`), with the expressions kept in `title_match_test.go` and checked against it on every rune, 200k random titles and a fuzz target; the slot lists share one array; and an index built after a change takes each book's main title from the last one when its title is the same. A first build is 20 ms at 100k books, one after an edit 5.6 ms, most of it filling the map.
- **Category lists from the catalog** (2026-12-18, later): `categoryItems` (`server/category_catalog.go`) counts the five lists from the catalog's books instead of a `GROUP BY` over each link table, with the same names, sort keys, counts and order (ties by id, as SQLite returned them; the SQL now says `ORDER BY count DESC, t.id`). The catalog gained `seriesSorts` and `publisherSorts` (snapshot version 9, so the first start after the upgrade reads `metadata.db` once). The rebuild no longer touches `metadata.db`'s connection, except to apply the catalog's own queued changes first. Same machine, master and this change run back to back (load average 10–15, two rounds each; `sql/all` is the old queries alone, without the JSON and display work):

  | CategoryList | before, 10k | after, 10k | before, 100k | after, 100k |
  |---|---:|---:|---:|---:|
  | authors | 6.1 ms | 2.9 ms | 48–54 ms | 11–13 ms |
  | publishers | 2.2 ms | 0.1 ms | 13–17 ms | 1.7 ms |
  | tags | 9.1 ms | 1.8 ms | 160–174 ms | 8–13 ms |
  | languages | 1.2 ms | 0.1 ms | 7–11 ms | 1.1–1.3 ms |
  | series | 1.3 ms | 0.6 ms | 13–14 ms | 3.4 ms |
  | all | 17 ms | 2.4 ms | 227–268 ms | 26–30 ms |

  At 100k a third of what's left is JSON (`json.Marshal` of 27k authors) and the display items. `StartupCold/read catalog` with the two sort columns: 1.03 s against 1.00 s, within the noise.
- **Recommendations** are 42 ms for the first `/api/me/home` after a catalog change (the index) and 1.5 ms after.
- **Memory** (2026-12-18, 68k books, synthetic library without covers, a restart from the snapshot, measured with a pprof build): the live heap was 161 MB, and Go kept another ~75 MB of freed pages after the startup build, with the next GC at 320 MB. On Linux an idle server's RSS settles near that next-GC mark, so ~500 MB once caches fill. Four changes, none on a request's path: the three per-book `sync.Map`s (`uuidPathIndex`, `modTimeCache`, `bookPages`) became plain maps behind a RWMutex (`stringMap`, ~24 MB → ~14 MB); grid pages are held gzipped only, compressed in the background after each put (~33 MB → ~6 MB; edits and non-gzip requests unzip); browser assets that gzip makes smaller are held only gzipped, the plain file read again from the binary when asked for; and `releaseMemorySoon` returns freed pages to the system 30 s after the startup build or a library re-read. After: 115 MB live, ~7 MB of freed pages kept, next GC at 229 MB. `StartupSnapshot/writeLibraryPages` 170–200 ms against 186 ms before (pooled gzip writers; without the pool it was 235–254 ms), `RefreshPagesFor` 8.0 ms against 8.1 ms. What's left is mostly the catalog (~60 MB) and the category caches. macOS `ps` RSS isn't a useful measure here: it compresses an idle process's memory.
- **Packing the catalog** (2026-12-19, 100k books, same machine): read from the snapshot (gob) or `metadata.db`, every string and small slice of every book was an allocation of its own, about 1.7 million. `catalog.compact` (`server/catalog_compact.go`) copies the strings into shared 64 KB blocks (not one block, so a string a cache keeps past the catalog pins 64 KB, not all of it), keeps one copy of values that repeat (author lists, publication dates, formats, custom-column values, a sort equal to its title or name), puts each book's id and string slices in shared arrays (capacity = length, so an append copies), trims the books array's spare room, and moves `Rating` beside the other small fields (376 → 368 bytes a book). Catalog heap 89.4 MB → 75.3 MB. `load snapshot` 85 → ~110 ms (the packing), `save snapshot` 77 → 59 ms, `RefreshPagesFor` 12.2 → 9.9 ms (a smaller array to copy). What's left is mostly the books array itself (~37 MB): seven slice headers (168 bytes) and three grid-only fields (`Why`, `SeriesCard`, `Placeholder`, 32 bytes) a book.
- **Shared JS chunks: measured, not done** (2026-12-19). esbuild's `Splitting` gives the main pages 20–30 extra requests (`app-htmx` 28, `discover` 30, `user` 22) and makes a first load ~30% bigger gzipped (`app-htmx` 59 → 77 KB, `discover` 67 → 84 KB): gzip compresses small files worse.
- **Cover priority** (2026-12-19): the grid's and Discover's download queues start on-screen covers with `fetchpriority="high"`, the rest `low` (they were all `low`).
- **h2c** (2026-12-19): the server accepts HTTP/2 without TLS from a proxy (`-http2-cleartext`, on by default). It does nothing behind Cloudflare Tunnel, whose HTTP/2 to the origin needs HTTPS; Caddy and Traefik can use it.
