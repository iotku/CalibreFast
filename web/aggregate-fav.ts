/**
 * The ★ favorite buttons (`.agg-fav`, data-kind and data-name) before an
 * entry's name on its page (templates/agg-fav.html, in filtered.html), and
 * the user's favorites on /account (`#account-favs`), each with its own ★.
 * The markup is the same for everyone and starts hidden; it's shown to
 * signed-in users from their favorites (favorites.ts).
 *
 * Taking the star off an author the user follows on Hardcover asks first,
 * with "Also unfollow on Hardcover" ticked as they chose on /account
 * (internal/hardcoversync/follow_push.go); unticked, Hardcover isn't touched.
 *
 * Also /me/favorites' carousels of favorite authors (rendered by the
 * server, filtered.html) and of series (drawn here from their grid entries
 * with bookCard, as a shelf's series are): they drag sideways like
 * Discover's rows, and each one's "Show all" wraps it to show every card
 * (fav-carousel.ts, shared with /authors' carousel). A favorite not in
 * this library is shown there without a link, with a ✕ to take it off.
 */
import { el, errorMessage, icon } from "./dom.js";
import { setupFavRows } from "./fav-carousel.js";
import { freshFavorites, hardcoverUnfollow, isFavorite, keptFavorites, loadFavorites, setFavorite } from "./favorites.js";
import type { AggFavorite, Book } from "./types.js";
import { bookCard, setupCoverStates } from "./utils.js";

const STAR = "M12 3l2.7 5.6 6.1.9-4.4 4.3 1 6.1L12 17l-5.4 2.9 1-6.1-4.4-4.3 6.1-.9z";

/** Section headings on /account, by kind, in this order. */
const KINDS: [kind: string, heading: string, prefix: string][] = [
    ["author", "Authors", "/author/"],
    ["series", "Series", "/series/"],
    ["tag", "Tags", "/tag/"],
    ["publisher", "Publishers", "/publisher/"],
    ["language", "Languages", "/lang/"],
];

function starButton(kind: string, name: string): HTMLButtonElement {
    const btn = el("button", { type: "button", className: "agg-fav" });
    btn.dataset["kind"] = kind;
    btn.dataset["name"] = name;
    btn.setAttribute("aria-label", "Favorite");
    btn.append(icon({ width: 18, height: 18, fill: "none", stroke: "currentColor", "stroke-width": 2, "stroke-linejoin": "round" }, STAR));
    return btn;
}

/** /account's list: favorites by kind, each a link and its ★. */
function paintAccount(list: AggFavorite[]): void {
    const box = document.getElementById("account-favs");
    if (!box) return;
    const groups = KINDS.flatMap(([kind, heading, prefix]) => {
        const mine = list.filter((f) => f.kind === kind);
        if (!mine.length) return [];
        return [
            el("h3", {}, heading),
            el(
                "div",
                { className: "agg-chips" },
                ...mine.map((f) =>
                    el(
                        "span",
                        { className: "agg-chip" },
                        el("a", { href: prefix + encodeURIComponent(f.name) }, f.label || f.name),
                        el("span", { className: "agg-count" }, String(f.count)),
                        starButton(f.kind, f.name),
                    ),
                ),
            ),
        ];
    });
    const empty = box.querySelector<HTMLElement>(".account-favs-empty");
    box.querySelector(".account-favs-list")?.replaceChildren(...groups);
    if (empty) empty.hidden = groups.length > 0;
    // The list is folded under a count (open or closed as the user left it).
    const shown = list.filter((f) => KINDS.some(([kind]) => kind === f.kind)).length;
    const more = box.querySelector<HTMLElement>(".account-favs-more");
    if (more) more.hidden = !shown;
    const count = box.querySelector<HTMLElement>(".account-favs-count");
    if (count) count.textContent = `${shown} favorite${shown === 1 ? "" : "s"}`;
    box.hidden = false;
}

function paint(list: AggFavorite[]): void {
    paintAccount(list);
    for (const btn of document.querySelectorAll<HTMLButtonElement>(".agg-fav")) {
        const on = isFavorite(list, btn.dataset["kind"] ?? "", btn.dataset["name"] ?? "");
        btn.setAttribute("aria-pressed", String(on));
        btn.title = on ? "Favorite (click to remove)" : "Add to favorites";
        btn.hidden = false;
    }
}

const kept = keptFavorites();
if (kept) paint(kept);
void loadFavorites()
    .then((list) => {
        if (list) paint(list);
        else for (const btn of document.querySelectorAll<HTMLElement>(".agg-fav, #account-favs")) btn.hidden = true;
    })
    .catch(() => {
        /* offline: the kept list stands */
    });

/**
 * Asks before taking the star off name, an author followed on Hardcover:
 * null (cancelled), or whether to unfollow them there too.
 */
