import { afterEach, beforeAll, describe, expect, test } from "bun:test";

/**
 * A minimal DOM for web/anchored-note.ts (the pattern of modal.test.ts):
 * elements with classes, children, attributes, inline style and a layout
 * box the test sets; document and window with listeners and a 1000×800
 * viewport.
 */
type Listener = (e: unknown) => void;
type Box = { top: number; left: number; width: number; height: number } | null;

class FakeElement {
    className = "";
    type = "";
    title = "";
    parentElement: FakeElement | null = null;
    children: FakeElement[] = [];
    text = "";
    attrs = new Map<string, string>();
    props = new Map<string, string>();
    style = {
        setProperty: (k: string, v: string) => void this.props.set(k, v),
        removeProperty: (k: string) => void this.props.delete(k),
    };
    listeners = new Map<string, Set<Listener>>();
    box: Box = null;
    offsetWidth = 200;
    offsetHeight = 40;
    isBody = false;

    constructor(public tagName: string) {}

    get classList() {
        const set = () => new Set(this.className.split(/\s+/).filter(Boolean));
        return {
            contains: (c: string) => set().has(c),
            toggle: (c: string, force?: boolean) => {
                const s = set();
                const on = force ?? !s.has(c);
                if (on) s.add(c);
                else s.delete(c);
                this.className = [...s].join(" ");
                return on;
            },
        };
    }
    get textContent(): string {
        return this.text + this.children.map((c) => c.textContent).join("");
    }
    get isConnected(): boolean {
        return this.isBody || (this.parentElement?.isConnected ?? false);
    }
    get firstElementChild(): FakeElement | null {
        return this.children[0] ?? null;
    }
    setAttribute(k: string, v: string): void {
        this.attrs.set(k, v);
    }
    getAttribute(k: string): string | null {
        return this.attrs.get(k) ?? null;
    }
    addEventListener(type: string, fn: Listener): void {
        if (!this.listeners.has(type)) this.listeners.set(type, new Set());
        this.listeners.get(type)!.add(fn);
    }
    fire(type: string): void {
        let stopped = false;
        const ev = { type, target: this, stopPropagation: () => (stopped = true) };
        for (let cur: FakeElement | null = this; cur && !stopped; cur = cur.parentElement) {
            for (const fn of cur.listeners.get(type) ?? []) fn(ev);
        }
    }
    append(...nodes: (FakeElement | string)[]): void {
        for (const n of nodes) {
            if (typeof n === "string") this.text += n;
            else {
                n.remove();
                n.parentElement = this;
                this.children.push(n);
            }
        }
    }
    replaceChildren(...nodes: (FakeElement | string)[]): void {
        for (const c of this.children) c.parentElement = null;
        this.children = [];
        this.text = "";
        this.append(...nodes);
    }
    remove(): void {
        const p = this.parentElement;
        if (p) p.children = p.children.filter((c) => c !== this);
        this.parentElement = null;
    }
    contains(e: FakeElement): boolean {
        for (let n: FakeElement | null = e; n; n = n.parentElement) if (n === this) return true;
        return false;
    }
    getClientRects(): unknown[] {
        return this.box ? [this.box] : [];
    }
    getBoundingClientRect() {
        const b = this.box ?? { top: 0, left: 0, width: 0, height: 0 };
        return { ...b, right: b.left + b.width, bottom: b.top + b.height };
    }
}

const body = new FakeElement("body");
body.isBody = true;
let popup: FakeElement | null = null;
const docListeners = new Map<string, Set<Listener>>();
const winListeners = new Map<string, Set<Listener>>();
const add = (m: Map<string, Set<Listener>>) => (type: string, fn: Listener) => {
    if (!m.has(type)) m.set(type, new Set());
    m.get(type)!.add(fn);
};
const del = (m: Map<string, Set<Listener>>) => (type: string, fn: Listener) => void m.get(type)?.delete(fn);

const frames: (() => void)[] = [];
/** The page scrolls: the scroll listeners, then the next frame. */
function scroll(): void {
    for (const fn of winListeners.get("scroll") ?? []) fn({});
    for (const fn of frames.splice(0)) fn();
}

let note: typeof import("../web/anchored-note.ts");

