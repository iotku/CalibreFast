/**
 * What readers sent the staff (/review, templates/review.html; Go:
 * contributions.go, suggestions.go, reports.go, requests.go): suggested
 * edits, problem reports and book requests, each list fetched and drawn
 * here. Everything in them came from readers or books (hostile), so it's
 * built with el() and textContent only.
 *
 * Deciding a report acts at once and offers Undo. Declining a request
 * deletes other people's requests, so it asks first (.dialog--danger).
 */

import { api, el, errorMessage, safeUrl } from "./dom.js";
import { showAnchoredNote } from "./anchored-note.js";
import { parseUploadChunkBytes, uploadFiles } from "./chunked-upload.js";
import { FIELDS, STATUS_WORDS, askReply, day, fieldText, type ContributionBook, type Report, type Suggestion } from "./contributions.js";
import type { Book } from "./types.js";

const main = document.querySelector<HTMLElement>(".review-page")!;
const writable = main.dataset["writable"] === "true";

/** Says text in a floating notice, with an optional Undo. */
function say(text: string, isError = false, undo?: () => void): void {
    showAnchoredNote(text, {
        tone: isError ? "error" : "notice",
        replace: true,
        ...(undo ? { action: { label: "Undo", onClick: undo } } : {}),
    });
}

function body(list: string): HTMLUListElement {
    return main.querySelector<HTMLUListElement>(`[data-list-body="${list}"]`)!;
}

function setCount(list: string, n: number | null): void {
    const c = main.querySelector<HTMLElement>(`[data-count="${list}"]`);
    if (c) c.textContent = n ? `(${n})` : "";
}

function filter(list: string): string {
    return main.querySelector<HTMLSelectElement>(`.review-filter[data-list="${list}"]`)?.value ?? "open";
}

function bookLine(b: ContributionBook): HTMLElement {
    const title = b.in_library
        ? el("a", { className: "unmatched-title", href: `/book/get/${encodeURIComponent(b.uuid)}` }, b.title || "Untitled")
        : el("span", { className: "unmatched-title" }, b.title || "Untitled");
    const head = el("div", { className: "unmatched-head" }, title);
    if (b.authors) head.append(el("span", { className: "unmatched-authors" }, `by ${b.authors}`));
    return head;
}

function byLine(who: string | undefined, when: number, extra = ""): HTMLElement {
    return el("div", { className: "unmatched-meta" }, [who || "a deleted account", day(when), extra].filter(Boolean).join(" · "));
}

/** A reporter's role as a badge; staff stand out from readers. */
function roleBadge(role: NonNullable<Report["user_role"]>): HTMLElement {
    return el("span", { className: role === "reader" ? "auth-badge" : "auth-badge auth-badge--staff" }, role);
}

function empty(list: HTMLElement, text: string): void {
    list.replaceChildren(el("li", { className: "auth-muted review-empty" }, text));
}

// ---------------------------------------------------------------------------
// Suggestions
// ---------------------------------------------------------------------------

