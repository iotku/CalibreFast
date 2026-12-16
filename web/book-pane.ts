/**
 * The details pane beside the list view (templates/book-list.html), on
 * every page of books (templates/book-view.html):
 * the book's details and what can be done with it (/book/get/{uuid}?view=pane,
 * book.html laid out narrow with a small cover, swapped in by htmx), for
 * the row selected in the list (book-list.ts). Only in the list view and
 * on a wide screen (1200px and up); elsewhere a row opens the popup.
 *
 * The user's controls (favorite, status, shelves) and the read links load
 * into it on their own (user.ts and read-link.ts watch the whole page).
 * It doesn't touch the URL: opening the full popup (a second click on the
 * row, Enter, or the pane's cover) does.
 *
 * The chevron above the list (.pane-toggle) shows and hides it. Closing it
 * is a cookie (main.go paneClosedCookie), so the page is drawn without it
 * from the start.
 */

import { el, maybeId, safeUrl } from "./dom.js";
import { prefetchControls } from "./user.js";
import "./htmx-security.js"; // htmx swaps under Trusted Types

const PANE_COOKIE = "cf-pane-closed"; // main.go paneClosedCookie
const WIDE = window.matchMedia("(min-width: 1200px)");
/** A held arrow key: only the row it stops on is fetched. */
const SETTLE_MS = 120;

const pane = maybeId("book-pane");
const body = maybeId("book-pane-body");

let shown: string | null = null; // the book in the pane, or on its way
let timer: ReturnType<typeof setTimeout> | undefined;

/** Whether a row shows its book here (rather than opening the popup): not while a category page's Manage sidebar has its place (book-pane.css). */
export function paneActive(): boolean {
    return (
        !!pane &&
        WIDE.matches &&
        document.body.classList.contains("view-list") &&
        document.body.classList.contains("pane-open") &&
        maybeId("manage-panel")?.hidden !== false
    );
}

/** Show this book in the pane, once the selection settles. */
export function showInPane(uuid: string): void {
    if (!body || uuid === shown) return;
    shown = uuid;
    clearTimeout(timer);
    pane?.classList.add("is-loading");
    timer = setTimeout(() => load(uuid), SETTLE_MS);
}

/**
 * A list entry that isn't a library book (book-list.ts entryOf: a
 * placeholder, a shelf's whole series): what it is, its name, and a link
 * to its page, in place of a book's details. key: the row's uuid.
 */
export function showEntryInPane(key: string, entry: { kind: string; title: string; href: string }): void {
    if (!body || `entry:${key}` === shown) return;
    shown = `entry:${key}`;
    clearTimeout(timer);
    pane?.classList.remove("is-loading");
    body.replaceChildren(
        el(
            "div",
            { className: "book-pane-entry" },
            el("p", { className: "book-pane-entry-kind" }, entry.kind),
            el("h2", { className: "book-pane-entry-title" }, entry.title || "Untitled"),
            el("a", { className: "btn-standard", href: safeUrl(entry.href) }, "Open its page"),
        ),
    );
    body.scrollTop = 0;
}

const paneUrl = (uuid: string): string => `/book/get/${encodeURIComponent(uuid)}`;

/** How long a prefetched pane is used: like the popup's (modal.ts). */
const PREFETCH_TTL_MS = 30_000;
const prefetched = new Map<string, { res: Promise<Response>; expires: number }>();

/**
 * Fetch a book's pane ahead of time, with its controls: the row under the
 * pointer, and the rows either side of the selection (book-list.ts), so
 * a click or an arrow key shows it at once.
 */
export function prefetchPane(uuid: string): void {
    if (!pane || uuid === shown) return;
    const now = Date.now();
    for (const [k, v] of prefetched) if (v.expires <= now) prefetched.delete(k);
    if (prefetched.has(uuid)) return;
    const res = fetch(`${paneUrl(uuid)}?view=pane`, {
        headers: { "HX-Request": "true", "HX-Request-Type": "partial" },
        credentials: "same-origin",
    }).then((r) => {
        if (!r.ok) throw new Error(`${r.status}`);
        return r;
    });
    res.catch(() => prefetched.delete(uuid));
    prefetched.set(uuid, { res, expires: now + PREFETCH_TTL_MS });
    prefetchControls(uuid);
}

/** A fresh prefetched pane, used once. */
function takePrefetch(uuid: string): Promise<Response> | null {
    const hit = prefetched.get(uuid);
    prefetched.delete(uuid);
    return hit && hit.expires > Date.now() ? hit.res : null;
}

function load(uuid: string): void {
    if (!body || typeof htmx === "undefined" || uuid !== shown) return;
    const hit = takePrefetch(uuid);
    // htmx queues requests per source and drops any past the one waiting
    // (modal.ts loadBook): the book asked for last replaces one in flight.
    body.setAttribute("hx-sync", "replace");
    htmx.ajax("GET", `${paneUrl(uuid)}?view=pane`, {
        source: body,
        target: "#book-pane-body",
        swap: "innerHTML",
        ...(hit ? { fetch: () => hit } : {}),
    })
        .then(() => {
            if (uuid !== shown) return;
            pane?.classList.remove("is-loading");
            body.scrollTop = 0;
        })
        .catch(() => {
            if (uuid === shown) pane?.classList.remove("is-loading");
        });
}

