# Goals, and where CalibreFast falls short

What CalibreFast aims for, how it measures up today, and what is known to be missing or wrong. The rules that follow from the goals are in [DESIGN.md](DESIGN.md), the raw benchmark numbers in [notes/Performance.md](notes/Performance.md).

CalibreFast puts a Calibre library on the web for a household or a group of friends: fast to browse on any device, pleasant to read in, and safe to leave running next to a library that Calibre also uses. When goals conflict, safety comes before perceived speed, then fewer clicks, then looks.

**Status** means: **met**, **partly** (the exception is named), **missed**, or **not measured** (a target nobody has checked). Update the numbers when you measure again, with the date.

## Speed on screen

Measured 2026-12-22 on an Apple M4 with Chrome, the server on the same machine, five runs per action and one visit per page, with `bun run budgets` in `e2e/` ([how](../e2e/README.md)). "Slow network" adds 400 ms to every request at 1.6 Mbit/s. "Phone" is a 390×844 screen, a processor slowed four times, 150 ms and 9 Mbit/s. A real phone was not measured.

| Goal | Result | Status |
|---|---|---|
| Every click shows a response within 100 ms | 18–33 ms (median) for opening a book, star, Saved, status, the shelf picker, next page and filters, the same on a slow network. Slowest: 91 ms, the first book opened on the phone, where next page doesn't apply | **met** for these; other actions not measured |
| Marks show at once and are sent afterwards | Star, Saved, status, shelves, Pin to home and Feature. A series added to a shelf waits for the server | **partly** |
| Nothing jumps while a page loads (layout shift 0.01 or less) | All books, Saved and Shelves: 0–0.005. A book's page: 0.001, phone 0.028. **Discover: 0.043, phone 0.145. Authors: 0.088, phone 0.152** | **missed** on Discover and Authors |
| A page is light | See the table below. No limit has been set | **not measured** against a target |
| No page waits on the library's disk | Lists come from memory. A book's page or popup reads its `metadata.opf` from the library | **partly** |

A first visit, nothing cached (sizes as sent):

| Page | Requests without pictures | Scripts and styles | Page and data | First paint, desktop | First paint, phone |
|---|---:|---:|---:|---:|---:|
| Discover | 15 | 141 KB | 36 KB | 28 ms | 492 ms |
| All books | 13 | 134 KB | 25 KB | 52 ms | 492 ms |
| A book's page | 9 | 88 KB | 26 KB | 56 ms | 504 ms |
| Authors | 7 | 67 KB | 15 KB | 52 ms | 424 ms |
| Shelves | 11 | 84 KB | 14 KB | 28 ms | 440 ms |
| Saved | 10 | 134 KB | 11 KB | 32 ms | 488 ms |

Covers come on top: about 1.5 MB on All books and 2.5 MB on Discover on a desktop, 0.7 to 1 MB on a phone.

## Speed of the server

Measured 2026-12-22 with `tools/bench-library.sh` on the same machine, with a synthetic library of 100,000 books on an SSD. No targets were ever written down for these, so the first column says what they're for.

| Goal | 100,000 books | 10,000 books |
|---|---:|---:|
| Starts quickly when `metadata.db` hasn't changed | 0.3 s | 0.02 s |
| Reads the whole library when it has | 1.0 s | 0.09 s |
| Saves an edit without a wait | 13 ms | 8 ms |
| Rebuilds the category lists without holding up pages | 20 ms | 2 ms |
| Ranks recommendations while the page loads | 1.5 ms (32 ms after a library change) | 1.3 ms |
| Makes new thumbnails | 135 a second | 138 a second |

- **Memory:** 115 MB of live data at 68,000 books (2026-12-18). Smaller is wanted, as long as lookups stay as fast.
- **Idle:** close to no processor time when nobody is using it. **Not measured.**
- **A library on a sleeping hard disk:** lists open without waking it. A book's page or popup, a cover without a thumbnail, a book file or an edit does wake it. Not measured on a cold disk.

## Usability

| Goal | Status |
|---|---|
| Read, download, star, Saved, status and shelves are one click from a book, without leaving the page | **met** |
| A single mistake can be undone instead of confirmed first | **partly**: removing a book or a format asks first and also offers Undo, on purpose, since it affects everyone. Withdrawing a request, unlinking a series and deleting a placeholder ask although they could offer Undo |
| Everything works with the keyboard and a screen reader | **partly**: the popup, the grid, the list view and the EPUB reader's contents are tested (`e2e/tests/a11y.spec.ts`), other pages aren't |
| Everything works by touch, with targets of at least 44 px | **missed** in places: the top bar's buttons are 36 px on a phone, the sort direction and the grid/list switch about 27 px, and most controls in the library editor are smaller than 44 px |
| Works offline for books that were opened, over HTTPS | **met** |
| A light and a dark theme from one set of colors | **met** |