function suggestionRow(s: Suggestion): HTMLLIElement {
    const table = el("table", { className: "review-diff" });
    table.append(el("thead", {}, el("tr", {}, el("th", { scope: "col" }, "Field"), el("th", { scope: "col" }, "Now"), el("th", { scope: "col" }, "Suggested"))));
    const rows = el("tbody");
    for (const [name, label] of FIELDS) {
        const proposed = fieldText(s.proposed, name);
        if (proposed === null) continue;
        const base = fieldText(s.base, name) ?? "";
        const now = s.now ? (fieldText(s.now, name) ?? "") : base;
        const nowCell = el("td", { className: "review-was" }, now || "—");
        if (s.now && now !== base) nowCell.append(el("span", { className: "pill review-flag" }, "changed since"));
        rows.append(el("tr", {}, el("th", { scope: "row" }, label), nowCell, el("td", { className: "review-new" }, proposed || "(none)")));
    }
    table.append(rows);
    const li = el("li", { className: "card review-item" }, bookLine(s.book), byLine(s.user, s.created_at), el("div", { className: "review-diff-wrap" }, table));
    if (s.note) li.append(el("p", { className: "review-note" }, s.note));
    if (s.status !== "open") {
        li.append(el("p", { className: "unmatched-meta" }, `${STATUS_WORDS[s.status] ?? s.status}${s.reviewer ? ` by ${s.reviewer}` : ""} · ${day(s.reviewed_at)}${s.reply ? ` · “${s.reply}”` : ""}`));
        return li;
    }
    const actions = el("div", { className: "review-actions" });
    if (writable && s.book.in_library) {
        const accept = el("button", { type: "button", className: "btn-standard btn-primary" }, "Accept");
        accept.addEventListener("click", async () => {
            accept.disabled = true;
            try {
                await api("POST", `/api/review/suggestions/${s.id}/accept`);
                li.remove();
                say(`Accepted the suggestion for “${s.book.title}”.`);
                void loadSuggestions();
            } catch (err) {
                accept.disabled = false;
                say(`Couldn't accept it: ${errorMessage(err)}`, true);
            }
        });
        actions.append(accept, el("a", { className: "btn-standard", href: `/book/edit/${encodeURIComponent(s.book.uuid)}?suggestion=${s.id}` }, "Review in the editor"));
    } else if (!s.book.in_library) {
        actions.append(el("span", { className: "auth-muted" }, "The book is no longer in the library."));
    }
    const decline = el("button", { type: "button", className: "btn-standard" }, "Decline…");
    decline.addEventListener("click", async () => {
        const reply = await askReply("Decline this suggestion?", `For “${s.book.title}”. The reader is told, with your reply.`, "Decline", false);
        if (reply === null) return;
        decline.disabled = true;
        try {
            await api("POST", `/api/review/suggestions/${s.id}`, { status: "declined", reply });
            li.remove();
            say(`Declined the suggestion for “${s.book.title}”.`);
            void loadSuggestions();
        } catch (err) {
            decline.disabled = false;
            say(`Couldn't decline it: ${errorMessage(err)}`, true);
        }
    });
    actions.append(decline);
    li.append(actions);
    return li;
}

async function loadSuggestions(): Promise<void> {
    const list = body("suggestions");
    const which = filter("suggestions");
    try {
        const ss = (await api<Suggestion[]>("GET", `/api/review/suggestions?status=${which}`)) ?? [];
        if (which === "open") setCount("suggestions", ss.length);
        if (!ss.length) return empty(list, which === "open" ? "No suggestions waiting." : "None decided yet.");
        list.replaceChildren(...ss.map(suggestionRow));
    } catch (err) {
        empty(list, `Couldn't load them: ${errorMessage(err)}`);
    }
}

// ---------------------------------------------------------------------------
// Reports
// ---------------------------------------------------------------------------

async function decideReport(r: Report, to: string, reply: string, row: HTMLElement): Promise<void> {
    const before = r.status;
    row.classList.add("is-leaving");
    try {
        await api("POST", `/api/review/reports/${r.id}`, { status: to, reply });
        row.remove();
        say(`“${r.book.title}”: ${STATUS_WORDS[to]?.toLowerCase() ?? to}.`, false, () => {
            void api("POST", `/api/review/reports/${r.id}`, { status: before, reply: r.reply })
                .then(() => loadReports())
                .catch((err: unknown) => say(`Couldn't undo it: ${errorMessage(err)}`, true));
        });
        void loadReports();
    } catch (err) {
        row.classList.remove("is-leaving");
        say(`Couldn't save it: ${errorMessage(err)}`, true);
    }
}

