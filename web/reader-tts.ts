/**
 * Read aloud in the EPUB reader (web/reader.ts): the chapter on screen is
 * split into sentences, each tied to its DOM range, and read from the page
 * the reader is on (controls: tts-controls.ts). The sentence being read is
 * highlighted, the page goes to where it starts and turns when the voice gets
 * to the words on the next one (tts-follow.ts), and the next chapter follows
 * the last sentence.
 *
 * Chapters live in sandboxed iframes without scripts; this only reads their
 * DOM and sets highlights on them from here (CSS Custom Highlights, or
 * epub.js's own highlight layer where those aren't supported).
 *
 * With the page hidden (the screen locked), epub.js can't turn pages (it
 * works in animation frames, which a hidden page doesn't get), so reading
 * goes on through the chapters' text loaded off screen, the way search reads
 * them, and the page catches up when it's shown again.
 *
 * A new size (split screen, rotating) makes epub.js render the chapter again,
 * into a new document; new settings (font size, spacing) move the text inside
 * the same one. Either way the sentence being read carries on, found again in
 * the chapter as it is now, and the page goes to it.
 */

import { clearScrollPadding, rangeRectsInViewport, scrollRangeIntoView } from "./pdf-scroll.js";
import { sentenceSpans, speakable } from "./sentences.js";
import { setupReadAloudControls } from "./tts-controls.js";
import { setupPageFollow, wordsOf } from "./tts-follow.js";
import type { MediaInfo } from "./tts-media.js";
import type { Chunk, Narrator } from "./tts.js";

interface Sentence extends Chunk {
    range: Range;
}

export interface ReadAloudDeps {
    rendition: EpubJS.Rendition;
    book: EpubJS.Book;
    /** The book, for the lock screen. */
    mediaInfo: () => MediaInfo;
    /** The book's language (from its metadata), or "". */
    lang: () => string;
    /** The last location epub.js reported. */
    location: () => EpubJS.Location | null;
    /** Next page (or chapter), as the Next button does. */
    turnForward: () => void;
    /** The EPUB reader's container (#reader-container), for scrolled-mode viewport following. */
    container?: () => HTMLElement | null;
    /** True when the reader is in vertical scrolling mode (flow: "scrolled"). */
    scrolled?: () => boolean;
    /** Fires on every "relocated". */
    onRelocated: (cb: (loc: EpubJS.Location) => void) => void;
    /** Fires after the reader lays its pages out again (new settings, a new size). */
    onRelayout: (cb: () => void) => void;
    toast: (msg: string) => void;
    /** Reading aloud started or stopped (the reading stats). */
    onPlaying?: (playing: boolean) => void;
    /** A sentence at cfi is being read aloud, on screen or not (the reading stats). */
    onHeard?: (cfi: string) => void;
    /**
     * A sentence at cfi is being read that the page doesn't show (the screen
     * locked): the reader's place, which no page turn saves.
     */
    onReadOffScreen?: (cfi: string) => void;
}

const HIGHLIGHT = "cf-tts";

// ---- sentences ------------------------------------------------------------------

/** Never read: markup that isn't text, ruby annotations, and footnote markers. */
const SKIP = "script, style, noscript, rt, rp, [aria-hidden='true'], [role='doc-noteref'], [role='doc-pagebreak']";
const BLOCK = "p, li, h1, h2, h3, h4, h5, h6, blockquote, dd, dt, td, th, pre, figcaption, caption, div, section, article, aside, body";
const OPS = "http://www.idpf.org/2007/ops";

function skipped(el: Element, doc: Document, cache: WeakMap<Element, boolean>): boolean {
    const known = cache.get(el);
    if (known !== undefined) return known;
    let out = false;
    if (el.matches(SKIP)) out = true;
    else {
        const type = el.getAttributeNS(OPS, "type") ?? el.getAttribute("epub:type") ?? "";
        if (/\b(noteref|pagebreak)\b/.test(type)) out = true;
        else {
            const s = doc.defaultView?.getComputedStyle(el);
            if (s && (s.display === "none" || s.visibility === "hidden")) out = true;
            else if (el.parentElement) out = skipped(el.parentElement, doc, cache);
        }
    }
    cache.set(el, out);
    return out;
}

