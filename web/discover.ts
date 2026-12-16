/**
 * The Discover page ("/", templates/discover.html; docs/notes/Discover.md).
 *
 * The page is the same for everyone; this fills in its rows from the static
 * page files (cached for good under ?v=) and what's personal:
 *   - Shuffle: the next strip of the server's random order
 *     (pages/shuffle/), walked a strip per load (or per click of Shuffle)
 *     so the same books don't come back until the whole library has gone
 *     by; Previous goes back through the strips shown. Books the user
 *     finished are skipped. There's deliberately no link to /shuffle.
 *   - Shelves: the signed-in user's pinned and featured shelves (from
 *     /api/me/home), which they can unpin and reorder; for a signed-out
 *     visitor, the featured ones (pages/discover/featured.json). A pinned
 *     tag's row starts somewhere new on each load and walks its tag with
 *     Shuffle and Previous, like the "More in" rows. A pinned series shows
 *     its books in order, without the ones the user finished unless they
 *     turn on the row's Show finished.
 *   - The reading desk (discover-desk.ts), first: the book read last,
 *     large, with the others being read under it, and Up next beside it
 *     (signed in): the next book of each series the user finished one of
 *     (✕ takes it off for good), then Saved in its order, arranged with
 *     Edit. For a signed-out visitor, what was read on this device.
 *   - Finish what you started (signed in): paused books, and books being
 *     read that haven't been opened for a while.
 *   - Because you read X (signed in): suggestions grouped by the book that
 *     brought them in (/api/me/home's because).
 *   - Recommended for you (signed in): from /api/me/home, next in series
 *     first, each with what it follows or is like. It stays the same until
 *     the user asks for more (Refresh: the next page of their list, from
 *     /api/me/recommended/next); Not interested on a card hides that book
 *     from their recommendations for good, with Undo in its place.
 *   - More in <tag>: a few tag rows; the signed-in user's strongest tags
 *     first, then picked at random from the index in the page (weighted by
 *     size; tags an admin included weighted up), each filled from
 *     /api/tag-strip as it nears the screen and walked a strip at a time
 *     with its own Shuffle and Previous, like the Shuffle row.
 *   - Recently added: the start of pages/page1.json.
 *   - The heading: a greeting, the quote of the day (wide screens) and a
 *     line of the user's reading stats; for
 *     signed-out visitors, the sign-in line beside the desk.
 *
 * The rows are one list, in the order the user arranged it with Edit (in
 * the top bar): drag or Move up / Move down, and every section but
 * Continue reading can be turned off. Kept with the user's account
 * (/api/me/home-layout), or in this browser for a signed-out visitor. Each
 * row's icon goes to its page (or pins a "More in" tag); its ✕ takes a
 * pinned row off the page, or a tag out of the "More in" rows for good.
 *
 * Covers use the same URLs (coverUrl) and cards (bookCard) as the
 * grid, so a cover cached there is cached here. They load on-screen first,
 * a few at a time (maxCovers).
 */

import { api, byId, el, icon, lineIcon, maybeId, randomInt, safeUrl, type SvgShape } from "./dom.js";
import type { Book } from "./types.js";
import { bookCard, coverUrl, setupCoverStates } from "./utils.js";
import { makeReorderable, type Reorderable } from "./reorder.js";
import { setupSelection } from "./select-books.js";
import { showEditing } from "./editing-tag.js";
import { setupBookClickHandlers, loadBook, hashUuid } from "./modal.js";
import {
    agrees,
    applyChange,
    cachedMarks,
    cardBook,
    coverAction,
    markCard,
    marksFromAnswer,
    saveMarks,
    type BookChange,
    type BookState,
    type Marks,
    type StoredMarks,
} from "./reading.js";
import { forgetLocalReading, localReading, LOCAL_FINISHED } from "./local-reading.js";
import { readerUrl } from "./formats.js";
import { maxCovers } from "./cover-limits.js";
import { setupDragScroll, setupPageDragScroll } from "./drag-scroll.js";
import "./offline-marks.js"; // the "on this device" badge on cards
import { startBookSync, syncBooks } from "./book-sync.js";
import { fetchStats, keepStats, statsLine, statsSkeleton } from "./stats-data.js";
import { arrangeQueue, showDesk, splitIdle, type HomeProgress, type QueueBook } from "./discover-desk.js";
import {
    cleanLayout,
    DEFAULT_ORDER,
    effectiveSectionStyle,
    isBeside,
    isUpNextUndocked,
    mergeOrder,
    normalizeOrder,
    TOGGLEABLE,
    updateSectionStyle,
    type Layout,
    type SectionStyle,
    type SectionSize,
    type SectionView,
} from "./discover-layout.js";

const STRIP = 12; // books in a row
const PIN_STRIP = 24; // books in a pinned tag's row (Go: shelfRowBooks)
const CURSOR_KEY = "cf-shuffle"; // ShuffleState
const LAYOUT_KEY = "cf-home-layout"; // a signed-out visitor's layout and hidden tags

const root = byId("discover");
const cfg = root.dataset;
const version = cfg["version"] ?? "";
const pageSize = Math.max(1, parseInt(cfg["pageSize"] ?? "", 10) || 60);
const totalBooks = parseInt(cfg["totalBooks"] ?? "", 10) || 0;
const shuffleTotal = parseInt(cfg["shuffleTotal"] ?? "", 10) || 0;
const featuredVersion = cfg["featuredVersion"] ?? "";

let marks: Marks = cachedMarks();

const store = {
    get(key: string): string | null {
        try {
            return localStorage.getItem(key);
        } catch {
            return null;
        }
    },
    set(key: string, value: string): void {
        try {
            localStorage.setItem(key, value);
        } catch {
            /* storage blocked: this visit only */
        }
    },
};

/** An element with attributes (aria-*, data-*, title…) set as given. */
function withAttrs<T extends Element>(e: T, attrs: Record<string, string>): T {
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
    return e;
}

/** A button of a row's tools: type="button", class, attributes and contents. */
function rowButton(cls: string, attrs: Record<string, string>, ...children: (Node | string)[]): HTMLButtonElement {
    return withAttrs(el("button", { type: "button", className: cls }, ...children), attrs);
}

/** A row's "See all" button. */
function seeAll(href: string): HTMLAnchorElement {
    return el("a", { href: safeUrl(href), className: "row-btn row-all" }, el("span", {}, "See all"), icon(lineIcon(16), "M9 6l6 6-6 6"));
}

const SHUFFLE_ICON = () => icon(lineIcon(16), "M16 3h5v5M4 20L21 3M21 16v5h-5M15 15l6 6M4 4l5 5");
/** A row's 20px icon; fill for a filled one. */
const rowIcon = (fill: string, ...shapes: (SvgShape | string)[]) => icon({ ...lineIcon(20), fill }, ...shapes);
const PIN_PATHS = [
    "M12 17v5",
    "M9 10.8V4h6v6.8a2 2 0 0 0 1.1 1.8l1.8.9a2 2 0 0 1 1.1 1.8V17H5v-1.7a2 2 0 0 1 1.1-1.8l1.8-.9A2 2 0 0 0 9 10.8z",
    "M8 3h8",
];
const PIN_ICON = () => rowIcon("none", ...PIN_PATHS);
const PINNED_ICON = () => rowIcon("currentColor", ...PIN_PATHS);
const TAG_ICON = () => rowIcon("none", "M20.6 13.4l-7.2 7.2a2 2 0 0 1-2.8 0L2 12V2h10l8.6 8.6a2 2 0 0 1 0 2.8z", ["circle", { cx: 7, cy: 7, r: 1.5 }]);
const SERIES_ICON = () => rowIcon("none", "M4 4h4v16H4zM10 4h4v16h-4zM15 5l3.5-1 3 15-3.5 1z");
const CHECK_ICON = () => icon(lineIcon(16, 2.5), "M5 12l5 5 9-10");
const SHELVES_ICON = () => rowIcon("none", "M5 4v16M10 4v16M14.5 5l4 15M3 20h18");
const X_ICON = () => icon(lineIcon(16, 2.5), "M6 6l12 12M18 6L6 18");
const BACK_ICON = () => icon(lineIcon(16), "M9 14L4 9l5-5", "M4 9h11a5 5 0 0 1 0 10h-3");

const UP_ICON = () => icon(lineIcon(16), "M18 15l-6-6-6 6");
const DOWN_ICON = () => icon(lineIcon(16), "M6 9l6 6 6-6");
const STRIP_ICON = () => icon(lineIcon(16), "M3 6h18", "M3 10h18", "M3 14h18", "M3 18h18");
const BESIDE_ICON = () =>
    icon(lineIcon(16), ["rect", { x: 3, y: 4, width: 7.5, height: 16, rx: 1 }], ["rect", { x: 13.5, y: 4, width: 7.5, height: 16, rx: 1 }]);
const GRID_ICON = () =>
    icon(
        lineIcon(16),
        ["rect", { x: 3, y: 3, width: 7, height: 7, rx: 1 }],
        ["rect", { x: 14, y: 3, width: 7, height: 7, rx: 1 }],
        ["rect", { x: 3, y: 14, width: 7, height: 7, rx: 1 }],
        ["rect", { x: 14, y: 14, width: 7, height: 7, rx: 1 }],
    );

/** A tag row's Previous and Shuffle (hidden when the tag fits in one strip). */
function tagStepButtons(name: string, hidden: boolean): HTMLButtonElement[] {
    const back = rowButton("row-btn", { "data-act": "tag-back", "aria-label": `Previous books in ${name}` }, BACK_ICON(), el("span", {}, "Previous"));
    back.disabled = true;
    const next = rowButton("row-btn", { "data-act": "tag-next", "aria-label": `More books in ${name}` }, SHUFFLE_ICON(), el("span", {}, "Shuffle"));
    back.hidden = next.hidden = hidden;
    return [back, next];
}

/* ------------------------------------------------------------------ */
/* Page files                                                          */
/* ------------------------------------------------------------------ */

const pageFiles = new Map<string, Promise<Book[] | null>>();

/** A page file's books ([] when it can't be had). */
async function pageFile(dir: string, n: number): Promise<Book[]> {
    return (await pageFileOrNull(dir, n)) ?? [];
}

/** A page file's books, or null when it can't be had (offline, an error). */
function pageFileOrNull(dir: string, n: number): Promise<Book[] | null> {
    return booksFile(`${dir}page${n}.json?v=${encodeURIComponent(version)}`);
}

/**
 * A file of books, fetched once; null when it can't be had. A failure isn't
 * kept, so a later try (back online) fetches it again.
 */
function booksFile(url: string): Promise<Book[] | null> {
    let p = pageFiles.get(url);
    if (!p) {
        p = fetch(url, { credentials: "same-origin" })
            .then((r) => (r.ok ? (r.json() as Promise<Book[] | null>).then((b) => b ?? []) : null))
            .catch(() => null);
        pageFiles.set(url, p);
        void p.then((b) => {
            if (b === null && pageFiles.get(url) === p) pageFiles.delete(url);
        });
    }
    return p;
}

/* ------------------------------------------------------------------ */
/* Rows                                                                */
/* ------------------------------------------------------------------ */

const loadedCovers = new Set<string>(); // cover URLs the browser has: shown at once

/**
 * Fill a row. With hint, an empty row stays, showing how to fill it (the
 * layout is the same for everyone); without, it's hidden. all shows its
 * "See all" link.
 */
