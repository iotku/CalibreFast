//go:build sqlite_fts5 || fts5

package main

// A synthetic large library for the Lib benchmarks (benchlib_bench_test.go):
// a metadata.db with Calibre's real schema (TestData/calibre-schema.sql)
// and N books, with the shapes a big library has: prolific authors and a
// long tail of one-book ones (some with a comma in their name, stored as
// "|" as Calibre does), series with numbers, a long tail of tags, publishers,
// languages, identifiers (valid ISBN-13s), formats, descriptions, ratings,
// and a small cover.jpg in each book's folder.
//
// Nothing here runs in a normal `go test`: the library is only made when a
// benchmark asks for one and CF_BENCH_BOOKS (or -benchlib) says how big.
// It's kept between runs in CF_BENCH_DIR (default: the user cache dir,
// calibrefast-bench/), keyed by the book count and benchLibVersion, so a
// rerun starts at once. Change benchLibVersion whenever the generator's
// output changes. See docs/notes/Performance.md for how to run them.

import (
	"bytes"
	"database/sql"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// benchLibVersion: bump when the generated library changes.
const benchLibVersion = 2 // 2: fewer shared titles, a longer tail of authors

var benchLibFlag = flag.Int("benchlib", 0, "books in the synthetic library for the Lib benchmarks (or CF_BENCH_BOOKS); 0: skip them")

// benchLibBooks is the size asked for, 0 when the Lib benchmarks are off.
func benchLibBooks() int {
	if *benchLibFlag > 0 {
		return *benchLibFlag
	}
	n, _ := strconv.Atoi(os.Getenv("CF_BENCH_BOOKS"))
	return n
}

// benchLibCovers: CF_BENCH_COVERS=0 makes the library without cover.jpg
// files (faster to make; the thumbnail benchmark has its own covers).
func benchLibCovers() bool { return os.Getenv("CF_BENCH_COVERS") != "0" }

func benchCacheRoot(tb testing.TB) string {
	if d := os.Getenv("CF_BENCH_DIR"); d != "" {
		return d
	}
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "calibrefast-bench")
}

// benchLibrary is the cached library of n books (made first if missing):
// the directory holding metadata.db and the book folders.
func benchLibrary(tb testing.TB, n int) string {
	tb.Helper()
	name := fmt.Sprintf("lib-v%d-n%d", benchLibVersion, n)
	if !benchLibCovers() {
		name += "-nocovers"
	}
	dir := filepath.Join(benchCacheRoot(tb), name)
	if _, err := os.Stat(filepath.Join(dir, ".complete")); err == nil {
		return dir
	}
	start := time.Now()
	tmp := dir + ".partial"
	if err := os.RemoveAll(tmp); err != nil {
		tb.Fatal(err)
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := generateBenchLibrary(tmp, n, benchLibCovers()); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, ".complete"), nil, 0o644); err != nil {
		tb.Fatal(err)
	}
	os.RemoveAll(dir)
	if err := os.Rename(tmp, dir); err != nil {
		tb.Fatal(err)
	}
	tb.Logf("generated a %d-book library in %s: %s", n, time.Since(start).Round(time.Millisecond), dir)
	return dir
}

// calibreSchemaSQL is TestData/calibre-schema.sql without the tables
// SQLite makes itself (setupRealCalibreLibrary does the same).
func calibreSchemaSQL() (string, error) {
	schema, err := os.ReadFile(filepath.Join(benchRepoRoot(), "TestData", "calibre-schema.sql"))
	if err != nil {
		return "", err
	}
	var stmts []string
	for _, line := range strings.Split(string(schema), "\n") {
		if strings.HasPrefix(line, "CREATE TABLE sqlite_sequence") || shadowTableRe.MatchString(line) {
			continue
		}
		stmts = append(stmts, line)
	}
	return strings.Join(stmts, "\n"), nil
}

// benchRepoRoot: the tests run from the repository root (main_test.go).
func benchRepoRoot() string { d, _ := os.Getwd(); return d }

