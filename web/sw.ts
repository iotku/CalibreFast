/**
 * The service worker (served at /sw.js, scope /; registered by nav.ts and the
 * EPUB reader, only where browsers allow it: HTTPS or localhost).
 *
 * It lets books kept in this browser (book-cache.ts) be read with no server:
 *   - scripts and styles (/static/…) come from its cache: their URLs change
 *     with their content, so a cached copy is never stale. The current
 *     build's are fetched when it installs (CF_ASSETS, written by the server
 *     in front of this script).
 *   - the readers' pages for a book (EPUB and PDF) are kept once opened, or
 *     once the book is kept (a download ahead of time: a "keep" message from
 *     retention.ts), and used when the server can't be reached. Pages for books no longer kept
 *     are dropped (messages from book-cache.ts).
 *   - a kept book's popup (its /book/get fragment, as the modal asks for
 *     it) is kept with its reader page, and used when the server can't be
 *     reached, so the book still opens from the grid offline. Its cover
 *     thumbnail comes from the covers offline-books.ts keeps ("cf-covers"),
 *     under /offline-cover/ (covers otherwise pass this worker by).
 *     Dropped once no file of the book is kept ("evict-book").
 *   - files pdf.js fetches when a PDF needs them (fonts, image decoders,
 *     under /static/vendor/) are kept once fetched, like the scripts.
 *   - any other page, when the server can't be reached (or a proxy/tunnel in
 *     front says it's down: 502-504, or Cloudflare 520-530 such as 530 /
 *     Error 1033), is the offline page
 *     (/offline, web/offline.ts): the Reading list, with the books kept here
 *     to read. It loads the real page once the server is back. That's also
 *     what the installed app (/manifest.webmanifest) opens on with no
 *     connection.
 * Nothing else is cached: API calls go to the network, and the readers keep
 * their own copies of positions, bookmarks and notes.
 *
 * System notifications (webpush.go, push.ts), on devices where the user turned
 * them on: a push carries nothing, so on one this asks the server for the
 * user's unseen notifications and shows those it hasn't shown yet. A click
 * opens the notification's page in the app.
 */

import { noticeCover, noticeText, type Notice } from "./notice-text.js";
import { isServerDownStatus } from "./server-status.js";
import { bookPopupCacheKey, ensureBookPagesCached, readerCacheKey, readerCacheKeyForFormat, refreshAndPruneCaches } from "./sw-cache.js";

// Minimal service worker types (the DOM library doesn't have them).
interface ExtendableEvent extends Event {
    waitUntil(p: Promise<unknown>): void;
}
interface FetchEvent extends ExtendableEvent {
    request: Request;
    respondWith(r: Response | Promise<Response>): void;
}
// Chrome 123+: requests matching a route skip this worker altogether.
interface InstallEvent extends ExtendableEvent {
    addRoutes?(rules: { condition: { urlPattern: string }; source: "network" }[]): Promise<void>;
}
interface ExtendableMessageEvent extends ExtendableEvent {
    data: unknown;
    /** The sending client's origin. */
    origin: string;
}
interface SWScope {
    CF_ASSETS?: string[];
    skipWaiting(): Promise<void>;
    clients: {
        claim(): Promise<void>;
        matchAll(o: { type: "window"; includeUncontrolled: boolean }): Promise<SWClient[]>;
        openWindow(url: string): Promise<SWClient | null>;
    };
    registration: {
        scope: string;
        showNotification(title: string, o: NotificationOptions): Promise<void>;
        pushManager: PushManager;
    };
    addEventListener(type: "install", fn: (e: InstallEvent) => void): void;
    addEventListener(type: "activate", fn: (e: ExtendableEvent) => void): void;
    addEventListener(type: "fetch", fn: (e: FetchEvent) => void): void;
    addEventListener(type: "message", fn: (e: ExtendableMessageEvent) => void): void;
    addEventListener(type: "push", fn: (e: ExtendableEvent) => void): void;
    addEventListener(type: "notificationclick", fn: (e: NotificationEvent) => void): void;
    addEventListener(type: "pushsubscriptionchange", fn: (e: PushSubscriptionChangeEvent) => void): void;
}
interface NotificationEvent extends ExtendableEvent {
    notification: Notification;
}
interface PushSubscriptionChangeEvent extends ExtendableEvent {
    oldSubscription?: PushSubscription | null;
    newSubscription?: PushSubscription | null;
}
interface SWClient {
    url: string;
    focus(): Promise<SWClient>;
    navigate(url: string): Promise<SWClient | null>;
}
const sw = self as unknown as SWScope;

