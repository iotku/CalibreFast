/**
 * Read aloud in the PDF reader (web/reader-pdf.ts). Each page's text is
 * rebuilt as paragraphs (pdf-text.ts), split into sentences and read from
 * the top of the pages on screen. The sentence being read is highlighted
 * on the page, the next page follows the last sentence, and a sentence
 * that runs onto the next page is read whole. Pages with no text (scans)
 * are passed over; a PDF that is only scans has nothing to read.
 *
 * With the page hidden (the screen locked), pages aren't turned: reading goes
 * on through the next pages' text, and the reader goes to the page being
 * read when it's shown again.
 */

import { continues, joined, linesOf, marginKeys, paragraphsOf, textOf, type Ch, type Line, type Paragraph, type PdfTextItem } from "./pdf-text.js";
import type { PdfView } from "./pdf-view.js";
import { sentenceSpans, speakable } from "./sentences.js";
import { setupReadAloudControls } from "./tts-controls.js";
import type { MediaInfo } from "./tts-media.js";
import type { Chunk, Narrator } from "./tts.js";

interface Sentence extends Chunk {
    chars: Ch[];
    /** The page it starts on. */
    page: number;
}

export interface PdfReadAloudDeps {
    view: () => PdfView | null;
    pdf: () => PdfJS.Document | null;
    /** The next page (or spread), as the Next button does. */
    turnForward: () => void;
    /** Shows page n. */
    goTo: (n: number) => void;
    /** The book, for the lock screen. */
    mediaInfo: () => MediaInfo;
    lang: () => string;
    toast: (msg: string) => void;
    /** Reading aloud started or stopped (the reading stats). */
    onPlaying?: (playing: boolean) => void;
    /** A sentence on page n is being read aloud, on screen or not (the reading stats). */
    onHeard?: (page: number) => void;
}

interface PageText {
    items: PdfTextItem[];
    lines: Line[];
    size: { w: number; h: number };
    margins: string[];
}

/** Pages with no text in a row before reading gives up (a run of plates or scans). */
const MAX_EMPTY_PAGES = 10;

export interface PdfReadAloud {
    /** reader-pdf.ts: pages first–last are on screen. */
    shown(first: number, last: number): void;
}

