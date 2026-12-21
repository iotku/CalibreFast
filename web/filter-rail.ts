/**
 * The filter rail beside All books' grid (templates/filter-rail.html; the
 * server's side is browse.go). Its state is the page's URL: choosing a value
 * goes to the same page with the new query, whose grid the server narrows,
 * so a filtered view is a link like any other and back/forward step through
 * the choices. The rail's own scroll position and the sections the user
 * folded are kept, so the new page looks like the same rail.
 *
 * Wide screens (1200px and up) have it docked at the left, open until the
 * user folds it (a cookie, so the server draws the page that way: no jump).
 * Narrower ones have it as a drawer over the page, opened by Filters. There
 * a choice waits (`pending`) while the drawer stays open: its counts and
 * chips follow at once (/api/browse/facets), values no book has any more
 * drop out, and the place in the list is kept. Closing the drawer (✕, Esc,
 * a tap beside it, Filters, or Show N books) goes to the page with them.
 *
 * A category page (/lang/English, /author/…) has the rail too, limited to
 * its value (data-scope, data-scope-value: browse.go's scope), which every
 * request for counts carries; that facet goes first, listing a group's
 * members (English: eng, en, en-US) to narrow the page to one.
 *
 * Facet names are book metadata, so attacker-controlled: every value is put
 * in the page as text (el, textContent) and in URLs with URLSearchParams.
 */

import { el, maybeId, modalOpen } from "./dom.js";
import { fold } from "./fuzzy.js";
import { cachedMarks } from "./reading.js";
import { saveAsShelf } from "./save-shelf.js";

export interface FilterApply {
    /** Active filter params (without sort, rev, page, view). */
    params: URLSearchParams;
    /** Scoped category facet & value, or "" on /books. */
    scope: string;
    scopeValue: string;
    /** Total matching books reported by /api/browse/facets. */
    total: number;
    /** True when triggered by browser Back/Forward (popstate). */
    fromHistory: boolean;
}

export interface FilterHooks {
    /** Called before history.pushState on a filter change. */
    beforePush?: () => void;
    /** Called as soon as a grid-reloading filter refresh begins (before facets return). */
    onStart?: () => void;
    /** Called if a grid-reloading filter refresh ends without calling apply. */
    onCancel?: () => void;
}

let applyHandler: ((u: FilterApply) => void) | null = null;
let filterHooks: FilterHooks = {};
let gridPending = false;

/** Register the grid's in-place reload handler (app-htmx.ts). */
export function onFilterApply(fn: (u: FilterApply) => void, hooks?: FilterHooks): void {
    applyHandler = fn;
    filterHooks = hooks ?? {};
}

const LOADING_DELAY_MS = 100; // DESIGN.md: no busy cue before 100 ms

interface FacetValue {
    value: string;
    name: string;
    count: number;
    selected?: boolean;
}

interface FacetList {
    values: FacetValue[];
    more?: number;
}

interface FacetsResponse {
    total: number;
    facets: Record<string, FacetList>;
}

/** The library's custom columns the rail filters by ("#genre"; Go: customFacetsOf), after the others. */
const CUSTOM_FACETS: { key: string; title: string }[] = (() => {
    try {
        const v = JSON.parse(document.getElementById("filter-rail")?.dataset["customFacets"] || "[]") as unknown;
        return Array.isArray(v) ? (v as { key: string; title: string }[]).filter((f) => typeof f.key === "string" && f.key.startsWith("#")) : [];
    } catch {
        return [];
    }
})();

/** The facets, in the rail's order (browse.go browseFacets, then the custom columns'). */
const FACETS: readonly string[] = ["status", "shelf", "author", "series", "tag", "publisher", "lang", "format", "rating", "added", ...CUSTOM_FACETS.map((f) => f.key)];
type Facet = string;

const TITLES: Record<Facet, string> = {
    status: "Reading status",
    shelf: "My shelves",
    author: "Authors",
    series: "Series",
    tag: "Tags",
    publisher: "Publishers",
    lang: "Languages",
    format: "Formats",
    rating: "Rating",
    added: "Added",
    ...Object.fromEntries(CUSTOM_FACETS.map((f) => [f.key, f.title])),
};

/** One value at a time: a choice replaces the last. */
const SINGLE = new Set<Facet>(["rating", "added"]);

/** Shown before "Show more"; past it, a box to find a value. */
const SHOWN = 8;

/** Virtual windowing for expanded facet lists (like app-htmx.ts's grid). */
const VIRTUAL_MIN = 40; // below this, render all visible rows directly
const OVERSCAN = 10; // extra rows above and below the scroll viewport
const DEFAULT_ROW_HEIGHT = 28; // fallback px before the first row is measured
const FALLBACK_VIEW_HEIGHT = 352; // 22rem at 16px, used before layout

const NON_ASCII = /[^\x00-\x7f]/;
const fastFold = (s: string): string => (NON_ASCII.test(s) ? fold(s) : s.toLowerCase());

interface FacetItem {
    value: string;
    name: string;
    count: number;
    selected: boolean;
    /** Lazily folded label for Find filtering. */
    search?: string;
}

interface FacetState {
    facet: Facet;
    box: HTMLDetailsElement;
    rowsEl: HTMLElement;
    findInput: HTMLInputElement | null;
    moreBtn: HTMLButtonElement | null;
    chosenEl: HTMLElement;
    track: HTMLElement;
    items: FacetItem[];
    visible: FacetItem[];
    rendered: Map<string, HTMLElement>;
    more: number;
    expanded: boolean;
    virtual: boolean;
    loadedAll: boolean;
    loadingAll: boolean;
    loadedOtherKey: string;
    allCtrl: AbortController | null;
    rowHeight: number;
    drawnFrom: number;
    drawnTo: number;
    lastQuery: string;
    showAll: () => Promise<void>;
}