const STATIC = "cf-static";
const PAGES = "cf-pages";
const OFFLINE = "/offline";
const COVERS = "cf-covers"; // offline-books.ts
/** A book's popup (book.go): the fragment the modal fetches. */
const BOOK = "/book/get/";
/** Its cover thumbnail, from COVERS, in a popup served from the cache. */
const OFFLINE_COVER = "/offline-cover/";

const assets = (): string[] => sw.CF_ASSETS ?? [];

/**
 * What this worker never handles, sent straight to the browser's own cache
 * and the network. Without these routes every cover on a page wakes the
 * worker first (starting it, if it was idle) only to be passed on, which
 * delays covers the browser already has.
 */
const BYPASS = ["/cover-thumb/*", "/cover/*", "/pages/*", "/api/*"];

sw.addEventListener("install", (e) => {
    if (e.addRoutes) {
        e.waitUntil(
            e.addRoutes(BYPASS.map((p) => ({ condition: { urlPattern: p }, source: "network" }))).catch(() => {
                /* routes not supported: the fetch handler passes them on as before */
            }),
        );
    }
    e.waitUntil(
        (async () => {
            const cache = await caches.open(STATIC);
            const have = new Set((await cache.keys()).map((r) => new URL(r.url).pathname));
            await cache.addAll(assets().filter((a) => !have.has(a)));
            const pages = await caches.open(PAGES);
            await pages.add(OFFLINE);
            // Generic reader shells: so a kept book can open offline even if
            // its per-book reader page wasn't cached yet. Best-effort because
            // on a public-browse / private-read server, signed-out visitors
            // get 401/redirect and don't keep books.
            await Promise.all(
                [...READERS].map(async (path) => {
                    try {
                        const res = await fetch(path, { credentials: "same-origin", cache: "no-cache" });
                        if (res.ok && !res.redirected) await pages.put(path, res);
                    } catch {
                        /* best-effort */
                    }
                }),
            );
            await sw.skipWaiting();
        })(),
    );
});

sw.addEventListener("activate", (e) => {
    e.waitUntil(
        (async () => {
            await sw.clients.claim();
            // Kept reader pages name the old build's scripts: fetch them again
            // (we're online, having just updated), then drop scripts no page uses.
            // If any kept page fails to refresh (502/503/504 or Cloudflare
            // 520-530 during an outage, 401, redirect, or offline), keep the
            // old scripts intact so kept pages never point at 404 bundles.
            await refreshAndPruneCaches({
                pages: await caches.open(PAGES),
                statics: await caches.open(STATIC),
                readerPaths: READERS,
                assets: assets(),
                fetchPage: (url, init) => fetch(url, init),
            });
        })(),
    );
});

sw.addEventListener("message", (e) => {
    // Only this site's own pages may ask. Browsers already deliver a worker
    // only its own origin's messages; this says so and doesn't rely on it.
    if (e.origin !== location.origin) return;
    const msg = e.data as { type?: string; uuid?: string; format?: string } | null;
    if (msg?.type === "keep" && msg.uuid) {
        e.waitUntil(
            caches.open(PAGES).then((pages) =>
                ensureBookPagesCached({
                    pages,
                    uuid: msg.uuid ?? "",
                    format: msg.format,
                    fetchPage: (url, init) => fetch(url, init),
                }),
            ),
        );
    } else if (msg?.type === "evict-book" && msg.uuid) {
        e.waitUntil(caches.open(PAGES).then((c) => c.delete(bookPopupCacheKey(msg.uuid ?? ""), { ignoreVary: true })));
    } else if (msg?.type === "evict" && msg.uuid) {
        e.waitUntil(caches.open(PAGES).then((c) => c.delete(readerCacheKeyForFormat(msg.uuid ?? "", msg.format))));
    } else if (msg?.type === "clear-books") {
        e.waitUntil(
            caches.open(PAGES).then(async (c) => {
                for (const req of await c.keys()) {
                    const path = new URL(req.url).pathname;
                    if (READERS.has(path) || path.startsWith(BOOK)) await c.delete(req, { ignoreVary: true });
                }
            }),
        );
    }
});

