/**
 * A PDF page's text, rebuilt as paragraphs to read aloud (reader-pdf-tts.ts).
 *
 * pdf.js gives a page's text as pieces with positions, in the order the
 * PDF draws them. That is not always reading order, and the pieces don't
 * say where words or paragraphs end. Read as they come, a page sounds
 * wrong: letter-spaced headings come out letter by letter ("H E L L O"),
 * words broken at line ends come out in halves ("exam- ple"), and the
 * running header and page number are read on every page. This works it
 * out from the geometry:
 *
 * - pieces on the same baseline make a line; two columns are read left
 *   then right when the PDF interleaves them;
 * - a space goes between pieces only where there's a gap the width of
 *   one, so a word drawn letter by letter stays a word; letter-spaced
 *   words are put back together;
 * - lines join into paragraphs, with "exam-" + "ple" made "example";
 *   a paragraph ends at a wider gap, an indent, a short line ending a
 *   sentence, or a change of size (a heading);
 * - page numbers, and lines in the top or bottom margin repeated on the
 *   pages next to it (running headers and footers), are left out;
 * - ligatures and other compatibility characters are spelled out (NFKC),
 *   soft hyphens and zero-width characters dropped.
 *
 * Every character keeps where it came from (page, piece, index), so a
 * sentence can be highlighted on the page. Pure functions, no DOM.
 */

/** A piece of text, in PDF points from the page's top left. */
export interface PdfTextItem {
    str: string;
    x: number;
    top: number;
    w: number;
    /** The font size (the height of a line of it). */
    h: number;
    /** pdf.js: the line ends after this piece. */
    eol: boolean;
}

/** A character and where it came from (item -1: a space put in here). */
export interface Ch {
    c: string;
    page: number;
    item: number;
    i: number;
}

export interface Line {
    chars: Ch[];
    x0: number;
    x1: number;
    top: number;
    bottom: number;
    h: number;
}

export interface Paragraph {
    chars: Ch[];
}

export const textOf = (chars: Ch[]): string => chars.map((ch) => ch.c).join("");

/** A page's text pieces from pdf.js, placed in the page's viewport (scale 1: PDF points). */
export function textItems(raw: (PdfJS.TextItem | { type: string })[], vp: PdfJS.Viewport): PdfTextItem[] {
    const items: PdfTextItem[] = [];
    for (const t of raw) {
        if (!("str" in t)) continue;
        const size = Math.hypot(t.transform[2], t.transform[3]) || Math.abs(t.transform[3]) || 1;
        const [x, y] = [t.transform[4], t.transform[5]];
        const r = vp.convertToViewportRectangle([x, y - 0.2 * size, x + t.width, y + 0.8 * size]);
        items.push({ str: t.str, x: Math.min(r[0], r[2]), top: Math.min(r[1], r[3]), w: Math.abs(r[2] - r[0]), h: Math.abs(r[3] - r[1]), eol: t.hasEOL });
    }
    return items;
}

const INVISIBLE = /[­​-‍⁠﻿]/g;
const isSpace = (c: string | undefined): boolean => c !== undefined && /\s/.test(c);
const median = (xs: number[]): number => {
    if (!xs.length) return 0;
    const s = [...xs].sort((a, b) => a - b);
    return s[Math.floor(s.length / 2)];
};

/** A piece's characters, spelled out (NFKC: "ﬁ" is "fi"), each pointing at the one it came from. */
function charsOf(str: string, page: number, item: number): Ch[] {
    const out: Ch[] = [];
    let i = 0;
    for (const c of str) {
        const plain = c.replace(INVISIBLE, "").normalize("NFKC");
        for (const p of plain) out.push({ c: p, page, item, i });
        i += c.length;
    }
    return out;
}

const space = (page: number): Ch => ({ c: " ", page, item: -1, i: 0 });

// ---- lines --------------------------------------------------------------------------

