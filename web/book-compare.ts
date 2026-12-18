/**
 * The comparison page (book-compare.html, server/merge_compare.go).
 *
 * EPUB: the server has compared everything; this only shows or hides the
 * files inside that are the same.
 *
 * PDF: Go has no reliable PDF text extraction, so both files are read here
 * with pdf.js: their document info, and each page's text as the reader's
 * read-aloud rebuilds it (pdf-text.ts: reading order, no running headers
 * or page numbers). The server compares the texts word by word (the same
 * comparison as an EPUB's); this shows where they differ, and draws the
 * first page and the pages that differ side by side.
 *
 * Everything shown is the books' own data: set as text, never parsed.
 */

import { api, el, errorMessage, maybeId } from "./dom.js";
import { linesOf, marginKeys, paragraphsOf, textItems, textOf, type Line } from "./pdf-text.js";
import { openPdf } from "./vendor.js";

/** pkg/bookdiff's Section, Op, Hunk and TextDiff. */
interface Section {
    label: string;
    text: string;
}
interface Op {
    kind: "=" | "-" | "+";
    text: string;
}
interface Hunk {
    labelA: string;
    labelB: string;
    ops: Op[];
}
interface WordCount {
    word: string;
    count: number;
    label: string;
    before: string;
    after: string;
}
interface TextDiff {
    same: boolean;
    wordsA: number;
    wordsB: number;
    deleted: number;
    inserted: number;
    changes: number;
    hunks: Hunk[] | null;
    hunksCut?: boolean;
    tooDifferent?: boolean;
    common: number;
    onlyA?: WordCount[] | null;
    onlyB?: WordCount[] | null;
    onlyACut?: boolean;
    onlyBCut?: boolean;
}

/** Pages drawn side by side, at most. */
const MAX_PAGES_DRAWN = 12;
/** Width a drawn page is rendered at, in CSS pixels. */
const PAGE_WIDTH = 420;

/** The document info fields shown, in order. */
const INFO_FIELDS: [string, string][] = [
    ["Title", "Title"],
    ["Author", "Author"],
    ["Subject", "Subject"],
    ["Keywords", "Keywords"],
    ["Creator", "Made with"],
    ["Producer", "Producer"],
    ["CreationDate", "Created"],
    ["ModDate", "Modified"],
    ["PDFFormatVersion", "PDF version"],
];

const root = maybeId("book-compare");
if (root) {
    mountEntryToggle();
    if (root.dataset.format === "pdf" && maybeId("bc-pdf-text")) {
        void comparePdfs(root).catch((err: unknown) => {
            const status = maybeId("bc-status");
            if (status) {
                status.classList.add("bc-error");
                status.textContent = `Couldn't compare them: ${errorMessage(err)}`;
            }
        });
    }
}

/** EPUB: show the files inside that are the same, or only those that differ. */
function mountEntryToggle(): void {
    const toggle = maybeId("bc-show-same", HTMLInputElement);
    const table = maybeId("bc-entries");
    if (!toggle || !table) return;
    toggle.addEventListener("change", () => {
        for (const row of table.querySelectorAll<HTMLElement>("tr.bc-same")) row.hidden = !toggle.checked;
    });
}

interface ReadPdf {
    pdf: PdfJS.Document;
    info: Record<string, unknown>;
    pages: Section[];
}

async function comparePdfs(main: HTMLElement): Promise<void> {
    const status = maybeId("bc-status");
    const la = main.dataset.la ?? "A";
    const lb = main.dataset.lb ?? "B";
    const say = (text: string): void => {
        if (status) status.textContent = text;
    };

    const [a, b] = await Promise.all([
        readPdf(main.dataset.a ?? "", (n, of) => say(`Reading ${la}: page ${n} of ${of}…`)),
        readPdf(main.dataset.b ?? "", (n, of) => say(`Reading ${lb}: page ${n} of ${of}…`)),
    ]);
    try {
        const metaDiffers = showInfo(a, b);
        say("Comparing the text…");
        const diff = await api<TextDiff>("POST", "/book/merge/compare/text", { a: a.pages, b: b.pages });
        showText(diff, la, lb);
        say(verdict(diff, a, b, metaDiffers, la, lb));
        showTags(pdfTags(diff, a, b, la, lb));
        await drawPages(a, b, diff, la, lb);
    } finally {
        void a.pdf.destroy();
        void b.pdf.destroy();
    }
}