const facetStates = new Map<Facet, FacetState>();

const LABELS: Partial<Record<Facet, Record<string, string>>> = {
    status: { reading: "Reading", wanted: "Saved", paused: "Paused", finished: "Finished", dropped: "Dropped", none: "No status" },
    added: { "7d": "Last 7 days", "30d": "Last 30 days", "1y": "Last year" },
    rating: { "5": "★★★★★", "4": "★★★★ & up", "3": "★★★ & up", "2": "★★ & up", "1": "★ & up" },
};

const WIDE = window.matchMedia("(min-width: 1200px)");
const FOLDED_COOKIE = "cf-rail-closed"; // main.go railClosedCookie
const SECTIONS_KEY = "cf-filter-sections"; // the sections the user folded
const SCROLL_KEY = "cf-filter-scroll"; // the rail's scroll, across the page change

const rail = maybeId("filter-rail");
const toggle = maybeId("filter-rail-toggle", HTMLButtonElement);
const chipsEl = document.querySelector<HTMLElement>(".filter-chips");
const countEl = toggle?.querySelector<HTMLElement>(".filter-rail-count") ?? null;

/** A category page's own facet and value (browse.go: scopeParam), or none. */
const scope = rail?.dataset["scope"] ?? "";
const initialScopeValue = rail?.dataset["scopeValue"] ?? "";
/** Toggle chips above the grid, each nav for one facet (data-facet): a group's
 *  members (the scope's facet), a series' authors (filtered.html). */
const memberNavs = scope
    ? [...document.querySelectorAll<HTMLElement>(".rail-members[data-facet]")].filter((n) => FACETS.includes(n.dataset["facet"] ?? ""))
    : [];
/** Non-primary group member currently ordered first (e.g. /publisher/Springer%20Nature for group "Springer"). */
const focusNav = memberNavs.find((n) => n.dataset["facet"] === scope && n.dataset["focus"]);
const focusMember = focusNav?.dataset["focus"] ?? "";
const groupName = focusNav?.dataset["groupName"] ?? "";
const rawGroupHref = focusNav?.dataset["groupHref"] ?? "";
const groupHref = rawGroupHref.startsWith("/") && !rawGroupHref.startsWith("//") ? rawGroupHref : "";

const onFocusPath = (): boolean => !!focusMember && !!groupHref && window.location.pathname !== groupHref;
const currentScopeValue = (): string => (onFocusPath() ? initialScopeValue : groupName || initialScopeValue);
const isFocusActive = (p: URLSearchParams = filterParams()): boolean => onFocusPath() && p.getAll(scope).length === 0;

/** The rail's order: a category page's own facet first. */
const ORDER: readonly Facet[] = [...FACETS].sort((a, b) => Number(b === scope) - Number(a === scope));

/** The drawer's choices not yet applied to the page (null: none). */
let pending: URLSearchParams | null = null;
let refreshCtrl: AbortController | null = null;
let loadingTimer: ReturnType<typeof setTimeout> | undefined;

const normParams = (q: URLSearchParams): string =>
    [...q]
        .map(([k, v]) => `${k}=${v}`)
        .sort()
        .join("&");

/** Filter params excluding one facet: tells whether other facets changed. */
const otherParamsKey = (q: URLSearchParams, exclude: Facet): string =>
    [...q]
        .filter(([k]) => k !== exclude)
        .map(([k, v]) => `${k}=${v}`)
        .sort()
        .join("&");

/** The filter params, the drawer's pending ones first, without the grid's (sort, rev, page, view). */
function filterParams(): URLSearchParams {
    if (pending) return new URLSearchParams(pending);
    return pageFilterParams();
}

/** The page's own filter params (its URL). */
function pageFilterParams(): URLSearchParams {
    const p = new URLSearchParams(window.location.search);
    for (const k of ["sort", "rev", "page", "view"]) p.delete(k);
    return p;
}

const pageStateKey = (): string => `${window.location.pathname}\x1f${normParams(pageFilterParams())}`;
let lastFilterKey = pageStateKey();

function activeCount(): number {
    const p = filterParams();
    let n = p.get("q") ? 1 : 0;
    for (const f of FACETS) n += p.getAll(f).length;
    return n;
}

/** Build this page's URL for filter params, keeping sort/rev/view and dropping page. */
function buildPageUrl(params: URLSearchParams, pathname: string = window.location.pathname): string {
    const next = new URLSearchParams(params);
    const keep = new URLSearchParams(window.location.search);
    for (const k of ["sort", "rev", "view"]) {
        const v = keep.get(k);
        if (v) next.set(k, v);
    }
    if (!next.get("q") && next.get("sort") === "best") next.delete("sort");
    next.delete("page");
    const q = next.toString();
    return pathname + (q ? `?${q}` : "");
}

/** Apply params in place: push history, refresh the rail without blanking, and reload the grid. */
function apply(params: URLSearchParams, anchor: Element | null = null, pathname: string = window.location.pathname): void {
    const nextUrl = buildPageUrl(params, pathname);
    if (!applyHandler) {
        if (rail) sessionStorage.setItem(SCROLL_KEY, String(rail.querySelector(".filter-rail-body")?.scrollTop ?? 0));
        window.location.assign(nextUrl);
        return;
    }
    const curUrl = window.location.pathname + window.location.search;
    if (nextUrl !== curUrl) {
        filterHooks.beforePush?.();
        history.pushState({ filter: true }, "", nextUrl);
    }
    lastFilterKey = pageStateKey();
    syncSearchInput();
    optimisticUpdate(params);
    void refresh(anchor, { applyGrid: true, fromHistory: false, fallbackUrl: nextUrl });
}

