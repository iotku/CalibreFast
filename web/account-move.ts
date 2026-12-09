/**
 * /account/move (templates/account-move.html): bring an account exported
 * on another CalibreFast server into this one (Go: account_import.go).
 *
 *   1. The user picks the export's .json parts, or its .zip (unzipped here
 *      with JSZip, so each upload stays one part, under a proxy's body
 *      limit).
 *   2. Each part is previewed, one request after another
 *      (POST /api/me/account-import/preview, the file's text as the body).
 *      The answers are combined: books by how they were found here, parts
 *      missing from an export, what's refused, the import allowance.
 *   3. Books found by ISBN or by title come ticked (untick: kept apart, as a
 *      book not in this library); a book that could be several picks one
 *      (or none). Exact matches aren't listed, only counted.
 *   4. Import sends each part again with those choices
 *      (POST /api/me/account-import {overrides, part}); a part that fails
 *      can be retried alone. Importing again changes nothing. A checkbox
 *      dialog comes first; when every part is in, the user goes to the
 *      home page (Discover).
 *
 * Everything shown comes from a file or the library: hostile, so it is only
 * ever set as text (el(), textContent).
 */

import { api, el, errorMessage, maybeId } from "./dom.js";
import { setVendorScriptSrc } from "./trusted.js";
import { JSZIP_URL } from "./vendor.js";

interface BookRef {
    uuid: string;
    title: string;
    authors?: string;
    placeholder?: boolean;
    href: string;
}

type Tier = "same" | "merged" | "placeholder" | "digest" | "isbn" | "title" | "ambiguous" | "none" | "unknown";

interface BookOut {
    uuid: string;
    title: string;
    authors?: string;
    isbns?: string[];
    kind: string;
    tier: Tier;
    exact?: boolean;
    match?: BookRef;
    candidates?: BookRef[];
    result: "matched" | "placeholder" | "stats" | "refused";
    target?: string;
    rows: number;
    refused?: string[];
}

interface AccountOut {
    prefs: number;
    time_zone: boolean;
    home_layout: boolean;
    hidden_tags: number;
    tag_pins: number;
    series_pins: number;
    aggregate_favorites: number;
    shelves: number;
}

interface Report {
    export_id: string;
    part: number;
    of: number;
    exported_at: number;
    same_library: boolean;
    applied: boolean;
    books: BookOut[];
    counts: Partial<Record<Tier, number>>;
    matched: number;
    placeholders: number;
    new_placeholders: number;
    refused_books: number;
    account?: AccountOut;
    refused?: string[];
    rows_written: number;
    bytes_written: number;
    allowance: { used_bytes: number; left_bytes: number; limit_bytes: number; over: boolean };
    placeholder_limit: number;
    placeholders_have: number;
    unmatched_href: string;
}

interface Limits {
    import: boolean;
    part_mb: number;
    part_bytes: number;
    max_mb: number;
    max_bytes: number;
    max_placeholders: number;
    used_bytes: number;
    placeholders: number;
}

/** One chosen file, and where it is in the preview and import. */
interface Part {
    file: File;
    state: "waiting" | "previewing" | "ready" | "error" | "importing" | "imported" | "duplicate";
    report?: Report;
    applied?: Report;
    error?: string;
    row: HTMLLIElement;
}

/** The user's choice for a book that isn't an exact match: a book's uuid, or "" (kept apart). */
const choices = new Map<string, string>();

const filesInput = maybeId("move-files", HTMLInputElement);
const statusEl = maybeId("move-status");
const previewEl = maybeId("move-preview");
const summaryEl = maybeId("move-summary");
const partsEl = maybeId("move-parts");
const booksEl = maybeId("move-books");
const applyBtn = maybeId("move-apply", HTMLButtonElement);

let parts: Part[] = [];
let limits: Limits | null = null;
let busy = false;

const MB = 1_000_000;

/** Most .json files read from one .zip: an account export has a few. */
const MAX_ZIP_PARTS = 200;

