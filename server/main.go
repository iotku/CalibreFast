package main

// Browser code is TypeScript (and CSS) in web/: tsc, the Go-native
// TypeScript compiler, type-checks it, then tools/jsbuild bundles and
// minifies it into static/dist/ with esbuild (see assets.go). Both are
// pinned in their own module, tools/go.mod, so they don't raise the Go
// version or dependencies needed to build the server.
//go:generate go tool -modfile=../tools/go.mod tsc -p ../tsconfig.json
//go:generate go -C ../tools run ./jsbuild

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // users' time zones (stats.go), where the system has none
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/opf"
	"github.com/mattn/go-sqlite3"
	_ "github.com/mattn/go-sqlite3"
)

var (
	calibreDB *sql.DB
	SiteTitle = "Library"
)

var (
	baseDir  string
	cacheDir string
	hostPort string

	// allowWrites enables every operation that changes the library on disk
	// (metadata edits, uploads, covers, groups). Off by default: there is no
	// authentication, so anyone who can reach the server could otherwise
	// modify the library.
	allowWrites bool
)

// csrfProtect rejects cross-origin state-changing requests (POST, PUT,
// DELETE, PATCH) from browsers, using Sec-Fetch-Site / Origin. Without it,
// any website open in the user's browser could submit uploads or metadata
// edits to a server on their network while -allow-writes is on. Same-origin
// requests and non-browser clients (no such headers, e.g. curl) pass; GET and
// HEAD always pass, so every write handler must reject GET (they do).
func csrfProtect(h http.Handler) http.Handler {
	p := http.NewCrossOriginProtection()
	p.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.InfoContext(r.Context(), "blocked cross-origin", "method", logsafe.Text(r.Method), "path", logsafe.Text(loggedPath(r.URL.Path)), "origin", logsafe.Text(r.Header.Get("Origin")), "sec_fetch_site", logsafe.Text(r.Header.Get("Sec-Fetch-Site")))
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
	}))
	return p.Handler(h)
}

const readOnlyMessage = "This library is read-only. Restart the server with -allow-writes to enable editing, uploads and grouping."

// requireWrites refuses a handler unless the server was started with
// -allow-writes. Enforced server-side; hiding the UI is only cosmetic.
//
// Library changes need BOTH: the server started with -allow-writes (a
// server-wide kill switch) AND a signed-in admin. Anonymous visitors and
// regular users can never modify metadata.db or files in the library.
// These are the changes only admins make; editors get requireEditor's
// routes (routes.go), whose changes an admin can undo (editlog.go).
func requireWrites(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Anyone but an admin gets the same 404 as an unknown path, so the
		// editing routes don't show up to someone probing the server.
		if u := currentUser(r); u == nil || !u.IsAdmin {
			http.NotFound(w, r)
			return
		}
		if !allowWrites {
			http.Error(w, readOnlyMessage, http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

var registerCalibreOnce sync.Once

func registerCalibreDriver() {
	registerCalibreOnce.Do(func() {
		sql.Register("sqlite3_calibre",
			&sqlite3.SQLiteDriver{
				ConnectHook: func(conn *sqlite3.SQLiteConn) error {
					conn.RegisterAuthorizer(countLibraryStatements)
					if err := conn.RegisterFunc("title_sort", titleSort, true); err != nil {
						return err
					}

					if err := conn.RegisterFunc("uuid4", func() string {
						return uuid.New().String()
					}, true); err != nil {
						return err
					}

					return nil
				},
			})
	})
}

// sqliteFileURI builds a properly escaped SQLite file: URI so directory names
// containing spaces, %, ?, or # are never misinterpreted as URI query options.
func sqliteFileURI(path, query string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // Windows: file:/C:/…
	}
	return "file:" + (&url.URL{Path: p}).EscapedPath() + "?" + query
}

// calibreDSN is how metadata.db at path is opened: as an SQLite URI, so the
// path is passed on exactly (go-sqlite3 would take a "?" in a plain path for
// the start of its options). Read-only opens the file read-only (mode=ro):
// nothing done through that connection can change the library, whatever the
// code asks for. Read-write is mode=rw, which never creates a missing file.
// _busy_timeout waits briefly on transient locks (Calibre desktop, backups)
// instead of failing immediately with SQLITE_BUSY.
func calibreDSN(path string, readOnly bool) string {
	mode := "rw"
	if readOnly {
		mode = "ro"
	}
	return sqliteFileURI(path, "mode="+mode+"&_busy_timeout=5000")
}

func initCalibreDB() {
	registerCalibreDriver()
	var err error
	// Without -allow-writes the library is opened read-only, so trying the
	// server on a library is safe: metadata.db can't be changed.
	calibreDB, err = sql.Open("sqlite3_calibre", calibreDSN(filepath.Join(baseDir, "metadata.db"), !allowWrites))
	if err != nil {
		fatal("failed to open search db", "err", logsafe.Text(err))
	}
	if !allowWrites {
		slog.Info("read-only mode: metadata.db is opened read-only")
	}
	// TODO: Performance, maybe we can increase this later
	calibreDB.SetMaxOpenConns(1) // supposedly, sqlite doesn't like concurrent writers, reads are fine with 1
}

type Book struct {
	Title       string  `json:"title"`
	Authors     string  `json:"authors"` // names, "A & B" (bookAuthorsSQL)
	SeriesIndex float64 `json:"series_index"`
	PubDate     string  `json:"pubdate"`
	// Path: the book's folder in the library, e.g. "Author Name/Book Title".
	// Server-side only: never sent to browsers (the grid JSON, pages/*.json).
	Path         string `json:"-"`
	UUID         string `json:"uuid"`
	LastModified string `json:"last_modified"`
	// SeriesCard: set on a shelf's whole-series entry (shelf_series.go),
	// whose UUID is its "series:<name>" key rather than a book's.
	SeriesCard *seriesCard `json:"series_card,omitempty"`
	// Placeholder: set on a book not in the library (placeholders.go),
	// whose UUID is the placeholder's.
	Placeholder *placeholderCard `json:"placeholder,omitempty"`
	// Why: optional short reason badge shown on the book's cover (e.g.
	// "Author · Ursula K. Le Guin" on /me/following and Discover).
	Why string `json:"why,omitempty"`
}

type LibraryInfo struct {
	TotalBooks int `json:"total_books"`
	PageSize   int `json:"page_size"`
	TotalPages int `json:"total_pages"`
}

// IndexPageData is passed to index.html: All books, and Shuffle signed out.
type IndexPageData struct {
	Title   string
	Heading string // the page's name, above the grid
	Active  string // top-bar nav item
	BookView
}

var (
	// totalBooks is how many books the page files hold, set when they're written.
	totalBooks atomic.Int64
	// pagesVersion changes whenever the page files are rewritten. index.html
	// requests pageN.json?v=<it>, so the files can be cached for good.
	pagesVersion atomic.Int64
)

func currentPagesVersion() string { return strconv.FormatInt(pagesVersion.Load(), 36) }

type PageData struct {
	Title string
}

// ReaderPageData is what the readers' templates need (templates/reader-parts.html).
type ReaderPageData struct {
	Title     string
	BookTitle string // "" when ?uuid names no book; the page says so itself
	Search    bool   // offer in-book search (EPUB and PDF)
	// Preview: opened from the metadata editor to look something up. Nothing
	// is saved (position, bookmarks, highlights, the reading status, a copy
	// kept offline); web/reader-preview.ts. Always so for a book in the
	// import queue (?import=<id>), which isn't in the library yet.
	Preview bool
	// Manga: the book is tagged as manga, so the comic reader opens it right
	// to left until the reader chooses otherwise (comic.go).
	Manga bool
	// Lang: the book's first language as Calibre has it ("eng"), "" for none:
	// the PDF reader reads aloud in it (an EPUB says its own).
	Lang string
}

// bookLanguage is a book's first language code in the library, "" for none.
func bookLanguage(uuid string) string {
	c := currentCatalog()
	b, ok := c.lookup(uuid)
	if !ok || len(b.LangIDs) == 0 {
		return ""
	}
	return c.langCodes[b.LangIDs[0]]
}

// readerPage serves a reader's page. The book itself is fetched by the
// page's script, from /download (or /import/{id}/file for a waiting book).
func readerPage(name string, search bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		data := ReaderPageData{Title: SiteTitle, Search: search, Preview: q.Get("preview") != "" || q.Has("import")}
		if id := q.Get("import"); id != "" {
			if isSafeUUIDComponent(id) {
				if it := imports.get(id); it != nil {
					data.BookTitle = it.Merged.Title
				}
			}
		} else if err := calibreDB.QueryRow(`SELECT title FROM books WHERE uuid = ?`, q.Get("uuid")).Scan(&data.BookTitle); err != nil {
			// A book merged into another: read that one.
			if redirectMerged(w, r, q.Get("uuid")) {
				return
			}
		}
		if data.BookTitle != "" && q.Get("import") == "" {
			data.Manga = isMangaBook(q.Get("uuid"))
			data.Lang = bookLanguage(q.Get("uuid"))
		}
		if data.Preview {
			w.Header().Set("Cache-Control", "no-store")
		} else {
			// Always revalidate reader HTML so a browser or proxy never hands back
			// a pre-update page pointing at deleted hashed scripts.
			w.Header().Set("Cache-Control", "no-cache")
		}
		if err := templates.ExecuteTemplate(w, name, data); err != nil {
			http.Error(w, err.Error(), 500)
		}
	}
}

type EditBookPageData struct { // TODO I Hate this, these page structs are all over the place, we should unify them
	UUID         string
	Metadata     *OPFMetadata
	Date         string // YYYY-MM-DD for <input type="date">, "" if missing/unparseable
	RawDate      string // original dc:date when it couldn't be parsed (kept on save)
	CoverModTime int64
	Import       *importPageData // a book waiting in the import queue (imports.go); nil for one in the library
	ReadLink     string          // the book in a reader's preview mode, to look things up ("" without an EPUB or PDF)
	Lookups      bool            // show the online lookup (Open Library); off with -no-lookups
	GoogleBooks  bool            // offer Google Books: only with CF_GOOGLE_BOOKS_KEY, and not -no-google-books
	Hardcover    bool            // offer Hardcover: only with CF_HARDCOVER_TOKEN, and not -no-hardcover
	// Duplicates: books in the library this one may duplicate (duplicates.go).
	Duplicates *duplicateCheck
	// Merge: merging books into one (merge.go); UUID is the one kept.
	Merge *mergePageData
	// Modified: the library book's last_modified as the page was made,
	// sent back with the save (ApplyMetadataRequest.Modified,
	// foreign_writes.go); "" for a book waiting in the import queue.
	Modified string
	// PlaceholderCover: the picture of the placeholder a waiting book
	// stands for (importPlaceholder), offered in the cover dialog; "" for none.
	PlaceholderCover string
	// CustomColumns: the library's custom columns with the book's values
	// (custom_columns.go); only for a book in the library.
	CustomColumns []customEditField
	// Suggestion: the reader's open suggestion the editor was opened for
	// (?suggestion=<id>, from /review; suggestions.go), shown above the
	// form; nil for none.
	Suggestion *bookSuggestion
	// Suggest: the page is a reader's suggest page (suggestions.go:
	// suggestPage), not the editor; nil in the editor.
	Suggest *suggestPageData
}

func writePage(page int, books []Book) error {
	data, err := json.Marshal(books)
	if err != nil {
		return err
	}
	pagePut(pageFile(page), data)
	return nil
}

// pagesFileVersion: the version of a Discover file that has its own
// (featured shelves), else "".
func pagesFileVersion(path string) string {
	switch {
	case path == "/pages/discover/featured.json":
		return currentFeaturedVersion()
	}
	return ""
}

// servePages serves /pages/ from memory (page_store.go). A request with
// the current ?v= (what index.html asks for) may be cached for good: the
// version changes when the files do. Anything else is revalidated.
func servePages() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.URL.Path, "/pages/")
		e := pageEntryFor(key)
		if !ok || e == nil {
			http.NotFound(w, r)
			return
		}
		v := r.URL.Query().Get("v")
		if v == currentPagesVersion() || (v != "" && pagesFileVersion(r.URL.Path) == v) {
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		servePageEntry(w, r, e)
		if page, ok := shufflePageFromPath(r.URL.Path); ok {
			go warmShufflePage(page)
		}
	})
}