/** The chevron: its state, and what it says it does. */
function paintToggles(open: boolean): void {
    const label = open ? "Hide details" : "Show details";
    for (const b of document.querySelectorAll<HTMLButtonElement>(".pane-toggle")) {
        b.setAttribute("aria-pressed", String(open));
        b.setAttribute("aria-label", label);
        b.title = label;
    }
}

function setOpen(open: boolean): void {
    const wasToggle = document.activeElement instanceof Element && document.activeElement.classList.contains("pane-toggle");
    document.body.classList.toggle("pane-open", open);
    document.cookie = open ? `${PANE_COOKIE}=; Path=/; Max-Age=0; SameSite=Lax` : `${PANE_COOKIE}=1; Path=/; Max-Age=31536000; SameSite=Lax`;
    paintToggles(open);
    if (wasToggle) {
        const next = document.querySelector<HTMLButtonElement>(open ? ".book-pane > .pane-toggle" : ".page-head .pane-toggle");
        next?.focus();
    }
    if (open) {
        shown = null; // whatever's selected, again
        document.dispatchEvent(new Event("cf:pane-ready"));
    }
}

/** The book's popup, as Enter opens it: through its row's link, if the row is on the page; else by its URL. */
function openPopup(uuid: string): void {
    const link = document.querySelector<HTMLAnchorElement>(`.book-row[data-uuid="${CSS.escape(uuid)}"] .book-link`);
    if (link) link.click();
    else window.location.hash = `#book/${encodeURIComponent(uuid)}`;
}

/** htmx 4's request events carry the request's context. */
type HtmxCtxEvent = CustomEvent<{ ctx?: { target?: Element | null; title?: string; request?: { action?: string } } }>;

/**
 * The band at the pane's top, holding its toggle and the book's top row
 * (book-pane.css), reaches
 * down to the bottom edge of the list's sticky heading, so the book starts
 * level with the list's first row. The heading rises a little as the page
 * scrolls, until the top bar holds it; the band follows it. On a category
 * page the column heads come lower, under the page's header, until the
 * page scrolls them up under its name: the band reaches where they're
 * held, not further.
 */
let bandPx = -1;
let togglePx = -1;
let bandFrame = 0;
/** The chevron's height: as tall as the view switch beside it (book-pane.css). */
const TOGGLE_PX = 32;
function sizeBand(head: HTMLElement): void {
    bandFrame = 0;
    if (!pane) return;
    const paneTop = parseFloat(getComputedStyle(pane).top) || 0;
    // The open pane's chevron sits level with the closed one, centred on the
    // heading's first row, so it stays under the pointer as it's clicked.
    const row = head.querySelector<HTMLElement>(".page-head-row");
    if (row) {
        const r = row.getBoundingClientRect();
        const top = Math.max(0, Math.round(r.top + r.height / 2 - TOGGLE_PX / 2 - paneTop));
        if (top !== togglePx) {
            togglePx = top;
            pane.style.setProperty("--pane-toggle-top", `${top}px`);
        }
    }
    const listHead = document.body.classList.contains("list-flow") ? document.querySelector<HTMLElement>(".book-list-head") : null;
    const bottom = head.getBoundingClientRect().bottom + (listHead?.offsetHeight ?? 0);
    const band = Math.round(bottom - paneTop);
    if (band <= 0 || band === bandPx) return;
    bandPx = band;
    pane.style.setProperty("--pane-band", `${band}px`);
}

if (pane) {
    const head = document.querySelector<HTMLElement>(".page-head");
    if (head) {
        const queue = (): void => {
            if (!bandFrame) bandFrame = requestAnimationFrame(() => sizeBand(head));
        };
        new ResizeObserver(queue).observe(head);
        window.addEventListener("resize", queue);
        window.addEventListener("scroll", queue, { passive: true });
    }
    // The fragment carries the book's <title>, which htmx would make the
    // tab's: the page keeps its own. And only the book last asked for goes
    // in, not one a quicker arrow press already passed.
    document.addEventListener("htmx:before:swap", (e) => {
        const ctx = (e as HtmxCtxEvent).detail?.ctx;
        if (!ctx || ctx.target !== body) return;
        ctx.title = "";
        const action = new URL(ctx.request?.action ?? "", location.href).pathname;
        if (!shown || action !== paneUrl(shown)) e.preventDefault();
    });
    // The pane's small cover opens the popup.
    body?.addEventListener("click", (e) => {
        if (!shown || e.ctrlKey || e.metaKey || e.shiftKey || e.button !== 0) return;
        if (!(e.target instanceof Element) || !e.target.closest("[data-pane-open]")) return;
        e.preventDefault();
        openPopup(shown);
    });
    paintToggles(document.body.classList.contains("pane-open"));
    for (const b of document.querySelectorAll<HTMLButtonElement>(".pane-toggle")) {
        b.addEventListener("click", () => setOpen(!document.body.classList.contains("pane-open")));
    }
}
