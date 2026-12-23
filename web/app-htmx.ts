/**
 * CalibreFast library grid: the main library, filtered views and search.
 *
 * The books are one continuous grid, addressed by index. Pages (the
 * server's data-page-size books per JSON request) are only how the data
 * arrives, and the number the page box shows.
 *
 * Every row is the same height (cards have a fixed aspect ratio), so where
 * any book sits is arithmetic. Only the rows around the viewport are in the
 * DOM, between two spacers that stand in for the rest. The spacers are
 * painted as empty cards (a CSS mask), so a scroll that outruns the DOM
 * still shows the grid, never a blank. Books whose page hasn't arrived yet
 * are skeleton cards, filled in place when it does. Nothing on screen ever
 * moves, so there's no scroll compensation.
 *
 * Configured on #books:
 *   data-page-url    URL template, "{n}" -> page number
 *   data-page-size   books per page
 *   data-total-books
 *   data-empty-text
 * Page nav controls (#page-input, #prev-page, #next-page; the page-pager
 * template, in the page's sticky heading) are optional.
 *
 * The URL keeps ?page=N, the page at the top of the screen; history.state
 * keeps the exact book, so a reload or back/forward returns to the same row.
 */

import { byId, el, maybeId } from "./dom.js";
import type { Book } from "./types.js";
import { bookCard, coverUrl, setupCoverStates } from "./utils.js";
import { maxCovers } from "./cover-limits.js";
import { setupBookClickHandlers, loadBook, HASH_PREFIX, hashUuid } from "./modal.js";
import { agrees, applyChange, cachedMarks, cardBook, coverAction, fetchMarks, markCard, saveMarks, type BookChange, type BookState, type Marks } from "./reading.js";
import { startBookSync, syncBooks } from "./book-sync.js";
import { markSelected, setupSelection } from "./select-books.js";
import type { BookToDelete } from "./delete-books.js";
import { setupPageDragScroll } from "./drag-scroll.js";
import "./offline-marks.js"; // the "on this device" badge on cards
import "./search-links.js"; // the search page's author, series and tag links
import { sortRedirecting, syncSearchSort } from "./grid-sort.js"; // the sort select above the grid
import { onFilterApply, type FilterApply } from "./filter-rail.js"; // All books' filter rail (browse.go)
import { listMode, listRow, resetListSelection, setupList, type ListBook } from "./book-list.js"; // the list view, on every page of books
import "./grid-keys.js"; // the arrow keys between cards
import { onTV } from "./shell.js";

const RENDER_AHEAD = 1; // screens of rows in the DOM past the viewport, in the scroll direction
const TV = onTV();
const RENDER_BEHIND = TV ? 1 : 0.5; // ...and the other way (a TV still shows what it's sliding away from)
const FETCH_AHEAD = TV ? 8 : 2; // screens of book data fetched ahead, at least (a held arrow on a TV goes 6 lines a second or more, and its scrolling has no speed to go by)
const FETCH_LEAD = 2; // ...and at speed, how many fetch-times of scrolling ahead
const MAX_PAGE_FETCHES = 2; // concurrent page-JSON requests
const RETRY_FAILED_MS = 5000; // a page that failed isn't asked for again sooner
const READING_REFRESH_MS = 15_000; // coming back to the tab re-checks reading progress, at most this often
const READING_POLL_MS = 120_000; // while the tab is shown, marks are fetched again this often
const HISTORY_DEBOUNCE_MS = 300; // browsers throttle rapid history updates
const COVERS_WAIT_SCREENS_PER_SEC = 4; // faster than this, covers wait until it slows
const SETTLE_MS = 120; // no scrolling for this long: stopped

/** An empty card: a skeleton (page still loading) or "missing". */
function blankCard(kind: "skeleton" | "missing"): HTMLElement {
    const card = el("div", { className: `book ${kind}` });
    card.setAttribute("aria-hidden", "true");
    return card;
}

interface PageLoad {
    promise: Promise<Book[] | null>;
    ctrl: AbortController;
}

/** A place in the grid: a book, and how far (in rows) the screen's top is past its row's top. */
interface Anchor {
    index: number;
    frac: number;
}

const coversInflight = new Set<HTMLImageElement>();
const loadedCovers = new Set<string>(); // cover URLs the browser has: shown at once when re-rendered
const pageCache = new Map<number, Book[]>(); // page -> books
const loading = new Map<number, PageLoad>(); // page -> in-flight fetch
const failedAt = new Map<number, number>(); // page -> when its fetch last failed
const cards = new Map<number, HTMLElement>(); // book index -> its card in the DOM
let marks: Marks = cachedMarks(); // the user's reading, wanted, finished and favorite books (reading.ts)
let readingFetchedAt = 0;

// Elements. #books is required; the page-nav controls are optional.
const booksEl = byId("books");
const pageInputEl = maybeId("page-input", HTMLInputElement);
const prevBtn = maybeId("prev-page", HTMLButtonElement);
const nextBtn = maybeId("next-page", HTMLButtonElement);
const totalPagesEl = maybeId("total-pages");
const pageHeadEl = document.querySelector<HTMLElement>(".page-head"); // its bottom edge shows the progress
const topSpacer = makeSpacer();
const bottomSpacer = makeSpacer();

