/**
 * Pure layout model and helpers for the Discover page (web/discover.ts,
 * server/home_layout.go). Kept DOM-free so web-tests/ can test ordering,
 * validation, and per-section style rules directly.
 */

export type SectionSize = "compact" | "normal" | "large";
export type SectionView = "strip" | "grid";

export interface SectionStyle {
    size?: SectionSize;
    layout?: SectionView;
    /** On a wide screen, beside the row before it (two to a line). */
    beside?: boolean;
}

/** Go: homeLayout. order: the rows' ids; hidden: sections turned off; sections: per-section size/layout. */
export interface Layout {
    order: string[];
    hidden: string[];
    sections?: Record<string, SectionStyle>;
}

/** The rows' order by default; "pins" stands for the pinned rows. */
export const DEFAULT_ORDER = ["k:unfinished", "k:followed", "k:because", "k:recommended", "pins", "k:shuffle", "k:latest", "k:shelves", "k:tags"];
/** Sections that can be turned off (Go: homeSections; Continue reading is always pinned). */
export const TOGGLEABLE = ["stats", "wanted", "recommended", "followed", "shuffle", "latest", "tags", "shelves", "unfinished", "because"];

const VALID_SIZES: readonly SectionSize[] = ["compact", "normal", "large"];
const VALID_VIEWS: readonly SectionView[] = ["strip", "grid"];
const VALID_ID = /^[kstr]:.+$/;

const strings = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : []);

/** Case-insensitively deduplicate and validate row IDs so an invalid order is never sent. */
export function normalizeOrder(ids: string[]): string[] {
    const seen = new Set<string>();
    const out: string[] = [];
    for (const id of ids) {
        if (!VALID_ID.test(id)) continue;
        const lc = id.toLowerCase();
        if (seen.has(lc)) continue;
        seen.add(lc);
        out.push(id);
    }
    return out;
}

export function cleanLayout(v: unknown): Layout {
    const l = (v ?? {}) as Partial<Layout>;
    const order = normalizeOrder(strings(l.order));
    const hiddenSeen = new Set<string>();
    const hidden: string[] = [];
    for (const k of strings(l.hidden)) {
        if (TOGGLEABLE.includes(k) && !hiddenSeen.has(k)) {
            hiddenSeen.add(k);
            hidden.push(k);
        }
    }
    const sections: Record<string, SectionStyle> = {};
    if (l.sections && typeof l.sections === "object" && !Array.isArray(l.sections)) {
        const seen = new Set<string>();
        for (const [id, raw] of Object.entries(l.sections)) {
            if (!VALID_ID.test(id) || !raw || typeof raw !== "object") continue;
            const lc = id.toLowerCase();
            if (seen.has(lc)) continue;
            seen.add(lc);
            const st: SectionStyle = {};
            const r = raw as Partial<SectionStyle>;
            if (typeof r.size === "string" && (VALID_SIZES as readonly string[]).includes(r.size)) st.size = r.size as SectionSize;
            if (typeof r.layout === "string" && (VALID_VIEWS as readonly string[]).includes(r.layout)) st.layout = r.layout as SectionView;
            if (r.beside === true) st.beside = true;
            if (st.size || st.layout || st.beside) sections[id] = st;
        }
    }
    return Object.keys(sections).length ? { order, hidden, sections } : { order, hidden };
}

/** Default cover size for a section when the user hasn't picked one. */
export function defaultSectionSize(id: string): SectionSize {
    return id.toLowerCase() === "k:unfinished" ? "compact" : "normal";
}

/** Look up a section's stored style case-insensitively (tags/series may change case). */
export function storedSectionStyle(layout: Layout, id: string): SectionStyle | undefined {
    if (!layout.sections) return undefined;
    if (layout.sections[id]) return layout.sections[id];
    const lc = id.toLowerCase();
    for (const [k, v] of Object.entries(layout.sections)) {
        if (k.toLowerCase() === lc) return v;
    }
    return undefined;
}

