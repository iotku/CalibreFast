/**
 * A comic's pages for the paged view (paged-view.ts), out of its zip
 * (/book/comic/<uuid>/<format>, comic.go), read a picture at a time by HTTP
 * Range (epub-source.ts).
 *
 * The pages are the zip's pictures in natural order ("2.jpg" before
 * "10.jpg"). Each is
 * shown from a blob: URL in an <img>, typed by its first bytes: only
 * pictures, never anything the browser would run. A page wider than tall
 * (a double-page spread) stands alone even with two pages side by side.
 * A browser without DecompressionStream downloads the whole zip and opens
 * it with JSZip instead (openZip).
 */

import { canInflate, openBuffer, openRemote, type EpubSource } from "./epub-source.js";
import { setVendorScriptSrc } from "./trusted.js";
import { JSZIP_URL } from "./vendor.js";
import { createPagedView, pairSpread, type Drawing, type Page, type PagedView, type ViewLayout } from "./paged-view.js";

/** The pictures a page can be (as comicImageExts in comic.go). */
const PAGE_EXTS = new Set(["jpg", "jpeg", "png", "gif", "webp", "avif", "bmp"]);
/** Pictures kept ready (decoded, with their blob: URLs), most recently used. */
const KEEP = 24;

/** Whether a file in a comic is a page: a picture, not hidden or macOS's metadata (as isComicPage in Go). */
export function isComicPage(name: string): boolean {
    const ext = name.slice(name.lastIndexOf(".") + 1).toLowerCase();
    if (!name.includes(".") || !PAGE_EXTS.has(ext)) return false;
    return !name.split("/").some((part) => part.startsWith(".") || part === "__MACOSX");
}

/** Compares names with their numbers by value ("page2" before "page10"), case aside. */
export function naturalCompare(a: string, b: string): number {
    const x = a.toLowerCase();
    const y = b.toLowerCase();
    let i = 0;
    let j = 0;
    const digit = (c: string | undefined): boolean => c !== undefined && c >= "0" && c <= "9";
    while (i < x.length && j < y.length) {
        if (digit(x[i]) && digit(y[j])) {
            let si = i;
            let sj = j;
            while (x[si] === "0" && digit(x[si + 1])) si++;
            while (y[sj] === "0" && digit(y[sj + 1])) sj++;
            let ei = si;
            let ej = sj;
            while (digit(x[ei])) ei++;
            while (digit(y[ej])) ej++;
            // A longer run (leading zeros aside) is a larger number.
            if (ei - si !== ej - sj) return ei - si - (ej - sj);
            const n = x.slice(si, ei);
            const m = y.slice(sj, ej);
            if (n !== m) return n < m ? -1 : 1;
            i = ei;
            j = ej;
            continue;
        }
        if (x[i] !== y[j]) return (x[i] ?? "") < (y[j] ?? "") ? -1 : 1;
        i++;
        j++;
    }
    return x.length - i - (y.length - j) || (a < b ? -1 : a > b ? 1 : 0);
}

/** A picture's media type from its first bytes, or null when it isn't one shown here. */
export function pictureType(b: Uint8Array): string | null {
    const at = (i: number, s: string): boolean => [...s].every((c, k) => b[i + k] === c.charCodeAt(0));
    if (b[0] === 0xff && b[1] === 0xd8 && b[2] === 0xff) return "image/jpeg";
    if (b[0] === 0x89 && at(1, "PNG")) return "image/png";
    if (at(0, "GIF8")) return "image/gif";
    if (at(0, "RIFF") && at(8, "WEBP")) return "image/webp";
    if (at(4, "ftypavif") || at(4, "ftypavis")) return "image/avif";
    if (at(0, "BM")) return "image/bmp";
    return null;
}

export interface Comic {
    /** The pages' names in the zip, in reading order. */
    readonly pages: string[];
    /** Its ComicInfo.xml says to read it right to left (<Manga>YesAndRightToLeft</Manga>). */
    readonly mangaInfo: boolean;
    /** The contents: a chapter per folder of pages, when there are several. */
    readonly chapters: { label: string; page: number }[];
    readonly source: ZipFiles;
    /** Present when opened via epub-source.ts (Range-capable browser), for background caching. */
    readonly remote?: EpubSource;
    /** Present when opened via JSZip fallback (already downloaded whole). */
    readonly downloaded?: { buf: Uint8Array; lastModified: string };
}