/** A PDF's document info and the text of each of its pages. */
async function readPdf(url: string, progress: (n: number, of: number) => void): Promise<ReadPdf> {
    const pdf = await openPdf(url);
    let info: Record<string, unknown> = {};
    try {
        info = (await pdf.getMetadata()).info ?? {};
    } catch {
        /* no document info: the text can still be compared */
    }
    // Every page's lines first: a running header is a margin line repeated
    // on the pages next to it.
    const read: { lines: Line[]; size: { w: number; h: number }; margins: string[] }[] = [];
    for (let n = 1; n <= pdf.numPages; n++) {
        if (n === 1 || n % 10 === 0) progress(n, pdf.numPages);
        const page = await pdf.getPage(n);
        const vp = page.getViewport({ scale: 1 });
        const lines = linesOf(textItems((await page.getTextContent()).items, vp), n);
        const size = { w: vp.width, h: vp.height };
        read.push({ lines, size, margins: marginKeys(lines, size.h) });
    }
    const pages = read.map((p, i) => {
        const repeated = new Set([...(read[i - 1]?.margins ?? []), ...(read[i + 1]?.margins ?? [])]);
        const text = paragraphsOf(p.lines, i + 1, p.size, repeated)
            .map((para) => textOf(para.chars))
            .join("\n");
        return { label: `Page ${i + 1}`, text };
    });
    return { pdf, info, pages };
}

/** A document info value as text (dates as pdf.js gives them: D:YYYYMMDD…). */
function infoText(v: unknown): string {
    if (v === undefined || v === null) return "";
    if (typeof v === "string") return v.replace(/^D:(\d{4})(\d{2})(\d{2})(\d{2})?(\d{2})?.*$/, (_m, y, mo, d, h, mi) => `${y}-${mo}-${d}${h ? ` ${h}:${mi ?? "00"}` : ""}`);
    if (typeof v === "number" || typeof v === "boolean") return String(v);
    return "";
}

/** The page count and document info, side by side. Says whether any differ. */
function showInfo(a: ReadPdf, b: ReadPdf): boolean {
    const section = maybeId("bc-pdf-meta");
    const body = section?.querySelector("tbody");
    if (!section || !body) return false;
    const rows: [string, string, string][] = [["Pages", String(a.pdf.numPages), String(b.pdf.numPages)]];
    for (const [key, name] of INFO_FIELDS) {
        const va = infoText(a.info[key]);
        const vb = infoText(b.info[key]);
        if (va || vb) rows.push([name, va, vb]);
    }
    let differs = false;
    body.replaceChildren(
        ...rows.map(([name, va, vb]) => {
            const diff = va !== vb;
            if (diff && name !== "Pages") differs = true;
            const cell = (v: string): HTMLTableCellElement => el("td", { className: diff ? "bc-value bc-differs" : "bc-value" }, v || "—");
            return el("tr", {}, el("th", { scope: "row" }, name), cell(va), cell(vb));
        }),
    );
    section.hidden = false;
    return differs;
}

function verdict(d: TextDiff, a: ReadPdf, b: ReadPdf, metaDiffers: boolean, la: string, lb: string): string {
    const parts: string[] = [];
    if (d.same) parts.push("Same text");
    else if (d.tooDifferent) parts.push(`Text differs a lot (${Math.floor(d.common * 100)}% of words in common)`);
    else parts.push(`Text differs: ${d.changes} ${d.changes === 1 ? "change" : "changes"} (${d.deleted} words only in ${la}, ${d.inserted} only in ${lb})`);
    if (a.pdf.numPages !== b.pdf.numPages) parts.push(`${a.pdf.numPages} pages in ${la}, ${b.pdf.numPages} in ${lb}`);
    if (metaDiffers) parts.push("document info differs");
    return parts.join("; ");
}

/** pkg/bookdiff's Tag: a few words on how one copy differs from the other. */
interface Tag {
    text: string;
    kind: "same" | "has" | "differs" | "unwanted";
    title?: string;
}

const count = (n: number, one: string, many: string): string => `${n.toLocaleString("en")} ${n === 1 ? one : many}`;