// shufflePageFromPath: N of "/pages/shuffle/pageN.json".
func shufflePageFromPath(p string) (int, bool) {
	s, ok := strings.CutPrefix(p, "/pages/shuffle/page")
	if !ok {
		return 0, false
	}
	s, ok = strings.CutSuffix(s, ".json")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 1<<20 {
		return 0, false
	}
	return n, true
}

func main() {
	flag.StringVar(&baseDir, "basedir", "", "path to Calibre library root")
	flag.StringVar(&cacheDir, "cachedir", "", "path to cache location")
	flag.StringVar(&listenHosts, "host", "", "IP addresses to listen on, separated by commas (e.g. 127.0.0.1,192.168.1.5); 0.0.0.0 is every IPv4 address and :: every IPv6 one (default: both). Not used when systemd passes a socket")
	flag.StringVar(&hostPort, "port", "8080", "port to listen on")
	flag.BoolVar(&allowWrites, "allow-writes", false, "allow admins to change the library (metadata edits, uploads, covers, groups)")
	flag.StringVar(&dataDir, "datadir", "data", "where CalibreFast keeps its own database (accounts, favorites, progress, shelves)")
	flag.BoolVar(&backupsOn, "backups", true, "back up the app database daily and metadata.db weekly (when it changed) into -backup-dir")
	flag.StringVar(&backupDir, "backup-dir", "", "where backups go (default <datadir>/backups); best on another disk")
	flag.IntVar(&backupKeep, "backup-keep", backupKeep, "how many backups of each kind to keep")
	flag.IntVar(&backupWarnGB, "backup-dir-warn-gb", backupWarnGB, "warn on the Server page when -backup-dir holds more than this many GB (0: never)")
	flag.IntVar(&recycleWarnGB, "recycle-bin-warn-gb", recycleWarnGB, "warn on the Server page when the Recycling Bin holds more than this many GB (0: never)")
	restoreBackupArg := flag.String("restore-backup", "", "with the server stopped: put back the backup with this name from -backup-dir (the current file is renamed aside, never deleted), or \"list\" to list them with their checks, and exit")
	flag.BoolVar(&publicCatalog, "public", false, "let anonymous visitors browse the library catalog (by default everything requires signing in)")
	flag.BoolVar(&publicRead, "public-read", false, "public read-only mode: anonymous visitors can also read and download books (implies -public)")
	flag.BoolVar(&allowRobots, "robots-allowed", false, "let search engines index the library (only with -public-read; otherwise robots.txt, X-Robots-Tag and a meta tag on every page tell them to stay out)")
	trustedProxiesFlag := flag.String("trusted-proxies", "", "addresses or CIDR ranges of reverse proxies in front of the server, separated by commas (e.g. 127.0.0.1 or 172.20.0.0/16): for requests from them, the visitor's address comes from X-Forwarded-For, for the limits per address on sign-ins")
	flag.BoolVar(&allowRegistrations, "allow-registrations", false, "let anyone create an account from the web interface (only on trusted networks: bots will try)")
	flag.BoolVar(&passwordsDisabled, "disable-passwords", false, "nobody signs in with a password: only GitHub/Google (needs -public-url and their credentials, see docs/OAUTH.md) or a one-time sign-in link from an admin")
	flag.BoolVar(&cleartextHTTP2, "http2-cleartext", cleartextHTTP2, "also accept HTTP/2 without TLS (h2c, prior knowledge only) from a reverse proxy, alongside HTTP/1.1; false: HTTP/1.1 only")
	flag.BoolVar(&serverTimingHeader, "server-timing", false, "send a Server-Timing header with every response (the server's own time, shown in the browser's developer tools), to tell it from the network's")
	flag.BoolVar(&trustedTypesReportOnly, "trusted-types-report-only", false, "only report Trusted Types violations instead of refusing them (a stopgap if a browser feature breaks; see docs/SECURITY.md)")
	flag.BoolVar(&noLookups, "no-lookups", false, "never look books up online (hides the metadata editor's lookup bar); users can still link their own Hardcover accounts, unless -no-hardcover-sync")
	flag.BoolVar(&noGoogleBooks, "no-google-books", false, "never offer Google Books in the metadata editor (Open Library only)")
	flag.BoolVar(&noWebPush, "no-web-push", false, "never send system notifications (Web Push) to users' devices; users can still see notifications in the app")
	flag.BoolVar(&noHardcoverSync, "no-hardcover-sync", false, "don't let users link their Hardcover accounts to send their reading status and progress there")
	flag.BoolVar(&noHardcover, "no-hardcover", false, "never contact Hardcover, even with CF_HARDCOVER_TOKEN set: not from the metadata editor, Missing books or author pages, and users can't link their accounts")
	flag.BoolVar(&accountMove.Export, "account-export", accountMove.Export, "let users download their own data (Account, Export) to take it to another server; best left on: without it they're locked in to this one (lower -account-import-max-mb instead, if it's the cost)")
	flag.BoolVar(&accountMove.Import, "account-import", accountMove.Import, "let users bring their data from another CalibreFast server (Account, Move your account); best left on: lower -account-import-max-mb or -account-import-max-placeholders instead, if it's the cost")
	flag.IntVar(&accountMove.ImportPartMB, "account-import-part-mb", accountMove.ImportPartMB, "the largest account file part one import request may send, in MB; keep it under any proxy's upload limit (Cloudflare's free plan: 100)")
	flag.IntVar(&uploadChunkMB, "upload-chunk-mb", uploadChunkMB, "the largest chunk one book upload request may send, in MB (1-95); keep it under any proxy's upload limit (Cloudflare's free plan: 100)")
	flag.IntVar(&accountMove.ImportMaxMB, "account-import-max-mb", accountMove.ImportMaxMB, "how much data, in MB, one user's account imports may store in all (an admin can reset a user's count); above 0: use -account-import=false to turn imports off")
	flag.IntVar(&accountMove.ImportMaxPlaceholders, "account-import-max-placeholders", accountMove.ImportMaxPlaceholders, "the most imported books not in this library (kept as their own placeholders) one user may have")
	flag.DurationVar(&accountDeleteGrace, "account-delete-grace", accountDeleteGrace, "how long an account its owner deleted is kept, locked, before it's purged: an admin can restore it, and its owner can export their data, until then (e.g. 168h; 0 deletes it at once, with nothing to restore or export)")
	flag.StringVar(&publicURL, "public-url", "", "external base URL, e.g. https://books.example.com (needed for GitHub/Google sign-in)")
	flag.StringVar(&watchDir, "watch-dir", "", "folder to watch for new books; they wait in the import queue for an admin or editor to review (needs -allow-writes)")
	flag.BoolVar(&watchForcePolling, "watch-dir-force-polling", false, "check -watch-dir every 30 seconds instead of relying on the system to report changes (for network and container mounts where it doesn't)")
	flag.BoolVar(&watchLibrary, "watch-library", watchLibrary, "follow changes other programs (Calibre desktop, calibre-server) make to metadata.db while running: the system reports writes to it, so nothing runs while it's idle")
	flag.DurationVar(&libraryPollInterval, "watch-library-poll", 0, "also check metadata.db for changes by other programs this often (e.g. 1m), for network mounts (NFS, SMB) where writes from another machine aren't reported; 0: never; needs -watch-library")
	flag.StringVar(&importDir, "import-dir", "", "where books wait in the import queue (default <datadir>/imports); on the library's drive, adding one moves its files instead of copying them")
	flag.IntVar(&importWorkers, "import-workers", importWorkers, "how many books from -watch-dir to take into the import queue at once (at most the number of CPU threads)")
	flag.StringVar(&recycleDir, "recycle-bin", "", "where books removed from the library are kept until emptied on the server (default <datadir>/recycle-bin)")
	emptyRecycle := flag.String("empty-recycle-bin", "", "permanently delete Recycling Bin batches older than this (e.g. 30d, 12h; 0 for all) and exit")
	createUserName := flag.String("create-user", "", "create a user (or reset their password) and exit; password from $CF_PASSWORD or stdin")
	createAdmin := flag.Bool("admin", false, "with -create-user: make the user an admin")
	buildThumbs := flag.Bool("build-thumbnails", false, "make every cover thumbnail missing from the cache (-cachedir), then exit; safe while the server runs")
	configPath := flag.String("config", "", "read options from this file, one \"name = value\" per line (see calibrefast.conf.example); options on the command line and CF_ environment variables win")
	supervise := flag.Bool("supervise", false, "hold the listening socket and run the server as a child process, starting it again whenever it stops, so restarts don't refuse connections (the Docker image's default; see supervise.go)")
	flag.StringVar(&assetsDir, "assets-dir", "", "for development: read templates/ and static/ from this `folder` (the repository root) instead of the copy built into the binary, so template edits and the output of go generate show after a restart without a rebuild")
	flag.BoolVar(&logAsJSON, "log-json", false, "write the log as one JSON object per line instead of key=value text (for log collectors)")
	healthcheck := flag.Bool("healthcheck", false, "ask the server running on -host and -port whether it answers, and exit 0 if it does, 1 if not (for Docker's HEALTHCHECK)")
	flag.Parse()
	if err := applyOptions(flag.CommandLine, *configPath); err != nil {
		fatal("config", "err", logsafe.Text(err))
	}
	setupLogging(os.Stderr, logAsJSON)
	setMemoryLimit()
	if accountMove.ImportPartMB <= 0 || accountMove.ImportMaxMB <= 0 || accountMove.ImportMaxPlaceholders < 0 {
		fatal("account-import-part-mb and -account-import-max-mb must be above 0, -account-import-max-placeholders not below (use -account-import=false to turn imports off)")
	}
	if uploadChunkMB < 1 || uploadChunkMB > 95 {
		fatal("upload-chunk-mb must be between 1 and 95")
	}
	if accountDeleteGrace < 0 {
		fatal("account-delete-grace can't be negative")
	}

	addrs, hostErr := parseListenAddrs(listenHosts, hostPort)
	if hostErr != nil {
		fatal("host", "err", logsafe.Text(hostErr))
	}
	if *healthcheck {
		os.Exit(runHealthcheck(addrs))
	}
	if *supervise && !supervisedChild() && *createUserName == "" && *emptyRecycle == "" && !*buildThumbs && *restoreBackupArg == "" {
		os.Exit(runSupervisor(addrs))
	}

	if *restoreBackupArg != "" {
		// Before anything opens the app database: it's what may be replaced.
		if err := runRestoreBackup(*restoreBackupArg, os.Stdout); err != nil {
			fatal("restore-backup", "err", logsafe.Text(err))
		}
		return
	}

	if *emptyRecycle != "" {
		age, err := parseAge(*emptyRecycle)
		if err != nil {
			fatal("-empty-recycle-bin", "err", logsafe.Text(err))
		}
		if err := emptyRecycleBin(age, os.Stdout); err != nil {
			fatal("-empty-recycle-bin", "err", logsafe.Text(err))
		}
		return
	}

	if *buildThumbs {
		// Only the library and the cache: not the app database, nor the
		// catalog or page files.
		if baseDir == "" {
			fatal("missing -basedir")
		}
		if _, err := os.Stat(filepath.Join(baseDir, "metadata.db")); err != nil {
			fatal("metadata.db not found in -basedir", "basedir", logsafe.Text(baseDir))
		}
		initCalibreDB()
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err := buildThumbnails(ctx, os.Stdout)
		stop()
		if err != nil {
			fatal("build-thumbnails", "err", logsafe.Text(err))
		}
		return
	}

	if err := useAssetsDir(); err != nil {
		fatal("-assets-dir", "err", logsafe.Text(err))
	}

	var err error
	if appDB, err = openAppDB(dataDir); err != nil {
		fatal("app database", "err", logsafe.Text(err))
	}
	removeImportSpools()
	removeUploadSpools()
	if *createUserName != "" {
		if err := runCreateUser(*createUserName, *createAdmin); err != nil {
			fatal("-create-user", "err", logsafe.Text(err))
		}
		return
	}
	if publicRead {
		publicCatalog = true
	}
	if allowRobots && !publicRead {
		slog.Info("robots-allowed has no effect without -public-read: search engines are still kept out")
	}
	if trustedProxies, err = parseTrustedProxies(*trustedProxiesFlag); err != nil {
		fatal("-trusted-proxies", "err", logsafe.Text(err))
	}
	if len(trustedProxies) > 0 {
		slog.Info("-trusted-proxies: visitors' addresses come from X-Forwarded-For on requests from these", "proxies", logsafe.Text(*trustedProxiesFlag))
	}
	pruneSessions()
	configureOAuth()
	checkPasswordsDisabled()
	configureLookups()
	if allowWrites {
		slog.Info("allow-writes: admins can change the library")
	} else {
		slog.Info("read-only mode: start with -allow-writes to let admins edit, upload and group")
	}
	switch {
	case publicRead:
		slog.Info("public-read: anyone who can reach this server can browse, read and download every book")
	case publicCatalog:
		slog.Info("public: anyone who can reach this server can browse the catalog; reading needs an account")
	default:
		slog.Info("private library: sign-in required for everything (use -public to open the catalog)")
	}
	if allowRegistrations {
		slog.Warn("-allow-registrations: anyone who can reach this server can create an account; bots will try. Only use on trusted networks")
	}
	if adminCount() == 0 {
		slog.Info("no admin account yet: create one with -create-user NAME -admin")
	}
	if baseDir == "" {
		fatal("missing -basedir")
	}

	dbPath := filepath.Join(baseDir, "metadata.db")

	if _, err := os.Stat(dbPath); err != nil {
		fatal("metadata.db not found", "path", logsafe.Text(dbPath))
	}
	initCalibreDB()
	if allowWrites {
		// Before anything reads the library or the import queue: a book the
		// server was adding when it stopped is finished or undone.
		recoverInterruptedAdds()
	}
	// Before the catalog is read: what it's read from is the state that
	// counts as unchanged (catalog_snapshot.go).
	if err := trackLibraryChanges(); err != nil {
		slog.Error("catalog snapshot: can't follow changes to metadata.db, so none will be saved", "err", logsafe.Text(err))
	}
	generatePages()
	if allowWrites {
		if err := checkVirtualTables(context.Background(), calibreDB, "main"); err != nil {
			slog.Warn("removing and restoring books won't work", "err", logsafe.Text(err))
		}
	}
	groups = loadGroups(filepath.Join(baseDir, groupsFileName))
	preloadCaches()
	if allowWrites {
		loadBulkQueue() // bulk editor changes not yet made when it stopped
	}
	startLibraryWatch() // changes Calibre makes to metadata.db (library_watch.go)
	startImports()
	if allowWrites {
		startHardcover() // requests to Hardcover left from the last run (hardcover.go)
	}
	startHardcoverSync() // users' reading, to their Hardcover accounts (internal/hardcoversync/sync.go)
	startAccountPurge()  // accounts their owners deleted, once they can't be restored (account_delete.go)
	startBackups()       // the app database daily, metadata.db weekly (backup.go)
	releaseMemorySoon()  // the startup build's garbage, back to the system (memlimit.go)
	serveLibraryHTTP(addrs)
}

