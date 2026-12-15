import { afterAll, describe, expect, test } from "bun:test";

/**
 * Minimal DOM shim for testing web/filter-rail.ts's virtualized facet lists
 * with thousands of values without a browser (same pattern as modal.test.ts).
 */
class FakeElement {
    id = "";
    hidden = false;
    open = false;
    title = "";
    textContent = "";
    private _className = "";
    type = "";
    name = "";
    value = "";
    placeholder = "";
    checked = false;
    scrollTop = 0;
    clientHeight = 352;
    isConnected = true;
    parentElement: FakeElement | null = null;
    dataset: Record<string, string> = {};
    children: FakeElement[] = [];
    attrs = new Map<string, string>();
    style: Record<string, string> = { height: "" };
    private classes = new Set<string>();
    private listeners = new Map<string, Set<(e: unknown) => void>>();

    get className(): string {
        return this._className;
    }
    set className(v: string) {
        this._className = v;
        this.classes = new Set(v.split(/\s+/).filter(Boolean));
    }

    classList = {
        add: (...cs: string[]) => cs.forEach((c) => this.classes.add(c)),
        remove: (...cs: string[]) => cs.forEach((c) => this.classes.delete(c)),
        contains: (c: string) => this.classes.has(c),
        toggle: (c: string, force?: boolean) => {
            const on = force ?? !this.classes.has(c);
            if (on) this.classes.add(c);
            else this.classes.delete(c);
            return on;
        },
    };

    constructor(public tagName: string) {}

    setAttribute(k: string, v: string): void {
        this.attrs.set(k, v);
        if (k === "id") this.id = v;
        if (k === "class") {
            this.className = v;
            this.classes = new Set(v.split(/\s+/).filter(Boolean));
        }
    }
    removeAttribute(k: string): void {
        this.attrs.delete(k);
    }
    getAttribute(k: string): string | null {
        return this.attrs.get(k) ?? null;
    }
    toggleAttribute(k: string, force?: boolean): boolean {
        const on = force ?? !this.attrs.has(k);
        if (on) this.attrs.set(k, "");
        else this.attrs.delete(k);
        if (k === "hidden") this.hidden = on;
        return on;
    }
    addEventListener(type: string, fn: (e: unknown) => void): void {
        let set = this.listeners.get(type);
        if (!set) {
            set = new Set();
            this.listeners.set(type, set);
        }
        set.add(fn);
    }
    dispatch(type: string, extra: Record<string, unknown> = {}): void {
        const event = {
            type,
            target: this,
            defaultPrevented: false,
            preventDefault() {
                this.defaultPrevented = true;
            },
            ...extra,
        };
        for (const fn of this.listeners.get(type) ?? []) fn(event);
    }
    remove(): void {
        if (!this.parentElement) return;
        const i = this.parentElement.children.indexOf(this);
        if (i >= 0) this.parentElement.children.splice(i, 1);
        this.parentElement = null;
    }
    prepend(...nodes: (FakeElement | string)[]): void {
        const elems: FakeElement[] = [];
        for (const n of nodes) {
            if (typeof n !== "string") {
                n.remove();
                n.parentElement = this;
                elems.push(n);
            }
        }
        this.children.unshift(...elems);
    }
    append(...nodes: (FakeElement | string)[]): void {
        for (const n of nodes) {
            if (typeof n === "string") {
                this.textContent += n;
            } else {
                if (n.parentElement) {
                    const i = n.parentElement.children.indexOf(n);
                    if (i >= 0) n.parentElement.children.splice(i, 1);
                }
                n.parentElement = this;
                this.children.push(n);
            }
        }
    }
    insertBefore(node: FakeElement, ref: FakeElement | null): FakeElement {
        if (node.parentElement) {
            const i = node.parentElement.children.indexOf(node);
            if (i >= 0) node.parentElement.children.splice(i, 1);
        }
        node.parentElement = this;
        const idx = ref ? this.children.indexOf(ref) : -1;
        if (idx >= 0) this.children.splice(idx, 0, node);
        else this.children.push(node);
        return node;
    }
    replaceChildren(...nodes: (FakeElement | string)[]): void {
        for (const c of this.children) c.parentElement = null;
        this.children = [];
        this.textContent = "";
        this.append(...nodes);
    }
    contains(node: unknown): boolean {
        if (node === this) return true;
        return this.children.some((c) => c.contains(node));
    }
    matches(sel: string): boolean {
        if (sel.startsWith(".")) return this.classList.contains(sel.slice(1));
        return this.tagName.toLowerCase() === sel.toLowerCase();
    }
    closest(sel: string): FakeElement | null {
        let cur: FakeElement | null = this;
        while (cur) {
            if (cur.matches(sel)) return cur;
            cur = cur.parentElement;
        }
        return null;
    }
    querySelector(sel: string): FakeElement | null {
        return this.querySelectorAll(sel)[0] ?? null;
    }
    querySelectorAll(sel: string): FakeElement[] {
        const out: FakeElement[] = [];
        const match = (el: FakeElement): boolean => {
            if (sel === "input") return el.tagName === "INPUT";
            if (sel.startsWith(".")) return el.classList.contains(sel.slice(1));
            return false;
        };
        const walk = (el: FakeElement): void => {
            for (const c of el.children) {
                if (match(c)) out.push(c);
                walk(c);
            }
        };
        walk(this);
        return out;
    }
    getBoundingClientRect(): { width: number; height: number; top: number; bottom: number } {
        return { width: 240, height: this.classList.contains("facet-row") ? 28 : 352, top: 0, bottom: 28 };
    }
    focus(): void {
        (globalThis.document as unknown as { activeElement: FakeElement }).activeElement = this;
    }
}