const cfg = booksEl.dataset;
const pageSize = Math.max(1, parseInt(cfg["pageSize"] ?? "", 10) || 60);
const initialTotal = Math.max(0, parseInt(cfg["totalBooks"] ?? "", 10) || 0);
const initialPageUrl = cfg["pageUrl"] ?? "";
const initialListUrl = cfg["listUrl"] ?? "";
const initialEmptyText = cfg["emptyText"] ?? "No books found.";
const initialUnfiltered = (() => {
    const p = new URLSearchParams(window.location.search);
    for (const k of ["sort", "rev", "page", "view"]) p.delete(k);
    return [...p].length === 0;
})();
let total = initialTotal;
let totalPages = Math.ceil(total / pageSize);
// The list view (book-list.ts) asks for rows: the grid's books with more
// fields. The page scrolls, as with covers, the column heads held under its
// name.
const listView = listMode && !!initialListUrl;
let pageUrlTemplate = listView ? initialListUrl : initialPageUrl;
const pageUrl = (n: number): string => pageUrlTemplate.replace("{n}", String(n));
const pageOf = (index: number): number => Math.floor(index / pageSize) + 1;

// Geometry, from the layout (measure).
let cols = 1;
let rows = 0;
let rowGap = 0;
let rowH = 0; // card height + row gap: row r starts at r * rowH

let first = 0; // books with a card in the DOM: [first, last)
let last = 0;
let anchor: Anchor = { index: 0, frac: 0 }; // where the user is; kept across relayouts
let targetPage = 1; // page the UI says we're on
let lastLabelPage: number | null = null;
let scrollDir = 1; // 1 = down, -1 = up; biases what's rendered and fetched
let speed = 0; // rows per second the user is scrolling, 0 when stopped
let fetchSecs = 0.1; // how long a page fetch takes (moving average)
let lastY = 0; // scrollY the scroll handler last saw
let lastWidth = 0;
let keyScrolling = false;
let lastProgress = "";
const progressEl = el("div", { className: "grid-progress" });
let historyTimer: ReturnType<typeof setTimeout> | undefined;
let historyPending = false; // the anchor moved since the URL was written

/** The system alerts and top bar (the bar's bottom), the page's name held under it (.page-head), and the list's heads held under that. */
const headerHeight = (): number =>
    held?.header ??
    (document.querySelector<HTMLElement>(".top-bar")?.getBoundingClientRect().bottom ?? 0) +
    (document.querySelector<HTMLElement>(".page-head")?.offsetHeight ?? 0) +
    (listView ? (document.querySelector<HTMLElement>(".book-list-head")?.offsetHeight ?? 0) : 0);
const clamp = (n: number, lo: number, hi: number): number => Math.max(lo, Math.min(n, hi));

const booksPadTop = (): number => parseFloat(getComputedStyle(booksEl).paddingTop) || 0;
const scrollPos = (): number => window.scrollY;
const scrollToTop = (top: number): void => window.scrollTo({ top, behavior: "instant" });
const scrollByY = (top: number): void => window.scrollBy({ top, behavior: "instant" });
const viewHeight = (): number => window.innerHeight - headerHeight();

/** px of the grid above the screen (under the top bar or scrolled off): row r is at the top when this is r * rowH. */
const viewTop = (): number => held?.top ?? headerHeight() - booksEl.getBoundingClientRect().top + slid();

/** On a TV the grid slides to where the page already is (tv-glide.ts): px it's still from its place. */
const slid = (): number => (TV ? parseFloat(getComputedStyle(booksEl).translate.split(" ")[1] ?? "") || 0 : 0);

/**
 * Where the grid is, read once for everything fn does. Drawing rows moves
 * nothing (setWindow), so this stays true while it does, and asking again
 * after each change would lay the page out again each time (a third of what
 * a new row costs on a TV).
 */
let held: { header: number; top: number } | null = null;
function holding(fn: () => void): void {
    if (held) return fn();
    held = { header: headerHeight(), top: viewTop() };
    try {
        fn();
    } finally {
        held = null;
    }
}

/** Rows on screen, counting partly visible ones. */
const screenRows = (): number => Math.ceil(viewHeight() / rowH) + 1;

function setStatus(text: string): void {
    const el = maybeId("status");
    if (el) el.textContent = text;
}

function clampPage(n: number): number {
    return clamp(n, 1, Math.max(1, totalPages));
}

/**
 * How far through the grid the screen is, as the line under the page's
 * heading: 0 with the first row at the top, the full width with the last
 * row at the bottom. A grid of one page shows none, as it shows no pager.
 */
function updateProgress(): void {
    if (!pageHeadEl) return;
    const room = rows * rowH - rowGap - viewHeight();
    const f = totalPages > 1 && room > 0 ? clamp(viewTop() / room, 0, 1) : 0;
    const value = f.toFixed(4);
    if (value === lastProgress) return;
    lastProgress = value;
    if (!progressEl.isConnected) pageHeadEl.append(progressEl);
    progressEl.style.transform = `scaleX(${value})`;
}

/* ------------------------------------------------------------------ */
/* Init                                                               */
/* ------------------------------------------------------------------ */

function syncPagerChrome(): void {
    if (totalPagesEl) totalPagesEl.textContent = String(totalPages);
    if (pageInputEl) pageInputEl.max = String(totalPages); // arrow keys clamp natively
    // In the page's heading; only worth showing with more than one page.
    pageInputEl?.closest<HTMLElement>(".page-pager")?.toggleAttribute("hidden", totalPages <= 1);
    updateNavigationButtons();
}

let filterReloadCtrl: AbortController | null = null;
let filterReloadGen = 0;

function beginFilterLoad(): void {
    filterReloadGen++;
    filterReloadCtrl?.abort();
    filterReloadCtrl = null;
    booksEl.classList.add("is-filtering");
    booksEl.setAttribute("aria-busy", "true");
}

function endFilterLoad(): void {
    filterReloadCtrl?.abort();
    filterReloadCtrl = null;
    booksEl.classList.remove("is-filtering");
    booksEl.removeAttribute("aria-busy");
}

