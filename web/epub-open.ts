/**
 * An epub.js book whose files come from an EpubSource (epub-source.ts).
 *
 * epub.js is given a URL that is never fetched (/epub-virtual/<uuid>/) and a
 * requestMethod that reads the file out of the source instead. Its own
 * resource replacement is off: it would turn every image in the book into a
 * blob before showing the first page. Instead, as each chapter is rendered,
 * its images, styles and fonts become blob: URLs, read when first needed.
 *
 * Nothing outside the book is fetched, whatever a chapter names: see
 * isolateChapter.
 *
 * A damaged book still opens: a chapter that is missing or can't be read
 * shows a page saying so, and one that isn't well-formed is read as HTML.
 */

import { FetchError, mediaType, type EpubSource } from "./epub-source.js";
import { parseInert } from "./trusted.js";

const XLINK = "http://www.w3.org/1999/xlink";

/** The never-fetched URL epub.js sees as the book's root. */
export function virtualRoot(uuid: string): string {
    return `${location.origin}/epub-virtual/${encodeURIComponent(uuid)}/`;
}

export interface OpenedBook {
    book: EpubJS.Book;
    /** A file's path inside the book from a URL epub.js made ("OEBPS/ch1.xhtml"). */
    pathOf(url: string): string;
}

export function openEpub(source: EpubSource, uuid: string): OpenedBook {
    const root = virtualRoot(uuid);
    const pathOf = (url: string): string => {
        const rel = url.startsWith(root) ? url.slice(root.length) : url.replace(/^\/+/, "");
        return safeDecode(rel.split("#")[0]?.split("?")[0] ?? "");
    };

    const requestMethod = async (url: string, type?: string | null): Promise<unknown> => {
        const path = pathOf(url);
        let bytes: Uint8Array;
        try {
            bytes = await source.read(path);
        } catch (err) {
            if (err instanceof FetchError) throw err;
            const chapter = isChapter(path);
            if (!chapter && !isContents(path)) throw err;
            console.warn("a file in the book can't be read:", err);
            // Without any contents, book.ready would never resolve.
            return chapter ? brokenChapter(path) : document.implementation.createHTMLDocument("");
        }
        const kind = (type || path.slice(path.lastIndexOf(".") + 1)).toLowerCase();
        if (kind === "blob") return new Blob([bytes as BlobPart], { type: mediaType(path) });
        if (kind === "binary") return bytes.slice().buffer;
        const text = new TextDecoder().decode(bytes);
        if (!type && kind !== "html" && kind !== "htm" && isChapter(path)) return parseChapter(text);
        switch (kind) {
            case "json":
                return JSON.parse(text);
            case "xml":
            case "opf":
            case "ncx":
                return parseInert(text, "text/xml");
            case "xhtml":
                return parseInert(text, "application/xhtml+xml");
            case "html":
            case "htm":
                return parseInert(text, "text/html");
            default:
                return text;
        }
    };

    const book = ePub(root, { requestMethod, replacements: "none" });
    const isChapter = (path: string): boolean => {
        for (let i = 0; i < (book.spine.length ?? 0); i++) {
            const url = book.spine.get(i)?.url;
            if (url && pathOf(url) === path) return true;
        }
        return false;
    };
    /** The file epub.js reads the table of contents from. */
    const isContents = (path: string): boolean => {
        const contents = book.packaging?.navPath || book.packaging?.ncxPath;
        return !!contents && pathOf(book.resolve(contents)) === path;
    };
    const links = resourceLinker(source);
    book.spine.hooks.serialize.register(async (_output, section) => {
        const doc = section.document;
        if (!doc) return;
        await links(doc, pathOf(section.url));
        section.output = isolateChapter(new XMLSerializer().serializeToString(doc));
    });
    return { book, pathOf };
}

/**
 * What a chapter may load: only what the reader has made blob: URLs of, and
 * data: URLs. The frame inherits the page's own policy as well (server/csp.go),
 * but that one can't forbid every fetch: the page makes some itself.
 */
const CHAPTER_CSP = "default-src 'none'; img-src blob: data:; media-src blob: data:; font-src blob: data:; style-src blob: data: 'unsafe-inline'";

/** The kinds of <link> that stay: a stylesheet, and one nothing is loaded for. */
const KEPT_LINKS = new Set(["stylesheet", "alternate", "canonical"]);

/**
 * A chapter's markup as its frame gets it, made unable to contact another
 * site (whoever made the book could see who opens it, and when). The policy
 * goes before everything, so it holds for whatever the parser makes of the
 * rest. It doesn't stop a <link> from opening a connection (preconnect), so
 * links that aren't stylesheets lose their address, and scripts, which never
 * run here, theirs. The elements stay: saved places count them.
 *
 * It's parsed as the frame will parse it (HTML, no scripts), not as the
 * XHTML it was: a comment or CDATA section can end sooner in HTML and leave
 * a tag behind.
 */
export function isolateChapter(html: string): string {
    const doc = parseInert(html, "text/html");
    for (const el of doc.querySelectorAll("link, script")) {
        const rel = (el.getAttribute("rel") ?? "").toLowerCase().split(/\s+/).filter(Boolean);
        if (el.localName === "link" && rel.length && rel.every((r) => KEPT_LINKS.has(r))) continue;
        for (const name of ["href", "src", "imagesrcset", "xlink:href"]) el.removeAttribute(name);
    }
    return `<meta http-equiv="Content-Security-Policy" content="${CHAPTER_CSP}">${doc.documentElement.outerHTML}`;
}

/**
 * A chapter's document. XHTML that isn't well-formed (a bare "&", a tag left
 * open) is read again as HTML, which takes anything, instead of showing the
 * browser's error and what came before it.
 */
