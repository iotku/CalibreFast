/**
 * Read aloud in the EPUB reader (web/reader.ts): the chapter on screen is
 * split into sentences, each tied to its DOM range, and spoken from the
 * page the reader is on by the narrator (tts.ts). The sentence being spoken
 * is highlighted, the page turns when it runs off the screen, and the next
 * chapter follows the last sentence.
 *
 * Chapters live in sandboxed iframes without scripts; this only reads their
 * DOM and sets highlights on them from here (CSS Custom Highlights, or
 * epub.js's own highlight layer where those aren't supported).
 */

import { byId, maybeId } from "./dom.js";
import { getSettings, setSettings } from "./reader-settings.js";
import { browserEngine, browserSpeechAvailable, Narrator, type Chunk } from "./tts.js";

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

/** A chunk this long is split further (some engines cut off long ones). */
const MAX_CHUNK = 280;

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

/** Where to split a too-long piece: after punctuation, else a space, before max. */
function splitPoint(text: string, max: number): number {
    const head = text.slice(0, max);
    const punct = Math.max(head.lastIndexOf(", "), head.lastIndexOf("; "), head.lastIndexOf(": "), head.lastIndexOf("— "));
    if (punct > max / 3) return punct + 1;
    const space = head.lastIndexOf(" ");
    return space > max / 3 ? space : max;
}

/**
 * Intl.Segmenter ends a sentence at any full stop before a capital, so
 * "Mr. Knightley" or "J. R. R. Tolkien" come out in pieces, each spoken
 * with a pause after it. A piece ending in a title, a short abbreviation
 * or an initial is joined to the next; so is one followed by a lowercase
 * letter ("e.g. this").
 */