function fillRow(row: string | HTMLElement, books: Book[], { hint = false, all = false } = {}): void {
    const section = typeof row === "string" ? byId(row) : row;
    const list = section.querySelector<HTMLElement>(".row-books");
    if (!list) return;
    list.replaceChildren(...books.map((b) => bookCard(b, loadedCovers.has(coverUrl(b)))));
    for (const card of list.querySelectorAll<HTMLElement>(".book")) markCard(card, marks);
    setupBookClickHandlers(list);
    const hintEl = section.querySelector<HTMLElement>(".row-hint");
    if (hintEl) hintEl.hidden = !(hint && books.length === 0);
    list.hidden = books.length === 0;
    const allEl = section.querySelector<HTMLElement>(".row-all");
    if (allEl) allEl.hidden = !all;
    section.hidden = books.length === 0 && !hint;
    pumpAfterFill();
}

async function latestRow(): Promise<void> {
    if (!totalBooks) return;
    fillRow("row-latest", (await pageFile("/pages/", 1)).slice(0, STRIP), { all: true });
}

/*
 * Shuffle state, kept in localStorage (cf-shuffle) so it carries across
 * loads: where each strip shown started (the last is the one on screen),
 * and where the next one starts. Strips are consecutive stretches of the
 * server's random order, so going forward never repeats until the whole
 * order has gone by; Previous steps back through the strips shown.
 */
interface ShuffleState {
    version: string;
    starts: number[]; // strips shown, oldest first; the last is on screen
    next: number; // where the next strip starts
}
const SHUFFLE_HISTORY = 20; // strips Previous can go back through

function loadShuffle(): ShuffleState {
    try {
        const v = JSON.parse(store.get(CURSOR_KEY) ?? "null") as Partial<ShuffleState> | null;
        const ok = (n: unknown): n is number => Number.isInteger(n) && (n as number) >= 0 && (n as number) < shuffleTotal;
        if (v?.version === version && ok(v.next) && Array.isArray(v.starts) && v.starts.every(ok)) {
            return { version, starts: v.starts.slice(-SHUFFLE_HISTORY), next: v.next };
        }
    } catch {
        /* unreadable: start somewhere new */
    }
    // A restart made a new order (or first visit): a random place, so
    // visitors don't all start on the same strip.
    return { version, starts: [], next: randomInt(shuffleTotal) };
}

let shuffle: ShuffleState = { version, starts: [], next: 0 };

/**
 * STRIP books of the random order from start, skipping finished ones and
 * wrapping at the end; and where the strip after it starts.
 */
async function stripFrom(start: number): Promise<{ books: Book[]; end: number; failed: boolean }> {
    const books: Book[] = [];
    let i = start;
    const pages = new Set<number>();
    for (let scanned = 0; books.length < STRIP && scanned < shuffleTotal; scanned++) {
        const page = Math.floor(i / pageSize) + 1;
        // A strip spans a page or two; finished books can stretch it, but
        // never let one walk the whole order fetching every page.
        if (!pages.has(page) && pages.size >= STRIP_MAX_PAGES) break;
        pages.add(page);
        const list = await pageFileOrNull("/pages/shuffle/", page);
        // Can't be had (offline): stop here rather than going on to try
        // every other page; the strip resumes from this spot next time.
        if (list === null) return { books, end: i, failed: true };
        const book = list[i - (page - 1) * pageSize];
        if (book && !marks.finished.has(book.uuid) && !marks.dropped.has(book.uuid)) books.push(book);
        i = (i + 1) % shuffleTotal;
    }
    // Went all the way round (a library smaller than a strip): start the
    // next one further on anyway, so it isn't the same books in the same order.
    if (i === start) i = (start + Math.max(1, Math.floor(books.length / 2))) % shuffleTotal;
    return { books, end: i, failed: false };
}

const STRIP_MAX_PAGES = 3; // page files one strip may fetch

let shuffling = false; // a strip is being fetched: ignore more clicks

/** Show the strip at start: a new one (push) or one already in the history. */
async function showStrip(start: number, push: boolean): Promise<void> {
    shuffling = true;
    try {
        const { books, end, failed } = await stripFrom(start);
        // Offline: leave what's shown and where we are alone.
        if (failed) return;
        if (push) shuffle.starts = [...shuffle.starts, start].slice(-SHUFFLE_HISTORY);
        shuffle.next = end;
        store.set(CURSOR_KEY, JSON.stringify(shuffle));
        fillRow("row-shuffle", books);
    } finally {
        shuffling = false;
        updateShuffleButtons();
    }
}

const PRELOAD_STRIPS = 2;

/** The covers of the next PRELOAD_STRIPS strips, into the browser's cache. */
async function preloadAhead(): Promise<void> {
    if (!shuffleTotal || shuffling) return;
    let at = shuffle.next;
    for (let k = 0; k < PRELOAD_STRIPS; k++) {
        const { books, end, failed } = await stripFrom(at);
        for (const b of books) preloadCover(coverUrl(b));
        if (failed) return;
        at = end;
    }
}

function updateShuffleButtons(): void {
    const back = maybeId("shuffle-back", HTMLButtonElement);
    if (back) back.disabled = shuffling || shuffle.starts.length < 2;
    const next = maybeId("shuffle-next", HTMLButtonElement);
    if (next) next.disabled = shuffling;
}

/** On load: the strip after the last one shown (or a new place). */
async function shuffleRow(): Promise<void> {
    if (!shuffleTotal) return;
    shuffle = loadShuffle();
    const nextBtn = maybeId("shuffle-next");
    nextBtn?.addEventListener("click", () => {
        if (!shuffling) void showStrip(shuffle.next, true).then(() => {
            // Still on the button: get the strips after this one ready too.
            if (nextBtn.matches(":hover, :focus-visible")) void preloadAhead();
        });
    });
    // About to shuffle: fetch the covers of the next two strips now, so they
    // show at once when they come.
    nextBtn?.addEventListener("pointerenter", () => void preloadAhead());
    nextBtn?.addEventListener("focus", () => void preloadAhead());
    maybeId("shuffle-back")?.addEventListener("click", () => {
        if (shuffling || shuffle.starts.length < 2) return;
        shuffle.starts = shuffle.starts.slice(0, -1);
        void showStrip(shuffle.starts[shuffle.starts.length - 1]!, false);
    });
    await showStrip(shuffle.next, true);
}

/* ------------------------------------------------------------------ */
/* Covers                                                              */
/* ------------------------------------------------------------------ */

const coversInflight = new Set<HTMLImageElement>();
let coversPaused = false;

/** The page's measurements, once per pass over the covers. */
interface CoverView {
    header: number;
    width: number;
    height: number;
    rows: Map<Element, DOMRect>;
}

/** px from what's visible: 0 = on screen (within its row's scrolled view, too). */
function coverDistance(img: HTMLImageElement, view: CoverView): number {
    const r = img.getBoundingClientRect();
    const rowEl = img.closest<HTMLElement>(".row-books");
    let row: DOMRect | undefined;
    if (rowEl) {
        row = view.rows.get(rowEl);
        if (!row) view.rows.set(rowEl, (row = rowEl.getBoundingClientRect()));
    }
    const left = Math.max(0, row?.left ?? 0);
    const right = Math.min(view.width, row?.right ?? view.width);
    const dy = r.top > view.height ? r.top - view.height : r.bottom < view.header ? view.header - r.bottom : 0;
    const dx = r.left > right ? r.left - right : r.right < left ? left - r.right : 0;
    return dy + dx;
}

/*
 * The covers waiting, nearest first, as last measured. Each cover that
 * settles starts the next from this list, so measuring every waiting cover
 * again (a layout read each) happens only when something moved: a scroll, a
 * resize, or a change to the page's rows (layoutWatch).
 */
let coverQueue: { img: HTMLImageElement; dist: number }[] | null = null;
/** A change that may have moved covers: not a cover settling ("loaded" on it, "no-cover" on its link, utils.ts). */
const moves = (records: MutationRecord[]): boolean =>
    records.some(
        (r) =>
            r.attributeName !== "class" ||
            !(r.target instanceof Element) ||
            !(r.target.matches("img.book-cover") || r.target.querySelector(":scope > img.book-cover")),
    );
const layoutWatch = new MutationObserver((records) => {
    if (moves(records)) coverQueue = null;
});
layoutWatch.observe(root, { childList: true, subtree: true, attributes: true, attributeFilter: ["hidden", "class", "style"] });

/** On-screen covers first, a few at a time; then the nearest. */
function pumpCovers(): void {
    for (const img of coversInflight) if (!img.isConnected) coversInflight.delete(img);
    if (coversPaused) return;
    // Changes not yet delivered to the observer (this same task) count too.
    if (moves(layoutWatch.takeRecords())) coverQueue = null;
    if (!coverQueue) {
        const view: CoverView = {
            header: document.querySelector<HTMLElement>(".top-bar")?.getBoundingClientRect().bottom ?? 0, // under any system alerts
            width: window.innerWidth,
            height: window.innerHeight,
            rows: new Map(),
        };
        coverQueue = [...root.querySelectorAll<HTMLImageElement>(".book-cover[data-src]")]
            .map((img) => ({ img, dist: coverDistance(img, view) }))
            .sort((a, b) => a.dist - b.dist);
    }
    const queue = (coverQueue = coverQueue.filter((c) => c.img.isConnected && c.img.dataset["src"] !== undefined));
    const onScreenWaiting = queue.some((c) => c.dist === 0);
    const cap = maxCovers();
    for (const { img, dist } of queue) {
        if (coversInflight.size >= cap) break;
        if (dist > 0 && onScreenWaiting) break; // the screen first
        const src = img.dataset["src"] ?? "";
        delete img.dataset["src"];
        coversInflight.add(img);
        img.src = src;
    }
}

function onCoverSettled(e: Event): void {
    const img = e.target;
    if (!(img instanceof HTMLImageElement) || !img.classList.contains("book-cover")) return;
    if (e.type === "load") loadedCovers.add(img.getAttribute("src") ?? "");
    if (coversInflight.delete(img)) pumpCovers();
    drainPreloads();
}

/*
 * Preloading: covers fetched before their cards exist (the next Shuffle
 * strips), with the same URLs, so the cards find them in the browser's
 * cache. They only use the download slots the page's own covers leave
 * free, at low priority.
 */
const preloadQueue: string[] = [];
const preloadSeen = new Set<string>();
let preloading = 0;

function preloadCover(url: string): void {
    if (preloadSeen.has(url) || loadedCovers.has(url)) return;
    preloadSeen.add(url);
    preloadQueue.push(url);
    drainPreloads();
}

function drainPreloads(): void {
    while (preloadQueue.length && !coversPaused && preloading + coversInflight.size < maxCovers()) {
        const url = preloadQueue.shift()!;
        preloading++;
        const img = new Image();
        img.setAttribute("fetchpriority", "low");
        const done = (ok: boolean): void => {
            preloading--;
            if (ok) loadedCovers.add(url);
            drainPreloads();
        };
        img.onload = () => done(true);
        img.onerror = () => done(false); // no cover: the card shows its title, as it would anyway
        img.src = url;
    }
}
document.addEventListener("load", onCoverSettled, true);
document.addEventListener("error", onCoverSettled, true);

/** Rows filled one after another in the same task: their covers measured once, after the last. */
let fillPumpQueued = false;
function pumpAfterFill(): void {
    if (fillPumpQueued) return;
    fillPumpQueued = true;
    queueMicrotask(() => {
        fillPumpQueued = false;
        pumpCovers();
    });
}