interface JSZipLib {
    loadAsync(data: ArrayBuffer): Promise<{ files: Record<string, { dir: boolean; async(type: "uint8array"): Promise<Uint8Array> }> }>;
}

/** The .json files inside an account export's .zip, as Files (JSZip, /static/vendor/). */
async function unzipParts(file: File): Promise<File[]> {
    const w = window as unknown as { JSZip?: JSZipLib };
    if (!w.JSZip) {
        await new Promise<void>((resolve, reject) => {
            const script = document.createElement("script");
            script.onload = () => resolve();
            script.onerror = () => reject(new Error("JSZip didn't load"));
            setVendorScriptSrc(script, JSZIP_URL);
            document.head.append(script);
        });
    }
    const zip = await w.JSZip!.loadAsync(await file.arrayBuffer());
    const entries = Object.entries(zip.files).filter(([name, f]) => !f.dir && /\.json$/i.test(name) && !name.split("/").some((seg) => seg.startsWith(".")));
    if (entries.length === 0) throw new Error("No account data (.json) in this .zip.");
    if (entries.length > MAX_ZIP_PARTS) throw new Error(`This .zip has more than ${MAX_ZIP_PARTS} files: it isn't an account export.`);
    entries.sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
    const out: File[] = [];
    for (const [name, f] of entries) {
        out.push(new File([(await f.async("uint8array")) as BlobPart], name.split("/").pop() || name, { type: "application/json" }));
    }
    return out;
}

function mb(n: number): string {
    return `${(n / MB).toFixed(1)} MB`;
}

function say(text: string, isError = false): void {
    if (!statusEl) return;
    statusEl.hidden = text === "";
    statusEl.textContent = text;
    statusEl.className = isError ? "auth-error" : "auth-notice";
}

/**
 * POST a body that is already JSON text (a part, as read from its file).
 * While the server is busy with another user's import (409 with
 * Retry-After), wait and try again, for a few minutes at most.
 */
async function postJSONText<T>(url: string, body: string): Promise<T> {
    for (let attempt = 0; ; attempt++) {
        const res = await fetch(url, {
            method: "POST",
            credentials: "same-origin",
            headers: { "content-type": "application/json" },
            body,
        });
        const wait = Number(res.headers.get("Retry-After"));
        if (res.status === 409 && wait > 0 && attempt < 36) {
            await new Promise((resolve) => setTimeout(resolve, wait * 1000));
            continue;
        }
        if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
        return (await res.json()) as T;
    }
}

/* ------------------------------------------------------------------ */
/* Limits                                                              */
/* ------------------------------------------------------------------ */

async function loadLimits(): Promise<void> {
    const line = maybeId("move-limits");
    try {
        limits = await api<Limits>("GET", "/api/me/account-import/limits");
    } catch {
        return;
    }
    if (!line || !limits?.import) return;
    const left = Math.max(0, limits.max_bytes - limits.used_bytes);
    line.textContent =
        `This server takes parts of up to ${limits.part_mb} MB. ` +
        `You can import ${limits.max_mb} MB in all (${mb(left)} left), ` +
        `and keep up to ${limits.max_placeholders.toLocaleString()} books that aren't in this library ` +
        `(you have ${limits.placeholders.toLocaleString()}).`;
    line.hidden = false;
}

/* ------------------------------------------------------------------ */
/* Preview                                                             */
/* ------------------------------------------------------------------ */

function partLabel(p: Part): string {
    const r = p.report ?? p.applied;
    return r ? `${p.file.name}: part ${r.part} of ${r.of}` : p.file.name;
}

