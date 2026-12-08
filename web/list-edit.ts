/**
 * Edit (the top bar's button) on Favorites, Saved, Finished and the
 * shelves a user can edit: every book's cover, in a grid, to drag into
 * place (reorder.ts, as on the home page). Each move is saved
 * (list_order.go); Done shows the page's own grid in the new order.
 *
 * Configured on #list-edit: data-arrange, where the order is PUT; on a
 * shelf, data-remove, the shelf's API path: each book's (or whole series')
 * the selection bar then has Remove from shelf (shelves.go, shelf_series.go).
 */
import { api, byId, el, errorMessage, icon, lineIcon } from "./dom.js";
import { showEditing } from "./editing-tag.js";
import type { Book } from "./types.js";
import { colorFromBook, coverUrl, seriesLabel } from "./utils.js";
import { makeReorderable, type Reorderable } from "./reorder.js";

const SAVE_DELAY_MS = 400; // moves in a row are one save

const btn = byId("list-edit", HTMLButtonElement);
const books = byId("books");
const url = btn.dataset["arrange"] ?? "";
const removeBase = btn.dataset["remove"] ?? "";
const SERIES_KEY = "series:"; // a whole series' entry (Go: seriesKeyPrefix)
// The grid's own JSON, the whole list at once.
const allUrl = (books.dataset["pageUrl"] ?? "").replace(/&page=\{n\}$/, "") + "&all=1";

let editing: Reorderable | null = null;
let panel: HTMLElement | null = null;
let changed = false;
let pending: string[] | null = null;
let timer: ReturnType<typeof setTimeout> | undefined;
let saving: Promise<void> = Promise.resolve();

function say(text: string, isError = false): void {
    const el = panel?.querySelector<HTMLElement>(".arrange-status");
    if (!el) return;
    el.textContent = text;
    el.classList.toggle("error", isError);
}

function flush(): Promise<void> {
    clearTimeout(timer);
    const order = pending;
    pending = null;
    if (!order) return saving;
    saving = saving.then(() =>
        api("PUT", url, { order }).then(
            () => say(pending ? "" : "Saved."),
            (err: unknown) => say(`Not saved: ${errorMessage(err)}`, true),
        ),
    );
    return saving;
}

function tile(b: Book): HTMLLIElement {
    const title = b.title || "Untitled";
    // A shelf's whole series (shelf_series.go): one entry, moved like a book.
    const series = b.series_card;
    const sub = series ? el("span", { className: "arrange-series" }, seriesLabel(series.count)) : b.authors || "Unknown Author";
    const cover = el("img", { className: "arrange-cover", src: coverUrl(b), alt: "", loading: "lazy", decoding: "async", draggable: false });
    cover.style.background = colorFromBook(b);
    const li = el(
        "li",
        { className: `arrange-item${series ? " is-series" : ""}` },
        el("span", { className: "arrange-art" }, cover),
        el("span", { className: "arrange-text" }, el("span", { className: "arrange-title" }, title), el("span", { className: "arrange-author" }, sub)),
    );
    li.dataset["id"] = b.uuid;
    li.dataset["name"] = title;
    return li;
}

/** Takes an entry off the shelf, and out of the list: whether it went. */
async function remove(li: HTMLElement, quiet = false): Promise<boolean> {
    const id = li.dataset["id"] ?? "";
    const title = li.dataset["name"] ?? "";
    const path = id.startsWith(SERIES_KEY)
        ? `${removeBase}/series/${encodeURIComponent(id.slice(SERIES_KEY.length))}`
        : `${removeBase}/books/${encodeURIComponent(id)}`;
    try {
        await flush(); // an order on its way names this entry: let it land first
        await api("DELETE", path);
        const next = li.nextElementSibling ?? li.previousElementSibling;
        li.remove();
        changed = true;
        if (!quiet) say(`Removed “${title}”.`);
        if (next instanceof HTMLElement) next.focus();
        return true;
    } catch (err) {
        say(`Not removed: ${errorMessage(err)}`, true);
        return false;
    }
}

/** Asks before taking several entries off the shelf at once. */
function confirmRemove(lis: HTMLElement[]): Promise<boolean> {
    return new Promise((resolve) => {
        const n = lis.length;
        const names = lis.map((li) => li.dataset["name"] ?? "");
        const shown = names.slice(0, 5);
        const list = el("ul", { className: "arrange-remove-list" }, ...shown.map((t) => el("li", {}, t)));
        if (names.length > shown.length) list.append(el("li", {}, `and ${names.length - shown.length} more`));
        const title = el("h2", { id: "arrange-remove-title" }, `Remove ${n} from this shelf?`);
        const note = el("p", { className: "auth-muted" }, "They stay in the library; only this shelf loses them.");
        const cancel = el("button", { type: "button", className: "btn-action" }, "Cancel");
        const go = el("button", { type: "submit", className: "btn-action btn-danger" }, `Remove ${n}`);
        const form = el("form", { method: "dialog" }, title, list, note, el("div", { className: "dialog-actions" }, cancel, go));
        const dialog = el("dialog", { className: "dialog dialog--danger" }, form);
        dialog.setAttribute("aria-labelledby", "arrange-remove-title");
        let yes = false;
        cancel.addEventListener("click", () => dialog.close());
        form.addEventListener("submit", () => (yes = true));
        dialog.addEventListener("close", () => {
            dialog.remove();
            resolve(yes);
        });
        document.body.append(dialog);
        dialog.showModal();
        cancel.focus(); // the safe answer is the default one
    });
}