/** The document's sentences in reading order, each with its range. */
export function sentencesOf(doc: Document, lang: string): Sentence[] {
    const body = doc.body;
    if (!body) return [];
    const cache = new WeakMap<Element, boolean>();
    // Text nodes grouped by the block they're in, in document order.
    const blocks: { nodes: { node: Text; at: number }[]; text: string }[] = [];
    let block: Element | null = null;
    const walker = doc.createTreeWalker(body, NodeFilter.SHOW_TEXT);
    for (let n = walker.nextNode(); n; n = walker.nextNode()) {
        const t = n as Text;
        const parent = t.parentElement;
        if (!parent || !t.data || skipped(parent, doc, cache)) continue;
        const b = parent.closest(BLOCK);
        if (b !== block || !blocks.length) {
            block = b;
            blocks.push({ nodes: [], text: "" });
        }
        const cur = blocks[blocks.length - 1];
        cur.nodes.push({ node: t, at: cur.text.length });
        cur.text += t.data;
    }

    const out: Sentence[] = [];
    for (const b of blocks) {
        const pointAt = (offset: number): [Text, number] => {
            let i = b.nodes.length - 1;
            while (i > 0 && b.nodes[i].at > offset) i--;
            const { node, at } = b.nodes[i];
            return [node, Math.min(offset - at, node.data.length)];
        };
        for (const [from, to] of sentenceSpans(b.text, lang)) {
            const range = doc.createRange();
            const [sn, so] = pointAt(from);
            const [en, eo] = pointAt(to);
            try {
                range.setStart(sn, so);
                range.setEnd(en, eo);
            } catch {
                continue;
            }
            out.push({ text: speakable(b.text.slice(from, to)), range });
        }
    }
    return out;
}

// ---- reader -----------------------------------------------------------------------

export interface ReadAloud {
    /** Open TTS (if closed) and start reading from a DOM selection range in the current chapter. */
    startFromRange(range: Range): void;
    /** Open TTS (if closed) and start reading from an EPUB CFI (e.g. an existing highlight). */
    startFromCfi(cfi: string): void;
    /** Where reading aloud is, to come back to after a jump; null when it isn't reading. */
    mark(): ReadingMark | null;
    /**
     * Goes to a note (show) and, if reading aloud, reads only that, then
     * stops. index: its chapter; find: its elements there.
     */
    toNote(show: () => Promise<unknown>, index: number, find: (doc: Document) => Element[] | null): Promise<void>;
    /**
     * Goes back (show) and carries on from the sentence marked. Paused by hand
     * since, it stays paused there; closed since, only the page goes back.
     */
    backTo(mark: ReadingMark, show: () => Promise<unknown>): Promise<void>;
    /** Forward a keydown event (including from chapter iframes) to TTS shortcuts; true if consumed. */
    handleKey(e: KeyboardEvent): boolean;
}

/** A sentence being read, found again by its text and place in its chapter. */
export interface ReadingMark {
    chapter: number;
    sentences: Chunk[];
    at: number;
    /** Which opening of the read-aloud bar it's from. */
    session: number;
}

/** First sentence whose range ends at or after `range`'s start point; 0 on document mismatch. */
export function sentenceIndexForRange(sentences: Sentence[], range: Range): number {
    try {
        const i = sentences.findIndex((s) => range.comparePoint(s.range.endContainer, s.range.endOffset) >= 0);
        return i < 0 ? 0 : i;
    } catch {
        return 0;
    }
}