const ABBREVIATION = /(?:^|[\s(“"‘'])(?:Mr|Mrs|Ms|Mx|Dr|St|Sr|Jr|Prof|Rev|Hon|Capt|Col|Gen|Lt|Sgt|Mt|No|Nos|Vol|vs|etc|e\.g|i\.e|cf|p|pp|ch|[\p{Lu}])\.\s*$/u;

function joinAbbreviations(text: string, pieces: number[][]): number[][] {
    const out: number[][] = [];
    for (const p of pieces) {
        const prev = out[out.length - 1];
        if (prev) {
            const before = text.slice(prev[0], prev[1]);
            const next = text.slice(p[0], p[1]).trimStart();
            if (ABBREVIATION.test(before) || /^\p{Ll}/u.test(next)) {
                prev[1] = p[1];
                continue;
            }
        }
        out.push([p[0], p[1]]);
    }
    return out;
}

const speakable = (s: string): string =>
    s
        .replace(/[­​-‍⁠﻿]/g, "")
        .replace(/\s+/g, " ")
        .trim();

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

    let segmenter: Intl.Segmenter | null = null;
    try {
        segmenter = new Intl.Segmenter(lang || undefined, { granularity: "sentence" });
    } catch {
        // No Intl.Segmenter (old browsers): a sentence is a block.
    }

    const out: Sentence[] = [];
    for (const b of blocks) {
        if (!/[\p{L}\p{N}]/u.test(b.text)) continue;
        const pointAt = (offset: number): [Text, number] => {
            let i = b.nodes.length - 1;
            while (i > 0 && b.nodes[i].at > offset) i--;
            const { node, at } = b.nodes[i];
            return [node, Math.min(offset - at, node.data.length)];
        };
        const add = (from: number, to: number): void => {
            const text = speakable(b.text.slice(from, to));
            if (!/[\p{L}\p{N}]/u.test(text)) return;
            const range = doc.createRange();
            const [sn, so] = pointAt(from);
            const [en, eo] = pointAt(to);
            try {
                range.setStart(sn, so);
                range.setEnd(en, eo);
            } catch {
                return;
            }
            out.push({ text, range });
        };
        const pieces = segmenter ? joinAbbreviations(b.text, [...segmenter.segment(b.text)].map((s) => [s.index, s.index + s.segment.length])) : [[0, b.text.length]];
        for (const [from, to] of pieces) {
            let start = from;
            while (to - start > MAX_CHUNK) {
                const cut = start + splitPoint(b.text.slice(start, to), MAX_CHUNK);
                add(start, cut);
                start = cut;
            }
            add(start, to);
        }
    }
    return out;
}

// ---- reader -----------------------------------------------------------------------

export function setupReadAloud(deps: ReadAloudDeps): void {
    if (!maybeId("tts-btn") || !maybeId("tts-bar")) return;
    const button = byId("tts-btn");
    const bar = byId("tts-bar");
    if (!browserSpeechAvailable()) {
        button.hidden = true;
        return;
    }
    const { rendition } = deps;
    const playBtn = byId("tts-play");
    const rateSel = byId("tts-rate") as HTMLSelectElement;
    const voiceSel = byId("tts-voice") as HTMLSelectElement;

    const engine = browserEngine();
    let chapter = -1; // the spine index the sentences are from
    let contents: EpubJS.Contents | null = null;
    let fallbackCfi: string | null = null; // the epub.js highlight, where CSS highlights aren't supported

    const lang = (): string => deps.lang() || contents?.document.documentElement.lang || navigator.language;

    const narrator = new Narrator<Sentence>(engine, {
        options: () => ({ rate: Math.min(Math.max(getSettings().ttsRate, 0.5), 3), voice: getSettings().ttsVoice, lang: lang() }),
        onChunk: async (s) => {
            highlight(s);
            await bringOnScreen(s);
        },
        onEnd: async () => {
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
            narrator.load(sentences, 0);
            return true;
        },
        onState: (playing) => {
            playBtn.setAttribute("aria-label", playing ? "Pause" : "Read aloud");
            playBtn.title = playing ? "Pause" : "Read aloud";
            playBtn.querySelector("use")?.setAttribute("href", playing ? "#i-pause" : "#i-play");
            button.classList.toggle("on", playing || !bar.hidden);
            void wakeLock(playing);
            if (!playing) busyRelocating = false;
        },
        onError: (err) => {
            console.error(err);
            deps.toast("Reading aloud stopped: the voice failed.");
        },
    });

    let sentences: Sentence[] = [];

    /** The chapter on screen, split into sentences. False if there's none. */
    function loadChapter(): boolean {
        const loc = deps.location();
        const all = rendition.getContents();
        contents = all[0] ?? null;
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
    let busyRelocating = false;
    const waitRelocated = (): Promise<EpubJS.Location | null> =>
        new Promise((resolve) => {
            busyRelocating = true;
            const t = setTimeout(() => done(null), 4000);
            const done = (loc: EpubJS.Location | null): void => {
                clearTimeout(t);
                waiters = waiters.filter((w) => w !== done);
                if (!waiters.length) busyRelocating = false;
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

    deps.onRelocated((loc) => {
        for (const w of [...waiters]) w(loc);
        if (busyRelocating || !narrator.playing) return;
        // The reader moved (a page turn, a jump): carry on from there unless
        // the sentence being read is still on screen (a resize, new settings).
        const cur = narrator.current;
        if (cur && loc.start.index === chapter && where(cur) === 0) return;
        startHere();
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

    // ---- keeping the screen on while reading (else the phone sleeps and speech stops) ----

    let lock: { release(): Promise<void> } | null = null;
    async function wakeLock(on: boolean): Promise<void> {
        const wl = (navigator as Navigator & { wakeLock?: { request(type: "screen"): Promise<{ release(): Promise<void> }> } }).wakeLock;
        try {
            if (on && !lock && wl) lock = await wl.request("screen");
            else if (!on && lock) {
                await lock.release();
                lock = null;
            }
        } catch {
            lock = null; // not allowed (battery saver, hidden page): read anyway
        }
    }
    document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "visible" && narrator.playing) void wakeLock(true);
    });

    // ---- controls ----

    function startHere(): void {
        if (!loadChapter()) return;
        narrator.load(sentences, firstOnPage());
    }

    function open(): void {
        bar.hidden = false;
        button.classList.add("on");
        button.setAttribute("aria-expanded", "true");
        void fillVoices();
        startHere();
        narrator.play();
    }

    function close(): void {
        narrator.pause();
        clearHighlight();
        bar.hidden = true;
        button.classList.remove("on");
        button.setAttribute("aria-expanded", "false");
    }

    button.addEventListener("click", () => (bar.hidden ? open() : close()));
    byId("tts-close").addEventListener("click", close);
    playBtn.addEventListener("click", () => {
        if (!narrator.playing && !narrator.current) startHere();
        narrator.toggle();
    });
    byId("tts-back").addEventListener("click", () => narrator.skip(-1));
    byId("tts-forward").addEventListener("click", () => narrator.skip(1));

    rateSel.value = String(getSettings().ttsRate);
    if (rateSel.value === "") rateSel.value = "1";
    rateSel.addEventListener("change", () => {
        setSettings({ ttsRate: parseFloat(rateSel.value) || 1 });
        narrator.refresh();
    });
    voiceSel.addEventListener("change", () => {
        setSettings({ ttsVoice: voiceSel.value });
        narrator.refresh();
    });

    let voicesFilled = false;
    async function fillVoices(): Promise<void> {
        if (voicesFilled) return;
        voicesFilled = true;
        const all = await engine.voices();
        const base = lang().toLowerCase().split("-")[0];
        // The book's language first, then the rest.
        const mine = all.filter((v) => v.lang.toLowerCase().split(/[-_]/)[0] === base);
        const list = mine.length ? mine : all;
        const opts = [new Option("Default voice", "")];
        for (const v of list) opts.push(new Option(`${v.label} (${v.lang})`, v.id));
        voiceSel.replaceChildren(...opts);
        voiceSel.value = list.some((v) => v.id === getSettings().ttsVoice) ? getSettings().ttsVoice : "";
    }

    addEventListener("pagehide", () => narrator.pause());
}
