// The metadata editor's ISBN tools and online lookup: find ISBNs in the
// book's own files, and look the book up online. Both only offer
// choices: a found ISBN goes into the form when the admin clicks Use, and
// the matches the admin ticks become sources like
// "current", picked field by field or all at once. Nothing is saved until
// Apply.
//
// Lookups only on a click: by ISBN (the bar's box, which follows the form's
// ISBN field and fills it), or by title and author, a button each. One
// search asks every source the server offers (Open Library, and Google
// Books and Hardcover when they're set up) at once, each paced to its own
// limits, and lists their matches as they come, grouped by source.

import type { BookTarget } from "./book-target.js";
import { api, closeOnBackdropClick, el, errorMessage, icon, lineIcon, maybeId } from "./dom.js";
import type { CoverCandidate, IsbnCandidate, IsbnResponse, LookupResult, MetaSource } from "./types.js";
import { pacedLookup, waitNotice } from "./lookup-pace.js";
import { openPdf } from "./vendor.js";

/** What the tools need from the editor. */
export interface IsbnToolsHost {
    book: BookTarget;
    form: HTMLFormElement;
    /** The ISBN field's value. */
    currentIsbn(): string;
    /** Title and first author in the form, to look up a book without an ISBN. */
    titleAndAuthor(): { title: string; author: string };
    /** Put an ISBN in the ISBN field. */
    useIsbn(isbn: string): void;
    /**
     * With the ISBN field empty, move an identifier without a scheme whose
     * value is one of these ISBN-13s into it. Returns its value, or null.
     */
    adoptUnlabeledIsbn(isbn13s: string[]): string | null;
    /** Offer a lookup's match as a source under every field (by its Format). */
    addSource(meta: MetaSource): void;
    /** Take that source's pills away again. */
    removeSource(format: string): void;
    /** What taking all of meta would change, for the lookup dialog. */
    preview(meta: MetaSource): HTMLElement[];
    /** Take every value meta has, then apply. */
    acceptAll(meta: MetaSource): void;
}

/** Where an ISBN was found, in words. */
const FOUND_IN: Record<IsbnCandidate["source"], string> = {
    opf: "EPUB metadata",
    exth: "MOBI header",
    xmp: "PDF metadata",
    text: "text",
};

/** Lookup sources (Go: lookupSources in lookup.go). */
type Source = "openlibrary" | "google" | "hardcover";
const SOURCE_NAMES: Record<Source, string> = { openlibrary: "Open Library", google: "Google Books", hardcover: "Hardcover" };

/** "Opens in a new window": a box with an arrow out of its corner. */
const EXTERNAL_ICON = () => icon(lineIcon(12), "M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6", "M15 3h6v6", "M10 14 21 3");

/** Pages of a PDF read for ISBNs: copyright pages are near either end. */
const PDF_FIRST_PAGES = 5;
const PDF_LAST_PAGES = 3;

/** Whether value is an ISBN-10 or ISBN-13 with a right check digit (hyphens and spaces allowed). */
export function validIsbn(value: string): boolean {
    const d = value.replace(/[\s-]/g, "").toUpperCase();
    if (/^[0-9]{9}[0-9X]$/.test(d)) {
        let sum = 0;
        for (let i = 0; i < 10; i++) sum += (d[i] === "X" ? 10 : Number(d[i])) * (10 - i);
        return sum % 11 === 0;
    }
    if (/^97[89][0-9]{10}$/.test(d)) {
        let sum = 0;
        for (let i = 0; i < 13; i++) sum += Number(d[i]) * (i % 2 ? 3 : 1);
        return sum % 10 === 0;
    }
    return false;
}

/**
 * The ISBN's page on WorldCat, as the book page links it (Go: identifierURL
 * in book.go), or "" if it isn't an ISBN's shape. Only 10 or 13 digits
 * (an X last) ever go into the path.
 */
export function worldcatIsbnUrl(value: string): string {
    const d = value.replace(/[\s-]/g, "").toUpperCase();
    return /^(?:[0-9]{9}[0-9X]|[0-9]{13})$/.test(d) ? `https://search.worldcat.org/isbn/${d}` : "";
}

