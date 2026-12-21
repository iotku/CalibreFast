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
- **Highlights, notes and bookmarks,** with search inside the book.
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
- **It only sends:** nothing on Hardcover is deleted or copied back, and nothing about a book you haven't shared is sent, not even to look it up.

With a server API token, Hardcover also fills in author pages (a photo, bio and years), finds the books missing from a series, and is one of the metadata editor's lookup sources.

### Manage the library

- **Metadata editor:** tag and language chips, autocomplete from your library, a formatted description editor, side-by-side comparison of your changes, and safeguards so curated metadata isn't lost. It finds ISBNs in the book's own files and looks books up on Open Library (Google Books or Hardcover with an API key).
- **Bulk editor** for many books at once, and tools to find **duplicates** and **merge** books.
- **Uploads:** EPUB and PDF metadata is read automatically, and multiple formats of one book are combined.
- **Watch folder:** books dropped into a folder wait in a review queue, where an admin checks the metadata and cover before adding them.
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

## Is this AI Slop?

Perhaps. This project is built with AI assistance, and I audit and test much of the non-boilerplate code by hand. See [AI-DISCLOSURE.md](docs/AI-DISCLOSURE.md) for the full disclosure.

## Getting started

Requires Go 1.25+ and a Calibre library with a `metadata.db`.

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

`-tags sqlite_fts5` adds SQLite's full-text search module, which Calibre's `metadata.db` uses for annotations: without it, removing books from the library fails (the server warns at startup). The Go code is in `server/`; `-o CalibreFast` is needed because Go would otherwise name the binary `server`, which is that folder. The page templates and browser files (`templates/`, `static/`) are built into the binary, so it runs from any folder and can be copied anywhere on its own. It keeps its database in `data/` (`-datadir`), relative to the folder it runs from; the catalog's page files are held in memory.

