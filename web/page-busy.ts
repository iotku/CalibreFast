/**
 * Whether the pages open in this browser are loading something the reader
 * is waiting for: covers on screen, a book's popup, the next page of the
 * grid, a book opening in the reader. Book downloads in the background
 * (book-sync.ts) hold off while they are, and go on once all is quiet, in
 * this tab or another (a busy page says so in localStorage).
 *
 * A library page watches itself (watchPage); the readers say when they're
 * loading their book (holdBackgroundDownloads).
 */

const KEY = "cf-page-busy";
/** A busy page says so this often; the word lasts BUSY_MS. */
const BEAT_MS = 500;
const BUSY_MS = 1500;
/** Requests and popups that never say they're done stop counting after this long. */
const GIVE_UP_MS = 30_000;

let saidAt = 0;
function sayBusy(): void {
    if (Date.now() - saidAt < BEAT_MS) return;
    saidAt = Date.now();
    try {
        localStorage.setItem(KEY, String(saidAt + BUSY_MS));
    } catch {
        /* storage blocked: this tab's own downloads still see it (busyHere) */
    }
}

/** Another page (or this one) said it's busy, recently. */
function saidBusy(): boolean {
    try {
        return Number(localStorage.getItem(KEY) ?? 0) > Date.now();
    } catch {
        return false;
    }
}

/**
 * Hold background book downloads, in every tab, until release is called
 * (a reader loading its book). Returns release.
 */
export function holdBackgroundDownloads(): () => void {
    sayBusy();
    const beat = setInterval(sayBusy, BEAT_MS);
    const stop = setTimeout(() => clearInterval(beat), 10 * 60_000); // a release never called
    return () => {
        clearInterval(beat);
        clearTimeout(stop);
    };
}

/* ------------------------------------------------------------------ */
/* A library page watching itself                                     */
/* ------------------------------------------------------------------ */

/** Requests in flight (fetch and htmx), with when each started. */
const inFlight = new Map<number, number>();
let nextId = 0;
const begin = (): number => {
    inFlight.set(++nextId, Date.now());
    return nextId;
};
const end = (id: number): void => void inFlight.delete(id);

/** fetch as it was, for the downloads' own requests (they don't make the page busy). */
export let quietFetch: typeof fetch = (...args) => fetch(...args);

/** When each cover still loading was first seen loading: one that never finishes stops counting after GIVE_UP_MS. */
const loadingSince = new WeakMap<HTMLImageElement, { src: string; at: number }>();

/** Covers on screen or about to be (a screen above or below) still loading. */
function coversLoading(): boolean {
    const h = window.innerHeight;
    const now = Date.now();
    let loading = false;
    for (const img of Array.from(document.images)) {
        if (img.complete) continue;
        const r = img.getBoundingClientRect();
        if (!r.width || r.bottom <= -h || r.top >= 2 * h) continue;
        // A new src starts its own wait.
        let seen = loadingSince.get(img);
        if (!seen || seen.src !== img.currentSrc + img.src) {
            seen = { src: img.currentSrc + img.src, at: now };
            loadingSince.set(img, seen);
        }
        if (now - seen.at <= GIVE_UP_MS) loading = true;
    }
    return loading;
}

/** This page is loading something the reader waits for (a hidden page isn't: nobody's waiting). */
function busyHere(): boolean {
    if (!watching || typeof document === "undefined" || document.visibilityState === "hidden") return false;
    const now = Date.now();
    for (const [id, at] of inFlight) if (now - at > GIVE_UP_MS) inFlight.delete(id);
    return document.readyState !== "complete" || inFlight.size > 0 || coversLoading();
}

/** This page or another is busy: background downloads wait. */
export function pageBusy(): boolean {
    return busyHere() || saidBusy();
}

let watching = false;
let watchTimer: ReturnType<typeof setInterval> | null = null;
let originalFetch: typeof fetch | null = null;

/**
 * Watch this page's own loading (book-sync.ts calls it on library pages):
 * its fetches, htmx's among them (the book popup, the grid's next page), and
 * covers near the screen. While any are going, other tabs are told too.
 */
export function watchPage(): void {
    if (watching) return;
    watching = true;
    originalFetch = window.fetch;
    const original = originalFetch.bind(window);
    quietFetch = original;
    window.fetch = (...args: Parameters<typeof fetch>): Promise<Response> => {
        const id = begin();
        return original(...args).finally(() => end(id));
    };
    // htmx (4) requests go through window.fetch, looked up on each request,
    // so the wrapper above counts them too: each its own, however many one
    // element sends at once.
    watchTimer = setInterval(() => {
        if (busyHere()) sayBusy();
    }, BEAT_MS);
}

/** Stop watching page activity and clear the heartbeat timer (used by tests). */
export function unwatchPage(): void {
    if (!watching) return;
    watching = false;
    if (watchTimer !== null) {
        clearInterval(watchTimer);
        watchTimer = null;
    }
    if (originalFetch !== null && typeof window !== "undefined") {
        window.fetch = originalFetch;
    }
    originalFetch = null;
    quietFetch = (...args) => fetch(...args);
    inFlight.clear();
}

const sleep = (ms: number): Promise<void> => new Promise((r) => setTimeout(r, ms));

/** Quiet this long before a download starts or goes on. */
const QUIET_MS = 1000;

/**
 * Resolve once every page has been quiet for QUIET_MS, or stop() says to
 * give up waiting (downloads paused).
 */
export async function untilQuiet(stop: () => boolean = () => false): Promise<void> {
    let since = 0;
    for (;;) {
        if (stop()) return;
        if (pageBusy()) since = 0;
        else if (!since) since = Date.now();
        else if (Date.now() - since >= QUIET_MS) return;
        await sleep(250);
    }
}
