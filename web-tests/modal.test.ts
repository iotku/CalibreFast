import { afterAll, describe, expect, test } from "bun:test";

/**
 * Minimal DOM shim for testing web/modal.ts's startup and HTMX lifecycle
 * without a browser (same pattern as tts-controls.test.ts).
 */
class FakeElement {
    id = "";
    hidden = false;
    title = "";
    textContent = "";
    className = "";
    type = "";
    scrollTop = 0;
    isConnected = true;
    parentElement: FakeElement | null = null;
    dataset: Record<string, string> = {};
    children: FakeElement[] = [];
    attrs = new Map<string, string>();
    style = { setProperty: () => {} };
    private classes = new Set<string>();
    private listeners = new Map<string, Set<(e: unknown) => void>>();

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
    addEventListener(type: string, fn: (e: unknown) => void): void {
        let set = this.listeners.get(type);
        if (!set) {
            set = new Set();
            this.listeners.set(type, set);
        }
        set.add(fn);
    }
    append(...nodes: (FakeElement | string)[]): void {
        for (const n of nodes) {
            if (typeof n === "string") {
                this.textContent += n;
            } else {
                n.parentElement = this;
                this.children.push(n);
            }
        }
    }
    replaceChildren(...nodes: (FakeElement | string)[]): void {
        for (const c of this.children) c.parentElement = null;
        this.children = [];
        this.textContent = "";
        this.append(...nodes);
    }
    querySelector(sel: string): FakeElement | null {
        const match = (el: FakeElement): boolean => {
            if (sel === ":scope > .book-page") return el.parentElement === this && el.classList.contains("book-page");
            if (sel.startsWith(".")) return el.classList.contains(sel.slice(1));
            return false;
        };
        for (const c of this.children) {
            if (match(c)) return c;
            const nested = c.querySelector(sel);
            if (nested) return nested;
        }
        return null;
    }
    querySelectorAll(): FakeElement[] {
        return [];
    }
    matches(sel: string): boolean {
        return sel.startsWith(".") ? this.classList.contains(sel.slice(1)) : false;
    }
    closest(): FakeElement | null {
        return null;
    }
    getBoundingClientRect(): { width: number; top: number; bottom: number } {
        return { width: 0, top: 0, bottom: 0 };
    }
}

type Listener = (e: unknown) => void;
const docListeners = new Map<string, Set<Listener>>();
const winListeners = new Map<string, Set<Listener>>();

function addListener(map: Map<string, Set<Listener>>, type: string, fn: Listener): void {
    let set = map.get(type);
    if (!set) {
        set = new Set();
        map.set(type, set);
    }
    set.add(fn);
}

function dispatchDoc(type: string, detail?: unknown): boolean {
    let prevented = false;
    const evt = {
        type,
        detail,
        preventDefault() {
            prevented = true;
        },
        get defaultPrevented() {
            return prevented;
        },
    };
    for (const fn of docListeners.get(type) ?? []) fn(evt);
    return !prevented;
}

const modal = new FakeElement("div");
modal.id = "book-modal";
modal.classList.add("modal-overlay");
const modalContent = new FakeElement("div");
modalContent.classList.add("modal-content");
const modalBody = new FakeElement("div");
modalBody.id = "modal-body";
modalContent.append(modalBody);
modal.append(modalContent);

const docBody = new FakeElement("body");
docBody.append(modal);

const loc = {
    href: "https://books.example/me/following?page=1#book/137b9c2d-e920-4c1a-adbc-297aea4aad57",
    pathname: "/me/following",
    search: "?page=1",
    hash: "#book/137b9c2d-e920-4c1a-adbc-297aea4aad57",
};

type AjaxCall = { method: string; url: string; opts: Record<string, unknown> };
const ajaxCalls: AjaxCall[] = [];
let ajaxImpl: (method: string, url: string, opts: Record<string, unknown>) => Promise<void> = async () => {};

const g = globalThis as Record<string, unknown>;
const prevGlobals: Record<string, unknown> = {};
for (const k of [
    "document",
    "window",
    "location",
    "history",
    "matchMedia",
    "MutationObserver",
    "ResizeObserver",
    "isSecureContext",
    "CSS",
    "htmx",
    "fetch",
    "Element",
    "HTMLElement",
]) {
    prevGlobals[k] = g[k];
}

