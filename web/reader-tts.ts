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
 */

import { sentenceSpans, speakable } from "./sentences.js";
import { setupReadAloudControls } from "./tts-controls.js";
import type { Chunk, Narrator } from "./tts.js";

interface Sentence extends Chunk {
    range: Range;
}

export interface ReadAloudDeps {
    rendition: EpubJS.Rendition;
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
    const { rendition } = deps;
    let chapter = -1; // the spine index the sentences are from
    let contents: EpubJS.Contents | null = null;
    let sentences: Sentence[] = [];
    let fallbackCfi: string | null = null; // the epub.js highlight, where CSS highlights aren't supported

    const lang = (): string => deps.lang() || contents?.document.documentElement.lang || "";

    /** The chapter on screen, split into sentences. False if there's none. */
    function loadChapter(): boolean {
        const loc = deps.location();
        contents = rendition.getContents()[0] ?? null;
        if (!contents || !loc) return false;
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
            highlight(s);
            await bringOnScreen(s);
        },
        onEnd: async (n) => {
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
        toast: deps.toast,
    });
    if (!narrator) return;

    deps.onRelocated((loc) => {
        const ours = waiters.length > 0;
        for (const w of [...waiters]) w(loc);
        if (ours || !narrator.playing) return;
        // The reader moved (a page turn, a jump): carry on from there unless
        // the sentence being read is still on screen (a resize, new settings).
        const cur = narrator.current;
        if (cur && loc.start.index === chapter && where(cur) === 0) return;
        startHere(narrator);
    });
}