let pumpQueued = false;
function pumpSoon(): void {
    coverQueue = null; // something scrolled or resized: measure again
    if (pumpQueued) return;
    pumpQueued = true;
    requestAnimationFrame(() => {
        pumpQueued = false;
        pumpCovers();
    });
}
// The window and each row scroll.
document.addEventListener("scroll", pumpSoon, { capture: true, passive: true });
window.addEventListener("resize", pumpSoon);

// The book popup is loading: covers wait until it's done.
document.addEventListener("cf:modal-busy", (e) => {
    coversPaused = (e as CustomEvent<boolean>).detail;
    if (!coversPaused) pumpCovers();
});

/* ------------------------------------------------------------------ */
/* What's the user's: /api/me/home, or this device's reading           */
/* ------------------------------------------------------------------ */

const HOME_KEY = "cf-home"; // the last /api/me/home answer, painted at once next time

interface HomeAnswer {
    marks: StoredMarks;
    reading: Book[];
    reading_count: number;
    wanted: Book[];
    wanted_count: number;
    on_deck?: Book[];
    /** Where each book being read or paused is up to (Go: homeProgress). */
    progress?: Record<string, HomeProgress>;
    /** A reader link for each book of Up next. */
    start?: Record<string, string>;
    /** The series of each book of Up next that's in one. */
    series?: Record<string, string>;
    paused?: Book[];
    paused_count?: number;
    because?: BecauseRow[];
    shelves?: HomeShelf[];
    more_shelves?: HomeShelf[];
    recommended?: RecBook[];
    tags?: string[];
    /** New from what you follow (favorite authors and series), why each, and whether the user follows any. */
    followed?: Book[];
    followed_why?: Record<string, "author" | "series" | "tag">;
    following?: boolean;
    layout?: Layout;
    hidden_tags?: string[];
}

/** A "Because you read" row (Go: becauseRow). */
interface BecauseRow {
    seed: string;
    seed_uuid: string;
    books: RecBook[];
}

/** A recommendation (Go: recBook). */
interface RecBook {
    book: Book;
    kind: "series" | "tags" | "discover"; // "discover": a wildcard, for something different
    because?: string;
}

/** A shelf row (Go: homeShelf). */
interface HomeShelf {
    kind?: "shelf" | "tag" | "series"; // a tag or series the user pinned: no id
    id?: number;
    name: string;
    href: string;
    global?: boolean;
    featured?: boolean;
    owner?: string; // another user's shared shelf: who shared it
    count: number;
    books: Book[];
    start?: number; // a tag's: where its strip starts, and the next one
    next?: number;
    show_finished?: boolean; // a series': whether it shows the finished books
    finished?: number; // and how many the user finished
}

function repaintMarks(only?: string): void {
    for (const card of root.querySelectorAll<HTMLElement>(".book")) {
        if (!only || cardBook(card) === only) markCard(card, marks);
    }
}

/** Marks changed in place: keep them in the cached answer too. */
function keepMarks(): void {
    const stored = saveMarks(marks);
    const h = cachedHome();
    if (!stored || !h || h.marks.user !== stored.user) return;
    h.marks = stored;
    store.set(HOME_KEY, JSON.stringify(h));
}

/** The cached answer, if it's whoever the top bar says is signed in. */
function cachedHome(): HomeAnswer | null {
    try {
        const h = JSON.parse(store.get(HOME_KEY) ?? "null") as HomeAnswer | null;
        const me = JSON.parse(store.get("cf-me") ?? "null") as { username?: string | null } | null;
        if (h && me?.username && h.marks?.user === me.username) return h;
    } catch {
        /* unreadable */
    }
    return null;
}

/** Up next's books: On deck, then Saved (without any already On deck), none not in the library yet. */
function upNext(h: HomeAnswer): QueueBook[] {
    const here = (b: Book) => !b.placeholder && !b.series_card; // an answer cached before the server left them out
    const deck = (h.on_deck ?? []).filter(here);
    const on = new Set(deck.map((b) => b.uuid));
    const item = (book: Book, deck: boolean): QueueBook => ({ book, deck, start: h.start?.[book.uuid], series: h.series?.[book.uuid] });
    return [...deck.map((b) => item(b, true)), ...h.wanted.filter((b) => here(b) && !on.has(b.uuid)).map((b) => item(b, false))];
}

function showHome(h: HomeAnswer): void {
    const progress = h.progress ?? {};
    const { active, idle } = splitIdle(h.reading, progress);
    showDesk(
        {
            reading: active,
            readingCount: h.reading_count - idle.length,
            progress,
            resume: (uuid) => marks.resume.get(uuid),
            queue: upNext(h),
            guest: false,
        },
        (row, books) => fillRow(row, books),
    );
    // Finish what you started: the idle ones, then the paused, most recent first.
    const unfinished = [...idle, ...(h.paused ?? [])];
    fillRow("row-unfinished", unfinished);
    showBecause(h.because ?? []);
    for (const id of ACCOUNT_ROWS) byId(id).classList.remove("row-na");
    if (!editing) {
        layout = cleanLayout(h.layout);
        hiddenTags = cleanTags(h.hidden_tags);
    }
    showShelves(h.shelves ?? [], true);
    showMoreShelves(h.more_shelves ?? []);
    showRecommended(h.recommended ?? []);
    // Following nothing, the row says how to; following only what's all
    // read, it's hidden.
    fillRow("row-followed", h.followed ?? [], { hint: !h.following, all: !!h.following });
    const followed = byId("row-followed").querySelectorAll<HTMLElement>(".row-books > .book");
    (h.followed ?? []).forEach((b, i) => {
        if (b.why) return; // already rendered by bookCard
        const why = h.followed_why?.[b.uuid];
        if (followed[i] && why) addWhy(followed[i], { series: "Favorite series", author: "Favorite author", tag: "Favorite tag" }[why]);
    });
    affinityTags = (h.tags ?? []).map((t) => t.toLowerCase());
    showHiddenTags();
    recheckTagRows();
}

/** A signed-out visitor's marks: what was read on this device. */
function guestMarks(): Marks {
    const reading = new Map<string, number | null>();
    const resume = new Map<string, string>();
    const finished = new Set<string>();
    for (const [uuid, e] of Object.entries(localReading())) {
        if (e.percent >= LOCAL_FINISHED) finished.add(uuid);
        else {
            reading.set(uuid, e.percent);
            resume.set(uuid, readerUrl(uuid, e.format));
        }
    }
    return { user: null, signedIn: false, reading, resume, wanted: new Set(), paused: new Set(), finished, dropped: new Set(), favorites: new Set() };
}

/** Continue reading, for a signed-out visitor: this device's books, newest first. */
async function showGuest(): Promise<void> {
    const index = localReading();
    const uuids = Object.entries(index)
        .filter(([, e]) => e.percent < LOCAL_FINISHED)
        .sort(([, a], [, b]) => b.updatedAt - a.updatedAt)
        .slice(0, STRIP * 2)
        .map(([u]) => u);
    let books: Book[] = [];
    if (uuids.length) {
        try {
            const res = await fetch(`/api/books?uuids=${uuids.map(encodeURIComponent).join(",")}`, { credentials: "same-origin" });
            if (res.ok) {
                books = ((await res.json()) as Book[] | null) ?? [];
                // Gone from the library: drop them here too.
                const have = new Set(books.map((b) => b.uuid));
                forgetLocalReading(uuids.filter((u) => !have.has(u)));
            }
        } catch {
            /* offline: nothing to show */
        }
    }
    // Started from a stale "signed out" (the top bar's cache), and the server
    // has since said otherwise: its rows stand.
    if (serverSignedIn) return;
    // Rows only an account has: not shown, nor offered when editing.
    for (const id of ACCOUNT_ROWS) {
        byId(id).hidden = true;
        byId(id).classList.add("row-na");
    }
    if (!editing) ({ layout, hiddenTags } = guestLayout());
    const progress: Record<string, HomeProgress> = {};
    for (const b of books) {
        const e = index[b.uuid];
        if (e) progress[b.uuid] = { percent: e.percent, at: e.updatedAt, format: e.format };
    }
    showDesk(
        { reading: books, readingCount: books.length, progress, resume: (uuid) => marks.resume.get(uuid), queue: [], guest: true },
        (row, list) => fillRow(row, list),
    );
    const shelves = await featured();
    if (!serverSignedIn) showShelves(shelves, false);
    showHiddenTags();
    recheckTagRows();
}

let homeFetchedAt = 0;
/** A status here just changed: the next answer asks for the download list at once (book-sync.ts). */
let listChanged = false;
/** What the server last said: signed in (true), out (false), or not yet asked. */
let serverSignedIn: boolean | null = null;

/** Fetch what's the user's (or note they're signed out) and show it. */
async function refreshHome(): Promise<void> {
    homeFetchedAt = Date.now();
    let res: Response;
    try {
        res = await fetch("/api/me/home", { credentials: "same-origin" });
    } catch {
        return; // offline: keep what's shown
    }
    if (res.status === 401) {
        serverSignedIn = false;
        store.set(HOME_KEY, "null");
        marksFromAnswer(null);
        marks = guestMarks();
        byId("greeting-stats").hidden = true;
        await showGuest();
    } else if (res.ok) {
        serverSignedIn = true;
        const h = (await res.json()) as HomeAnswer;
        store.set(HOME_KEY, JSON.stringify(h));
        marks = marksFromAnswer(h.marks);
        showHome(h);
        void showStatsCard();
        // Books for offline reading, with these fresh statuses (book-sync.ts);
        // after a change here, with the download list asked for again now.
        if (listChanged) void syncBooks({ marks, force: true }).catch(() => {});
        else startBookSync(marks);
        listChanged = false;
    } else {
        return;
    }
    repaintMarks();
    showAccountLine();
}

/**
 * The reading stats line's frame, before the server answers: a skeleton
 * the size of the last line, for whoever the top bar says is signed in
 * (none if they had stats off), so the line doesn't push the heading about.
 */
function showStatsSkeleton(): void {
    const user = topBarMe()?.username;
    const line = user ? statsSkeleton(user) : null;
    const slot = byId("greeting-stats");
    slot.replaceChildren(...(line ? [line] : []));
    slot.hidden = !line;
}

/** The reading stats line in the heading (stats-data.ts): signed in, keeping stats. */
async function showStatsCard(): Promise<void> {
    const slot = byId("greeting-stats");
    try {
        const stats = await fetchStats();
        if (marks.user) keepStats(marks.user, stats);
        const line = statsLine(stats);
        slot.replaceChildren(...(line ? [line] : []));
        slot.hidden = !line;
    } catch {
        /* offline, or signed out meanwhile: as it was (a skeleton goes) */
        if (slot.querySelector(".head-stats-skeleton")) slot.hidden = true;
    }
}

