/**
 * The details pane beside All books' list view (templates/book-list.html):
 * the book popup's content (/book/get/{uuid}, the same server-rendered
 * fragment, swapped in by htmx as the popup's is) in a narrow column, for
 * the row selected in the list (book-list.ts). Only in the list view and
 * on a wide screen (1200px and up); elsewhere a row opens the popup.
 *
 * The user's controls (favorite, status, shelves) and the read links load
 * into it on their own (user.ts and read-link.ts watch the whole page).
 * It doesn't touch the URL: opening the full popup (Open, Enter) does.
 *
 * Closing it is a cookie (main.go paneClosedCookie), so the page is drawn
 * without it from the start; the list's own button brings it back.
 */

import { maybeId } from "./dom.js";
import "./htmx-security.js"; // htmx swaps under Trusted Types

const PANE_COOKIE = "cf-pane-closed"; // main.go paneClosedCookie
const WIDE = window.matchMedia("(min-width: 1200px)");
/** A held arrow key: only the row it stops on is fetched. */
const SETTLE_MS = 120;

const pane = maybeId("book-pane");
const body = maybeId("book-pane-body");
const expand = pane?.querySelector<HTMLButtonElement>(".book-pane-expand") ?? null;

let shown: string | null = null; // the book in the pane, or on its way
let timer: ReturnType<typeof setTimeout> | undefined;

/** Whether a row shows its book here (rather than opening the popup). */
export function paneActive(): boolean {
    return !!pane && WIDE.matches && document.body.classList.contains("view-list") && document.body.classList.contains("pane-open");
}

/** Show this book in the pane, once the selection settles. */
export function showInPane(uuid: string, title: string): void {
    if (!body || uuid === shown) return;
    shown = uuid;
    if (expand) {
        expand.disabled = false;
        expand.title = `Open “${title}”`;
    }
    clearTimeout(timer);
    pane?.classList.add("is-loading");
    timer = setTimeout(() => load(uuid), SETTLE_MS);
}

function load(uuid: string): void {
    if (!body || typeof htmx === "undefined" || uuid !== shown) return;
    const url = `/book/get/${encodeURIComponent(uuid)}`;
    htmx.ajax("GET", url, { target: "#book-pane-body", swap: "innerHTML" })
        .then(() => {
            if (uuid !== shown) return;
            pane?.classList.remove("is-loading");
            body.scrollTop = 0;
        })
        .catch(() => {
            if (uuid === shown) pane?.classList.remove("is-loading");
        });
}

function setOpen(open: boolean): void {
    document.body.classList.toggle("pane-open", open);
    document.cookie = open ? `${PANE_COOKIE}=; Path=/; Max-Age=0; SameSite=Lax` : `${PANE_COOKIE}=1; Path=/; Max-Age=31536000; SameSite=Lax`;
    for (const b of document.querySelectorAll<HTMLButtonElement>(".pane-toggle")) b.setAttribute("aria-pressed", String(open));
    if (open) {
        shown = null; // whatever's selected, again
        document.dispatchEvent(new Event("cf:pane-ready"));
    }
}

/** htmx 4's request events carry the request's context. */
type HtmxCtxEvent = CustomEvent<{ ctx?: { target?: Element | null; title?: string; request?: { action?: string } } }>;

if (pane) {
    // The fragment carries the book's <title>, which htmx would make the
    // tab's: the page stays "All books". And only the book last asked for goes
    // in, not one a quicker arrow press already passed.
    document.addEventListener("htmx:before:swap", (e) => {
        const ctx = (e as HtmxCtxEvent).detail?.ctx;
        if (!ctx || ctx.target !== body) return;
        ctx.title = "";
        const action = new URL(ctx.request?.action ?? "", location.href).pathname;
        if (!shown || action !== `/book/get/${encodeURIComponent(shown)}`) e.preventDefault();
    });
    pane.querySelector(".book-pane-close")?.addEventListener("click", () => setOpen(false));
    // The book's popup, as Enter opens it: through its row's link, if the
    // row is on the page; else by its URL.
    expand?.addEventListener("click", () => {
        if (!shown) return;
        const link = document.querySelector<HTMLAnchorElement>(`.book-row[data-uuid="${CSS.escape(shown)}"] .book-link`);
        if (link) link.click();
        else window.location.hash = `#book/${encodeURIComponent(shown)}`;
    });
    // The Details button above the list: shows or hides the pane.
    for (const b of document.querySelectorAll<HTMLButtonElement>(".pane-toggle")) {
        b.setAttribute("aria-pressed", String(document.body.classList.contains("pane-open")));
        b.addEventListener("click", () => setOpen(!document.body.classList.contains("pane-open")));
    }
}