/** The part's line: its name, where it is, and Retry when it failed. */
function drawPart(p: Part): void {
    const text: Record<Part["state"], string> = {
        waiting: "Waiting…",
        previewing: "Reading…",
        ready: "Ready to import",
        error: p.error ?? "Failed",
        importing: "Importing…",
        imported: p.applied ? `Imported: ${p.applied.rows_written.toLocaleString()} new rows` : "Imported",
        duplicate: "The same part was chosen twice: imported once",
    };
    const state = el("span", { className: p.state === "error" ? "auth-error" : "auth-muted" }, text[p.state]);
    const children: (Node | string)[] = [el("span", { className: "move-part-name" }, partLabel(p)), state];
    if (p.state === "error") {
        const retry = el("button", { type: "button", className: "btn-standard" }, "Retry");
        retry.addEventListener("click", () => {
            if (busy) return;
            if (p.report) void applyParts([p]);
            else void previewParts([p]);
        });
        children.push(retry);
    }
    p.row.replaceChildren(...children);
}

async function previewParts(list: Part[]): Promise<void> {
    busy = true;
    if (applyBtn) applyBtn.disabled = true;
    for (const p of list) {
        p.state = "previewing";
        p.error = undefined;
        drawPart(p);
        if (limits && p.file.size > limits.part_bytes) {
            p.state = "error";
            p.error = `Larger than this server takes in one upload (${limits.part_mb} MB): export again with a smaller part size.`;
        } else {
            try {
                p.report = await postJSONText<Report>("/api/me/account-import/preview", await p.file.text());
                p.state = "ready";
            } catch (err) {
                p.state = "error";
                p.error = errorMessage(err);
            }
        }
        drawPart(p);
    }
    markDuplicates();
    busy = false;
    drawPreview();
}

/** A part chosen twice (the same export and part) is imported once. */
function markDuplicates(): void {
    const seen = new Set<string>();
    for (const p of parts) {
        if (!p.report || (p.state !== "ready" && p.state !== "duplicate")) continue;
        const key = `${p.report.export_id}\u0000${p.report.part}`;
        p.state = seen.has(key) ? "duplicate" : "ready";
        seen.add(key);
        drawPart(p);
    }
}

function readyParts(): Part[] {
    return parts.filter((p) => p.report && (p.state === "ready" || p.state === "error" || p.state === "imported"));
}

const TIER_LABEL: Record<Tier, string> = {
    same: "In this library",
    merged: "In this library (merged)",
    placeholder: "Not in the library yet",
    digest: "Same file",
    isbn: "Same ISBN",
    title: "Same title and author",
    ambiguous: "Choose",
    none: "Not in this library",
    unknown: "Reading stats only",
};