/** The readers' pages: EPUB, PDF, comics. */
const READERS = new Set(["/read", "/read-pdf", "/read-comic"]);

sw.addEventListener("fetch", (e) => {
    const req = e.request;
    if (req.method !== "GET") return;
    const url = new URL(req.url);
    if (url.origin !== location.origin) return;

    // epub.js's book root (web/epub-open.ts) is never a real address.
    if (url.pathname.startsWith("/epub-virtual/")) {
        e.respondWith(new Response("", { status: 404 }));
        return;
    }
    if (url.pathname.startsWith("/static/")) {
        e.respondWith(cacheFirst(req));
        return;
    }
    if (url.pathname.startsWith(OFFLINE_COVER)) {
        e.respondWith(offlineCover(url.pathname.slice(OFFLINE_COVER.length)));
        return;
    }
    if (url.pathname.startsWith(BOOK) && req.mode !== "navigate" && req.headers.get("HX-Request")) {
        e.respondWith(bookPopup(req, url.pathname));
        return;
    }
    if (req.mode !== "navigate") return;
    // Signing in needs the server, and the browser's own request: one made
    // here has the web view's user agent, not the Fire TV app's, and the
    // server would show the TV a password form instead of a code (pair.go).
    if (url.pathname === "/login" || url.pathname === "/pair") return;
    // A preview (web/reader-preview.ts) isn't kept: the book isn't either.
    if (READERS.has(url.pathname) && url.searchParams.get("uuid") && !url.searchParams.get("preview")) {
        e.respondWith(readerPage(req, readerCacheKey(url.pathname, url.searchParams.get("uuid") ?? "", url.searchParams.get("format"))));
        return;
    }
    e.respondWith(page(req));
});

/** A gateway or tunnel's answer for a server that's down (502–504, or Cloudflare 520–530 such as 530 / Error 1033). */
const serverDown = (res: Response): boolean => isServerDownStatus(res.status);

/** Any other page: from the server, else the offline page. */
async function page(req: Request): Promise<Response> {
    try {
        const res = await fetch(req);
        if (!serverDown(res)) return res;
        return (await caches.match(OFFLINE)) ?? res;
    } catch {
        return (await caches.match(OFFLINE)) ?? Response.error();
    }
}

async function cacheFirst(req: Request): Promise<Response> {
    const hit = await caches.match(req);
    if (hit) return hit;
    const res = await fetch(req);
    if (res.ok) {
        const copy = res.clone();
        void caches.open(STATIC).then((c) => c.put(req, copy));
    }
    return res;
}

/** The reader: from the server (kept when it's a book page), else the kept copy or generic shell. */
async function readerPage(req: Request, key: string): Promise<Response> {
    const kept = async (): Promise<Response | undefined> =>
        (await caches.match(key)) ?? (await caches.match(new URL(req.url).pathname)) ?? (await caches.match(OFFLINE));
    try {
        const res = await fetch(req);
        if (res.ok && !res.redirected) {
            const copy = res.clone();
            void caches.open(PAGES).then((c) => c.put(key, copy));
        }
        if (serverDown(res)) return (await kept()) ?? res;
        return res;
    } catch {
        return (await kept()) ?? Response.error();
    }
}

/**
 * A book's popup: from the server (the kept copy updated, if there is one),
 * else the kept copy, its cover thumbnail pointed at the kept cover. A book
 * that isn't kept fails as before, and the modal offers the offline page.
 */
async function bookPopup(req: Request, key: string): Promise<Response> {
    const pages = await caches.open(PAGES);
    const kept = async (): Promise<Response | undefined> => {
        const hit = await pages.match(key, { ignoreVary: true });
        if (!hit) return undefined;
        // A fixed string of our own template (book.html), for another of ours.
        const html = (await hit.text()).replaceAll('src="/cover-thumb/', `src="${OFFLINE_COVER}`);
        return new Response(html, { headers: { "content-type": "text/html; charset=utf-8", "x-cf-offline": "1" } });
    };
    try {
        const res = await fetch(req);
        if (res.ok && !res.redirected && (await pages.match(key, { ignoreVary: true }))) {
            await pages.put(key, res.clone());
        }
        if (serverDown(res)) return (await kept()) ?? res;
        return res;
    } catch {
        return (await kept()) ?? Response.error();
    }
}