// coverStamp turns a Calibre last_modified value into the ?t= cache-buster
// used on cover URLs ("20060102150405"). Every page must produce the same
// string for a book, or the browser treats the thumbnail URLs as different
// images and refetches them (e.g. the book modal after a search).
func coverStamp(lastModified string) string {
	s := strings.TrimSpace(lastModified)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05-07:00", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format("20060102150405")
		}
	}
	// Unknown format: keep its digits so the value still changes with edits.
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
}

// encodeBooksJSONFromRows runs for dynamic operations that hit the database to
// retrieve lists of books and encode them as JSON.
func encodeBooksJSONFromRows(rows *sql.Rows, w http.ResponseWriter) error {
	books := make([]Book, 0)
	for rows.Next() {
		var b Book
		if err := rows.Scan(&b.UUID, &b.Title, &b.Authors, &b.PubDate, &b.Path, &b.LastModified); err != nil {
			continue
		}
		b.LastModified = coverStamp(b.LastModified)
		uuidPathIndex.Store(b.UUID, b.Path)
		books = append(books, b)
	}

	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(books)
}

// Why do we even need this lol
func fileModTime(f *os.File) (t time.Time) {
	stat, err := f.Stat()
	if err != nil {
		return
	}
	return stat.ModTime()
}

// capitalize: "series" → "Series", for a label at the start of a title.
func capitalize(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// templates are the pages' templates, from templates/*.html (useUI, assets.go).
var templates *template.Template

func parseTemplates(fsys fs.FS) (*template.Template, error) {
	return template.New("").Funcs(template.FuncMap{
		"topbar":           topbarData,
		"statusLabel":      statusLabel,
		"pubDay":           pubDay,
		"asset":            assetURL,
		"booksPerPage":     func() int { return booksPerPage },
		"uploadChunkBytes": func() int64 { return uploadChunkBytes() },
		"join":             strings.Join,
		"robotsMeta":       robotsMeta,
		"appHead":          appHead,
		"count":            countLabel,
		"dict":             templateDict,
		"customFacets":     customFacetsJSON, // the filter rail's custom columns (custom_columns.go)
		"alias":            groupAlias,
		"capitalize":       capitalize,
	}).ParseFS(fsys, "templates/*.html")
}

// templateDict makes a map from key, value pairs, to pass several values
// to a template ({{ template "x" (dict "A" .a "B" .b) }}).
func templateDict(kv ...any) (map[string]any, error) {
	if len(kv)%2 != 0 {
		return nil, errors.New("dict: odd number of arguments")
	}
	m := make(map[string]any, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok {
			return nil, errors.New("dict: keys must be strings")
		}
		m[k] = kv[i+1]
	}
	return m, nil
}

// countLabel is "1 book", "48,211 books".
func countLabel(n int, one, many string) string {
	digits := strconv.Itoa(n)
	var b strings.Builder
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(d)
	}
	if n == 1 {
		return b.String() + " " + one
	}
	return b.String() + " " + many
}