async function removeMany(lis: HTMLElement[]): Promise<void> {
    if (!(await confirmRemove(lis))) return;
    let gone = 0;
    for (const li of lis) if (await remove(li, true)) gone++;
    if (gone === lis.length) say(`Removed ${gone} from the shelf.`);
    else if (gone) say(`Removed ${gone} of ${lis.length}; the rest weren't removed.`, true);
}

function setPressed(on: boolean): void {
    btn.setAttribute("aria-pressed", String(on));
    const label = on ? "Done arranging" : "Arrange books";
    btn.setAttribute("aria-label", label);
    btn.title = label;
    document.body.classList.toggle("list-editing", on);
    showEditing(on);
}

/** How arranging works, behind an ⓘ (the info-tip of help.css). */
function howTo(): HTMLDetailsElement {
    const remove = removeBase ? ", or takes it off the shelf" : "";
    const i = icon(lineIcon(18, 1.8), ["circle", { cx: 12, cy: 12, r: 10 }], "M12 11v6", ["circle", { cx: 12, cy: 7.5, r: 0.6, fill: "currentColor" }]);
    i.classList.add("info-tip-i");
    const summary = el("summary", { className: "info-tip-btn", title: "How arranging works" }, i, el("span", { className: "sr-only" }, "How arranging works"));
    return el(
        "details",
        { className: "info-tip arrange-help" },
        summary,
        el(
            "div",
            { className: "info-tip-body" },
            el("p", {}, "Drag the covers into place. On a touch screen, press and hold a cover a moment first, so a swipe still scrolls."),
            el(
                "p",
                {},
                "To move several at once, tap or click them to select them (Shift + click for a run) and drag any one of them. A cover you drag joins the selection.",
            ),
            el("p", {}, `The bar at the bottom moves the selection to the start or end${remove}, or clears it.`),
            el("p", {}, "From the keyboard: Enter selects a book; Space picks it up, the arrow keys move it, Space puts it down."),
        ),
    );
}
// The ⓘ closes on a click elsewhere, or on Escape (which otherwise ends arranging).
document.addEventListener("click", (e) => {
    const tip = document.querySelector<HTMLDetailsElement>(".arrange-help[open]");
    if (tip && !(e.target instanceof Node && tip.contains(e.target))) tip.open = false;
});

async function start(): Promise<void> {
    btn.disabled = true;
    try {
        const list = await api<Book[]>("GET", allUrl);
        panel = document.createElement("section");
        panel.className = "arrange";
        panel.setAttribute("aria-label", "Arrange books");
        const statusEl = el("p", { className: "arrange-status" });
        statusEl.setAttribute("role", "status");
        panel.append(
            el("div", { className: "arrange-head" }, el("p", { className: "arrange-hint" }, "Changes are saved as you go."), statusEl),
            el("ol", { className: "arrange-list" }, ...list.map(tile)),
        );
        // No cover: the book's colour, as on the grid.
        panel.addEventListener(
            "error",
            (e) => {
                const img = e.target as HTMLElement;
                const blank = document.createElement("span");
                blank.className = img.className;
                blank.style.cssText = img.style.cssText;
                img.replaceWith(blank);
            },
            true,
        );
        books.before(panel);
        const ol = panel.querySelector<HTMLElement>(".arrange-list")!;
        editing = makeReorderable({
            list: ol,
            items: ".arrange-item",
            label: (el) => el.dataset["name"] ?? "",
            slot: (el) => el.querySelector<HTMLElement>(".arrange-art")!,
            grip: false,
            ...(removeBase && {
                actions: (li: HTMLElement) => [
                    {
                        label: "Remove from shelf",
                        danger: true,
                        run: () => void remove(li),
                        runAll: (lis: HTMLElement[]) => void removeMany(lis),
                    },
                ],
            }),
            onChange: (ids) => {
                changed = true;
                pending = ids;
                say("Saving…");
                clearTimeout(timer);
                timer = setTimeout(() => void flush(), SAVE_DELAY_MS);
            },
        });
        btn.before(howTo()); // beside Done, in the heading: there while scrolled
        setPressed(true);
        window.scrollTo(0, 0);
    } catch (err) {
        alert(errorMessage(err));
    } finally {
        btn.disabled = false;
    }
}

async function stop(): Promise<void> {
    btn.disabled = true;
    await flush();
    if (changed) {
        // The grid's pages are in the old order: start it again, at the top.
        const u = new URL(location.href);
        u.searchParams.delete("page");
        u.hash = "";
        history.replaceState(null, "", u);
        location.reload();
        return;
    }
    editing?.stop();
    editing = null;
    panel?.remove();
    panel = null;
    document.querySelector(".arrange-help")?.remove();
    setPressed(false);
    btn.disabled = false;
    window.dispatchEvent(new Event("resize")); // the grid measures itself again
}

btn.addEventListener("click", () => void (editing ? stop() : start()));
document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || !editing || document.querySelector(".modal-overlay.active")) return;
    const tip = document.querySelector<HTMLDetailsElement>(".arrange-help[open]");
    if (tip) tip.open = false;
    else void stop();
});
// Leaving with a save still waiting: send it.
window.addEventListener("pagehide", () => {
    if (pending) void flush();
});
