/**
 * Read aloud in the EPUB reader (web/reader.ts): the chapter on screen is
 * split into sentences, each tied to its DOM range, and read from the page
 * the reader is on (controls: tts-controls.ts). The sentence being read is
 * highlighted, the page turns when it runs off the screen, and the next
 * chapter follows the last sentence.
 *
 * Chapters live in sandboxed iframes without scripts; this only reads their
 * DOM and sets highlights on them from here (CSS Custom Highlights, or
 * epub.js's own highlight layer where those aren't supported).
 *
 * With the page hidden (the screen locked), epub.js can't turn pages (it
 * works in animation frames, which a hidden page doesn't get), so reading
 * goes on through the chapters' text loaded off screen, the way search reads
 * them, and the page catches up when it's shown again.
 */

import { sentenceSpans, speakable } from "./sentences.js";
import { setupReadAloudControls } from "./tts-controls.js";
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
    /** Fires on every "relocated". */
    onRelocated: (cb: (loc: EpubJS.Location) => void) => void;
    toast: (msg: string) => void;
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

export function setupReadAloud(deps: ReadAloudDeps): void {
    const { rendition, book } = deps;
    let chapter = -1; // the spine index the sentences are from
    let contents: EpubJS.Contents | null = null;
    let sentences: Sentence[] = [];
    // The chapter loaded off screen that the sentences are from, after
    // reading on hidden; null when they're from the one on screen.
    let detached: EpubJS.Section | null = null;
    let fallbackCfi: string | null = null; // the epub.js highlight, where CSS highlights aren't supported

    const lang = (): string => deps.lang() || contents?.document.documentElement.lang || "";

    /** The chapter on screen, split into sentences. False if there's none. */
    function loadChapter(): boolean {
        const loc = deps.location();
        contents = rendition.getContents()[0] ?? null;
        if (!contents || !loc) return false;
        dropDetached(loc.start.index);
        chapter = loc.start.index;
        sentences = sentencesOf(contents.document, lang());
        return true;
    }

    /** The first sentence that isn't wholly before the page on screen. */
    function firstOnPage(): number {
        const loc = deps.location();
        const start = loc ? rendition.getRange(loc.start.cfi) : undefined;
        if (!start) return 0;
        const i = sentences.findIndex((s) => start.comparePoint(s.range.endContainer, s.range.endOffset) >= 0);
        return i < 0 ? sentences.length : i;
    }

    /** -1: before the page on screen, 1: after it, 0: on it. */
    function where(s: Sentence): -1 | 0 | 1 {
        const loc = deps.location();
        if (!loc || loc.start.index !== chapter) return 1;
        const start = rendition.getRange(loc.start.cfi);
        const end = rendition.getRange(loc.end.cfi);
        if (start && start.comparePoint(s.range.endContainer, s.range.endOffset) < 0) return -1;
        if (end && end.comparePoint(s.range.startContainer, s.range.startOffset) > 0) return 1;
        return 0;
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

    async function bringOnScreen(s: Sentence): Promise<void> {
        for (let i = 0; i < 5 && where(s) > 0; i++) {
            const moved = waitRelocated();
            deps.turnForward();
            if (!(await moved)) return;
        }
    }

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

    /** Shown again: the page goes to the sentence being read, which is highlighted. */
    let catchingUp = false;
    async function catchUp(n: Narrator<Sentence>): Promise<void> {
        if (catchingUp) return;
        catchingUp = true;
        try {
            // Reading may move on to another chapter meanwhile: then again.
            for (let tries = 0; tries < 3; tries++) {
                const cur = n.current;
                if (!cur) return;
                const from = detached;
                if (!from && where(cur) === 0) {
                    highlight(cur);
                    return;
                }
                let cfi: string;
                try {
                    cfi = from ? from.cfiFromRange(cur.range) : (contents?.cfiFromRange(cur.range) ?? "");
                } catch {
                    cfi = "";
                }
                if (!cfi) return;
                const moved = waitRelocated();
                await rendition.display(cfi);
                await moved;
                if (detached !== from) continue;
                const before = sentences;
                const at = n.current ? before.indexOf(n.current) : -1;
                if (!loadChapter()) return;
                if (at >= 0) n.rebase(sentences, matching(before, at, sentences));
                if (n.current) highlight(n.current);
                return;
            }
        } finally {
            catchingUp = false;
        }
    }

    // ---- read aloud ----

    const startHere = (n: Narrator<Sentence>): boolean => {
        if (!loadChapter()) return false;
        n.load(sentences, firstOnPage());
        return true;
    };

    const narrator = setupReadAloudControls<Sentence>({
        lang,
        startHere,
        onChunk: async (s) => {
            // Hidden, or the page is catching up: it moves when it's shown.
            if (document.hidden || detached || catchingUp) return;
            highlight(s);
            await bringOnScreen(s);
        },
        onEnd: async (n) => {
            if (document.hidden || detached) return nextHidden(n);
            const loc = deps.location();
            if (!loc || loc.atEnd) return false;
            const was = chapter;
            // Through the chapter's last pages to the next one.
            for (let i = 0; i < 50; i++) {
                const moved = waitRelocated();
                deps.turnForward();
                const now = await moved;
                if (!now) return false;
                if (now.start.index !== was) break;
            }
            if (!loadChapter()) return false;
            n.load(sentences, 0);
            return true;
        },
        onClose: clearHighlight,
        onVisible: (n) => void catchUp(n),
        mediaInfo: deps.mediaInfo,
        toast: deps.toast,
    });
    if (!narrator) return;

    deps.onRelocated((loc) => {
        const ours = waiters.length > 0;
        for (const w of [...waiters]) w(loc);
        if (ours || catchingUp || !narrator.playing) return;
        // The reader moved (a page turn, a jump): carry on from there unless
        // the sentence being read is still on screen (a resize, new settings).
        const cur = narrator.current;
        if (cur && loc.start.index === chapter && where(cur) === 0) return;
        startHere(narrator);
    });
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