// topbarData builds the data for templates/topbar.html from key/value pairs,
// e.g. {{ topbar "Active" "authors" "Title" .Display }}. See that file for
// the keys.
func topbarData(kv ...any) (map[string]any, error) {
	if len(kv)%2 != 0 {
		return nil, errors.New("topbar: odd number of arguments")
	}
	m := map[string]any{"Site": SiteTitle, "Active": "", "Title": "", "NavTitle": false, "Query": "", "NoSearch": false}
	for i := 0; i < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok {
			return nil, fmt.Errorf("topbar: key %v is not a string", kv[i])
		}
		m[k] = kv[i+1]
	}
	return m, nil
}

// indexHandler serves "/": the Discover page (discover.go). That pattern is
// Go's catch-all, so every path no other route matched lands here too and
// gets a 404.
func indexHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	// The grid used to be here: its ?page= URLs (bookmarks, history) go on
	// to where it is now.
	if r.URL.Query().Has("page") {
		http.Redirect(w, r, "/books?"+r.URL.RawQuery, http.StatusMovedPermanently)
		return
	}
	discoverHandler(w, r)
}

// latestRedirectHandler: All books was /latest, named for its first order
// before it had others and filters. Its links (bookmarks, history) go on to
// /books with the same filters, order and page.
func latestRedirectHandler(w http.ResponseWriter, r *http.Request) {
	target := "/books"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusMovedPermanently)
}