/** The drawer is open over the page (under 1200px). */
const drawerOpen = (): boolean => !!rail && !WIDE.matches && rail.classList.contains("is-open");

/**
 * Narrow the page to params: at once in place, or in the open drawer, once it closes.
 * `anchor` is the row chosen, kept where it is on screen as the list changes.
 */
function change(params: URLSearchParams, anchor: Element | null = null): void {
    if (!drawerOpen()) return apply(params, anchor);
    pending = params;
    optimisticUpdate(params);
    void refresh(anchor, { applyGrid: false, fromHistory: false });
}

/** The drawer closed: apply its choices in place, if they changed anything. */
function applyPending(): void {
    if (!pending) return;
    const p = pending;
    pending = null;
    if (normParams(p) !== normParams(pageFilterParams())) apply(p, null);
}

function setValue(facet: Facet, value: string, on: boolean, anchor: Element | null = null): void {
    const p = filterParams();
    const vals = p.getAll(facet).filter((v) => v !== value);
    p.delete(facet);
    if (on) {
        if (SINGLE.has(facet)) vals.length = 0;
        vals.push(value);
    }
    for (const v of vals) p.append(facet, v);
    change(p, anchor);
}

function clearAll(): void {
    change(new URLSearchParams());
}

/* ------------------------------------------------------------------ */
/* Open, folded, drawer                                                */
/* ------------------------------------------------------------------ */

function isOpen(): boolean {
    if (!rail) return false;
    return WIDE.matches ? !rail.classList.contains("is-folded") : rail.classList.contains("is-open");
}

function setOpen(open: boolean): void {
    if (!rail) return;
    if (WIDE.matches) {
        rail.classList.toggle("is-folded", !open);
        // A year; the server draws the page folded from the start.
        document.cookie = open
            ? `${FOLDED_COOKIE}=; Path=/; Max-Age=0; SameSite=Lax`
            : `${FOLDED_COOKIE}=1; Path=/; Max-Age=31536000; SameSite=Lax`;
    } else {
        rail.classList.toggle("is-open", open);
        if (open) rail.querySelector<HTMLElement>("input, button:not([hidden])")?.focus();
        else if (rail.contains(document.activeElement)) toggle?.focus();
    }
    toggle?.setAttribute("aria-expanded", String(open));
    if (!open) applyPending();
}

function setupOpening(): void {
    if (!rail) return;
    toggle?.addEventListener("click", () => setOpen(!isOpen()));
    rail.querySelector(".filter-rail-close")?.addEventListener("click", () => setOpen(false));
    rail.querySelector(".filter-rail-clear")?.addEventListener("click", clearAll);
    rail.querySelector(".filter-rail-apply")?.addEventListener("click", () => setOpen(false));
    WIDE.addEventListener("change", () => {
        rail.classList.remove("is-open"); // a drawer left open doesn't become docked-open
        toggle?.setAttribute("aria-expanded", String(isOpen()));
        applyPending();
    });
    toggle?.setAttribute("aria-expanded", String(isOpen()));
    // Esc closes the drawer (not a docked rail): not while a popup has it.
    document.addEventListener("keydown", (e) => {
        if (e.key !== "Escape" || WIDE.matches || !rail.classList.contains("is-open") || modalOpen()) return;
        setOpen(false);
    });
    // A click on the page beside the drawer closes it.
    document.addEventListener("pointerdown", (e) => {
        if (WIDE.matches || !rail.classList.contains("is-open")) return;
        const t = e.target as Node;
        if (!rail.contains(t) && !toggle?.contains(t)) setOpen(false);
    });
}

/* ------------------------------------------------------------------ */
/* The facets                                                         */
/* ------------------------------------------------------------------ */

function foldedSections(): Set<string> {
    try {
        return new Set(JSON.parse(localStorage.getItem(SECTIONS_KEY) ?? "[]") as string[]);
    } catch {
        return new Set();
    }
}

function rememberFolded(facet: Facet, folded: boolean): void {
    const s = foldedSections();
    if (folded) s.add(facet);
    else s.delete(facet);
    try {
        localStorage.setItem(SECTIONS_KEY, JSON.stringify([...s]));
    } catch {
        /* storage blocked: folds for this page only */
    }
}

const labelOf = (facet: Facet, v: { value: string; name: string }): string =>
    LABELS[facet]?.[v.value] ?? (facet === "format" ? v.name.toUpperCase() : v.name);

function searchKey(facet: Facet, item: FacetItem): string {
    return (item.search ??= fastFold(labelOf(facet, item)));
}

function toItem(v: FacetValue): FacetItem {
    return { value: v.value, name: v.name, count: v.count, selected: !!v.selected };
}

/** A value's row as it stands: chosen or not, its count, gone when no book has it. */
function setRow(row: HTMLElement, count: number, selected: boolean): void {
    const input = row.querySelector("input");
    if (input) {
        input.checked = selected;
        input.dataset["on"] = selected ? "1" : "";
    }
    const n = row.querySelector(".facet-count");
    if (n) n.textContent = count.toLocaleString();
    row.classList.toggle("is-empty", count === 0 && !selected);
}

function valueRow(facet: Facet, v: FacetItem): HTMLElement {
    const input = el("input", { type: SINGLE.has(facet) ? "radio" : "checkbox" });
    if (SINGLE.has(facet)) input.name = `facet-${facet}`;
    const label = labelOf(facet, v);
    const row = el(
        "label",
        { className: "facet-row" },
        input,
        el("span", { className: "facet-name", textContent: label, title: label }),
        el("span", { className: "facet-count" }),
    );
    // A radio can't be unchecked by clicking it: the same click again clears it.
    input.addEventListener("click", (e) => {
        if (SINGLE.has(facet) && input.dataset["on"]) {
            e.preventDefault();
            setValue(facet, v.value, false, row);
        }
    });
    input.addEventListener("change", () => setValue(facet, v.value, input.checked, row));
    row.dataset["value"] = v.value;
    setRow(row, v.count, v.selected);
    return row;
}

