/**
 * Pure cache refresh & pruning helper for the service worker's activate
 * handler (web/sw.ts). Extracted so it can be unit-tested directly.
 */

export interface CacheLike {
    keys(): Promise<readonly Request[]>;
    put(req: RequestInfo | URL, res: Response): Promise<void>;
    delete(req: RequestInfo | URL): Promise<boolean>;
}

export interface PageCacheLike {
    match(req: RequestInfo | URL, options?: CacheQueryOptions): Promise<Response | undefined>;
    put(req: RequestInfo | URL, res: Response): Promise<void>;
}

/** Canonical cache key for a book's popup fragment (/book/get/{uuid}). */
export function bookPopupCacheKey(uuid: string): string {
    return `/book/get/${encodeURIComponent(uuid)}`;
}

export interface EnsureBookPagesDeps {
    pages: PageCacheLike;
    uuid: string;
    format?: string | null;
    fetchPage: (url: string, init: RequestInit) => Promise<Response>;
}

/**
 * Ensures both a kept book's reader page and its /book/get/{uuid} popup
 * fragment (metadata) are cached in cf-pages. Returns true only when both
 * are confirmed present in the cache.
 */
export async function ensureBookPagesCached({ pages, uuid, format, fetchPage }: EnsureBookPagesDeps): Promise<boolean> {
    const ensure = async (key: string, init: RequestInit, matchOpts?: CacheQueryOptions): Promise<boolean> => {
        if (await pages.match(key, matchOpts)) return true;
        try {
            const res = await fetchPage(key, init);
            if (!res.ok || res.redirected) return false;
            await pages.put(key, res);
            return true;
        } catch {
            return false;
        }
    };
    const [readerOk, popupOk] = await Promise.all([
        ensure(readerCacheKeyForFormat(uuid, format), { credentials: "same-origin" }),
        ensure(bookPopupCacheKey(uuid), { credentials: "same-origin", headers: { "HX-Request": "true" } }, { ignoreVary: true }),
    ]);
    return readerOk && popupOk;
}

/** Canonical cache key for a reader page navigation (/read, /read-pdf, /read-comic). */
export function readerCacheKey(path: string, uuid: string, format?: string | null): string {
    const id = encodeURIComponent(uuid);
    if (path === "/read-comic") {
        const f = format === "cbr" ? "cbr" : "cbz";
        return `/read-comic?uuid=${id}&format=${f}`;
    }
    return `${path}?uuid=${id}`;
}

/** Canonical cache key for a kept book format ("epub" | "pdf" | "cbz" | "cbr"). */
export function readerCacheKeyForFormat(uuid: string, format?: string | null): string {
    if (format === "pdf") return readerCacheKey("/read-pdf", uuid);
    if (format === "cbz" || format === "cbr") return readerCacheKey("/read-comic", uuid, format);
    return readerCacheKey("/read", uuid);
}

export interface RefreshAndPruneDeps {
    pages: CacheLike;
    statics: CacheLike;
    readerPaths: ReadonlySet<string>;
    assets: readonly string[];
    fetchPage: (url: string, init: RequestInit) => Promise<Response>;
}

/**
 * Refreshes every kept reader page against the server (so its HTML points at
 * the new build's scripts), then drops old hashed scripts from cf-static.
 *
 * If ANY kept reader page fails to refresh (offline, 502-504 or Cloudflare
 * 520-530 during an outage, 401/302 redirect), pruning is skipped so kept
 * reader pages never end up referencing deleted scripts.
 */
export async function refreshAndPruneCaches({ pages, statics, readerPaths, assets, fetchPage }: RefreshAndPruneDeps): Promise<{ pruned: boolean }> {
    for (const req of await pages.keys()) {
        if (!readerPaths.has(new URL(req.url).pathname)) continue;
        let res: Response;
        try {
            res = await fetchPage(req.url, { credentials: "same-origin", cache: "no-cache" });
        } catch {
            return { pruned: false };
        }
        if (!res.ok || res.redirected) {
            return { pruned: false };
        }
        await pages.put(req, res);
    }

    const keep = new Set(assets);
    // A library's other files (pdf.js's fonts…) stay while its version is in use.
    const vendorDir = (path: string): string | null => /^\/static\/vendor\/[^/]+\//.exec(path)?.[0] ?? null;
    const libs = new Set(assets.map(vendorDir).filter((d): d is string => d !== null));
    for (const req of await statics.keys()) {
        const path = new URL(req.url).pathname;
        const dir = vendorDir(path);
        if (!keep.has(path) && !(dir && libs.has(dir))) await statics.delete(req);
    }
    return { pruned: true };
}