/** Paints from what's known at once; resolves once the server has answered. */
function setupHome(): Promise<void> {
    const cached = cachedHome();
    if (signedIn() === true) showStatsSkeleton();
    if (cached) showHome(cached);
    else if (signedIn() === false) {
        marks = guestMarks();
        void showGuest();
    }
    const fresh = refreshHome();
    window.addEventListener("pageshow", (e) => {
        if (e.persisted) void refreshHome();
    });
    document.addEventListener("visibilitychange", () => {
        // Back from the reader in another tab: progress may have moved.
        if (document.visibilityState === "visible" && Date.now() - homeFetchedAt > 15_000) void refreshHome();
    });
    // Saved in the book popup (user.ts), or sent once the server could be
    // reached (pending-marks.ts). The marks change at once; a status change
    // also moves books between the rows, which only the server can fill (it
    // has the change when this comes from pending-marks.ts; with no server,
    // the rows wait for it).
    document.addEventListener("cf:status", (e) => {
        const change = (e as CustomEvent<BookChange>).detail;
        const applied = applyChange(marks, change);
        if (applied) {
            keepMarks();
            repaintMarks(change.uuid);
        }
        if (change.status !== undefined || !applied) {
            if (change.status !== undefined) listChanged = true;
            void refreshHome();
        }
    });
    // The popup's controls, just loaded: what the server says now.
    document.addEventListener("cf:book-state", (e) => {
        if (!agrees(marks, (e as CustomEvent<BookState>).detail)) void refreshHome();
    });
    // The buttons over a card's cover; "continue reading" is a plain link.
    document.addEventListener("click", (e) => {
        const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>(".cover-actions button") : null;
        const uuid = btn?.closest<HTMLElement>(".book")?.dataset["uuid"];
        if (!btn || !uuid) return;
        e.preventDefault();
        const action = btn.dataset["action"] ?? "";
        // Saved has a row of its own: once the server has the change, its
        // "cf:status" (pending-marks.ts) refreshes the rows, as above.
        void coverAction(action, uuid, marks, () => repaintMarks(uuid)).then(() => keepMarks());
    });
    return fresh;
}

/* ------------------------------------------------------------------ */
/* Shelves                                                             */
/* ------------------------------------------------------------------ */

let featuredFile: Promise<HomeShelf[]> | null = null;

/** The featured shelves, for a signed-out visitor ([] when there are none). */
function featured(): Promise<HomeShelf[]> {
    if (!featuredVersion) return Promise.resolve([]);
    featuredFile ??= fetch(`/pages/discover/featured.json?v=${encodeURIComponent(featuredVersion)}`, { credentials: "same-origin" })
        .then((r) => (r.ok ? (r.json() as Promise<HomeShelf[] | null>) : null))
        .then((s) => s ?? [])
        .catch(() => []);
    return featuredFile;
}

/**
 * A pinned tag's row as this page has it: its walker and the books it
 * shows. The server starts a tag's row at a random place on each answer,
 * so the page differs on every load; the answers that come after (a mark
 * changed, back to the tab) keep the books the row already has instead of
 * swapping them under the user, and where Shuffle got to.
 */
const pinnedTagWalkers = new Map<string, TagWalker>();

/** The pinned rows' ids ("s:7", "t:Space Opera"), in the server's order. */
let pinOrder: string[] = [];

/**
 * The shelf rows, among the others where the layout puts them. own: the
 * signed-in user's, with ✕ (and a pinned tag's pin) to take them off.
 * Empty shelves are left out.
 */
function showShelves(shelves: HomeShelf[], own: boolean): void {
    if (editing) return; // being arranged: the list stays as the user has it
    const list = byId("home-rows");
    for (const old of list.querySelectorAll(":scope > .pin-row")) old.remove();
    pinnedTags = new Set(shelves.filter((s) => s.kind === "tag").map((s) => s.name.toLowerCase()));
    pinOrder = [];
    const slot = byId("row-recommended"); // for now: applyLayout puts them in place
    shelves.forEach((s, i) => {
        const tag = s.kind === "tag";
        const series = s.kind === "series";
        let walker: TagWalker | undefined;
        if (tag) {
            const key = s.name.toLowerCase();
            walker = pinnedTagWalkers.get(key);
            if (!walker) {
                walker = {
                    row: { n: 0, name: s.name, href: s.href, count: s.count },
                    size: PIN_STRIP,
                    cur: { starts: [s.start ?? 0], next: s.next ?? null },
                    books: s.books,
                    busy: false,
                };
                pinnedTagWalkers.set(key, walker);
            }
            walker.row.count = s.count;
            s = { ...s, books: walker.books };
        }
        // A series stays when the user has finished it all: its Show finished.
        if (!s.books.length && !(series && own)) return;
        const section = document.createElement("section");
        section.className = "row home-row pin-row";
        // "s:7" a shelf, "t:Space Opera" a tag, "r:Dune" a series (the order
        // sent back says which).
        const id = tag ? `t:${s.name}` : series ? `r:${s.name}` : `s:${s.id}`;
        section.dataset["id"] = id;
        section.dataset["name"] = s.name;
        section.setAttribute("aria-labelledby", `pin-${i}-title`);
        pinOrder.push(id);
        const name = s.name;
        const rowLink =
            !tag && !series
                ? withAttrs(el("a", { className: "row-icon", href: "/shelves", title: "Shelves" }, SHELVES_ICON()), { "aria-label": "All shelves" })
                : own
                  ? rowButton("row-icon", { "data-act": "unpin", "aria-pressed": "true", title: "Pinned: unpin", "aria-label": `Unpin ${name} from home` }, PINNED_ICON())
                  : series
                    ? withAttrs(el("a", { className: "row-icon", href: "/series", title: "Series" }, SERIES_ICON()), { "aria-label": "All series" })
                    : withAttrs(el("a", { className: "row-icon", href: "/tags", title: "Tags" }, TAG_ICON()), { "aria-label": "All tags" });
        const title = el("h2", { id: `pin-${i}-title` }, rowLink, el("a", { className: "row-title-link", href: safeUrl(s.href) }, name));
        if (tag || series) title.append(el("span", { className: "row-sub" }, tag ? " tag" : " series"));
        const tools = el("div", { className: "row-tools" });
        if (tag) tools.append(...tagStepButtons(name, s.count <= PIN_STRIP));
        if (series && own && (s.finished ?? 0) > 0) tools.append(finishedToggle(name, !!s.show_finished, s.finished ?? 0));
        tools.append(seeAll(s.href));
        if (own) tools.append(rowButton("row-btn row-x", { "data-act": "unpin", title: "Remove from home", "aria-label": `Remove ${name} from home` }, X_ICON()));
        section.append(el("header", { className: "row-head" }, title, tools));
        if (series) section.append(el("p", { className: "row-hint", hidden: true }, "You’ve finished every book in this series."));
        section.append(el("div", { className: "row-books" }));
        slot.before(section);
        fillRow(section, s.books, { all: true, hint: series });
        if (walker) {
            tagWalkers.set(section, walker);
            updateTagButtons(section, walker);
        }
    });
    applyLayout();
    updateTagRows(own);
}

/**
 * More shelves: global and shared shelves not on the page, as cards (a few
 * covers, the name, the count, who shared it) to find them by. Built with
 * the DOM: names are whatever a shelf's owner typed.
 */
function showMoreShelves(shelves: HomeShelf[]): void {
    const section = byId("row-more-shelves");
    const list = section.querySelector<HTMLElement>(".row-shelves");
    if (!list) return;
    list.replaceChildren(
        ...shelves
            .filter((s) => s.id !== undefined && s.books.length > 0)
            .map((s) => {
                const covers = s.books.slice(0, 4).map((b) => el("img", { src: coverUrl(b), alt: "", loading: "lazy", decoding: "async" }));
                const mosaic = el("span", { className: `shelf-mosaic shelf-mosaic-${covers.length}` }, ...covers);
                mosaic.setAttribute("aria-hidden", "true");
                const meta = `${s.count} ${s.count === 1 ? "book" : "books"}${s.owner ? ` · by ${s.owner}` : s.global ? " · global" : ""}`;
                return el(
                    "a",
                    { className: "home-shelf-card", href: `/shelf/${encodeURIComponent(String(s.id))}` },
                    mosaic,
                    el("span", { className: "shelf-name" }, s.name),
                    el("span", { className: "shelf-count" }, meta),
                );
            }),
    );
    section.hidden = list.childElementCount === 0;
}

/* ------------------------------------------------------------------ */
/* Layout: the rows' order, sections turned off, sizes/views, tags     */
/* ------------------------------------------------------------------ */

/** Rows only a signed-in user has. */
const ACCOUNT_ROWS = ["row-unfinished", "because-rows", "row-recommended", "row-followed", "row-more-shelves"];

let layout: Layout = { order: [], hidden: [] };
/** Tags the user wants no "More in" rows for. */
let hiddenTags: string[] = [];
/** Chained layout saves so exiting edit mode waits for the latest PUT before refreshing. */
let layoutSaveChain: Promise<void> = Promise.resolve();
/** Snapshot before Reset so the user can Undo in one click. */
let resetSnapshot: Layout | null = null;

const strings = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : []);

function cleanTags(v: unknown): string[] {
    return strings(v);
}

/** A signed-out visitor's, from this browser. */
function guestLayout(): { layout: Layout; hiddenTags: string[] } {
    try {
        const v = JSON.parse(store.get(LAYOUT_KEY) ?? "null") as (Layout & { hiddenTags?: unknown }) | null;
        return { layout: cleanLayout(v), hiddenTags: cleanTags(v?.hiddenTags) };
    } catch {
        return { layout: cleanLayout(null), hiddenTags: [] };
    }
}

/** Whether the page is a signed-in user's (theirs to keep on the server). */
function isOwn(): boolean {
    return serverSignedIn ?? signedIn() === true;
}

function setEditStatus(text: string, error = false): void {
    const status = maybeId("home-edit-status");
    if (!status) return;
    status.textContent = text;
    status.classList.toggle("is-error", error);
}

/** Keep the layout and hidden tags: on the server, or in this browser. */
function saveLayout(what: "layout" | "tags" = "layout"): void {
    layout = cleanLayout(layout);
    if (!isOwn()) {
        store.set(LAYOUT_KEY, JSON.stringify({ ...layout, hiddenTags }));
        if (what === "layout" && editing) setEditStatus("Saved");
        return;
    }
    const h = cachedHome();
    if (h) {
        h.layout = layout;
        h.hidden_tags = hiddenTags;
        store.set(HOME_KEY, JSON.stringify(h));
    }
    if (what === "layout") {
        const payload = cleanLayout(layout);
        layoutSaveChain = layoutSaveChain
            .then(() => api("PUT", "/api/me/home-layout", payload))
            .then(() => {
                if (editing) setEditStatus("Saved");
            })
            .catch(() => {
                setEditStatus("Could not save layout. Check your connection and try again.", true);
            });
    }
}

/** Apply cover size and strip/grid layout classes to one section. */
function applySectionStyle(row: HTMLElement): void {
    const id = row.dataset["id"] ?? "";
    const { size, layout: view } = effectiveSectionStyle(layout, id);
    row.classList.toggle("row-size-compact", size === "compact");
    row.classList.toggle("row-size-normal", size === "normal");
    row.classList.toggle("row-size-large", size === "large");
    row.classList.toggle("row-layout-grid", view === "grid");
}

/**
 * Place Up next either beside Continue reading in #desk (default) or among
 * #home-rows so the user can reorder it freely and pick its cover size/layout.
 */
function syncUpNextPlacement(): void {
    const up = byId("up-next");
    const desk = byId("desk");
    const list = byId("home-rows");
    const undocked = isOwn() && isUpNextUndocked(layout);
    if (undocked) {
        up.classList.add("home-row", "up-next-row");
        if (up.parentElement !== list) list.prepend(up);
        applySectionStyle(up);
    } else {
        up.classList.remove("home-row", "up-next-row", "row-size-compact", "row-size-normal", "row-size-large", "row-layout-grid");
        if (up.parentElement !== desk) byId("spread").after(up);
    }
}

/** Two rows to a line from here (home.css's min-width: 900px). */
const wide = matchMedia("(min-width: 900px)");