/**
 * Build the list of rows that should appear in a facet: the first SHOWN
 * non-empty values when clipped, or all matching non-empty values when
 * expanded or filtered by its Find box.
 */
function recomputeVisible(state: FacetState): void {
    const q = fastFold(state.findInput?.value.trim() ?? "");
    const finding = q !== "";
    if (q !== state.lastQuery) {
        state.lastQuery = q;
        state.rowsEl.scrollTop = 0;
    }
    state.rowsEl.classList.toggle("is-finding", finding);
    state.rowsEl.classList.toggle("is-expanded", state.expanded);

    const visible: FacetItem[] = [];
    if (!state.expanded && !finding) {
        let listed = 0;
        for (const item of state.items) {
            if (item.count === 0 && !item.selected) continue;
            listed++;
            if (visible.length < SHOWN) visible.push(item);
        }
        const hidden = Math.max(0, listed - SHOWN) + state.more;
        state.rowsEl.classList.toggle("is-clipped", hidden > 0);
        if (state.moreBtn) {
            state.moreBtn.hidden = hidden === 0;
            state.moreBtn.textContent = `Show ${hidden.toLocaleString()} more`;
        }
    } else {
        for (const item of state.items) {
            if (item.count === 0 && !item.selected) continue;
            if (finding && !searchKey(state.facet, item).includes(q)) continue;
            visible.push(item);
        }
        state.rowsEl.classList.remove("is-clipped");
        if (state.moreBtn) state.moreBtn.hidden = true;
    }
    state.visible = visible;
}

/**
 * Render only the rows around the scroll viewport inside a fixed-height
 * .facet-track, adding/removing only rows at the edges so visible rows under
 * the pointer are never detached mid-scroll and scrollHeight never shifts.
 */
function renderWindow(state: FacetState, force: boolean): void {
    const { visible, rowsEl, track } = state;
    const total = visible.length;
    const useVirtual = total > VIRTUAL_MIN;

    if (total === 0) {
        if (state.rendered.size > 0 || state.virtual || force) {
            state.rendered.clear();
            state.virtual = false;
            state.drawnFrom = 0;
            state.drawnTo = 0;
            track.replaceChildren();
            rowsEl.replaceChildren();
        }
        return;
    }

    if (!useVirtual) {
        if (state.virtual) {
            state.virtual = false;
            state.rendered.clear();
            track.replaceChildren();
        }
        // Fast path: exact same ordered keys remain rendered -> update in place.
        if (total === state.rendered.size) {
            let same = true;
            let idx = 0;
            for (const key of state.rendered.keys()) {
                if (visible[idx++]?.value !== key) {
                    same = false;
                    break;
                }
            }
            if (same) {
                for (let i = 0; i < total; i++) {
                    const item = visible[i]!;
                    setRow(state.rendered.get(item.value)!, item.count, item.selected);
                }
                state.drawnFrom = 0;
                state.drawnTo = total;
                return;
            }
        }
        const activeEl = document.activeElement;
        const focusedValue =
            activeEl instanceof Element && rowsEl.contains(activeEl) ? (activeEl.closest<HTMLElement>(".facet-row")?.dataset["value"] ?? null) : null;
        const nextRendered = new Map<string, HTMLElement>();
        const nodes: HTMLElement[] = [];
        for (let i = 0; i < total; i++) {
            const item = visible[i]!;
            let row = state.rendered.get(item.value);
            if (row) {
                setRow(row, item.count, item.selected);
            } else {
                row = valueRow(state.facet, item);
            }
            nextRendered.set(item.value, row);
            nodes.push(row);
        }
        state.rendered = nextRendered;
        state.drawnFrom = 0;
        state.drawnTo = total;
        rowsEl.replaceChildren(...nodes);
        if (state.rowHeight === 0 && nodes.length > 0) {
            const h = Math.round(nodes[0]!.getBoundingClientRect().height);
            if (h > 0) state.rowHeight = h;
        }
        if (focusedValue !== null) {
            const keep = state.rendered.get(focusedValue)?.querySelector<HTMLInputElement>("input");
            if (keep && document.activeElement !== keep) keep.focus({ preventScroll: true });
        }
        return;
    }

    // Virtualized mode: fixed-height track with absolutely positioned rows.
    const rowH = state.rowHeight || DEFAULT_ROW_HEIGHT;
    const viewH = rowsEl.clientHeight || FALLBACK_VIEW_HEIGHT;
    const scrollTop = rowsEl.scrollTop;
    const from = Math.max(0, Math.floor(scrollTop / rowH) - OVERSCAN);
    const to = Math.min(total, Math.ceil((scrollTop + viewH) / rowH) + OVERSCAN);

    if (!force && state.virtual && from === state.drawnFrom && to === state.drawnTo) return;

    if (!state.virtual) {
        state.virtual = true;
        state.rendered.clear();
        state.drawnFrom = -1;
        state.drawnTo = -1;
        track.replaceChildren();
        rowsEl.replaceChildren(track);
    }

    const trackHeight = `${total * rowH}px`;
    if (track.style.height !== trackHeight) track.style.height = trackHeight;

    // Remove only rows that left the [from, to) window.
    const keep = new Set<string>();
    for (let i = from; i < to; i++) keep.add(visible[i]!.value);
    for (const [key, row] of state.rendered) {
        if (!keep.has(key)) {
            row.remove();
            state.rendered.delete(key);
        }
    }

    // Add only newly entered rows at the top/bottom edges; existing rows stay
    // untouched in the DOM so wheel scrolling and focus are never interrupted.
    const prependNodes: HTMLElement[] = [];
    const appendNodes: HTMLElement[] = [];
    let seenExisting = false;
    for (let i = from; i < to; i++) {
        const item = visible[i]!;
        const topPx = `${i * rowH}px`;
        const heightPx = `${rowH}px`;
        let row = state.rendered.get(item.value);
        if (row) {
            seenExisting = true;
            if (row.style.top !== topPx) row.style.top = topPx;
            if (row.style.height !== heightPx) row.style.height = heightPx;
            if (force) setRow(row, item.count, item.selected);
        } else {
            row = valueRow(state.facet, item);
            row.style.top = topPx;
            row.style.height = heightPx;
            state.rendered.set(item.value, row);
            if (!seenExisting && state.drawnFrom >= 0 && i < state.drawnFrom) {
                prependNodes.push(row);
            } else {
                appendNodes.push(row);
            }
        }
    }
    if (prependNodes.length > 0) track.prepend(...prependNodes);
    if (appendNodes.length > 0) track.append(...appendNodes);

    state.drawnFrom = from;
    state.drawnTo = to;

    // Measure actual row height once visible in layout if we hadn't measured it yet.
    if (state.rowHeight === 0) {
        const sample = state.rendered.values().next().value;
        if (sample) {
            sample.style.height = "";
            const measured = Math.round(sample.getBoundingClientRect().height);
            sample.style.height = `${measured || rowH}px`;
            if (measured > 0) {
                state.rowHeight = measured;
                if (measured !== rowH) {
                    track.style.height = `${total * measured}px`;
                    for (let i = from; i < to; i++) {
                        const row = state.rendered.get(visible[i]!.value);
                        if (row) {
                            row.style.top = `${i * measured}px`;
                            row.style.height = `${measured}px`;
                        }
                    }
                }
            }
        }
    }
}