/**
 * A link to an ISBN's page on WorldCat, opening in a new tab. Calling the
 * returned sync(isbn) shows it while isbn has an ISBN's shape and hides it
 * otherwise. Nothing is sent until it's clicked.
 */
export function worldcatLink(className: string): { link: HTMLAnchorElement; sync: (isbn: string) => void } {
    const link = el("a", {
        className,
        target: "_blank",
        rel: "noopener noreferrer",
        hidden: true,
    }, "WorldCat", EXTERNAL_ICON());
    const sync = (raw: string): void => {
        const isbn = raw.trim();
        const href = worldcatIsbnUrl(isbn);
        link.hidden = !href;
        if (href) {
            link.href = href;
            link.title = `Open ISBN ${isbn} on WorldCat in a new tab`;
        } else {
            link.removeAttribute("href");
        }
    };
    return { link, sync };
}

/** An ISBN as 13 digits, so "0-13-419044-0" and "9780134190440" compare equal. */
export function isbnDigits(value: string): string {
    const d = value.replace(/[^0-9Xx]/g, "").toUpperCase();
    if (d.length !== 10) return d;
    const core = "978" + d.slice(0, 9);
    let sum = 0;
    for (let i = 0; i < 12; i++) sum += Number(core[i]) * (i % 2 ? 3 : 1);
    return core + ((10 - (sum % 10)) % 10);
}

/**
 * The PDF's XMP packet and the text of its first and last few pages, read
 * with pdf.js (Go has no reliable PDF text extraction). Only those pages are
 * fetched, with range requests.
 */
async function readPdf(book: BookTarget): Promise<{ xmp: string; pages: string[] }> {
    const pdf = await openPdf(book.file("pdf"), { disableAutoFetch: true, disableStream: true });
    try {
        let xmp = "";
        try {
            xmp = (await pdf.getMetadata()).metadata?.getRaw() ?? "";
        } catch {
            /* no usable XMP: the pages may still have an ISBN */
        }
        const pages: string[] = [];
        for (let n = 1; n <= pdf.numPages; n++) {
            if (n > PDF_FIRST_PAGES && n <= pdf.numPages - PDF_LAST_PAGES) continue;
            const content = await (await pdf.getPage(n)).getTextContent();
            let text = "";
            for (const item of content.items) {
                if ("str" in item) text += item.str + (item.hasEOL ? "\n" : "");
            }
            pages.push(text);
        }
        return { xmp, pages };
    } finally {
        void pdf.destroy();
    }
}

