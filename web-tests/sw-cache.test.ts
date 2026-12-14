import { describe, expect, test } from "bun:test";
import {
    bookPopupCacheKey,
    ensureBookPagesCached,
    readerCacheKey,
    readerCacheKeyForFormat,
    refreshAndPruneCaches,
    type CacheLike,
    type PageCacheLike,
} from "../web/sw-cache.ts";

function makeMemoryCache(entries: Record<string, Response>): CacheLike & PageCacheLike & { map: Map<string, Response> } {
    const map = new Map<string, Response>(Object.entries(entries));
    const keyOf = (req: RequestInfo | URL): string => (typeof req === "string" ? req : req instanceof URL ? req.href : req.url);
    return {
        map,
        async keys() {
            return [...map.keys()].map((u) => new Request(u));
        },
        async match(req) {
            return map.get(keyOf(req));
        },
        async put(req, res) {
            map.set(keyOf(req), res);
        },
        async delete(req) {
            return map.delete(keyOf(req));
        },
    };
}

const READERS = new Set(["/read", "/read-pdf", "/read-comic"]);
const ORIGIN = "https://books.example";

describe("refreshAndPruneCaches", () => {
    test("keeps old static scripts if any cached reader page returns 502 during restart", async () => {
        const pages = makeMemoryCache({
            [`${ORIGIN}/read?uuid=book-1`]: new Response("<html>old1</html>"),
            [`${ORIGIN}/read?uuid=book-2`]: new Response("<html>old2</html>"),
        });
        const statics = makeMemoryCache({
            [`${ORIGIN}/static/dist/reader-OLD.js`]: new Response("old"),
            [`${ORIGIN}/static/dist/reader-NEW.js`]: new Response("new"),
        });

        let calls = 0;
        const result = await refreshAndPruneCaches({
            pages,
            statics,
            readerPaths: READERS,
            assets: ["/static/dist/reader-NEW.js"],
            fetchPage: async (_url, init) => {
                expect(init.cache).toBe("no-cache");
                calls++;
                if (calls === 1) return new Response("<html>new1</html>", { status: 200 });
                return new Response("bad gateway", { status: 502 });
            },
        });

        expect(result.pruned).toBe(false);
        expect(statics.map.has(`${ORIGIN}/static/dist/reader-OLD.js`)).toBe(true);
        expect(statics.map.has(`${ORIGIN}/static/dist/reader-NEW.js`)).toBe(true);
    });

    test("keeps old static scripts if a cached reader page redirects (e.g. to /login)", async () => {
        const pages = makeMemoryCache({
            [`${ORIGIN}/read?uuid=book-1`]: new Response("<html>old</html>"),
        });
        const statics = makeMemoryCache({
            [`${ORIGIN}/static/dist/reader-OLD.js`]: new Response("old"),
        });

        const redirected = new Response("<html>login</html>", { status: 200 });
        Object.defineProperty(redirected, "redirected", { value: true });

        const result = await refreshAndPruneCaches({
            pages,
            statics,
            readerPaths: READERS,
            assets: ["/static/dist/reader-NEW.js"],
            fetchPage: async () => redirected,
        });

        expect(result.pruned).toBe(false);
        expect(statics.map.has(`${ORIGIN}/static/dist/reader-OLD.js`)).toBe(true);
    });

    test("keeps old static scripts when offline (fetch throws)", async () => {
        const pages = makeMemoryCache({
            [`${ORIGIN}/read-pdf?uuid=book-1`]: new Response("<html>old</html>"),
        });
        const statics = makeMemoryCache({
            [`${ORIGIN}/static/dist/reader-pdf-OLD.js`]: new Response("old"),
        });

        const result = await refreshAndPruneCaches({
            pages,
            statics,
            readerPaths: READERS,
            assets: ["/static/dist/reader-pdf-NEW.js"],
            fetchPage: async () => {
                throw new TypeError("offline");
            },
        });

        expect(result.pruned).toBe(false);
        expect(statics.map.has(`${ORIGIN}/static/dist/reader-pdf-OLD.js`)).toBe(true);
    });

    test("prunes stale scripts and preserves current assets + active vendor dirs once all reader pages refresh", async () => {
        const pages = makeMemoryCache({
            [`${ORIGIN}/read?uuid=book-1`]: new Response("<html>old</html>"),
            [`${ORIGIN}/read-comic?uuid=comic-1&format=cbz`]: new Response("<html>old-comic</html>"),
            [`${ORIGIN}/offline`]: new Response("<html>offline</html>"),
        });
        const statics = makeMemoryCache({
            [`${ORIGIN}/static/dist/reader-OLD.js`]: new Response("old"),
            [`${ORIGIN}/static/dist/reader-NEW.js`]: new Response("new"),
            [`${ORIGIN}/static/vendor/pdfjs-dist@5.7.284/cmaps/foo.bcmap`]: new Response("cmap"),
            [`${ORIGIN}/static/vendor/pdfjs-dist@4.0.0/cmaps/old.bcmap`]: new Response("old-cmap"),
        });

        const result = await refreshAndPruneCaches({
            pages,
            statics,
            readerPaths: READERS,
            assets: ["/static/dist/reader-NEW.js", "/static/vendor/pdfjs-dist@5.7.284/build/pdf.min.mjs"],
            fetchPage: async () => new Response("<html>refreshed</html>", { status: 200 }),
        });

        expect(result.pruned).toBe(true);
        expect(await pages.map.get(`${ORIGIN}/read?uuid=book-1`)?.text()).toBe("<html>refreshed</html>");
        expect(await pages.map.get(`${ORIGIN}/read-comic?uuid=comic-1&format=cbz`)?.text()).toBe("<html>refreshed</html>");
        expect(statics.map.has(`${ORIGIN}/static/dist/reader-OLD.js`)).toBe(false);
        expect(statics.map.has(`${ORIGIN}/static/dist/reader-NEW.js`)).toBe(true);
        expect(statics.map.has(`${ORIGIN}/static/vendor/pdfjs-dist@5.7.284/cmaps/foo.bcmap`)).toBe(true);
        expect(statics.map.has(`${ORIGIN}/static/vendor/pdfjs-dist@4.0.0/cmaps/old.bcmap`)).toBe(false);
    });

    test("builds canonical reader cache keys for EPUB, PDF, CBZ, and CBR", () => {
        expect(readerCacheKey("/read", "abc")).toBe("/read?uuid=abc");
        expect(readerCacheKey("/read-pdf", "abc")).toBe("/read-pdf?uuid=abc");
        expect(readerCacheKey("/read-comic", "abc", "cbz")).toBe("/read-comic?uuid=abc&format=cbz");
        expect(readerCacheKey("/read-comic", "abc", "cbr")).toBe("/read-comic?uuid=abc&format=cbr");
        expect(readerCacheKey("/read-comic", "abc", null)).toBe("/read-comic?uuid=abc&format=cbz");

        expect(readerCacheKeyForFormat("abc", "epub")).toBe("/read?uuid=abc");
        expect(readerCacheKeyForFormat("abc", "pdf")).toBe("/read-pdf?uuid=abc");
        expect(readerCacheKeyForFormat("abc", "cbz")).toBe("/read-comic?uuid=abc&format=cbz");
        expect(readerCacheKeyForFormat("abc", "cbr")).toBe("/read-comic?uuid=abc&format=cbr");
        expect(bookPopupCacheKey("abc")).toBe("/book/get/abc");
    });

    test("keeps old static scripts if a cached reader page returns Cloudflare 530", async () => {
        const pages = makeMemoryCache({
            [`${ORIGIN}/read`]: new Response("<html>old-shell</html>"),
            [`${ORIGIN}/read?uuid=book-1`]: new Response("<html>old1</html>"),
        });
        const statics = makeMemoryCache({
            [`${ORIGIN}/static/dist/reader-OLD.js`]: new Response("old"),
            [`${ORIGIN}/static/dist/reader-NEW.js`]: new Response("new"),
        });

        const result = await refreshAndPruneCaches({
            pages,
            statics,
            readerPaths: READERS,
            assets: ["/static/dist/reader-NEW.js"],
            fetchPage: async () => new Response("Cloudflare Tunnel Error 1033", { status: 530 }),
        });

        expect(result.pruned).toBe(false);
        expect(statics.map.has(`${ORIGIN}/static/dist/reader-OLD.js`)).toBe(true);
    });
});