// latestHandler serves /books (All books): every book, newest added first,
// from the page files; in another order (?sort=), from the catalog; narrowed
// by the filter rail's facets (browse.go), from /api/browse. Its heading is
// the sort select (headingSortLabels).
func latestHandler(w http.ResponseWriter, r *http.Request) {
	params := browseParams(r.URL.Query())
	sorts := withCustomSorts(latestSorts) // and by the custom columns (custom_columns.go)
	if params.Get("q") != "" {
		sorts = withCustomSorts(searchSorts)
	}
	key := pickSort(r, sorts)
	rev := pickReverse(r, key)
	okey := orderKey(key, rev)
	data := IndexPageData{
		Title:   "All books — " + SiteTitle,
		Heading: "All books",
		Active:  "books",
		BookView: BookView{
			TotalBooks: int(totalBooks.Load()),
			PagesDir:   "/pages/",
			Version:    currentPagesVersion(),
			Sort:       newGridSort("latest", key, sorts),
			Rail:       &pageRail{Closed: railClosed(r)},
		},
	}
	data.Sort.Browse = true
	data.Sort.Heading = data.Heading
	data.Sort.Reverse = rev
	for i, o := range data.Sort.Options { // as the page's heading: "Title A–Z", not "Title"
		data.Sort.Options[i].Label = cmp.Or(headingSortLabels[o.Key], "By "+o.Label)
		if rev && o.Key == key {
			data.Sort.Options[i].Label = cmp.Or(headingReverseLabels[o.Key], "By "+o.Label+", reversed")
		}
	}
	data.ListView = listView(r)
	data.PaneClosed = paneClosed(r)
	{ // the list view's rows (browse.go: fields=list), whatever the filter
		lp := browseParams(r.URL.Query())
		lp.Set("sort", key)
		if rev {
			lp.Set("rev", "1")
		}
		lp.Set("fields", "list")
		data.ListURL = "/api/browse?" + lp.Encode() // the template adds &page={n}
	}
	if len(params) > 0 {
		slots, _, err := browseOrder(r.Context(), params, currentUser(r), okey)
		if err != nil {
			return // the visitor left
		}
		data.TotalBooks = len(slots)
		params.Set("sort", key)
		if rev {
			params.Set("rev", "1")
		}
		data.PageURL = "/api/browse?" + params.Encode() // the template adds &page={n}
		data.EmptyText = "No books match these filters."
	} else if okey != sortByAdded { // another order than the page files': from the catalog
		c := currentCatalog()
		data.TotalBooks = len(latestOrder(c, okey))
		data.PageURL = "/api/latest?sort=" + key // the template adds &page={n}, unescaped
		if rev {
			data.PageURL += "&rev=1"
		}
	}
	logErr(templates.ExecuteTemplate(w, "index.html", data), "render latest page")
}

// railClosedCookie: set (by web/filter-rail.ts) when the user folded the
// docked filter rail away, so the page is drawn without it from the start.
const railClosedCookie = "cf-rail-closed"

func railClosed(r *http.Request) bool { return cookieIs(r, railClosedCookie, "1") }

// Latest's view (web/book-list.ts), and whether the list's details pane was
// closed (web/book-pane.ts): cookies too, so the page is drawn that way.
const (
	listViewCookie   = "cf-view"
	paneClosedCookie = "cf-pane-closed"
)

func listView(r *http.Request) bool   { return cookieIs(r, listViewCookie, "list") }
func paneClosed(r *http.Request) bool { return cookieIs(r, paneClosedCookie, "1") }

func cookieIs(r *http.Request, name, value string) bool {
	c, err := r.Cookie(name)
	return err == nil && c.Value == value
}

// libraryInfoHandler serves /library-info: how many books, and pages of
// them, the library has.
func libraryInfoHandler(w http.ResponseWriter, r *http.Request) {
	logErr(json.NewEncoder(w).Encode(LibraryInfo{
		TotalBooks: int(totalBooks.Load()),
		PageSize:   booksPerPage,
		TotalPages: (int(totalBooks.Load()) + booksPerPage - 1) / booksPerPage,
	}), "could not encode library info")
}

func serveLibraryHTTP(addrs []listenAddr) {
	go runThumbBacklog()          // thumbnails of cancelled requests, made when idle
	go warmSeriesStatuses()       // the Series page's statuses, before anyone opens it (series_complete.go)
	hcFillPlaceholderCoversSoon() // Hardcover covers placeholders don't have yet
	registerRoutes()              // routes.go
	serve(addrs, withRequestID(serverTiming(securityHeaders(robotsHeader(csrfProtect(withAuth(http.DefaultServeMux)))))))
}

// bookEditPage serves /book/edit/{uuid}: the metadata editor for one
// book.
// editorDate: a dc:date as the editor's date field takes it (YYYY-MM-DD),
// or, when it can't be read, "" and the date as it is (kept on save). A
// missing or odd date must not block editing.
func editorDate(raw string) (date, rawDate string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	if t, err := opf.ParseAnyDate(raw); err == nil {
		return t.Format("2006-01-02"), ""
	}
	return "", raw
}

func bookEditPage(w http.ResponseWriter, r *http.Request) {
	uuid := r.PathValue("uuid")
	if uuid == "" {
		http.Error(w, "Missing UUID", http.StatusBadRequest)
		return
	}

	bookPath, err := resolveBookPath(uuid)
	if err != nil {
		http.Error(w, "book not found", http.StatusNotFound)
		return
	}

	// Before anything the form shows is read: a change after this is
	// caught when saving (foreign_writes.go).
	modified, err := libraryBookModified(uuid)
	if err != nil {
		slog.ErrorContext(r.Context(), "edit: last_modified", "uuid", logsafe.Text(uuid), "err", logsafe.Text(err))
	}

	// metadata.db's values where Calibre hasn't rewritten the OPF yet.
	existingOPF, err := loadEditorOPF(uuid, filepath.Join(baseDir, bookPath))
	if err != nil {
		http.Error(w, "Failed to load metadata.opf: "+err.Error(), http.StatusInternalServerError)
		return
	}

	dateStr, rawDate := editorDate(existingOPF.Metadata.Date)

	coverStat, cErr := os.Stat(filepath.Join(baseDir, bookPath, "cover.jpg"))
	var coverModTime int64
	if cErr == nil {
		coverModTime = coverStat.ModTime().UnixNano()
	}

	EditBookPageData := EditBookPageData{
		UUID:         uuid,
		Modified:     modified,
		Metadata:     &existingOPF.Metadata,
		Date:         dateStr,
		RawDate:      rawDate,
		CoverModTime: coverModTime,
		ReadLink:     previewReadLink("uuid", uuid, extractFormats(resolveFormats(uuid, baseDir, bookPath))),
		Lookups:      !noLookups,
		GoogleBooks:  googleBooksEnabled(),
		Hardcover:    hardcoverEnabled(),
	}
	if m, err := bookEditMetadata(uuid); err != nil {
		slog.ErrorContext(r.Context(), "edit: custom columns", "uuid", logsafe.Text(uuid), "err", logsafe.Text(err))
	} else {
		EditBookPageData.CustomColumns = bookCustomEditFields(m)
	}
	if dup, err := libraryBookDuplicates(calibreDB, baseDir, uuid); err != nil {
		slog.ErrorContext(r.Context(), "edit: duplicate check", "uuid", logsafe.Text(uuid), "err", logsafe.Text(err))
	} else {
		EditBookPageData.Duplicates = dup
	}
	if id, err := strconv.ParseInt(r.URL.Query().Get("suggestion"), 10, 64); err == nil {
		if s, err := suggestionByID(id); err == nil && s != nil && s.Book.UUID == uuid && s.Status == "open" {
			if cur, err := currentSuggestionFields(uuid); err == nil {
				s.Now = cur.only(s.Proposed)
			}
			EditBookPageData.Suggestion = s
		}
	}

	// Never from the cache: the page carries the book's last_modified as
	// it is now (foreign_writes.go).
	w.Header().Set("Cache-Control", "no-store")
	err = templates.ExecuteTemplate(w, "book-edit.html", EditBookPageData)
	if err != nil {
		http.Error(w, err.Error(), 500)
	}
}