function reportRow(r: Report): HTMLElement {
    const facts = el("div", { className: "unmatched-facts" }, el("span", { className: "pill" }, r.label || r.reason));
    if (r.format) facts.append(el("span", { className: "pill" }, r.format.toUpperCase()));
    if (r.files_changed_at) {
        const what = r.reason === "cover" ? "cover changed" : "files changed";
        facts.append(el("span", { className: "pill review-flag" }, `${what} ${day(r.files_changed_at)}`));
    }
    const by = el("div", { className: "unmatched-meta" }, r.user || "a deleted account");
    if (r.user_role) by.append(" ", roleBadge(r.user_role));
    by.append(` · ${day(r.created_at)}`);
    const row = el("div", { className: "review-report" }, by, facts);
    if (r.note) row.append(el("p", { className: "review-note" }, r.note));
    if (r.status === "resolved" || r.status === "dismissed") {
        row.append(el("p", { className: "unmatched-meta" }, `${STATUS_WORDS[r.status]}${r.reviewer ? ` by ${r.reviewer}` : ""} · ${day(r.reviewed_at)}${r.reply ? ` · “${r.reply}”` : ""}`));
        return row;
    }
    const reply = el("input", { type: "text", className: "review-reply", maxLength: 1000, placeholder: "Reply to the reader (optional)" });
    reply.setAttribute("aria-label", "Reply to the reader");
    const button = (label: string, to: string, primary = false): HTMLButtonElement => {
        const b = el("button", { type: "button", className: "btn-standard" + (primary ? " btn-primary" : "") }, label);
        b.addEventListener("click", () => void decideReport(r, to, reply.value, row));
        return b;
    };
    const actions = el("div", { className: "review-actions" }, reply, button("Resolved", "resolved", true));
    if (r.status !== "wanted") actions.append(button("Better copy wanted", "wanted"));
    else actions.append(button("Back to waiting", "open"));
    actions.append(button("Dismiss", "dismissed"));
    row.append(actions);
    return row;
}

/**
 * The cover a cover report is about, as it is now, at the grid's small size
 * (space reserved, so nothing moves as it loads), with its size in pixels
 * once loaded (a poor cover is often a small one) and a link to it whole.
 */
function reportCover(b: ContributionBook, url: string | undefined): HTMLElement {
    if (!url?.startsWith("/cover/")) return el("div", { className: "review-cover review-cover--none" }, "No cover");
    const img = el("img", { src: url, alt: `Cover of ${b.title || "the book"}`, loading: "lazy", decoding: "async" });
    const size = el("span", { className: "unmatched-meta" }, "\u00a0"); // holds its line until the size is known
    img.addEventListener("load", () => {
        size.textContent = `${img.naturalWidth} × ${img.naturalHeight} px`;
    });
    img.addEventListener("error", () => {
        size.textContent = "Couldn't load it";
    });
    const link = el("a", { href: url, target: "_blank", rel: "noopener", title: "Open the whole cover" }, img);
    return el("figure", { className: "review-cover" }, link, el("figcaption", {}, size));
}

async function loadReports(): Promise<void> {
    const list = body("reports");
    const which = filter("reports");
    try {
        const rs = (await api<Report[]>("GET", `/api/review/reports?status=${which}`)) ?? [];
        if (which === "open") setCount("reports", rs.length);
        if (!rs.length) {
            const none: Record<string, string> = { open: "No reports waiting.", wanted: "No books on the list.", closed: "None decided yet." };
            return empty(list, none[which] ?? "None.");
        }
        // One entry per book, its reports under it.
        const byBook = new Map<string, Report[]>();
        for (const r of rs) byBook.set(r.book.uuid, [...(byBook.get(r.book.uuid) ?? []), r]);
        list.replaceChildren(
            ...[...byBook.values()].map((group) => {
                const b = group[0]!.book;
                const li = el("li", { className: "card review-item" }, bookLine(b));
                const cover = group.find((r) => r.reason === "cover");
                if (cover && b.in_library) li.append(reportCover(b, cover.cover));
                if (group.length > 1) li.append(el("div", { className: "unmatched-meta" }, `${group.length} reports`));
                li.append(...group.map(reportRow));
                return li;
            }),
        );
    } catch (err) {
        empty(list, `Couldn't load them: ${errorMessage(err)}`);
    }
}

