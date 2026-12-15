package main

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestDiscoverPage(t *testing.T) {
	db := catalogFixture(t)
	t.Chdir(t.TempDir())
	for i := range 3 {
		addTestBook(t, db, "Book "+strconv.Itoa(i), []string{"Author " + strconv.Itoa(i)}, []string{"T"}, "")
	}
	if err := writeLibraryPages(); err != nil {
		t.Fatal(err)
	}
	preloadCaches()
	t.Cleanup(refreshAllCaches)
	origReg, origCat, origRead := allowRegistrations, publicCatalog, publicRead
	t.Cleanup(func() { allowRegistrations, publicCatalog, publicRead = origReg, origCat, origRead })

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux := http.NewServeMux()
		mux.HandleFunc("/", indexHandler)
		mux.HandleFunc("GET /books", latestHandler)
		mux.HandleFunc("GET /latest", latestRedirectHandler)
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	allowRegistrations, publicCatalog, publicRead = false, true, false
	body := get("/").Body.String()
	for _, want := range []string{
		`id="greeting-hello"`, `id="greeting-stats"`, `id="home-edit"`, `id="home-rows"`, `id="desk"`, `id="spread"`, `id="up-next"`, `id="row-unfinished"`, `id="because-rows"`,
		`data-total-books="3"`, `data-shuffle-total="3"`, `data-version="` + currentPagesVersion() + `"`,
		`id="row-shuffle"`, `id="row-latest"`, `href="/books?sort=added"`, `href="/shuffle"`, `href="/me/reading"`, `href="/me/saved"`, `id="shuffle-next"`, `id="shuffle-back"`,
		"Reading books here needs one too.", // -public without -public-read
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Discover page lacks %q", want)
		}
	}
	// Edit sits in the sticky page heading (not the top bar), and Up next has no separate Arrange button.
	if head, edit, main := strings.Index(body, `class="page-head"`), strings.Index(body, `id="home-edit"`), strings.Index(body, `<main`); head < 0 || edit < head || edit > main {
		t.Error("home-edit isn't in the sticky page heading")
	}
	if strings.Contains(body, `up-next-arrange`) {
		t.Error("Up next still has up-next-arrange button")
	}
	// New from what you follow sits above Because and Recommended, before any script runs.
	if f, b := strings.Index(body, `id="row-followed"`), strings.Index(body, `id="because-rows"`); f < 0 || f > b || !strings.Contains(body, "New from what you follow") {
		t.Error("New from what you follow isn't above Because you read")
	}
	if strings.Contains(body, "Create an account") {
		t.Error("offers registration when it's off")
	}
	allowRegistrations, publicRead = true, true
	body = get("/").Body.String()
	if !strings.Contains(body, "Create an account") || strings.Contains(body, "needs one too") {
		t.Error("registration open, -public-read: wrong account line")
	}

	// The grid moved to /latest, then to /books (All books); its old URLs
	// follow it with their filters, order and page.
	for path, want := range map[string]string{
		"/?page=3":                             "/books?page=3",
		"/latest":                              "/books",
		"/latest?tag=Humour&sort=title&page=2": "/books?tag=Humour&sort=title&page=2",
	} {
		if rec := get(path); rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != want {
			t.Errorf("%s: %d %q, want %s", path, rec.Code, rec.Header().Get("Location"), want)
		}
	}
	body = get("/books").Body.String()
	if !strings.Contains(body, `data-page-url="/pages/page{n}.json?v=`) || !strings.Contains(body, `data-total-books="3"`) ||
		!strings.Contains(body, `href="/books" aria-current="page">All books</a>`) {
		t.Errorf("/books: %s", body)
	}
	// Its heading is the sort select, with the orders named as headings.
	if !strings.Contains(body, `<h1 class="sort-heading"><span class="sr-only">All books: </span><span class="sort-heading-pick"><span class="sort-heading-name" aria-hidden="true">Recently added</span><select class="grid-sort-select"`) ||
		!strings.Contains(body, `>Title A–Z</option>`) || strings.Contains(body, "<label>Sort by") ||
		!strings.Contains(body, `<button type="button" class="sort-dir" aria-pressed="false"`) {
		t.Errorf("/books heading: %s", body)
	}
	if rec := get("/nope"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown path: %d", rec.Code)
	}
}

func TestCountLabel(t *testing.T) {
	for n, want := range map[int]string{0: "0 books", 1: "1 book", 999: "999 books", 1000: "1,000 books", 48211: "48,211 books", 1234567: "1,234,567 books"} {
		if got := countLabel(n, "book", "books"); got != want {
			t.Errorf("countLabel(%d) = %q, want %q", n, got, want)
		}
	}
}