function confirmUnstar(name: string, ticked: boolean): Promise<{ unfollow: boolean } | null> {
    return new Promise((resolve) => {
        const box = el("input", { type: "checkbox", checked: ticked });
        const title = el("h2", { id: "unstar-title" }, "Remove ", el("b", {}, name), " from your favorites?");
        const label = el("label", { className: "unstar-hardcover" }, box, " Also unfollow on Hardcover");
        const note = el("p", { className: "auth-muted" }, "You follow this author on Hardcover. Untick to keep following them there.");
        const cancel = el("button", { type: "button", className: "btn-action" }, "Cancel");
        const go = el("button", { type: "submit", className: "btn-action btn-action-read" }, "Remove");
        const form = el("form", { method: "dialog" }, title, label, note, el("div", { className: "dialog-actions" }, cancel, go));
        const dialog = el("dialog", { className: "dialog dialog--danger unstar-dialog" }, form);
        dialog.setAttribute("aria-labelledby", "unstar-title");
        let answer: { unfollow: boolean } | null = null;
        cancel.addEventListener("click", () => dialog.close());
        form.addEventListener("submit", () => {
            answer = { unfollow: box.checked };
        });
        dialog.addEventListener("close", () => {
            dialog.remove();
            resolve(answer);
        });
        document.body.append(dialog);
        dialog.showModal();
        go.focus();
    });
}

document.addEventListener("click", async (e) => {
    const btn = (e.target as Element | null)?.closest<HTMLButtonElement>(".agg-fav");
    if (!btn || btn.disabled) return;
    const on = btn.getAttribute("aria-pressed") !== "true";
    const kind = btn.dataset["kind"] ?? "";
    const name = btn.dataset["name"] ?? "";
    let unfollow = false;
    if (!on && kind === "author") {
        // Ask the server, not the kept list: the follow made on starring is
        // sent in the background, after the list was kept.
        btn.disabled = true;
        const list = await freshFavorites().catch(() => keptFavorites() ?? []);
        btn.disabled = false;
        const hc = hardcoverUnfollow();
        const fav = list.find((f) => f.kind === kind && f.name.toLowerCase() === name.toLowerCase());
        // Followed there, or about to be (an unfollow then takes the place of the follow waiting).
        if (hc.can && fav && (fav.hc_followed || hc.followStars)) {
            const answer = await confirmUnstar(fav.label || fav.name, hc.ticked);
            if (!answer) return;
            unfollow = answer.unfollow;
        }
    }
    btn.disabled = true;
    try {
        paint(await setFavorite(kind, name, on, unfollow));
    } catch (err) {
        alert(errorMessage(err));
    } finally {
        btn.disabled = false;
    }
});

/** A series row's entry: a series' grid entry, or one not in this library (aggregate_favorites.go). */
type SeriesRowEntry = Book | { missing_series: string };

/**
 * A favorite series not in this library (an account import brought it):
 * its name on a blank cover, "Not in this library" and a ✕ to take it off.
 * Named by data-kind and data-name, as list-edit.ts arranges it.
 */
function missingSeriesCard(name: string): HTMLElement {
    const remove = el("button", { type: "button", className: "fav-missing-remove", title: "Remove from favorites" }, "×");
    remove.setAttribute("aria-label", `Remove ${name} from your favorites`);
    const cover = el("div", { className: "fav-missing-cover" }, name);
    cover.setAttribute("aria-hidden", "true");
    const card = el(
        "div",
        { className: "book fav-missing fav-missing-series" },
        cover,
        el("span", { className: "fav-agg-name" }, name),
        el("span", { className: "pill" }, "Not in this library"),
        remove,
    );
    card.dataset["kind"] = "series";
    card.dataset["name"] = name;
    return card;
}

// Series rows: their entries as a shelf's series cards, the same as anywhere else.
for (const row of document.querySelectorAll<HTMLElement>(".fav-books-row[data-books]")) {
    let entries: SeriesRowEntry[] = [];
    try {
        entries = JSON.parse(row.dataset["books"] ?? "[]") as SeriesRowEntry[];
    } catch {
        /* nothing to show */
    }
    setupCoverStates(row);
    row.replaceChildren(
        ...entries.map((b) => ("missing_series" in b ? missingSeriesCard(String(b.missing_series)) : bookCard(b, true))),
    );
}

// A favorite not in this library: its ✕ takes it off (DELETE takes values
// not in the library), and its card goes.
document.addEventListener("click", async (e) => {
    const btn = (e.target as Element | null)?.closest<HTMLButtonElement>(".fav-missing-remove");
    const card = btn?.closest<HTMLElement>(".fav-missing");
    if (!btn || !card || btn.disabled) return;
    e.preventDefault();
    btn.disabled = true;
    try {
        paint(await setFavorite(card.dataset["kind"] ?? "", card.dataset["name"] ?? "", false));
        const section = card.closest("section");
        card.remove();
        if (section && !section.querySelector(".fav-agg, .book, .agg-chip")) section.remove();
    } catch (err) {
        alert(errorMessage(err));
        btn.disabled = false;
    }
});
setupFavRows(document.body);