/** Tags for A and B, as bookdiff gives an EPUB's: B's say how it differs from A; A's only what it has more of. */
function pdfTags(d: TextDiff, a: ReadPdf, b: ReadPdf, la: string, lb: string): [Tag[], Tag[]] {
    const forA: Tag[] = [];
    const forB: Tag[] = [];
    const more = (n: number, of: [string, string], tags: [Tag[], Tag[]], title?: string): void => {
        // n > 0: B has n more; A n fewer.
        const [one, many] = of;
        if (n > 0) {
            tags[1].push({ text: `${count(n, `more ${one}`, `more ${many}`)} than ${la}`, kind: "has", title });
            tags[0].push({ text: `${count(n, `fewer ${one}`, `fewer ${many}`)} than ${lb}`, kind: "differs", title });
        } else if (n < 0) {
            tags[1].push({ text: `${count(-n, `fewer ${one}`, `fewer ${many}`)} than ${la}`, kind: "differs", title });
            tags[0].push({ text: `${count(-n, `more ${one}`, `more ${many}`)} than ${lb}`, kind: "has", title });
        }
    };
    if (d.same) forB.push({ text: `Same text as ${la}`, kind: "same", title: "The same words in the same order (running headers, page numbers, spacing, ligatures and quotes aside)" });
    else {
        const title = d.tooDifferent
            ? `Too different to compare word by word: about ${Math.floor(d.common * 100)}% of the words are shared`
            : `${count(d.changes, "place differs", "places differ")}: ${d.deleted} words only in ${la}, ${d.inserted} only in ${lb}`;
        if (d.tooDifferent) forB.push({ text: "Mostly different text", kind: "differs", title });
        if (d.wordsA !== d.wordsB) more(d.wordsB - d.wordsA, ["word", "words"], [forA, forB], title);
        else if (!d.tooDifferent) forB.push({ text: `Text differs from ${la}`, kind: "differs", title });
    }
    if (a.pdf.numPages === b.pdf.numPages) forB.push({ text: `Same page count as ${la}`, kind: "same", title: count(a.pdf.numPages, "page", "pages") + " each" });
    else more(b.pdf.numPages - a.pdf.numPages, ["page", "pages"], [forA, forB]);
    for (const [key, name] of [
        ["Title", "title"],
        ["Author", "author"],
    ]) {
        const va = infoText(a.info[key]);
        const vb = infoText(b.info[key]);
        if (va.trim() !== vb.trim()) forB.push({ text: `Different ${name}`, kind: "differs", title: `${la}: ${va || "(none)"}\n${lb}: ${vb || "(none)"}` });
    }
    return [forA, forB];
}

/** Each side's tags, under its name. */
function showTags(tags: [Tag[], Tag[]]): void {
    tags.forEach((list, i) => {
        const box = document.querySelector(`.bc-tags[data-side="${i}"]`);
        box?.replaceChildren(
            ...list.map((t) => {
                const pill = el("span", { className: `pill diff-tag diff-tag--${t.kind}` }, t.text);
                if (t.title) pill.title = t.title;
                return pill;
            }),
        );
    });
}

/** The text comparison: the counts, then each place they differ. */
function showText(d: TextDiff, la: string, lb: string): void {
    const section = maybeId("bc-pdf-text");
    const body = section?.querySelector(".bc-text-body");
    if (!section || !body) return;
    const summary = el("p", { className: "bc-text-summary" });
    if (d.same) summary.append("The same text, word for word");
    else if (d.tooDifferent) summary.append(`Too different to compare word by word: about ${Math.floor(d.common * 100)}% of the words are in common`);
    else
        summary.append(
            `${d.changes} ${d.changes === 1 ? "place differs" : "places differ"}: `,
            el("span", { className: "bc-del" }, `${d.deleted} words only in ${la}`),
            ", ",
            el("span", { className: "bc-ins" }, `${d.inserted} only in ${lb}`),
        );
    summary.append(
        " ",
        el("span", { className: "auth-muted" }, `(${d.wordsA} words in ${la}, ${d.wordsB} in ${lb}; running headers, page numbers, spacing, ligatures and curly quotes ignored)`),
    );
    const parts: Node[] = [summary];
    const hunks = d.hunks ?? [];
    if (hunks.length) {
        parts.push(
            el(
                "ol",
                { className: "bc-hunks" },
                ...hunks.map((h) => {
                    const where = h.labelA === h.labelB ? h.labelB : `${h.labelB} (${h.labelA} in ${la})`;
                    const text = el("p", { className: "bc-hunk-text" });
                    for (const op of h.ops) {
                        if (op.kind === "-") text.append(el("del", { className: "bc-del", title: `Only in ${la}` }, op.text), " ");
                        else if (op.kind === "+") text.append(el("ins", { className: "bc-ins", title: `Only in ${lb}` }, op.text), " ");
                        else text.append(op.text, " ");
                    }
                    return el("li", { className: "bc-hunk" }, el("span", { className: "bc-hunk-where bc-mono" }, where), text);
                }),
            ),
        );
        if (d.hunksCut) parts.push(el("p", { className: "auth-muted" }, `Only the first ${hunks.length} are shown.`));
    }
    if (d.onlyA?.length || d.onlyB?.length) {
        parts.push(
            el("p", { className: "auth-muted" }, "The words one has more of than the other, most first, each where it first appears. Pieces of words split by bad formatting show up here."),
            el("div", { className: "bc-words" }, wordList(d.onlyA ?? [], !!d.onlyACut, la, "del"), wordList(d.onlyB ?? [], !!d.onlyBCut, lb, "ins")),
        );
    }
    body.replaceChildren(...parts);
    section.hidden = false;
}

