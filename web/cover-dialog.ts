// The metadata editor's cover dialog, opened from the cover in the banner:
// every cover the book could have, large enough to compare quality.
//   - Choices: the current cover and the first pages of the book's PDF and
//     EPUB (loaded when the dialog first opens), an uploaded image, and the
//     covers Hardcover (when it's set up) and Open Library have for the form's
//     ISBN, or for its title and author, a button each. Those go to other
//     sites (through the server), so only on a click.
//   - The choices are a column; the current cover starts shown large beside it.
//     Clicking a choice shows it large too, two at most, side by side (a
//     third replaces the older one). "Actual pixels" shows them pixel for pixel.
//   - "Use this cover" saves at once (covers don't wait for Apply). Revert
//     brings back the cover before the last change.

import {
    type CoverChoice, currentCover, epubPages, fetchCoverStatus, fileChoice, formatBytes, imageChoice, pdfPages, revertCover,
} from "./cover-sources.js";
import { tidyAuthors } from "./authors.js";
import type { BookTarget } from "./book-target.js";
import { CONVERTED_FORMATS } from "./formats.js";
import { api, closeOnBackdropClick, el, errorMessage, maybeId } from "./dom.js";
import { validIsbn } from "./isbn-tools.js";
import { pacedLookup, waitForRoom, waitNotice } from "./lookup-pace.js";
import type { CoverCandidate } from "./types.js";

export interface CoverDialogOptions {
    book: BookTarget;
    /**
     * A book without a cover gets one right away: its EPUB's cover, else its
     * PDF's first page, as on upload. For books waiting in the import queue.
     */
    autoDefault?: boolean;
    /**
     * The picture of the placeholder a waiting book stands for (a same-origin
     * /placeholder-covers/ path from the server), offered as a choice.
     */
    placeholderCover?: string | undefined;
    /** The banner's cover button: it opens the dialog. */
    opener: HTMLElement;
    /**
     * Online covers: the form whose ISBN, title and authors are searched for,
     * and whether Hardcover is set up. null with -no-lookups.
     */
    lookup: { form: HTMLFormElement; hardcover: boolean } | null;
    /** After the cover changed (saved or reverted), with a message to show. */
    onChanged(message: string): void;
}

/** At most this many choices are shown large at once (side by side). */
const COMPARE = 2;

