/**
 * The sort select above a book grid (templates/grid-sort.html, Go:
 * catalog_sort.go). Choosing an order reloads the page with ?sort= (from the
 * first page), and remembers it in this browser for pages of the same kind
 * (All books, an author, a tag, search, …). A page opened without ?sort= takes
 * the remembered order: sortRedirecting is then true, and the grid doesn't
 * start, since the page is about to be replaced.
 *
 * All books' heading arrow and list heads also sort the other way
 * (reverseSort: ?rev=1), for that page and link only: choosing an order
 * starts it the usual way.
 */

const box = document.querySelector<HTMLElement>(".grid-sort");
const select = box?.querySelector<HTMLSelectElement>("select.grid-sort-select") ?? null;
const kind = box?.dataset["sortKind"] ?? "";
const fallback = box?.dataset["sortDefault"] ?? "";
const storageKey = `cf-sort-${kind}`;

function remembered(): string | null {
    try {
        return localStorage.getItem(storageKey);
    } catch {
        return null; // storage blocked
    }
}

function remember(key: string): void {
    try {
        if (key === fallback) localStorage.removeItem(storageKey);
        else localStorage.setItem(storageKey, key);
    } catch {
        /* storage blocked: the URL still has it */
    }
}

/** This page's URL in order key, from the first page. */
function urlFor(key: string): string {
    const params = new URLSearchParams(window.location.search);
    if (key === fallback) params.delete("sort");
    else params.set("sort", key);
    params.delete("rev");
    params.delete("page");
    const q = params.toString();
    return window.location.pathname + (q ? `?${q}` : "");
}

function offered(key: string): boolean {
    return !!select && Array.from(select.options).some((o) => o.value === key);
}

function applyRemembered(): boolean {
    if (!select || !kind) return false;
    const params = new URLSearchParams(window.location.search);
    if (params.has("sort") || params.has("rev") || params.has("page")) return false; // the link says how
    const want = remembered();
    if (!want || want === fallback || want === select.value || !offered(want)) return false;
    window.location.replace(urlFor(want));
    return true;
}

export const sortRedirecting = applyRemembered();

/** Go to this page in order key (one the select offers), and remember it. */
export function sortBy(key: string): void {
    if (!offered(key)) return;
    remember(key);
    window.location.assign(urlFor(key));
}

select?.addEventListener("change", () => sortBy(select.value));

/** This page's order the other way round (or back), from the first page. */
export function reverseSort(): void {
    const params = new URLSearchParams(window.location.search);
    if (params.get("rev") === "1") params.delete("rev");
    else params.set("rev", "1");
    params.delete("page");
    const q = params.toString();
    window.location.assign(window.location.pathname + (q ? `?${q}` : ""));
}

box?.querySelector(".sort-dir")?.addEventListener("click", reverseSort);

/**
 * Sync the sort control when a filter search query is added or removed on
 * /books (which adds/removes "Best match" as the default sort), and return
 * the active sort key and reverse flag for /api/browse requests.
 */
export function syncSearchSort(hasQuery: boolean): { sort: string; rev: boolean } {
    const params = new URLSearchParams(window.location.search);
    const rev = params.get("rev") === "1";
    if (select && box?.classList.contains("grid-sort--browse")) {
        const headingName = box.querySelector<HTMLElement>(".sort-heading-name");
        const dirBtn = box.querySelector<HTMLButtonElement>(".sort-dir");
        let bestOpt = select.querySelector<HTMLOptionElement>('option[value="best"]');
        if (hasQuery) {
            if (!bestOpt) {
                bestOpt = document.createElement("option");
                bestOpt.value = "best";
                bestOpt.textContent = "Best match";
                select.prepend(bestOpt);
            }
            if (!params.get("sort")) {
                select.value = "best";
            }
        } else {
            const wasBest = select.value === "best";
            bestOpt?.remove();
            if (wasBest || !offered(select.value)) {
                select.value = fallback || "added";
            }
        }
        const selectedOpt = select.selectedOptions[0];
        if (headingName && selectedOpt) headingName.textContent = selectedOpt.textContent;
        if (dirBtn) dirBtn.hidden = select.value === "best";
    }
    const sort = select?.value || box?.dataset["sortCurrent"] || params.get("sort") || fallback || "";
    return { sort, rev: rev && sort !== "best" };
}
