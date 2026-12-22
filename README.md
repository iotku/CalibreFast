# CalibreFast

**A fast, modern web front end for your [Calibre](https://calibre-ebook.com/) library.** Browse thousands of books in one smooth grid, read EPUB, PDF and comics in the browser, and keep your place in sync with KOReader, all from a single Go binary that reads Calibre's own `metadata.db`.

![The CalibreFast home page: the book you're reading, what's up next, and new books from authors and tags you follow](docs/images/home.webp)

More screenshots: [docs/SCREENSHOTS.md](docs/SCREENSHOTS.md).

> 🔒 Don't expose the server directly to the internet with `-public` or `-public-read`. See [SECURITY.md](docs/SECURITY.md) for how to run it safely.

## What it is

CalibreFast is a personal project of mine, and I built it to scratch my own itch. I wanted a fast, simple way to browse my longstanding Calibre library without the slow performance of interfaces like Calibre-web or high resource usage of Booklore.

It reads directly from your Calibre library and builds the catalog ahead of time, so browsing feels instant: no database round-trips while you scroll. Every click answers at once; changes like starring a book or setting its status show immediately and sync in the background.

## Features

### Browse and discover

- **One continuous grid** for the whole library: the scrollbar covers every book from the start, and you can drag or flick it like on a phone. Or use the list view, with the columns you choose.
- **A home page that knows what you're reading:** the book you read last with a **Resume** button, everything else you're reading, **Up next** (your saved books, and the next book in series you've finished), new books from authors, series and tags you follow, recommendations and shuffles. Drag the rows into your own order or turn them off.
- **Search** by title, author, series, tag, publisher or ISBN, with field filters (`author:`, `lang:`, `format:`…), suggestions as you type, and filters to narrow any page.
- **Browse by author, series, publisher, tag or language,** with language codes shown as names (`eng` → English).
- **Groups** merge values that mean the same thing, like `en`/`eng`/`en-US` → English, without editing any books.

### Read

- **EPUB, PDF and comic readers** (CBZ, CBR with a manga mode) in the browser. MOBI and AZW3 open in the EPUB reader too.
- **Highlights, notes and search inside the book** (EPUB and PDF), and bookmarks in all three.
- **Read aloud** with the browser's voices, or a natural-sounding self-hosted AI voice ([TTS.md](docs/TTS.md)).
- **Offline reading:** keep books on a device, and saved books download ahead of time. Install CalibreFast as an app on your phone or desktop.
- **Resume anywhere:** your position, bookmarks and highlights sync between devices, and are kept locally in case the server is down.

### Track and sync

- **Reading status** (saved, reading, paused, finished, dropped), favorites and ratings, straight from the covers in the grid. The readers update your status as you go.
- **Reading stats:** pages per day, streaks, books finished this year, and goals.
- **Bookshelves:** your own, shared ones, and global shelves that admins and editors curate for everyone.
- **KOReader sync:** use CalibreFast as KOReader's progress sync server, so your place follows you between your Kobo, Kindle or phone and the web readers ([KOREADER.md](docs/KOREADER.md)).
- **OPDS catalog** for KOReader, Moon+ Reader, Thorium and other reading apps ([OPDS.md](docs/OPDS.md)).
- **Notifications** when a book you saved, or one by an author you follow, joins the library, in the app or as system notifications.

### Hardcover

Each user can link their own [Hardcover](https://hardcover.app/) account with a sign-in code; CalibreFast never sees their password, and linking alone shares nothing.

- **Reading sync:** turn on **Sync to Hardcover** for the books you choose, or for every book. Saved, Reading, Paused, Finished and Dropped become Want to Read, Currently Reading, Paused, Read and Did Not Finish there.
- **Progress and dates:** how far along you are (as pages), and when you started and finished, go along too if you tick them, from the web readers and KOReader alike.
- **Ratings:** your star rating on a shared book is sent too. A rating you give on Hardcover itself is never overwritten by clearing one here.
- **Followed authors:** bring the authors you follow on Hardcover in as starred authors, so their new books show on your home page and notify you. Authors not in the library yet are starred anyway, and start showing up when one of their books arrives. It works the other way too: starring an author here can follow them on Hardcover, and unstarring asks before it unfollows.
- **The right edition:** books are matched by ISBN. When Hardcover finds the wrong one, or none, search for it by title or paste a hardcover.app link.
- **Reading goes one way:** no book, status or date on Hardcover is deleted or copied back, and nothing about a book you haven't shared is sent, not even to look it up.

With a server API token, Hardcover also fills in author pages (a photo, bio and years), finds the books missing from a series, and is one of the metadata editor's lookup sources.

### Manage the library

- **Metadata editor:** tag and language chips, autocomplete from your library, a formatted description editor, side-by-side comparison of your changes, and safeguards so curated metadata isn't lost. It finds ISBNs in the book's own files and looks books up on Open Library (Google Books or Hardcover with an API key).
- **Bulk editor** for many books at once, and tools to find **duplicates** and **merge** books.
- **Uploads:** EPUB, PDF and comic (CBZ, CBR) metadata is read automatically, and multiple formats of one book are combined.
- **Watch folder:** books dropped into a folder wait in a review queue, where an editor or admin checks the metadata and cover before adding them.
- **Recycling Bin:** removed books can be restored until you empty it.

### Accounts

- Username and password, or GitHub/Google sign-in. Admins manage users and can send someone a one-time sign-in or invite link.
- **Your data is yours:** export your account (favorites, statuses, progress, highlights, stats, shelves) and import it on another server.

Everything needs an account unless you open the catalog with `-public` (or reading too, with `-public-read`). Editing metadata and uploads need an editor or admin account, creating groups an admin account, and both the `-allow-writes` flag.

See [FEATURES.md](docs/FEATURES.md) for how everything behaves, in detail.

## What it is not

- Not production ready
- Not hardened or audited for the public internet — see [SECURITY.md](docs/SECURITY.md)
- Not a full Calibre replacement or sync tool

What it aims for, and where it falls short today: [GOALS.md](docs/GOALS.md).

## Is this AI Slop?

Perhaps. This project is built with AI assistance, and I audit and test much of the non-boilerplate code by hand. See [AI-DISCLOSURE.md](docs/AI-DISCLOSURE.md) for the full disclosure.

## Getting started

Requires Go 1.27+, a C compiler (gcc or clang, for SQLite) and a Calibre library with a `metadata.db`. Go 1.26 is enough if you only build the server; `go generate`, the test that the browser files are up to date, and the systemd update script need 1.27 installed: Go 1.26 doesn't download it for them.

**Starting from nothing?** CalibreFast doesn't create libraries itself: the database format belongs to Calibre, so let Calibre make it and every Calibre tool and front end can read it. Either open Calibre and choose a new, empty folder as the library, or use Calibre's command line:

```bash
calibredb --library-path /path/to/new/library list
```

That creates an empty library (`metadata.db` and all) in that folder. Point `-basedir` at it.

```bash
git clone https://github.com/iotku/CalibreFast.git
cd CalibreFast
go build -tags sqlite_fts5 -o CalibreFast ./server

# Create the first admin (prompts for a password, min. 10 characters)
./CalibreFast -create-user yourname -admin

# Run
./CalibreFast -basedir /path/to/calibre/library -cachedir /path/to/cache
```

`-tags sqlite_fts5` adds SQLite's full-text search module, which Calibre's `metadata.db` uses for annotations: without it, removing books from the library fails (the server warns at startup). The Go code is in `server/`; `-o CalibreFast` is needed because Go would otherwise name the binary `server`, which is that folder. The page templates and browser files (`templates/`, `static/`) are built into the binary, so it runs from any folder and can be copied anywhere on its own. It keeps its database in `data/` (`-datadir`), relative to the folder it runs from. It listens on every network interface; to limit who can reach it, set `-host` (`-host 127.0.0.1`: this machine only), or use a firewall or systemd's socket ([DEPLOY.md](docs/DEPLOY.md)).

Then open [http://localhost:8080](http://localhost:8080) and sign in. Add more users from **Account → Manage users**, or with `-create-user`. Running `-create-user` again for an existing name resets that user's password.

To run it as a service that updates itself (systemd: pull, rebuild, restart), see [DEPLOY.md](docs/DEPLOY.md). To run it in Docker, see [DOCKER.md](docs/DOCKER.md).

### Options

Options can be given on the command line, as environment variables, or in a file (`-config`). The command line wins over the environment, and the environment over the file. The variable is `CF_` and the option's name in capitals, with `_` for `-`: `-allow-writes` is `CF_ALLOW_WRITES=true`. The options under "One-off tasks" and "Used by scripts and the service" work on the command line only, except `-config`, which can also be `CF_CONFIG`, and `-assets-dir`.

Give an on/off option a value with `=`: `-watch-library=false`. Without it, as in `-public false`, the server refuses to start. The values are `true`, `false`, `1` and `0`. Durations are written like `90s`, `1m` or `168h` (no days).

<details>
<summary>Every option</summary>

**Library and folders**

| Flag | Description |
|------|-------------|
| `-basedir` | Path to your Calibre library, the folder with `metadata.db` (required to run the server) |
| `-datadir` | Where CalibreFast keeps its own data: accounts, favorites, progress, shelves, and unless moved, the backups, the import queue and the Recycling Bin (default `data` in the folder it runs from). Make it readable only by the server's user. |
| `-cachedir` | Where to keep cover thumbnails, Kindle books converted for reading, and a copy of the catalog that makes starting faster (default: thumbnails in the folder it runs from, converted books in the system's temporary folder, no copy of the catalog). Safe to delete. |
| `-allow-writes` | Let **admins** (and **editors**, for books) edit metadata, upload, change covers, manage groups (admins only) and remove books (to the Recycling Bin). Off by default: without it the library's `metadata.db` is opened read-only, so the server can't change your library. |
| `-watch-library` | Follow changes Calibre (desktop or `calibre-server`) makes to `metadata.db` while CalibreFast runs: the system reports writes to the file and the library is read again a few seconds later. On by default; `-watch-library=false` reads changes only at the next start. |
| `-watch-library-poll` | Also check `metadata.db` this often (e.g. `1m`), for libraries on network mounts (NFS, SMB) written from another machine, whose writes aren't reported. Off by default. Does nothing with `-watch-library=false`. |

**Network and proxies**

| Flag | Description |
|------|-------------|
| `-host` | IP addresses to listen on, separated by commas, e.g. `127.0.0.1` behind a reverse proxy on the same machine, or `127.0.0.1,192.168.1.5`. `0.0.0.0` is every IPv4 address and `::` every IPv6 one. Default: both, on every network interface. Names such as `localhost` aren't taken, and the server doesn't start if it can't have one of the addresses. Not used when systemd passes a socket. |
| `-port` | Port to listen on, on every `-host` address (default `8080`). Not used when systemd passes a socket. |
| `-public-url` | Your external URL, e.g. `https://books.example.com`. Needed for GitHub/Google sign-in, and used in invite and sign-in links. With `https://` the session cookie is only sent over HTTPS, so signing in over plain `http://` stops working. |
| `-trusted-proxies` | Addresses or CIDR ranges of your reverse proxies, comma-separated (e.g. `127.0.0.1`). For requests from them, the visitor's address comes from `X-Forwarded-For`. Set it behind any proxy: sign-ins are limited to 10 per address in 15 minutes, and without it all visitors count as one address. Name only your own proxies: anyone else could fake the header. |
| `-http2-cleartext` | Also accept HTTP/2 without TLS (h2c) from a reverse proxy that can send it: one connection then carries a page's covers all at once. On by default; `-http2-cleartext=false` for HTTP/1.1 only. For Caddy (`transport http { versions h2c }`) or Traefik (an `h2c://` server URL); browsers and Cloudflare Tunnel never use it. |

**Who can get in**

| Flag | Description |
|------|-------------|
| `-public` | Let anyone browse the catalog without signing in. **By default the whole library is private:** nothing (not even covers or book IDs) is shown until you sign in. |
| `-public-read` | Anyone can also read and download books, and use the OPDS catalog (implies `-public`) |
| `-robots-allowed` | Let search engines index the library. Only works with `-public-read`; otherwise robots.txt, an `X-Robots-Tag` header and a meta tag on every page keep them out. |
| `-allow-registrations` | Let anyone create an account, from the sign-in page or by signing in with GitHub/Google. **Bots will try to sign up:** only use on a trusted network, such as a Tailscale network shared with people you trust. |
| `-disable-passwords` | Nobody signs in with a password: only GitHub/Google or an admin's one-time sign-in link. The server doesn't start without a provider set up ([OAUTH.md](docs/OAUTH.md#turning-passwords-off)) and warns when no admin has one linked. Stored passwords are kept, so turning it off restores them. |

**Adding books**

| Flag | Description |
|------|-------------|
| `-watch-dir` | A folder to watch for new books. The system reports changes to it (checked every 30 seconds where it can't). Books are moved out of it into a review queue (`/import`) and only join the library when an admin or editor adds them. Ignored without `-allow-writes`. It must exist, and must not overlap the library, `-datadir` or `-import-dir`. |
| `-watch-dir-force-polling` | Check `-watch-dir` every 30 seconds instead of waiting for the system to report changes. For folders on network or container mounts (NFS, SMB, some bind mounts) where new books aren't noticed. |
| `-import-dir` | Where books wait in the import queue (default `<datadir>/imports`). Put it on the same drive as the library, beside it: adding a book then moves its files instead of copying them. Must not overlap the library or contain `-datadir`. Books already waiting in the old folder aren't moved: the server says how many at startup; move their folders across with it stopped. |
| `-import-workers` | How many books from `-watch-dir` are taken into the queue at once (default: the CPU threads, at most 8; never more than the CPU threads). File moves across file systems stay two at a time either way. |
| `-upload-chunk-mb` | The largest chunk one book upload request may send, in MB (`1`–`95`, default `20`); keeps large uploads under proxy limits like Cloudflare's 100 MB |

**Backups and the Recycling Bin**

| Flag | Description |
|------|-------------|
| `-backups` | Back up the app database daily, and `metadata.db` weekly if it changed, starting when the server starts. On by default; `-backups=false` to turn it off (admins can still make one on the Server page). See [DEPLOY.md](docs/DEPLOY.md#backups-and-restoring). |
| `-backup-dir` | Where backups go (default `<datadir>/backups`). Best on another disk, and outside the library. |
| `-backup-keep` | How many backups of each kind to keep (default `7`, at least 1). If none of those passed its check, the newest older one that did is kept too. |
| `-backup-dir-warn-gb` | Warn on the Server page when `-backup-dir` holds more than this many GB (default `20`; `0` never) |
| `-recycle-bin` | Where books removed from the library are kept until you empty it (default `<datadir>/recycle-bin`). On the library's filesystem, removing and restoring are instant; elsewhere the files are copied. |
| `-recycle-bin-warn-gb` | Warn on the Server page when the Recycling Bin holds more than this many GB (default `50`; `0` never). Nothing is emptied by itself. |

**Online services**

| Flag | Description |
|------|-------------|
| `-no-lookups` | Never look books up online: no search in the metadata editor, no cover search, and nothing from Google Books or Hardcover with the server's keys. Users can still link their own Hardcover accounts (`-no-hardcover-sync` stops that). |
| `-no-google-books` | Never ask Google Books, even with `CF_GOOGLE_BOOKS_KEY`. Open Library still works. |
| `-no-hardcover` | Never contact Hardcover, even with `CF_HARDCOVER_TOKEN`: not from the metadata editor, Missing books or author pages, and users can't link their accounts (one linked earlier can still be unlinked, which ends its sign-in there). |
| `-no-hardcover-sync` | Turn off only users' Hardcover sync: nobody can link an account, and nothing is sent for those already linked (linking is possible whenever `CF_HARDCOVER_CLIENT_ID` is set) |
| `-no-web-push` | Never send system notifications (Web Push) to users' devices. Users turn them on per device, off by default; notifications are always in the app ([SECURITY.md](docs/SECURITY.md#system-notifications-web-push)). |

**Users' own data**

| Flag | Description |
|------|-------------|
| `-account-export`, `-account-import` | Let users export their account (favorites, statuses, progress, highlights, stats, shelves, settings) and import it on another server (both on by default). **Leave them on:** without them users are locked in to this server; lower the limits below instead. See [DEPLOY.md](docs/DEPLOY.md#moving-accounts-between-servers). |
| `-account-import-part-mb` | The largest part of an export one request may upload, in MB (default `95`, under Cloudflare's 100 MB; above 0) |
| `-account-import-max-mb` | How much one user's imports may store in all, in MB (default `250`; above 0). Counts only what was stored, so importing the same file again costs nothing. An admin can reset it per user. |
| `-account-import-max-placeholders` | The most books not in this library (user placeholders) one user may bring (default `20000`; `0` for none) |
| `-account-delete-grace` | How long an account its owner deleted is kept, in hours (default `168h`). Until then an admin can restore it, and its owner can export it through a link shown when they delete it. `0` deletes it at once. |

**Logging and troubleshooting**

| Flag | Description |
|------|-------------|
| `-log-json` | Write the log as one JSON object per line instead of `key=value` text, for a log collector. Either way most lines logged while answering a request carry its `request_id`, also sent as the `X-Request-Id` header ([DEPLOY.md](docs/DEPLOY.md#the-log)). |
| `-server-timing` | Send a `Server-Timing` header with every response: the server's own time (and the session lookup's), shown in the browser's developer tools. Requests of 500 ms or more are logged either way. |
| `-trusted-types-report-only` | Report Trusted Types violations instead of refusing them ([SECURITY.md](docs/SECURITY.md)). Only as a stopgap if something in the browser breaks. |

**One-off tasks** (each does its job and exits; command line only). Give them the same `-datadir`, `-basedir` and folders as the server, or its `-config`.

| Flag | Description |
|------|-------------|
| `-create-user NAME` | Create a user, or reset an existing one's password and sign them out everywhere (a deleted account not yet purged is restored). The password comes from `CF_PASSWORD`, or is asked for. |
| `-admin` | With `-create-user`: make them an admin. Does nothing on its own. |
| `-restore-backup NAME` | With the server stopped, put back a backup from `-backup-dir` (`list` lists them with their checks). The current file is renamed aside, never deleted. See [DEPLOY.md](docs/DEPLOY.md#backups-and-restoring). |
| `-empty-recycle-bin AGE` | Permanently delete what was removed from the library more than `AGE` ago (`30d`, `12h`; `0` for everything). The only way to empty the Recycling Bin: it can't be done from the web. Works while the server runs. |
| `-build-thumbnails` | Make every cover thumbnail missing from `-cachedir`, both the 400px one and the 600px one high-density screens ask for. Otherwise each is made the first time its cover is shown. The 400px one takes about 40 KB, the 600px one about 100 KB. Works while the server runs. |

**Used by scripts and the service** (you rarely type these)

| Flag | Description |
|------|-------------|
| `-config FILE` | Read the options from a file, one `name = value` per line (see `calibrefast.conf.example`). An unknown name stops the server. The systemd unit uses it. |
| `-supervise` | Hold the port open and run the server as a child process, starting it again whenever it stops, so restarts don't refuse connections. Gives up after 5 failures in a row. The Docker image uses it; with systemd, use its socket instead. |
| `-healthcheck` | Ask the server on `-host` and `-port` whether it answers (on any one of the addresses), and exit with 0 if it does, 1 if not. For Docker's `HEALTHCHECK` and monitoring scripts. |
| `-assets-dir DIR` | For development: read `templates/` and `static/` from this folder (the repository root) instead of the copy in the binary. A restart then shows template edits and new bundles without a rebuild. |

</details>

<details>
<summary>Environment variables that aren't options</summary>

| Variable | Description |
|----------|-------------|
| `CF_PASSWORD` | The password for `-create-user`, instead of asking |
| `CF_CONFIG` | The config file, as `-config` |
| `CF_GITHUB_CLIENT_ID`, `CF_GITHUB_CLIENT_SECRET` | GitHub sign-in; both, and `-public-url`, are needed ([OAUTH.md](docs/OAUTH.md)) |
| `CF_GOOGLE_CLIENT_ID`, `CF_GOOGLE_CLIENT_SECRET` | The same for Google |
| `CF_GOOGLE_BOOKS_KEY` | A Google Books API key: lookups ask Google Books too |
| `CF_HARDCOVER_TOKEN` | A Hardcover API token for the server: lookups, Missing books and author pages |
| `CF_HARDCOVER_CLIENT_ID` | This server's OAuth app on Hardcover: lets users link their own accounts |
| `GOMEMLIMIT` | Go's memory limit (e.g. `800MiB`). In a container with a memory limit it's set to 90% of that unless you set it. |
| `HTTPS_PROXY`, `NO_PROXY` | Go's usual variables: the proxy for the server's own requests to other sites |

</details>

### Sign-in providers, lookups and Hardcover

GitHub and Google sign-in are optional: see [OAUTH.md](docs/OAUTH.md) for step-by-step setup.

Users can link their own Hardcover accounts (**Device and Hardcover sync**, `/me/sync`) and choose books to track there (**Sync to Hardcover** on a book); nothing is shared until they do, and progress and dates only if they choose. It needs an OAuth app on Hardcover, of type **Mobile, desktop, or CLI** with **Device Authorization Grant** on, no redirect URIs, and the scopes `read:me read:library write:library read:catalog read:social write:social`; set its client ID in `CF_HARDCOVER_CLIENT_ID`. (An app set up before the authors users follow could be brought in needs `read:social write:social` added; users linked before are told to link again.) Each server registers its own app; none ships with CalibreFast. Admins see these steps on the sync page until it's set. Each user signs in on Hardcover with a code; CalibreFast never sees their password.

Google Books is asked only when `CF_GOOGLE_BOOKS_KEY` is set (an API key with the Books API enabled), and Hardcover only when `CF_HARDCOVER_TOKEN` is. A search in the metadata editor (**Search ISBN** or **Search title & author**) then asks them and Open Library at once; nothing is sent until an editor or admin starts one. The Hardcover token is also used for series on Missing books and for author pages: the first time a signed-in user opens an author's page, the author's name is looked up there.

## Working on the browser code

The browser code is TypeScript and CSS in `web/`. [TypeScript 7's `tsc`](https://github.com/microsoft/TypeScript), the Go-native TypeScript compiler, type-checks it; [esbuild](https://esbuild.github.io/) (also written in Go) bundles and minifies each page's script and the stylesheet into `static/dist/`. You only need this if you change the browser code: the built files are committed, so running the server needs nothing extra. Third-party libraries (htmx, pdf.js, epub.js, …) are committed too, in `static/vendor/`, and served by CalibreFast itself (see [ARCHITECTURE.md](docs/ARCHITECTURE.md#frontend) to upgrade one).

**Installing:** nothing to install separately. `tsc` and esbuild are pinned in `tools/go.mod`, and Go downloads and builds them the first time you run them. It needs Go 1.27+; no Node or npm.

**After editing a `.ts` or `.css` file** (or adding a script to a template), rebuild:

```bash
go generate ./...
```

This type-checks everything, then rewrites `static/dist/` and prints each file's size. The binary embeds `static/dist/` when it's built, so build again afterwards, or run with `-assets-dir .` from the repository root: the server then reads `templates/` and `static/` from that folder, and a restart shows template edits and new bundles without a rebuild. If there's a type error, nothing is written. Commit the source changes together with the rebuilt `static/dist/`; `go test` fails if they're out of sync.

**Type-check only**, without writing files:

```bash
go tool -modfile=tools/go.mod tsc -p tsconfig.json
```

**Updating `tsc`:**

```bash
cd tools && go get -tool github.com/microsoft/TypeScript/tsc/cmd/tsc@latest
```

Then run `go generate ./...` and `go test -tags sqlite_fts5 ./...` from the repository root. esbuild updates the same way: `cd tools && go get github.com/evanw/esbuild@latest`.

Editors: VS Code's TypeScript support reads `tsconfig.json` as-is. See [ARCHITECTURE.md](docs/ARCHITECTURE.md#frontend) for how the code is organised.

## Documentation

- [SECURITY.md](docs/SECURITY.md): the risks, and how to run CalibreFast safely
- [DEPLOY.md](docs/DEPLOY.md): running it as a systemd service, the config file, stopping it from the web
- [DOCKER.md](docs/DOCKER.md): running it in Docker, with restarts and updates that don't refuse connections
- [OAUTH.md](docs/OAUTH.md): setting up GitHub and Google sign-in
- [KOREADER.md](docs/KOREADER.md): syncing reading positions with KOReader
- [OPDS.md](docs/OPDS.md): the OPDS catalog for reading apps
- [TTS.md](docs/TTS.md): reading aloud with a self-hosted AI voice
- [SCREENSHOTS.md](docs/SCREENSHOTS.md): what it looks like, on a desktop and a phone
- [FEATURES.md](docs/FEATURES.md): how everything behaves, in detail
- [ARCHITECTURE.md](docs/ARCHITECTURE.md): how it works under the hood
- [DESIGN.md](docs/DESIGN.md): the interface's design rules
- [GOALS.md](docs/GOALS.md): the usability and performance goals, how CalibreFast measures up, and its known shortcomings
- [notes/Performance.md](docs/notes/Performance.md): benchmarks and what they decided
- [AI-DISCLOSURE.md](docs/AI-DISCLOSURE.md): how AI is used in this project

## Reusable packages

Parts of CalibreFast that are useful on their own are Go packages under `pkg/` (module `github.com/iotku/CalibreFast`), each with a README:

- [xml11](pkg/xml11/README.md): read XML 1.1 documents with `encoding/xml`
- [epubzip](pkg/epubzip/README.md): find the package document and cover inside an EPUB
- [opf](pkg/opf/README.md): read and write OPF metadata, as Calibre's `metadata.opf`
- [langcodes](pkg/langcodes/README.md): language names and ISO 639 codes
- [isbn](pkg/isbn/README.md): check ISBNs and find them in EPUB, MOBI and PDF files
- [metalookup](pkg/metalookup/README.md): look books up on Open Library, Google Books and Hardcover
- [hardcover](pkg/hardcover/README.md): Hardcover's GraphQL API for series and their books
- [kosync](pkg/kosync/README.md): KOReader progress sync protocol building blocks
- [koreader](pkg/koreader/README.md): KOReader positions ↔ EPUB CFIs, annotation files, Lua data files
- [imageutil](pkg/imageutil/README.md): covers, thumbnails, a PDF's first-page picture
- [filehash](pkg/filehash/README.md): cached SHA-256 of files
- [textkey](pkg/textkey/README.md): text folded for comparing, sorting and matching titles and names
- [mobi](pkg/mobi/README.md): read MOBI and AZW3, and convert them to EPUB
- [bookdiff](pkg/bookdiff/README.md): compare two copies of a book
- [pdfmeta](pkg/pdfmeta/README.md): a PDF's metadata and page count, without reading it all
- [logsafe](pkg/logsafe/README.md): make text from data safe to log

## License

MIT