func logErr(err error, why string) {
	if err != nil {
		slog.Error(logsafe.Text(why), "err", logsafe.Text(err))
	}
}

// resolveBookPath is a book's folder, relative to the library.
//
// books.path is data like any other (a damaged metadata.db, or one made by
// someone else, can say "../elsewhere"), so a path that leaves the library is
// refused here, whichever way it got into the index.
func resolveBookPath(uuid string) (string, error) {
	path, ok := uuidPathIndex.Load(uuid)
	if !ok || path == "" {
		if err := calibreDB.QueryRow("SELECT path FROM books WHERE uuid = ?", uuid).Scan(&path); err != nil {
			return "", err
		}
		uuidPathIndex.Store(uuid, path)
	}
	if _, err := libraryBookDir(path); err != nil {
		return "", err
	}
	return path, nil
}

// GetOptionsForBook retrieves available metadata options for a book (current merged + upload cached).
// currentMetaSource: the editor's "current" source for a library book: its
// metadata.opf with metadata.db's values where Calibre hasn't rewritten
// the OPF yet, and metadata.db's series and rating.
func currentMetaSource(uuid string) (*UploadedBookMeta, error) {
	path, err := resolveBookPath(uuid)
	if err != nil {
		return nil, err
	}
	return currentMetaSourceAt(uuid, path)
}

func currentMetaSourceAt(uuid, path string) (*UploadedBookMeta, error) {
	opfDoc, err := loadEditorOPF(uuid, filepath.Join(baseDir, path))
	if err != nil {
		return nil, err
	}
	opfDoc.Metadata.Date = normalizeDateOnly(opfDoc.Metadata.Date)
	// The series as metadata.db has it (what "next in series" goes by),
	// which the OPF may not match.
	opfDoc.Metadata.Series, opfDoc.Metadata.SeriesIndex = librarySeriesFields(uuid)
	opfDoc.Metadata.Rating = libraryRating(uuid) // metadata.db's, as for the series
	return &UploadedBookMeta{OPFMetadata: opfDoc.Metadata, Format: "current"}, nil
}

func GetOptionsForBook(w http.ResponseWriter, r *http.Request) {
	uuid := r.PathValue("uuid")
	if uuid == "" {
		http.Error(w, "Missing UUID", http.StatusBadRequest)
		return
	}

	path, err := resolveBookPath(uuid)
	if err != nil {
		http.Error(w, "No metadata found for this UUID", http.StatusNotFound)
		return
	}

	var metas []*UploadedBookMeta

	// Always try to include the current on-disk merged metadata.
	if cur, err := currentMetaSourceAt(uuid, path); err != nil {
		slog.ErrorContext(r.Context(), "metadata", "uuid", logsafe.Text(uuid), "err", logsafe.Text(err))
	} else {
		metas = append(metas, cur)
	}

	// What each of the book's files says (its EPUB's OPF, its PDF's info),
	// as the merge editor offers it: a file may carry something the library
	// lacks. Editors only: it opens every file.
	read := map[string]bool{}
	if isEditor(currentUser(r)) {
		if b, err := loadMergeBook(uuid, ""); err == nil {
			for _, m := range fileMetaSources(b, "") {
				m.Date = normalizeDateOnly(m.Date)
				metas = append(metas, m)
				read[m.Format] = true
			}
		}
	}

	// Cached per-format options from an upload too, but for the files just
	// read: those are the same files, as they are now.
	if val, ok := bookMetadataCache.Load(uuid); ok {
		for _, m := range val.([]*UploadedBookMeta) {
			if !read[m.Format] {
				metas = append(metas, m)
			}
		}
	}

	// ?import=<id>: a waiting book whose file this book already has, byte
	// for byte (the import review's "Already in the library"): what it
	// says is offered as sources too, to correct this book with. Editors only.
	if id := r.URL.Query().Get("import"); id != "" && isSafeUUIDComponent(id) && isEditor(currentUser(r)) && imports != nil {
		if it := imports.get(id); it != nil {
			merged := it.Merged
			merged.Format, merged.FileName = "import", ""
			metas = append(metas, &merged)
			for _, src := range it.Sources {
				m := *src
				m.Format = "import " + m.Format
				metas = append(metas, &m)
			}
		}
	}

	// ?suggestion=<id>: a reader's suggestion for this book, as a source
	// with just the fields it proposes (suggestions.go). Editors only.
	if id, err := strconv.ParseInt(r.URL.Query().Get("suggestion"), 10, 64); err == nil && len(metas) > 0 && isEditor(currentUser(r)) {
		if s, err := suggestionByID(id); err == nil && s != nil && s.Book.UUID == uuid {
			metas = append(metas, suggestionSource(s))
		}
	}

	if len(metas) == 0 {
		http.Error(w, "No metadata found for this UUID", http.StatusNotFound)
		return
	}

	// The editor doesn't show library identifiers (calibre, uuid): saving
	// keeps the book's own. Copies, so the cached options keep theirs.
	shown := make([]UploadedBookMeta, len(metas))
	for i, m := range metas {
		shown[i] = *m
		_, shown[i].Identifiers = opf.SplitLibraryIdentifiers(m.Identifiers)
	}

	w.Header().Set("content-type", "application/json")
	json.NewEncoder(w).Encode(shown)
}

type ApplyMetadataRequest struct {
	Title       string         `json:"title"`
	Creators    string         `json:"creators"`
	Description string         `json:"description"`
	Publisher   string         `json:"publisher"`
	Date        string         `json:"date"`
	Languages   *string        `json:"languages"` // "eng, fra"; nil = not sent
	Language    string         `json:"language"`  // legacy single-language field
	Subjects    string         `json:"subjects"`
	Identifiers identifierList `json:"identifiers"`
	// The series and the book's number in it; nil (not sent) leaves the
	// book's series as it is, "" removes it.
	Series      *string `json:"series"`
	SeriesIndex *string `json:"series_index"`
	// The rating, 0–10 half-stars ("8"); nil (not sent) leaves the book's,
	// "" or "0" removes it.
	Rating *string `json:"rating"`
	// Custom: the custom columns to set, by label (custom_columns.go);
	// those not sent stay as they are.
	Custom map[string]opf.CustomValue `json:"custom"`
	// Override: add a book from the import queue though it looks like one
	// already in the library (duplicates.go).
	Override bool `json:"override"`
	// Placeholders: for a book from the import queue that matches more
	// than one placeholder, which it replaces: "all", "none" or their uuids,
	// comma-separated (placeholders.go: placeholdersToReplace); "" asks first.
	Placeholders string `json:"placeholders"`
	// Modified: the book's last_modified when the editor was opened
	// (EditBookPageData.Modified), or as the editor's own last change left
	// it, so a save never goes over a change made elsewhere since (Calibre,
	// another window: foreign_writes.go); "" is refused (errNoToken).
	Modified string `json:"modified,omitempty"`
	// Suggestion: the reader's suggestion (suggestions.go) the editor was
	// opened for; after the save it's marked as taken, wholly or in part.
	Suggestion int64 `json:"suggestion,omitempty"`
}