/** The summary, the parts' gaps, and the books to look at. */
function drawPreview(): void {
    if (!previewEl || !summaryEl || !booksEl || !partsEl) return;
    const reports = parts.filter((p) => p.report && p.state !== "duplicate").map((p) => p.report as Report);
    if (reports.length === 0) {
        previewEl.hidden = true;
        return;
    }
    previewEl.hidden = false;

    // Books by uuid: a book too big for one part comes in several.
    const books = new Map<string, BookOut>();
    const counts = new Map<Tier, number>();
    let refusedBooks = 0;
    for (const r of reports) {
        for (const b of r.books) {
            const key = b.uuid || `refused-${books.size}`;
            if (books.has(key)) continue;
            books.set(key, b);
            if (b.result === "refused") refusedBooks++;
            else counts.set(b.tier, (counts.get(b.tier) ?? 0) + 1);
        }
    }

    const lines: HTMLElement[] = [];
    const found = (counts.get("same") ?? 0) + (counts.get("merged") ?? 0) + (counts.get("digest") ?? 0) + (counts.get("placeholder") ?? 0);
    const facts = el("p", {}, `${books.size.toLocaleString()} book${books.size === 1 ? "" : "s"}: `);
    const tiers: Tier[] = ["same", "merged", "digest", "placeholder", "isbn", "title", "ambiguous", "none", "unknown"];
    const pills = el("span", { className: "move-pills" });
    for (const t of tiers) {
        const n = counts.get(t) ?? 0;
        if (n > 0) pills.append(el("span", { className: "pill" }, `${TIER_LABEL[t]}: ${n.toLocaleString()}`));
    }
    if (refusedBooks > 0) pills.append(el("span", { className: "pill move-pill-refused" }, `Refused: ${refusedBooks.toLocaleString()}`));
    facts.append(pills);
    lines.push(facts);
    if (reports.some((r) => r.same_library)) {
        lines.push(el("p", { className: "auth-muted" }, "This is the same library as the one it was exported from: books are found by their own ids."));
    } else if (found === 0 && books.size > 0) {
        lines.push(el("p", { className: "auth-muted" }, "This is another library: books are found by their files, ISBNs, or title and author."));
    }
    const unknown = counts.get("unknown") ?? 0;
    if (unknown > 0) {
        lines.push(
            el(
                "p",
                { className: "auth-muted" },
                `${unknown.toLocaleString()} book${unknown === 1 ? "" : "s"} the other server no longer had: ` +
                    "your reading time and finished books count in your stats here, as they did there, but they aren't listed as books.",
            ),
        );
    }
    const acc = reports.find((r) => r.account)?.account;
    if (acc) {
        const bits: string[] = [];
        if (acc.prefs) bits.push(`${acc.prefs} preference${acc.prefs === 1 ? "" : "s"}`);
        if (acc.time_zone) bits.push("your time zone");
        if (acc.home_layout) bits.push("your Home layout");
        if (acc.aggregate_favorites) bits.push(`${acc.aggregate_favorites} favorite author${acc.aggregate_favorites === 1 ? "" : "s"}, series, …`);
        if (acc.tag_pins + acc.series_pins) bits.push(`${acc.tag_pins + acc.series_pins} pinned tag${acc.tag_pins + acc.series_pins === 1 ? "" : "s"} and series`);
        if (acc.hidden_tags) bits.push(`${acc.hidden_tags} hidden tag${acc.hidden_tags === 1 ? "" : "s"}`);
        if (acc.shelves) bits.push(`${acc.shelves} new shel${acc.shelves === 1 ? "f" : "ves"}`);
        lines.push(el("p", {}, bits.length ? `Also added: ${bits.join(", ")}.` : "Your settings here are kept as they are."));
    }
    // The allowance: what these parts would store, against what's left.
    const would = reports.reduce((n, r) => n + r.bytes_written, 0);
    const a = reports[0]?.allowance;
    if (a) {
        // A part that could pass the allowance isn't tried in the preview.
        const over = would > a.left_bytes || reports.some((r) => r.allowance.over);
        lines.push(
            el(
                "p",
                { className: over ? "auth-error" : "auth-muted" },
                `This adds about ${mb(would)}; your import allowance here has ${mb(a.left_bytes)} left of ${mb(a.limit_bytes)}.` +
                    (over ? " It won't all fit: some parts will be refused. An admin can reset your allowance." : ""),
            ),
        );
    }
    const refusedAll = reports.flatMap((r) => r.refused ?? []);
    if (refusedAll.length > 0) {
        lines.push(el("p", { className: "auth-error" }, "Not imported:"), el("ul", { className: "move-refused" }, ...refusedAll.slice(0, 50).map((t) => el("li", {}, t))));
    }
    summaryEl.replaceChildren(...lines);

    // Gaps: "part 2 of 3 missing", per export.
    const exports = new Map<string, { of: number; have: Set<number> }>();
    for (const r of reports) {
        const e = exports.get(r.export_id) ?? { of: r.of, have: new Set<number>() };
        e.of = Math.max(e.of, r.of);
        e.have.add(r.part);
        exports.set(r.export_id, e);
    }
    for (const old of Array.from(partsEl.querySelectorAll(".move-missing"))) old.remove();
    for (const e of exports.values()) {
        for (let i = 1; i <= e.of; i++) {
            if (!e.have.has(i)) {
                partsEl.append(el("li", { className: "move-missing auth-error" }, `Part ${i} of ${e.of} missing: choose it too, now or later.`));
            }
        }
    }

    // The books to look at: not exact matches.
    const items: HTMLLIElement[] = [];
    for (const b of books.values()) {
        if (b.result !== "refused" && (b.exact || b.tier === "same" || b.tier === "placeholder" || b.tier === "unknown")) continue;
        items.push(bookItem(b));
    }
    booksEl.replaceChildren(...items);
    if (applyBtn) applyBtn.disabled = busy || !parts.some((p) => p.state === "ready" || (p.state === "error" && p.report));
}