/**
 * The rows that sit beside the one before them (layout.sections' beside),
 * two to a line on a wide screen: each pair's rows get .row-pair (home.css
 * lays them out). A row whose neighbour isn't shown (turned off, or with
 * nothing to show) takes the whole line. Each row's Side by side button
 * says whether it's beside the one before.
 */
function pairRows(): void {
    const list = byId("home-rows");
    const rows = [...list.querySelectorAll<HTMLElement>(":scope > .home-row:not(.reorder-ghost)")];
    const paired = new Set<HTMLElement>();
    rows.forEach((row, i) => {
        const prev = rows[i - 1];
        const beside = isBeside(layout, row.dataset["id"] ?? "");
        const shown = (e: HTMLElement): boolean => getComputedStyle(e).display !== "none";
        if (beside && prev && !paired.has(prev) && !prev.classList.contains("row-na") && shown(prev) && shown(row)) {
            paired.add(prev).add(row);
        }
        row.querySelector('[data-act="row-beside"]')?.setAttribute("aria-pressed", String(beside));
    });
    for (const row of rows) row.classList.toggle("row-pair", paired.has(row));
}

/** The pairs again whenever a row is shown or hidden (rows fill in as they load). */
function watchPairs(): void {
    const list = byId("home-rows");
    let queued = false;
    new MutationObserver((records) => {
        if (queued || !records.some((r) => r.target instanceof HTMLElement && r.target.parentElement === list)) return;
        queued = true;
        requestAnimationFrame(() => {
            queued = false;
            pairRows();
        });
    }).observe(list, { subtree: true, attributes: true, attributeFilter: ["hidden", "class"] });
}

/** The rows in the layout's order, their cover sizes/layouts, and the sections turned off. */
function applyLayout(force = false): void {
    if (editing && !force) return;
    syncUpNextPlacement();
    const list = byId("home-rows");
    const rows = new Map([...list.querySelectorAll<HTMLElement>(":scope > .home-row")].map((el) => [el.dataset["id"] ?? "", el]));
    const fixed = DEFAULT_ORDER.filter((id) => rows.has(id));
    if (rows.has("k:wanted")) fixed.unshift("k:wanted");
    const order = mergeOrder(
        layout.order,
        fixed,
        pinOrder.filter((id) => rows.has(id)),
    );
    // Only what moves is moved: a row put back in the page loses where it
    // was scrolled to.
    let prev: HTMLElement | null = null;
    for (const id of order) {
        const el = rows.get(id)!;
        if (prev ? prev.nextElementSibling !== el : list.firstElementChild !== el) {
            if (prev) prev.after(el);
            else list.prepend(el);
        }
        prev = el;
    }
    for (const el of rows.values()) applySectionStyle(el);
    for (const el of [byId("greeting-stats"), byId("up-next"), ...rows.values()]) {
        const key = el.dataset["key"];
        el.classList.toggle("row-off", !!key && layout.hidden.includes(key));
    }
    pairRows();
    pumpSoon();
}

/** The hidden tags, under the "More in" rows while editing, each to bring back. */
function showHiddenTags(): void {
    const box = byId("hidden-tags");
    box.hidden = hiddenTags.length === 0;
    box.replaceChildren(el("span", {}, "Not shown:"));
    for (const t of hiddenTags) {
        // No <span> round the name: narrow screens hide a button's.
        box.append(" ", rowButton("row-btn", { "data-act": "unhide-tag", "data-name": t, "aria-label": `Show ${t} again` }, t, X_ICON()));
    }
}

function setTagHidden(name: string, hide: boolean): void {
    const lc = name.toLowerCase();
    hiddenTags = hiddenTags.filter((t) => t.toLowerCase() !== lc);
    if (hide) hiddenTags.push(name);
    if (isOwn()) {
        void api(hide ? "PUT" : "DELETE", `/api/me/hidden-tags/${encodeURIComponent(name)}`).catch(() => {});
    }
    saveLayout("tags");
    showHiddenTags();
}

let editing: Reorderable | null = null;
/** layout.sections when a drag began: the pairs to put back on Escape. */
let besideBefore: Record<string, SectionStyle> | undefined;

/**
 * A section's Show switch, while editing: in its own heading, or in head
 * (the reading stats line's, in the page's heading) with its own text.
 */
function addToggle(row: HTMLElement, head = row.querySelector<HTMLElement>(":scope > .row-head"), text = "Show", before?: Element): void {
    const key = row.dataset["key"];
    if (!key || !head || !TOGGLEABLE.includes(key) || row.classList.contains("row-na")) return;
    const label = document.createElement("label");
    label.className = "row-toggle";
    const box = el("input", { type: "checkbox" });
    box.setAttribute("role", "switch");
    label.append(box, el("span", {}, text));
    box.checked = !layout.hidden.includes(key);
    box.setAttribute("aria-label", `Show ${row.dataset["name"] ?? key}`);
    box.addEventListener("change", () => {
        layout.hidden = layout.hidden.filter((k) => k !== key);
        if (!box.checked) layout.hidden.push(key);
        row.classList.toggle("row-off", !box.checked);
        saveLayout();
    });
    if (before) before.before(label);
    else head.append(label);
}

/** Compact floating drag preview for a Discover section so tall rows drag lightly. */
function buildSectionGhost(row: HTMLElement): HTMLElement {
    const id = row.dataset["id"] ?? "";
    const name = row.dataset["name"] ?? "Section";
    const { size, layout: view } = effectiveSectionStyle(layout, id);
    const sizeLabel = { compact: "Small", normal: "Medium", large: "Large" }[size];
    const viewLabel = view === "grid" ? "Grid" : "Row";
    return el(
        "div",
        { className: "home-drag-ghost" },
        el("span", { className: "home-drag-ghost-title" }, name),
        el("span", { className: "home-drag-ghost-meta" }, `${sizeLabel} · ${viewLabel}`),
    );
}

/** Update disabled state on every section's inline Move up / Move down buttons. */
function updateMoveButtons(): void {
    const list = byId("home-rows");
    const rows = [...list.querySelectorAll<HTMLElement>(":scope > .home-row:not(.row-na):not(.reorder-ghost)")];
    rows.forEach((row, i) => {
        const up = row.querySelector<HTMLButtonElement>('[data-act="row-up"]');
        const down = row.querySelector<HTMLButtonElement>('[data-act="row-down"]');
        if (up) up.disabled = i === 0;
        if (down) down.disabled = i === rows.length - 1;
        const beside = row.querySelector<HTMLButtonElement>('[data-act="row-beside"]');
        if (beside) beside.disabled = i === 0 && !isBeside(layout, row.dataset["id"] ?? "");
    });
}

/** Persist the current order from reorder.ts (already excluding .reorder-ghost). */
function commitRowOrder(ids: string[]): void {
    layout.order = normalizeOrder(ids);
    updateMoveButtons();
    saveLayout();
    if (!isOwn()) return;
    // The pins' own order too, as before (featured shelves keep their place).
    pinOrder = layout.order.filter((id) => /^[str]:/.test(id));
    void api("PUT", "/api/me/pins", {
        rows: pinOrder.map((id) =>
            id.startsWith("t:") ? { tag: id.slice(2) } : id.startsWith("r:") ? { series: id.slice(2) } : { shelf: Number(id.slice(2)) },
        ),
    }).catch(() => {});
}

/** Build the inline edit controls (size, layout, move up/down, dock) for a section row. */
function addSectionEditControls(row: HTMLElement): void {
    const head = row.querySelector<HTMLElement>(":scope > .row-head");
    const id = row.dataset["id"] ?? "";
    const name = row.dataset["name"] ?? id;
    if (!head || !id || row.classList.contains("row-na")) return;

    const controls = el("div", { className: "row-edit-controls" });
    const style = effectiveSectionStyle(layout, id);

    // Cover size segmented control: Small / Medium / Large
    const sizeGroup = el("div", { className: "edit-seg" });
    sizeGroup.setAttribute("role", "group");
    sizeGroup.setAttribute("aria-label", `${name} cover size`);
    const sizes: [SectionSize, string, string][] = [
        ["compact", "S", "Small covers"],
        ["normal", "M", "Medium covers"],
        ["large", "L", "Large covers"],
    ];
    for (const [val, short, tip] of sizes) {
        const b = rowButton(
            "edit-seg-btn",
            { "aria-pressed": String(style.size === val), title: tip, "aria-label": `${name}: ${tip}` },
            short,
        );
        b.addEventListener("click", () => {
            layout = updateSectionStyle(layout, id, { size: val });
            applySectionStyle(row);
            for (const sib of sizeGroup.querySelectorAll("button")) sib.setAttribute("aria-pressed", String(sib === b));
            saveLayout();
            pumpSoon();
        });
        sizeGroup.append(b);
    }

    // Layout segmented control: Row (horizontal strip) / Grid (multi-row)
    const viewGroup = el("div", { className: "edit-seg" });
    viewGroup.setAttribute("role", "group");
    viewGroup.setAttribute("aria-label", `${name} layout`);
    const views: [SectionView, () => SVGSVGElement, string, string][] = [
        ["strip", STRIP_ICON, "Row", "Horizontal scrolling row"],
        ["grid", GRID_ICON, "Grid", "Multi-row cover grid"],
    ];
    for (const [val, makeIcon, label, tip] of views) {
        const b = rowButton(
            "edit-seg-btn",
            { "aria-pressed": String(style.layout === val), title: tip, "aria-label": `${name}: ${tip}` },
            makeIcon(),
            el("span", {}, label),
        );
        b.addEventListener("click", () => {
            layout = updateSectionStyle(layout, id, { layout: val });
            applySectionStyle(row);
            for (const sib of viewGroup.querySelectorAll("button")) sib.setAttribute("aria-pressed", String(sib === b));
            saveLayout();
            pumpSoon();
        });
        viewGroup.append(b);
    }

    // Move up / Move down buttons (visible, touch-friendly path alongside drag & drop)
    const moveGroup = el("div", { className: "edit-seg edit-move-group" });
    const up = rowButton("edit-seg-btn", { "data-act": "row-up", title: "Move section up", "aria-label": `Move ${name} up` }, UP_ICON());
    const down = rowButton("edit-seg-btn", { "data-act": "row-down", title: "Move section down", "aria-label": `Move ${name} down` }, DOWN_ICON());
    up.addEventListener("click", () => editing?.move?.(row, -1));
    down.addEventListener("click", () => editing?.move?.(row, 1));
    moveGroup.append(up, down);

    // Side by side with the section above, on a wide screen (also by
    // dragging it to the left or right of a section).
    const beside = rowButton(
        "row-btn edit-beside-btn",
        {
            "data-act": "row-beside",
            "aria-pressed": String(isBeside(layout, id)),
            title: "Side by side with the section above (on a wide screen)",
            "aria-label": `${name}: side by side with the section above`,
        },
        BESIDE_ICON(),
        el("span", {}, "Side by side"),
    );
    beside.addEventListener("click", () => {
        layout = updateSectionStyle(layout, id, { beside: !isBeside(layout, id) });
        pairRows();
        saveLayout();
        pumpSoon();
    });

    controls.append(sizeGroup, viewGroup, moveGroup, beside);

    // Up next can dock back beside Continue reading in one click.
    if (id === "k:wanted") {
        const dock = rowButton(
            "row-btn edit-dock-btn",
            { title: "Pin Up next beside Continue reading", "aria-label": "Pin Up next beside Continue reading" },
            "Pin to desk",
        );
        dock.addEventListener("click", () => {
            layout = updateSectionStyle(layout, "k:wanted", { layout: "" });
            layout.order = layout.order.filter((x) => x.toLowerCase() !== "k:wanted");
            saveLayout();
            refreshEditControls();
        });
        controls.append(dock);
    }

    head.append(controls);
    addToggle(row, head);
}