// writeChangedElsewhere answers a save refused because the book was
// changed since its editor was opened (errChangedElsewhere): 409, with
// changed_elsewhere for the editor to say so and keep the form.
func writeChangedElsewhere(w http.ResponseWriter) {
	writeJSON(w, http.StatusConflict, map[string]any{"error": errChangedElsewhereMsg, "changed_elsewhere": true})
}

// requestLanguages prefers the multi-language "languages" field and falls
// back to the legacy single "language" field.
func requestLanguages(req ApplyMetadataRequest) []string {
	if req.Languages != nil {
		return opf.ParseLanguages(*req.Languages)
	}
	return opf.ParseLanguages(req.Language)
}

// identifierList accepts a JSON array of {scheme, value, id} objects (lossless,
// used by the editor) or the legacy "scheme: value, ..." string.
type identifierList []opfIdentifier

func (l *identifierList) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*l = parseIdentifiersString(s)
		return nil
	}
	var ids []opfIdentifier
	if err := json.Unmarshal(data, &ids); err != nil {
		return err
	}
	out := make([]opfIdentifier, 0, len(ids))
	for _, id := range ids {
		id.Scheme = strings.TrimSpace(id.Scheme)
		id.Value = strings.TrimSpace(id.Value)
		id.ID = strings.TrimSpace(id.ID)
		if id.Scheme == "" && id.Value == "" {
			continue // blank row, nothing to keep
		}
		out = append(out, id)
	}
	*l = out
	return nil
}

// parseCreatorsString reads the editor's authors field ("A & B":
// splitAuthors), with "Unknown" for none, as Calibre does.
func parseCreatorsString(s string) []string {
	if creators := splitAuthors(s); len(creators) > 0 {
		return creators
	}
	return []string{"Unknown"}
}

func parseSubjectsString(s string) []string {
	return opf.UniqueTags(strings.Split(s, ","))
}

func parseIdentifiersString(s string) []opfIdentifier {
	s = strings.TrimSpace(s)
	if s == "" {
		return []opfIdentifier{}
	}
	items := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == '\n' || r == ';'
	})
	identifiers := make([]opfIdentifier, 0, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if idx := strings.IndexAny(trimmed, ":="); idx != -1 {
			scheme := strings.TrimSpace(trimmed[:idx])
			val := strings.TrimSpace(trimmed[idx+1:])
			if scheme != "" && val != "" {
				identifiers = append(identifiers, opfIdentifier{
					Scheme: scheme,
					Value:  val,
				})
			}
		} else if isISBN(trimmed) {
			identifiers = append(identifiers, opfIdentifier{
				Scheme: "isbn",
				Value:  trimmed,
			})
		}
	}
	return identifiers
}

// unparseableStoredDate returns the book's current dc:date if it is set but
// not in a format opf.ParseAnyDate understands; otherwise "".
func unparseableStoredDate(uuid string) string {
	bookPath, err := resolveBookPath(uuid)
	if err != nil {
		return ""
	}
	opfDoc, err := loadEditorOPF(uuid, filepath.Join(baseDir, bookPath))
	if err != nil {
		return ""
	}
	raw := strings.TrimSpace(opfDoc.Metadata.Date)
	if raw == "" {
		return ""
	}
	if _, err := opf.ParseAnyDate(raw); err != nil {
		return raw
	}
	return ""
}

// metadataFromRequest is the metadata the editor sent, tidied: a book always
// has a title and an author ("Unknown", as Calibre does).
func metadataFromRequest(req ApplyMetadataRequest) OPFMetadata {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Unknown"
	}
	m := OPFMetadata{
		Title:       title,
		Creators:    parseCreatorsString(req.Creators),
		Description: strings.TrimSpace(req.Description),
		Publisher:   strings.TrimSpace(req.Publisher),
		Date:        normalizeDate(req.Date),
		Languages:   requestLanguages(req),
		Subjects:    parseSubjectsString(req.Subjects),
		Identifiers: req.Identifiers,
	}
	if req.Rating != nil {
		m.RatingSet = true
		m.Rating = opf.ParseRating(*req.Rating)
	}
	m.Custom = req.Custom
	if req.Series != nil {
		m.SeriesSet = true
		m.Series = strings.TrimSpace(*req.Series)
		if req.SeriesIndex != nil {
			m.SeriesIndex = strings.TrimSpace(*req.SeriesIndex)
		}
	}
	return m
}

func applyMetadataHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	uuid := r.PathValue("uuid")
	if uuid == "" {
		http.Error(w, "Missing UUID", http.StatusBadRequest)
		return
	}

	var req ApplyMetadataRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON payload: "+err.Error(), http.StatusBadRequest)
		return
	}

	// A save that doesn't say which version of the book it was made from
	// can't be checked against changes made since: refused, never guessed.
	if req.Modified == "" {
		slog.InfoContext(r.Context(), "apply metadata: no last_modified token; not saved", "uuid", logsafe.Text(uuid))
		writeRefusedSave(w, errNoToken)
		return
	}

	// <input type="date"> can't display a date we couldn't parse, so it comes
	// back empty. Don't let that silently overwrite the stored value.
	keptDate := ""
	if strings.TrimSpace(req.Date) == "" {
		keptDate = unparseableStoredDate(uuid)
	}

	meta := metadataFromRequest(req)
	if keptDate != "" {
		meta.Date = keptDate // the OPF keeps it; metadata.db gets no date
	}
	if _, _, err := opf.CleanSeries(meta.Series, meta.SeriesIndex); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// bulkMu: not at the same time as a queued bulk edit of it (bulk_queue.go).
	bulkMu.Lock()
	done := timeStage(r, "snapshot")
	before := snapBook(uuid)
	done()
	done = timeStage(r, "write")
	bookPath, modified, err := updateBookIfUnchanged(calibreDB, baseDir, uuid, &meta, req.Modified)
	done()
	bulkMu.Unlock()
	if errors.Is(err, errChangedElsewhere) {
		slog.InfoContext(r.Context(), "apply metadata: changed elsewhere since the editor was opened; not saved", "uuid", logsafe.Text(uuid))
		writeChangedElsewhere(w)
		return
	}
	if errors.Is(err, errCustomColumn) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "apply metadata", "err", logsafe.Text(err))
		http.Error(w, "Failed to update metadata: "+err.Error(), http.StatusInternalServerError)
		return
	}
	done = timeStage(r, "editlog")
	after := snapBook(uuid)
	if before != nil {
		logBookEditSnaps(currentUser(r), "edit", uuid, before, after)
	}
	done()

	// Update cached format options if present
	if val, ok := bookMetadataCache.Load(uuid); ok {
		cached := val.([]*UploadedBookMeta)
		var updated []*UploadedBookMeta
		for _, m := range cached {
			if m.Format != "current" {
				updated = append(updated, m)
			}
		}
		bookMetadataCache.Store(uuid, updated)
	}

	// The pages holding this book (the order doesn't change).
	done = timeStage(r, "pages")
	catalogChanged(uuid)
	var pages stageTimes
	refreshPagesForTimed(&pages, uuid)
	done()
	pages.note(r) // its parts: the catalog's copy, read and follow-ups, the page files
	// The Authors, Tags… pages: only those the edit changed, after answering.
	refreshCachesForEdit(before, after)

	suggestion := ""
	if req.Suggestion != 0 {
		suggestion = settleSuggestion(req.Suggestion, uuid, currentUser(r))
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"success": true,
		"uuid":    uuid,
		"path":    bookPath,
		"title":   meta.Title,
		// What the editor saves against next (foreign_writes.go).
		"modified": modified,
		// What became of the suggestion it was opened for: "accepted",
		// "partial", or "" (still open).
		"suggestion": suggestion,
	})
}