/** One book that isn't an exact match, with the user's choice. */
function bookItem(b: BookOut): HTMLLIElement {
    const head = el("div", { className: "move-book-head" }, el("span", { className: "move-book-title" }, b.title || "Untitled"));
    if (b.authors) head.append(el("span", { className: "move-book-authors" }, `by ${b.authors}`));
    head.append(el("span", { className: b.result === "refused" ? "pill move-pill-refused" : "pill" }, b.result === "refused" ? "Refused" : TIER_LABEL[b.tier]));
    const li = el("li", { className: "card move-book" }, head);
    if (b.isbns?.length) li.append(el("div", { className: "move-book-meta" }, `ISBN ${b.isbns.join(", ")}`));

    if (b.result === "refused") {
        // Only what was refused below.
    } else if ((b.tier === "isbn" || b.tier === "title") && b.match) {
        const m = b.match;
        const box = el("input", { type: "checkbox", checked: (choices.get(b.uuid) ?? m.uuid) !== "" });
        box.addEventListener("change", () => choices.set(b.uuid, box.checked ? m.uuid : ""));
        li.append(el("label", { className: "move-choice" }, box, `Use “${m.title || "Untitled"}”${m.authors ? ` by ${m.authors}` : ""} here`));
        li.append(el("div", { className: "move-book-meta" }, "Unticked, it's kept apart as a book not in this library. Its reading place is kept as a percentage (another file)."));
    } else if (b.tier === "ambiguous" && b.candidates?.length) {
        const sel = el("select", {}, el("option", { value: "" }, "Keep apart: not in this library"));
        for (const c of b.candidates) {
            sel.append(el("option", { value: c.uuid }, `${c.title || "Untitled"}${c.authors ? ` by ${c.authors}` : ""}${c.placeholder ? " (not in the library yet)" : ""}`));
        }
        sel.value = choices.get(b.uuid) ?? "";
        sel.addEventListener("change", () => choices.set(b.uuid, sel.value));
        li.append(el("label", { className: "move-choice" }, "Several books here could be it: ", sel));
    } else if (b.tier === "none") {
        li.append(el("div", { className: "move-book-meta" }, "Not in this library: your reading of it is kept, and it's matched when the library gets it."));
    }
    if (b.refused?.length) {
        li.append(el("ul", { className: "move-refused" }, ...b.refused.map((t) => el("li", {}, t))));
    }
    return li;
}

/* ------------------------------------------------------------------ */
/* Import                                                              */
/* ------------------------------------------------------------------ */

/** Asks, with one checkbox, before importing: the data is added to this account. */
function confirmImport(): Promise<boolean> {
    return new Promise((resolve) => {
        const n = parts.filter((p) => p.state === "ready" || (p.state === "error" && p.report)).length;
        const title = el("h2", { id: "move-confirm-title" }, "Import this data into your account?");
        const note = el(
            "p",
            {},
            `${n} part${n === 1 ? "" : "s"} of account data will be added to your account on this server: your reading, favorites, bookshelves and preferences. ` +
                "It uses part of your import allowance, and nothing is removed from your account. Check that this is the file you meant to choose.",
        );
        const box = el("input", { type: "checkbox" });
        const label = el("label", { className: "move-choice" }, box, "I understand this adds this data to my account here");
        const cancel = el("button", { type: "button", className: "btn-standard" }, "Cancel");
        const go = el("button", { type: "submit", className: "btn-standard btn-primary", disabled: true }, "Import");
        box.addEventListener("change", () => (go.disabled = !box.checked));
        const form = el("form", { method: "dialog" }, title, note, label, el("div", { className: "dialog-actions" }, cancel, go));
        const dialog = el("dialog", { className: "dialog" }, form);
        dialog.setAttribute("aria-labelledby", "move-confirm-title");
        let yes = false;
        cancel.addEventListener("click", () => dialog.close());
        form.addEventListener("submit", () => (yes = box.checked));
        dialog.addEventListener("close", () => {
            dialog.remove();
            resolve(yes);
        });
        document.body.append(dialog);
        dialog.showModal();
        cancel.focus(); // the safe answer is the default one
    });
}