function parseChapter(text: string): Document {
    const doc = parseInert(text, "application/xhtml+xml");
    if (!doc.getElementsByTagNameNS("*", "parsererror").length) return doc;
    // HTML doesn't know <title/> or <a id="x"/>: it would take the rest of
    // the chapter as being inside.
    const spelledOut = text.replace(/<([a-z][\w:-]*)([^<>]*)\/>/gi, (tag, name: string, attrs: string) =>
        VOID.has(name.toLowerCase()) ? tag : `<${name}${attrs}></${name}>`,
    );
    return parseInert(spelledOut, "text/html");
}

/** HTML's elements with no end tag. */
const VOID = new Set("area base br col embed hr img input link meta param source track wbr".split(" "));

/** Stands in for a chapter whose file is missing or damaged. */
function brokenChapter(path: string): Document {
    const doc = document.implementation.createHTMLDocument("");
    const p = doc.createElement("p");
    p.textContent = `This part of the book can't be shown: its file (${path}) is missing or damaged.`;
    doc.body.append(p);
    return doc;
}

/**
 * Points a chapter's images, media, stylesheets (and the fonts and images
 * they use) at blob: URLs of the book's own files. Each file is read and
 * made into a blob once.
 */
function resourceLinker(source: EpubSource): (doc: Document, chapterPath: string) => Promise<void> {
    const blobs = new Map<string, Promise<string>>();

    const blobUrl = (path: string, make?: () => Promise<Blob>): Promise<string> => {
        let p = blobs.get(path);
        if (!p) {
            p = (make ? make() : source.read(path).then((b) => new Blob([b as BlobPart], { type: mediaType(path) }))).then((b) =>
                URL.createObjectURL(b),
            );
            blobs.set(path, p);
            p.catch(() => blobs.delete(path));
        }
        return p;
    };

    /** A stylesheet with its url()s and @imports pointed at blobs. */
    const cssBlob = (path: string): Promise<string> =>
        blobUrl(path, async () => {
            const text = new TextDecoder().decode(await source.read(path));
            return new Blob([await rewriteCss(text, path)], { type: "text/css" });
        });

    const rewriteCss = async (css: string, fromPath: string): Promise<string> => {
        const re = /url\(\s*(['"]?)([^'")]+)\1\s*\)|@import\s+(['"])([^'"]+)\3/g;
        const found = new Map<string, Promise<string | null>>();
        for (const m of css.matchAll(re)) {
            const ref = (m[2] ?? m[4] ?? "").trim();
            if (found.has(ref)) continue;
            const path = resolve(ref, fromPath);
            const isImport = m[4] !== undefined;
            found.set(ref, path && source.has(path) ? (isImport ? cssBlob(path) : blobUrl(path)).catch(() => null) : Promise.resolve(null));
        }
        const urls = new Map<string, string | null>();
        for (const [ref, p] of found) urls.set(ref, await p);
        return css.replace(re, (all, _q, urlRef: string | undefined, _q2, importRef: string | undefined) => {
            const ref = (urlRef ?? importRef ?? "").trim();
            const u = urls.get(ref);
            if (!u) return all;
            return urlRef !== undefined ? `url("${u}")` : `@import "${u}"`;
        });
    };

    return async (doc, chapterPath) => {
        const jobs: Promise<void>[] = [];
        const swap = (el: Element, attr: string, ns: string | null, css = false): void => {
            const ref = ns ? el.getAttributeNS(ns, attr) : el.getAttribute(attr);
            const path = ref ? resolve(ref, chapterPath) : null;
            if (!path || !source.has(path)) return;
            jobs.push(
                (css ? cssBlob(path) : blobUrl(path))
                    .then((u) => (ns ? el.setAttributeNS(ns, attr, u) : el.setAttribute(attr, u)))
                    .catch(() => {}), // a missing file stays a broken link
            );
        };
        for (const el of doc.querySelectorAll("img[src], audio[src], video[src], source[src], track[src], embed[src], input[src]")) swap(el, "src", null);
        for (const el of doc.querySelectorAll("video[poster]")) swap(el, "poster", null);
        for (const el of doc.querySelectorAll("object[data]")) swap(el, "data", null);
        for (const el of doc.querySelectorAll("link[href]")) {
            if (/\bstylesheet\b/i.test(el.getAttribute("rel") ?? "")) swap(el, "href", null, true);
        }
        // SVG images (common for covers): href or xlink:href.
        for (const el of doc.getElementsByTagNameNS("*", "image")) {
            if (el.hasAttribute("href")) swap(el, "href", null);
            if (el.hasAttributeNS(XLINK, "href")) swap(el, "href", XLINK);
        }
        for (const el of doc.getElementsByTagNameNS("*", "style")) {
            const css = el.textContent ?? "";
            if (/url\(|@import/i.test(css)) jobs.push(rewriteCss(css, chapterPath).then((out) => void (el.textContent = out)));
        }
        await Promise.all(jobs);
    };
}

/** A reference from the file at fromPath, as a path in the book; null if it leaves the book. */
function resolve(ref: string, fromPath: string): string | null {
    if (!ref || ref.startsWith("#") || /^[a-z][a-z0-9+.-]*:/i.test(ref)) return null; // data:, http:, blob:…
    try {
        const u = new URL(ref, `http://book.invalid/${fromPath}`);
        if (u.host !== "book.invalid") return null;
        return safeDecode(u.pathname.slice(1));
    } catch {
        return null;
    }
}

function safeDecode(s: string): string {
    try {
        return decodeURIComponent(s);
    } catch {
        return s;
    }
}
