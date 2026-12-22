import { forgetControls, prefetchControls } from "./user.js"; // favorite / status / shelves controls in the book popup
import { el, icon, lineIcon } from "./dom.js";
import { parseServerHtml } from "./trusted.js";
import { isUnreachable, onServerBack, serverDown } from "./server-watch.js";
import "./htmx-security.js"; // htmx swaps under Trusted Types
import { prepareAnnouncer } from "./announce.js";
import { onTV } from "./shell.js";
/* ------------------------------------------------------------------ */
/* Modal (hash-driven)                                                 */
/* ------------------------------------------------------------------ */

const MODAL_ID = "book-modal";
const BODY_ID = "modal-body";
export const HASH_PREFIX = "#book/";
const CLOSE_SELECTOR = "#modal-close, [data-modal-close]";

// Rendered from {{ .Title }} in index.html, so it follows a service rename.
const BASE_TITLE = document.title;
const TITLE_SEP = " – ";

let modalInitialized = false;
let openedViaNav = false; // true if there's an entry to go back to (click or back/forward)
let shownUuid: string | null = null; // book in the open modal
let shownCard: HTMLElement | null = null; // its card (.book) on the page, for the books either side

function modalEl(): HTMLElement | null {
    return document.getElementById(MODAL_ID);
}
function bodyEl(): HTMLElement | null {
    return document.getElementById(BODY_ID);
}
function isModalOpen(): boolean {
    return modalEl()?.classList.contains("open") ?? false;
}
/** Show a message in place of the book. */
function setBodyText(text: string): void {
    bodyEl()?.replaceChildren(text);
}

/* ------------------------------------------------------------------ */
/* Dialog semantics and focus                                          */
/* ------------------------------------------------------------------ */

/**
 * The popup is a modal dialog (role and aria-modal in the templates),
 * named for its book. Focus moves into it as it shows, Tab and Shift+Tab
 * go round inside it, Escape closes it, and closing puts focus back on the
 * book's card: the one it was opened from, or the one the arrows stepped
 * to. The virtual grid may have drawn that card anew meanwhile, so it's
 * found again by its id.
 */
let opener: HTMLElement | null = null; // what had focus when the popup opened

const FOCUSABLE = 'a[href], button, input, select, textarea, summary, [tabindex]:not([tabindex="-1"]), [contenteditable="true"]';

