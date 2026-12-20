/**
 * /account/import (templates/account-import.html): review the reading done
 * on this device while signed out, and add it to the account
 * (guest_import.go; docs/notes/Discover.md section 5b).
 *
 *   1. The guest records (guest-data.ts) go to /api/me/import/preview, which
 *      says per book: new, the same as the account has, a position that
 *      differs from the account's, or no longer in the library.
 *   2. Books the account already has, and books gone from the library, are
 *      cleared from this device at once: there's nothing to decide.
 *   3. The rest are listed, ticked. Where the place differs, both are shown
 *      with the newer chosen; the user can pick the other.
 *   4. "Add to my account" sends the ticked ones; what was added is cleared
 *      from this device. "Discard" clears them without adding.
 *
 * ?book=<uuid>&next=<path>: just that book, on the way back to where the
 * user signed in from (the reader's Sign in, reader-chrome.ts). Added at
 * once when there's nothing to choose; otherwise the choice is asked here.
 * Then on to next.
 */

import { confirmDialog } from "./dialog.js";
import { byId, el } from "./dom.js";
import type { Book } from "./types.js";
import { coverUrl } from "./utils.js";
import { collectGuestData, forgetGuestBooks, type GuestBook } from "./guest-data.js";

interface Position {
    format: string;
    percent: number;
    updated_at: number;
    device?: string;
}

interface Preview {
    uuid: string;
    book?: Book;
    state: "new" | "same" | "conflict" | "missing";
    device?: Position;
    account?: Position;
    new_annotations: number;
    merged_notes: number;
    new_bookmarks: number;
    status: string;
}

const statusEl = byId("import-status");
const listEl = byId("import-list");
const actionsEl = byId("import-actions");
const applyBtn = byId("import-apply", HTMLButtonElement);
const discardBtn = byId("import-discard", HTMLButtonElement);

let guest = new Map<string, GuestBook>();
let previews: Preview[] = [];

const params = new URLSearchParams(location.search);
const onlyBook = params.get("book");
/**
 * Where to go afterwards: back into the reader the user signed in from
 * (guest-sync.ts), on this site, or nowhere. Parsed as a URL and checked by
 * its exact path, so nothing else (another site, "//host", "/\\host") can
 * be reached through it.
 */
const RETURN_PATHS = new Set(["/read", "/read-pdf"]);
const next = ((): string | null => {
    const raw = params.get("next");
    if (!raw) return null;
    let url: URL;
    try {
        url = new URL(raw, location.origin);
    } catch {
        return null;
    }
    if (url.origin !== location.origin || !RETURN_PATHS.has(url.pathname)) return null;
    return `${url.pathname}${url.search}${url.hash}`;
})();

/** On to next (single-book mode), or say so on the page. */
function finish(text: string): void {
    if (next) {
        statusEl.textContent = `${text} Taking you back…`;
        actionsEl.hidden = true;
        location.replace(next);
        return;
    }
    done(text);
}

/** Add these books. What was added is cleared from this device. */
async function add(books: (GuestBook & { use_position: boolean })[]): Promise<{ ok: string[]; failed: number }> {
    const { results } = await post<{ results: { uuid: string; error?: string }[] }>("/api/me/import", { books });
    const ok = results.filter((r) => !r.error).map((r) => r.uuid);
    forgetGuestBooks(ok);
    for (const uuid of ok) listEl.querySelector(`.import-book[data-uuid="${CSS.escape(uuid)}"]`)?.remove();
    previews = previews.filter((p) => !ok.includes(p.uuid));
    return { ok, failed: results.length - ok.length };
}

async function post<T>(url: string, body: unknown): Promise<T> {
    const res = await fetch(url, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
    });
    if (!res.ok) throw new Error(`${res.status}`);
    return (await res.json()) as T;
}

function ago(ms: number): string {
    if (!ms) return "";
    const s = Math.max(0, (Date.now() - ms) / 1000);
    if (s < 90) return "just now";
    if (s < 3600) return `${plural(Math.round(s / 60), "minute", "minutes")} ago`;
    if (s < 86400) return `${plural(Math.round(s / 3600), "hour", "hours")} ago`;
    if (s < 2 * 86400) return "yesterday";
    if (s < 30 * 86400) return `${plural(Math.round(s / 86400), "day", "days")} ago`;
    return new Date(ms).toLocaleDateString();
}

function place(p: Position): string {
    const pct = `${Math.round(p.percent * 100)}%`;
    const where = p.device ? ` on ${p.device}` : "";
    return `${pct}${where}${p.updated_at ? ` · ${ago(p.updated_at)}` : ""}`;
}

function plural(n: number, one: string, many: string): string {
    return `${n} ${n === 1 ? one : many}`;
}

function done(text: string): void {
    statusEl.textContent = text;
    const home = document.createElement("a");
    home.href = "/";
    home.textContent = "Back to the library";
    statusEl.append(" ", home);
    actionsEl.hidden = true;
}

