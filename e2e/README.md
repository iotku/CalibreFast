# End-to-end smoke tests (opt-in)

About 75 Playwright tests that drive the real app in Chrome: the grid and
the book popup (open, close, focus), a status change being optimistic, the
EPUB reader turning a page, opening damaged books, showing footnotes, zooming
pictures and looking up words, the PDF reader (jumps, keeping the place, the
wheel, a damaged page, reading aloud with silent voices, the scrolling
layout), a title edit in the metadata editor, the popup on
a phone-sized screen, layout shift on the grid and the popup, and the
keyboard and screen-reader paths (the popup as a modal dialog, focus coming
back to its card, the live region's announcements, the arrow keys between
cards: `a11y.spec.ts`, checked through Playwright's role locators).

They are **not** part of `go test` (that stays fast). Run them by hand, before
or after a risky UI or performance change:

    cd e2e
    bun install --frozen-lockfile   # once; installs @playwright/test only
    bun run test                    # or: bunx playwright test [file] [-g name]

A run takes about a minute. Bun runs
Playwright's test runner; Node isn't needed. The tests need:

- **Go** (the setup builds `./server` with `-tags sqlite_fts5`; or set
  `CF_E2E_BINARY` to a built server).
- **Google Chrome** installed: the tests use it (`channel: "chrome"`), so
  Playwright downloads no browser. Without Chrome, `bunx playwright install
  chromium` downloads Playwright's own build (from Microsoft's CDN) and
  `CF_E2E_CHANNEL= bun run test` uses it.
- **A Calibre library** at `TestData/Library` (not in git), or anywhere with
  `CF_E2E_LIBRARY=/path/to/library`. It is **copied**: the tests never change
  the original, even when one edits a book.

## What the setup does (`global-setup.ts`)

In a new temporary folder: builds the server, copies the library, creates an
admin account with `-create-user` (the throwaway credentials are constants
in `global-setup.ts`; the account exists only in that run's `-datadir`),
starts the server with `-allow-writes` (backups, lookups, Hardcover and Web
Push off) on a free port, and signs in once, saving the session for every
test. Afterwards the server is stopped and the folder removed;
`CF_E2E_KEEP=1` keeps it (with `server.log`) to look at. `CF_E2E_HEADED=1`
shows the browser.

## Speed budgets (`bun run budgets`)

`budgets/budgets.spec.ts` measures what docs/GOALS.md promises, on the same
temporary server: how long the common clicks take to show a change (desktop,
slow network, phone), and what a first visit to the main pages costs (requests,
compressed weight, first paint, layout shift; desktop and phone, one visit each). It prints tables and
fails nothing on speed. Close other programs first; `CF_BUDGET_RUNS` (5) sets
the runs per action.

## How the tests run

Tests run one at a time against the one server. A test that changes data puts
it back.

## Known app bugs

A test marked `test.fail(...)` documents a bug the suite found; Playwright
fails the run if it starts passing, so remove the mark with the fix.

None at the moment.

## Where Playwright comes from

`@playwright/test` (and its dependencies `playwright` and `playwright-core`,
nothing else) from the npm registry, `registry.npmjs.org`, published by
Microsoft from github.com/microsoft/playwright. The version is pinned exactly
in `package.json`, and `bun.lock` pins each tarball's SHA-512, which Bun checks
on install. To upgrade, check the new version the same way first:

    curl -s https://registry.npmjs.org/@playwright%2Ftest/<version> # repository.url, dist.tarball, dist.integrity, dist.attestations

The registry's signatures (`dist.signatures`, keys at
`https://registry.npmjs.org/-/npm/v1/keys`) and the SLSA provenance
(`dist.attestations`: built by microsoft/playwright's own publish workflow)
can be checked with `npm audit signatures` where npm is installed.