g["Element"] = FakeElement;
g["HTMLElement"] = FakeElement;
g["isSecureContext"] = false;
g["CSS"] = { escape: (s: string) => s };
g["matchMedia"] = () => ({ matches: false, addEventListener: () => {} });
g["MutationObserver"] = class {
    observe(): void {}
    disconnect(): void {}
};
g["ResizeObserver"] = class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
};
g["location"] = loc;
g["history"] = {
    state: null,
    replaceState: () => {},
    pushState: () => {},
    back: () => {},
};
g["document"] = {
    title: "CalibreFast",
    body: docBody,
    documentElement: docBody,
    visibilityState: "visible",
    getElementById: (id: string) => (id === "book-modal" ? modal : id === "modal-body" ? modalBody : null),
    querySelector: () => null,
    querySelectorAll: () => [],
    createElement: (tag: string) => new FakeElement(tag),
    createElementNS: (_ns: string, tag: string) => new FakeElement(tag),
    addEventListener: (type: string, fn: Listener) => addListener(docListeners, type, fn),
    dispatchEvent: (e: { type?: string; detail?: unknown }) => dispatchDoc(e.type ?? "", e.detail),
};
const fakeFetch = async () => new Response("", { status: 200 });
g["fetch"] = fakeFetch;
g["window"] = {
    location: loc,
    history: g["history"],
    matchMedia: g["matchMedia"],
    fetch: fakeFetch,
    addEventListener: (type: string, fn: Listener) => addListener(winListeners, type, fn),
};
g["htmx"] = {
    registerExtension: () => {},
    process: () => {},
    ajax: (method: string, url: string, opts: Record<string, unknown>) => {
        ajaxCalls.push({ method, url, opts });
        return ajaxImpl(method, url, opts);
    },
};

const modalMod = await import("../web/modal.ts");
const { stopBookSync } = await import("../web/book-sync.ts");

afterAll(() => {
    stopBookSync();
    for (const [k, v] of Object.entries(prevGlobals)) {
        if (v === undefined) delete g[k];
        else g[k] = v;
    }
});

describe("modal deep-link startup and loading lifecycle", () => {
    test("loadBook() before setupModal() attaches HTMX listeners so fast responses are not overwritten by the throbber", async () => {
        const uuid = "137b9c2d-e920-4c1a-adbc-297aea4aad57";
        ajaxCalls.length = 0;

        // Simulate a fast (<100ms) HTMX swap completing before the grid has called setupModal().
        ajaxImpl = async (_method, url) => {
            const ctx = {
                target: modalBody,
                status: "swapped",
                request: { action: url },
                response: { status: 200 },
            };
            expect(dispatchDoc("htmx:before:swap", { ctx })).toBe(true);
            const page = new FakeElement("div");
            page.classList.add("book-page");
            modalBody.replaceChildren(page);
            dispatchDoc("htmx:finally:request", { ctx });
        };

        // Deep-link path (app-htmx.ts / discover.ts): loadBook runs before setupModal.
        modalMod.loadBook(uuid);
        await new Promise((r) => setTimeout(r, 15));

        expect(ajaxCalls.length).toBe(1);
        expect(modal.classList.contains("open")).toBe(true);
        expect(modal.classList.contains("pending")).toBe(false);
        expect(modalBody.getAttribute("aria-busy")).toBeNull();
        expect(modalBody.querySelector(":scope > .book-page")).not.toBeNull();

        // Wait past LOADING_DELAY_MS (100ms): the throbber timer must have been cancelled.
        await new Promise((r) => setTimeout(r, 130));
        expect(modalBody.querySelector(":scope > .book-page")).not.toBeNull();
        expect(modalBody.querySelector(".modal-loading")).toBeNull();

        // When the grid finishes loading later and calls setupModal(), it must not double-load.
        modalMod.setupModal();
        expect(ajaxCalls.length).toBe(1);
    });

    test("settled htmx.ajax without bubbling htmx:finally:request still clears loading state", async () => {
        const uuid = "detached-source-book";
        ajaxCalls.length = 0;

        // Simulate HTMX swapping the book into #modal-body, but htmx:finally:request
        // never reaching document (e.g. source card was detached while in flight).
        ajaxImpl = async () => {
            const page = new FakeElement("div");
            page.classList.add("book-page");
            modalBody.replaceChildren(page);
        };

        modalMod.loadBook(uuid);
        await new Promise((r) => setTimeout(r, 15));

        expect(modal.classList.contains("pending")).toBe(false);
        expect(modalBody.getAttribute("aria-busy")).toBeNull();
        expect(modalBody.querySelector(":scope > .book-page")).not.toBeNull();

        // Wait past LOADING_DELAY_MS (100ms) to confirm the throbber does not overwrite the book.
        await new Promise((r) => setTimeout(r, 130));
        expect(modalBody.querySelector(":scope > .book-page")).not.toBeNull();
        expect(modalBody.querySelector(".modal-loading")).toBeNull();
    });

    test("hashUuid decodes percent-encoded #book/ hashes", () => {
        loc.hash = "#book/series%3AThe%20Culture";
        expect(modalMod.hashUuid()).toBe("series:The Culture");
        loc.hash = "#other";
        expect(modalMod.hashUuid()).toBeNull();
    });
});
