/**
 * Read aloud in the PDF reader (web/reader-pdf.ts). Each page's text is
 * rebuilt as paragraphs (pdf-text.ts), split into sentences and read from
 * the top of the pages on screen. The sentence being read is highlighted
 * on the page, the next page follows the last sentence, and a sentence
 * that runs onto the next page is read whole, the page turning when the voice
 * gets there (tts-follow.ts). Pages with no text (scans)
 * are passed over; a PDF that is only scans has nothing to read.
 *
 * In the scrolling layout (scroll-view.ts) nothing is turned: the strip
 * scrolls to each sentence, and the reader can look elsewhere while the page
 * being read stays in the window.
 *
 * With the page hidden (the screen locked), pages aren't turned: reading goes
 * on through the next pages' text, and the reader goes to the page being
 * read when it's shown again.
 */

import type { PdfAnchor } from "./annotations.js";
import { clearScrollPadding, scrollSentenceIntoView } from "./pdf-scroll.js";
import { continues, joined, linesOf, marginKeys, paragraphsOf, textItems, textOf, type Ch, type Line, type Paragraph, type PdfTextItem } from "./pdf-text.js";
import type { PdfView } from "./pdf-view.js";
import { sentenceSpans, speakable } from "./sentences.js";
import { setupReadAloudControls, type ReadAloudControls } from "./tts-controls.js";
import { setupPageFollow } from "./tts-follow.js";
import type { MediaInfo } from "./tts-media.js";
import type { Chunk, Narrator } from "./tts.js";