/**
 * Replace the grid's contents in place when the filter rail changes.
 * Keeps the dimmed previous results visible until the first new page arrives
 * so the grid swaps straight into the new books without flashing skeletons.
 */
async function reloadForFilter(u: FilterApply): Promise<void> {
    const gen = ++filterReloadGen;
    filterReloadCtrl?.abort();
    filterReloadCtrl = null;

    const hasFilters = [...u.params].length > 0;
    const { sort, rev } = syncSearchSort(!!u.params.get("q"));
    let nextTotal = Math.max(0, u.total);
    let nextPageUrl: string;
    if (!hasFilters && initialUnfiltered && !listView) {
        nextTotal = Math.max(0, initialTotal);
        const qIdx = initialPageUrl.indexOf("?");
        nextPageUrl = u.scope && qIdx >= 0 ? window.location.pathname + initialPageUrl.slice(qIdx) : initialPageUrl;
    } else {
        const q = new URLSearchParams(u.params);
        if (u.scope && u.scopeValue) {
            q.set("scope", u.scope);
            q.set("scope_value", u.scopeValue);
        }
        if (sort) q.set("sort", sort);
        if (rev) q.set("rev", "1");
        if (listView) q.set("fields", "list");
        nextPageUrl = `/api/browse?${q}&page={n}`;
    }

    const nextAnchor = u.fromHistory ? startAnchor(nextTotal) : { index: 0, frac: 0 };
    const firstPage = pageOf(nextAnchor.index);
    let preloaded: Book[] | null = null;
    let fetchFailed = false;

    if (nextTotal > 0) {
        const ctrl = new AbortController();
        filterReloadCtrl = ctrl;
        try {
            const started = performance.now();
            const res = await fetch(nextPageUrl.replace("{n}", String(firstPage)), {
                signal: ctrl.signal,
                priority: "high",
            });
            if (!res.ok) throw new Error(`HTTP ${res.status}`);
            const books: unknown = await res.json();
            if (!Array.isArray(books)) throw new Error("not a list of books");
            if (gen !== filterReloadGen) return;
            fetchSecs = fetchSecs * 0.7 + ((performance.now() - started) / 1000) * 0.3;
            preloaded = books as Book[];
        } catch (err) {
            if (gen !== filterReloadGen) return;
            if (!(err instanceof DOMException && err.name === "AbortError")) {
                console.error(`Failed to fetch page ${firstPage}:`, err);
                fetchFailed = true;
            }
        } finally {
            if (filterReloadCtrl === ctrl) filterReloadCtrl = null;
        }
    }

    if (gen !== filterReloadGen) return;

    for (const entry of loading.values()) entry.ctrl.abort();
    loading.clear();
    pageCache.clear();
    failedAt.clear();
    if (fetchFailed) failedAt.set(firstPage, performance.now());
    for (const i of [...cards.keys()]) dropCard(i);
    for (const img of [...coversInflight]) cancelCover(img);
    first = 0;
    last = 0;
    lastLabelPage = null;
    targetPage = 1;
    scrollDir = 1;

    total = nextTotal;
    totalPages = Math.ceil(total / pageSize);
    pageUrlTemplate = nextPageUrl;
    if (preloaded) pageCache.set(firstPage, preloaded);
    booksEl.dataset["totalBooks"] = String(total);
    if (listView) resetListSelection(total);
    syncPagerChrome();
    endFilterLoad();

    if (!total) {
        rows = 0;
        topSpacer.hidden = true;
        bottomSpacer.hidden = true;
        updateProgress();
        setStatus(hasFilters ? "No books match these filters." : initialEmptyText);
        return;
    }
    setStatus("");
    measure();
    jumpTo(nextAnchor);
}

window.addEventListener("DOMContentLoaded", () => {
    if (sortRedirecting) return; // going to this page in the remembered order
    syncPagerChrome();

    // Make the hash-less URL the base history entry.
    const initialHash = window.location.hash;
    const initialBookUuid = hashUuid();
    if (initialHash) {
        history.replaceState(history.state, "", window.location.pathname + window.location.search);
    }
    window.history.scrollRestoration = "manual";

    // Nothing above the screen ever changes height, so there's nothing for
    // the browser's scroll anchoring to do but fight the spacers.
    booksEl.style.overflowAnchor = "none";
    setupCoverStates(booksEl);
    setupPageDragScroll(booksEl); // drag (and flick) the grid with the mouse, as on a phone
    booksEl.replaceChildren(topSpacer, bottomSpacer);
    lastWidth = booksEl.getBoundingClientRect().width;
    if (total > 0) {
        measure();
        jumpTo(startAnchor());
    } else {
        setStatus(initialEmptyText);
    }

    // Re-add the hash as a new entry on top, then open the modal.
    if (initialBookUuid) {
        const url = new URL(window.location.href);
        url.hash = initialHash;
        history.pushState({ ...history.state, modal: true }, "", url);
        loadBook(initialBookUuid);
    }

    setupScrollTracking();
    setupReading();
    if (listView) {
        setupList(
            {
                total,
                row: (i) => cards.get(i),
                book: (i) => pageCache.get(pageOf(i))?.[i % pageSize] as ListBook | undefined,
                rowTop: (i) => booksPadTop() + Math.floor(i / cols) * rowH,
                rowHeight: () => rowH,
                visible: () => {
                    const top = booksEl.getBoundingClientRect().top;
                    return { top: headerHeight() - top, bottom: window.innerHeight - top };
                },
                scrollBy: (dy) => scrollByY(dy),
            },
            booksEl,
        );
    }
    setupSelection(booksEl, { range: booksInRange });
    onFilterApply(reloadForFilter, {
        beforePush: () => {
            clearTimeout(historyTimer);
            historyPending = false;
        },
        onStart: beginFilterLoad,
        onCancel: endFilterLoad,
    });
});