const savedGlobals = {
    window: globalThis.window,
    document: globalThis.document,
    Element: globalThis.Element,
    HTMLButtonElement: globalThis.HTMLButtonElement,
    HTMLInputElement: globalThis.HTMLInputElement,
    HTMLDetailsElement: globalThis.HTMLDetailsElement,
    HTMLFormElement: globalThis.HTMLFormElement,
    HTMLElement: globalThis.HTMLElement,
    fetch: globalThis.fetch,
    localStorage: globalThis.localStorage,
    sessionStorage: globalThis.sessionStorage,
    history: globalThis.history,
    requestAnimationFrame: globalThis.requestAnimationFrame,
};

afterAll(() => {
    Object.assign(globalThis, savedGlobals);
});

const TOTAL_AUTHORS = 10_000;
const allAuthors = Array.from({ length: TOTAL_AUTHORS }, (_, i) => ({
    value: i === 5432 ? "Émile Zola" : `Author ${String(i).padStart(5, "0")}`,
    name: i === 5432 ? "Émile Zola" : `Author ${String(i).padStart(5, "0")}`,
    count: Math.max(1, TOTAL_AUTHORS - i),
    selected: false,
}));

// Build minimal rail DOM before importing web/filter-rail.ts.
const rail = new FakeElement("ASIDE");
rail.setAttribute("id", "filter-rail");
rail.classList.add("filter-rail");
const railBody = new FakeElement("DIV");
railBody.classList.add("filter-rail-body");
const applyBtn = new FakeElement("BUTTON");
applyBtn.classList.add("filter-rail-apply");
rail.append(railBody, applyBtn);

const byIdMap = new Map<string, FakeElement>([["filter-rail", rail]]);
const storage = new Map<string, string>();
let currentSearch = "";
let rafQueue: FrameRequestCallback[] = [];
const fetchCalls: string[] = [];

Object.assign(globalThis, {
    Element: FakeElement,
    HTMLElement: FakeElement,
    HTMLButtonElement: FakeElement,
    HTMLInputElement: FakeElement,
    HTMLDetailsElement: FakeElement,
    HTMLFormElement: FakeElement,
    localStorage: {
        getItem: (k: string) => storage.get(k) ?? null,
        setItem: (k: string, v: string) => storage.set(k, v),
        removeItem: (k: string) => storage.delete(k),
    },
    sessionStorage: {
        getItem: () => null,
        setItem: () => {},
        removeItem: () => {},
    },
    history: {
        pushState: (_s: unknown, _t: string, url: string) => {
            const q = url.indexOf("?");
            currentSearch = q >= 0 ? url.slice(q) : "";
        },
    },
    requestAnimationFrame: (cb: FrameRequestCallback) => {
        rafQueue.push(cb);
        return rafQueue.length;
    },
    window: {
        location: {
            pathname: "/books",
            get search() {
                return currentSearch;
            },
            assign: () => {},
        },
        matchMedia: () => ({ matches: true, addEventListener: () => {} }),
        addEventListener: () => {},
    },
    document: {
        activeElement: null,
        cookie: "",
        getElementById: (id: string) => byIdMap.get(id) ?? null,
        querySelector: () => null,
        createElement: (tag: string) => new FakeElement(tag.toUpperCase()),
        addEventListener: () => {},
    },
    fetch: async (url: string) => {
        fetchCalls.push(url);
        const u = new URL(url, "http://localhost");
        const selected = new Set(u.searchParams.getAll("author"));
        const all = u.searchParams.get("all");
        const list = (all === "author" ? allAuthors : allAuthors.slice(0, 50)).map((a) => ({
            ...a,
            selected: selected.has(a.value),
        }));
        const more = all === "author" ? 0 : TOTAL_AUTHORS - 50;
        return {
            ok: true,
            status: 200,
            json: async () => ({
                total: selected.size ? 1 : TOTAL_AUTHORS,
                facets: { author: { values: list, more } },
            }),
        };
    },
});