interface Sentence extends Chunk {
    chars: Ch[];
    /** The page it starts on, and how far down (PDF points from the page's top). */
    page: number;
    top: number;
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
    /** The number of the chapter a place on a page is in, for "End of chapter" (tts-controls.ts). */
    chapterAt: (page: number, top: number) => Promise<number>;
    toast: (msg: string) => void;
    /** Reading aloud started or stopped (the reading stats). */
    onPlaying?: (playing: boolean) => void;
    /** A sentence on page n is being read aloud, on screen or not (the reading stats). */
    onHeard?: (page: number) => void;
    /** A sentence on page n is being read that isn't on screen (the screen locked): the reader's place, which no page turn saves. */
    onReadOffScreen?: (page: number) => void;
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
    /** Open TTS (if closed) and start reading from a PDF selection/highlight anchor. */
    startFromAnchor(anchor: PdfAnchor): void;
    /** reader-pdf.ts: page n got its element (the scrolling layout): the sentence is highlighted there too. */
    redraw(page: number): void;
    /** A key pressed on the page: true when read aloud took it (Space, [ and ] while its bar is open). */
    handleKey(e: KeyboardEvent): boolean;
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
                    const items = textItems((await page.getTextContent()).items, vp);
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
                const top = (await pageText(start.page))?.items[start.item]?.top ?? 0;
                out.push({ text: speakable(text.slice(from, to)), chars, page: start.page, top });
            }
        }
        return out;
    }

    // ---- highlight ----

    let shownChunk: Sentence | null = null;
    /** The page the voice is on, in the sentence being read. */
    let voicePage = 0;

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

    async function highlight(s: Sentence, follow = true): Promise<void> {
        shownChunk = s;
        const view = deps.view();
        if (!view) return;
        const drawn: { page: number; layer: HTMLElement }[] = [];
        for (const n of view.pages()) {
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
            drawn.push({ page: n, layer });
            pageEl.querySelector(".pdf-tts")?.remove();
            pageEl.append(layer);
        }
        const drawnEls = new Set(drawn.map((d) => d.layer));
        for (const el of document.querySelectorAll(".pdf-tts")) if (!drawnEls.has(el as HTMLElement)) el.remove();
        if (!follow) return;
        // Zoomed in: keep the full sentence in sight, clear of reader chrome.
        const view2 = deps.view();
        const o = view2?.overflows();
        if (view2 && o && (o.x || o.y)) {
            const targetLayer =
                drawn.find((d) => d.page === voicePage && d.layer.childElementCount > 0)?.layer ??
                drawn.find((d) => d.layer.childElementCount > 0)?.layer;
            if (targetLayer) scrollSentenceIntoView(view2.container, targetLayer.children, o);
        } else {
            clearScrollPadding(view2?.container ?? null);
        }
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

    const lastPage = (s: Sentence): number => s.chars.reduce((n, c) => Math.max(n, c.page), s.page);

    /** Goes on to a sentence's next page as the voice gets to it. */
    const pages = setupPageFollow<Sentence>({
        progress: () => (document.hidden || offScreen || catchingUp ? null : (narrator?.progress ?? null)),
        cut: (s) => {
            const view = deps.view();
            // Turned there already, by the reader.
            if (view && !view.scrolls) voicePage = Math.max(voicePage, Math.min(view.first, lastPage(s)));
            const letters = s.chars.filter((c) => c.c.trim());
            const i = letters.findIndex((c) => c.page > voicePage);
            return i < 0 ? null : i / letters.length;
        },
        turn: async (s) => {
            const view = deps.view();
            const next = s.chars.find((c) => c.page > voicePage)?.page;
            if (!view || next === undefined) return false;
            if (view.scrolls ? !drawnPage(view, next) : next > view.last) {
                const shown = waitShown();
                if (view.scrolls) deps.goTo(next);
                else deps.turnForward();
                if (!(await shown)) return false;
            }
            if (narrator?.current !== s) return false;
            voicePage = next;
            await highlight(s);
            return true;
        },
    });

    const lang = (): string => deps.lang();

    /** The first and last pages whose sentences are loaded. */
    let readFrom = 0;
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
                readFrom = view.first;
                readTo = view.last;
                n.load(sentences, 0);
                return true;
            }
            empty += view.last - view.first + 1;
            if (empty >= MAX_EMPTY_PAGES || !(await turn())) return false;
        }
    }

    /** Previous page with text, positioned at its last sentence (for backward skip at sentence 0). */
    async function loadPrevious(n: Narrator<Sentence>): Promise<boolean> {
        const startPage = Math.max(1, readFrom || deps.view()?.first || 1);
        for (let p = startPage - 1, empty = 0; p >= 1 && empty < MAX_EMPTY_PAGES; p--, empty++) {
            const sentences = await sentencesFor(p, p, lang());
            if (!sentences.length) continue;
            if (document.hidden || offScreen) {
                offScreen = true;
            } else {
                const view = deps.view();
                if (view && !view.scrolls && (p < view.first || p > view.last)) {
                    const shown = waitShown();
                    deps.goTo(p);
                    await shown;
                }
            }
            readFrom = p;
            readTo = p;
            n.load(sentences, sentences.length - 1);
            return true;
        }
        return false;
    }

    /** Whether a page has its element, so a sentence on it can be highlighted and scrolled to. */
    const drawnPage = (view: PdfView, n: number): boolean => (view.scrolls ? view.pages().includes(n) : n >= view.first && n <= view.last);

    /** Whether any of a page is in the window (the scrolling layout). */
    function inWindow(view: PdfView, n: number): boolean {
        const r = view.pageElement(n)?.getBoundingClientRect();
        const c = view.container.getBoundingClientRect();
        return !!r && r.bottom > c.top && r.top < c.bottom;
    }

    /** Where reading starts in the scrolling layout: the first sentence that begins on screen. */
    function firstInWindow(view: PdfView, sentences: Sentence[]): number {
        const at = view.place();
        if (!at || at.page !== view.first) return 0;
        const i = sentences.findIndex((s) => s.page > at.page || s.top >= at.y - 2);
        return i < 0 ? Math.max(0, sentences.length - 1) : i;
    }

    /** Hidden or scrolling: the next page with text, by number, without turning. */
    async function nextHidden(n: Narrator<Sentence>): Promise<boolean> {
        const count = deps.pdf()?.numPages ?? 0;
        for (let p = readTo + 1, empty = 0; p <= count && empty < MAX_EMPTY_PAGES; p++, empty++) {
            const sentences = await sentencesFor(p, p, lang());
            if (!sentences.length) continue;
            if (document.hidden) offScreen = true;
            readFrom = p;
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
            if (cur && view && !drawnPage(view, voicePage || cur.page)) {
                const shown = waitShown();
                deps.goTo(voicePage || cur.page);
                await shown;
            }
            offScreen = false;
            if (n.current) await highlight(n.current);
        } finally {
            catchingUp = false;
        }
    }

    // ---- read aloud ----

    let controls: ReadAloudControls<Sentence> | null = null;
    let narrator: Narrator<Sentence> | null = null;
    controls = setupReadAloudControls<Sentence>({
        lang,
        startHere: async (n) => {
            const view = deps.view();
            if (!view || !deps.pdf()) return "loading";
            const sentences = await sentencesFor(view.first, view.last, lang());
            if (!sentences.length) return false;
            offScreen = false;
            readFrom = view.first;
            readTo = view.last;
            n.load(sentences, view.scrolls ? firstInWindow(view, sentences) : 0);
            return true;
        },
        onChunk: async (s) => {
            pages.stop();
            await pages.settled(); // else the page would be turned twice
            voicePage = s.page;
            const hidden = document.hidden || offScreen;
            if (narrator?.playing) {
                deps.onHeard?.(s.page);
                if (hidden) deps.onReadOffScreen?.(s.page);
            }
            // Hidden, or the page is catching up: it moves when it's shown.
            if (hidden || catchingUp) return;
            const view = deps.view();
            if (view?.scrolls) {
                if (!drawnPage(view, s.page)) {
                    const shown = waitShown();
                    deps.goTo(s.page);
                    await shown;
                }
            } else if (view && s.page > view.last) await turn();
            else if (view && s.page < view.first) {
                // Turned on in the sentence, and now back to its start (or the one before).
                const shown = waitShown();
                deps.goTo(s.page);
                await shown;
            }
            await highlight(s);
            if (narrator?.current === s) pages.watch(s);
        },
        chapterOf: (s) => deps.chapterAt(s.page, s.top),
        onStart: (n) => loadPrevious(n),
        onEnd: async (n) => {
            pages.stop();
            await pages.settled();
            const view = deps.view();
            if (document.hidden || offScreen || view?.scrolls) return nextHidden(n);
            // Its last sentence may have turned the page already.
            return loadFrom(n, !view || view.first <= readTo);
        },
        onClose: () => {
            pages.stop();
            shownChunk = null;
            clearHighlight();
            clearScrollPadding(deps.view()?.container ?? null);
        },
        onVisible: (n) => void catchUp(n),
        mediaInfo: deps.mediaInfo,
        toast: deps.toast,
        onPlaying: deps.onPlaying,
    });
    narrator = controls?.narrator ?? null;

    /** Index of the sentence on anchor.page whose text best matches anchor.rects[0]. */
    async function sentenceIndexForAnchor(sentences: Sentence[], anchor: PdfAnchor): Promise<number> {
        const target = anchor.rects[0];
        if (!target) {
            const i = sentences.findIndex((s) => s.page >= anchor.page);
            return i < 0 ? 0 : i;
        }
        const [ax0, ay0, ax1, ay1] = target;
        let firstAfter = -1;
        for (let i = 0; i < sentences.length; i++) {
            const s = sentences[i]!;
            if (s.page < anchor.page) continue;
            if (s.page > anchor.page) return firstAfter >= 0 ? firstAfter : i;
            const rects = await rectsOn(s, anchor.page);
            for (const r of rects) {
                const overlapY = Math.min(r.y + r.h, ay1) - Math.max(r.y, ay0);
                const overlapX = Math.min(r.x + r.w, ax1) - Math.max(r.x, ax0);
                if (overlapY > 0 && overlapX > 0) return i;
                if (firstAfter < 0 && (r.y > ay1 || (Math.abs(r.y - ay0) <= r.h && r.x >= ax0))) {
                    firstAfter = i;
                }
            }
        }
        return firstAfter >= 0 ? firstAfter : 0;
    }

    return {
        handleKey: (e) => controls?.handleKey(e) ?? false,
        shown(first, last) {
            const ours = waiters.length > 0;
            for (const w of [...waiters]) w();
            if (!narrator || offScreen || catchingUp) return; // catchUp sees to it
            const cur = narrator.current;
            const view = deps.view();
            if (view?.scrolls) {
                // Scrolled about near the sentence: it's read on, and scrolled back to at the next.
                if (ours || !narrator.playing || (cur && inWindow(view, cur.page))) return;
            }
            if (!ours && narrator.playing && (!cur || lastPage(cur) < first || cur.page > last)) {
                // The reader went somewhere else: read from there.
                void sentencesFor(first, last, lang()).then((s) => {
                    controls?.moved();
                    if (s.length) {
                        readFrom = first;
                        readTo = last;
                        narrator?.load(s, view?.scrolls ? firstInWindow(view, s) : 0);
                    } else if (view?.scrolls) {
                        readTo = last;
                        void nextHidden(narrator as Narrator<Sentence>);
                    } else void loadFrom(narrator as Narrator<Sentence>, false);
                });
                return;
            }
            if (!ours) pages.moved(true);
            // The page was drawn again (zoom, layout): so is the highlight.
            if (shownChunk) void highlight(shownChunk);
        },
        redraw(page) {
            if (shownChunk?.chars.some((c) => c.page === page)) void highlight(shownChunk, false);
        },
        startFromAnchor(anchor) {
            controls?.startFrom(async (n) => {
                let view = deps.view();
                if (!view || !deps.pdf()) return "loading";
                if (view.scrolls) {
                    // No need to go there first: the sentence is scrolled to as it's read.
                    const sentences = await sentencesFor(anchor.page, anchor.page, lang());
                    if (!sentences.length) return false;
                    offScreen = false;
                    readFrom = readTo = anchor.page;
                    n.load(sentences, await sentenceIndexForAnchor(sentences, anchor));
                    return true;
                }
                if (anchor.page < view.first || anchor.page > view.last) {
                    const shown = waitShown();
                    deps.goTo(anchor.page);
                    await shown;
                    view = deps.view();
                }
                if (!view) return false;
                const sentences = await sentencesFor(view.first, view.last, lang());
                if (!sentences.length) return false;
                offScreen = false;
                readFrom = view.first;
                readTo = view.last;
                const idx = await sentenceIndexForAnchor(sentences, anchor);
                n.load(sentences, idx);
                return true;
            });
        },
    };
}
