/**
 * Reads a note out of a chapter: the facts footnote-ref.ts decides on, the
 * elements that make up the note a link leads to, and their text. Everything
 * here only reads the book's document, which is hostile; what comes out is
 * strings and flags, from which footnote-popup.ts builds elements of our own.
 */
import { isBacklinkKind, isListingKind, isNoteKind, leadingMarker, markerOf, type RefFacts, type TargetFacts } from "./footnote-ref.js";

/** A stretch of a note's text and how it was set. href: a link, as the book wrote it. */
export interface Run {
    text: string;
    em: boolean;
    strong: boolean;
    sup: boolean;
    sub: boolean;
    code: boolean;
    href: string;
}
export type Paragraph = Run[];

/** Resolves a link in the file at path: the file and id it names in the book, or null. */
export type Resolve = (href: string, path: string) => { path: string; id: string } | null;

const BLOCKS = new Set("address article aside blockquote body caption center dd details div dl dt fieldset figcaption figure footer form h1 h2 h3 h4 h5 h6 header hr li main nav ol p pre section table tbody td tfoot th thead tr ul".split(" "));
const SKIPPED = new Set("script style head title template noscript iframe object audio video svg rt rp annotation annotation-xml input select textarea button".split(" "));
const HEADING = "h1, h2, h3, h4, h5, h6";
const EPUB_NS = "http://www.idpf.org/2007/ops";

const isBlock = (e: Element): boolean => BLOCKS.has(e.localName);
const textOf = (e: Node | null): string => (e?.textContent ?? "").trim();
const hasBlocks = (e: Element): boolean => Array.from(e.children).some(isBlock);
/** The nearest block e is in (or is); never the body. */
function blockOf(e: Element): Element | null {
    let b: Element | null = e;
    while (b && !isBlock(b)) b = b.parentElement;
    return b && b.localName !== "body" ? b : null;
}

/** An element's epub:type and role. */
function kindsOf(e: Element): string[] {
    const type = e.getAttribute("epub:type") ?? e.getAttributeNS(EPUB_NS, "type") ?? "";
    return `${type} ${e.getAttribute("role") ?? ""}`.toLowerCase().split(/\s+/).filter(Boolean);
}
function ancestor(e: Element | null, is: (e: Element) => boolean): Element | null {
    while (e && !is(e)) e = e.parentElement;
    return e;
}

/** The text in `block` before `e`. */
function textBefore(block: Element, e: Element): string {
    const r = block.ownerDocument.createRange();
    r.setStart(block, 0);
    r.setEndBefore(e);
    return r.toString().trim();
}
/** Whether `e` starts `block`: only its marker, at most, comes before it. */
function starts(block: Element, e: Element): boolean {
    if (block === e || !block.contains(e)) return true;
    const before = textBefore(block, e);
    return !before || !!markerOf(before);
}

// ---- the reference ---------------------------------------------------------

/** What a link looks like, in the chapter on screen. */
export function refFacts(a: Element, hasId: boolean): RefFacts & { raised: boolean } {
    const block = blockOf(a);
    const kinds = kindsOf(a);
    // <sup epub:type="noteref"><a>1</a></sup>, or the other way round.
    for (let p = a.parentElement; p && p !== block && textOf(p) === textOf(a); p = p.parentElement) kinds.push(...kindsOf(p));
    if (a.children.length === 1 && textOf(a.children[0]) === textOf(a)) kinds.push(...kindsOf(a.children[0]));
    return {
        kinds,
        text: a.textContent ?? "",
        hasId,
        textBefore: !!block && !!textBefore(block, a),
        inListing: !!ancestor(a, (e) => e.localName === "nav" || isListingKind(kindsOf(e))),
        raised: isRaised(a, block),
    };
}

/** Superscript: by <sup>, or the book's CSS. */
function isRaised(a: Element, block: Element | null): boolean {
    if (a.querySelector("sup")) return true;
    const css = a.ownerDocument.defaultView;
    for (let e: Element | null = a; e && e !== block; e = e.parentElement) {
        if (e.localName === "sup") return true;
        const v = css?.getComputedStyle(e).verticalAlign ?? "";
        if (v === "super" || v === "top" || v === "text-top" || parseFloat(v) > 0) return true;
    }
    const inner = a.firstElementChild;
    return !!inner && css?.getComputedStyle(inner).verticalAlign === "super";
}

/** The ids a note may link back to: the reference's own, those around it up to its paragraph, and an anchor just before it. */
export function refIds(a: Element): Set<string> {
    const ids = new Set<string>();
    const add = (e: Element): void => {
        for (const id of [e.getAttribute("id"), e.localName === "a" ? e.getAttribute("name") : null]) if (id) ids.add(id);
    };
    const block = blockOf(a);
    for (const e of a.querySelectorAll("[id], a[name]")) add(e);
    for (let e: Element | null = a; e; e = e === block ? null : e.parentElement) {
        add(e);
        const before = e === block ? null : e.previousElementSibling;
        if (before && !textOf(before)) add(before);
    }
    return ids;
}