/** The page's pieces grouped into lines, with spaces between words. */
export function linesOf(items: PdfTextItem[], page: number): Line[] {
    const groups: { items: { it: PdfTextItem; idx: number }[]; top: number; bottom: number; h: number }[] = [];
    let cur: (typeof groups)[number] | null = null;
    let lastX1 = 0;
    let eol = false;
    items.forEach((it, idx) => {
        const visible = it.str.replace(INVISIBLE, "").trim() !== "";
        if (!visible) {
            if (it.eol) eol = true;
            // A space piece only matters between two others on the line.
            if (!cur || !it.str) return;
        }
        const mid = it.top + it.h / 2;
        const curMid = cur ? (cur.top + cur.bottom) / 2 : 0;
        const tol = 0.5 * Math.max(it.h, cur?.h ?? 0);
        // Same baseline, and not back to the left or across a gutter (the
        // next column, or a table's next cell, is read as its own line).
        const hh = Math.max(it.h, cur?.h ?? 0);
        const sameLine = cur && !eol && Math.abs(mid - curMid) <= tol && it.x >= lastX1 - hh * 0.5 && it.x - lastX1 < 3 * hh;
        if (!sameLine) {
            if (!visible) return;
            cur = { items: [], top: it.top, bottom: it.top + it.h, h: it.h };
            groups.push(cur);
        }
        const g = cur as NonNullable<typeof cur>;
        g.items.push({ it, idx });
        if (visible) {
            g.top = Math.min(g.top, it.top);
            g.bottom = Math.max(g.bottom, it.top + it.h);
            g.h = Math.max(g.h, it.h);
            lastX1 = it.x + it.w;
        }
        eol = it.eol;
    });

    return groups.map((g) => {
        const pieces = g.items.filter(({ it }) => it.str !== "");
        const chars: Ch[] = [];
        // Gaps between pieces of one character (a word drawn letter by
        // letter): a word break is a gap well over the usual one.
        const single = (s: string): boolean => [...s.trim()].length === 1 && s.trim() === s;
        const gaps: number[] = [];
        for (let k = 1; k < pieces.length; k++) {
            const a = pieces[k - 1].it;
            const b = pieces[k].it;
            gaps.push(b.x - (a.x + a.w));
        }
        const letterGaps = gaps.filter((_, k) => single(pieces[k].it.str) && single(pieces[k + 1].it.str));
        const letterRun = median(letterGaps);
        pieces.forEach(({ it, idx }, k) => {
            if (k > 0) {
                const prev = pieces[k - 1].it;
                const gap = gaps[k - 1];
                const h = Math.max(it.h, prev.h);
                const letters = single(prev.str) && single(it.str);
                const threshold = letters ? Math.max(0.15 * h, 1.6 * letterRun) : 0.15 * h;
                if (!isSpace(chars[chars.length - 1]?.c) && !isSpace(it.str[0]) && gap > threshold) chars.push(space(page));
            }
            // A piece that is all spaced-out letters ("O N E") is one word.
            const own = charsOf(it.str, page, idx);
            chars.push(...(/^\p{L}(?: \p{L}){2,}$/u.test(it.str) ? own.filter((c) => c.c !== " ") : own));
        });
        const visible = pieces.filter(({ it }) => it.str.trim());
        return {
            chars: unspaceLetters(chars),
            x0: Math.min(...visible.map(({ it }) => it.x)),
            x1: Math.max(...visible.map(({ it }) => it.x + it.w)),
            top: g.top,
            bottom: g.bottom,
            h: g.h,
        };
    });
}

/**
 * "H E L L O  W O R L D" (letter-spaced, with the spaces in the text) is
 * "HELLO WORLD": four or more single letters of one piece, with single
 * spaces between them, lose those spaces. A run never crosses pieces: a
 * space between pieces is a word break.
 */
function unspaceLetters(chars: Ch[]): Ch[] {
    const out: Ch[] = [];
    let k = 0;
    const letter = (c: string | undefined): boolean => c !== undefined && /\p{L}/u.test(c);
    while (k < chars.length) {
        // A run: letter (space letter)+, each letter on its own.
        if (letter(chars[k].c) && !letter(chars[k - 1]?.c)) {
            const item = chars[k].item;
            let end = k;
            let n = 1;
            while (chars[end + 1]?.c === " " && chars[end + 1].item === item && chars[end + 2]?.item === item && letter(chars[end + 2]?.c) && !letter(chars[end + 3]?.c)) {
                end += 2;
                n++;
            }
            if (n >= 4 && !letter(chars[k + 1]?.c)) {
                for (let j = k; j <= end; j += 2) out.push(chars[j]);
                k = end + 1;
                continue;
            }
        }
        out.push(chars[k]);
        k++;
    }
    return out;
}

// ---- margins --------------------------------------------------------------------------

const MARGIN = 0.08;

const inMargin = (l: Line, pageH: number): boolean => l.top < pageH * MARGIN || l.bottom > pageH * (1 - MARGIN);

/** A margin line's text with its numbers taken out, to match it on other pages. */
const marginKey = (l: Line): string =>
    textOf(l.chars)
        .toLowerCase()
        .replace(/\d+/g, "#")
        .replace(/\s+/g, " ")
        .trim();

/** The page's top and bottom margin lines, to compare with the pages next to it. */
export function marginKeys(lines: Line[], pageH: number): string[] {
    return lines.filter((l) => inMargin(l, pageH)).map(marginKey);
}

const PAGE_NUMBER = /^[\s\-–—]*(?:page\s*)?(?:\d+|[ivxlcdm]+)(?:\s*(?:of|\/)\s*\d+)?[\s\-–—]*$/i;

// ---- columns -------------------------------------------------------------------------

