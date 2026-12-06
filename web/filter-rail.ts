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
 * Narrower ones have it as a drawer over the page, opened by Filters.
 *
 * Facet names are book metadata, so attacker-controlled: every value is put
 * in the page as text (el, textContent) and in URLs with URLSearchParams.
 */

import { el, maybeId, modalOpen } from "./dom.js";
import { fold } from "./fuzzy.js";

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

/** The facets, in the rail's order (browse.go browseFacets). */
const FACETS = ["status", "shelf", "author", "series", "tag", "publisher", "lang", "format", "rating", "added"] as const;
type Facet = (typeof FACETS)[number];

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
};

/** One value at a time: a choice replaces the last. */
const SINGLE = new Set<Facet>(["rating", "added"]);

/** Shown before "Show more"; past it, a box to find a value. */
const SHOWN = 8;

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

/** The page's filter params, without the grid's (sort, page, view). */
function filterParams(): URLSearchParams {
    const p = new URLSearchParams(window.location.search);
    for (const k of ["sort", "page"]) p.delete(k);
    return p;
}

function activeCount(): number {
    const p = filterParams();
    let n = p.get("q") ? 1 : 0;
    for (const f of FACETS) n += p.getAll(f).length;
    return n;
}

/** Go to this page narrowed by params, from the first page of its grid. */
function go(params: URLSearchParams): void {
    const keep = new URLSearchParams(window.location.search);
    for (const k of ["sort", "view"]) {
        const v = keep.get(k);
        if (v) params.set(k, v);
    }
    params.delete("page");
    if (rail) sessionStorage.setItem(SCROLL_KEY, String(rail.querySelector(".filter-rail-body")?.scrollTop ?? 0));
    const q = params.toString();
    window.location.assign(window.location.pathname + (q ? `?${q}` : ""));
}

function setValue(facet: Facet, value: string, on: boolean): void {
    const p = filterParams();
    const vals = p.getAll(facet).filter((v) => v !== value);
    p.delete(facet);
    if (on) {
        if (SINGLE.has(facet)) vals.length = 0;
        vals.push(value);
    }
    for (const v of vals) p.append(facet, v);
    go(p);
}

function clearAll(): void {
    go(new URLSearchParams());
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
}