async function fetchFacets(all?: Facet, signal?: AbortSignal): Promise<FacetsResponse | null> {
    const p = scopedParams(filterParams());
    if (all) p.set("all", all);
    try {
        const res = await fetch(`/api/browse/facets?${p}`, signal ? { signal } : undefined);
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        return (await res.json()) as FacetsResponse;
    } catch (err) {
        if (!(err instanceof DOMException && err.name === "AbortError")) {
            console.error("filter rail:", err);
        }
        return null;
    }
}

function section(facet: Facet, list: FacetList, folded: Set<string>, total: number): HTMLDetailsElement | null {
    if (!list.values?.length) return null;
    // One value every book has (one language, one format): nothing to choose.
    const only = list.values.length === 1 && !list.more ? list.values[0] : undefined;
    if (only && !only.selected && only.count === total && facet !== "status" && facet !== "shelf") return null;

    const rowsEl = el("div", { className: "facet-values" });
    const track = el("div", { className: "facet-track" });
    const items = list.values.map(toItem);
    const chosen = items.filter((v) => v.selected).length;
    const chosenEl = el("span", { className: "facet-chosen", textContent: String(chosen), hidden: !chosen });
    const summary = el("summary", {}, el("span", { textContent: TITLES[facet] }), chosenEl);
    const box = el("details", { className: "facet", open: !folded.has(facet) || chosen > 0 }, summary);
    box.dataset["facet"] = facet;

    const hasMore = items.length > SHOWN || !!list.more;
    const state: FacetState = {
        facet,
        box,
        rowsEl,
        findInput: null,
        moreBtn: null,
        chosenEl,
        track,
        items,
        visible: [],
        rendered: new Map(),
        more: list.more ?? 0,
        expanded: false,
        virtual: false,
        loadedAll: !list.more,
        loadingAll: false,
        loadedOtherKey: otherParamsKey(filterParams(), facet),
        allCtrl: null,
        rowHeight: 0,
        drawnFrom: -1,
        drawnTo: -1,
        lastQuery: "",
        showAll: async () => {},
    };

    const showAll = async (): Promise<void> => {
        state.expanded = true;
        recomputeVisible(state);
        renderWindow(state, true);
        if (state.loadedAll || state.loadingAll) return;
        state.loadingAll = true;
        state.allCtrl?.abort();
        const ctrl = new AbortController();
        state.allCtrl = ctrl;
        const sent = filterParams().toString();
        const sentOther = otherParamsKey(filterParams(), facet);
        const timer = setTimeout(() => {
            if (state.allCtrl === ctrl) box.classList.add("is-loading");
        }, LOADING_DELAY_MS);
        const res = await fetchFacets(facet, ctrl.signal);
        clearTimeout(timer);
        if (state.allCtrl !== ctrl) return;
        state.allCtrl = null;
        state.loadingAll = false;
        box.classList.remove("is-loading");
        if (!res || filterParams().toString() !== sent) return;
        const full = res.facets[facet];
        if (full) {
            state.items = full.values.map(toItem);
            state.more = full.more ?? 0;
            state.loadedAll = !state.more;
            state.loadedOtherKey = sentOther;
            recomputeVisible(state);
            renderWindow(state, true);
        }
    };
    state.showAll = showAll;

    box.addEventListener("toggle", () => {
        rememberFolded(facet, !box.open);
        if (box.open && state.rowHeight === 0 && state.visible.length > 0) {
            renderWindow(state, true);
        }
    });

    rowsEl.addEventListener(
        "scroll",
        () => {
            if (state.visible.length > VIRTUAL_MIN) renderWindow(state, false);
        },
        { passive: true },
    );

    box.append(rowsEl);
    if (hasMore) ensureExpandControls(state);

    facetStates.set(facet, state);
    recomputeVisible(state);
    renderWindow(state, true);
    return box;
}