export function mountIsbnTools(host: IsbnToolsHost): void {
    const findEl = maybeId("btn-find-isbns", HTMLButtonElement);
    const refreshEl = maybeId("btn-refresh-isbns", HTMLButtonElement);
    const panelEl = maybeId("isbn-panel");
    const statusEl = maybeId("isbn-status");
    const listEl = maybeId("isbn-candidates");
    if (!findEl || !refreshEl || !panelEl || !statusEl || !listEl) return;
    // Non-null from here on (also inside the functions below).
    const findBtn: HTMLButtonElement = findEl;
    const refreshBtn: HTMLButtonElement = refreshEl;
    const panel: HTMLElement = panelEl;
    const status: HTMLElement = statusEl;
    const list: HTMLElement = listEl;
    const lookups = mountLookup(host); // null with -no-lookups

    const say = (text: string, isError = false): void => {
        status.textContent = text;
        status.classList.toggle("error", isError);
    };

    // ---- Finding ISBNs in the book's files --------------------------------

    let candidates: IsbnCandidate[] = [];

    const render = (): void => {
        const inField = isbnDigits(host.currentIsbn());
        list.replaceChildren(
            ...candidates.map((c) => {
                const actions = el("span", { className: "isbn-actions" });
                if (inField === c.isbn13) {
                    actions.append(el("span", { className: "isbn-in-use" }, "in the ISBN field"));
                } else {
                    const use = el("button", { type: "button", className: "meta-source-btn", title: "Put this ISBN in the ISBN field" }, "Use");
                    use.addEventListener("click", () => {
                        host.useIsbn(c.isbn13);
                        render();
                    });
                    actions.append(use);
                }
                if (lookups) {
                    const look = el("button", { type: "button", className: "meta-source-btn", title: "Look this ISBN up online" }, "Look up");
                    look.addEventListener("click", () => lookups.lookUpIsbn(c.isbn13));
                    actions.append(look);
                }
                return el(
                    "li",
                    { className: "isbn-candidate" },
                    el("code", { className: "isbn-value" }, c.isbn13),
                    c.label ? el("span", { className: "isbn-label" }, c.label) : "",
                    el("span", { className: "isbn-where", title: c.file }, `${FOUND_IN[c.source] ?? c.source} · ${c.file}`),
                    actions,
                );
            }),
        );
    };

    // "in the ISBN field" follows the field, however it changes.
    let frame = 0;
    const scheduleRender = (): void => {
        if (frame || !candidates.length) return;
        frame = requestAnimationFrame(() => {
            frame = 0;
            render();
        });
    };
    host.form.addEventListener("input", scheduleRender);
    host.form.addEventListener("click", scheduleRender);

    /** Set when an unlabeled identifier was moved into the ISBN field. */
    let moved = "";
    const show = (res: IsbnResponse, note = ""): void => {
        candidates = res.candidates;
        // A common mix-up: the book's ISBN saved as an identifier without a
        // scheme. If it's one found in the files, it is the ISBN.
        const adopted = host.adoptUnlabeledIsbn(candidates.map((c) => c.isbn13));
        if (adopted) moved = `Moved the unlabeled identifier ${adopted} into the ISBN field: it's an ISBN in the book's files.`;
        render();
        // Ebook editions come first: the likeliest one to look up.
        if (candidates[0]) lookups?.suggestIsbn(candidates[0].isbn13);
        const n = candidates.length;
        const found = n === 0
            ? "No ISBNs found in the book's files."
            : `Found ${n} ISBN${n === 1 ? "" : "s"} in the book's files${n > 1 ? ", ebook editions first" : ""}.`;
        say([found, moved, note].filter(Boolean).join(" "));
    };

    let finding = false;
    async function find(): Promise<void> {
        if (finding) return;
        finding = true;
        refreshBtn.disabled = true;
        findBtn.hidden = true; // the results have Refresh
        panel.hidden = false;
        say("Looking through the book's files…");
        const url = host.book.isbns;
        try {
            let res = await api<IsbnResponse>("GET", url);
            if (res.pdf) {
                show(res, `Reading ${res.pdf}…`);
                try {
                    res = await api<IsbnResponse>("POST", url, await readPdf(host.book));
                    show(res);
                } catch (err) {
                    show(res, `Couldn't read ${res.pdf}: ${errorMessage(err)}`);
                }
            } else {
                show(res);
            }
        } catch (err) {
            say(`Couldn't search the book's files: ${errorMessage(err)}`, true);
        } finally {
            finding = false;
            refreshBtn.disabled = false;
        }
    }
    findBtn.addEventListener("click", () => void find());
    refreshBtn.addEventListener("click", () => void find());

    // The ISBN field's own Look up button, shown while the field has an ISBN.
    const lookupIsbnBtn = maybeId("btn-lookup-isbn", HTMLButtonElement);
    if (lookupIsbnBtn && lookups) {
        const sync = (): void => {
            lookupIsbnBtn.hidden = !host.currentIsbn();
        };
        sync();
        // The field changes by typing, and by clicks anywhere: pills, Use,
        // Undo, the lookup dialog's Accept all.
        document.addEventListener("input", sync);
        document.addEventListener("click", () => requestAnimationFrame(sync));
        lookupIsbnBtn.addEventListener("click", () => {
            const isbn = host.currentIsbn();
            if (isbn) lookups.lookUpIsbn(isbn);
        });
    }

    // A book without an ISBN gets a search of its own files right away;
    // one with an ISBN only on a click. Neither contacts another site: only
    // the Look up buttons do.
    if (!host.currentIsbn()) void find();
}