beforeAll(async () => {
    Object.assign(globalThis, {
        document: {
            body,
            createElement: (tag: string) => new FakeElement(tag),
            querySelector: (sel: string) => (sel === ".modal-overlay.open" ? popup : null),
            querySelectorAll: (sel: string) => (sel.includes(".modal-overlay.open") && popup ? [popup] : []),
            addEventListener: add(docListeners),
            removeEventListener: del(docListeners),
        },
        window: { innerWidth: 1000, innerHeight: 800, addEventListener: add(winListeners), removeEventListener: del(winListeners) },
        requestAnimationFrame: (fn: () => void) => frames.push(fn),
        cancelAnimationFrame: () => {},
    });
    note = await import("../web/anchored-note.ts");
});

afterEach(() => {
    note.dismissNote();
    popup = null;
});

function button(box: Box): FakeElement {
    const b = new FakeElement("button");
    b.box = box;
    body.append(b);
    return b;
}

const liveRegion = () => body.children.find((c) => c.getAttribute("aria-live") === "polite");
const shown = () => note.currentNote() as unknown as FakeElement | null;

describe("anchored note", () => {
    test("sits just above a control that's on screen", () => {
        const b = button({ top: 300, left: 400, width: 34, height: 34 });
        note.showAnchoredNote("Couldn't add “Dune” to favorites: no.", { anchor: b as unknown as Element });
        const n = shown()!;
        expect(n.classList.contains("anchored-note")).toBe(true);
        expect(n.classList.contains("is-toast")).toBe(false);
        // centred on the button (417), 200 wide; 8px above its top
        expect(n.props.get("left")).toBe("317px");
        expect(n.props.get("top")).toBe(`${300 - 8 - 40}px`);
    });

    test("goes below a control at the top of the window, and stays inside it", () => {
        expect(note.placeNear({ top: 10, bottom: 44, left: 980, right: 1000 }, 200, 40, 1000, 800)).toEqual({ left: 792, top: 52 });
        expect(note.placeNear({ top: 100, bottom: 134, left: 0, right: 20 }, 200, 40, 1000, 800)).toEqual({ left: 8, top: 52 });
    });

    test("a function anchor is looked up again (a repaint replaced the button)", () => {
        let current = button({ top: 300, left: 400, width: 34, height: 34 });
        note.showAnchoredNote("first", { anchor: () => current as unknown as Element });
        expect(shown()!.classList.contains("is-toast")).toBe(false);
        current.remove();
        current = button({ top: 500, left: 100, width: 34, height: 34 });
        scroll();
        expect(shown()!.props.get("top")).toBe(`${500 - 8 - 40}px`);
    });

    test("is a toast in the corner without a control on screen", () => {
        const cases: (() => unknown)[] = [
            () => null, // no control: a change made in a popup closed since
            () => new FakeElement("button"), // not in the page (the virtual grid dropped the card)
            () => button(null), // not laid out
            () => button({ top: 2000, left: 400, width: 34, height: 34 }), // scrolled away
            () => {
                popup = new FakeElement("div");
                body.append(popup);
                return button({ top: 300, left: 400, width: 34, height: 34 }); // behind the book popup
            },
        ];
        for (const anchor of cases) {
            note.showAnchoredNote("Couldn't set a book to Saved: no.", { anchor: anchor() as Element | null });
            const n = shown()!;
            expect(n.classList.contains("is-toast")).toBe(true);
            expect(n.props.has("left")).toBe(false);
            expect(n.props.has("top")).toBe(false);
            note.dismissNote();
            popup = null;
        }
    });

    test("turns into a toast when its control scrolls away, and back", () => {
        const b = button({ top: 300, left: 400, width: 34, height: 34 });
        note.showAnchoredNote("x", { anchor: b as unknown as Element });
        b.box = { top: -100, left: 400, width: 34, height: 34 };
        scroll();
        expect(shown()!.classList.contains("is-toast")).toBe(true);
        b.box = { top: 300, left: 400, width: 34, height: 34 };
        scroll();
        expect(shown()!.classList.contains("is-toast")).toBe(false);
    });

    test("tells screen readers through one shared live region", () => {
        note.showAnchoredNote("Couldn't add “Dune” to favorites: no.");
        note.dismissNote();
        note.showAnchoredNote("Couldn't set “Emma” to Saved: no.");
        const regions = body.children.filter((c) => c.getAttribute("aria-live") === "polite");
        expect(regions.length).toBe(1);
        expect(regions[0]!.getAttribute("role")).toBe("status");
        expect(regions[0]!.classList.contains("sr-only")).toBe(true);
        expect(liveRegion()!.textContent).toBe("Couldn't set “Emma” to Saved: no.");
    });

    test("a second message joins the note showing", () => {
        note.showAnchoredNote("one");
        const first = shown();
        note.showAnchoredNote("two");
        expect(shown()).toBe(first);
        expect(shown()!.textContent).toContain("one");
        expect(shown()!.textContent).toContain("two");
        expect(body.children.filter((c) => c.classList.contains("anchored-note")).length).toBe(1);
    });

    test("a click or tap dismisses it", () => {
        note.showAnchoredNote("x");
        const n = shown()!;
        n.fire("click");
        expect(shown()).toBeNull();
        expect(n.isConnected).toBe(false);
        expect(winListeners.get("scroll")?.size ?? 0).toBe(0);
    });

    test("Escape dismisses it, and only it", () => {
        note.showAnchoredNote("x");
        let stopped = false;
        let prevented = false;
        for (const fn of [...(docListeners.get("keydown") ?? [])])
            fn({ key: "Escape", preventDefault: () => (prevented = true), stopPropagation: () => (stopped = true) });
        expect(shown()).toBeNull();
        expect(stopped && prevented).toBe(true);
        expect(docListeners.get("keydown")?.size ?? 0).toBe(0);
    });

    test("goes by itself, but not while pointed at", async () => {
        note.showAnchoredNote("x", { ms: 20 });
        const n = shown()!;
        n.fire("pointerenter");
        await Bun.sleep(40);
        expect(shown()).toBe(n);
        n.fire("pointerleave");
        await Bun.sleep(40);
        expect(shown()).toBeNull();
    });

    test("defaults to error tone and switches tone classes", () => {
        note.showAnchoredNote("oops");
        const n = shown()!;
        expect(n.classList.contains("anchored-note--error")).toBe(true);
        expect(n.classList.contains("anchored-note--notice")).toBe(false);
        expect(n.classList.contains("anchored-note--info")).toBe(false);

        note.showAnchoredNote("saved", { tone: "notice" });
        expect(n.classList.contains("anchored-note--error")).toBe(false);
        expect(n.classList.contains("anchored-note--notice")).toBe(true);
        expect(n.classList.contains("anchored-note--info")).toBe(false);

        note.showAnchoredNote("heads up", { tone: "info" });
        expect(n.classList.contains("anchored-note--error")).toBe(false);
        expect(n.classList.contains("anchored-note--notice")).toBe(false);
        expect(n.classList.contains("anchored-note--info")).toBe(true);
    });

    test("replace clears previous lines instead of appending", () => {
        note.showAnchoredNote("first");
        note.showAnchoredNote("second", { replace: true });
        const n = shown()!;
        expect(n.textContent).not.toContain("first");
        expect(n.textContent).toContain("second");
    });

    test("action renders an inline button, replaces by default, and runs onClick + dismisses", () => {
        note.showAnchoredNote("earlier");
        let undone = 0;
        note.showAnchoredNote("Removed.", {
            tone: "notice",
            action: { label: "Undo", onClick: () => (undone += 1) },
        });
        const n = shown()!;
        expect(n.textContent).not.toContain("earlier");
        expect(n.textContent).toContain("Removed.");

        const linesDiv = n.children[0]!;
        const p = linesDiv.children[0]!;
        const btn = p.children.find((c) => c.classList.contains("anchored-note-action"));
        expect(btn).toBeDefined();
        expect(btn!.tagName).toBe("button");
        expect(btn!.type).toBe("button");
        expect(btn!.classList.contains("btn-link")).toBe(true);
        expect(btn!.textContent).toBe("Undo");

        btn!.fire("click");
        expect(undone).toBe(1);
        expect(shown()).toBeNull();
    });

    test("clicking the note background dismisses without running the action", () => {
        let undone = 0;
        note.showAnchoredNote("Removed.", {
            tone: "notice",
            action: { label: "Undo", onClick: () => (undone += 1) },
        });
        const n = shown()!;
        n.fire("click");
        expect(undone).toBe(0);
        expect(shown()).toBeNull();
    });

    test("action with replace: false keeps previous lines", () => {
        note.showAnchoredNote("first");
        note.showAnchoredNote("second", {
            replace: false,
            action: { label: "Undo", onClick: () => {} },
        });
        const n = shown()!;
        expect(n.textContent).toContain("first");
        expect(n.textContent).toContain("second");
    });
});