/** Attach the Find box and Show more button once a facet has more than SHOWN values. */
function ensureExpandControls(state: FacetState): void {
    if (state.findInput && state.moreBtn) return;
    const findInput = el("input", {
        type: "search",
        className: "facet-find",
        placeholder: `Find ${TITLES[state.facet].toLowerCase()}…`,
    });
    findInput.setAttribute("aria-label", `Find ${TITLES[state.facet].toLowerCase()}`);
    const moreBtn = el("button", { type: "button", className: "btn-link facet-more" });
    findInput.addEventListener("input", () => {
        if (findInput.value.trim() && !state.loadedAll) void state.showAll();
        recomputeVisible(state);
        renderWindow(state, true);
    });
    moreBtn.addEventListener("click", () => void state.showAll());
    state.findInput = findInput;
    state.moreBtn = moreBtn;
    state.box.insertBefore(findInput, state.rowsEl);
    state.box.append(moreBtn);
}

/** The chosen filters as chips above the grid, each with its ×. */
function renderChips(res: FacetsResponse): void {
    if (!chipsEl) return;
    const chips: HTMLElement[] = [];
    const p = filterParams();
    const q = p.get("q");
    if (q) {
        chips.push(chip(`“${q}”`, "Search", () => {
            const n = filterParams();
            n.delete("q");
            change(n);
        }));
    }
    for (const f of FACETS) {
        for (const value of p.getAll(f)) {
            const v = res.facets[f]?.values.find((x) => x.value === value) ?? { value, name: value, count: 0 };
            chips.push(chip(labelOf(f, v), TITLES[f], () => setValue(f, value, false)));
        }
    }
    const chosen = chips.length;
    // Keeping them as a shelf: a category page is worth it as it is, All
    // books once narrowed. Signed in only: a shelf is someone's.
    if (cachedMarks().signedIn && (chosen > 0 || (scope && currentScopeValue()))) {
        const save = el("button", { type: "button", className: "btn-link filter-chips-save", textContent: "Save as shelf…" });
        save.addEventListener("click", () => saveAsShelf(scopedParams(filterParams())));
        chips.push(save);
    }
    if (chosen > 1) {
        chips.push(el("button", { type: "button", className: "btn-link filter-chips-clear", textContent: "Clear all", onclick: clearAll }));
    }
    chipsEl.replaceChildren(...chips);
}

function chip(label: string, kind: string, remove: () => void): HTMLElement {
    const x = el("button", { type: "button", className: "pill-x", textContent: "✕", onclick: remove });
    x.setAttribute("aria-label", `Remove ${kind}: ${label}`);
    return el("span", { className: "pill filter-chip", title: `${kind}: ${label}` }, el("span", { className: "filter-chip-label", textContent: label }), x);
}

/** Show N books: the drawer's button, which closes it on the books chosen. */
function setTotal(total: number): void {
    const apply = rail?.querySelector(".filter-rail-apply");
    if (apply) apply.textContent = `Show ${total.toLocaleString()} ${total === 1 ? "book" : "books"}`;
}

/** The count on Filters, and Clear all in the rail, for the filters chosen. */
function setBadge(): void {
    const n = activeCount();
    if (countEl) {
        countEl.hidden = n === 0;
        countEl.textContent = String(n);
    }
    rail?.querySelector<HTMLElement>(".filter-rail-clear")?.toggleAttribute("hidden", n === 0);
}

/** params with the category page's scope, as the server takes them. */
function scopedParams(p: URLSearchParams): URLSearchParams {
    const sv = currentScopeValue();
    if (scope && sv) {
        p.set("scope", scope);
        p.set("scope_value", sv);
    }
    return p;
}

/** Optimistically reflect the chosen checkboxes, counts and member chips before the server answers. */
function optimisticUpdate(params: URLSearchParams): void {
    for (const state of facetStates.values()) {
        const sel = new Set(params.getAll(state.facet));
        for (const item of state.items) {
            item.selected = sel.has(item.value);
        }
        for (const [key, row] of state.rendered) {
            const input = row.querySelector("input");
            if (!input) continue;
            const on = sel.has(key);
            input.checked = on;
            input.dataset["on"] = on ? "1" : "";
        }
        state.chosenEl.hidden = sel.size === 0;
        state.chosenEl.textContent = String(sel.size);
    }
    setBadge();
    syncMemberChips();
}

/** Keep a category page's .rail-members toggle chips synced with the active filter state. */
function syncMemberChips(): void {
    const p = filterParams();
    const focusOn = isFocusActive(p);
    for (const nav of memberNavs) {
        const facet = nav.dataset["facet"] as Facet;
        const isScopeNav = facet === scope && !!focusMember;
        const chosen = new Set(p.getAll(facet));
        for (const a of nav.querySelectorAll<HTMLAnchorElement>("a.agg-chip")) {
            const member = a.dataset["member"] ?? "";
            const next = new URLSearchParams(p);
            next.delete(facet);
            if (!member) {
                const on = chosen.size === 0;
                a.classList.toggle("is-current", on);
                if (on) a.setAttribute("aria-current", "page");
                else a.removeAttribute("aria-current");
                a.href = buildPageUrl(next, isScopeNav && groupHref ? groupHref : window.location.pathname);
            } else if (isScopeNav && focusOn && member === focusMember) {
                a.classList.add("is-current", "is-focus");
                a.setAttribute("aria-pressed", "true");
                a.title = `Showing ${member} first — click to show all in normal order`;
                a.href = buildPageUrl(next, groupHref);
            } else {
                const on = chosen.has(member);
                a.classList.toggle("is-current", on);
                a.classList.remove("is-focus");
                a.removeAttribute("title");
                a.setAttribute("aria-pressed", String(on));
                for (const v of chosen) {
                    if (v !== member) next.append(facet, v);
                }
                if (!on) next.append(facet, member);
                a.href = buildPageUrl(next);
            }
        }
        fitMemberRow(nav);
    }
}