export function mountCoverDialog({ book, autoDefault = false, placeholderCover, opener, lookup, onChanged }: CoverDialogOptions): void {
    const dialogEl = maybeId("cover-dialog", HTMLDialogElement);
    const listEl = maybeId("cover-choices");
    const viewEl = maybeId("cover-view");
    const viewItemsEl = maybeId("cover-view-items");
    const statusEl = maybeId("cover-status");
    const fileEl = maybeId("cover-file", HTMLInputElement);
    const isbnEl = maybeId("cover-online-isbn", HTMLButtonElement);
    const titleEl = maybeId("cover-online-title", HTMLButtonElement);
    const revertEl = maybeId("cover-revert", HTMLButtonElement);
    const actualEl = maybeId("cover-actual", HTMLButtonElement);
    if (!dialogEl || !listEl || !viewEl || !viewItemsEl || !statusEl || !fileEl || !isbnEl || !titleEl || !revertEl || !actualEl) return;
    // Non-null from here on (also inside the functions below).
    const dialog: HTMLDialogElement = dialogEl;
    const list: HTMLElement = listEl;
    const view: HTMLElement = viewEl;
    const viewItems: HTMLElement = viewItemsEl;
    const status: HTMLElement = statusEl;
    const isbnBtn: HTMLButtonElement = isbnEl;
    const titleBtn: HTMLButtonElement = titleEl;
    const revertBtn: HTMLButtonElement = revertEl;
    const actualBtn: HTMLButtonElement = actualEl;

    const say = (text: string, isError = false): void => {
        status.textContent = text;
        status.classList.toggle("error", isError);
    };
    const pixels = (c: CoverChoice): string => `${c.width} × ${c.height} px`;
    const describe = (c: CoverChoice): string => `${pixels(c)} · ${formatBytes(c.bytes)}`;

    // ---- Choices and the large view -------------------------------------------

    const cards = new Map<CoverChoice, HTMLButtonElement>();
    let selected: CoverChoice[] = [];
    let actual = false; // pixel for pixel
    let busy = false;

    function add(choice: CoverChoice | null, { first = false } = {}): void {
        if (!choice) return;
        const card = el(
            "button",
            { type: "button", className: "cover-card", title: `Show ${choice.label} large` },
            el("img", { src: choice.src, alt: choice.label }),
            el("span", { className: "cover-card-label" }, choice.label),
            el("span", { className: "cover-card-size" }, pixels(choice)),
            el("span", { className: "cover-card-size" }, formatBytes(choice.bytes)),
        );
        card.setAttribute("aria-pressed", "false");
        card.addEventListener("click", () => toggle(choice));
        cards.set(choice, card);
        const item = el("li", {}, card);
        if (first) list.prepend(item);
        else list.append(item);
    }

    function remove(choice: CoverChoice): void {
        cards.get(choice)?.parentElement?.remove();
        cards.delete(choice);
        selected = selected.filter((c) => c !== choice);
    }

    /** Shows or hides a choice large; a third drops the first shown. */
    function toggle(choice: CoverChoice): void {
        selected = selected.includes(choice) ? selected.filter((c) => c !== choice) : [...selected, choice].slice(-COMPARE);
        renderView();
    }

    function renderView(): void {
        for (const [choice, card] of cards) card.setAttribute("aria-pressed", String(selected.includes(choice)));
        view.hidden = !selected.length;
        view.classList.toggle("actual", actual);
        actualBtn.setAttribute("aria-pressed", String(actual));
        viewItems.replaceChildren(...selected.map((c) => {
            const img = el("img", { src: c.src, alt: c.label });
            // Pixel for pixel: one image pixel per screen pixel.
            if (actual) img.style.width = `${c.width / window.devicePixelRatio}px`;
            const pick = c.save
                ? el("button", { type: "button", className: "btn-standard btn-primary" }, "Use this cover")
                : el("span", { className: "cover-view-note" }, book.pending ? "The cover chosen so far" : "The book's cover now");
            if (pick instanceof HTMLButtonElement) pick.addEventListener("click", () => void use(c));
            return el(
                "figure",
                { className: "cover-view-item" },
                el("div", { className: "cover-view-frame" }, img),
                el("figcaption", {}, el("strong", {}, c.label), ` · ${describe(c)}`),
                pick,
            );
        }));
    }

    actualBtn.addEventListener("click", () => {
        actual = !actual;
        renderView();
    });

    // ---- Saving -------------------------------------------------------------------

    let current: CoverChoice | null = null;
    let currentStale = true;

    /** One save or revert at a time. */
    async function run(work: () => Promise<string>): Promise<void> {
        if (busy) return;
        busy = true;
        dialog.classList.add("busy");
        try {
            const message = await work();
            currentStale = true; // the "current" choice is reloaded next time,
            selected = []; // and shown large again
            dialog.close();
            onChanged(message);
        } catch (err) {
            say(`Couldn't change the cover: ${errorMessage(err)}`, true);
        } finally {
            busy = false;
            dialog.classList.remove("busy");
        }
    }

    const use = (choice: CoverChoice): Promise<void> => run(async () => {
        say(`Saving ${choice.label} as the cover…`);
        const res = await choice.save!();
        revertBtn.hidden = !res.hasBackup;
        return book.pending
            ? `✓ ${choice.label} is the cover the book will be added with.`
            : `✓ Cover saved (${choice.label}). Covers are saved right away; Apply Changes is for the fields.`;
    });

    revertBtn.addEventListener("click", () => void run(async () => {
        say("Bringing back the previous cover…");
        const res = await revertCover(book);
        revertBtn.hidden = !res.hasBackup;
        return "✓ The previous cover is back.";
    }));

    // ---- Sources --------------------------------------------------------------------

    /** The current cover, first in the list (reloaded after a change). */
    async function loadCurrent(): Promise<void> {
        currentStale = false;
        const fresh = await currentCover(book);
        if (current) remove(current);
        current = fresh;
        add(current, { first: true });
        if (current && !selected.length) selected = [current]; // a click on another compares with it
        renderView();
    }

    let filesLoaded = false;
    async function loadBookFiles(): Promise<void> {
        filesLoaded = true;
        let formats: string[] = [];
        try {
            formats = await api<string[]>("GET", book.formats);
        } catch {
            /* the current cover and an upload still work */
        }
        const notes: string[] = [];
        // The placeholder's picture (one fetched from Hardcover, say).
        if (placeholderCover?.startsWith("/placeholder-covers/")) {
            add(await imageChoice(book, placeholderCover, "Placeholder's cover"));
        }
        const sources: [string, () => AsyncGenerator<CoverChoice>][] = [];
        if (formats.includes("pdf")) sources.push(["PDF", () => pdfPages(book)]);
        if (formats.includes("epub")) sources.push(["EPUB", () => epubPages(book)]);
        // A Kindle file, read as the EPUB the server converts it to (as the
        // reader does): the first of AZW3, AZW, MOBI the book has.
        const kindle = CONVERTED_FORMATS.find((f) => formats.includes(f));
        if (kindle) sources.push([kindle.toUpperCase(), () => epubPages(book, kindle)]);
        for (const [name, source] of sources) {
            say(`Loading the ${name}'s first pages…`);
            try {
                for await (const choice of source()) add(choice);
            } catch (err) {
                notes.push(`Couldn't read the ${name}: ${errorMessage(err)}`);
            }
        }
        say([hint(), ...notes].join(" "), notes.length > 0);
    }

    const hint = (): string =>
        cards.size ? "Click a cover to see it large next to the one shown; click it again to hide it." : "No covers to show: upload one.";

    fileEl.addEventListener("change", async () => {
        const file = fileEl.files?.[0];
        fileEl.value = "";
        if (!file) return;
        try {
            const choice = await fileChoice(book, file);
            add(choice, { first: true });
            selected = current ? [current, choice] : [choice]; // against the cover it would replace
            renderView();
            say(`${choice.label}: compare it, then click "Use this cover" to save it.`);
        } catch (err) {
            say(`Couldn't read ${file.name}: ${errorMessage(err)}`, true);
        }
    });

    // ---- Online: covers by ISBN, or by title and author ---------------------------------

    /** The sources with covers (Go: coverSources in lookup.go), the likeliest best first. */
    const sources: [id: string, name: string][] = [
        ...(lookup?.hardcover ? [["hardcover", "Hardcover"] as [string, string]] : []),
        ["openlibrary", "Open Library"],
    ];
    const sourceNames = sources.map(([, name]) => name).join(" and ");

    type Query = { isbn: string } | { title: string; author: string };
    const field = (name: string): string =>
        lookup?.form.querySelector<HTMLInputElement>(`[name="${name}"]`)?.value.trim() ?? "";
    const byIsbn = (): Query | null => {
        const isbn = field("identifier_isbn");
        return isbn ? { isbn } : null;
    };
    const byTitle = (): Query | null => {
        const title = field("title");
        return title ? { title, author: tidyAuthors(field("creators"))[0] ?? "" } : null;
    };
    const describeQuery = (q: Query): string =>
        "isbn" in q ? `ISBN ${q.isbn}` : `“${q.title}”${q.author ? ` by ${q.author}` : ""}`;

    let kept: CoverCandidate[] = []; // of the matches ticked in the lookup bar (web/isbn-tools.ts)
    const online = new Set<string>(); // cover URLs already in the list
    let searching = false;

    const updateOnline = (): void => {
        for (const [btn, q] of [[isbnBtn, byIsbn()], [titleBtn, byTitle()]] as const) {
            btn.hidden = !lookup || !q;
            btn.disabled = searching;
            if (q) btn.title = `Sends ${describeQuery(q)} to ${sourceNames}`;
        }
    };
    lookup?.form.addEventListener("input", updateOnline);
    document.addEventListener("cf:cover-candidates", (e) => {
        kept = (e as CustomEvent<CoverCandidate[]>).detail;
    });

    /** Adds a lookup's cover to the choices; else says why not. */
    async function addOnline(url: string, label: string): Promise<CoverChoice | string> {
        if (!url.startsWith("/metadata/lookup/cover?")) return "cover unavailable";
        // Open Library's covers count against its limit too: wait for room, and say so.
        const from = new URLSearchParams(url.slice(url.indexOf("?") + 1)).get("src") ?? "";
        const name = sources.find(([id]) => id === from)?.[1] ?? label;
        const why = await waitForRoom(from, "cover", waitNotice(say, status, name));
        if (why) return why;
        const choice = await imageChoice(book, `${url}&wait=1`, label);
        if (!choice) return "cover unavailable";
        online.add(url);
        add(choice, { first: true });
        return choice;
    }

    /** One source's covers for q, and its answer in words. */
    async function searchSource(id: string, name: string, q: Query): Promise<{ added: CoverChoice[]; answer: string }> {
        const added: CoverChoice[] = [];
        try {
            const r = await pacedLookup(id, { ...q }, waitNotice(say, status, name));
            if (!r.matches?.length) return { added, answer: r.error || "no match" };
            const covers = new Map<string, string>(); // URL: its book's title
            for (const m of r.matches) if (m.cover && !covers.has(m.cover)) covers.set(m.cover, m.option.Title);
            if (!covers.size) return { added, answer: "no cover" };
            let listed = 0;
            let problem = "";
            for (const [url, title] of covers) {
                if (online.has(url)) {
                    listed++;
                    continue;
                }
                // A title can match other books: say which one this is.
                const got = await addOnline(url, "isbn" in q || !title ? name : `${name}: ${title}`);
                if (typeof got === "string") problem = got;
                else added.push(got);
            }
            const parts = [added.length ? `${added.length} found` : "", listed ? `${listed} already listed` : "", problem];
            return { added, answer: parts.filter(Boolean).join(", ") };
        } catch (err) {
            return { added, answer: errorMessage(err) };
        }
    }

    /** Asks every source at once; their covers join the list as they come. */
    async function searchOnline(q: Query | null): Promise<void> {
        if (!q || searching) return;
        if ("isbn" in q && !validIsbn(q.isbn)) {
            say(`${q.isbn} isn't a valid ISBN (wrong length or check digit).`, true);
            return;
        }
        searching = true;
        updateOnline();
        say(`Searching ${sourceNames} for ${describeQuery(q)}…`);
        try {
            const results = await Promise.all(sources.map(([id, name]) => searchSource(id, name, q)));
            const added = results.flatMap((r) => r.added);
            // The covers of the lookup bar's ticked matches, too.
            for (const k of kept) {
                if (online.has(k.url)) continue;
                const got = await addOnline(k.url, k.source);
                if (typeof got !== "string") added.push(got);
            }
            if (added[0]) {
                selected = current ? [current, added[0]] : [added[0]];
                renderView();
            }
            const answers = sources.map(([, name], i) => `${name}: ${results[i]!.answer}`).join(" · ");
            const next = "isbn" in q && !added.length && byTitle() ? " Try Search online by title & author." : "";
            say(`Covers for ${describeQuery(q)}. ${answers}.${next}`);
        } catch (err) {
            say(`Lookup failed: ${errorMessage(err)}`, true);
        } finally {
            searching = false;
            updateOnline();
        }
    }
    isbnBtn.addEventListener("click", () => void searchOnline(byIsbn()));
    titleBtn.addEventListener("click", () => void searchOnline(byTitle()));
    updateOnline();

    // ---- Opening ---------------------------------------------------------------------

    opener.addEventListener("click", () => {
        updateOnline(); // the fields may have changed without an input event
        if (!dialog.open) dialog.showModal();
        say(filesLoaded ? hint() : "Loading the book's covers…");
        void fetchCoverStatus(book).then((s) => (revertBtn.hidden = !s.hasBackup));
        void (async () => {
            if (currentStale) await loadCurrent();
            if (!filesLoaded) await loadBookFiles();
            else say(hint());
        })();
    });
    closeOnBackdropClick(dialog);

    // ---- A default cover ---------------------------------------------------------------

    if (autoDefault) {
        void (async () => {
            if ((await fetchCoverStatus(book)).hasCover || filesLoaded) return;
            await loadBookFiles(); // the choices are then ready when the dialog opens
            // As on upload: the EPUB's own cover, else a Kindle file's, else the first page offered.
            const choices = [...cards.keys()].filter((c) => c.save);
            const own = ["EPUB", ...CONVERTED_FORMATS.map((f) => f.toUpperCase())].map((n) => `${n} cover`);
            const first = own.map((l) => choices.find((c) => c.label === l)).find((c) => c) ?? choices[0];
            if (!first?.save || busy || (await fetchCoverStatus(book)).hasCover) return; // the admin already chose
            try {
                await first.save();
                currentStale = true;
                if (dialog.open) await loadCurrent();
                onChanged(`✓ ${first.label} is the cover for now. Click the cover to choose another.`);
            } catch (err) {
                console.warn("Couldn't save a default cover:", err);
            }
        })();
    }
}