/** One side's extra words (as the template's "compare-words"). */
function wordList(words: WordCount[], cut: boolean, side: string, kind: "del" | "ins"): HTMLElement {
    const box = el("div", { className: "bc-words-side" }, el("h3", {}, `More in ${side}`));
    if (!words.length) {
        box.append(el("p", { className: "auth-muted" }, "None"));
        return box;
    }
    box.append(
        el(
            "ol",
            { className: "bc-word-list" },
            ...words.map((w) =>
                el(
                    "li",
                    {},
                    el("span", { className: "bc-word-head" }, el(kind, { className: `bc-${kind}` }, w.word), " ", el("span", { className: "bc-word-count" }, `×${w.count}`)),
                    el("span", { className: "bc-word-where" }, el("span", { className: "bc-mono" }, w.label), ` …${w.before} `, el("mark", {}, w.word), ` ${w.after}…`),
                ),
            ),
        ),
    );
    if (cut) box.append(el("p", { className: "auth-muted" }, `Only the first ${words.length} are shown.`));
    return box;
}

/** "Page 12" → 12. */
const pageOf = (label: string): number => Number(/^Page (\d+)$/.exec(label)?.[1] ?? 0);

/** The first page, and the pages where the text differs, side by side. */
async function drawPages(a: ReadPdf, b: ReadPdf, d: TextDiff, la: string, lb: string): Promise<void> {
    const section = maybeId("bc-pdf-pages");
    const list = section?.querySelector(".bc-pages");
    if (!section || !list) return;
    const pairs: [number, number][] = [[1, 1]];
    const seen = new Set(["1/1"]);
    for (const h of d.hunks ?? []) {
        const pair: [number, number] = [pageOf(h.labelA), pageOf(h.labelB)];
        const key = pair.join("/");
        if (!pair[0] || !pair[1] || seen.has(key)) continue;
        seen.add(key);
        pairs.push(pair);
        if (pairs.length === MAX_PAGES_DRAWN) break;
    }
    section.hidden = false;
    for (const [pa, pb] of pairs) {
        const row = el(
            "div",
            { className: "bc-page" },
            el("h3", {}, pa === pb ? `Page ${pa}` : `Page ${pa} of ${la}, page ${pb} of ${lb}`),
            await drawPage(a.pdf, pa, la),
            await drawPage(b.pdf, pb, lb),
        );
        list.append(row);
    }
}

async function drawPage(pdf: PdfJS.Document, n: number, letter: string): Promise<HTMLElement> {
    const fig = el("figure", {}, el("figcaption", {}, letter));
    if (n > pdf.numPages) {
        fig.append(el("span", { className: "auth-muted" }, "No such page"));
        return fig;
    }
    const page = await pdf.getPage(n);
    const base = page.getViewport({ scale: 1 });
    const ratio = window.devicePixelRatio || 1;
    const vp = page.getViewport({ scale: (PAGE_WIDTH / base.width) * ratio });
    const canvas = el("canvas", { width: Math.ceil(vp.width), height: Math.ceil(vp.height) });
    canvas.style.width = `${Math.ceil(vp.width / ratio)}px`;
    canvas.setAttribute("aria-label", `Page ${n} of ${letter}`);
    const ctx = canvas.getContext("2d");
    if (ctx) await page.render({ canvasContext: ctx, viewport: vp }).promise;
    fig.prepend(canvas);
    return fig;
}