/* ------------------------------------------------------------------ */
/* Reading progress                                                   */
/* ------------------------------------------------------------------ */

function markReading(el: HTMLElement): void {
    markCard(el, marks);
}

/** first: the page's first look, which comes with its /api/me answer (me.ts). */
async function refreshReading(first = false): Promise<void> {
    readingFetchedAt = Date.now();
    const fresh = await fetchMarks(first);
    if (!fresh) return;
    marks = fresh;
    for (const el of cards.values()) markReading(el);
    sweepKept();
}

/**
 * Books kept for offline reading (book-sync.ts): tidied by the device's
 * rules with the grid's fresh statuses, then whatever's missing downloaded
 * (the last Reading books, Saved ones ahead of time). force: a status just
 * changed here, so the Saved list is asked for again at once.
 */
function sweepKept(force = false): void {
    if (!marks.signedIn) return;
    if (force) void syncBooks({ marks, force }).catch(() => {});
    else startBookSync(marks);
}

function repaintBook(uuid: string): void {
    for (const el of cards.values()) if (cardBook(el) === uuid) markReading(el);
}

/**
 * Fetch now, and again: every READING_POLL_MS while the tab is shown, when
 * the user comes back (from the reader, another tab), and when the book
 * popup's controls disagree with the marks. Changes made here are applied
 * in place (reading.ts), without asking again.
 */
function setupReading(): void {
    void refreshReading(true);
    window.addEventListener("pageshow", (e) => {
        if (e.persisted) void refreshReading();
    });
    document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "visible" && Date.now() - readingFetchedAt > READING_REFRESH_MS) void refreshReading();
    });
    setInterval(() => {
        if (document.visibilityState === "visible" && Date.now() - readingFetchedAt >= READING_POLL_MS) void refreshReading();
    }, READING_POLL_MS / 4);

    // Saved in the book popup (user.ts).
    document.addEventListener("cf:status", (e) => {
        const change = (e as CustomEvent<BookChange>).detail;
        if (!applyChange(marks, change)) {
            void refreshReading();
            return;
        }
        saveMarks(marks);
        repaintBook(change.uuid);
        if (change.status !== undefined) sweepKept(true);
    });
    // The popup's controls, just loaded: what the server says now.
    document.addEventListener("cf:book-state", (e) => {
        if (!agrees(marks, (e as CustomEvent<BookState>).detail)) void refreshReading();
    });

    // The buttons over a card's cover (reading.ts). The "continue reading"
    // one is a plain link.
    document.addEventListener("click", (e) => {
        const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>(".cover-actions button") : null;
        const uuid = btn?.closest<HTMLElement>(".book")?.dataset["uuid"];
        if (!btn || !uuid) return;
        e.preventDefault();
        void coverAction(btn.dataset["action"] ?? "", uuid, marks, () => repaintBook(uuid));
    });
}

/**
 * Where to start: the book history.state remembers if it's from this URL's
 * page (a reload, back/forward), else the top of ?page.
 */
function startAnchor(forTotal = total): Anchor {
    const forPages = Math.max(1, Math.ceil(forTotal / pageSize));
    const urlPage = parseInt(new URLSearchParams(window.location.search).get("page") ?? "1", 10);
    const page = clamp(Number.isFinite(urlPage) ? urlPage : 1, 1, forPages);
    const state = history.state as { page?: unknown; at?: unknown; frac?: unknown } | null;
    if (
        state?.page === page &&
        typeof state.at === "number" &&
        Number.isInteger(state.at) &&
        state.at >= 0 &&
        state.at < forTotal
    ) {
        const frac = typeof state.frac === "number" ? clamp(state.frac, -1, 1) : 0;
        return { index: state.at, frac };
    }
    return { index: (page - 1) * pageSize, frac: 0 };
}

/* ------------------------------------------------------------------ */
/* Layout                                                             */
/* ------------------------------------------------------------------ */

function makeSpacer(): HTMLDivElement {
    const el = document.createElement("div");
    el.className = "grid-spacer";
    el.setAttribute("aria-hidden", "true");
    el.hidden = true;
    return el;
}

/**
 * Columns and row pitch, read from the layout so the arithmetic matches it
 * to the subpixel, and the spacers' empty-card pattern to go with them.
 */
function measure(): void {
    const cs = getComputedStyle(booksEl);
    const tracks = cs.gridTemplateColumns
        .split(" ")
        .map(parseFloat)
        .filter((w) => w > 0);
    cols = Math.max(1, tracks.length);
    rows = Math.ceil(total / cols);
    rowGap = parseFloat(cs.rowGap) || 0;
    const colGap = parseFloat(cs.columnGap) || 0;

    // Any card will do: they're all the same size. Without one, a probe.
    const probe = cards.size ? null : booksEl.appendChild(blankCard("skeleton"));
    const card = probe ?? cards.values().next().value!;
    const cardH = card.getBoundingClientRect().height;
    const radius = parseFloat(getComputedStyle(card).borderTopLeftRadius) || 0;
    probe?.remove();
    rowH = cardH + rowGap;
    if (cardH <= 0) rows = 0; // no layout (hidden): nothing to place


    // One row of empty cards; CSS repeats it down the spacers.
    let x = 0;
    let rects = "";
    for (const w of tracks) {
        rects += `<rect x="${x}" width="${w}" height="${cardH}" rx="${radius}"/>`;
        x += w + colGap;
    }
    const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${x}" height="${rowH}">${rects}</svg>`;
    booksEl.style.setProperty("--skeleton-row", `url("data:image/svg+xml,${encodeURIComponent(svg)}")`);
    booksEl.style.setProperty("--skeleton-size", `${x}px ${rowH}px`);
    booksEl.style.setProperty("--skeleton-gap", `${rowGap}px`);
}