/** The choices for the books in one part (only where the match isn't certain). */
function overridesFor(r: Report): Record<string, string> {
    const out: Record<string, string> = {};
    for (const b of r.books) {
        if (!b.uuid || b.exact || b.result === "refused") continue;
        const c = choices.get(b.uuid);
        if (c !== undefined) out[b.uuid] = c;
    }
    return out;
}

async function applyParts(list: Part[]): Promise<void> {
    busy = true;
    if (applyBtn) applyBtn.disabled = true;
    say("Importing…");
    for (const p of list) {
        if (!p.report) continue;
        p.state = "importing";
        drawPart(p);
        try {
            const text = await p.file.text();
            // The part as it is, next to the choices: it's JSON already.
            const body = `{"overrides":${JSON.stringify(overridesFor(p.report))},"part":${text}}`;
            p.applied = await postJSONText<Report>("/api/me/account-import", body);
            p.state = "imported";
        } catch (err) {
            p.state = "error";
            p.error = errorMessage(err);
        }
        drawPart(p);
    }
    busy = false;
    finish();
}

/** After an import: what came in, and the books not found. */
function finish(): void {
    const done = parts.filter((p) => p.state === "imported" && p.applied).map((p) => p.applied as Report);
    const failed = parts.filter((p) => p.state === "error").length;
    if (applyBtn) applyBtn.disabled = failed === 0;
    if (failed > 0) {
        say(`${failed} part${failed === 1 ? "" : "s"} could not be imported: retry ${failed === 1 ? "it" : "them"} above.`, true);
    } else if (done.length > 0) {
        say("Imported. Taking you to Discover…");
        window.setTimeout(() => window.location.assign("/"), 1200);
    } else {
        say("");
    }
    if (!summaryEl || done.length === 0) return;
    const unmatched = new Set<string>();
    for (const r of done) for (const b of r.books) if (b.result === "placeholder") unmatched.add(b.uuid);
    if (unmatched.size > 0) {
        const href = done[0]?.unmatched_href ?? "/me/unmatched";
        const safe = href.startsWith("/") && !href.startsWith("//") ? href : "/me/unmatched";
        summaryEl.append(
            el(
                "p",
                { className: "move-done" },
                `${unmatched.size.toLocaleString()} book${unmatched.size === 1 ? "" : "s"} not found in this library: `,
                el("a", { href: safe }, "review them"),
                ".",
            ),
        );
    }
    void loadLimits();
}

/* ------------------------------------------------------------------ */
/* Wiring                                                              */
/* ------------------------------------------------------------------ */

if (filesInput && partsEl) {
    const list = partsEl;
    filesInput.addEventListener("change", async () => {
        if (busy) return;
        const chosen = Array.from(filesInput.files ?? []);
        if (chosen.length === 0) return;
        choices.clear();
        say("");
        const files: File[] = [];
        try {
            for (const f of chosen) {
                if (/\.zip$/i.test(f.name)) files.push(...(await unzipParts(f)));
                else files.push(f);
            }
        } catch (err) {
            say(`${errorMessage(err)}`, true);
            if (previewEl) previewEl.hidden = false;
            return;
        }
        parts = files.map((file) => ({ file, state: "waiting", row: el("li", { className: "move-part" }) }));
        list.replaceChildren(...parts.map((p) => p.row));
        for (const p of parts) drawPart(p);
        if (previewEl) previewEl.hidden = false;
        void previewParts(parts);
    });
    applyBtn?.addEventListener("click", async () => {
        if (busy) return;
        if (!(await confirmImport())) return;
        void applyParts(readyParts().filter((p) => p.state !== "imported"));
    });
    void loadLimits();
}