/**
 * Lines in reading order. PDFs mostly draw a page's text in reading order;
 * some draw two columns line by line across the page. When the lines keep
 * jumping between the halves of the page, they're put in order: lines
 * across both columns above them (a title), the left column, the right
 * column, then lines across both below them.
 */
function readingOrder(lines: Line[], pageW: number): Line[] {
    const mid = pageW / 2;
    const side = (l: Line): -1 | 0 | 1 => (l.x1 <= mid + 2 ? -1 : l.x0 >= mid - 2 ? 1 : 0);
    let jumps = 0;
    for (let k = 1; k < lines.length; k++) {
        const a = side(lines[k - 1]);
        const b = side(lines[k]);
        if (a !== 0 && b !== 0 && a !== b) jumps++;
    }
    if (jumps < 3) return lines;
    const left = lines.filter((l) => side(l) === -1).sort((a, b) => a.top - b.top);
    const right = lines.filter((l) => side(l) === 1).sort((a, b) => a.top - b.top);
    const across = lines.filter((l) => side(l) === 0).sort((a, b) => a.top - b.top);
    const colTop = Math.min(left[0]?.top ?? Infinity, right[0]?.top ?? Infinity);
    return [...across.filter((l) => l.top < colTop), ...left, ...right, ...across.filter((l) => l.top >= colTop)];
}

// ---- paragraphs ------------------------------------------------------------------------

const ENDS_SENTENCE = /[.!?:…][\s"'”’»)\]]*$/;
const HYPHEN = /[\p{L}][-‐]$/u;

/** b continues a: joined with a space, or with a word's hyphen taken out. */
function joinInto(a: Ch[], b: Ch[], page: number): void {
    while (a.length && isSpace(a[a.length - 1].c)) a.pop();
    const head = textOf(b.slice(0, 2));
    if (HYPHEN.test(textOf(a.slice(-2))) && /^\p{Ll}/u.test(head)) a.pop();
    else a.push(space(page));
    a.push(...b);
}

/**
 * The page's paragraphs in reading order, without its page numbers and
 * running headers and footers (margin lines whose text, numbers aside, is
 * in repeated: the margin keys of the pages next to it).
 */
export function paragraphsOf(lines: Line[], page: number, size: { w: number; h: number }, repeated: Set<string>): Paragraph[] {
    const body = readingOrder(
        lines.filter((l) => {
            if (!inMargin(l, size.h)) return true;
            const text = textOf(l.chars);
            return !PAGE_NUMBER.test(text) && !repeated.has(marginKey(l));
        }),
        size.w,
    );
    if (!body.length) return [];

    // The usual line spacing, line width and left edge (per half of the page).
    const steps: number[] = [];
    for (let k = 1; k < body.length; k++) {
        const d = body[k].top - body[k - 1].top;
        if (d > 0 && d < 3 * body[k].h) steps.push(d);
    }
    const step = median(steps) || 1.2 * median(body.map((l) => l.h));
    const half = (l: Line): number => (l.x0 < size.w / 2 ? 0 : 1);
    const leftEdge = [0, 1].map((s) => Math.min(...body.filter((l) => half(l) === s).map((l) => l.x0)));
    const width = [0, 1].map((s) => Math.max(...body.filter((l) => half(l) === s).map((l) => l.x1 - l.x0)));

    const out: Paragraph[] = [];
    let cur: Ch[] | null = null;
    let prev: Line | null = null;
    for (const l of body) {
        let breaks = !cur || !prev;
        if (prev && cur) {
            const gap = l.top - prev.top;
            const prevText = textOf(prev.chars).trim();
            const s = half(l);
            breaks =
                gap > 1.6 * step || // a blank line between
                gap < -step || // back up the page: the next column
                Math.abs(l.h - prev.h) > 0.2 * prev.h || // a heading
                (l.x0 - leftEdge[s] > 0.8 * l.h && l.x0 - prev.x0 > 0.8 * l.h) || // an indent
                (prev.x1 - prev.x0 < 0.8 * width[half(prev)] && ENDS_SENTENCE.test(prevText)); // a short last line
        }
        if (breaks) {
            cur = [...l.chars];
            out.push({ chars: cur });
        } else if (cur) {
            joinInto(cur, l.chars, page);
        }
        prev = l;
    }
    return out;
}

/** The last paragraph of a page goes on onto the next: it ends mid-sentence and the next starts in lowercase. */
export function continues(last: Paragraph, next: Paragraph): boolean {
    const a = textOf(last.chars).trimEnd();
    const b = textOf(next.chars).trimStart();
    if (!a || !b) return false;
    return !ENDS_SENTENCE.test(a) && (/^\p{Ll}/u.test(b) || HYPHEN.test(a));
}

/** next joined onto last (see continues). */
export function joined(last: Paragraph, next: Paragraph): Paragraph {
    const chars = [...last.chars];
    joinInto(chars, next.chars, next.chars[0]?.page ?? 0);
    return { chars };
}