/** New width: same book at the top, laid out for the new column count. */
function relayout(): void {
    measure();
    jumpTo(anchor);
}

/** The row range to have in the DOM when `top` is the top row. */
function windowRows(top: number): [number, number] {
    const view = screenRows();
    const ahead = Math.ceil(view * RENDER_AHEAD);
    const behind = Math.ceil(view * RENDER_BEHIND);
    const down = scrollDir > 0;
    return [Math.max(0, top - (down ? behind : ahead)), Math.min(rows, top + view + (down ? ahead : behind))];
}

function cardFor(i: number): HTMLElement {
    const books = pageCache.get(pageOf(i));
    if (!books) return blankCard("skeleton");
    const book = books[i % pageSize];
    if (!book) return blankCard("missing"); // a page shorter than the count said (rewritten since)
    if (listView) return listRow(book as ListBook, i, loadedCovers.has(coverUrl(book)));
    return bookCard(book, loadedCovers.has(coverUrl(book)));
}

/** Cards for books [from, to), registered in `cards`; insert them, then activate them. */
function makeCards(from: number, to: number): HTMLElement[] {
    const els: HTMLElement[] = [];
    for (let i = from; i < to; i++) els.push(cardFor(i));
    els.forEach((el, k) => {
        cards.set(from + k, el);
        el.dataset["index"] = String(from + k); // its place in the grid: the popup's "12 / 48"
        markReading(el);
        markSelected(el);
    });
    return els;
}

/** htmx preloading for real cards; must run once they're in the document. */
function activate(els: HTMLElement[]): void {
    for (const el of els) {
        if (!el.classList.contains("skeleton") && !el.classList.contains("missing")) setupBookClickHandlers(el);
    }
}

function dropCard(i: number): void {
    const el = cards.get(i);
    if (!el) return;
    cards.delete(i);
    for (const img of el.querySelectorAll<HTMLImageElement>(".book-cover")) {
        coversInflight.delete(img);
        if (!img.complete) img.removeAttribute("src"); // cancel the download
    }
    el.remove();
}

/**
 * Have cards for books [a, b) and only those: keeps the ones already there,
 * adds and removes at the edges. The spacers make up the rest, so whatever
 * is on screen stays exactly where it is.
 */
function setWindow(a: number, b: number): void {
    if (a !== first || b !== last) {
        let added: HTMLElement[];
        if (b <= first || a >= last) {
            for (const i of [...cards.keys()]) dropCard(i);
            added = makeCards(a, b);
            bottomSpacer.before(...added);
        } else {
            for (let i = first; i < a; i++) dropCard(i);
            for (let i = b; i < last; i++) dropCard(i);
            const before = makeCards(a, first);
            const after = makeCards(last, b);
            topSpacer.after(...before);
            bottomSpacer.before(...after);
            added = [...before, ...after];
        }
        first = a;
        last = b;
        activate(added);
    }
    sizeSpacer(topSpacer, first / cols);
    sizeSpacer(bottomSpacer, rows - Math.ceil(last / cols));
}

function sizeSpacer(el: HTMLElement, rowCount: number): void {
    el.hidden = rowCount <= 0;
    el.style.height = `${rowCount * rowH - rowGap}px`; // the grid adds the gap after it
}

/** A page's data arrived: its skeletons on screen become cards. */
function fillPage(page: number): void {
    const from = Math.max(first, (page - 1) * pageSize);
    const to = Math.min(last, page * pageSize);
    if (from >= to || !cards.get(from)?.classList.contains("skeleton")) return;
    const old: HTMLElement[] = [];
    for (let i = from; i < to; i++) old.push(cards.get(i)!);
    const fresh = makeCards(from, to);
    old.forEach((el, k) => el.replaceWith(fresh[k]!));
    activate(fresh);
}

/**
 * Bring the DOM and data in line with the scroll position: render the rows
 * around the screen, fetch the pages around them (not mid-fling), queue
 * the covers, and update the page shown.
 */
function sync(): void {
    if (rows) holding(syncHeld);
}

function syncHeld(): void {
    const top = clamp(Math.floor(viewTop() / rowH), 0, rows - 1);
    const [r0, r1] = windowRows(top);
    setWindow(r0 * cols, Math.min(total, r1 * cols));
    // Pages go by faster than they can be fetched (a scrollbar drag): they'd
    // be gone before they arrived. Skeletons until it slows.
    if ((speed * cols) / pageSize < MAX_PAGE_FETCHES / fetchSecs) fetchAround(top);
    // Covers are heavier, and only worth it once things slow down.
    if (speed * rowH < viewHeight() * COVERS_WAIT_SCREENS_PER_SEC) pumpCovers();
    updatePageLabel(pageAtTop());
    updateProgress();
}

/** Lay out the rows around a book, then scroll its row to the top of the screen. */
function jumpTo(to: Anchor): void {
    anchor = to;
    const row = clamp(Math.floor(to.index / cols), 0, Math.max(0, rows - 1));
    const [r0, r1] = windowRows(row);
    setWindow(r0 * cols, Math.min(total, r1 * cols)); // the document is full height before scrolling
    // The first row: the top of the page, so what's above the grid (a
    // filtered page's picture and description) shows too.
    if (row === 0 && to.frac === 0) scrollToTop(0);
    else scrollByY((row + to.frac) * rowH - viewTop());
    lastY = scrollPos(); // ours, not the user's: no fling, and the anchor stays exact
    sync();
    scheduleHistoryUpdate();
}