export function setupReadAloud(deps: ReadAloudDeps): ReadAloud {
    const { rendition, book } = deps;
    let chapter = -1; // the spine index the sentences are from
    let contents: EpubJS.Contents | null = null;
    let sentences: Sentence[] = [];
    // The chapter loaded off screen that the sentences are from, after
    // reading on hidden; null when they're from the one on screen.
    let detached: EpubJS.Section | null = null;
    let fallbackCfi: string | null = null; // the epub.js highlight, where CSS highlights aren't supported

    /** Reading only this note: its chapter, and its elements there. */
    let note: { chapter: number; find: (doc: Document) => Element[] | null } | null = null;
    /** Counts the times the bar was closed. */
    let session = 0;
    /** A jump to a note or back from one: the page is on its way, and what to read there comes with it. */
    let travel: Promise<void> | null = null;

    /** The sentences of the note being read, of all its chapter's. */
    function ofNote(all: Sentence[], doc: Document): Sentence[] {
        const blocks = note?.find(doc) ?? [];
        return all.filter((s) => blocks.some((b) => s.range.intersectsNode(b)));
    }

    const lang = (): string => deps.lang() || contents?.document.documentElement.lang || "";

    /** A chapter that's laid out, by its place in the spine. Two can share a screen (reader-run.ts). */
    const laidOut = (index: number): EpubJS.Contents | null => rendition.getContents().find((c) => c.sectionIndex === index) ?? null;
    /** The chapter being read is on screen, if only its last page or its first. */
    const shows = (loc: EpubJS.Location): boolean => loc.start.index === chapter || loc.end.index === chapter;

    /** A chapter on screen (the one the screen starts in), split into sentences. False if there's none. */
    function loadChapter(index = deps.location()?.start.index): boolean {
        if (index === undefined) return false;
        const found = laidOut(index);
        if (!found) return false;
        contents = found;
        dropDetached(index);
        chapter = index;
        sentences = sentencesOf(contents.document, lang());
        if (note && note.chapter !== index) note = null;
        if (note) sentences = ofNote(sentences, contents.document);
        return true;
    }

    /** The first sentence that isn't wholly before the page on screen. */
    function firstOnPage(): number {
        const loc = deps.location();
        try {
            // A chapter that starts on this screen is all still to read.
            const start = loc?.start.index === chapter ? rendition.getRange(loc.start.cfi) : undefined;
            if (!start) return 0;
            const i = sentences.findIndex((s) => start.comparePoint(s.range.endContainer, s.range.endOffset) >= 0);
            return i < 0 ? sentences.length : i;
        } catch {
            // A stale CFI or mismatched document: start from the chapter's first sentence.
            return 0;
        }
    }

    /**
     * The first sentence that begins on the page on screen, for a reader who
     * turned to it: the one running over from the page before would turn it
     * back. With none, the one that covers it.
     */
    function firstBegun(): number {
        const from = firstOnPage();
        for (let i = from; i < sentences.length && where(sentences[i]) === 0; i++) if (startShows(sentences[i])) return i;
        return from;
    }

    /** Whether a word is on the page on screen; null when it has no box to tell by. */
    function wordShows(word: Range): boolean | null {
        const box = deps.container?.()?.getBoundingClientRect();
        const r = rangeRectsInViewport(word)[0];
        if (!box || !r || r.right <= r.left || r.bottom <= r.top) return null;
        const x = (r.left + r.right) / 2;
        const y = (r.top + r.bottom) / 2;
        return x > box.left && x < box.right && y > box.top && y < box.bottom;
    }

    const startShows = (s: Sentence): boolean => {
        for (const w of wordsOf(s.range)) {
            const shows = wordShows(w.range);
            if (shows !== null) return shows;
        }
        return true;
    };

    /** How far into s the page on screen ends; null when it ends on it (or isn't on it at all). */
    function pageEnd(s: Sentence): number | null {
        let next: number | null = null;
        for (const w of wordsOf(s.range).reverse()) {
            const shows = wordShows(w.range);
            if (shows) return next;
            if (shows === false) next = w.at;
        }
        return null;
    }

    /** The chapter's document on screen, if there is one. */
    const onScreen = (): Document | null => {
        const loc = deps.location();
        const index = !loc || shows(loc) ? chapter : loc.start.index;
        return (laidOut(index) ?? rendition.getContents()[0])?.document ?? null;
    };

    /** The chapter on screen was rendered again (a new size): the sentences are from the old document. */
    const stale = (): boolean => !detached && !!contents && onScreen() !== contents.document;

    /**
     * -1: before the page on screen, 1: after it, 0: on it. 0 too for a
     * sentence from a document that is no longer on screen: there's no
     * telling, and nothing should move for it.
     */
    function where(s: Sentence): -1 | 0 | 1 {
        const loc = deps.location();
        if (!loc || !shows(loc)) return 1;
        if (s.range.startContainer.ownerDocument !== onScreen()) return 0;
        try {
            const start = loc.start.index === chapter ? rendition.getRange(loc.start.cfi) : undefined;
            const end = loc.end.index === chapter ? rendition.getRange(loc.end.cfi) : undefined;
            if (start && start.comparePoint(s.range.endContainer, s.range.endOffset) < 0) return -1;
            if (end && end.comparePoint(s.range.startContainer, s.range.startOffset) > 0) return 1;
        } catch {
            return 0; // a location from a document that has since gone
        }
        return 0;
    }

    /**
     * The chapter on screen split again, with the sentence being read found in
     * it: carries on without starting that sentence over. False if there's no
     * chapter on screen.
     */
    function resync(n: Narrator<Sentence>): boolean {
        const before = sentences;
        const at = n.current ? before.indexOf(n.current) : -1;
        const was = chapter;
        const loc = deps.location();
        if (!loadChapter(loc && shows(loc) ? chapter : undefined)) return false;
        if (chapter !== was) n.load(sentences, firstOnPage());
        else n.rebase(sentences, at >= 0 ? matching(before, at, sentences) : sentences.length);
        return true;
    }

    // ---- following the page ----

    let waiters: ((loc: EpubJS.Location | null) => void)[] = [];
    const waitRelocated = (): Promise<EpubJS.Location | null> =>
        new Promise((resolve) => {
            const t = setTimeout(() => done(null), 4000);
            const done = (loc: EpubJS.Location | null): void => {
                clearTimeout(t);
                waiters = waiters.filter((w) => w !== done);
                resolve(loc);
            };
            waiters.push(done);
        });

    const EPUB_SCROLL_PAD = "--epub-scroll-pad-bottom";
    let ownScrollTimer: ReturnType<typeof setTimeout> | null = null;

    function clearOwnScroll(): void {
        if (ownScrollTimer) {
            clearTimeout(ownScrollTimer);
            ownScrollTimer = null;
        }
    }

    function markOwnScroll(): void {
        clearOwnScroll();
        const reduceMotion = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches ?? false;
        ownScrollTimer = setTimeout(() => {
            ownScrollTimer = null;
        }, reduceMotion ? 400 : 900);
    }

    /**
     * In scrolled mode, smoothly scrolls the chapter container so the entire
     * sentence sits inside the unobstructed viewport with wiggle room. Returns
     * true if scrolled mode handled it (whether or not a scroll was needed).
     */
    function scrollSentence(s: Sentence): boolean {
        const host = deps.container?.() ?? null;
        if (!deps.scrolled?.() || !host) {
            clearScrollPadding(host, EPUB_SCROLL_PAD);
            return false;
        }
        const sc = host.querySelector<HTMLElement>(".epub-container");
        if (!sc) return false;
        if (scrollRangeIntoView(sc, s.range, { padTarget: host, padProp: EPUB_SCROLL_PAD })) {
            markOwnScroll();
        }
        return true;
    }

    async function bringOnScreen(s: Sentence): Promise<void> {
        // Not while the page is following the sentence after a relayout: it's going there.
        if (following || travel || stale()) return;
        if (scrollSentence(s)) return;
        await toStart(s);
        if (!deps.scrolled?.() && narrator?.current === s) pages.watch(s);
    }

    /** The page s starts on. */
    async function toStart(s: Sentence): Promise<void> {
        for (let i = 0; i < 5 && !following && !travel && !stale() && where(s) > 0; i++) {
            const moved = waitRelocated();
            deps.turnForward();
            if (!(await moved)) return;
        }
        if (following || travel || stale() || startShows(s)) return;
        const cfi = cfiOf(s);
        if (!cfi) return;
        const moved = waitRelocated();
        await rendition.display(cfi);
        await moved;
    }

    /** Turns the page as the voice gets to the end of it, in a sentence that goes on. */
    const pages = setupPageFollow<Sentence>({
        progress: () => (document.hidden || detached || following || travel || deps.scrolled?.() || stale() ? null : (narrator?.progress ?? null)),
        cut: pageEnd,
        turn: async () => {
            const moved = waitRelocated();
            deps.turnForward();
            return !!(await moved);
        },
    });

    // ---- highlight ----

    function clearHighlight(): void {
        const w = contents?.window as (Window & { CSS?: typeof CSS }) | undefined;
        w?.CSS?.highlights?.delete(HIGHLIGHT);
        if (fallbackCfi) {
            rendition.annotations.remove(fallbackCfi, "highlight");
            fallbackCfi = null;
        }
    }

    function highlight(s: Sentence): void {
        clearHighlight();
        const w = contents?.window as (Window & { CSS?: typeof CSS; Highlight?: typeof Highlight }) | undefined;
        if (w?.CSS?.highlights && w.Highlight) {
            w.CSS.highlights.set(HIGHLIGHT, new w.Highlight(s.range));
            return;
        }
        if (!contents) return;
        try {
            fallbackCfi = contents.cfiFromRange(s.range);
            const accent = getComputedStyle(document.documentElement).getPropertyValue("--accent").trim();
            rendition.annotations.highlight(fallbackCfi, {}, undefined, "cf-tts-hl", { fill: accent, "fill-opacity": "0.25" });
        } catch {
            fallbackCfi = null;
        }
    }

    // ---- reading on with the page hidden ----

    /** Done with the chapter loaded off screen (kept if it's the one now on screen). */
    function dropDetached(onScreen: number): void {
        if (detached && detached !== book.spine.get(onScreen)) detached.unload();
        detached = null;
    }

    /** The previous chapter with text, loaded off screen at its last sentence. False at book start. */
    async function prevHidden(n: Narrator<Sentence>): Promise<boolean> {
        for (let i = chapter - 1; i >= 0; i--) {
            const section = book.spine.get(i);
            if (!section) continue;
            try {
                await section.load(book.load.bind(book));
            } catch {
                continue;
            }
            const found = section.document ? sentencesOf(section.document, lang()) : [];
            if (!found.length) {
                section.unload();
                continue;
            }
            clearHighlight();
            if (detached) detached.unload();
            contents = null;
            detached = section;
            chapter = i;
            sentences = found;
            n.load(sentences, sentences.length - 1);
            return true;
        }
        return false;
    }

    /** The next chapter with text, loaded off screen. False at the end of the book. */
    async function nextHidden(n: Narrator<Sentence>): Promise<boolean> {
        const count = book.spine.length ?? 0;
        for (let i = chapter + 1; i < count; i++) {
            const section = book.spine.get(i);
            if (!section) continue;
            try {
                await section.load(book.load.bind(book));
            } catch {
                continue; // a chapter that can't be read is passed over
            }
            const found = section.document ? sentencesOf(section.document, lang()) : [];
            if (!found.length) {
                section.unload();
                continue;
            }
            clearHighlight();
            if (detached) detached.unload();
            contents = null;
            detached = section;
            chapter = i;
            sentences = found;
            n.load(sentences, 0);
            return true;
        }
        return false;
    }

    /**
     * The page goes to the sentence being read, which is highlighted: when the
     * page is shown again, and after a relayout. show: go to it even if the
     * last known location says it's on screen (text moved inside the page
     * since, and no "relocated" said so).
     */
    let following = false;
    let pending: boolean | null = null; // asked again meanwhile (show or not)
    async function follow(n: Narrator<Sentence>, show: boolean): Promise<void> {
        if (travel) return; // it says what to read once it's there
        if (following) {
            pending = (pending ?? false) || show;
            return;
        }
        following = true;
        try {
            for (let next: boolean | null = show; next !== null; next = pending) {
                pending = null;
                await followOnce(n, next);
            }
        } finally {
            following = false;
            if (n.current && !deps.scrolled?.()) pages.watch(n.current);
        }
    }

    /** Where s is, from the chapter it was read from; "" if that's gone. */
    function cfiOf(s: Sentence): string {
        try {
            return detached ? detached.cfiFromRange(s.range) : (contents?.cfiFromRange(s.range) ?? "");
        } catch {
            return "";
        }
    }

    async function followOnce(n: Narrator<Sentence>, show: boolean): Promise<void> {
        // Reading may move on to another chapter meanwhile: then again.
        for (let tries = 0; tries < 3; tries++) {
            if (!detached) {
                // epub.js is rendering the chapter again: once it's there.
                if (!onScreen() && !(await waitRelocated())) return;
                if (stale() && !resync(n)) return;
            }
            const cur = n.current;
            if (!cur) return;
            const from = detached;
            if (!from && !show && where(cur) === 0) {
                highlight(cur);
                scrollSentence(cur);
                return;
            }
            const cfi = cfiOf(cur);
            if (!cfi || travel) return;
            const moved = waitRelocated();
            await rendition.display(cfi);
            await moved;
            if (detached !== from) continue;
            if (from) {
                const before = sentences;
                const at = n.current ? before.indexOf(n.current) : -1;
                if (!loadChapter(from.index)) return;
                if (at >= 0) n.rebase(sentences, matching(before, at, sentences));
            } else if (stale() && !resync(n)) return;
            if (n.current) {
                highlight(n.current);
                scrollSentence(n.current);
            }
            return;
        }
    }

    // ---- read aloud ----

    /** turnedTo: the reader went to this page while it was reading. */
    const startHere = (n: Narrator<Sentence>, turnedTo = false): boolean | "loading" => {
        if (!deps.location() || !rendition.getContents()[0]) return "loading";
        note = null;
        // Between chapters: the place is in one that isn't drawn yet.
        if (!loadChapter()) return "loading";
        n.load(sentences, turnedTo ? firstBegun() : firstOnPage());
        return true;
    };

    const controls = setupReadAloudControls<Sentence>({
        lang,
        startHere: (n) => startHere(n),
        onChunk: async (s): Promise<void> => {
            pages.stop();
            await pages.settled(); // else the page would be turned twice
            const offScreen = document.hidden || !!detached;
            if (narrator?.playing && (deps.onHeard || (offScreen && deps.onReadOffScreen))) {
                const cfi = cfiOf(s);
                if (cfi) {
                    deps.onHeard?.(cfi);
                    if (offScreen) deps.onReadOffScreen?.(cfi);
                }
            }
            // Hidden, or the page is following: it moves when it's shown.
            if (offScreen || following || travel) return;
            // Rendered again since (resumed after a resize): this sentence in the chapter as it is now.
            if (stale() && narrator) return follow(narrator, false);
            highlight(s);
            await bringOnScreen(s);
        },
        excerpt: () => !!note,
        onStart: async (n) => {
            if (note) return false; // its first sentence again
            if (document.hidden || detached) return prevHidden(n);
            for (let i = chapter - 1; i >= 0; i--) {
                const prev = book.spine.get(i);
                if (!prev) continue;
                const moved = waitRelocated();
                await rendition.display(prev.href);
                if (!(await moved)) return false;
                if (!loadChapter()) return false;
                if (!sentences.length) continue;
                n.load(sentences, sentences.length - 1);
                return true;
            }
            return false;
        },
        onEnd: async (n) => {
            pages.stop();
            await pages.settled();
            if (travel) {
                await travel;
                return !!n.current;
            }
            if (note) return false; // read: that was all
            if (document.hidden || detached) return nextHidden(n);
            const loc = deps.location();
            if (!loc) return false;
            const was = chapter;
            // The next chapter starts on this very screen.
            if (loc.end.index !== undefined && loc.end.index > was && loadChapter(loc.end.index)) {
                n.load(sentences, 0);
                return true;
            }
            if (loc.atEnd) return false;
            let advanced = false;
            // Through the chapter's last pages to the next one.
            for (let i = 0; i < 50; i++) {
                const moved = waitRelocated();
                deps.turnForward();
                const now = await moved;
                if (!now) break;
                if ((now.end.index ?? now.start.index) !== was) {
                    advanced = true;
                    break;
                }
            }
            // Scrolled mode (scrollBy doesn't always emit relocated) or a chapter
            // with >50 screens remaining: jump straight to the next spine section
            // rather than looping back to sentence 0 of the same chapter.
            if (!advanced) {
                const next = book.spine.get(was + 1);
                if (!next) return false;
                const moved = waitRelocated();
                await rendition.display(next.href);
                const now = await moved;
                if (!now || now.start.index === was) return false;
            }
            // Where its first page came up, beside this one's last or on its own.
            const here = deps.location();
            const next = here && here.start.index === was ? here.end.index : here?.start.index;
            if (!loadChapter(next) || chapter === was) return false;
            n.load(sentences, 0);
            return true;
        },
        onClose: () => {
            session++;
            note = null;
            pages.stop();
            clearHighlight();
            clearOwnScroll();
            clearScrollPadding(deps.container?.() ?? null, EPUB_SCROLL_PAD);
        },
        onVisible: (n) => void follow(n, false),
        mediaInfo: deps.mediaInfo,
        toast: deps.toast,
        onPlaying: deps.onPlaying,
    });
    const narrator = controls?.narrator ?? null;
    if (!controls || !narrator) {
        return {
            startFromRange() {},
            startFromCfi() {},
            mark: () => null,
            toNote: async (show) => void (await show()),
            backTo: async (_, show) => void (await show()),
            handleKey: () => false,
        };
    }

    deps.onRelocated((loc) => {
        const ours = waiters.length > 0;
        for (const w of [...waiters]) w(loc);
        if (travel) return;
        // The chapter rendered again (a new size, another flow): the same
        // sentence, in the new document, and the page goes to it if it's off.
        if (narrator.current && shows(loc) && stale()) {
            if (narrator.playing && !document.hidden) void follow(narrator, false);
            else resync(narrator);
            return;
        }
        if (ours || following || !narrator.playing) return;
        // Ignore epub.js's debounced relocated fired by our own smooth scroll in scrolled mode.
        if (ownScrollTimer && shows(loc)) return;
        // The reader moved (a page turn, a jump): carry on from there unless
        // the sentence being read is still on screen (a resize, new settings).
        const cur = narrator.current;
        if (cur && shows(loc) && where(cur) === 0) {
            pages.moved(true);
            return;
        }
        startHere(narrator, true);
    });

    // New settings move the text inside the page, often without a
    // "relocated": the page goes to the sentence being read.
    deps.onRelayout(() => {
        if (narrator.playing && !document.hidden && !detached) void follow(narrator, true);
    });

    /** Shows a place, holding everything else that moves the page or picks what to read; then does what's to be done there. */
    async function go(show: () => Promise<unknown>, there: () => void): Promise<void> {
        pages.stop();
        let arrived!: () => void;
        const mine = new Promise<void>((resolve) => (arrived = resolve));
        travel = mine;
        try {
            await pages.settled();
            const moved = waitRelocated();
            await show();
            await moved;
        } finally {
            // Another jump since: that one's to say.
            const last = travel === mine;
            if (last) travel = null;
            try {
                if (last) there();
            } finally {
                arrived();
            }
        }
    }

    return {
        mark() {
            const at = narrator.current ? sentences.indexOf(narrator.current) : -1;
            return narrator.playing && at >= 0 ? { chapter, sentences, at, session } : null;
        },
        async toNote(show, index, find) {
            if (!narrator.playing) return void (await show());
            const from = session;
            await go(show, () => {
                if (!narrator.playing || session !== from) return;
                clearHighlight();
                note = { chapter: index, find };
                if (loadChapter(index) && sentences.length) narrator.load(sentences, 0);
                else startHere(narrator, true);
            });
        },
        async backTo(mark, show) {
            if (mark.session !== session) return void (await show());
            await go(show, () => {
                if (mark.session !== session) return;
                // Stopped by itself at the note's end, or still reading: it goes on.
                const goOn = narrator.playing || (!!note && !narrator.current);
                clearHighlight();
                note = null;
                if (!loadChapter(mark.chapter)) {
                    if (narrator.playing) startHere(narrator, true);
                    return;
                }
                narrator.load(sentences, matching(mark.sentences, mark.at, sentences));
                if (goOn) narrator.play();
                else if (narrator.current) {
                    highlight(narrator.current);
                    void bringOnScreen(narrator.current);
                }
            });
        },
        startFromRange(range) {
            controls.startFrom((n) => {
                note = null;
                if (!deps.location() || !rendition.getContents()[0]) return "loading";
                const doc = range.startContainer.ownerDocument;
                if (!loadChapter(rendition.getContents().find((c) => c.document === doc)?.sectionIndex)) return false;
                if (!sentences.length) return false;
                n.load(sentences, sentenceIndexForRange(sentences, range));
                return true;
            });
        },
        startFromCfi(cfi) {
            controls.startFrom(async (n) => {
                note = null;
                let range: Range | undefined;
                try {
                    range = rendition.getRange(cfi);
                } catch {
                    range = undefined;
                }
                if (!range) {
                    const moved = waitRelocated();
                    await rendition.display(cfi);
                    await moved;
                    try {
                        range = rendition.getRange(cfi);
                    } catch {
                        range = undefined;
                    }
                }
                if (!loadChapter(book.spine.get(cfi)?.index) || !sentences.length) return false;
                n.load(sentences, range ? sentenceIndexForRange(sentences, range) : firstOnPage());
                return true;
            });
        },
        handleKey: (e) => controls.handleKey(e),
    };
}

/**
 * The index in next of the sentence at in before: the same chapter split
 * again, as rendered (where text the book hides isn't read, so the lists
 * can differ a little). The same text nearest the same place, else the
 * same place.
 */
export function matching(before: Chunk[], at: number, next: Chunk[]): number {
    const text = before[at]?.text;
    const same = (i: number): boolean => i >= 0 && i < next.length && next[i].text === text;
    for (let d = 0; d < next.length; d++) {
        if (same(at - d)) return at - d;
        if (same(at + d)) return at + d;
    }
    return Math.min(at, next.length);
}