function render(): void {
    listEl.replaceChildren();
    for (const p of previews) {
        const b = p.book!;
        const li = document.createElement("li");
        li.className = "import-book";
        li.dataset["uuid"] = p.uuid;
        const extras: string[] = [];
        if (p.new_annotations) extras.push(plural(p.new_annotations, "highlight", "highlights"));
        if (p.new_bookmarks) extras.push(plural(p.new_bookmarks, "bookmark", "bookmarks"));
        const include = el("input", { type: "checkbox", checked: true });
        include.setAttribute("aria-label", `Add ${b.title}`);
        const cover = el("img", { className: "import-cover", src: coverUrl(b), alt: "", loading: "lazy" });
        const info = el("div", { className: "import-info" }, el("div", { className: "import-title" }, b.title), el("div", { className: "import-author" }, b.authors));
        const line = (text: string) => el("div", { className: "import-line" }, text);
        if (p.state === "conflict" && p.device && p.account) {
            const deviceNewer = p.device.updated_at >= p.account.updated_at;
            const name = `place-${p.uuid}`;
            const radio = (value: string, checked: boolean, text: string) =>
                el("label", {}, el("input", { type: "radio", name, value, checked }), text);
            info.append(
                el(
                    "fieldset",
                    { className: "import-choice" },
                    el("legend", {}, "Your place differs. Keep:"),
                    radio("device", deviceNewer, ` This device: ${place(p.device)}`),
                    radio("account", !deviceNewer, ` Your account: ${place(p.account)}`),
                ),
            );
        } else if (p.device) {
            info.append(line(`Place: ${place(p.device)}${p.device.percent >= 0.97 ? " (finished)" : ""}`));
        }
        if (extras.length) info.append(line(`${extras.join(", ")} to add`));
        if (p.merged_notes) info.append(line(`${plural(p.merged_notes, "note", "notes")} added to highlights you already have`));
        li.append(el("label", { className: "import-include" }, include), cover, info);
        // A cover that isn't there: the box stays, empty.
        li.querySelector("img")?.addEventListener("error", (e) => (e.target as HTMLImageElement).classList.add("missing"));
        listEl.append(li);
    }
}

async function start(): Promise<void> {
    const books = collectGuestData().filter((b) => !onlyBook || b.uuid === onlyBook);
    guest = new Map(books.map((b) => [b.uuid, b]));
    if (!books.length) return finish("There's no reading from this device to add.");
    let all: Preview[];
    try {
        all = (await post<{ books: Preview[] }>("/api/me/import/preview", { books })).books;
    } catch {
        statusEl.textContent = "Couldn't compare with your account. Try again in a moment.";
        return;
    }
    // Nothing to decide: already in the account, or gone from the library.
    forgetGuestBooks(all.filter((p) => p.state === "same" || p.state === "missing").map((p) => p.uuid));
    previews = all.filter((p) => (p.state === "new" || p.state === "conflict") && p.book);
    if (!previews.length) return finish("Your account already has everything read on this device.");

    // Just this book, and nothing to choose: add it and go back.
    if (onlyBook && previews.every((p) => p.state === "new")) {
        statusEl.textContent = "Adding your reading to your account…";
        try {
            const { failed } = await add(previews.map((p) => ({ ...guest.get(p.uuid)!, use_position: true })));
            if (!failed) return finish("Added to your account.");
        } catch {
            /* listed below, to try again */
        }
    }

    const conflicts = previews.filter((p) => p.state === "conflict").length;
    statusEl.textContent =
        `${plural(previews.length, "book", "books")} from this device` +
        (conflicts ? `; for ${plural(conflicts, "book", "books")} your place differs from your account's.` : ".");
    render();
    actionsEl.hidden = false;
}

applyBtn.addEventListener("click", async () => {
    const chosen = [...listEl.querySelectorAll<HTMLElement>(".import-book")].filter(
        (li) => li.querySelector<HTMLInputElement>(".import-include input")?.checked,
    );
    if (!chosen.length) {
        statusEl.textContent = "Tick the books to add.";
        return;
    }
    const books = chosen.map((li) => {
        const uuid = li.dataset["uuid"] ?? "";
        const p = previews.find((x) => x.uuid === uuid);
        const pick = li.querySelector<HTMLInputElement>(".import-choice input:checked")?.value;
        return { ...guest.get(uuid)!, use_position: p?.state === "new" || pick === "device" };
    });
    applyBtn.disabled = discardBtn.disabled = true;
    statusEl.textContent = "Adding…";
    try {
        const { ok, failed } = await add(books);
        if (failed) {
            statusEl.textContent = `Added ${plural(ok.length, "book", "books")}; ${plural(failed, "book", "books")} couldn't be added. Try again.`;
        } else if (previews.length) {
            statusEl.textContent = `Added ${plural(ok.length, "book", "books")}. The unticked ones are still on this device.`;
        } else {
            finish(`Added ${plural(ok.length, "book", "books")} to your account.`);
        }
    } catch {
        statusEl.textContent = "Couldn't add them. Nothing was lost; try again in a moment.";
    } finally {
        applyBtn.disabled = discardBtn.disabled = false;
    }
});

discardBtn.addEventListener("click", async () => {
    const n = previews.length;
    const ok = await confirmDialog({
        title: "Discard this device's reading?",
        body: `Remove this device's reading for ${plural(n, "book", "books")}? Your account isn't changed, and this can't be undone.`,
        confirmLabel: "Discard",
        danger: true,
    });
    if (!ok) return;
    forgetGuestBooks(previews.map((p) => p.uuid));
    previews = [];
    listEl.replaceChildren();
    finish("This device's reading was removed.");
});

void start();