## Safety of the library

| Goal | Status |
|---|---|
| Never changes the library unless `-allow-writes` is on | **met** |
| A save never overwrites a change made elsewhere since the editor was opened | **met** |
| Removed books can be restored | **met**, except that restoring a book that was merged doesn't bring back its readers' activity and statistics |
| Backups are made and checked without anyone thinking of it | **met** |
| Restarts and updates don't refuse connections | **met** under `-supervise`; with systemd's socket checked by the repository's own tests, not on a live system; in Docker **reviewed, not run** |
| Books and metadata can't run code or load anything from other sites | **met**, see [SECURITY.md](SECURITY.md) |

## Not tested

These work as far as the code and stand-ins can show, but weren't checked against the real thing: signing in with GitHub and Google, Hardcover, web push messages, a KOReader device, Docker, Caddy, and systemd on a live machine.

## Known shortcomings

### The library

- **Replacing `metadata.db` while the server runs** (restoring a copy, for example) leaves the old library showing, and every edit fails until a restart. *Workaround:* stop the server first.
- **A book without `metadata.opf` can't be opened**, neither its page nor the editor, although `metadata.db` has all its data. *Workaround:* let Calibre write the file.
- **After a save that couldn't write `metadata.opf`**, or a change in Calibre that it hasn't written there yet, the book's page and popup show the old details, though lists and the editor are right.
- **A save fails at once if another program is writing** to `metadata.db`, with "database is locked", instead of waiting a moment. *Workaround:* save again.
- **The editor drops some OPF fields** it doesn't know: contributor, rights, source, relation, type, format, coverage and the guide.
- **Two files of the same name and format in one upload** both fail, with a database error for a message.
- **Files of a type that isn't supported are left out of an upload** without a word.
- **The same file isn't noticed as a duplicate** once the two titles differ.
- **A change that couldn't be put into the catalog** is only logged, and tried again with the next change.
- **`imports-discarded` and `edit-log/covers` in the data folder grow for ever.** *Workaround:* delete old files by hand; changes whose files are gone can't be undone any more.

### Speed

- **Pages and API answers aren't compressed by the server**, only scripts, styles, grid pages and the library editor's table are. *Workaround:* a proxy that compresses.
- **A few lookups by uuid read the whole `books` table** (removing a format, for example), because Calibre has no index for it. It shows from about 70,000 books on network storage.
- **The first search after an edit rebuilds the search index**, which is noticeable at 100,000 books.
- **Discover's data has no `ETag` and holds every Reading and Saved book**, so it's sent whole on every visit.
- **A cover that can't be read is tried again on every view.**
- **Flicking fast through All books** can keep the grid drifting for several seconds in a slow window.

### Reading and accounts

- **KOReader's dates have no time zone.** If the device's differs from the server's, a new change can look old and be left out.
- **A KOReader position that can't be placed** leaves the web reader at its older place without saying so.
- **`-public-url` with a path or without `https://`** is accepted without a warning, and makes wrong links.

### Running it

- **Misspelled `CF_` variables are ignored** without a warning.
- **Wrong folder options are noticed late.** A wrong `-watch-dir` or `-import-dir` stops the server only after the catalog has been built; a wrong `-backup-dir` or `-cachedir` logs an error and the server runs on.
- **`-watch-library-poll` does nothing** with `-watch-library=false`.
- **Many log lines have no `request_id`,** and errors in the options are logged before `-log-json` takes effect.
- **After going back to an older build, Update now says "Already running the latest build"**, even when a newer one is built.
- **At every start the systemd unit looks for updates first.** If the network drops the connection silently, the start can hang for up to 15 minutes, then fails and is tried again.
- **The Docker image isn't built by the automatic checks**, so a mistake there can go unnoticed.

### The project itself

- **The style tests catch the common forms, not all.** Named colors, one-line transitions and `font:` shorthands pass them.
- **A few Go tests fail when they run after certain others** (`TestApproveRefusesDuplicates` is one).
- **A browser test sometimes fails with "worker process exited unexpectedly"**: Bun ends Playwright's worker, not the app. *Workaround:* run that test again.
- **Two screenshots** (`popup.webp`, `phone-popup.webp`) show an older layout.

## Not planned

Decided against, so there's no need to propose them again without a new reason:

- **Several libraries** in one server.
- **Searching the text of every book.** Search inside the open book is there.
- **Sending books to a device by email.**
- **Keeping the catalog and all covers for offline use.** Opened books are kept.
- **Splitting the scripts into shared parts.** Measured: 20–30 more requests and a first load about 30% bigger ([notes/Performance.md](notes/Performance.md)).

For now, also: signing in through a proxy's own login (forward auth), and an automatic accessibility checker (axe-core). Low priority: reading only what changed after Calibre edits the library.