const flushMicrotasks = async (): Promise<void> => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
};

const flushRaf = (): void => {
    const q = rafQueue;
    rafQueue = [];
    for (const cb of q) cb(performance.now());
};

const { onFilterApply } = await import("../web/filter-rail.ts");

describe("filter-rail virtualized facet list", () => {
    test("renders only a small DOM window for 10,000 authors and updates on scroll & search", async () => {
        onFilterApply(() => {});
        await flushMicrotasks();

        const authorBox = railBody.children[0]!;
        expect(authorBox).toBeDefined();
        expect(authorBox.dataset["facet"]).toBe("author");

        const rowsEl = authorBox.querySelector(".facet-values")!;
        const moreBtn = authorBox.querySelector(".facet-more")!;
        const findInput = authorBox.querySelector(".facet-find")!;

        // Initially clipped to 8 rows with "Show 9,992 more".
        expect(rowsEl.querySelectorAll(".facet-row").length).toBe(8);
        expect(moreBtn.hidden).toBe(false);
        expect(moreBtn.textContent).toBe("Show 9,992 more");

        // Expand all 10,000 authors.
        moreBtn.dispatch("click");
        await flushMicrotasks();
        expect(fetchCalls.some((u) => u.includes("all=author"))).toBe(true);
        expect(moreBtn.hidden).toBe(true);

        // Only a small window of rows is in the DOM (not 10,000!) inside a fixed-height track.
        const track = rowsEl.querySelector(".facet-track")!;
        expect(track).toBeDefined();
        expect(track.style["height"]).toBe(`${TOTAL_AUTHORS * 28}px`);

        const initialRows = rowsEl.querySelectorAll(".facet-row");
        expect(initialRows.length).toBeGreaterThan(10);
        expect(initialRows.length).toBeLessThan(50);
        expect(initialRows[0]!.dataset["value"]).toBe("Author 00000");
        expect(initialRows[0]!.style["top"]).toBe("0px");

        // Incremental wheel scroll (3 rows down): visible rows stay the exact same DOM nodes
        // (never detached mid-scroll) and track height stays fixed.
        const row10 = initialRows.find((r) => r.dataset["value"] === "Author 00010")!;
        expect(row10).toBeDefined();
        rowsEl.scrollTop = 3 * 28;
        rowsEl.dispatch("scroll");
        const afterWheelRows = rowsEl.querySelectorAll(".facet-row");
        expect(afterWheelRows.find((r) => r.dataset["value"] === "Author 00010")).toBe(row10);
        expect(track.style["height"]).toBe(`${TOTAL_AUTHORS * 28}px`);

        // Jump halfway down (row 5000 -> 5000 * 28 = 140,000px).
        rowsEl.scrollTop = 5000 * 28;
        rowsEl.dispatch("scroll");

        const midRows = rowsEl.querySelectorAll(".facet-row");
        expect(midRows.length).toBeLessThan(50);
        const midValues = midRows.map((r) => r.dataset["value"]);
        expect(midValues).toContain("Author 05000");
        expect(midValues).not.toContain("Author 00000");
        expect(midRows.find((r) => r.dataset["value"] === "Author 05000")!.style["top"]).toBe(`${5000 * 28}px`);
        expect(track.style["height"]).toBe(`${TOTAL_AUTHORS * 28}px`);

        // Accent-insensitive search finds "Émile Zola" at index 5432 and resets scrollTop.
        findInput.value = "emile";
        findInput.dispatch("input");
        expect(rowsEl.scrollTop).toBe(0);
        const searchRows = rowsEl.querySelectorAll(".facet-row");
        expect(searchRows.length).toBe(1);
        expect(searchRows[0]!.dataset["value"]).toBe("Émile Zola");
        expect(rowsEl.querySelector(".facet-track")).toBeNull();

        // Selecting a match updates optimistically and keeps DOM small after refresh.
        const input = searchRows[0]!.querySelector("input")!;
        input.checked = true;
        input.dispatch("change");
        await flushMicrotasks();
        expect(currentSearch).toContain("author=");
        expect(rowsEl.querySelectorAll(".facet-row").length).toBe(1);

        // Clearing search returns to the full 10,000-item virtualized list.
        findInput.value = "";
        findInput.dispatch("input");
        const restoredRows = rowsEl.querySelectorAll(".facet-row");
        expect(restoredRows.length).toBeGreaterThan(10);
        expect(restoredRows.length).toBeLessThan(50);
    });
});