const memberResize =
    typeof ResizeObserver !== "undefined"
        ? new ResizeObserver((entries) => {
              for (const e of entries) if (e.target instanceof HTMLElement) fitMemberRow(e.target);
          })
        : null;

/** Collapse a .rail-members chip list past --member-lines rows behind "+N more". */
function fitMemberRow(nav: HTMLElement): void {
    const chips = [...nav.querySelectorAll<HTMLAnchorElement>(":scope > a.agg-chip")];
    let toggle = nav.querySelector<HTMLButtonElement>(":scope > .more-toggle");
    for (const c of chips) c.classList.remove("more-extra");
    if (chips.length <= 1 || nav.offsetParent === null) {
        if (toggle) toggle.hidden = true;
        nav.classList.add("is-fitted");
        return;
    }

    const first = chips[0]!;
    const top = first.offsetTop;
    const lines = Math.max(1, parseInt(getComputedStyle(nav).getPropertyValue("--member-lines"), 10) || 2);
    const rowGap = parseFloat(getComputedStyle(nav).rowGap) || 0;
    const step = first.offsetHeight + rowGap;
    const onRow = (n: HTMLElement): boolean => n.offsetTop <= top + (lines - 1) * step + 2;

    if (onRow(chips[chips.length - 1]!)) {
        if (toggle) toggle.hidden = true;
        nav.classList.remove("show-all");
        nav.classList.add("is-fitted");
        return;
    }

    if (!toggle) {
        toggle = el("button", { type: "button", className: "agg-chip more-toggle" });
        nav.append(toggle);
    }
    toggle.hidden = false;

    if (nav.classList.contains("show-all")) {
        toggle.textContent = "Show fewer";
        toggle.setAttribute("aria-expanded", "true");
        toggle.setAttribute("aria-label", `Show fewer of ${chips.length} filters`);
        nav.classList.add("is-fitted");
        return;
    }

    toggle.setAttribute("aria-expanded", "false");
    let hidden = 0;
    const label = (): void => {
        toggle!.textContent = `+${hidden} more`;
        toggle!.setAttribute("aria-label", `Show all ${chips.length} filters`);
    };
    label();

    for (let i = chips.length - 1; i > 0; i--) {
        const chip = chips[i]!;
        if (chip.classList.contains("is-current")) continue;
        chip.classList.add("more-extra");
        hidden++;
        label();
        if (onRow(toggle)) break;
    }
    if (hidden === 0) toggle.hidden = true;
    nav.classList.add("is-fitted");
}

function setupMemberOverflow(): void {
    if (typeof document === "undefined" || typeof document.querySelectorAll !== "function") return;
    for (const nav of document.querySelectorAll<HTMLElement>(".rail-members")) {
        nav.addEventListener("click", (e) => {
            const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>(".more-toggle") : null;
            if (!btn || !nav.contains(btn)) return;
            nav.classList.toggle("show-all");
            fitMemberRow(nav);
        });
        memberResize?.observe(nav);
        fitMemberRow(nav);
    }
}

function setupMemberChips(): void {
    for (const nav of memberNavs) {
        const facet = nav.dataset["facet"] as Facet;
        const isScopeNav = facet === scope && !!focusMember;
        nav.addEventListener("click", (e) => {
            if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
            const a = e.target instanceof Element ? e.target.closest<HTMLAnchorElement>("a.agg-chip") : null;
            if (!a || !nav.contains(a)) return;
            e.preventDefault();
            const member = a.dataset["member"] ?? "";
            if (!member) {
                const p = filterParams();
                p.delete(facet);
                if (isScopeNav && onFocusPath() && groupHref) {
                    apply(p, null, groupHref);
                } else {
                    change(p);
                }
                return;
            }
            if (isScopeNav && isFocusActive() && member === focusMember && groupHref) {
                apply(filterParams(), null, groupHref);
                return;
            }
            const on = !filterParams().getAll(facet).includes(member);
            setValue(facet, member, on);
        });
    }
}

function shouldHideFacet(facet: Facet, list: FacetList | undefined, total: number): boolean {
    if (!list?.values?.length) return true;
    const only = list.values.length === 1 && !list.more ? list.values[0] : undefined;
    return !!(only && !only.selected && only.count === total && facet !== "status" && facet !== "shelf");
}

function insertSectionInOrder(body: HTMLElement, facet: Facet, box: HTMLDetailsElement): void {
    const idx = ORDER.indexOf(facet);
    for (const existing of body.querySelectorAll<HTMLDetailsElement>(":scope > details.facet")) {
        const exIdx = ORDER.indexOf(existing.dataset["facet"] as Facet);
        if (exIdx > idx) {
            body.insertBefore(box, existing);
            return;
        }
    }
    body.append(box);
}

interface RefreshOpts {
    applyGrid: boolean;
    fromHistory: boolean;
    fallbackUrl?: string;
}

/**
 * Refresh the rail in place after a choice (docked, drawer, or Back/Forward):
 * existing rows keep their DOM nodes and scroll anchor; newly available values
 * and sections are inserted without blanking the sidebar.
 */