/** Effective cover size and layout for a section. */
export function effectiveSectionStyle(layout: Layout, id: string): { size: SectionSize; layout: SectionView } {
    const stored = storedSectionStyle(layout, id);
    return {
        size: stored?.size ?? defaultSectionSize(id),
        layout: stored?.layout ?? "strip",
    };
}

/** Whether Up next (k:wanted) has been moved out of the reading desk into the page rows. */
export function isUpNextUndocked(layout: Layout): boolean {
    const st = storedSectionStyle(layout, "k:wanted");
    return st?.layout === "strip" || st?.layout === "grid";
}

/** Whether a section sits beside the row before it (on a wide screen). */
export function isBeside(layout: Layout, id: string): boolean {
    return storedSectionStyle(layout, id)?.beside === true;
}

/** Update a single section's size/layout/beside, pruning redundant default values. */
export function updateSectionStyle(
    layout: Layout,
    id: string,
    patch: { size?: SectionSize; layout?: SectionView | ""; beside?: boolean },
): Layout {
    const nextSections: Record<string, SectionStyle> = {};
    const lc = id.toLowerCase();
    let cur: SectionStyle = {};
    for (const [k, v] of Object.entries(layout.sections ?? {})) {
        if (k.toLowerCase() === lc) cur = { ...v };
        else nextSections[k] = { ...v };
    }
    const nextSize = patch.size !== undefined ? patch.size : cur.size;
    const nextView = patch.layout !== undefined ? (patch.layout || undefined) : cur.layout;

    const clean: SectionStyle = {};
    if (nextSize && nextSize !== defaultSectionSize(id)) clean.size = nextSize;
    // For k:wanted, an explicit "strip" or "grid" marks it as undocked in #home-rows;
    // for other sections, "strip" is the default and can be omitted.
    if (nextView && (lc === "k:wanted" || nextView !== "strip")) clean.layout = nextView;
    if (patch.beside ?? cur.beside) clean.beside = true;
    if (clean.size || clean.layout || clean.beside) nextSections[id] = clean;

    return Object.keys(nextSections).length
        ? { order: [...layout.order], hidden: [...layout.hidden], sections: nextSections }
        : { order: [...layout.order], hidden: [...layout.hidden] };
}

/**
 * The saved order merged with the rows there are now: ids no longer there
 * dropped; a section missing goes after the one before it by default, a
 * pinned row missing (pinned since) beside its neighbours among the pins.
 */
export function mergeOrder(saved: string[], fixed: string[], pins: string[]): string[] {
    const lc = (id: string): string => id.toLowerCase();
    const have = new Map([...fixed, ...pins].map((id) => [lc(id), id]));
    const out: string[] = [];
    for (const id of saved) {
        const real = have.get(lc(id));
        if (real && !out.includes(real)) out.push(real);
    }
    const at = (id: string): number => out.indexOf(id);
    const lastPin = (): number => out.reduce((last, id, i) => (pins.includes(id) ? i : last), -1);
    /** Just after whatever comes before key by default and is placed. */
    const slot = (key: string): number => {
        const idx = DEFAULT_ORDER.indexOf(key);
        if (idx < 0) return 0; // e.g. k:wanted when newly undocked goes to the top of #home-rows
        for (let j = idx - 1; j >= 0; j--) {
            const d = DEFAULT_ORDER[j]!;
            const k = d === "pins" ? lastPin() : at(d);
            if (k >= 0) return k + 1;
        }
        return 0;
    };
    for (const id of fixed) if (at(id) < 0) out.splice(slot(id), 0, id);
    pins.forEach((id, i) => {
        if (at(id) >= 0) return;
        let k = -1;
        for (let j = i - 1; j >= 0 && k < 0; j--) if (at(pins[j]!) >= 0) k = at(pins[j]!) + 1;
        for (let j = i + 1; j < pins.length && k < 0; j++) k = at(pins[j]!);
        out.splice(k >= 0 ? k : slot("pins"), 0, id);
    });
    return out;
}