// ---- the note --------------------------------------------------------------

/** The element a link's #id names. */
export function elementById(doc: Document, id: string): Element | null {
    return doc.getElementById(id) ?? Array.from(doc.querySelectorAll("a[name]")).find((a) => a.getAttribute("name") === id) ?? null;
}

/** The next element after e, outside it, that has text; null when loose text comes first. */
function nextWithText(e: Element): Element | null {
    if (textOf(e) && !markerOf(textOf(e))) return null;
    for (let at: Element | null = e; at && at.localName !== "body"; at = at.parentElement) {
        for (let s = at.nextSibling; s; s = s.nextSibling) {
            if (s.nodeType === Node.COMMENT_NODE || !textOf(s)) continue;
            return s.nodeType === Node.ELEMENT_NODE ? (s as Element) : null;
        }
    }
    return null;
}

/** Whether a block starts a note: its marker comes first, as a link or with an id. */
function startsNote(block: Element): boolean {
    if (isNoteKind(kindsOf(block))) return true;
    if (!leadingMarker(textOf(block))) return false;
    if (block.id && markerOf(textOf(block.firstElementChild))) return true;
    return Array.from(block.querySelectorAll("a, [id]"))
        .slice(0, 4)
        .some((e) => !textBefore(block, e) && (!textOf(e) || !!markerOf(textOf(e))));
}

/** How many more paragraphs a note may go on for. */
const MOST_MORE = 12;

/** The paragraphs after `block` that belong to its note: those up to the next note. */
function continued(block: Element): Element[] {
    const more: Element[] = [];
    let ended = false; // by another note
    let s = block.nextElementSibling;
    for (; s; s = s.nextElementSibling) {
        if (startsNote(s)) {
            ended = true;
            break;
        }
        if (s.localName === "hr" || s.matches(HEADING) || s.querySelector(HEADING)) break;
        if (textOf(s)) more.push(s);
        if (more.length > MOST_MORE) return [];
    }
    // Followed by no other note, it may be the chapter's text that goes on: only in a list of notes is it the note's.
    const before = block.previousElementSibling;
    if (!ended && !(before && !s && startsNote(before))) return [];
    // Text with references of its own is the chapter's.
    return more.some((p) => p.querySelector("sup a[href], a[href] sup")) ? [] : more;
}

/** The elements that make up the note at `target`; null when there's no telling. */
export function noteBlocks(target: Element): Element[] | null {
    const said = ancestor(target, (e) => isNoteKind(kindsOf(e)));
    if (said) return [said];
    let block = blockOf(target);
    // An anchor on its own, or straight in a container: what follows it.
    if (!block || !textOf(block) || (block !== target && hasBlocks(block) && block.localName !== "li")) {
        block = nextWithText(target);
        if (!block || !isBlock(block)) return null;
        if (isNoteKind(kindsOf(block))) return [block];
    }
    if (block.localName === "dt") {
        const all = [block];
        for (let s = block.nextElementSibling; s && s.localName === "dd"; s = s.nextElementSibling) all.push(s);
        return all;
    }
    const row = block.closest("tr");
    if (row) return [row];
    const item = block.closest("li, dd, aside");
    if (item && starts(item, block)) return [item];
    // One box to a note: all of it, not only its first paragraph.
    const box = block.parentElement;
    if (box && /^(div|section)$/.test(box.localName) && starts(box, block)) {
        const beside = [box.previousElementSibling, box.nextElementSibling];
        if (beside.some((b) => b && b.localName === box.localName && b.className === box.className && startsNote(b))) return [box];
    }
    if (block !== target || block.localName === "p") return [block, ...continued(block)];
    return [block];
}

/** What the note looks like, for telling whether it is one. */
export function targetFacts(target: Element, blocks: Element[], linksBack: (href: string) => boolean): TargetFacts {
    const first = blocks[0];
    return {
        isNote: isNoteKind(kindsOf(first)),
        heading: blocks.some((b) => b.matches(HEADING) || !!b.querySelector(HEADING)),
        atStart: starts(first, target),
        linksBack: blocks.some((b) => Array.from(b.querySelectorAll("a[href]")).some((a) => linksBack(a.getAttribute("href") ?? ""))),
        text: textOf(first),
        ordinal: ordinalOf(first),
        id: target.getAttribute("id") ?? target.getAttribute("name") ?? "",
    };
}
function ordinalOf(li: Element): string {
    const list = li.parentElement;
    if (li.localName !== "li" || list?.localName !== "ol") return "";
    let n = parseInt(list.getAttribute("start") ?? "1", 10) || 1;
    for (const s of list.children) {
        n = parseInt(s.getAttribute("value") ?? "", 10) || n;
        if (s === li) break;
        if (s.localName === "li") n++;
    }
    return String(n);
}

// ---- its text --------------------------------------------------------------

/** The longest note shown; the rest is a "Go to note" away. */
const MOST_CHARS = 6000;
/** Elements nested deeper than this are read as plain text. */
const MOST_DEEP = 100;