/** The files of a zip, by name. */
export interface ZipFiles {
    names(): string[];
    read(name: string): Promise<Uint8Array>;
}

/** JSZip (/static/vendor/), loaded only where the browser can't unzip. */
interface JSZipLib {
    loadAsync(data: ArrayBuffer): Promise<{ files: Record<string, { dir: boolean; async(type: "uint8array"): Promise<Uint8Array> }> }>;
}

async function loadJSZip(): Promise<JSZipLib> {
    const w = window as unknown as { JSZip?: JSZipLib };
    if (!w.JSZip) {
        await new Promise<void>((resolve, reject) => {
            const script = document.createElement("script");
            script.onload = () => resolve();
            script.onerror = () => reject(new Error("JSZip didn't load"));
            setVendorScriptSrc(script, JSZIP_URL);
            document.head.append(script);
        });
    }
    return w.JSZip!;
}

async function openJSZipBuffer(buf: Uint8Array): Promise<ZipFiles> {
    const jszip = await loadJSZip();
    const copy = buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength) as ArrayBuffer;
    const zip = await jszip.loadAsync(copy);
    // Named as openRemote names them: no leading "/", the first of a name given twice.
    const files = new Map<string, (typeof zip.files)[string]>();
    for (const [name, f] of Object.entries(zip.files)) {
        const clean = name.replace(/^\/+/, "");
        if (!f.dir && !files.has(clean)) files.set(clean, f);
    }
    return {
        names: () => [...files.keys()],
        read(name) {
            const f = files.get(name);
            return f ? f.async("uint8array") : Promise.reject(new Error(`Not in the comic: ${name}`));
        },
    };
}

async function buildComic(source: ZipFiles, extra: Pick<Comic, "remote" | "downloaded"> = {}): Promise<Comic> {
    const names = source.names();
    const pages = names.filter(isComicPage).sort(naturalCompare);
    if (!pages.length) throw new Error("no pages");

    let mangaInfo = false;
    const info = names.find((n) => n.toLowerCase() === "comicinfo.xml") ?? names.find((n) => n.toLowerCase().endsWith("/comicinfo.xml"));
    if (info) {
        try {
            const xml = new TextDecoder().decode(await source.read(info));
            mangaInfo = /<Manga>\s*YesAndRightToLeft\s*<\/Manga>/i.test(xml);
        } catch {
            /* unreadable: no hint */
        }
    }

    const chapters: { label: string; page: number }[] = [];
    let folder: string | null = null;
    pages.forEach((name, i) => {
        const dir = name.includes("/") ? name.slice(0, name.lastIndexOf("/")) : "";
        if (dir === folder) return;
        folder = dir;
        chapters.push({ label: dir.slice(dir.lastIndexOf("/") + 1) || "Start", page: i + 1 });
    });
    return { pages, mangaInfo, chapters: chapters.length > 1 ? chapters : [], source, ...extra };
}

/** Opens a comic zip already in memory (a cached offline copy). */
export async function openComicFromBuffer(buf: Uint8Array, lastModified = ""): Promise<Comic> {
    if (canInflate) {
        const remote = openBuffer(buf, lastModified);
        return buildComic(remote, { remote });
    }
    return buildComic(await openJSZipBuffer(buf), { downloaded: { buf, lastModified } });
}

/** Opens the comic at url (a zip), reading its directory and ComicInfo.xml. */
export async function openComic(url: string): Promise<Comic> {
    if (canInflate) {
        const remote = await openRemote(url);
        return buildComic(remote, { remote });
    }
    const res = await fetch(url, { credentials: "same-origin" });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const buf = new Uint8Array(await res.arrayBuffer());
    const lastModified = res.headers.get("last-modified") ?? "";
    return buildComic(await openJSZipBuffer(buf), { downloaded: { buf, lastModified } });
}

interface Picture {
    /** "" for a page that couldn't be shown. */
    url: string;
    w: number;
    h: number;
    /** Decoded, for the magnifier. */
    img: HTMLImageElement | null;
    /** Dropped from those kept, its URL revoked: a page made now reads it again. */
    revoked?: boolean;
}