var (
	benchFirst = strings.Fields(`James Mary John Patricia Robert Jennifer Michael Linda William Elizabeth David Barbara
		Richard Susan Joseph Jessica Thomas Sarah Charles Karen Christopher Nancy Daniel Lisa Matthew Margaret Anthony
		Betty Mark Sandra Donald Ashley Steven Dorothy Paul Kimberly Andrew Emily Joshua Donna Kenneth Michelle Kevin
		Carol Brian Amanda George Melissa Edward Deborah Ronald Stephanie Timothy Rebecca Jason Laura Ursula Hugh
		Haruki Chimamanda Jorge Gabriel Isabel Naguib Orhan Wisława Yasunari Kazuo Olga Svetlana Toni Octavia`)
	benchLast = strings.Fields(`Smith Johnson Williams Brown Jones Garcia Miller Davis Rodriguez Martinez Hernandez
		Lopez Gonzalez Wilson Anderson Thomas Taylor Moore Jackson Martin Lee Perez Thompson White Harris Sanchez Clark
		Ramirez Lewis Robinson Walker Young Allen King Wright Scott Torres Nguyen Hill Flores Green Adams Nelson Baker
		Hall Rivera Campbell Mitchell Carter Roberts Ashton Le_Guin Murakami Adichie Borges Márquez Allende Mahfouz
		Pamuk Szymborska Kawabata Ishiguro Tokarczuk Alexievich Morrison Butler Pratchett Tolkien Gaiman Jemisin`)
	benchAdj = strings.Fields(`Silent Crimson Last Hidden Broken Golden Distant Forgotten Burning Hollow Iron Glass
		Winter Summer Midnight Endless Fallen Secret Lost Wild Quiet Dark Bright Shattered Sleeping Northern Silver
		Bitter Sacred Restless Drowned Painted Final First Long Strange Little Great Empty`)
	benchNoun = strings.Fields(`Kingdom River Garden Empire Mirror Shadow Crown City House Sea Night Road Stars
		Storm Tower Island Forest Engine Letters Bones Machine Library Daughter Son Queen King Witch Station Harbor
		Archive Orchard Atlas Lantern Covenant Inheritance Clockwork Labyrinth Wolves Ashes Echoes Gods Ghosts`)
	benchGenres = strings.Fields(`Fiction Fantasy Science_Fiction Mystery Thriller Romance Horror Historical
		Biography History Nonfiction Young_Adult Classics Literary Poetry Philosophy Science Memoir Humor Crime
		Adventure Dystopia Short_Stories Graphic_Novels Self-Help Travel Psychology Politics Economics Religion`)
	benchLangs = []string{"eng", "fra", "deu", "spa", "jpn", "ita", "rus", "zho", "por", "nld"}
)

var benchSyllables = strings.Fields(`ka lo ri ven tha mor sel an dru vey ost ira bel cor nim esh tal un gar
	fen lys qua rho zan wyn`)

// benchWord is a made-up name ("Velora"), so most titles differ.
func benchWord(r *rand.Rand) string {
	w := ""
	for range 2 + r.IntN(2) {
		w += pick(r, benchSyllables)
	}
	return strings.ToUpper(w[:1]) + w[1:]
}

func pick[T any](r *rand.Rand, s []T) T { return s[r.IntN(len(s))] }

// zipfIndex: an index in [0, n), small ones far likelier (s ~ 1.1), as
// how many books an author, tag or publisher has.
func zipfIndex(z *rand.Zipf) int { return int(z.Uint64()) }

// isbn13 is a valid ISBN-13 (978 prefix, check digit).
func isbn13(r *rand.Rand) string {
	d := make([]byte, 13)
	copy(d, "978")
	for i := 3; i < 12; i++ {
		d[i] = byte('0' + r.IntN(10))
	}
	sum := 0
	for i := range 12 {
		w := 1
		if i%2 == 1 {
			w = 3
		}
		sum += int(d[i]-'0') * w
	}
	d[12] = byte('0' + (10-sum%10)%10)
	return string(d)
}

// benchPathPart is a name as a folder (Calibre's ascii_filename, roughly).
func benchPathPart(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == ' ', r == '.', r == '-':
			return r
		}
		return '_'
	}, s)
	if len(s) > max {
		s = s[:max]
	}
	return strings.TrimSpace(s)
}

type benchAuthor struct{ name, sort string } // name with a real comma