export function setupPdfReadAloud(deps: PdfReadAloudDeps): PdfReadAloud {
    // ---- the pages' text ----

    const cache = new Map<number, Promise<PageText | null>>();

    function pageText(n: number): Promise<PageText | null> {
        const pdf = deps.pdf();
        if (!pdf || n < 1 || n > pdf.numPages) return Promise.resolve(null);
        let p = cache.get(n);
        if (!p) {
            p = (async () => {
                try {
                    const page = await pdf.getPage(n);
                    const vp = page.getViewport({ scale: 1 });
                    const content = await page.getTextContent();
                    const items: PdfTextItem[] = [];
                    for (const raw of content.items) {
                        if (!("str" in raw)) continue;
                        const t = raw;
                        const size = Math.hypot(t.transform[2], t.transform[3]) || Math.abs(t.transform[3]) || 1;
                        const [x, y] = [t.transform[4], t.transform[5]];
                        const r = vp.convertToViewportRectangle([x, y - 0.2 * size, x + t.width, y + 0.8 * size]);
                        const left = Math.min(r[0], r[2]);
                        const top = Math.min(r[1], r[3]);
                        items.push({ str: t.str, x: left, top, w: Math.abs(r[2] - r[0]), h: Math.abs(r[3] - r[1]), eol: t.hasEOL });
                    }
                    const sizeOfPage = { w: vp.width, h: vp.height };
                    const lines = linesOf(items, n);
                    return { items, lines, size: sizeOfPage, margins: marginKeys(lines, sizeOfPage.h) };
                } catch {
                    return null;
                }
            })();
            cache.set(n, p);
            // Only the pages near the reader are kept.
            if (cache.size > 12) cache.delete(cache.keys().next().value as number);
        }
        return p;
    }

    async function paragraphs(n: number): Promise<Paragraph[]> {
        const [prev, cur, next] = await Promise.all([pageText(n - 1), pageText(n), pageText(n + 1)]);
        if (!cur) return [];
        const repeated = new Set([...(prev?.margins ?? []), ...(next?.margins ?? [])]);
        return paragraphsOf(cur.lines, n, cur.size, repeated);
    }

    /**
     * The sentences that start on pages first–last. The page before's last
     * paragraph and the page after's first are looked at too, so a sentence
     * that runs across a page break is read whole, once.
     */
    async function sentencesFor(first: number, last: number, lang: string): Promise<Sentence[]> {
        const pages: Paragraph[][] = [];
        for (let n = first - 1; n <= last + 1; n++) pages.push(await paragraphs(n));
        const before = pages[0].slice(-1);
        const after = pages[pages.length - 1].slice(0, 1);
        const all = [...before, ...pages.slice(1, -1).flat(), ...after];
        // Join paragraphs that run across a page break.
        const merged: Paragraph[] = [];
        for (const p of all) {
            const prev = merged[merged.length - 1];
            const prevPage = prev?.chars[prev.chars.length - 1]?.page;
            const page = p.chars[0]?.page;
            if (prev && prevPage !== page && continues(prev, p)) merged[merged.length - 1] = joined(prev, p);
            else merged.push(p);
        }
        const out: Sentence[] = [];
        for (const p of merged) {
            const text = textOf(p.chars);
            for (const [from, to] of sentenceSpans(text, lang)) {
                const chars = p.chars.slice(from, to);
                const start = chars.find((c) => c.item >= 0);
                if (!start || start.page < first || start.page > last) continue;
                out.push({ text: speakable(text.slice(from, to)), chars, page: start.page });
            }
        }
        return out;
    }

    // ---- highlight ----

    let shownChunk: Sentence | null = null;

    function clearHighlight(): void {
        for (const el of document.querySelectorAll(".pdf-tts")) el.remove();
    }

    /** The sentence's boxes on page n, in PDF points from the page's top left. */
    async function rectsOn(s: Sentence, n: number): Promise<{ x: number; y: number; w: number; h: number }[]> {
        const pt = await pageText(n);
        if (!pt) return [];
        const spans = new Map<number, [number, number]>();
        for (const c of s.chars) {
            if (c.page !== n || c.item < 0) continue;
            const span = spans.get(c.item);
            spans.set(c.item, span ? [Math.min(span[0], c.i), Math.max(span[1], c.i + 1)] : [c.i, c.i + 1]);
        }
        const out: { x: number; y: number; w: number; h: number }[] = [];
        for (const [idx, [from, to]] of spans) {
            const it = pt.items[idx];
            const len = it.str.length || 1;
            out.push({ x: it.x + (it.w * from) / len, y: it.top, w: (it.w * (to - from)) / len, h: it.h });
        }
        return out;
    }

    async function highlight(s: Sentence): Promise<void> {
        shownChunk = s;
        const view = deps.view();
        if (!view) return;
        const drawn: HTMLElement[] = [];
        for (let n = view.first; n <= view.last; n++) {
            const pageEl = view.pageElement(n);
            const size = view.pageSize(n);
            if (!pageEl || !size) continue;
            const rects = await rectsOn(s, n);
            if (shownChunk !== s) return; // a newer sentence took over
            const layer = document.createElement("div");
            layer.className = "pdf-tts";
            for (const r of rects) {
                const mark = document.createElement("div");
                mark.style.left = `${(r.x / size.w) * 100}%`;
                mark.style.top = `${(r.y / size.h) * 100}%`;
                mark.style.width = `${(r.w / size.w) * 100}%`;
                mark.style.height = `${(r.h / size.h) * 100}%`;
                layer.append(mark);
            }
            drawn.push(layer);
            pageEl.querySelector(".pdf-tts")?.remove();
            pageEl.append(layer);
        }
        for (const el of document.querySelectorAll(".pdf-tts")) if (!drawn.includes(el as HTMLElement)) el.remove();
        // Zoomed in: keep the sentence in sight.
        const view2 = deps.view();
        const o = view2?.overflows();
        if (o && (o.x || o.y)) drawn.find((l) => l.firstElementChild)?.firstElementChild?.scrollIntoView({ block: "nearest", inline: "nearest" });
    }

    // ---- following the pages ----

    let waiters: (() => void)[] = [];
    const waitShown = (): Promise<boolean> =>
        new Promise((resolve) => {
            const t = setTimeout(() => done(false), 5000);
            const done = (ok = true): void => {
                clearTimeout(t);
                waiters = waiters.filter((w) => w !== done);
                resolve(ok);
            };
            waiters.push(done);
        });

    async function turn(): Promise<boolean> {
        const view = deps.view();
        if (!view || view.neighbour(1) === null) return false;
        const shown = waitShown();
        deps.turnForward();
        return shown;
    }

    const lang = (): string => deps.lang();

    /** The last page whose sentences are loaded. */
    let readTo = 0;
    /** Reading went on hidden: the pages on screen aren't the ones read. */
    let offScreen = false;

    /** Loads the sentences of the pages on screen, or of the next pages with text. */
    async function loadFrom(n: Narrator<Sentence>, turnFirst: boolean): Promise<boolean> {
        let empty = 0;
        if (turnFirst && !(await turn())) return false;
        for (;;) {
            const view = deps.view();
            if (!view) return false;
            const sentences = await sentencesFor(view.first, view.last, lang());
            if (sentences.length) {
                readTo = view.last;
                n.load(sentences, 0);
                return true;
            }
            empty += view.last - view.first + 1;
            if (empty >= MAX_EMPTY_PAGES || !(await turn())) return false;
        }
    }

    /** Hidden: the next page with text, by number, without turning. */
    async function nextHidden(n: Narrator<Sentence>): Promise<boolean> {
        const count = deps.pdf()?.numPages ?? 0;
        for (let p = readTo + 1, empty = 0; p <= count && empty < MAX_EMPTY_PAGES; p++, empty++) {
            const sentences = await sentencesFor(p, p, lang());
            if (!sentences.length) continue;
            offScreen = true;
            readTo = p;
            n.load(sentences, 0);
            return true;
        }
        return false;
    }

    /** Shown again: to the page being read, highlighted. */
    let catchingUp = false;
    async function catchUp(n: Narrator<Sentence>): Promise<void> {
        if (catchingUp) return;
        catchingUp = true;
        try {
            const cur = n.current;
            const view = deps.view();
            if (cur && view && (cur.page < view.first || cur.page > view.last)) {
                const shown = waitShown();
                deps.goTo(cur.page);
                await shown;
            }
            offScreen = false;
            if (n.current) await highlight(n.current);
        } finally {
            catchingUp = false;
        }
    }

    // ---- read aloud ----

    let narrator: Narrator<Sentence> | null = null;
    narrator = setupReadAloudControls<Sentence>({
        lang,
        startHere: async (n) => {
            const view = deps.view();
            if (!view) return false;
            const sentences = await sentencesFor(view.first, view.last, lang());
            if (!sentences.length) return false;
            offScreen = false;
            readTo = view.last;
            n.load(sentences, 0);
            return true;
        },
        onChunk: async (s) => {
            if (narrator?.playing) deps.onHeard?.(s.page);
            // Hidden, or the page is catching up: it moves when it's shown.
            if (document.hidden || offScreen || catchingUp) return;
            const view = deps.view();
            if (view && s.page > view.last) await turn();
            await highlight(s);
        },
        onEnd: (n) => (document.hidden || offScreen ? nextHidden(n) : loadFrom(n, true)),
        onClose: () => {
            shownChunk = null;
            clearHighlight();
        },
        onVisible: (n) => void catchUp(n),
        mediaInfo: deps.mediaInfo,
        toast: deps.toast,
        onPlaying: deps.onPlaying,
    });

    return {
        shown(first, last) {
            const ours = waiters.length > 0;
            for (const w of [...waiters]) w();
            if (!narrator || offScreen || catchingUp) return; // catchUp sees to it
            const cur = narrator.current;
            if (!ours && narrator.playing && (!cur || cur.page < first || cur.page > last)) {
                // The reader went somewhere else: read from there.
                void sentencesFor(first, last, lang()).then((s) => {
                    if (s.length) {
                        readTo = last;
                        narrator?.load(s, 0);
                    }
                    else void loadFrom(narrator as Narrator<Sentence>, false);
                });
                return;
            }
            // The page was drawn again (zoom, layout): so is the highlight.
            if (shownChunk) void highlight(shownChunk);
        },
    };
}