Then open [http://localhost:8080](http://localhost:8080) and sign in. Add more users from **Account → Manage users**, or with `-create-user`. Running `-create-user` again for an existing name resets that user's password.

To run it as a service that updates itself (systemd: pull, rebuild, restart), see [DEPLOY.md](docs/DEPLOY.md). To run it in Docker, see [DOCKER.md](docs/DOCKER.md).

### Options

<details>
<summary>All command-line options</summary>

| Flag | Description |
|------|-------------|
| `-basedir` | Path to your Calibre library root (required) |
| `-cachedir` | Where to store cover thumbnails (default: the current directory) |
| `-port` | Port to listen on (default `8080`) |
| `-datadir` | Where CalibreFast keeps its own database: accounts, favorites, progress, shelves (default `./data`) |
| `-allow-writes` | Let **admins** (and **editors**, for books) edit metadata, upload, change covers, manage groups and remove books (to the Recycling Bin). Off by default: without it the library's `metadata.db` is opened read-only, so the server can't change your library. |
| `-watch-dir` | A folder to watch for new books. The system reports changes to it (checked every 30 seconds where it can't). Books are moved out of it into a review queue (`/import`) and only join the library when an admin adds them. Needs `-allow-writes`; must not be inside the library or `-datadir`. |
| `-watch-dir-force-polling` | Check `-watch-dir` every 30 seconds instead of waiting for the system to report changes. For folders on network or container mounts (NFS, SMB, some bind mounts) where new books aren't noticed. |
| `-watch-library` | Follow changes Calibre (desktop or `calibre-server`) makes to `metadata.db` while CalibreFast runs: the system reports writes to the file and the library is read again a few seconds later. Nothing runs while the file is idle. On by default; `-watch-library=false` to turn it off. |
| `-watch-library-poll` | Also check `metadata.db` for other programs' changes this often (e.g. `1m`). For libraries on network mounts (NFS, SMB) written from another machine, whose writes aren't reported. Off by default. |
| `-import-dir` | Where books wait in the import queue (default: `imports` in `-datadir`). Put it on the same drive as the library: adding a book then moves its files instead of copying them. Must not be inside the library. Books already waiting in the old folder aren't moved: the server says how many at startup; move their folders across with it stopped. |
| `-import-workers` | How many books from `-watch-dir` are taken into the queue at once (default: the CPU threads, at most 8; never more than the CPU threads). File moves across file systems stay two at a time either way. |
| `-public` | Let anyone browse the catalog without signing in. **By default the whole library is private:** nothing (not even covers or book IDs) is shown until you sign in. |
| `-public-read` | Public read-only mode: anyone can also read and download books (implies `-public`) |
| `-robots-allowed` | Let search engines index the library. Only works with `-public-read`; otherwise robots.txt, an `X-Robots-Tag` header and a meta tag on every page keep them out |
| `-disable-passwords` | Nobody signs in with a password: only GitHub/Google or an admin's one-time sign-in link. Needs a provider set up ([OAUTH.md](docs/OAUTH.md#turning-passwords-off)). Stored passwords are kept, so turning it off restores them. |
| `-allow-registrations` | Let anyone create an account from the sign-in page. **Bots will try to sign up:** only use on a trusted network, such as a Tailscale network shared with people you trust. |
| `-public-url` | Your external URL, e.g. `https://books.example.com` (needed for GitHub/Google sign-in) |
| `-trusted-proxies` | Addresses or CIDR ranges of your reverse proxies, comma-separated (e.g. `127.0.0.1`). For requests from them, the visitor's address comes from `X-Forwarded-For`, so the limits on sign-in attempts count each visitor, not the proxy. Name only your own proxies: anyone else could fake the header. |
| `-trusted-types-report-only` | Report Trusted Types violations instead of refusing them (docs/SECURITY.md). Only as a stopgap if something in the browser breaks. |
| `-http2-cleartext` | Also accept HTTP/2 without TLS (h2c) alongside HTTP/1.1, from a reverse proxy that can send it: one connection then carries a page's covers all at once. On by default; `-http2-cleartext=false` for HTTP/1.1 only. Browsers never use it directly (they speak HTTP/2 only over TLS), and neither does Cloudflare Tunnel (its HTTP/2 to the origin needs HTTPS): it's for Caddy (`transport http { versions h2c }`) or Traefik (an `h2c://` server URL). |
| `-server-timing` | Send a `Server-Timing` header with every response: the server's own time (and the session lookup's), shown in the browser's developer tools next to the network's. Off by default; for looking into speed, e.g. through a tunnel. Requests over 500 ms are logged either way. |
| `-log-json` | Write the log as one JSON object per line instead of `key=value` text, for a log collector. Either way each line logged while answering a request carries its `request_id`, also sent as the `X-Request-Id` header ([DEPLOY.md](docs/DEPLOY.md#the-log)). |
| `-no-lookups` | Never look books up online: hides the metadata editor's ISBN lookup. Lookups are on by default but only happen when an admin clicks **Look up**. |
| `-no-google-books` | Never offer Google Books in the metadata editor, even with `CF_GOOGLE_BOOKS_KEY`. Open Library still works. |
| `-no-hardcover` | Never ask Hardcover (series on Missing books, and **Try Hardcover** in the metadata editor), even with `CF_HARDCOVER_TOKEN`. |
| `-no-hardcover-sync` | Don't let users link their Hardcover accounts on **Account → Hardcover** (on whenever a Hardcover OAuth client is set up; see below). |
| `-no-web-push` | Never send system notifications (Web Push) to users' devices. Users turn them on per device, off by default; notifications are always in the app ([SECURITY.md](docs/SECURITY.md#system-notifications-web-push)). |
| `-account-export`, `-account-import` | Let users export their account (favorites, statuses, progress, highlights, stats, shelves, settings) and import it on another server (both on by default). **Leave them on:** without them users are locked in to this server; lower the limits below instead. See [DEPLOY.md](docs/DEPLOY.md#moving-accounts-between-servers). |
| `-account-import-part-mb` | The largest part of an export one request may upload, in MB (default `95`, under Cloudflare's free-plan 100 MB upload limit) |
| `-upload-chunk-mb` | The largest chunk one book upload request may send, in MB (`1`–`95`, default `20`); keeps multi-file and large book uploads under proxy body limits like Cloudflare's 100 MB cap |
| `-account-import-max-mb` | How much one user's imports may store in all, in MB (default `250`); counts only what was actually stored, so importing the same file again costs nothing. An admin can reset it per user. |
| `-account-import-max-placeholders` | The most books not in this library (user placeholders) one user may bring (default `20000`) |
| `-account-delete-grace` | How long a deleted account is kept, restorable by an admin and exportable by its owner through a one-time link (default `168h`); `0` deletes it at once |
| `-recycle-bin DIR` | Where books removed from the library are kept until you empty it (default `<datadir>/recycle-bin`). On the library's filesystem, removing and restoring are instant; elsewhere the files are copied. |
| `-empty-recycle-bin AGE` | Permanently delete what was removed from the library more than `AGE` ago (`30d`, `12h`; `0` for everything) and exit. The only way to empty the Recycling Bin: it can't be done from the web. |
| `-restore-backup NAME` | With the server stopped, put back a backup from `-backup-dir` (`list` lists them with their checks) and exit. The current file is renamed aside, never deleted. See [DEPLOY.md](docs/DEPLOY.md#backups-and-restoring). |
| `-create-user NAME` | Create a user (or reset their password) and exit; add `-admin` to make them an admin |
| `-build-thumbnails` | Make every cover thumbnail missing from `-cachedir`, both the 400px one and the 600px one high-density screens ask for, then exit. Otherwise each is made the first time its cover is shown, so on a large library this saves that wait. The 400px one takes about 30–40 KB and 40 ms of one core per book; the 600px one more (2¼ times the pixels); safe to run while the server is running. |
| `-config FILE` | Read the options from a file, one `name = value` per line (see `calibrefast.conf.example`); options also on the command line win |

</details>

Every option can also be an environment variable: `CF_` and its name in capitals, `-` as `_` (`CF_BASEDIR`, `CF_ALLOW_WRITES=true`); see `calibrefast.env.example`.

### Sign-in providers, lookups and Hardcover

GitHub and Google sign-in are optional: see [OAUTH.md](docs/OAUTH.md) for step-by-step setup.

Users can link their own Hardcover accounts (**Device and Hardcover sync**, `/me/sync`) and choose books to track there (**Sync to Hardcover** on a book); nothing is shared until they do, and progress and dates only if they choose. It needs an OAuth app on Hardcover, of type **Mobile, desktop, or CLI** with **Device Authorization Grant** on, no redirect URIs, and the scopes `read:me read:library write:library read:catalog read:social write:social`; set its client ID in `CF_HARDCOVER_CLIENT_ID`. (An app set up before the authors users follow could be brought in needs `read:social write:social` added; users linked before are told to link again.) Each server registers its own app; none ships with CalibreFast. Admins see these steps on the sync page until it's set. Each user signs in on Hardcover with a code; CalibreFast never sees their password.

Google Books is offered only when `CF_GOOGLE_BOOKS_KEY` is set (an API key with the Books API enabled, as an environment variable), and only asked when an admin clicks **Try Google Books**. Without a key it isn't offered: Google's shared quota is usually used up, and Open Library is the main source. Hardcover is offered the same way (**Try Hardcover**) when `CF_HARDCOVER_TOKEN` is set, the token that also identifies series on Hardcover.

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
- [notes/Performance.md](docs/notes/Performance.md): performance notes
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

## License

MIT