/**
 * The lookup bar at the top of the editor, its list of matches and the
 * lookup dialog. Returns null when lookups are off (-no-lookups).
 */
function mountLookup(host: IsbnToolsHost): { lookUpIsbn(isbn: string): void; suggestIsbn(isbn: string): void } | null {
    const barEl = maybeId("lookup-bar");
    const statusEl = maybeId("lookup-status");
    const isbnFormEl = maybeId("lookup-isbn-form", HTMLFormElement);
    const isbnBoxEl = maybeId("lookup-isbn", HTMLInputElement);
    const titleEl = maybeId("lookup-search-title", HTMLButtonElement);
    const listEl = maybeId("lookup-results");
    const dialogEl = maybeId("lookup-dialog", HTMLDialogElement);
    if (!barEl || !statusEl || !isbnFormEl || !isbnBoxEl || !titleEl || !listEl || !dialogEl) return null;
    const bar: HTMLElement = barEl;
    const status: HTMLElement = statusEl;
    const isbnForm: HTMLFormElement = isbnFormEl;
    const isbnBox: HTMLInputElement = isbnBoxEl;
    const isbnBtn = isbnForm.querySelector<HTMLButtonElement>("button[type=submit]");
    const titleBtn: HTMLButtonElement = titleEl;
    const list: HTMLElement = listEl;
    const dialog: HTMLDialogElement = dialogEl;
    /** The sources a search asks, in the order their matches are listed. */
    const sources: Source[] = [
        "openlibrary",
        ...(bar.dataset["google"] === "1" ? (["google"] as const) : []),
        ...(bar.dataset["hardcover"] === "1" ? (["hardcover"] as const) : []),
    ];
    const sourceNames = (): string => {
        const names = sources.map((s) => SOURCE_NAMES[s]);
        return names.length > 1 ? `${names.slice(0, -1).join(", ")} and ${names.at(-1)}` : (names[0] ?? "");
    };

    // ---- Queries -----------------------------------------------------------

    type Query = { isbn: string } | { title: string; author: string };

    const byTitle = (): Query | null => {
        const { title, author } = host.titleAndAuthor();
        return title ? { title, author } : null;
    };

    // The box shows the form's ISBN, following it when it changes; what's
    // typed in it stays until then.
    let formIsbn = host.currentIsbn();
    isbnBox.value = formIsbn;
    // The box's ISBN on WorldCat, beside Search ISBN: shown while the box
    // holds an ISBN's shape, opening in a new tab. Nothing is sent until
    // it's clicked.
    const worldcat = worldcatLink("btn-add-id lookup-search lookup-worldcat");
    isbnForm.append(worldcat.link);
    const syncWorldcat = (): void => worldcat.sync(isbnBox.value);
    syncWorldcat();
    const followForm = (): void => {
        const now = host.currentIsbn();
        if (now === formIsbn) return;
        formIsbn = isbnBox.value = now;
        syncWorldcat();
    };
    const describe = (q: Query): string =>
        "isbn" in q ? `ISBN ${q.isbn}` : `“${q.title}”${q.author ? ` by ${q.author}` : ""}`;

    // ---- Matches -------------------------------------------------------------

    interface Match {
        key: string;
        source: Source;
        meta: MetaSource;
        cover: string;
        /** Its pills' name while it's a source in the form ("Open Library 2"); null when not. */
        label: string | null;
    }

    /** What the list shows: the ticked matches first (they outlive a new search), then the last search's. */
    let matches: Match[] = [];
    const picked = (): Match[] => matches.filter((m) => m.label);

    const matchKey = (source: Source, meta: MetaSource): string => {
        const id = meta.Identifiers?.find((i) => ["olid", "google", "hardcover", "isbn"].includes(i.Scheme.toLowerCase()));
        return `${source}:${id ? `${id.Scheme}:${id.Value}` : `${meta.Title}\0${meta.Creators?.join(",") ?? ""}`}`.toLowerCase();
    };

    /** The lowest free name for a source: "Open Library", then "Open Library 2", … */
    function freeLabel(source: Source): string {
        const taken = new Set(picked().map((m) => m.label));
        for (let n = 1; ; n++) {
            const label = n === 1 ? SOURCE_NAMES[source] : `${SOURCE_NAMES[source]} ${n}`;
            if (!taken.has(label)) return label;
        }
    }

    const asSource = (m: Match): MetaSource => ({ ...m.meta, Format: m.label ?? SOURCE_NAMES[m.source], External: true });

    /** Tells the cover dialog about the ticked matches' covers. */
    function announceCovers(): void {
        const covers = picked().flatMap((m) => (m.cover ? [{ source: m.label ?? "", url: m.cover }] : []));
        document.dispatchEvent(new CustomEvent<CoverCandidate[]>("cf:cover-candidates", { detail: covers }));
    }

    /** Ticks a match: its values become pills under each field. */
    function pick(m: Match): void {
        if (m.label) return;
        m.label = freeLabel(m.source);
        host.addSource(asSource(m));
        announceCovers();
        renderList();
    }

    function unpick(m: Match): void {
        if (!m.label) return;
        host.removeSource(m.label);
        m.label = null;
        announceCovers();
        renderList();
    }

    // ---- The bar -----------------------------------------------------------

    let busy = false;
    /** What the last search found, in words; empty before the first. */
    let found = "";

    const say = (text: string, isError = false): void => {
        status.textContent = text;
        status.classList.toggle("error", isError);
    };

    /** Before a search: what to do. After: what was found. */
    function renderStatus(): void {
        if (busy) return;
        if (found) return say(found);
        // How it works is behind the bar's info button.
        say(`Look up on ${sourceNames()}`);
    }

    function renderActions(): void {
        if (isbnBtn) isbnBtn.disabled = busy;
        titleBtn.disabled = busy;
        const t = byTitle();
        titleBtn.title = t ? `Sends ${describe(t)} to ${sourceNames()}` : "Needs a title";
        if (isbnBtn) isbnBtn.title = `Sends the ISBN to ${sourceNames()}, and puts it in the ISBN field`;
    }

    /** The match's own page on the site it came from; "" when it has no id. */
    const pageUrl = (m: Match): string => {
        const id = (scheme: string): string =>
            m.meta.Identifiers?.find((i) => i.Scheme.toLowerCase() === scheme)?.Value ?? "";
        if (m.source === "google") {
            const g = id("google");
            return g ? `https://books.google.com/books?id=${encodeURIComponent(g)}` : "";
        }
        if (m.source === "hardcover") {
            const slug = id("hardcover");
            return /^[a-z0-9][a-z0-9-]{0,199}$/.test(slug) ? `https://hardcover.app/books/${slug}` : "";
        }
        // An edition (OL…M) when the ISBN found one, else the work (OL…W).
        const olid = id("olid");
        if (/^OL\d+M$/i.test(olid)) return `https://openlibrary.org/books/${olid}`;
        if (/^OL\d+W$/i.test(olid)) return `https://openlibrary.org/works/${olid}`;
        return "";
    };

    /** The source's name (its pills' name once ticked), linking to the match's page. */
    function resultLabel(m: Match): HTMLElement {
        const name = m.label ?? SOURCE_NAMES[m.source];
        const url = pageUrl(m);
        if (!url) return el("span", { className: "lookup-result-label" }, name);
        const a = el("a", { className: "lookup-result-label", href: url, target: "_blank", rel: "noopener noreferrer", title: `Open this ${SOURCE_NAMES[m.source]} page in a new tab` }, name);
        a.append(EXTERNAL_ICON());
        return a;
    }

    function renderList(): void {
        list.hidden = matches.length === 0;
        list.replaceChildren(
            ...matches.map((m) => {
                const meta = m.meta;
                const box = el("input", { type: "checkbox", checked: !!m.label, title: "Offer its values under each field" });
                box.addEventListener("change", () => {
                    if (box.checked) pick(m);
                    else unpick(m);
                });
                const ids = (meta.Identifiers ?? []).map((i) => `${i.Scheme}: ${i.Value}`);
                const details = [meta.Date.slice(0, 4), meta.Publisher, (meta.Languages ?? []).join(", "), ...ids].filter(Boolean).join(" · ");
                const compare = el("button", { type: "button", className: "meta-source-btn", title: "Compare with the current metadata" }, "Compare");
                compare.addEventListener("click", () => openDialog(m));
                return el(
                    "li",
                    { className: `lookup-result${m.label ? " picked" : ""}` },
                    el(
                        "label",
                        { className: "lookup-pick" },
                        box,
                        el(
                            "span",
                            { className: "lookup-result-text" },
                            el("strong", {}, meta.Title || "(no title)"),
                            meta.Creators?.length ? el("span", { className: "lookup-result-by" }, ` by ${meta.Creators.join(", ")}`) : "",
                            details ? el("span", { className: "lookup-result-meta" }, details) : "",
                        ),
                    ),
                    resultLabel(m),
                    compare,
                );
            }),
        );
    }

    const render = (): void => {
        followForm();
        renderStatus();
        renderActions();
    };
    // The box and the buttons' titles follow the form.
    host.form.addEventListener("input", render);
    host.form.addEventListener("click", () => requestAnimationFrame(render));
    isbnBox.addEventListener("input", () => {
        renderStatus();
        syncWorldcat();
    });

    // ---- Asking ------------------------------------------------------------

    /** One lookup at a time (each asks every source); errors go to the bar. */
    async function run(work: () => Promise<void>): Promise<void> {
        if (busy) return;
        busy = true;
        renderActions();
        try {
            await work();
        } catch (err) {
            found = `Lookup failed: ${errorMessage(err)}`;
            say(found, true);
        } finally {
            busy = false;
            renderActions();
        }
    }

    const tickHint = (n: number): string =>
        n > 1 ? " Tick the right ones to offer their values under each field (the same value is one pill), or Compare one." : " Tick it to offer its values under each field, or Compare it.";

    /**
     * Asks every source at once. The ticked matches stay at the top of the
     * list; each source's matches follow as they come, in source order. A
     * source's likely right match is ticked: its only one, or those of a
     * title search with an edition of the form's ISBN.
     */
    function search(q: Query): void {
        void run(async () => {
            const formIsbn = host.currentIsbn();
            // Compared on the server, not sent on.
            const extra: Record<string, string> = !("isbn" in q) && validIsbn(formIsbn) ? { match_isbn: formIsbn } : {};
            const kept = picked();
            const keptKeys = new Map(kept.map((m) => [m.key, m]));
            const bySource = new Map<Source, Match[]>();
            /** Each source's answer in words, once it has answered. */
            const answers = new Map<Source, { n: number; error: string }>();
            let ticked = 0;
            matches = kept;
            renderList();

            const progress = (): string =>
                sources
                    .map((s) => {
                        const a = answers.get(s);
                        const what = !a ? "searching…" : a.n ? `${a.n} found` : a.error || "no match";
                        return `${SOURCE_NAMES[s]}: ${what}`;
                    })
                    .join(" · ");
            say(`Searching for ${describe(q)}… ${progress()}`);

            const place = (source: Source, r: LookupResult): void => {
                const answer: Match[] = [];
                for (const { option, cover } of r.matches ?? []) {
                    const key = matchKey(source, option);
                    const m = keptKeys.get(key) ?? answer.find((x) => x.key === key) ?? { key, source, meta: option, cover: cover ?? "", label: null };
                    if (!answer.includes(m)) answer.push(m);
                }
                bySource.set(source, answer);
                matches = [...kept, ...sources.flatMap((s) => (bySource.get(s) ?? []).filter((m) => !kept.includes(m)))];
                renderList();
                const isbnKeys = new Set((r.matches ?? []).filter((x) => x.hasIsbn).map((x) => matchKey(source, x.option)));
                const sure = answer.length === 1 ? answer : answer.filter((m) => isbnKeys.has(m.key));
                for (const m of sure) {
                    if (!m.label) ticked++;
                    pick(m); // a ticked one stays as it is
                }
            };

            await Promise.all(
                sources.map(async (source) => {
                    let r: LookupResult;
                    try {
                        // Paced: past a source's burst it waits (and says so) rather than come back cut short.
                        r = await pacedLookup(source, { ...q, ...extra }, waitNotice(say, status, SOURCE_NAMES[source]));
                    } catch (err) {
                        r = { source, error: errorMessage(err) };
                    }
                    place(source, r);
                    answers.set(source, { n: bySource.get(source)?.length ?? 0, error: r.error ?? "" });
                    if (answers.size < sources.length) say(`Searching for ${describe(q)}… ${progress()}`);
                }),
            );

            const n = sources.reduce((sum, s) => sum + (bySource.get(s)?.length ?? 0), 0);
            if (n) {
                let hint = tickHint(n);
                if (ticked && ticked === n) hint = ` ${n === 1 ? "It's" : "They're"} ticked: the values are under each field (untick a wrong book).`;
                else if (ticked) hint = ` Ticked the likeliest (${ticked}); tick others to compare them too.`;
                found = `Found ${n === 1 ? "a book" : `${n} books`} for ${describe(q)}. ${progress()}.${hint}`;
            } else {
                found = `No match for ${describe(q)}. ${progress()}.`;
                if ("isbn" in q) found += " Try Search title & author.";
            }
            say(found, !n && [...answers.values()].every((a) => a.error));
        });
    }

    // By ISBN: a valid one also goes into the form's ISBN field.
    isbnForm.addEventListener("submit", (e) => {
        e.preventDefault();
        const isbn = isbnBox.value.trim();
        if (!isbn) {
            say("Enter the book's ISBN to search by it.", true);
            isbnBox.focus();
            return;
        }
        if (!validIsbn(isbn)) {
            say(`${isbn} isn't a valid ISBN (wrong length or check digit).`, true);
            isbnBox.focus();
            return;
        }
        if (isbnDigits(isbn) !== isbnDigits(host.currentIsbn())) {
            host.useIsbn(isbn);
            formIsbn = host.currentIsbn();
        }
        search({ isbn });
    });
    titleBtn.addEventListener("click", () => {
        const q = byTitle();
        if (q) search(q);
        else say("Add a title to search by title and author.", true);
    });

    // ---- The dialog: one match vs the current metadata ----------------------

    const keepBtn = maybeId("lookup-keep", HTMLButtonElement);
    const acceptBtn = maybeId("lookup-accept", HTMLButtonElement);
    let shown: Match | null = null;

    function openDialog(m: Match): void {
        shown = m;
        if (keepBtn) keepBtn.hidden = !!m.label;
        const title = maybeId("lookup-title");
        if (title) title.textContent = `${m.label ?? SOURCE_NAMES[m.source]} vs current metadata`;
        maybeId("lookup-body")?.replaceChildren(...host.preview(asSource(m)));
        if (!dialog.open) dialog.showModal();
    }

    keepBtn?.addEventListener("click", () => {
        if (shown) pick(shown);
        dialog.close();
    });
    acceptBtn?.addEventListener("click", () => {
        if (!shown) return;
        pick(shown);
        dialog.close();
        host.acceptAll(asSource(shown));
    });
    closeOnBackdropClick(dialog);

    render();
    return {
        lookUpIsbn(isbn) {
            bar.scrollIntoView({ behavior: "smooth", block: "nearest" });
            isbnBox.value = isbn;
            syncWorldcat();
            search({ isbn });
        },
        // An ISBN found in the book's files, for a book whose ISBN field is
        // empty: ready to search, without searching. Never over what's typed.
        suggestIsbn(isbn) {
            if (host.currentIsbn() || isbnBox.value.trim()) return;
            isbnBox.value = isbn;
            syncWorldcat();
        },
    };
}