/**
 * A link's text that only says "back": arrows, or the words. The book writes
 * it, so no two repeats side by side may match the same character (that
 * backtracks for ages on a long run of them).
 */
export const RETURN =
    /^[\s[(]*[\u21a9\u21b5\u2934\u23ce\u2191\u2190\u2b06\u25b2\u2b11^«‹][\u21a9\u21b5\u2934\u23ce\u2191\u2190\u2b06\u25b2\u2b11^«‹\s\ufe0e\ufe0f]*(?:[\])][\])\s]*)?$|^\W*(?:back|return)(?: to (?:the )?(?:text|reference))?\W*$/iu;

/** The note's text without its marker and the link back; empty when nothing else is there. */
export function noteText(blocks: Element[], ref: string, linksBack: (href: string) => boolean): Paragraph[] {
    const mark = markerOf(ref)?.mark ?? "";
    const out: Paragraph[] = [];
    let para: Paragraph = [];
    let left = MOST_CHARS;
    let markDropped = false;
    const plain: Run = { text: "", em: false, strong: false, sup: false, sub: false, code: false, href: "" };

    const breakPara = (): void => {
        if (para.length) out.push(para);
        para = [];
    };
    const add = (text: string, style: Run): void => {
        if (left <= 0) return;
        text = text.replace(/[^\S\n]+/g, " ");
        const last = para.at(-1);
        // One space between words, none to start a line.
        if ((!last || /\s$/.test(last.text)) && text.startsWith(" ")) text = text.slice(1);
        if (!text) return;
        if (text.length > left) text = `${text.slice(0, left)}…`;
        left -= text.length;
        const same = last && (Object.keys(plain) as (keyof Run)[]).every((k) => k === "text" || last[k] === style[k]);
        if (same) last.text += text;
        else para.push({ ...style, text });
    };
    const nothingYet = (): boolean => !out.length && !para.some((r) => /[\p{L}\p{N}]/u.test(r.text));
    const isReturn = (a: Element): boolean => {
        const text = textOf(a);
        if (isBacklinkKind(kindsOf(a)) || RETURN.test(text)) return true;
        const marker = markerOf(text)?.mark;
        if (!marker) return false;
        return linksBack(a.getAttribute("href") ?? "") || (nothingYet() && marker === mark);
    };
    const walk = (node: Node, style: Run, depth: number): void => {
        if (left <= 0) return;
        if (node.nodeType === Node.TEXT_NODE || node.nodeType === Node.CDATA_SECTION_NODE) {
            add((node.nodeValue ?? "").replace(/\s+/g, " "), style);
            return;
        }
        if (node.nodeType !== Node.ELEMENT_NODE) return;
        const e = node as Element;
        const tag = e.localName;
        if (SKIPPED.has(tag)) return;
        if (tag === "br") return add("\n", style);
        if (tag === "img") return add(e.getAttribute("alt") ?? "", style);
        if (tag === "a" && e.hasAttribute("href") && isReturn(e)) {
            if (nothingYet()) markDropped = true;
            return;
        }
        const s = { ...style };
        if (/^(i|em|cite|dfn|var)$/.test(tag)) s.em = true;
        else if (/^(b|strong)$/.test(tag)) s.strong = true;
        else if (tag === "sup") s.sup = true;
        else if (tag === "sub") s.sub = true;
        else if (/^(code|kbd|samp|tt|pre)$/.test(tag)) s.code = true;
        else if (tag === "a") s.href = e.getAttribute("href") ?? "";
        const block = isBlock(e);
        // A row's cells run on, with a space between.
        const cell = tag === "td" || tag === "th";
        if (block && !cell) breakPara();
        if (depth > MOST_DEEP) add((e.textContent ?? "").replace(/\s+/g, " "), s);
        else for (const child of e.childNodes) walk(child, s, depth + 1);
        if (cell) add(" ", style);
        else if (block) breakPara();
    };
    for (const b of blocks) {
        walk(b, plain, 0);
        breakPara();
    }

    // The marker written as text, or what was around the one dropped ("[]", ".").
    const first = out[0];
    if (first) {
        const text = first.map((r) => r.text).join("");
        const lead = leadingMarker(text);
        let cut = 0;
        if (markDropped) cut = /^\s*(?:[[({]\s*[\])}]|[\])}])?\s*[.:]?\s*/.exec(text)?.[0].length ?? 0;
        else if (lead?.mark === mark) cut = lead.length;
        for (const r of first) {
            const n = Math.min(cut, r.text.length);
            r.text = r.text.slice(n);
            cut -= n;
            if (!cut) break;
        }
    }
    return out
        .map((p) => {
            const runs = p.filter((r) => r.text);
            if (runs.length) {
                runs[0].text = runs[0].text.trimStart();
                runs[runs.length - 1].text = runs[runs.length - 1].text.trimEnd();
            }
            return runs.filter((r) => r.text);
        })
        .filter((p) => p.some((r) => r.text.trim()));
}