/** A page that couldn't be read or isn't a picture: shown as a blank page of the usual shape. */
const broken = (): Picture => ({ url: "", w: 1000, h: 1500, img: null });

export interface ComicViewOptions {
    container: HTMLElement;
    comic: Comic;
    layout: ViewLayout;
    maxScale: number;
    onShown(first: number, last: number): void;
    onZoom(scale: number): void;
}

export function createComicView(opts: ComicViewOptions): PagedView {
    const { comic } = opts;
    const pictures = new Map<number, Promise<Picture>>();

    async function load(num: number): Promise<Picture> {
        const name = comic.pages[num - 1];
        if (!name) return broken();
        try {
            const bytes = await comic.source.read(name);
            const type = pictureType(bytes);
            if (!type) return broken();
            const url = URL.createObjectURL(new Blob([bytes as BlobPart], { type }));
            const img = new Image();
            img.src = url;
            try {
                await img.decode();
            } catch {
                URL.revokeObjectURL(url);
                return broken();
            }
            return { url, w: img.naturalWidth || 1, h: img.naturalHeight || 1, img };
        } catch (e) {
            console.warn(`comic page ${num} (${name}):`, e);
            return broken();
        }
    }

    /** A page's picture, from those kept or read now. */
    function picture(num: number): Promise<Picture> {
        let p = pictures.get(num);
        if (p) {
            pictures.delete(num); // to the end: most recently used
        } else {
            p = load(num);
        }
        pictures.set(num, p);
        // The least recently used go. Their pages on screen keep showing (a
        // picture shown stays when its URL is revoked); a page made from one
        // since (a showing still on its way) reads it again: pictureFor.
        while (pictures.size > KEEP) {
            const [oldest, old] = pictures.entries().next().value as [number, Promise<Picture>];
            pictures.delete(oldest);
            void old.then((pic) => {
                if (!pic.url) return;
                pic.revoked = true;
                URL.revokeObjectURL(pic.url);
            });
        }
        return p;
    }

    /** A page's picture to show now: read again if it was dropped meanwhile. */
    async function pictureFor(num: number): Promise<Picture> {
        let pic = await picture(num);
        for (let tries = 0; pic.revoked && tries < 3; tries++) pic = await picture(num);
        return pic;
    }

    const wide = (p: Picture): boolean => p.w > p.h;

    function page(num: number, pic: Picture): Page {
        const el = document.createElement("div");
        el.className = "pdf-page comic-page";
        let img: HTMLImageElement | null = null;
        if (pic.url) {
            img = document.createElement("img");
            img.className = "comic-picture";
            img.alt = `Page ${num}`;
            img.draggable = false;
            img.src = pic.url;
            el.append(img);
        } else {
            el.classList.add("comic-broken");
            el.textContent = `Page ${num} couldn't be shown.`;
        }
        const ready = img ? img.decode().catch(() => {}) : Promise.resolve();
        return {
            num,
            w: pic.w,
            h: pic.h,
            el,
            draw: () => ready, // the browser scales the picture itself
            renderRegion(region, canvas): Drawing | null {
                const c2d = canvas.getContext("2d");
                const source = pic.img;
                if (!c2d || !source) return null;
                c2d.imageSmoothingQuality = "high";
                c2d.drawImage(source, region.x, region.y, region.w, region.h, 0, 0, canvas.width, canvas.height);
                return { promise: Promise.resolve(), cancel() {} };
            },
            discard() {},
        };
    }

    return createPagedView({
        container: opts.container,
        layout: opts.layout,
        maxScale: opts.maxScale,
        spreadClass: "pdf-spread",
        onShown: opts.onShown,
        onZoom: opts.onZoom,
        source: {
            numPages: comic.pages.length,
            async spread(num, layout) {
                const pair = pairSpread(num, comic.pages.length, layout);
                if (pair.length < 2) return [num];
                // A double-page spread (or its neighbour) stands alone.
                const pics = await Promise.all(pair.map(picture));
                return pics.some(wide) ? [num] : pair;
            },
            page: async (num) => page(num, await pictureFor(num)),
            prefetch(num) {
                // The next few, so turning doesn't wait on the server.
                for (let n = num; n < num + 3 && n <= comic.pages.length; n++) void picture(n);
            },
        },
    });
}