/** Add dock-out button + Show switch to Up next when it's sitting in the desk. */
function addDockedUpNextControls(): void {
    const up = byId("up-next");
    const head = up.querySelector<HTMLElement>(":scope > .row-head");
    if (!head || up.classList.contains("up-next-row")) return;
    const controls = el("div", { className: "row-edit-controls" });
    const undock = rowButton(
        "row-btn edit-dock-btn",
        { title: "Move Up next into the page rows so you can reorder and resize it", "aria-label": "Move Up next into page rows" },
        "Move to rows",
    );
    undock.addEventListener("click", () => {
        layout = updateSectionStyle(layout, "k:wanted", { layout: "strip" });
        const list = byId("home-rows");
        const currentIds = [...list.querySelectorAll<HTMLElement>(":scope > .home-row:not(.row-na):not(.reorder-ghost)")].map(
            (e) => e.dataset["id"] ?? "",
        );
        layout.order = normalizeOrder(["k:wanted", ...currentIds]);
        saveLayout();
        refreshEditControls();
    });
    controls.append(undock);
    head.append(controls);
    addToggle(up, head);
}

/** Rebuild all per-section edit controls after docking/undocking or resetting. */
function refreshEditControls(): void {
    if (!editing) return;
    for (const c of document.querySelectorAll(".row-edit-controls, .row-toggle")) c.remove();
    applyLayout(true);
    const list = byId("home-rows");
    for (const na of list.querySelectorAll(":scope > .row-na")) list.append(na);
    editing.sync?.();
    for (const row of list.querySelectorAll<HTMLElement>(":scope > .home-row:not(.row-na)")) addSectionEditControls(row);
    if (isOwn()) {
        addToggle(byId("greeting-stats"), document.querySelector<HTMLElement>(".page-head-row"), "Reading stats", byId("home-edit"));
        addDockedUpNextControls();
    }
    updateMoveButtons();
}

/**
 * Edit (the heading's button): live-preview layout editor with smooth drag
 * handles, inline move buttons, per-section cover size & row/grid layout,
 * visibility switches, Up next docking, Compact view toggle, and Reset/Undo.
 */
function setEditing(on: boolean): void {
    if (on === !!editing) return;
    const btn = byId("home-edit");
    const list = byId("home-rows");
    if (on) {
        resetSnapshot = null;
        const undoBtn = maybeId("home-edit-undo");
        if (undoBtn) undoBtn.hidden = true;
        setEditStatus("");
        syncUpNextPlacement();
        // Rows a signed-out visitor can't have: last, out of the way.
        for (const na of list.querySelectorAll(":scope > .row-na")) list.append(na);
        editing = makeReorderable({
            list,
            items: ".home-row:not(.row-na)",
            handle: ".row-head",
            selectable: false,
            ghost: buildSectionGhost,
            label: (el) => el.dataset["name"] ?? "",
            slot: (el) => el.querySelector<HTMLElement>(":scope > .row-head")!,
            onChange: commitRowOrder,
            // While a section is dragged, every section folds to its
            // heading: each place is a short step away, and the dragged
            // one leaves a heading-sized gap rather than its whole height.
            onLift: () => {
                besideBefore = structuredClone(layout.sections);
                document.body.classList.add("home-drag-folded");
            },
            onDrop: (_row, keep) => {
                document.body.classList.remove("home-drag-folded");
                // Put back (Escape): the pairs as they were too. Kept: saved
                // if only the pairs changed (a new order saves in onChange).
                const was = besideBefore;
                besideBefore = undefined;
                if (!keep) {
                    layout = cleanLayout({ ...layout, sections: was });
                    pairRows();
                } else if (JSON.stringify(was ?? {}) !== JSON.stringify(layout.sections ?? {})) {
                    updateMoveButtons();
                    saveLayout();
                }
            },
            beside: {
                on: () => wide.matches,
                get: (row) => isBeside(layout, row.dataset["id"] ?? ""),
                set: (row, on) => {
                    layout = updateSectionStyle(layout, row.dataset["id"] ?? "", { beside: on });
                },
                update: pairRows,
            },
        });
        for (const row of list.querySelectorAll<HTMLElement>(":scope > .home-row:not(.row-na)")) addSectionEditControls(row);
        // The reading stats line and Up next: signed in only (a guest has neither).
        if (isOwn()) {
            addToggle(byId("greeting-stats"), document.querySelector<HTMLElement>(".page-head-row"), "Reading stats", btn);
            addDockedUpNextControls();
            arrangeQueue(true, saveQueueOrder);
        }
        updateMoveButtons();
    } else {
        editing?.stop();
        editing = null;
        resetSnapshot = null;
        arrangeQueue(false, saveQueueOrder);
        for (const c of document.querySelectorAll(".row-edit-controls, .row-toggle")) c.remove();
        document.body.classList.remove("home-editing-compact");
        document.body.classList.remove("home-drag-folded");
        const compactBtn = maybeId("home-edit-compact");
        if (compactBtn) compactBtn.setAttribute("aria-pressed", "false");
        applyLayout();
        // Wait for any in-flight PUT /api/me/home-layout before fetching /api/me/home
        // so a fast click on Done never races and reverts the new order.
        void layoutSaveChain.then(() => refreshHome());
    }
    document.body.classList.toggle("home-editing", on);
    if (on) document.dispatchEvent(new Event("cf:arranging")); // the books' selection ends (select-books.ts)
    showEditing(on);
    btn.setAttribute("aria-pressed", String(on));
    const label = on ? "Done editing" : "Edit home page";
    btn.setAttribute("aria-label", label);
    btn.title = label;
    pumpSoon();
}

/** The user's strongest tags (lower case): their rows come first. */
let affinityTags: string[] = [];

const HIDE_ICON = () => icon({}, ["path", { d: "M6 6l12 12M18 6L6 18", fill: "none", stroke: "currentColor", "stroke-width": 2.5, "stroke-linecap": "round" }]);

/** A pinned series' Show finished. */
function finishedToggle(name: string, on: boolean, n: number): HTMLButtonElement {
    return rowButton(
        "row-btn",
        {
            "data-act": "series-finished",
            "aria-pressed": String(on),
            title: `Show the ${n} you’ve finished or dropped`,
            "aria-label": `Show the books of ${name} you’ve finished or dropped`,
        },
        CHECK_ICON(),
        el("span", {}, "Show finished"),
    );
}

/**
 * Up next's saved books, as arranged (discover-desk.ts arrangeQueue): the
 * head of Saved, the rest keeping their order after them. Kept in the cached
 * answer at once; the server's answer puts it right if the change fails.
 */
function saveQueueOrder(order: string[]): void {
    const h = cachedHome();
    if (h) {
        const at = new Map(order.map((u, i) => [u, i]));
        const head = h.wanted.filter((b) => at.has(b.uuid)).sort((x, y) => at.get(x.uuid)! - at.get(y.uuid)!);
        h.wanted = [...head, ...h.wanted.filter((b) => !at.has(b.uuid))];
        store.set(HOME_KEY, JSON.stringify(h));
    }
    void api("PUT", "/api/me/lists/wanted/order", { order, head: true })
        .then(() => (listChanged = true))
        .catch(() => void refreshHome());
}

function setupOnDeck(): void {
    const section = byId("up-next");
    section.addEventListener("click", (e) => {
        const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>('[data-act="deck-hide"]') : null;
        const item = btn?.closest<HTMLElement>(".next-item");
        const uuid = item?.dataset["id"];
        if (!btn || !item || !uuid) return;
        e.preventDefault();
        // Off Up next at once; for good on the server.
        const h = cachedHome();
        if (h) {
            h.on_deck = (h.on_deck ?? []).filter((b) => b.uuid !== uuid);
            store.set(HOME_KEY, JSON.stringify(h));
            showHome(h);
        } else item.remove();
        // Then the download list again: a copy kept ahead of time goes, the next one comes.
        void api("DELETE", `/api/me/on-deck/${encodeURIComponent(uuid)}`)
            .then(() => syncBooks({ marks, force: true }))
            .catch(() => void refreshHome());
    });
}

/** Because you read X: a row for each of the user's books with enough suggestions. */
function showBecause(rows: BecauseRow[]): void {
    const wrap = byId("because-rows");
    const list = byId("because-list");
    list.replaceChildren(
        ...rows.map((r, i) => {
            const id = `because-${i}`;
            const seed = el("a", { href: `#book/${encodeURIComponent(r.seed_uuid)}`, className: "row-title-link" }, r.seed);
            const section = el(
                "section",
                { className: "row because-row" },
                el("header", { className: "row-head" }, el("h2", { id }, "Because you read ", seed)),
                el("div", { className: "row-books" }),
            );
            section.setAttribute("aria-labelledby", id);
            fillRow(section, r.books.map((b) => b.book));
            return section;
        }),
    );
    wrap.hidden = rows.length === 0;
    // With rows of its own, Recommended is what's left: More for you.
    byId("rec-title").textContent = rows.length ? "More for you" : "Recommended for you";
}

/** Recommended for you, each card saying why, with Not interested. */
function showRecommended(recs: RecBook[]): void {
    const section = byId("row-recommended");
    fillRow(section, recs.map((r) => r.book), { hint: true });
    byId("rec-next").hidden = recs.length === 0;
    recs.forEach((r, i) => {
        const card = section.querySelectorAll<HTMLElement>(".row-books > .book")[i];
        if (!card) return;
        const hide = document.createElement("button");
        hide.type = "button";
        hide.className = "cover-action rec-hide";
        hide.dataset["act"] = "rec-hide";
        hide.title = "Not interested";
        hide.setAttribute("aria-label", `Not interested in ${r.book.title || "this book"}`);
        hide.append(HIDE_ICON());
        card.append(hide);
        if (!r.because && r.kind !== "discover") return;
        addWhy(card, r.kind === "discover" ? "Something different" : r.kind === "series" ? `Next after ${r.because}` : `Like ${r.because}`);
    });
}

/** On a card's cover, always shown: why it's in its row. */
function addWhy(card: HTMLElement, text: string): void {
    const why = el("p", { className: "book-why" }, text);
    why.title = text;
    card.append(why);
}

/** The cached answer's Recommended row, changed in place. */
function keepRecommended(change: (recs: RecBook[]) => RecBook[]): void {
    const h = cachedHome();
    if (!h) return;
    h.recommended = change(h.recommended ?? []);
    store.set(HOME_KEY, JSON.stringify(h));
}

function setupRecommended(): void {
    const section = byId("row-recommended");
    const next = byId("rec-next", HTMLButtonElement);
    next.addEventListener("click", () => {
        if (next.disabled) return;
        next.disabled = true;
        void api<{ recommended: RecBook[] }>("POST", "/api/me/recommended/next")
            .then((a) => {
                showRecommended(a.recommended ?? []);
                keepRecommended(() => a.recommended ?? []);
                const list = section.querySelector<HTMLElement>(".row-books");
                if (list) list.scrollLeft = 0;
            })
            .catch(() => {})
            .finally(() => (next.disabled = false));
    });
    section.addEventListener("click", (e) => {
        const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>('[data-act="rec-hide"], [data-act="rec-undo"]') : null;
        const card = btn?.closest<HTMLElement>(".book");
        const uuid = card?.dataset["uuid"];
        if (!btn || !card || !uuid) return;
        e.preventDefault();
        const hide = btn.dataset["act"] === "rec-hide";
        // At once here: the card says it's hidden, with Undo; the row fills
        // the gap the next time it's loaded.
        const set = (on: boolean): void => {
            card.classList.toggle("rec-hidden", on);
            card.querySelector(".rec-gone")?.remove();
            if (!on) return;
            const gone = document.createElement("div");
            gone.className = "rec-gone";
            gone.append(el("p", {}, "Not interested"), rowButton("row-btn", { "data-act": "rec-undo" }, "Undo"));
            card.append(gone);
            gone.querySelector("button")!.focus();
        };
        set(hide);
        void api("PUT", `/api/me/books/${encodeURIComponent(uuid)}/not-interested`, { not_interested: hide })
            .then(() => {
                if (hide) keepRecommended((recs) => recs.filter((r) => r.book.uuid !== uuid));
            })
            .catch(() => set(!hide));
    });
}