// ---------------------------------------------------------------------------
// Requests
// ---------------------------------------------------------------------------

interface RequestGroup {
    key: string;
    title: string;
    authors: string;
    series?: string;
    number?: string;
    isbns?: string[];
    requesters: { user: string; note: string; created_at: number }[];
    first: number;
}

/** A path the server made for this site, or "". */
const sitePath = (href: string | undefined): string => (href && href.startsWith("/") && !href.startsWith("//") ? href : "");

function requestRow(g: RequestGroup): HTMLLIElement {
    const head = el("div", { className: "unmatched-head" }, el("span", { className: "unmatched-title" }, g.title || "Untitled"));
    if (g.authors) head.append(el("span", { className: "unmatched-authors" }, `by ${g.authors}`));
    const facts = el("div", { className: "unmatched-facts" });
    if (g.series) facts.append(el("span", { className: "pill" }, `${g.series}${g.number ? ` #${g.number}` : ""}`));
    for (const n of g.isbns ?? []) facts.append(el("span", { className: "pill" }, `ISBN ${n}`));
    facts.append(el("span", { className: "pill" }, `${g.requesters.length} ${g.requesters.length === 1 ? "reader" : "readers"}`));
    const who = el(
        "ul",
        { className: "review-requesters" },
        ...g.requesters.map((r) => el("li", {}, el("span", { className: "unmatched-meta" }, `${r.user} · ${day(r.created_at)}`), ...(r.note ? [el("p", { className: "review-note" }, r.note)] : []))),
    );
    const li = el("li", { className: "card review-item" }, head, facts, who);

    // Find it in the library: a copy may be here under another entry.
    const q = el("input", { type: "search", name: "q", value: [g.title, g.authors].filter(Boolean).join(" ") });
    const find = el(
        "form",
        { className: "unmatched-find" },
        el("label", { className: "unmatched-find-label" }, "Find it in the library", q),
        el("button", { type: "submit", className: "btn-standard" }, "Search"),
    );
    const results = el("ul", { className: "unmatched-results", hidden: true });
    find.addEventListener("submit", (e) => {
        e.preventDefault();
        const text = q.value.trim();
        if (!text) return;
        results.hidden = false;
        results.replaceChildren(el("li", { className: "auth-muted" }, "Searching…"));
        api<Book[]>("GET", `/api/search?q=${encodeURIComponent(text)}&page=1`)
            .then((books) => {
                const picks = (books ?? []).filter((b) => !b.series_card && !b.placeholder).slice(0, 8);
                if (!picks.length) return results.replaceChildren(el("li", { className: "auth-muted" }, "Nothing found. Try fewer words, or the author."));
                results.replaceChildren(
                    ...picks.map((b) => {
                        const use = el("button", { type: "button", className: "btn-standard btn-primary" }, "This is it");
                        use.addEventListener("click", () => void act("fill", { key: g.key, book_uuid: b.uuid }, use, `filled with “${b.title}”`));
                        const text = el("span", { className: "unmatched-result-text" }, el("a", { className: "unmatched-result-title", href: `/book/get/${encodeURIComponent(b.uuid)}` }, b.title || "Untitled"));
                        if (b.authors) text.append(el("span", { className: "unmatched-authors" }, `by ${b.authors}`));
                        return el("li", { className: "unmatched-result" }, text, use);
                    }),
                );
            })
            .catch((err: unknown) => results.replaceChildren(el("li", { className: "auth-error" }, `Couldn't search: ${errorMessage(err)}`)));
    });

    const promote = el("button", { type: "button", className: "btn-standard" }, "List as coming for everyone");
    promote.title = "Make a placeholder everyone sees, move the requests to it, and open its page";
    promote.addEventListener("click", () => void act("promote", { key: g.key }, promote, "listed as coming"));
    const actions = el("div", { className: "review-actions" });
    if (writable) actions.append(uploadButton(g));
    const decline = el("button", { type: "button", className: "btn-standard" }, "Decline…");
    decline.addEventListener("click", async () => {
        const n = g.requesters.length;
        const reply = await askReply(
            `Decline the request for “${g.title}”?`,
            `${n === 1 ? "The reader's request goes" : `All ${n} readers' requests go`}, and with it the book from their Saved list. Each reader is told, with your reply.`,
            "Decline",
            true,
        );
        if (reply === null) return;
        void act("decline", { key: g.key, reply }, decline, "declined");
    });
    actions.append(promote, decline);
    li.append(find, results, actions);

    async function act(what: "fill" | "promote" | "decline", payload: object, btn: HTMLButtonElement, done: string): Promise<void> {
        btn.disabled = true;
        try {
            const ans = await api<{ href?: string }>("POST", `/api/review/requests/${what}`, payload);
            const href = sitePath(safeUrl(ans?.href));
            if (what === "promote" && href) {
                location.assign(href); // its page: Add files
                return;
            }
            li.remove();
            say(`“${g.title}”: ${done}.`);
            void loadRequests();
        } catch (err) {
            btn.disabled = false;
            say(`Couldn't do it: ${errorMessage(err)}`, true);
        }
    }
    return li;
}

/**
 * Add the book's files…: they wait in the import queue with what the
 * readers asked for (Go: reviewRequestFilesHandler), and the review page
 * opens; adding the book there fills the requests. Nothing is listed for
 * everyone meanwhile.
 */
function uploadButton(g: RequestGroup): HTMLElement {
    const input = el("input", { type: "file", multiple: true, accept: ".epub,.pdf,.mobi,.azw3,.djvu,.cbz,.cbr", hidden: true });
    const pick = el("button", { type: "button", className: "btn-standard btn-primary" }, "Add the book's files…");
    pick.title = "Upload the book: it waits in the import queue to be reviewed, and adding it fills these requests";
    pick.addEventListener("click", () => input.click());
    input.addEventListener("change", async () => {
        const files = Array.from(input.files ?? []);
        if (!files.length) return;
        const label = files.length === 1 ? "the file" : `${files.length} files`;
        pick.disabled = true;
        say(`Uploading ${label}…`);
        try {
            const res = await uploadFiles<{ url: string }>({
                url: `/api/review/requests/${encodeURIComponent(g.key)}/files`,
                fieldName: "files",
                files,
                chunkBytes: parseUploadChunkBytes(main.dataset["uploadChunkBytes"]),
                onProgress: (p) => {
                    if (p.phase === "processing") return say(`Processing ${label}…`);
                    const pct = p.total > 0 ? Math.round((p.loaded / p.total) * 100) : 0;
                    if (pct > 0) say(`Uploading ${label} (${pct}%)…`);
                },
            });
            const href = sitePath(safeUrl(res.url));
            if (href) location.assign(href); // the review page: add it to the library there
        } catch (err) {
            say(`Couldn't upload: ${errorMessage(err)}`, true);
        } finally {
            pick.disabled = false;
            input.value = "";
        }
    });
    return el("span", { className: "review-upload" }, pick, input);
}

async function loadRequests(): Promise<void> {
    const list = body("requests");
    try {
        const gs = (await api<RequestGroup[]>("GET", "/api/review/requests")) ?? [];
        setCount("requests", gs.length);
        if (!gs.length) return empty(list, "No requests waiting.");
        list.replaceChildren(...gs.map(requestRow));
    } catch (err) {
        empty(list, `Couldn't load them: ${errorMessage(err)}`);
    }
}

for (const sel of main.querySelectorAll<HTMLSelectElement>(".review-filter")) {
    sel.addEventListener("change", () => void (sel.dataset["list"] === "reports" ? loadReports() : loadSuggestions()));
}
void loadSuggestions();
void loadReports();
void loadRequests();
