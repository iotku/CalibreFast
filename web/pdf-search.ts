/**
 * In-book text search for the PDF reader (web/reader-pdf.ts).
 *
 * Uses pdf-text.ts's line builder so ligatures (NFKC), letter-spaced words,
 * geometry-inferred word spaces, and hyphenated line breaks ("exam-\nple")
 * all match cleanly, while mapping every match back to exact PDF-point
 * bounding rectangles for on-page highlighting. Pure functions, no DOM.
 */

import { linesOf, type Ch, type PdfTextItem } from "./pdf-text.js";

/** A match found on a single PDF page. */
export interface PdfSearchHit {
    page: number;
    /** Readable snippet around the match. */
    excerpt: string;
    /** Start offset of the matched text inside excerpt. */
    matchStart: number;
    /** Length of the matched text inside excerpt. */
    matchLen: number;
    /** Highlight rectangles in PDF points from the page's top left: [x0, y0, x1, y1]. */
    rects: [number, number, number, number][];
}

const EXCERPT_BEFORE = 45;
const EXCERPT_AFTER = 65;

const isWhitespace = (c: string): boolean => /\s/.test(c);
const isLetter = (c: string | undefined): boolean => c !== undefined && /\p{L}/u.test(c);
const isLowerLetter = (c: string | undefined): boolean => c !== undefined && /\p{Ll}/u.test(c);
const isHyphen = (c: string | undefined): boolean => c === "-" || c === "\u2010" || c === "\u2011";

/** Flattens a page's lines into normalized text characters while keeping item indices. */
function flattenPage(items: PdfTextItem[], page: number): Ch[] {
    const lines = linesOf(items, page);
    const raw: Ch[] = [];
    for (let li = 0; li < lines.length; li++) {
        const chars = lines[li].chars;
        if (!chars.length) continue;
        if (raw.length > 0) {
            const last = raw[raw.length - 1];
            const prev = raw[raw.length - 2];
            const firstNext = chars.find((ch) => !isWhitespace(ch.c));
            // De-hyphenate a word broken across a line end ("exam-" + "ple" -> "example").
            if (isHyphen(last?.c) && isLetter(prev?.c) && isLowerLetter(firstNext?.c)) {
                raw.pop();
            } else {
                raw.push({ c: " ", page, item: -1, i: 0 });
            }
        }
        raw.push(...chars);
    }

    // Collapse runs of whitespace into single spaces so multi-space/line-break queries match.
    const flat: Ch[] = [];
    let pendingSpace = false;
    for (const ch of raw) {
        if (isWhitespace(ch.c)) {
            if (flat.length > 0) pendingSpace = true;
            continue;
        }
        if (pendingSpace) {
            flat.push({ c: " ", page, item: -1, i: 0 });
            pendingSpace = false;
        }
        flat.push(ch);
    }
    return flat;
}

/** Merge boxes on the same baseline into clean line-level highlight rectangles. */
function mergeLineRects(boxes: [number, number, number, number][]): [number, number, number, number][] {
    if (boxes.length <= 1) return boxes;
    const sorted = [...boxes].sort((a, b) => a[1] - b[1] || a[0] - b[0]);
    const lines: [number, number, number, number][] = [];
    for (const b of sorted) {
        const last = lines[lines.length - 1];
        const overlap = last ? Math.min(last[3], b[3]) - Math.max(last[1], b[1]) : 0;
        const minH = last ? Math.min(last[3] - last[1], b[3] - b[1]) : 0;
        const gap = last ? b[0] - last[2] : Infinity;
        if (last && minH > 0 && overlap > 0.5 * minH && gap <= (b[3] - b[1]) * 1.5) {
            last[0] = Math.min(last[0], b[0]);
            last[1] = Math.min(last[1], b[1]);
            last[2] = Math.max(last[2], b[2]);
            last[3] = Math.max(last[3], b[3]);
        } else {
            lines.push([...b]);
        }
    }
    return lines;
}

/** Compute PDF-point highlight rectangles for a slice of flat characters. */
function rectsForSlice(items: PdfTextItem[], slice: Ch[]): [number, number, number, number][] {
    const spans = new Map<number, [number, number]>();
    for (const ch of slice) {
        if (ch.item < 0) continue;
        const cur = spans.get(ch.item);
        spans.set(ch.item, cur ? [Math.min(cur[0], ch.i), Math.max(cur[1], ch.i + 1)] : [ch.i, ch.i + 1]);
    }
    const boxes: [number, number, number, number][] = [];
    for (const [idx, [from, to]] of spans) {
        const it = items[idx];
        if (!it || it.h <= 0) continue;
        const len = it.str.length || 1;
        const x0 = it.x + (it.w * from) / len;
        const x1 = it.x + (it.w * Math.min(len, to)) / len;
        if (x1 <= x0) continue;
        boxes.push([x0, it.top, x1, it.top + it.h]);
    }
    return mergeLineRects(boxes);
}

/** Build a clean excerpt around text[start..end) with word-boundary snapping. */
function buildExcerpt(text: string, start: number, end: number): { excerpt: string; matchStart: number; matchLen: number } {
    let from = Math.max(0, start - EXCERPT_BEFORE);
    let to = Math.min(text.length, end + EXCERPT_AFTER);

    if (from > 0) {
        const nextSpace = text.indexOf(" ", from);
        if (nextSpace !== -1 && nextSpace < start) from = nextSpace + 1;
    }
    if (to < text.length) {
        const prevSpace = text.lastIndexOf(" ", to);
        if (prevSpace > end) to = prevSpace;
    }

    const prefix = from > 0 ? "…" : "";
    const suffix = to < text.length ? "…" : "";
    const excerpt = prefix + text.slice(from, to) + suffix;
    return {
        excerpt,
        matchStart: prefix.length + (start - from),
        matchLen: end - start,
    };
}

/**
 * Search a single PDF page's text items for case-insensitive occurrences of query.
 * Returns up to maxHits matches in reading order.
 */
export function searchPageItems(items: PdfTextItem[], page: number, query: string, maxHits = Infinity): PdfSearchHit[] {
    const needle = query.normalize("NFKC").replace(/\s+/g, " ").trim().toLowerCase();
    if (!needle || maxHits <= 0 || !items.length) return [];

    const flat = flattenPage(items, page);
    if (!flat.length) return [];

    // Build parallel text + lower-cased string with exact char-to-flat mapping so
    // Unicode case-folding that changes length (e.g. Turkish İ) never shifts indices.
    const textParts: string[] = new Array(flat.length);
    const lowerParts: string[] = new Array(flat.length);
    const lowerToFlat: number[] = [];
    for (let i = 0; i < flat.length; i++) {
        const c = flat[i].c;
        textParts[i] = c;
        const low = c.toLowerCase();
        lowerParts[i] = low;
        for (let k = 0; k < low.length; k++) lowerToFlat.push(i);
    }
    const text = textParts.join("");
    const lower = lowerParts.join("");

    const hits: PdfSearchHit[] = [];
    let pos = 0;
    while (hits.length < maxHits) {
        const found = lower.indexOf(needle, pos);
        if (found < 0) break;
        const flatStart = lowerToFlat[found];
        const flatEnd = lowerToFlat[found + needle.length - 1] + 1;
        const { excerpt, matchStart, matchLen } = buildExcerpt(text, flatStart, flatEnd);
        const rects = rectsForSlice(items, flat.slice(flatStart, flatEnd));
        hits.push({ page, excerpt, matchStart, matchLen, rects });
        pos = found + Math.max(1, needle.length);
    }
    return hits;
}
