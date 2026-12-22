/**
 * Whether a link in a book is a reference to a note (shown in a popover,
 * footnote-popup.ts) or any other link (followed). Pure: footnote-text.ts
 * reads the facts from the book. Books that say so (epub:type="noteref") are
 * taken at their word; for the many that don't, the link has to look like a
 * note's marker and lead to something that looks like that note. In doubt, it
 * is followed.
 */

/** The epub:type and role names on an element, lower case. */
export type Kinds = readonly string[];

const NOTEREF = new Set(["noteref", "doc-noteref"]);
const BACKLINK = new Set(["backlink", "referrer", "doc-backlink"]);
const NOTE = new Set(["footnote", "endnote", "rearnote", "note", "doc-footnote", "doc-endnote"]);
const LISTING = new Set(["toc", "index", "landmarks", "page-list", "loi", "lot", "doc-toc", "doc-index", "doc-pagelist"]);
const some = (kinds: Kinds, set: Set<string>): boolean => kinds.some((k) => set.has(k));
export const isBacklinkKind = (kinds: Kinds): boolean => some(kinds, BACKLINK);
export const isNoteKind = (kinds: Kinds): boolean => some(kinds, NOTE);
export const isListingKind = (kinds: Kinds): boolean => some(kinds, LISTING);

const MARK = String.raw`\d{1,4}|[*∗⁎†‡§¶‖#]{1,4}|[A-Za-z]`;
const WHOLE = new RegExp(String.raw`^([[({]?)(${MARK})[\])}]?[.:]?$`);
const LEADING = new RegExp(String.raw`^\s*[[({]?\s*(${MARK})(?![\d*∗⁎†‡§¶‖#])\s*[\])}]?\s*[.:)]?\s*`);

export interface Marker {
    /** "12" for "[12]". */
    mark: string;
    /** In square brackets, a symbol like †, or raised digits (¹²): seldom anything but a note. */
    distinct: boolean;
}

/** Superscript digits as plain ones, each in its place. */
const plainDigits = (s: string): string => s.replace(/[\u00b2\u00b3\u00b9\u2070\u2074-\u2079]/g, (c) => c.normalize("NFKC"));

/** A link's text as a note's marker: "12", "[12]", "(3)", "*", "†", "a". Null for anything else. */
export function markerOf(text: string): Marker | null {
    const tight = text.replace(/[\s\u200b\ufeff]+/g, "");
    const m = WHOLE.exec(plainDigits(tight));
    if (!m) return null;
    return { mark: m[2], distinct: m[1] === "[" || !/[\dA-Za-z]/.test(m[2]) || plainDigits(tight) !== tight };
}

/** The marker a note's text starts with ("12. See…"), and how much of the text it takes up. */
export function leadingMarker(text: string): { mark: string; length: number } | null {
    const m = LEADING.exec(plainDigits(text));
    // A letter is a marker only by itself: not the "T" of "The".
    if (!m || (/[A-Za-z]$/.test(m[0]) && /^[\p{L}\p{N}'’]/u.test(text.slice(m[0].length)))) return null;
    return { mark: m[1], length: m[0].length };
}

export interface RefFacts {
    /** Of the link, and of what tightly wraps it (<sup epub:type="noteref"><a>). */
    kinds: Kinds;
    text: string;
    /** It names a place (#id), not only a file. */
    hasId: boolean;
    /** There is text before it in its paragraph. */
    textBefore: boolean;
    /** In a table of contents, an index or the like. */
    inListing: boolean;
}

/** What a link is by itself: a note reference, maybe one (its target decides), or not. */
export function refKind(ref: RefFacts): "note" | "maybe" | "link" {
    if (!ref.hasId || ref.inListing || isBacklinkKind(ref.kinds)) return "link";
    if (some(ref.kinds, NOTEREF)) return "note";
    // A marker that starts its paragraph is the note's own, leading back to the text.
    return markerOf(ref.text) && ref.textBefore ? "maybe" : "link";
}

export interface TargetFacts {
    /** The book says it's a note. */
    isNote: boolean;
    /** It is, or holds, a heading. */
    heading: boolean;
    /** The place linked to is where the note starts, not somewhere in it. */
    atStart: boolean;
    /** It has a link back to the reference. */
    linksBack: boolean;
    /** Its text. */
    text: string;
    /** Its number in an ordered list, "" otherwise. */
    ordinal: string;
    /** The id linked to. */
    id: string;
}

/** Whether what a "maybe" link leads to is its note. raised: the link is superscript. */
export function isItsNote(ref: { text: string; raised: boolean }, target: TargetFacts): boolean {
    const marker = markerOf(ref.text);
    if (!marker || target.heading) return false;
    if (target.isNote) return true;
    if (!target.atStart) return false;
    if (target.linksBack) return true;
    // A plain number could be a page, a chapter or a verse.
    if (!ref.raised && !marker.distinct) return false;
    if (leadingMarker(target.text)?.mark === marker.mark || target.ordinal === marker.mark) return true;
    return /(foot|end|rear)-?_?note|^_?(fn|ftn|edn|en|note)[-_.]?\d/i.test(target.id) && !/ref|back/i.test(target.id);
}