/** What Tab can reach in the popup, in order: shown, enabled, not inert. */
function tabbables(root: HTMLElement): HTMLElement[] {
    return [...root.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(
        (e) =>
            e.tabIndex >= 0 &&
            !(e as HTMLButtonElement).disabled &&
            !e.closest("[inert], [hidden], [popover]:not(:popover-open)") &&
            e.getClientRects().length > 0 &&
            getComputedStyle(e).visibility !== "hidden",
    );
}

/** A modal <dialog> over the popup (a cover picker, a confirm) has the keyboard instead. */
const dialogOnTop = (): boolean => document.querySelector("dialog:modal") !== null;

/** Name the dialog: its book's title (the card's, until the book's own heading arrives). */
function nameDialog(fallback?: string): void {
    const modal = modalEl();
    if (!modal) return;
    const heading = bodyEl()?.querySelector("h1, h2")?.textContent?.replace(/\s+/g, " ").trim();
    const name = heading || fallback || modal.getAttribute("aria-label") || "Book";
    modal.setAttribute("aria-label", name);
}

/** The title shown on a book's card, if it's on the page. */
function cardTitle(card: HTMLElement | null): string {
    if (!card) return "";
    return (
        card.querySelector(".book-info h2, .bl-title")?.firstChild?.textContent?.trim() ||
        card.querySelector(".book-link")?.getAttribute("aria-label")?.trim() ||
        ""
    );
}

/** Focus into the popup, unless it's there already: its close button (Read, on a TV). */
function focusIn(): void {
    const modal = modalEl();
    if (!modal || !isModalOpen() || modal.classList.contains("pending") || dialogOnTop()) return;
    const close = modal.querySelector<HTMLElement>("#modal-close");
    // By remote (tv.ts), Read: what the popup is mostly opened for there.
    const read = onTV() ? (modal.querySelector<HTMLElement>(".btn-action-read") ?? modal.querySelector<HTMLElement>(".cover-link")) : null;
    if (modal.contains(document.activeElement) && document.activeElement !== modal) {
        const a = document.activeElement as HTMLElement;
        if (a.getClientRects().length > 0 && !a.closest("[hidden]") && !(read && a === close)) return;
    }
    (read ?? close ?? tabbables(modal)[0] ?? modal).focus({ preventScroll: true });
}

/** Tab and Shift+Tab stay in the popup. */
function trapTab(e: KeyboardEvent): void {
    const modal = modalEl();
    if (e.key !== "Tab" || !modal || !isModalOpen() || dialogOnTop()) return;
    const all = tabbables(modal);
    if (all.length === 0) {
        e.preventDefault();
        return;
    }
    const first = all[0]!;
    const last = all[all.length - 1]!;
    const at = document.activeElement;
    if (!modal.contains(at)) {
        e.preventDefault();
        (e.shiftKey ? last : first).focus();
    } else if (e.shiftKey && (at === first || at === modal)) {
        e.preventDefault();
        last.focus();
    } else if (!e.shiftKey && at === last) {
        e.preventDefault();
        first.focus();
    }
}

/** Where focus goes back to for a card: its link, or the list it's a row of. */
function focusTargetIn(card: HTMLElement): HTMLElement | null {
    const link = card.querySelector<HTMLElement>(".book-link");
    if (link && link.tabIndex >= 0) return link;
    const list = card.closest<HTMLElement>('[role="listbox"]');
    if (list && list.tabIndex >= 0) return list;
    return link;
}

const findCard = (id: string): HTMLElement | null => {
    const q = CSS.escape(id);
    return document.querySelector<HTMLElement>(`.book[data-uuid="${q}"], .book[data-placeholder="${q}"], .book[data-series-key="${q}"]`);
};

/**
 * Focus back on the page after the popup closed: the shown book's card
 * (the virtual grid may draw it a frame or two later), else what opened it.
 */
function returnFocus(id: string | null, from: HTMLElement | null, tries = 3): void {
    if (isModalOpen()) return; // opened again meanwhile
    const card = id ? findCard(id) : null;
    const usable = (e: HTMLElement | null): e is HTMLElement => !!e?.isConnected && e.getClientRects().length > 0;
    let target: HTMLElement | null = null;
    if (usable(from) && (!card || card.contains(from) || from.matches('[role="listbox"]'))) target = from;
    else if (card) target = focusTargetIn(card);
    if (!target && id && tries > 0) {
        requestAnimationFrame(() => returnFocus(id, from, tries - 1));
        return;
    }
    if (!target && usable(from)) target = from;
    const a = document.activeElement;
    // Only when focus was left in the popup or dropped to the page.
    if (target && (!a || a === document.body || !a.isConnected || modalEl()?.contains(a))) target.focus({ preventScroll: true });
}

/** htmx 4's request events carry the request's context. */
type HtmxCtxEvent = CustomEvent<{
    ctx?: {
        target?: Element | null;
        status?: string;
        request?: { action?: string; signal?: AbortSignal };
        response?: { status: number };
    };
}>;

/* ------------------------------------------------------------------ */
/* Tab title                                                           */
/* ------------------------------------------------------------------ */

/**
 * The book fragment sets its own <title>, which htmx applies. Whatever sets
 * it, prefix it with the base title while the modal is open.
 */
function prefixTitle(): void {
    if (!isModalOpen()) return;
    const t = document.title;
    if (!t || t.startsWith(BASE_TITLE)) return; // already prefixed (or base)
    document.title = BASE_TITLE + TITLE_SEP + t;
}

const titleEl = document.querySelector("title");
if (titleEl) {
    new MutationObserver(prefixTitle).observe(titleEl, {
        childList: true,
        characterData: true,
        subtree: true,
    });
}

/* ------------------------------------------------------------------ */

export function hashUuid(): string | null {
    if (!location.hash.startsWith(HASH_PREFIX)) return null;
    const raw = location.hash.slice(HASH_PREFIX.length);
    if (!raw) return null;
    try {
        return decodeURIComponent(raw);
    } catch {
        return raw;
    }
}

/* ------------------------------------------------------------------ */
/* Busy: grid covers pause while the modal loads                       */
/* ------------------------------------------------------------------ */

/** Three bouncing dots. */
function throbber(): HTMLElement {
    const dot = () => el("span", { className: "throbber-dot" });
    const t = el("span", { className: "throbber" }, dot(), dot(), dot());
    t.setAttribute("aria-hidden", "true");
    return t;
}

/** The popup's throbber while a book loads. */
function loadingBox(): HTMLElement {
    const box = el("div", { className: "modal-loading" }, throbber());
    box.setAttribute("role", "status");
    box.setAttribute("aria-label", "Loading");
    return box;
}
/** The book that failed for want of the server: opened again when it answers. */
let waitingFor: string | null = null;

/**
 * A book that didn't load. When the server couldn't be reached (offline,
 * and the book isn't kept here, so the service worker has no copy of its
 * popup), offer the offline page (a reload: the service worker serves it,
 * and it comes back to this page, the book open, once the server answers)
 * and wait for the server here meanwhile.
 */
function showFailed(uuid: string | null, unreachable: boolean, status?: number): void {
    const body = bodyEl();
    if (!body) return;
    if (!unreachable || !uuid) {
        setBodyText(status ? `Failed to load book (HTTP ${status}).` : "Failed to load book.");
        return;
    }
    waitingFor = uuid;
    serverDown(status); // asks now and then (server-watch.ts)
    const wait = el("p", { className: "modal-failed-wait" }, throbber(), "Checking for the server…");
    wait.setAttribute("role", "status");
    const detail = status
        ? `The server can't be reached (HTTP ${status}), and this book isn't saved on this device. It opens here once the server is back.`
        : "The server can't be reached, and this book isn't saved on this device. It opens here once the server is back.";
    const box = el(
        "div",
        { className: "modal-failed" },
        el("p", { className: "modal-failed-title", textContent: "Failed to load book." }),
        el("p", { textContent: detail }),
        wait,
    );
    if (navigator.serviceWorker?.controller) {
        const btn = el("button", { type: "button", className: "btn", textContent: "Switch to offline mode" });
        btn.title = "Show the books saved on this device";
        btn.addEventListener("click", () => location.reload());
        box.append(btn);
    }
    body.replaceChildren(box);
}

onServerBack(() => {
    const uuid = waitingFor;
    waitingFor = null;
    if (uuid && uuid === shownUuid && isModalOpen()) loadBook(uuid);
});

/** A book that arrives sooner shows without a loading state in between. */
const LOADING_DELAY_MS = 100;
let loadingUrl: string | null = null; // the book request whose answer the modal waits for
let loadSeq = 0; // incremented on each load or close; guards async fallbacks
let loadingTimer: ReturnType<typeof setTimeout> | undefined;
/** The longest the grid waits for the modal; it then loads covers anyway. */
const BUSY_MAX_MS = 6000;
let busy = false;
let busyTimer: ReturnType<typeof setTimeout> | undefined;

/**
 * Tell the grid (app-htmx.ts) to stop loading covers while the modal loads,
 * so on slow connections the book and its cover get all the bandwidth.
 */
function setBusy(b: boolean): void {
    clearTimeout(busyTimer);
    if (b) busyTimer = setTimeout(() => setBusy(false), BUSY_MAX_MS); // a cover that never settles mustn't hold the grid
    if (b === busy) return;
    busy = b;
    document.dispatchEvent(new CustomEvent<boolean>("cf:modal-busy", { detail: b }));
}

/**
 * Busy ends once the book has arrived and its cover images (thumbnail, full
 * cover) have loaded or failed. Other images (e.g. in a description) don't
 * count: one that never loads would hold the grid's covers back.
 */
function checkIdle(): void {
    const body = bodyEl();
    if (!busy || !body || loadingUrl !== null) return;
    const pending = [...body.querySelectorAll<HTMLImageElement>(".cover-stack img")].filter((img) => !img.complete);
    if (pending.length === 0) {
        setBusy(false);
        prefetchNeighbours();
        return;
    }
    for (const img of pending) {
        img.addEventListener("load", checkIdle, { once: true });
        img.addEventListener("error", checkIdle, { once: true });
    }
}

/** Shown over a book while the next one loads (a switch from one to the next). */
let switchingEl: HTMLElement | null = null;

/** Whether the modal shows a book (not a throbber or an error), to keep while the next loads. */
const showsBook = (): boolean => !!bodyEl()?.querySelector(":scope > .book-page");

/**
 * Open the modal for a book that's loading. A new modal stays invisible
 * (.pending) until the book arrives or LOADING_DELAY_MS passes, when the
 * throbber shows. A switch from another book keeps that book showing,
 * dimmed after LOADING_DELAY_MS: the cover and the arrows beside it stay
 * where they are, so a run of taps on an arrow keeps hitting it.
 */
function showModal(): void {
    setBusy(true);
    clearTimeout(loadingTimer);
    const keep = isModalOpen() && showsBook();
    loadingTimer = setTimeout(() => {
        modalEl()?.classList.remove("pending");
        focusIn();
        if (loadingUrl === null) return;
        if (keep) setSwitching(true);
        else bodyEl()?.replaceChildren(loadingBox());
    }, LOADING_DELAY_MS);
    bodyEl()?.setAttribute("aria-busy", "true");
    if (isModalOpen()) return;
    const a = document.activeElement;
    opener = a instanceof HTMLElement && a !== document.body && !modalEl()?.contains(a) ? a : null;
    bodyEl()?.replaceChildren();
    // The scrollbar's space stays (base.css), so the page doesn't widen.
    document.body.classList.add("no-scroll");
    modalEl()?.classList.add("open", "pending");
}

function setSwitching(on: boolean): void {
    modalEl()?.classList.toggle("switching", on);
    if (switchingEl) switchingEl.hidden = !on;
}

/** The book (or its error) is in the modal: show it, and get the books either side ready. */
function doneLoading(): void {
    if (loadingUrl === null) return;
    loadingUrl = null;
    clearTimeout(loadingTimer);
    modalEl()?.classList.remove("pending");
    setSwitching(false);
    bodyEl()?.removeAttribute("aria-busy");
    updateNavButtons();
    nameDialog();
    focusIn(); // as it shows, or after a switch took the focused control away
    checkIdle();
}

/**
 * The modal's body changed. A book that just came in gets the arrows and
 * starts at the top here, before it's drawn (observer callbacks run before
 * the next frame), so it never shows a frame without them or scrolled.
 */
let freshSwap = false;
function bodyChanged(): void {
    if (freshSwap) {
        freshSwap = false;
        const content = modalEl()?.querySelector(".modal-content");
        if (content) content.scrollTop = 0;
        setSwitching(false);
        updateNavButtons();
    }
    checkIdle();
}

function hideModal(): void {
    const back = shownUuid;
    const from = opener;
    opener = null;
    document.body.classList.remove("no-scroll");
    modalEl()?.classList.remove("open", "pending");
    setSwitching(false);
    watchGrid(null);
    queuedStep = null;
    const body = bodyEl();
    if (body) {
        body.replaceChildren();
        body.removeAttribute("aria-busy");
    }
    document.title = BASE_TITLE; // every close path ends here
    shownUuid = null;
    shownCard = null;
    loadingUrl = null;
    loadSeq++;
    waitingFor = null;
    clearTimeout(loadingTimer);
    setBusy(false);
    // The URL no longer has #book/: the grid may write its page now (app-htmx.ts).
    document.dispatchEvent(new Event("cf:modal-closed"));
    returnFocus(back, from);
}

/**
 * What the popup loads for a card: a book's popup, a placeholder's (a book
 * not in the library yet: placeholders.go answers an htmx request with its
 * popup view), or a shelf's whole series (shelf_series.go). With no card on
 * the page (a deep link), /book/get/ sends the last two on to theirs.
 */
function bookUrl(uuid: string, card: HTMLElement | null = cardFor(uuid)): string {
    if (card?.dataset["placeholder"] === uuid) return `/missing/${encodeURIComponent(uuid)}`;
    if (card?.dataset["seriesKey"] === uuid && card.dataset["series"]) return `/series-popup/${encodeURIComponent(card.dataset["series"])}`;
    return `/book/get/${encodeURIComponent(uuid)}`;
}

/** A card's id: a book's uuid, a placeholder's, or a series' key (utils.ts placeholderCard, seriesCard). */
const cardId = (card: HTMLElement | null | undefined): string | undefined =>
    card?.dataset["uuid"] ?? card?.dataset["placeholder"] ?? card?.dataset["seriesKey"];

/** Only books have per-user controls (favorite, status, shelves). */
const hasControls = (card: HTMLElement | null): boolean => !card?.dataset["placeholder"] && !card?.dataset["seriesKey"];

/** Path and query of a request URL, as htmx may have resolved it. */
function samePath(a: string, b: string): boolean {
    const p = (u: string) => {
        const url = new URL(u, location.href);
        return url.pathname + url.search;
    };
    return p(a) === p(b);
}

export function loadBook(uuid: string): void {
    // Listeners (htmx:before:swap, htmx:finally:request, close, MutationObserver)
    // must be attached before the request starts, even when a deep link calls
    // loadBook() before the grid finishes rendering cards.
    ensureModalSetup();
    queuedStep = null; // another book asked for (back/forward, a link): drop a waiting step
    waitingFor = null;
    const seq = ++loadSeq;
    const card = cardFor(uuid);
    shownUuid = uuid;
    shownCard = card;
    if (typeof htmx === "undefined") {
        showModal();
        setBodyText("htmx not loaded.");
        return;
    }
    const url = bookUrl(uuid, card);
    loadingUrl = url;
    if (!isModalOpen() || !showsBook()) nameDialog(cardTitle(card) || "Book");
    showModal();
    watchGrid(card);
    updateNavButtons(); // the arrows follow the book asked for, not the one still showing
    if (hasControls(card)) prefetchControls(uuid); // in parallel with the book, not after it
    const hit = takePrefetch(uuid);
    // Otherwise the book's card (if on the page) as the source: htmx then
    // uses the card's hx-preload response, even one still in flight.
    const source = (!hit && card?.querySelector<HTMLElement>(".book-link")) || bodyEl();
    // htmx queues requests per source ("queue first"): while one runs, the
    // next waits and any after that is dropped, with no event at all, which
    // left the modal on its throbber for good (a quick run of arrows, or back
    // from the reader). The book asked for last replaces any still in flight.
    source?.setAttribute("hx-sync", "replace");
    htmx.ajax("GET", url, {
        source: source ?? undefined,
        target: "#" + BODY_ID,
        swap: "innerHTML",
        ...(hit ? { fetch: () => hit } : {}),
    })
        .then(() => {
            // Normally htmx:finally:request has already called doneLoading()
            // (clearing loadingUrl). If the source element was detached while
            // the request was in flight, the event won't bubble to document;
            // settle the modal here so the throbber can't stick.
            if (seq !== loadSeq || loadingUrl === null) return;
            if (!showsBook()) showFailed(uuid, false);
            doneLoading();
        })
        .catch(() => {
            if (seq === loadSeq && loadingUrl === url) {
                showFailed(uuid, true); // no answer at all
                doneLoading();
            }
        });
}

/* ------------------------------------------------------------------ */
/* The books either side: arrow keys, and their prefetch               */
/* ------------------------------------------------------------------ */

/** How long a prefetched book is used: like the controls' (user.ts). */
const BOOK_PREFETCH_TTL_MS = 30_000;
const prefetched = new Map<string, { res: Promise<Response>; expires: number }>();

/** The book's card: the one it was opened from, else the first on the page. */
function cardFor(uuid: string): HTMLElement | null {
    if (shownCard?.isConnected && cardId(shownCard) === uuid) return shownCard;
    const id = CSS.escape(uuid);
    return document.querySelector<HTMLElement>(`.book[data-uuid="${id}"], .book[data-placeholder="${id}"], .book[data-series-key="${id}"]`);
}

/**
 * The card next to the shown one (dir 1) or before it (-1), in its grid or
 * row: a book, a placeholder, a series, or a skeleton whose page hasn't
 * arrived yet.
 * Null at the end.
 */
function adjacent(dir: 1 | -1): HTMLElement | null {
    const card = shownUuid ? cardFor(shownUuid) : null;
    for (let el = card ? sibling(card, dir) : null; el; el = sibling(el, dir)) {
        if (el.classList.contains("book")) return el; // not e.g. the grid's spacers
    }
    return null;
}

/** The book (or placeholder, or series) next to the shown one, if it's there yet (not a skeleton). */
function neighbour(dir: 1 | -1): HTMLElement | null {
    const el = adjacent(dir);
    return cardId(el) ? el : null;
}

/** A step asked for while that way was still a skeleton: taken once it's a book. */
let queuedStep: 1 | -1 | null = null;

const sibling = (el: Element, dir: 1 | -1): HTMLElement | null =>
    (dir > 0 ? el.nextElementSibling : el.previousElementSibling) as HTMLElement | null;

/**
 * The grid around the shown card fills in skeletons as their pages arrive
 * (app-htmx.ts): an arrow hidden because the next card was a skeleton
 * shows once it's a book.
 */
let gridObserver: MutationObserver | null = null;
let watchedGrid: Element | null = null;
function watchGrid(card: HTMLElement | null): void {
    const grid = card?.parentElement ?? null;
    if (grid === watchedGrid) return;
    gridObserver?.disconnect();
    watchedGrid = grid;
    if (!grid) return;
    gridObserver ??= new MutationObserver(() => {
        if (!isModalOpen()) return;
        if (queuedStep && neighbour(queuedStep)) {
            step(queuedStep);
            return;
        }
        updateNavButtons();
        if (loadingUrl === null && !busy) prefetchNeighbours();
    });
    gridObserver.observe(grid, { childList: true });
}

/** Fetch a book's popup ahead of time, with its cover images. */
function prefetchBook(uuid: string, card: HTMLElement): void {
    const now = Date.now();
    for (const [k, v] of prefetched) if (v.expires <= now) prefetched.delete(k);
    if (prefetched.has(uuid)) return;
    const res = fetch(bookUrl(uuid, card), {
        headers: { "HX-Request": "true", "HX-Request-Type": "partial" },
        credentials: "same-origin",
    }).then((r) => {
        if (!r.ok) throw new Error(`${r.status}`);
        return r;
    });
    prefetched.set(uuid, { res, expires: now + BOOK_PREFETCH_TTL_MS });
    res.then((r) => r.clone().text())
        .then(preloadCovers)
        .catch(() => prefetched.delete(uuid));
}

/**
 * Get a book's popup (and its controls) ready ahead of a click on its card:
 * the list view's rows (book-list.ts), whose click opens it.
 */
export function prefetchPopup(uuid: string): void {
    const card = cardFor(uuid);
    if (!card) return;
    prefetchBook(uuid, card);
    if (hasControls(card)) prefetchControls(uuid);
}

/** The prefetched answer for a book, if fresh (each use gets its own copy). */
function takePrefetch(uuid: string): Promise<Response> | null {
    const hit = prefetched.get(uuid);
    if (!hit || hit.expires <= Date.now()) return null;
    return hit.res.then((r) => r.clone());
}

/** Have the browser fetch the popup's cover images (thumbnail and full cover). */
function preloadCovers(html: string): void {
    const doc = parseServerHtml(html); // inert: nothing loads or runs
    for (const img of doc.querySelectorAll<HTMLImageElement>(".cover-stack img")) {
        const src = img.getAttribute("src");
        if (!src) continue;
        const pre = new Image();
        pre.fetchPriority = "low";
        pre.src = src;
    }
}

/** Once the shown book has settled, get the ones either side ready. */
function prefetchNeighbours(): void {
    for (const dir of [1, -1] as const) {
        const card = neighbour(dir);
        const uuid = cardId(card);
        if (!card || !uuid) continue;
        prefetchBook(uuid, card);
        if (hasControls(card)) prefetchControls(uuid);
    }
}

/* On-screen arrows and swipes: the same steps as the arrow keys. */

/** An on-screen arrow, hidden until there's a book that way. */
function navButton(dir: "prev" | "next"): HTMLButtonElement {
    const btn = el("button", { type: "button", className: `modal-nav modal-nav-${dir}`, hidden: true });
    btn.dataset["step"] = dir === "next" ? "1" : "-1";
    btn.setAttribute("aria-label", dir === "next" ? "Next book" : "Previous book");
    btn.append(icon(lineIcon(22, 2.2), dir === "next" ? "m9 6 6 6-6 6" : "m15 6-6 6 6 6"));
    // About to be clicked: have that book ready (again, if its prefetch went stale).
    const ready = (): void => prefetchStep(dir === "next" ? 1 : -1);
    btn.addEventListener("pointerenter", ready);
    btn.addEventListener("focus", ready);
    return btn;
}

/** Fetch the book that way (and its controls) ahead of a step, if it's there yet. */
function prefetchStep(dir: 1 | -1): void {
    const card = neighbour(dir);
    const uuid = cardId(card);
    if (!card || !uuid) return;
    prefetchBook(uuid, card);
    if (hasControls(card)) prefetchControls(uuid);
}

/**
 * Where the shown book is in its list ("12 / 48"): the library grid's cards
 * know their index and the grid its length; in a row of cards (Discover, a
 * series), it's counted. Null where it can't be told.
 */
function position(): { at: number; of: number } | null {
    const card = shownUuid ? cardFor(shownUuid) : null;
    const parent = card?.parentElement;
    if (!card || !parent) return null;
    const index = Number(card.dataset["index"]);
    const total = Number(card.closest<HTMLElement>("[data-total-books]")?.dataset["totalBooks"]);
    if (card.dataset["index"] !== undefined && Number.isInteger(index) && total > 0) return { at: index + 1, of: total };
    const books = [...parent.children].filter((c) => c.classList.contains("book"));
    const at = books.indexOf(card);
    return at < 0 ? null : { at: at + 1, of: books.length };
}

/** The "12 / 48" between the arrows, on roomy screens. */
let countEl: HTMLElement | null = null;

/** The throbber shown over the popup while it switches books. */
function switchingThrobber(): HTMLElement {
    const box = el("div", { className: "modal-switching", hidden: true }, throbber());
    box.setAttribute("aria-hidden", "true");
    return box;
}

let navButtons: HTMLButtonElement[] = [];

/**
 * On wide screens the arrows sit at the popup's bottom right, with the
 * count between them; on narrow screens, where the popup fills the screen
 * in a single column, they're in its bottom corners (modal.css).
 */
const roomy = matchMedia("(min-width: 769px)");

/** Put the arrows where they go, and show each only when there's a book that way. */
function updateNavButtons(): void {
    const home = (roomy.matches ? modalEl()?.querySelector(".modal-content") : null) ?? modalEl();
    for (const btn of navButtons) {
        if (home && btn.parentElement !== home) home.append(btn);
        // A skeleton that way: the arrow stays (a tap waits for the book),
        // so a quick run of taps never finds it gone.
        const next = adjacent(btn.dataset["step"] === "1" ? 1 : -1);
        const lose = !next && document.activeElement === btn; // at the end: the keyboard mustn't drop to the page
        btn.hidden = !next;
        if (lose) focusIn();
        btn.classList.toggle("waiting", !!next && !cardId(next));
    }
    if (countEl) {
        const pos = roomy.matches ? position() : null;
        const content = modalEl()?.querySelector(".modal-content");
        if (content && countEl.parentElement !== content) content.append(countEl);
        countEl.hidden = !pos || pos.of < 2;
        countEl.textContent = pos ? `${pos.at.toLocaleString()} / ${pos.of.toLocaleString()}` : "";
        countEl.title = pos ? `Book ${pos.at.toLocaleString()} of ${pos.of.toLocaleString()}` : "";
        // The count is as wide as its numbers: previous, and the footer's
        // last row, keep clear of it by that much (modal.css).
        const w = countEl.hidden ? 0 : Math.ceil(countEl.getBoundingClientRect().width);
        if (content instanceof HTMLElement && w > 0) content.style.setProperty("--nav-count-width", `${w}px`);
    }
}

/** A swipe: at least this far sideways, mostly sideways, and quick. */
const SWIPE_MIN_PX = 60;
const SWIPE_MAX_MS = 600;

/** Whether the touch began on something that scrolls sideways itself (a wide table in a description). */
function scrollsSideways(el: Element | null, stop: Element): boolean {
    for (; el && el !== stop; el = el.parentElement) {
        if (el.scrollWidth > el.clientWidth && /auto|scroll/.test(getComputedStyle(el).overflowX)) return true;
    }
    return false;
}

function setupSwipe(content: HTMLElement): void {
    let start: { x: number; y: number; t: number } | null = null;
    content.addEventListener(
        "touchstart",
        (e) => {
            const t = e.touches[0];
            const target = e.target instanceof Element ? e.target : null;
            start =
                e.touches.length === 1 && t && !scrollsSideways(target, content) && !target?.closest("input, textarea, select")
                    ? { x: t.clientX, y: t.clientY, t: e.timeStamp }
                    : null; // a pinch, or something with its own sideways scroll
        },
        { passive: true },
    );
    content.addEventListener(
        "touchend",
        (e) => {
            const t = e.changedTouches[0];
            const s = start;
            start = null;
            if (!s || !t || e.touches.length) return;
            const dx = t.clientX - s.x;
            const dy = t.clientY - s.y;
            if (Math.abs(dx) < SWIPE_MIN_PX || Math.abs(dx) < 2 * Math.abs(dy) || e.timeStamp - s.t > SWIPE_MAX_MS) return;
            if (!document.getSelection()?.isCollapsed) return; // selecting text
            step(dx < 0 ? 1 : -1); // swipe left: the next book
        },
        { passive: true },
    );
    content.addEventListener("touchcancel", () => (start = null), { passive: true });
}

/** Show the next or previous book, in place of this one in history. */
function step(dir: 1 | -1): void {
    queuedStep = null;
    const card = neighbour(dir);
    const uuid = cardId(card);
    if (!card || !uuid) {
        const pending = adjacent(dir);
        if (pending) {
            // Its page is on the way (the grid fetches around the shown card).
            queuedStep = dir;
            revealCard(pending);
            if (showsBook()) setSwitching(true);
        }
        return;
    }
    revealCard(card);
    // No hashchange or popstate: those mean back/forward to the listeners above.
    history.replaceState(history.state, "", location.pathname + location.search + HASH_PREFIX + encodeURIComponent(uuid));
    shownCard = card;
    loadBook(uuid);
}

/** Scroll the page (and a card row) so the card is on screen: there when the modal closes. */
function revealCard(card: HTMLElement): void {
    card.scrollIntoView({ block: "nearest", inline: "nearest", behavior: "instant" });
    const top = card.getBoundingClientRect().top;
    const bar = document.querySelector<HTMLElement>(".top-bar")?.getBoundingClientRect().bottom ?? 0; // under any system alerts
    if (top < bar) window.scrollBy({ top: top - bar - 8, behavior: "instant" });
}

/**
 * Sync modal state to the URL hash. Runs on popstate and hashchange, which
 * often both fire for one navigation: a book already shown isn't reloaded.
 */
function syncFromHash(): void {
    const uuid = hashUuid();
    if (uuid) {
        if (uuid !== shownUuid || !isModalOpen()) loadBook(uuid);
    } else if (isModalOpen()) {
        hideModal();
        openedViaNav = false;
    }
}

/**
 * Close the modal. Goes back if the click pushed an entry,
 * otherwise strips the hash in place (deep-link case).
 */
export function closeModal(): void {
    if (!isModalOpen()) return;
    if (openedViaNav) {
        history.back(); // popstate -> syncFromHash -> hideModal
    } else {
        history.replaceState(null, "", location.pathname + location.search);
        hideModal();
    }
}

/** Attach modal DOM elements and listeners once. Returns true on first init. */
function ensureModalSetup(): boolean {
    if (modalInitialized || !modalEl()) return false;
    modalInitialized = true;

    // Mark that the next hash change came from a card click
    document.addEventListener(
        "click",
        (e) => {
            if (e.target instanceof Element && e.target.closest(".book-link")) openedViaNav = true;
        },
        true,
    );

    // The modal follows the URL. Back/forward between entries whose ?page
    // differs (the grid moved after the modal closed) isn't a hash change, so
    // popstate covers it. htmx history is off on these pages (htmx-config
    // meta): it would re-fetch the page and replace the body.
    window.addEventListener("hashchange", syncFromHash);
    window.addEventListener("popstate", () => {
        const uuid = hashUuid();
        if (uuid) {
            openedViaNav = true; // reached by back/forward: there's an entry behind it
            // Back to a book: its status and progress may have moved since
            // the controls were prefetched (read in between, another tab).
            if (uuid !== shownUuid || !isModalOpen()) forgetControls(uuid);
        }
        syncFromHash();
    });

    const body = bodyEl();
    if (body) new MutationObserver(bodyChanged).observe(body, { childList: true, subtree: true });

    // Close: X button or backdrop click. Previous/next: the arrows.
    const modal = modalEl();
    if (modal) {
        navButtons = [navButton("prev"), navButton("next")];
        switchingEl = switchingThrobber();
        countEl = el("span", { className: "modal-nav-count", hidden: true });
        modal.append(...navButtons, switchingEl);
        prepareAnnouncer(modal); // marks changed in the popup are heard (announce.ts)
    }
    for (const mq of [roomy]) mq.addEventListener("change", updateNavButtons);
    modal?.addEventListener("click", (e) => {
        const nav = e.target instanceof Element ? e.target.closest<HTMLElement>(".modal-nav") : null;
        if (nav) {
            step(nav.dataset["step"] === "1" ? 1 : -1);
            return;
        }
        if (e.target === modal || (e.target instanceof Element && e.target.closest(CLOSE_SELECTOR))) {
            e.preventDefault();
            closeModal();
        }
    });
    const content = modal?.querySelector<HTMLElement>(".modal-content");
    if (content) setupSwipe(content);

    // Close: Escape. Left and right: the books either side.
    document.addEventListener("keydown", trapTab);
    document.addEventListener("keydown", (e) => {
        // Not an Escape something inside took (a menu, a note), nor one for a dialog over the popup.
        if (e.key === "Escape" && isModalOpen() && !e.defaultPrevented && !dialogOnTop()) {
            e.preventDefault(); // this Escape was the popup's: not also the page's (Edit mode, a selection)
            closeModal();
        }
        if ((e.key !== "ArrowLeft" && e.key !== "ArrowRight") || !isModalOpen()) return;
        if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
        if (e.target instanceof Element && e.target.closest("input, textarea, select, [contenteditable]")) return;
        e.preventDefault();
        step(e.key === "ArrowRight" ? 1 : -1);
    });

    // Only the book last asked for goes in: an earlier one still in flight
    // (a quick run of arrow presses) is dropped.
    document.addEventListener("htmx:before:swap", (e) => {
        const ctx = (e as HtmxCtxEvent).detail?.ctx;
        if (!ctx || ctx.target !== bodyEl()) return;
        if (loadingUrl === null || !samePath(ctx.request?.action ?? "", loadingUrl)) e.preventDefault();
        else freshSwap = true;
    });
    document.addEventListener("htmx:finally:request", (e) => {
        const ctx = (e as HtmxCtxEvent).detail?.ctx;
        if (!ctx || ctx.target !== bodyEl() || loadingUrl === null) return;
        if (!samePath(ctx.request?.action ?? "", loadingUrl)) return;
        // Replaced by a newer request (hx-sync above), maybe for the same
        // book: that one answers. A timeout is a failure like any other.
        const signal = ctx.request?.signal;
        if (signal?.aborted && signal.reason !== "timeout") return;
        if (ctx.status !== "swapped" || (ctx.response?.status ?? 0) >= 400) {
            const status = ctx.response?.status;
            showFailed(shownUuid, isUnreachable(status ? { status } : null), status || undefined);
        }
        doneLoading();
    });

    // Back from another page (the reader) out of the bfcache: a book that
    // was still loading when the page was frozen may never answer now.
    window.addEventListener("pageshow", (e) => {
        if (e.persisted && loadingUrl !== null && shownUuid && isModalOpen()) loadBook(shownUuid);
    });

    return true;
}

/**
 * One-time modal setup. Safe to call more than once.
 * Expects #book-modal (overlay containing content) and #modal-body.
 * Close buttons: .modal-close or [data-modal-close].
 */
export function setupModal(): void {
    if (!ensureModalSetup()) return;

    // Deep link on initial load
    if (hashUuid()) {
        openedViaNav = false;
        syncFromHash();
    }
}

/** Set up the modal and htmx preloading for a container of book cards. */
export function setupBookClickHandlers(container: Element): void {
    setupModal();
    if (typeof htmx !== "undefined") htmx.process(container); // Allow hx-preload
}