// viewHandler serves the PDF version of a book for inline viewing in the browser.
func viewHandler(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 4 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	uuid := parts[2]
	format := parts[3]

	if format != "pdf" {
		http.Error(w, "only pdf supported", http.StatusBadRequest)
		return
	}

	bookPath, err := resolveBookPath(uuid)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	files := resolveFormats(uuid, baseDir, bookPath)
	var target string
	for _, f := range files {
		if strings.TrimPrefix(filepath.Ext(f), ".") == format {
			target = f
			break
		}
	}

	if target == "" {
		http.NotFound(w, r)
		return
	}

	fullPath := filepath.Join(baseDir, bookPath, target)

	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `inline; filename="`+target+`"`)
	http.ServeFile(w, r, fullPath)
}

// generatePages reads the Calibre metadata.db and generates paginated JSON files for the library main view.
func generatePages() {
	if err := writeLibraryPages(); err != nil {
		panic(err)
	}
}

// writeLibraryPages builds the page files (in memory, page_store.go) from
// the catalog, at startup: the snapshot when the library hasn't changed
// since it was saved, else read from metadata.db.
// Removing and restoring books only edit the pages concerned (library_pages.go).
func writeLibraryPages() error {
	pagesMu.Lock()
	defer pagesMu.Unlock()
	bookPages.Clear()
	pageSlots.Clear()
	pageStoreReset()
	noteLegacyPagesDir()
	cat, err := loadOrBuildCatalog()
	if err != nil {
		return err
	}
	libraryCatalog.Store(cat)
	tableChanged(nil) // every bulk-editor row (table_journal.go)
	gapsReset()       // worked out again at the next /missing view (series_gaps.go)
	if _, err := writePagesFromCatalog(cat); err != nil {
		return err
	}
	// A new stamp every start, even when no file changed: an older run may
	// have served other contents under the stamp it would otherwise keep.
	pagesVersion.Store(time.Now().UnixNano())
	refreshFeatured()
	refreshTagRows()
	return nil
}

// resolveFormats returns a []string of filepaths to matching e-book formats
func resolveFormats(uuid, baseDir, path string) []string {
	// check cache first
	if f, ok := formatCache.Load(uuid); ok {
		return f.([]string)
	}

	// check baseDir in filesystem for e-book matching formats
	full := filepath.Join(baseDir, path)

	entries, err := libraryReadDir(full)
	if err != nil {
		return []string{}
	}

	var formats []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		} else if isCalibreFormat(e.Name()) {
			formats = append(formats, e.Name())
		}
	}

	// store in cache
	formatCache.Store(uuid, formats)

	return formats
}

// hasBookExt takes a filepath and returns true if the extension matches
// a format a book can be uploaded or imported as (e.g. .epub, .pdf, .cbz).
func hasBookExt(path string) bool {
	switch filepath.Ext(path) {
	case ".epub", ".pdf", ".mobi", ".azw3", ".djvu", ".cbz", ".cbr":
		return true
	}
	return false
}

// bookExtList names hasBookExt's formats, for messages.
const bookExtList = "EPUB, PDF, MOBI, AZW3, DJVU, CBZ, CBR"

// calibreFormats is every extension Calibre accepts as a book format
// (BOOK_EXTENSIONS in calibre/ebooks/__init__.py). A book's folder holds only
// its formats, cover.jpg and metadata.opf, so these are what a book can be
// downloaded as. Uploads accept fewer (hasBookExt).
var calibreFormats = map[string]bool{
	"azw": true, "azw1": true, "azw3": true, "azw4": true, "book": true,
	"cb7": true, "cbc": true, "cbr": true, "cbz": true, "chm": true,
	"djv": true, "djvu": true, "doc": true, "docm": true, "docx": true,
	"epub": true, "fb2": true, "fbz": true, "htm": true, "html": true,
	"htmlz": true, "iba": true, "ibook": true, "ibooks": true, "imp": true,
	"kepub": true, "kfx": true, "kpf": true, "lit": true, "lrf": true,
	"lrx": true, "markdown": true, "mbp": true, "md": true, "mobi": true,
	"odt": true, "oebzip": true, "oxps": true, "pdb": true, "pdf": true,
	"pdr": true, "pml": true, "pmlz": true, "pobi": true, "prc": true,
	"ps": true, "rar": true, "rb": true, "rtf": true, "snb": true,
	"tan": true, "text": true, "textile": true, "tpz": true, "txt": true,
	"txtz": true, "updb": true, "xhtm": true, "xhtml": true, "xps": true,
	"zbf": true, "zip": true,
}

// isCalibreFormat reports whether name has the extension of a Calibre book
// format (calibreFormats). Calibre names its files in lower case.
func isCalibreFormat(name string) bool {
	return calibreFormats[strings.TrimPrefix(filepath.Ext(name), ".")]
}

// downloadContentType is the Content-Type a format is downloaded with. Any
// format but EPUB and PDF goes as plain bytes, so that a book's .html or
// .htm format is saved, never shown as a page from our origin.
func downloadContentType(format string) string {
	switch format {
	case "epub":
		return "application/epub+zip"
	case "pdf":
		return "application/pdf"
	}
	return "application/octet-stream"
}

func formatsHandler(w http.ResponseWriter, r *http.Request) {
	uuid := filepath.Base(r.URL.Path)

	path, err := resolveBookPath(uuid)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	files := resolveFormats(uuid, baseDir, path)

	// convert to UI-friendly format list
	formats := extractFormats(files)

	w.Header().Set("Content-Type", "application/json")
	logErr(json.NewEncoder(w).Encode(formats), "failed to encode formats json")
}

// previewReadLink is a book's reader in preview mode (ReaderPageData.Preview),
// for the metadata editor: EPUB when there is one, else PDF, else a Kindle
// format (convert_read.go), else "". param names the book: "uuid" in the
// library, "import" in the import queue (no comics there).
func previewReadLink(param, id string, formats []string) string {
	for _, want := range readerFormats {
		for _, f := range formats {
			if strings.EqualFold(f, want) {
				if link := previewFormatLink(param, id, f); link != "" {
					return link
				}
			}
		}
	}
	return ""
}

// previewFormatLink is the reader's preview mode for one format of a book,
// "" for a format no reader opens.
func previewFormatLink(param, id, format string) string {
	return readerLink(param, id, format, "preview=1")
}

func extractFormats(files []string) []string {
	formats := make([]string, 0, len(files))

	for _, f := range files {
		ext := strings.TrimPrefix(filepath.Ext(f), ".")
		formats = append(formats, ext)
	}

	return formats
}

func downloadHandler(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 4 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	uuid := parts[2]
	format := parts[3] // epub, pdf, mobi

	// The index holds the books listed since the server started; the rest
	// (a reader's saved link, OPDS) are looked up in metadata.db.
	path, err := resolveBookPath(uuid)
	if err != nil {
		if !redirectMerged(w, r, uuid) {
			http.NotFound(w, r)
		}
		return
	}
	serveBookFile(w, r, uuid, path, format)
}

// serveBookFile sends a book's format file exactly as it is in the library,
// under its library file name, so KOReader's fingerprints of the copy (the
// partial MD5, or the file name's) match the library's (kosync_digest.go).
// path is the book's folder in the library. /download/ and OPDS both use it.
func serveBookFile(w http.ResponseWriter, r *http.Request, uuid, path, format string) {
	// ensure cache exists (lazy init)
	value, ok := formatCache.Load(uuid)
	files, ok2 := value.([]string) // typecast
	if !ok || !ok2 {
		files = resolveFormats(uuid, baseDir, path)
		if len(files) == 0 {
			http.NotFound(w, r)
			return
		}
	}

	// find matching file by extension
	var target string
	for _, f := range files {
		if strings.TrimPrefix(filepath.Ext(f), ".") == format {
			target = f
			break
		}
	}

	if target == "" {
		http.NotFound(w, r)
		return
	}

	fullPath := filepath.Join(baseDir, path, target)

	// safety check
	if _, err := os.Stat(fullPath); err != nil {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", downloadContentType(format))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": target}))

	http.ServeFile(w, r, fullPath)
	noteDownload(uuid, format) // for KOReader progress sync (kosync_digest.go)
}