/** Pinned tags (lower case): their "More in" rows step aside. */
let pinnedTags = new Set<string>();

function setupShelves(): void {
    byId("home-edit").addEventListener("click", () => setEditing(!editing));
    maybeId("home-edit-done")?.addEventListener("click", () => setEditing(false));
    maybeId("home-edit-compact")?.addEventListener("click", (e) => {
        const b = e.currentTarget as HTMLButtonElement;
        const on = !document.body.classList.contains("home-editing-compact");
        document.body.classList.toggle("home-editing-compact", on);
        b.setAttribute("aria-pressed", String(on));
        pumpSoon();
    });
    maybeId("home-edit-reset")?.addEventListener("click", () => {
        resetSnapshot = cleanLayout(layout);
        layout = { order: [], hidden: [] };
        saveLayout();
        refreshEditControls();
        const undo = maybeId("home-edit-undo");
        if (undo) undo.hidden = false;
        setEditStatus("Reset to default layout");
    });
    maybeId("home-edit-undo")?.addEventListener("click", () => {
        if (!resetSnapshot) return;
        layout = cleanLayout(resetSnapshot);
        resetSnapshot = null;
        saveLayout();
        refreshEditControls();
        const undo = maybeId("home-edit-undo");
        if (undo) undo.hidden = true;
        setEditStatus("Restored layout");
    });
    document.addEventListener("keydown", (e) => {
        if (e.key === "Escape" && editing && !document.querySelector(".modal-overlay.active")) setEditing(false);
    });
    const list = byId("home-rows");
    list.addEventListener("click", (e) => {
        const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>('[data-act="unpin"]') : null;
        const row = btn?.closest<HTMLElement>(".pin-row");
        if (!btn || !row) return;
        // Off the page: at once here; the server's answer follows.
        row.remove();
        const id = row.dataset["id"] ?? "";
        pinOrder = pinOrder.filter((p) => p !== id);
        if (id.startsWith("t:")) {
            pinnedTags.delete(id.slice(2).toLowerCase());
            updateTagRows(true);
        }
        const path = id.startsWith("t:")
            ? `/api/me/tag-pins/${encodeURIComponent(id.slice(2))}`
            : id.startsWith("r:")
              ? `/api/me/series-pins/${encodeURIComponent(id.slice(2))}`
              : `/api/me/pins/${id.slice(2)}`;
        void api("DELETE", path)
            .catch(() => {})
            .then(() => refreshHome());
    });
    // A pinned series' Show finished.
    list.addEventListener("click", (e) => {
        const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>('[data-act="series-finished"]') : null;
        const row = btn?.closest<HTMLElement>(".pin-row");
        if (!btn || !row || btn.disabled) return;
        const on = btn.getAttribute("aria-pressed") !== "true";
        btn.disabled = true;
        void api("PATCH", `/api/me/series-pins/${encodeURIComponent(row.dataset["name"] ?? "")}`, { show_finished: on })
            .catch(() => {})
            .then(() => refreshHome())
            .finally(() => (btn.disabled = false));
    });
    byId("hidden-tags").addEventListener("click", (e) => {
        const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>('[data-act="unhide-tag"]') : null;
        const name = btn?.dataset["name"];
        if (name) setTagHidden(name, false);
    });
}

/* ------------------------------------------------------------------ */
/* Tag rows                                                            */
/* ------------------------------------------------------------------ */

/** An entry of the tag-row index (Go: tagRow). */
interface TagRow {
    n: number;
    name: string;
    href: string;
    count: number;
    include?: boolean;
}

const TAG_ROWS = 3;

/** k rows, at random, bigger tags (and included ones) more likely. */
function pickTagRows(index: TagRow[], k: number): TagRow[] {
    const top = Math.max(1, ...index.map((t) => t.count));
    const pool = index.map((t) => ({ t, w: t.include ? top : Math.max(1, t.count) }));
    const out: TagRow[] = [];
    while (out.length < k && pool.length) {
        let r = randomInt(pool.reduce((s, p) => s + p.w, 0));
        let i = 0;
        while (i < pool.length - 1 && (r -= pool[i]!.w) >= 0) i++;
        out.push(pool.splice(i, 1)[0]!.t);
    }
    return out;
}

/*
 * Each tag row walks its tag's books a strip at a time (/api/tag-strip: the
 * tag's books in the server's random order), as the Shuffle row walks the
 * library: Shuffle shows the next strip, Previous goes back, and where a
 * tag got to is kept in localStorage (cf-tag-shuffle) so the next load
 * shows the strip after it. A tag seen for the first time starts at a
 * random place.
 */
interface TagCursor {
    starts: number[]; // strips shown, oldest first; the last is on screen
    next: number | null; // where the next strip starts; null: anywhere
}
const TAG_CURSOR_KEY = "cf-tag-shuffle";
const TAG_CURSORS_MAX = 60; // tags remembered, most recently walked kept

function loadTagCursors(): Map<string, TagCursor> {
    const out = new Map<string, TagCursor>();
    try {
        const v = JSON.parse(store.get(TAG_CURSOR_KEY) ?? "null") as { version?: string; tags?: [string, TagCursor][] } | null;
        // A restart made a new order: the places mean nothing in it.
        if (v?.version !== version || !Array.isArray(v.tags)) return out;
        const ok = (n: unknown): n is number => Number.isInteger(n) && (n as number) >= 0;
        for (const [k, c] of v.tags) {
            if (typeof k === "string" && Array.isArray(c?.starts) && c.starts.every(ok) && (c.next === null || ok(c.next))) {
                out.set(k, { starts: c.starts.slice(-SHUFFLE_HISTORY), next: c.next });
            }
        }
    } catch {
        /* unreadable: start somewhere new */
    }
    return out;
}

function saveTagCursor(key: string, cur: TagCursor): void {
    const all = loadTagCursors();
    all.delete(key); // to the end: the most recent
    all.set(key, cur);
    const tags = [...all].slice(-TAG_CURSORS_MAX);
    store.set(TAG_CURSOR_KEY, JSON.stringify({ version, tags }));
}

/** A strip of a tag's books (Go: tagStripAnswer). */
interface TagStrip {
    books: Book[];
    start: number;
    next: number;
    count: number;
}

const tagStrips = new Map<string, Promise<TagStrip | null>>();

/** n of the tag's books from start (null: a random place). */
function tagStrip(name: string, start: number | null, n: number): Promise<TagStrip | null> {
    const key = `${name.toLowerCase()}\n${start}\n${n}`;
    let p = start === null ? undefined : tagStrips.get(key);
    if (!p) {
        const at = start === null ? "" : `&start=${start}`;
        p = fetch(`/api/tag-strip?tag=${encodeURIComponent(name)}&n=${n}${at}`, { credentials: "same-origin" })
            .then((r) => (r.ok ? (r.json() as Promise<TagStrip>) : null))
            .catch(() => null);
        if (start !== null) {
            tagStrips.set(key, p);
            void p.then((s) => s ?? tagStrips.delete(key)); // a failure is tried again
        }
    }
    return p;
}

/** A tag row's Shuffle and Previous ("More in", or a pinned tag's). */
interface TagWalker {
    row: TagRow;
    size: number; // books in a strip
    cur: TagCursor;
    books: Book[]; // on screen
    busy: boolean;
}

const tagWalkers = new WeakMap<HTMLElement, TagWalker>();

function updateTagButtons(section: HTMLElement, w: TagWalker): void {
    const back = section.querySelector<HTMLButtonElement>('[data-act="tag-back"]');
    if (back) back.disabled = w.busy || w.cur.starts.length < 2;
    const next = section.querySelector<HTMLButtonElement>('[data-act="tag-next"]');
    if (next) next.disabled = w.busy;
}

/**
 * Show the walker's strip at start (null: where it got to, or anywhere): a
 * new one (push) or one already in its history. False when it had nothing
 * to show (every book finished, or no answer).
 */
async function showTagStrip(section: HTMLElement, w: TagWalker, start: number | null, push: boolean): Promise<boolean> {
    w.busy = true;
    updateTagButtons(section, w);
    try {
        const s = await tagStrip(w.row.name, start, w.size);
        if (!s) return false;
        // The server leaves out what the user finished or dropped; this
        // also leaves out what was finished on this device.
        const books = s.books.filter((b) => !marks.finished.has(b.uuid) && !marks.dropped.has(b.uuid));
        if (!books.length && section.querySelector(".row-books .book")) return false;
        if (push) w.cur.starts = [...w.cur.starts, s.start].slice(-SHUFFLE_HISTORY);
        w.cur.next = s.next;
        saveTagCursor(w.row.name.toLowerCase(), w.cur);
        if (books.length) {
            w.books = books;
            fillRow(section, books, { all: true });
        }
        return books.length > 0;
    } finally {
        w.busy = false;
        updateTagButtons(section, w);
    }
}

/** Rows showing a tag hidden or pinned since they were filled take another. */
let recheckTagRows: () => void = () => {};