func generateBenchLibrary(dir string, n int, covers bool) error {
	r := rand.New(rand.NewPCG(uint64(n), benchLibVersion))
	registerCalibreDriver()
	db, err := sql.Open("sqlite3_calibre", sqliteFileURI(filepath.Join(dir, "metadata.db"), "mode=rwc"))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	schema, err := calibreSchemaSQL()
	if err != nil {
		return err
	}
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	// Speed only while generating; the file is an ordinary rollback-journal
	// database afterwards, as Calibre leaves it.
	for _, p := range []string{`PRAGMA journal_mode = OFF`, `PRAGMA synchronous = OFF`} {
		if _, err := db.Exec(p); err != nil {
			return err
		}
	}

	// Pools: sizes grow with the library, picked from with a Zipf
	// distribution (a few prolific authors, common tags, big publishers).
	nAuthors := max(50, n*3/10)
	authors := make([]benchAuthor, 0, nAuthors)
	seen := map[string]bool{}
	for len(authors) < nAuthors {
		first, last := pick(r, benchFirst), strings.ReplaceAll(pick(r, benchLast), "_", " ")
		name := first + " " + last
		if r.IntN(3) > 0 {
			name = fmt.Sprintf("%s %c. %s", first, 'A'+rune(r.IntN(26)), last)
		}
		sort := last + ", " + strings.TrimSuffix(name, " "+last)
		switch x := r.IntN(100); {
		case x < 2: // Calibre keeps "Ashton, Hugh" as "Ashton| Hugh" (CLAUDE.md)
			name, sort = last+", "+first, last+", "+first
		case x < 3:
			name += ", Jr."
		}
		if seen[strings.ToLower(name)] {
			continue
		}
		seen[strings.ToLower(name)] = true
		authors = append(authors, benchAuthor{name, sort})
	}
	nTags := max(len(benchGenres), n/8)
	tags := make([]string, 0, nTags)
	for _, g := range benchGenres {
		tags = append(tags, strings.ReplaceAll(g, "_", " "))
	}
	for i := len(tags); i < nTags; i++ {
		tags = append(tags, fmt.Sprintf("%s %s %d", pick(r, benchAdj), strings.ToLower(pick(r, benchNoun)), i))
	}
	nPublishers := max(10, n/40)
	nSeries := max(10, n/15)

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	prep := func(q string) *sql.Stmt {
		if err != nil {
			return nil
		}
		var s *sql.Stmt
		s, err = tx.Prepare(q)
		return s
	}
	insBook := prep(`INSERT INTO books (title, timestamp, pubdate, series_index, author_sort, path, has_cover, last_modified) VALUES (?, ?, ?, ?, ?, '', ?, ?)`)
	setBook := prep(`UPDATE books SET uuid = ?, path = ? WHERE id = ?`)
	insAuthor := prep(`INSERT INTO authors (id, name, sort) VALUES (?, ?, ?)`)
	linkAuthor := prep(`INSERT INTO books_authors_link (book, author) VALUES (?, ?)`)
	insTag := prep(`INSERT INTO tags (id, name) VALUES (?, ?)`)
	linkTag := prep(`INSERT OR IGNORE INTO books_tags_link (book, tag) VALUES (?, ?)`)
	insSeries := prep(`INSERT INTO series (id, name) VALUES (?, ?)`)
	linkSeries := prep(`INSERT INTO books_series_link (book, series) VALUES (?, ?)`)
	insPub := prep(`INSERT INTO publishers (id, name) VALUES (?, ?)`)
	linkPub := prep(`INSERT INTO books_publishers_link (book, publisher) VALUES (?, ?)`)
	insLang := prep(`INSERT INTO languages (id, lang_code) VALUES (?, ?)`)
	linkLang := prep(`INSERT INTO books_languages_link (book, lang_code, item_order) VALUES (?, ?, ?)`)
	insIdent := prep(`INSERT INTO identifiers (book, type, val) VALUES (?, ?, ?)`)
	insData := prep(`INSERT INTO data (book, format, uncompressed_size, name) VALUES (?, ?, ?, ?)`)
	insComment := prep(`INSERT INTO comments (book, text) VALUES (?, ?)`)
	linkRating := prep(`INSERT INTO books_ratings_link (book, rating) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	for i, a := range authors {
		if _, err := insAuthor.Exec(i+1, authorDBName(a.name), a.sort); err != nil {
			return fmt.Errorf("author %q: %w", a.name, err)
		}
	}
	for i, t := range tags {
		if _, err := insTag.Exec(i+1, t); err != nil {
			return err
		}
	}
	for i := range nPublishers {
		if _, err := insPub.Exec(i+1, fmt.Sprintf("%s %s Press", pick(r, benchAdj), pick(r, benchNoun))+fmt.Sprintf(" %d", i)); err != nil {
			return err
		}
	}
	seriesNames := make([]string, nSeries)
	for i := range nSeries {
		seriesNames[i] = fmt.Sprintf("The %s %s Saga %d", pick(r, benchAdj), pick(r, benchNoun), i)
		if _, err := insSeries.Exec(i+1, seriesNames[i]); err != nil {
			return err
		}
	}
	for i, l := range benchLangs {
		if _, err := insLang.Exec(i+1, l); err != nil {
			return err
		}
	}
	for v := 1; v <= 10; v++ {
		if _, err := tx.Exec(`INSERT INTO ratings (id, rating) VALUES (?, ?)`, v, v); err != nil {
			return err
		}
	}

	authorZ := rand.NewZipf(r, 1.15, 2, uint64(nAuthors-1))
	// Half the books by a few prolific authors, half spread over everyone:
	// about a third as many authors as books, most with one or two.
	pickAuthor := func() int {
		if r.IntN(2) == 0 {
			return zipfIndex(authorZ)
		}
		return r.IntN(nAuthors)
	}
	tagZ := rand.NewZipf(r, 1.05, 1, uint64(nTags-1))
	pubZ := rand.NewZipf(r, 1.2, 1, uint64(nPublishers-1))
	nextInSeries := make([]float64, nSeries)
	coverJPEGs := benchSmallCovers(r)
	start := time.Date(2014, 1, 1, 0, 0, 0, 0, time.UTC)
	span := int64(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Sub(start) / time.Second)

	for i := range n {
		title := pick(r, benchAdj) + " " + pick(r, benchNoun)
		switch r.IntN(4) {
		case 0:
			title = "The " + title
		case 1:
			title = fmt.Sprintf("The %s of the %s %s", pick(r, benchNoun), pick(r, benchAdj), pick(r, benchNoun))
		case 2:
			title += ": A Novel"
		}
		// Most titles are a library's only one; a few percent are shared
		// (duplicate checks find candidates).
		if r.IntN(100) < 92 {
			title += " of " + benchWord(r)
		}
		bookAuthors := []int{pickAuthor()}
		if x := r.IntN(100); x < 12 {
			bookAuthors = append(bookAuthors, pickAuthor())
			if x < 2 {
				bookAuthors = append(bookAuthors, pickAuthor())
			}
		}
		added := start.Add(time.Duration(r.Int64N(span)) * time.Second)
		pub := time.Date(1900+r.IntN(126), time.Month(1+r.IntN(12)), 1+r.IntN(28), 0, 0, 0, 0, time.UTC)
		modified := added.Add(time.Duration(r.IntN(1000)) * time.Hour)
		hasCover := r.IntN(100) < 95
		series, index := -1, 1.0
		if r.IntN(100) < 40 {
			series = r.IntN(nSeries)
			nextInSeries[series]++
			index = nextInSeries[series]
			if r.IntN(40) == 0 {
				index -= 0.5
			}
		}
		first := authors[bookAuthors[0]]
		res, err := insBook.Exec(title, added.Format("2006-01-02 15:04:05.000000-07:00"), pub.Format("2006-01-02 15:04:05-07:00"),
			index, first.sort, hasCover, modified.Format("2006-01-02 15:04:05.000000-07:00"))
		if err != nil {
			return fmt.Errorf("book %d: %w", i, err)
		}
		id, _ := res.LastInsertId()
		uuid := fmt.Sprintf("%08x-%04x-4%03x-%04x-%012x", r.Uint32(), r.IntN(1<<16), r.IntN(1<<12), 0x8000|r.IntN(1<<14), r.Uint64()&(1<<48-1))
		path := benchPathPart(first.name, 40) + "/" + benchPathPart(title, 60) + fmt.Sprintf(" (%d)", id)
		if _, err := setBook.Exec(uuid, path, id); err != nil {
			return err
		}
		done := map[int]bool{}
		for _, a := range bookAuthors {
			if !done[a] {
				done[a] = true
				if _, err := linkAuthor.Exec(id, a+1); err != nil {
					return err
				}
			}
		}
		for range r.IntN(9) { // 0–8 tags
			if _, err := linkTag.Exec(id, zipfIndex(tagZ)+1); err != nil {
				return err
			}
		}
		if series >= 0 {
			if _, err := linkSeries.Exec(id, series+1); err != nil {
				return err
			}
		}
		if r.IntN(100) < 85 {
			if _, err := linkPub.Exec(id, zipfIndex(pubZ)+1); err != nil {
				return err
			}
		}
		lang := 1
		if r.IntN(100) >= 80 {
			lang = 2 + r.IntN(len(benchLangs)-1)
		}
		if _, err := linkLang.Exec(id, lang, 0); err != nil {
			return err
		}
		if r.IntN(100) < 3 && lang != 1 {
			if _, err := linkLang.Exec(id, 1, 1); err != nil {
				return err
			}
		}
		for _, ident := range []struct {
			typ  string
			pct  int
			make func() string
		}{
			{"isbn", 70, func() string { return isbn13(r) }},
			{"goodreads", 30, func() string { return strconv.Itoa(1000 + r.IntN(90000000)) }},
			{"amazon", 20, func() string { return fmt.Sprintf("B0%08X", r.Uint32()) }},
			{"hardcover", 10, func() string { return fmt.Sprintf("%s-%d", strings.ToLower(benchPathPart(title, 30)), r.IntN(1000)) }},
		} {
			if r.IntN(100) < ident.pct {
				if _, err := insIdent.Exec(id, ident.typ, ident.make()); err != nil {
					return err
				}
			}
		}
		fileName := benchPathPart(title, 60) + " - " + benchPathPart(first.name, 40)
		formats := 0
		for _, f := range []struct {
			format string
			pct    int
			size   int
		}{{"EPUB", 82, 900_000}, {"PDF", 25, 6_000_000}, {"MOBI", 10, 1_200_000}, {"AZW3", 5, 1_100_000}} {
			if r.IntN(100) < f.pct || (formats == 0 && f.format == "AZW3") {
				formats++
				if _, err := insData.Exec(id, f.format, f.size/2+r.IntN(f.size), fileName); err != nil {
					return err
				}
			}
		}
		if r.IntN(100) < 60 {
			desc := fmt.Sprintf("<p>In the %s %s, a %s %s must face the %s.</p><p>%s</p>",
				strings.ToLower(pick(r, benchAdj)), strings.ToLower(pick(r, benchNoun)), strings.ToLower(pick(r, benchAdj)),
				strings.ToLower(pick(r, benchNoun)), strings.ToLower(pick(r, benchNoun)), strings.Repeat("A story of loss and hope. ", 1+r.IntN(12)))
			if _, err := insComment.Exec(id, desc); err != nil {
				return err
			}
		}
		if r.IntN(100) < 30 {
			if _, err := linkRating.Exec(id, 1+r.IntN(10)); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(filepath.Join(dir, path), 0o755); err != nil {
			return err
		}
		if covers && hasCover {
			if err := os.WriteFile(filepath.Join(dir, path, "cover.jpg"), coverJPEGs[r.IntN(len(coverJPEGs))], 0o644); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if _, err := db.Exec(`PRAGMA journal_mode = DELETE`); err != nil {
		return err
	}
	_, err = db.Exec(`ANALYZE`)
	return err
}

// benchSmallCovers: a few small cover JPEGs (a few KB each, narrower than
// any thumbnail, so served as they are), shared between the books.
func benchSmallCovers(r *rand.Rand) [][]byte {
	var out [][]byte
	for range 32 {
		img := image.NewRGBA(image.Rect(0, 0, 160, 240))
		c1 := color.RGBA{uint8(r.IntN(256)), uint8(r.IntN(256)), uint8(r.IntN(256)), 255}
		for y := range 240 {
			for x := range 160 {
				img.Set(x, y, color.RGBA{c1.R - uint8(y/4), c1.G + uint8(x/4), c1.B, 255})
			}
		}
		var buf bytes.Buffer
		_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80})
		out = append(out, buf.Bytes())
	}
	return out
}

// benchThumbCovers is a folder of k full-size covers (1200×1800, about
// what Calibre's downloads are), made once and kept, for the thumbnail
// benchmark: b0001/cover.jpg, … . Cached beside the libraries.
func benchThumbCovers(tb testing.TB, k int) string {
	tb.Helper()
	dir := filepath.Join(benchCacheRoot(tb), fmt.Sprintf("covers-v%d-k%d", benchLibVersion, k))
	if _, err := os.Stat(filepath.Join(dir, ".complete")); err == nil {
		return dir
	}
	r := rand.New(rand.NewPCG(uint64(k), 7))
	for i := range k {
		d := filepath.Join(dir, fmt.Sprintf("b%04d", i))
		if err := os.MkdirAll(d, 0o755); err != nil {
			tb.Fatal(err)
		}
		const w, h = 1200, 1800
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		base := [3]int{r.IntN(200), r.IntN(200), r.IntN(200)}
		for y := range h {
			for x := range w {
				// A gradient, some bands and grain: compresses about like
				// a photographic cover (a few hundred KB at quality 90).
				band := ((x/90)+(y/130))%3*18 + r.IntN(24)
				img.Pix[img.PixOffset(x, y)+0] = uint8(min(255, base[0]+y*40/h+band))
				img.Pix[img.PixOffset(x, y)+1] = uint8(min(255, base[1]+x*40/w+band))
				img.Pix[img.PixOffset(x, y)+2] = uint8(min(255, base[2]+band))
				img.Pix[img.PixOffset(x, y)+3] = 255
			}
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "cover.jpg"), buf.Bytes(), 0o644); err != nil {
			tb.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".complete"), nil, 0o644); err != nil {
		tb.Fatal(err)
	}
	return dir
}