/** The anchor for the current scroll position: the nearest row's first book. */
function anchorHere(): Anchor {
    const y = viewTop() / rowH;
    const row = clamp(Math.round(y), 0, rows - 1);
    return { index: row * cols, frac: y - row };
}

/**
 * The page the top row belongs to: of its last book, so a jump to page n
 * (which puts the row with its first book at the top) shows n.
 */
function pageAtTop(): number {
    const row = clamp(Math.round(viewTop() / rowH), 0, rows - 1);
    return pageOf(Math.min(total, (row + 1) * cols) - 1);
}

/* ------------------------------------------------------------------ */
/* Fetching                                                           */
/* ------------------------------------------------------------------ */

async function fetchPage(page: number, signal: AbortSignal): Promise<Book[] | null> {
    try {
        const started = performance.now();
        const res = await fetch(pageUrl(page), { signal, priority: "high" });
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const books: unknown = await res.json();
        if (!Array.isArray(books)) throw new Error("not a list of books");
        fetchSecs = fetchSecs * 0.7 + ((performance.now() - started) / 1000) * 0.3;
        pageCache.set(page, books as Book[]);
        failedAt.delete(page);
        return books as Book[];
    } catch (err) {
        if (!(err instanceof DOMException && err.name === "AbortError")) {
            console.error(`Failed to fetch page ${page}:`, err);
            failedAt.set(page, performance.now());
        }
        return null;
    }
}

/** Cached or in-flight data for a page; fetches (abortable) if neither. */
function loadPageData(page: number): Promise<Book[] | null> {
    const cached = pageCache.get(page);
    if (cached) return Promise.resolve(cached);

    let entry = loading.get(page);
    if (!entry) {
        const ctrl = new AbortController();
        const promise = fetchPage(page, ctrl.signal).finally(() => {
            if (loading.get(page) === entry) loading.delete(page);
        });
        entry = { promise, ctrl };
        loading.set(page, entry);
    }
    return entry.promise;
}

/**
 * The library books at places [from, to] (a Shift+click's range in
 * select-books.ts): from the pages we have, fetching the others a few at a
 * time. Series and placeholder entries are left out; a page that fails to
 * load leaves its books out.
 */
async function booksInRange(from: number, to: number): Promise<BookToDelete[]> {
    to = Math.min(to, total - 1);
    const pages: number[] = [];
    for (let p = pageOf(from); p <= pageOf(to); p++) pages.push(p);
    // Scrolling meanwhile can abort a fetch it doesn't want (fetchAround): ask again.
    for (let attempt = 0; attempt < 3; attempt++) {
        const missing = pages.filter((p) => !pageCache.has(p));
        if (!missing.length) break;
        for (let k = 0; k < missing.length; k += MAX_PAGE_FETCHES)
            await Promise.all(missing.slice(k, k + MAX_PAGE_FETCHES).map(loadPageData));
    }
    const out: BookToDelete[] = [];
    for (let i = from; i <= to; i++) {
        const b = pageCache.get(pageOf(i))?.[i % pageSize];
        if (!b || b.series_card || b.placeholder) continue;
        out.push({ uuid: b.uuid, title: b.title, authors: b.authors });
    }
    return out;
}

/** Pages holding rows [r0, r1), nearest `from` first. */
function pagesOfRows(r0: number, r1: number, from: "top" | "bottom"): number[] {
    r0 = Math.max(0, r0);
    r1 = Math.min(rows, r1);
    if (r0 >= r1) return [];
    const p0 = pageOf(r0 * cols);
    const p1 = pageOf(Math.min(total, r1 * cols) - 1);
    const pages: number[] = [];
    for (let p = p0; p <= p1; p++) pages.push(p);
    return from === "top" ? pages : pages.reverse();
}

/**
 * Fetch the pages around the screen: what's on it first, then ahead in the
 * scroll direction (further the faster it goes, so pages arrive before the
 * screen does), then behind. Fetches for pages no longer wanted are
 * aborted. Each arrival fills its cards and comes back here for the next.
 */
function fetchAround(top: number): void {
    const view = screenRows();
    const ahead = Math.ceil(Math.max(view * FETCH_AHEAD, speed * fetchSecs * FETCH_LEAD));
    const behind = Math.ceil(view * RENDER_BEHIND);
    const bottom = top + view;
    const down = scrollDir > 0;
    const order = down
        ? [
              ...pagesOfRows(top, bottom, "top"),
              ...pagesOfRows(bottom, bottom + ahead, "top"),
              ...pagesOfRows(top - behind, top, "bottom"),
          ]
        : [
              ...pagesOfRows(top, bottom, "bottom"),
              ...pagesOfRows(top - ahead, top, "bottom"),
              ...pagesOfRows(bottom, bottom + behind, "top"),
          ];
    const wanted = new Set(order);

    for (const [n, entry] of loading) {
        if (!wanted.has(n)) {
            entry.ctrl.abort();
            loading.delete(n);
        }
    }

    const now = performance.now();
    for (const n of wanted) {
        if (loading.size >= MAX_PAGE_FETCHES) break;
        if (pageCache.has(n) || loading.has(n)) continue;
        if (now - (failedAt.get(n) ?? -Infinity) < RETRY_FAILED_MS) continue;
        loadPageData(n).then((books) => {
            if (!books) return;
            fillPage(n);
            sync(); // the next fetch, and the new covers
        });
    }
}