async function refresh(anchor: Element | null, opts: RefreshOpts): Promise<void> {
    if (!rail) return;
    refreshCtrl?.abort();
    const ctrl = new AbortController();
    refreshCtrl = ctrl;

    if (opts.applyGrid) {
        gridPending = true;
        filterHooks.onStart?.();
    } else if (gridPending) {
        gridPending = false;
        filterHooks.onCancel?.();
    }

    clearTimeout(loadingTimer);
    loadingTimer = setTimeout(() => {
        if (refreshCtrl === ctrl) rail.classList.add("is-loading");
    }, LOADING_DELAY_MS);

    const sent = filterParams().toString();
    const res = await fetchFacets(undefined, ctrl.signal);
    if (refreshCtrl !== ctrl) return; // a later choice answers instead
    clearTimeout(loadingTimer);
    rail.classList.remove("is-loading");

    if (!res) {
        if (opts.fallbackUrl) {
            window.location.assign(opts.fallbackUrl);
            return;
        }
        if (gridPending) {
            gridPending = false;
            filterHooks.onCancel?.();
        }
        return;
    }
    if (filterParams().toString() !== sent) {
        if (gridPending) {
            gridPending = false;
            filterHooks.onCancel?.();
        }
        return;
    }

    const body = rail.querySelector<HTMLElement>(".filter-rail-body");
    const before = anchor?.getBoundingClientRect().top ?? 0;
    const folded = foldedSections();

    if (body) {
        const curParams = filterParams();
        for (const f of ORDER) {
            const list = res.facets[f];
            const state = facetStates.get(f);
            const hide = shouldHideFacet(f, list, res.total);
            if (!state) {
                if (!hide && list) {
                    const box = section(f, list, folded, res.total);
                    if (box) insertSectionInOrder(body, f, box);
                }
                continue;
            }
            state.box.hidden = hide;
            if (hide || !list) continue;

            const values = new Map(list.values.map((v) => [v.value, v]));
            const activeSel = new Set(curParams.getAll(f));
            const seen = new Set<string>();
            for (const item of state.items) {
                seen.add(item.value);
                const v = values.get(item.value);
                if (v) {
                    item.count = v.count;
                    item.selected = !!v.selected;
                    if (item.name !== v.name) {
                        item.name = v.name;
                        delete item.search;
                        state.rendered.delete(item.value);
                    }
                } else if (!list.more) {
                    item.count = 0;
                    item.selected = false;
                } else {
                    item.selected = activeSel.has(item.value);
                }
            }
            for (const v of list.values) {
                if (seen.has(v.value)) continue;
                state.items.push(toItem(v));
            }

            const otherKey = otherParamsKey(curParams, f);
            if (!list.more) {
                state.more = 0;
                state.loadedAll = true;
                state.loadedOtherKey = otherKey;
            } else if (!state.expanded) {
                state.more = list.more;
                state.loadedAll = false;
                state.loadedOtherKey = otherKey;
            } else if (otherKey !== state.loadedOtherKey) {
                // Another facet or search changed while this facet is expanded:
                // reload its full list so counts outside the top 50 stay accurate.
                state.more = list.more;
                state.loadedAll = false;
                state.loadedOtherKey = otherKey;
                void state.showAll();
            }

            if (state.items.length > SHOWN || state.more > 0) ensureExpandControls(state);
            recomputeVisible(state);
            renderWindow(state, true);

            let n = 0;
            for (const item of state.items) if (item.selected) n++;
            state.chosenEl.hidden = n === 0;
            state.chosenEl.textContent = String(n);
        }
    }
    if (body && anchor?.isConnected) body.scrollTop += anchor.getBoundingClientRect().top - before;
    renderChips(res);
    setBadge();
    setTotal(res.total);
    syncMemberChips();

    if (opts.applyGrid) {
        gridPending = false;
        applyHandler?.({
            params: pageFilterParams(),
            scope,
            scopeValue: currentScopeValue(),
            total: res.total,
            fromHistory: opts.fromHistory,
        });
    }
}

async function render(): Promise<void> {
    if (!rail) return;
    const body = rail.querySelector<HTMLElement>(".filter-rail-body");
    if (!body) return;
    const res = await fetchFacets();
    body.removeAttribute("aria-busy");
    if (!res) {
        body.replaceChildren(el("p", { className: "filter-rail-note", textContent: "Couldn’t load the filters." }));
        return;
    }
    const folded = foldedSections();
    facetStates.clear();
    const sections = ORDER.map((f) => (res.facets[f] ? section(f, res.facets[f], folded, res.total) : null)).filter((s) => s !== null);
    body.replaceChildren(...sections);
    setTotal(res.total);
    const saved = sessionStorage.getItem(SCROLL_KEY);
    if (saved !== null) {
        sessionStorage.removeItem(SCROLL_KEY);
        body.scrollTop = Number(saved) || 0;
    }
    renderChips(res);
    syncMemberChips();
}

function syncSearchInput(): void {
    const input = rail?.querySelector<HTMLInputElement>(".filter-rail-search input[name=q]");
    if (input) input.value = filterParams().get("q") ?? "";
}

function setupSearch(): void {
    const form = rail?.querySelector<HTMLFormElement>(".filter-rail-search");
    const input = form?.querySelector<HTMLInputElement>("input[name=q]");
    if (!form || !input) return;
    input.value = filterParams().get("q") ?? "";
    form.addEventListener("submit", (e) => {
        e.preventDefault();
        const p = filterParams();
        const q = input.value.trim();
        if (q) p.set("q", q);
        else p.delete("q");
        change(p);
    });
}

setupMemberOverflow();

if (rail) {
    setBadge();
    setupOpening();
    setupSearch();
    setupMemberChips();
    void render();

    window.addEventListener("popstate", () => {
        const cur = pageStateKey();
        if (cur === lastFilterKey) return; // modal hash or ?page=N scroll only
        lastFilterKey = cur;
        pending = null;
        syncSearchInput();
        optimisticUpdate(pageFilterParams());
        void refresh(null, { applyGrid: true, fromHistory: true });
    });
}