describe("ensureBookPagesCached", () => {
    test("fetches and caches both reader page and book popup metadata when neither is cached", async () => {
        const pages = makeMemoryCache({});
        const seen: { url: string; hx: string | null }[] = [];

        const ok = await ensureBookPagesCached({
            pages,
            uuid: "book-42",
            format: "epub",
            fetchPage: async (url, init) => {
                const headers = new Headers(init.headers);
                seen.push({ url, hx: headers.get("HX-Request") });
                return new Response(`<html>${url}</html>`, { status: 200 });
            },
        });

        expect(ok).toBe(true);
        expect(seen).toContainEqual({ url: "/read?uuid=book-42", hx: null });
        expect(seen).toContainEqual({ url: "/book/get/book-42", hx: "true" });
        expect(pages.map.has("/read?uuid=book-42")).toBe(true);
        expect(pages.map.has("/book/get/book-42")).toBe(true);
    });

    test("skips network fetches when both reader page and popup are already cached", async () => {
        const pages = makeMemoryCache({
            "/read-pdf?uuid=book-9": new Response("<html>pdf</html>"),
            "/book/get/book-9": new Response("<div>popup</div>"),
        });
        let calls = 0;

        const ok = await ensureBookPagesCached({
            pages,
            uuid: "book-9",
            format: "pdf",
            fetchPage: async () => {
                calls++;
                return new Response("unexpected", { status: 200 });
            },
        });

        expect(ok).toBe(true);
        expect(calls).toBe(0);
    });

    test("returns false and does not cache Cloudflare 530 error responses", async () => {
        const pages = makeMemoryCache({});

        const ok = await ensureBookPagesCached({
            pages,
            uuid: "book-7",
            format: "cbz",
            fetchPage: async (url) => {
                if (url.startsWith("/read-comic")) return new Response("<html>comic</html>", { status: 200 });
                return new Response("Error 1033", { status: 530 });
            },
        });

        expect(ok).toBe(false);
        expect(pages.map.has("/read-comic?uuid=book-7&format=cbz")).toBe(true);
        expect(pages.map.has("/book/get/book-7")).toBe(false);
    });
});