function setupOpening(): void {
    if (!rail) return;
    toggle?.addEventListener("click", () => setOpen(!isOpen()));
    rail.querySelector(".filter-rail-close")?.addEventListener("click", () => setOpen(false));
    rail.querySelector(".filter-rail-clear")?.addEventListener("click", clearAll);
    WIDE.addEventListener("change", () => {
        rail.classList.remove("is-open"); // a drawer left open doesn't become docked-open
        toggle?.setAttribute("aria-expanded", String(isOpen()));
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

const labelOf = (facet: Facet, v: FacetValue): string =>
    LABELS[facet]?.[v.value] ?? (facet === "format" ? v.name.toUpperCase() : v.name);

function valueRow(facet: Facet, v: FacetValue): HTMLElement {
    const input = el("input", { type: SINGLE.has(facet) ? "radio" : "checkbox", checked: !!v.selected });
    if (SINGLE.has(facet)) input.name = `facet-${facet}`;
    // A radio can't be unchecked by clicking it: the same click again clears it.
    input.addEventListener("click", (e) => {
        if (SINGLE.has(facet) && v.selected) {
            e.preventDefault();
            setValue(facet, v.value, false);
        }
    });
    input.addEventListener("change", () => setValue(facet, v.value, input.checked));
    const row = el(
        "label",
        { className: "facet-row" },
        input,
        el("span", { className: "facet-name", textContent: labelOf(facet, v), title: labelOf(facet, v) }),
        el("span", { className: "facet-count", textContent: v.count.toLocaleString() }),
    );
    row.dataset["search"] = fold(labelOf(facet, v));
    if (v.count === 0 && !v.selected) row.classList.add("is-empty");
    return row;
}

async function fetchFacets(all?: Facet): Promise<FacetsResponse | null> {
    const p = filterParams();
    if (all) p.set("all", all);
    try {
        const res = await fetch(`/api/browse/facets?${p}`);
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        return (await res.json()) as FacetsResponse;
    } catch (err) {
        console.error("filter rail:", err);
        return null;
    }
}

function section(facet: Facet, list: FacetList, folded: Set<string>, total: number): HTMLDetailsElement | null {
    if (!list.values?.length) return null;
    // One value every book has (one language, one format): nothing to choose.
    const only = list.values.length === 1 && !list.more ? list.values[0] : undefined;
    if (only && !only.selected && only.count === total && facet !== "status" && facet !== "shelf") return null;
    const rows = el("div", { className: "facet-values" });
    const fill = (values: FacetValue[]): void => {
        rows.replaceChildren(...values.map((v) => valueRow(facet, v)));
        rows.classList.toggle("is-clipped", values.length > SHOWN);
    };
    fill(list.values);
    const chosen = list.values.filter((v) => v.selected).length;
    const summary = el("summary", {}, el("span", { textContent: TITLES[facet] }));
    if (chosen) summary.append(el("span", { className: "facet-chosen", textContent: String(chosen) }));
    const box = el("details", { className: "facet", open: !folded.has(facet) || chosen > 0 }, summary);
    box.dataset["facet"] = facet;
    box.addEventListener("toggle", () => rememberFolded(facet, !box.open));

    const hidden = list.values.length - SHOWN + (list.more ?? 0);
    if (list.values.length > SHOWN || list.more) {
        // Find one among many: filters what's listed, all of it once asked for.
        let loadedAll = !list.more;
        const find = el("input", { type: "search", className: "facet-find", placeholder: `Find ${TITLES[facet].toLowerCase()}…` });
        find.setAttribute("aria-label", `Find ${TITLES[facet].toLowerCase()}`);
        const more = el("button", { type: "button", className: "btn-link facet-more", textContent: `Show ${hidden.toLocaleString()} more` });
        const showAll = async (): Promise<void> => {
            rows.classList.add("is-expanded");
            more.hidden = true;
            if (loadedAll) return;
            loadedAll = true;
            const res = await fetchFacets(facet);
            const full = res?.facets[facet];
            if (full) fill(full.values);
            applyFind();
        };
        const applyFind = (): void => {
            const q = fold(find.value.trim());
            for (const row of rows.querySelectorAll<HTMLElement>(".facet-row")) {
                row.hidden = q !== "" && !(row.dataset["search"] ?? "").includes(q);
            }
            rows.classList.toggle("is-finding", q !== "");
        };
        find.addEventListener("input", () => {
            if (find.value.trim() && !loadedAll) void showAll();
            applyFind();
        });
        more.addEventListener("click", () => void showAll());
        box.append(find, rows, more);
    } else {
        box.append(rows);
    }
    return box;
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
            go(n);
        }));
    }
    for (const f of FACETS) {
        for (const value of p.getAll(f)) {
            const v = res.facets[f]?.values.find((x) => x.value === value) ?? { value, name: value, count: 0 };
            chips.push(chip(labelOf(f, v), TITLES[f], () => setValue(f, value, false)));
        }
    }
    if (chips.length > 1) {
        chips.push(el("button", { type: "button", className: "btn-link filter-chips-clear", textContent: "Clear all", onclick: clearAll }));
    }
    chipsEl.replaceChildren(...chips);
}

function chip(label: string, kind: string, remove: () => void): HTMLElement {
    const x = el("button", { type: "button", className: "pill-x", textContent: "✕", onclick: remove });
    x.setAttribute("aria-label", `Remove ${kind}: ${label}`);
    return el("span", { className: "pill filter-chip", title: `${kind}: ${label}` }, el("span", { className: "filter-chip-label", textContent: label }), x);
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
    const sections = FACETS.map((f) => (res.facets[f] ? section(f, res.facets[f], folded, res.total) : null)).filter((s) => s !== null);
    body.replaceChildren(...sections);
    const saved = sessionStorage.getItem(SCROLL_KEY);
    if (saved !== null) {
        sessionStorage.removeItem(SCROLL_KEY);
        body.scrollTop = Number(saved) || 0;
    }
    renderChips(res);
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
        go(p);
    });
}

if (rail) {
    const n = activeCount();
    if (countEl && n) {
        countEl.hidden = false;
        countEl.textContent = String(n);
    }
    rail.querySelector<HTMLElement>(".filter-rail-clear")?.toggleAttribute("hidden", n === 0);
    setupOpening();
    setupSearch();
    void render();
}