/* ------------------------------------------------------------------ */
/* Navigation                                                         */
/* ------------------------------------------------------------------ */

/** Scroll so the row with the page's first book sits under the header. */
function scrollToPage(page: number, { syncInput = true }: { syncInput?: boolean } = {}): void {
    if (!Number.isFinite(page) || !rows) return;
    page = clampPage(page);
    if (syncInput && pageInputEl) pageInputEl.value = String(page);
    scrollDir = page >= targetPage ? 1 : -1;
    jumpTo({ index: (page - 1) * pageSize, frac: 0 });
}

const pageTopRow = (page: number): number => Math.floor(((page - 1) * pageSize) / cols);
const pageBottomRow = (page: number): number => Math.floor((Math.min(total, page * pageSize) - 1) / cols);

/** Home: the top of the current page; if already there, of the previous. */
function scrollToPageTop(): void {
    const y = viewTop();
    let page = targetPage;
    if (pageTopRow(page) * rowH >= y - 2) page--;
    if (page < 1) return scrollToTop(0);
    const to = pageTopRow(page) * rowH;
    scrollByY(to - y);
}

/** End: the bottom of the current page at the bottom of the screen; if already there, the next page's. */
function scrollToPageBottom(): void {
    const y = viewTop();
    const screen = viewHeight();
    const bottomAt = (page: number): number => (pageBottomRow(page) + 1) * rowH - rowGap - screen;
    let page = targetPage;
    if (bottomAt(page) <= y + 2) page++;
    if (page > totalPages) return;
    scrollByY(bottomAt(page) - y);
}

function updatePageLabel(page: number): void {
    if (page === lastLabelPage) return;

    lastLabelPage = page;
    targetPage = page;
    // Don't overwrite what the user is typing.
    if (pageInputEl && document.activeElement !== pageInputEl) {
        pageInputEl.value = String(page);
    }
    updateNavigationButtons();
}

/** Trailing-edge debounce; only the settled position reaches history. */
function scheduleHistoryUpdate(): void {
    historyPending = true;
    clearTimeout(historyTimer);
    historyTimer = setTimeout(flushHistory, HISTORY_DEBOUNCE_MS);
}

/**
 * Writes the position to the URL (?page) and history.state (the exact
 * book). Not while the book modal is open: it closes by going back to the
 * entry before its #book/ one, and that's only a hash change (which closes
 * it) if both entries have the same ?page. The position waits until the
 * modal closes ("cf:modal-closed" from modal.ts).
 */
function flushHistory(): void {
    clearTimeout(historyTimer);
    if (!historyPending || window.location.hash.startsWith(HASH_PREFIX)) return;
    historyPending = false;
    const page = targetPage;
    try {
        const params = new URLSearchParams(window.location.search);
        params.set("page", String(page));
        history.replaceState(
            { ...history.state, page, at: anchor.index, frac: Math.round(anchor.frac * 1000) / 1000 },
            "",
            `?${params}${window.location.hash}`,
        );
    } catch (err) {
        console.warn("history.replaceState throttled:", err);
    }
}

function updateNavigationButtons(): void {
    if (prevBtn) prevBtn.disabled = targetPage <= 1;
    if (nextBtn) nextBtn.disabled = targetPage >= totalPages;
}

/* ------------------------------------------------------------------ */
/* Scroll tracking                                                    */
/* ------------------------------------------------------------------ */

function setupScrollTracking(): void {
    let scheduled = false;
    let lastT = performance.now();
    let settleTimer: ReturnType<typeof setTimeout> | undefined;

    window.addEventListener(
        "scroll",
        () => {
            if (scheduled) return;
            scheduled = true;
            const moved = (): void => {
                const now = performance.now();
                const y = scrollPos();
                const dy = y - lastY; // 0 after our own jumpTo
                speed = TV ? 0 : (Math.abs(dy) / rowH / (now - lastT || 1)) * 1000; // a TV's page is where it's going at once
                lastY = y;
                lastT = now;
                if (dy) {
                    scrollDir = dy > 0 ? 1 : -1;
                    anchor = anchorHere();
                    scheduleHistoryUpdate();
                }

                // Stopped: whatever speed held back (see sync) catches up.
                clearTimeout(settleTimer);
                settleTimer = setTimeout(() => {
                    speed = 0;
                    sync();
                }, SETTLE_MS);
                sync();
            };
            requestAnimationFrame(() => {
                scheduled = false;
                // On a TV the slide starts first: drawing books can take longer than a frame.
                if (TV) setTimeout(() => holding(moved));
                else holding(moved);
            });
        },
        { passive: true },
    );

    // Home/End step one page per press; auto-repeat is ignored.
    window.addEventListener("keydown", (e) => {
        if (e.key !== "Home" && e.key !== "End") return;
        if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey) return;
        if (e.shiftKey) return;
        if (e.target instanceof Element && e.target.closest("input, textarea, select, [contenteditable]"))
            return;
        if (window.location.hash.startsWith(HASH_PREFIX)) return; // modal open

        e.preventDefault();
        if (e.repeat || keyScrolling) return;
        keyScrolling = true;
        if (e.key === "End") scrollToPageBottom();
        else scrollToPageTop();
        requestAnimationFrame(() => (keyScrolling = false));
    });

    window.addEventListener("pagehide", flushHistory);
    // Closing a deep-linked modal clears history.state: always write it back.
    document.addEventListener("cf:modal-closed", () => {
        historyPending = true;
        flushHistory();
    });
    document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "hidden") flushHistory();
    });

    // A new width (window resize, a scrollbar appearing, rotation) changes
    // the columns and the row height: lay out again around the same book.
    // The observer runs after layout and before paint, so the reflowed grid
    // is never shown with stale spacers.
    new ResizeObserver((entries) => {
        const width = entries[0]?.contentRect.width ?? lastWidth;
        if (width !== lastWidth) {
            lastWidth = width;
            relayout();
        }
    }).observe(booksEl);
    // A new height alone (mobile URL bar) only changes how many rows to
    // render. A new width is the observer's.
    window.addEventListener("resize", () => {
        if (booksEl.getBoundingClientRect().width === lastWidth) sync();
    });
}