function setupTagRows(): void {
    const box = byId("tag-rows");
    const rows = byId("tag-list");
    let index: TagRow[] = [];
    try {
        index = JSON.parse(box.dataset["tags"] ?? "[]") as TagRow[];
    } catch {
        /* none */
    }
    if (!index.length) {
        box.classList.add("row-na"); // nothing to turn on
        return;
    }
    const cursors = loadTagCursors();
    // Every tag in a random order (bigger ones sooner). Each row takes the
    // next one as it nears the screen, by when the user's pinned tags are
    // usually known: a pinned tag has its own row, so it's skipped.
    const queue = pickTagRows(index, index.length);
    const fill = async (section: HTMLElement, i: number): Promise<void> => {
        // The next tag that isn't pinned and has books the user hasn't finished.
        for (;;) {
            const free = (t: TagRow): boolean => !pinnedTags.has(t.name.toLowerCase()) && !isHiddenTag(t.name);
            // The user's own tags first (when they have a row), then the rest.
            let k = -1;
            for (const a of affinityTags) {
                k = queue.findIndex((t) => free(t) && t.name.toLowerCase() === a);
                if (k >= 0) break;
            }
            if (k < 0) k = queue.findIndex(free);
            if (k < 0) {
                section.hidden = true; // none left
                return;
            }
            const row = queue.splice(k, 1)[0]!;
            const cur = cursors.get(row.name.toLowerCase()) ?? { starts: [], next: null };
            const w: TagWalker = { row, size: STRIP, cur, books: [], busy: false };
            const name = row.name;
            section.dataset["name"] = row.name;
            section.hidden = false;
            // The pin for a signed-in user (updateTagRows), else the tag's icon.
            const pin = rowButton("row-icon tag-pin", { "data-act": "pin-tag", title: "Pin to home", "aria-label": `Pin ${name} to home` }, PIN_ICON());
            pin.hidden = true;
            const tagLink = withAttrs(el("a", { className: "row-icon tag-link", href: "/tags", title: "Tags" }, TAG_ICON()), { "aria-label": "All tags" });
            const title = el("h2", { id: `tag-row-${i}-title` }, pin, tagLink, "More in ", el("a", { className: "row-title-link", href: safeUrl(row.href) }, name));
            const tools = el(
                "div",
                { className: "row-tools" },
                ...tagStepButtons(name, row.count <= STRIP),
                seeAll(row.href),
                rowButton("row-btn row-x", { "data-act": "hide-tag", title: "Don't show this tag here", "aria-label": `Don't show ${name} on the home page` }, X_ICON()),
            );
            section.querySelector("header")!.replaceChildren(title, tools);
            tagWalkers.set(section, w);
            if (await showTagStrip(section, w, w.cur.next, true)) break;
        }
        updateTagRows(isOwn());
        box.hidden = !rows.querySelector(".row:not([hidden])");
    };
    const near = new IntersectionObserver(
        (entries) => {
            for (const e of entries) {
                if (!e.isIntersecting) continue;
                near.unobserve(e.target);
                const el = e.target as HTMLElement;
                void fill(el, Number(el.dataset["i"]));
            }
        },
        { rootMargin: "800px 0px" },
    );
    box.hidden = false;
    for (let i = 0; i < Math.min(TAG_ROWS, index.length); i++) {
        const section = document.createElement("section");
        section.className = "row tag-row";
        section.dataset["i"] = String(i);
        section.setAttribute("aria-labelledby", `tag-row-${i}-title`);
        section.append(el("header", { className: "row-head" }), el("div", { className: "row-books" }));
        rows.append(section);
        near.observe(section);
    }
    updateTagRows(signedIn() === true);
    recheckTagRows = () => {
        for (const section of rows.querySelectorAll<HTMLElement>(".tag-row")) {
            const name = section.dataset["name"];
            if (name && isHiddenTag(name)) void fill(section, Number(section.dataset["i"]));
        }
    };
    rows.addEventListener("click", (e) => {
        const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>('[data-act="pin-tag"], [data-act="hide-tag"]') : null;
        const section = btn?.closest<HTMLElement>(".tag-row");
        const name = section?.dataset["name"];
        if (!btn || !section || !name) return;
        if (btn.dataset["act"] === "hide-tag") {
            // Not on this page again: the row takes the next tag.
            setTagHidden(name, true);
            void fill(section, Number(section.dataset["i"]));
            return;
        }
        // Pinned: it moves up among the pinned rows (from the server's answer).
        pinnedTags.add(name.toLowerCase());
        updateTagRows(true);
        void api("PUT", `/api/me/tag-pins/${encodeURIComponent(name)}`)
            .catch(() => {})
            .then(() => refreshHome());
    });
}

function isHiddenTag(name: string): boolean {
    const lc = name.toLowerCase();
    return hiddenTags.some((t) => t.toLowerCase() === lc);
}

/** Shuffle and Previous of the tag rows ("More in" and pinned ones). */
function setupTagSteps(): void {
    root.addEventListener("click", (e) => {
        const step = e.target instanceof Element ? e.target.closest<HTMLButtonElement>('[data-act="tag-next"], [data-act="tag-back"]') : null;
        const section = step?.closest<HTMLElement>(".row");
        const w = section && tagWalkers.get(section);
        if (!step || !section || !w || w.busy) return;
        if (step.dataset["act"] === "tag-next") {
            void showTagStrip(section, w, w.cur.next, true).then(() => {
                // Still on the button: get the strip after this one ready too.
                if (step.matches(":hover, :focus-visible")) preloadTagStrip(w);
            });
        } else if (w.cur.starts.length >= 2) {
            w.cur.starts = w.cur.starts.slice(0, -1);
            void showTagStrip(section, w, w.cur.starts[w.cur.starts.length - 1]!, false);
        }
    });
    // About to shuffle: fetch the next strip's covers now, so they show at once.
    const aboutTo = (e: Event): void => {
        const btn = e.target instanceof Element ? e.target.closest('[data-act="tag-next"]') : null;
        const section = btn?.closest<HTMLElement>(".row");
        const w = section && tagWalkers.get(section);
        if (w) preloadTagStrip(w);
    };
    root.addEventListener("pointerover", aboutTo);
    root.addEventListener("focusin", aboutTo);
}

/** The covers of a tag row's next strip, into the browser's cache. */
function preloadTagStrip(w: TagWalker): void {
    if (w.busy || w.cur.next === null) return;
    void tagStrip(w.row.name, w.cur.next, w.size).then((s) => {
        for (const b of s?.books ?? []) preloadCover(coverUrl(b));
    });
}

/**
 * "More in" rows: the pin for a signed-in user (the tag's icon for anyone
 * else); a tag already pinned has its own row among the others, so its
 * "More in" row steps aside.
 */
function updateTagRows(own: boolean): void {
    const box = maybeId("tag-list");
    if (!box) return;
    for (const section of box.querySelectorAll<HTMLElement>(".tag-row")) {
        const pin = section.querySelector<HTMLElement>(".tag-pin");
        if (pin) pin.hidden = !own;
        const link = section.querySelector<HTMLElement>(".tag-link");
        if (link) link.hidden = own;
        const pinned = pinnedTags.has((section.dataset["name"] ?? "").toLowerCase());
        section.classList.toggle("pinned-away", pinned);
    }
}

/* ------------------------------------------------------------------ */
/* Greeting                                                            */
/* ------------------------------------------------------------------ */

/**
 * Who's signed in, as the top bar last saw it (nav.ts keeps its answer in
 * cf-me and says when it changes): true, false, or null while unknown.
 */
function signedIn(): boolean | null {
    if (marks.signedIn) return true;
    const me = topBarMe();
    return me === undefined ? null : !!me.username;
}

/** nav.ts's cf-me (undefined when it hasn't said). */
function topBarMe(): { username?: string | null } | undefined {
    try {
        const me = store.get("cf-me");
        return me === null ? undefined : (JSON.parse(me) as { username?: string | null });
    } catch {
        return undefined;
    }
}

/** The sign-in line: for signed-out visitors only; hidden until that's known. */
function showAccountLine(): void {
    const line = maybeId("intro-account");
    if (line) line.hidden = signedIn() !== false;
}

/** Quotes about reading, one a day (all long out of copyright). */
const QUOTES: [string, string][] = [
    ["I declare after all there is no enjoyment like reading!", "Jane Austen"],
    ["There is no frigate like a book to take us lands away.", "Emily Dickinson"],
    ["Some books are to be tasted, others to be swallowed, and some few to be chewed and digested.", "Francis Bacon"],
    ["Reading is to the mind what exercise is to the body.", "Richard Steele"],
    ["If you have a garden and a library, you have everything you need.", "Cicero"],
    ["Books are the quietest and most constant of friends.", "Charles W. Eliot"],
    ["The reading of all good books is like a conversation with the finest minds of past centuries.", "René Descartes"],
    ["A good book is the precious life-blood of a master spirit.", "John Milton"],
    ["Many a man has dated a new era in his life from the reading of a book.", "Henry David Thoreau"],
    ["Books are the treasured wealth of the world and the fit inheritance of generations and nations.", "Henry David Thoreau"],
    ["I cannot live without books.", "Thomas Jefferson"],
    ["When I get a little money I buy books; and if any is left I buy food and clothes.", "Erasmus"],
    ["No entertainment is so cheap as reading, nor any pleasure so lasting.", "Mary Wortley Montagu"],
    ["A house without books is like a room without windows.", "Horace Mann"],
    ["In books lies the soul of the whole past time.", "Thomas Carlyle"],
    ["Reading maketh a full man; conference a ready man; and writing an exact man.", "Francis Bacon"],
    ["'Tis the good reader that makes the good book.", "Ralph Waldo Emerson"],
    ["One must be an inventor to read well.", "Ralph Waldo Emerson"],
    ["Literature is my Utopia.", "Helen Keller"],
    ["Wear the old coat and buy the new book.", "Austin Phelps"],
    ["The best of a book is not the thought which it contains, but the thought which it suggests.", "Oliver Wendell Holmes Sr."],
    ["Except a living man, there is nothing more wonderful than a book.", "Charles Kingsley"],
    ["Books are the bees which carry the quickening pollen from one to another mind.", "James Russell Lowell"],
    ["It is a great thing to start life with a small number of really good books which are your very own.", "Arthur Conan Doyle"],
    ["A book must be the axe for the frozen sea within us.", "Franz Kafka"],
    ["Books, the children of the brain.", "Jonathan Swift"],
];

/** "Good morning", "Good afternoon", "Good evening", by the visitor's clock. */
function partOfDay(): string {
    const h = new Date().getHours();
    return h < 5 ? "Good evening" : h < 12 ? "Good morning" : h < 18 ? "Good afternoon" : "Good evening";
}

function showGreeting(): void {
    const name = topBarMe()?.username ?? marks.user;
    byId("greeting-hello").textContent = name ? `${partOfDay()}, ${name}` : "Welcome";
    showAccountLine();
}

/** The quote of the day after the greeting, on wide screens (desk.css). */
function showQuote(): void {
    // The same quote all day (the visitor's day), the next one tomorrow.
    const day = Math.floor((Date.now() - new Date().getTimezoneOffset() * 60_000) / 86_400_000);
    const [text, who] = QUOTES[day % QUOTES.length]!;
    const slot = byId("greeting-quote");
    slot.replaceChildren(el("q", {}, text), el("span", { className: "head-quote-who" }, `— ${who}`));
    slot.title = `“${text}” — ${who}`;
}

function setupGreeting(): void {
    showGreeting();
    showQuote();
    document.addEventListener("cf:me", showGreeting);
}

/* ------------------------------------------------------------------ */
/* Start                                                               */
/* ------------------------------------------------------------------ */

function openFromHash(): void {
    // As the grid does: the hash-less URL is the base entry, the popup one on top.
    const hash = window.location.hash;
    const uuid = hashUuid();
    if (!uuid) return;
    history.replaceState(history.state, "", window.location.pathname + window.location.search);
    const url = new URL(window.location.href);
    url.hash = hash;
    history.pushState({ ...history.state, modal: true }, "", url);
    loadBook(uuid);
}

setupCoverStates(root);
watchPairs();
setupDragScroll(root, ".row-books, .next-list");
setupPageDragScroll(root); // after the rows: on a row, the direction decides which
setupGreeting();
setupShelves();
setupTagSteps();
setupRecommended();
setupOnDeck();
// Ctrl+click or a long press selects books, from any row, as in the
// library: Add to shelf, Update covers and Remove (no Merge or Edit in
// table). The rows refill on their own, so it marks new cards itself.
setupSelection(root, { editing: false, watch: true });
if (!cachedHome() && signedIn() !== true) ({ layout, hiddenTags } = guestLayout());
applyLayout(); // the sections in place before they fill
const homeIn = setupHome();
setupTagRows(); // after the cached home answer: pinned tags aren't picked
openFromHash();
const empty = maybeId("discover-empty");
if (empty) empty.hidden = totalBooks > 0;
void latestRow();
// Shuffle skips finished books: known now (cached marks, or this device's
// for a signed-out visitor), or on their way (first visit on this browser).
void (signedIn() !== false && !marks.signedIn ? homeIn : Promise.resolve()).then(shuffleRow);