/** A kept cover thumbnail (offline-books.ts keeps them by /cover-thumb/ path). */
async function offlineCover(uuid: string): Promise<Response> {
    const hit = await (await caches.open(COVERS)).match(`/cover-thumb/${uuid}`);
    return hit ?? new Response("", { status: 404 });
}

// --- System notifications -------------------------------------------------

const PUSH_STATE = "cf-push";
const PUSH_SHOWN = "/__cf-push-shown"; // the newest notification id shown
const PUSH_MAX = 3; // more than this: one "N new notifications"

async function lastShown(): Promise<number> {
    const hit = await (await caches.open(PUSH_STATE)).match(PUSH_SHOWN);
    return hit ? Number(await hit.text()) || 0 : 0;
}

async function setLastShown(id: number): Promise<void> {
    await (await caches.open(PUSH_STATE)).put(PUSH_SHOWN, new Response(String(id)));
}

/** A same-site path, or "/me/notifications". */
function localHref(href: unknown): string {
    return typeof href === "string" && href.startsWith("/") && !href.startsWith("//") && !href.startsWith("/\\")
        ? href
        : "/me/notifications";
}

async function showPushed(): Promise<void> {
    const res = await fetch("/api/me/notifications", { credentials: "same-origin", cache: "no-store" });
    if (!res.ok) return; // signed out on this device: nothing of theirs to show
    const all = (await res.json()) as Notice[];
    const since = await lastShown();
    const fresh = all.filter((n) => !n.seen && n.id > since).sort((a, b) => b.id - a.id);
    if (!fresh.length) return;
    const icon = "/static/icons/icon-192-v1.png";
    if (fresh.length > PUSH_MAX) {
        await sw.registration.showNotification(`${fresh.length} new notifications`, {
            body: fresh.slice(0, PUSH_MAX).map((n) => noticeText(n)[0]).join("\n"),
            tag: "cf-notifications",
            icon,
            data: { href: "/me/notifications" },
        });
    } else {
        for (const n of fresh) {
            const [headline, note] = noticeText(n);
            await sw.registration.showNotification(headline, {
                body: note,
                tag: `cf-n-${n.id}`,
                // A notice about one book shows its cover (offline-books.ts coverKey; not imported, to keep this file small).
                icon: noticeCover(n) ? `/cover-thumb/${encodeURIComponent(noticeCover(n))}` : icon,
                data: { href: localHref(n.href) },
            });
        }
    }
    await setLastShown(Math.max(since, ...fresh.map((n) => n.id)));
}

sw.addEventListener("push", (e) => {
    e.waitUntil(showPushed().catch((err: unknown) => console.warn("push:", err)));
});

sw.addEventListener("notificationclick", (e) => {
    e.notification.close();
    const href = localHref((e.notification.data as { href?: unknown } | null)?.href);
    e.waitUntil(
        (async () => {
            const wins = await sw.clients.matchAll({ type: "window", includeUncontrolled: true });
            const win = wins.find((c) => new URL(c.url).origin === location.origin);
            if (win) {
                await win.focus();
                await win.navigate(href);
            } else {
                await sw.clients.openWindow(href);
            }
        })(),
    );
});

// The push service replaced this device's subscription: tell the server.
sw.addEventListener("pushsubscriptionchange", (e) => {
    e.waitUntil(
        (async () => {
            const send = (method: string, endpoint: string) =>
                fetch("/api/me/push", {
                    method,
                    credentials: "same-origin",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({ endpoint }),
                });
            if (e.oldSubscription) await send("DELETE", e.oldSubscription.endpoint).catch(() => undefined);
            let sub = e.newSubscription ?? null;
            if (!sub) {
                const info = (await (await fetch("/api/me/push", { credentials: "same-origin" })).json()) as { enabled: boolean; key?: string };
                if (!info.enabled || !info.key) return;
                sub = await sw.registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: info.key });
            }
            await send("PUT", sub.endpoint);
        })().catch((err: unknown) => console.warn("push:", err)),
    );
});