/* ------------------------------------------------------------------ */
/* Covers                                                             */
/* ------------------------------------------------------------------ */

/** True while the book modal is loading: grid covers wait (see modal.ts). */
let coversPaused = false;

/**
 * Abort an in-flight cover download and put it back in the queue. Removing
 * src cancels the request without firing "error" (which would mark the book
 * as having no cover); a later retry is served from the browser cache if the
 * image had already arrived.
 */
function cancelCover(img: HTMLImageElement): void {
    coversInflight.delete(img);
    const src = img.getAttribute("src");
    if (!src || img.complete) return;
    img.removeAttribute("src");
    img.setAttribute("fetchpriority", "low");
    img.dataset["src"] = src;
}

/**
 * Load covers on screen first, then the rest nearest the viewport (favouring
 * the scroll direction), keeping at most maxCovers() requests open:
 *   - off-screen covers only start once nothing on screen is waiting or loading
 *   - while an on-screen cover waits, off-screen downloads are cancelled
 *   - nothing starts while the book modal is loading
 * Each finished image pumps the queue again.
 */
function pumpCovers(): void {
    // Images removed with their card never fire load/error.
    for (const img of coversInflight) {
        if (!img.isConnected) coversInflight.delete(img);
    }
    if (coversPaused) return;

    const topEdge = headerHeight();
    const bottomEdge = window.innerHeight;
    const firstRow = topEdge - viewTop(); // where row 0 is on the screen
    const down = scrollDir > 0;
    // Distance from the viewport in px (0 = on screen); covers behind the
    // scroll direction cost double. From its place in the grid: asking the
    // browser would lay out a card that was only just added.
    const distance = (img: HTMLImageElement): number => {
        const index = Number(img.closest<HTMLElement>("[data-index]")?.dataset["index"] ?? 0);
        const top = firstRow + Math.floor(index / cols) * rowH;
        const bottom = top + rowH - rowGap;
        if (top > bottomEdge) return (top - bottomEdge) * (down ? 1 : 2);
        if (bottom < topEdge) return (topEdge - bottom) * (down ? 2 : 1);
        return 0;
    };

    const queue = [...booksEl.querySelectorAll<HTMLImageElement>(".book-cover[data-src]")].map((img) => ({
        img,
        dist: distance(img),
    }));
    const onScreenWaiting = queue.some((c) => c.dist === 0);

    let onScreenLoading = false;
    for (const img of [...coversInflight]) {
        const dist = distance(img);
        if (dist === 0) onScreenLoading = true;
        else if (onScreenWaiting) {
            cancelCover(img); // give the slot (and bandwidth) to the viewport
            queue.push({ img, dist });
        }
    }
    queue.sort((a, b) => a.dist - b.dist);

    const cap = maxCovers();
    for (const { img, dist } of queue) {
        if (coversInflight.size >= cap) break;
        if (dist > 0 && (onScreenWaiting || onScreenLoading)) break; // viewport first

        const src = img.dataset["src"] ?? "";
        delete img.dataset["src"];
        coversInflight.add(img);
        if (dist === 0) onScreenLoading = true;
        // Set before src, or it doesn't count: the screen's covers ahead of
        // anything else the page fetches; the rest stay low (cards make them low).
        img.setAttribute("fetchpriority", dist === 0 ? "high" : "low");
        img.src = src;
    }
}

// The book modal is loading: stop background covers until it's done.
document.addEventListener("cf:modal-busy", (e) => {
    coversPaused = (e as CustomEvent<boolean>).detail;
    if (coversPaused) {
        for (const img of [...coversInflight]) cancelCover(img);
    } else {
        pumpCovers();
    }
});

function onCoverSettled(e: Event): void {
    const img = e.target;
    if (!(img instanceof HTMLImageElement) || !img.classList.contains("book-cover")) return;
    if (e.type === "load") loadedCovers.add(img.getAttribute("src") ?? "");
    if (coversInflight.delete(img)) pumpCovers();
}
document.addEventListener("load", onCoverSettled, true);
document.addEventListener("error", onCoverSettled, true);

/* ------------------------------------------------------------------ */
/* Controls                                                           */
/* ------------------------------------------------------------------ */

const pageInput = pageInputEl;

if (pageInput) {
    // Arrow keys / spinner / typing: jump immediately, leave the field alone.
    pageInput.addEventListener("input", () => {
        const n = parseInt(pageInput.value, 10);
        if (Number.isNaN(n)) return; // mid-edit (empty field)
        scrollToPage(n, { syncInput: false });
    });

    // Blur / Enter: normalize whatever is in the field.
    pageInput.addEventListener("change", () => {
        const n = parseInt(pageInput.value, 10);
        if (Number.isNaN(n)) {
            pageInput.value = String(targetPage);
            return;
        }
        pageInput.value = String(clampPage(n));
    });
}

nextBtn?.addEventListener("click", () => scrollToPage(targetPage + 1));
prevBtn?.addEventListener("click", () => scrollToPage(targetPage - 1));
