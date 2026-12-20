import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";

type Listener = (e: unknown) => void;

class FakeElement {
    id = "";
    className = "";
    type = "";
    method = "";
    disabled = false;
    checked = false;
    open = false;
    parentElement: FakeElement | null = null;
    childNodes: (FakeElement | string)[] = [];
    attrs = new Map<string, string>();
    listeners = new Map<string, Set<Listener>>();
    isBody = false;
    rect = { left: 100, right: 500, top: 100, bottom: 400 };

    constructor(public tagName: string) {}

    get children(): FakeElement[] {
        return this.childNodes.filter((n): n is FakeElement => typeof n !== "string");
    }

    get isConnected(): boolean {
        return this.isBody || (this.parentElement?.isConnected ?? false);
    }

    get textContent(): string {
        return this.childNodes.map((c) => (typeof c === "string" ? c : c.textContent)).join("");
    }

    setAttribute(k: string, v: string): void {
        this.attrs.set(k, v);
        if (k === "id") this.id = v;
        if (k === "class") this.className = v;
    }

    getAttribute(k: string): string | null {
        if (k === "id" && this.id) return this.id;
        return this.attrs.get(k) ?? null;
    }

    addEventListener(type: string, fn: Listener): void {
        let set = this.listeners.get(type);
        if (!set) {
            set = new Set();
            this.listeners.set(type, set);
        }
        set.add(fn);
    }

    dispatch(type: string, event: Record<string, unknown> = {}): { defaultPrevented: boolean } {
        let defaultPrevented = false;
        const evt = {
            type,
            target: this,
            preventDefault() {
                defaultPrevented = true;
            },
            get defaultPrevented() {
                return defaultPrevented;
            },
            ...event,
        };
        for (const fn of this.listeners.get(type) ?? []) fn(evt);
        return { defaultPrevented };
    }

    append(...nodes: (FakeElement | string)[]): void {
        for (const n of nodes) {
            if (typeof n === "string") {
                this.childNodes.push(n);
            } else {
                n.remove();
                n.parentElement = this;
                this.childNodes.push(n);
            }
        }
    }

    remove(): void {
        const p = this.parentElement;
        if (p) p.childNodes = p.childNodes.filter((c) => c !== this);
        this.parentElement = null;
    }

    focus(): void {
        activeElement = this;
    }

    showModal(): void {
        this.open = true;
        // Browsers move focus into the dialog when showModal() is called.
        activeElement = this;
    }

    close(): void {
        if (!this.open) return;
        this.open = false;
        this.dispatch("close");
    }

    getBoundingClientRect(): { left: number; right: number; top: number; bottom: number } {
        return this.rect;
    }
}

/** Submit a <form method="dialog"> the way the browser does: fire submit, then close dialog unless prevented. */
function submitDialogForm(dialog: FakeElement, form: FakeElement): boolean {
    const res = form.dispatch("submit");
    if (!res.defaultPrevented && form.method === "dialog") {
        dialog.close();
    }
    return !res.defaultPrevented;
}

const body = new FakeElement("body");
body.isBody = true;
let activeElement: FakeElement | null = null;

const g = globalThis as Record<string, unknown>;
const prevGlobals: Record<string, unknown> = {};
for (const k of ["document", "HTMLElement"]) {
    prevGlobals[k] = g[k];
}

let dialogMod: typeof import("../web/dialog.ts");

beforeAll(async () => {
    g["HTMLElement"] = FakeElement;
    g["document"] = {
        body,
        get activeElement() {
            return activeElement;
        },
        createElement: (tag: string) => new FakeElement(tag),
    };
    dialogMod = await import("../web/dialog.ts");
});

afterEach(() => {
    for (const child of [...body.children]) child.remove();
    activeElement = null;
});

afterAll(() => {
    for (const [k, v] of Object.entries(prevGlobals)) {
        if (v === undefined) delete g[k];
        else g[k] = v;
    }
});

describe("openDialog", () => {
    test("builds accessible dialog structure, opens modal, and focuses first enabled action", () => {
        const trigger = new FakeElement("button");
        body.append(trigger);
        trigger.focus();

        const cancel = new FakeElement("button");
        const save = new FakeElement("button");
        const note = new FakeElement("p");
        note.append("Details here.");

        const handle = dialogMod.openDialog({
            title: "Edit item",
            body: [note as unknown as Node],
            actions: [cancel as unknown as HTMLElement, save as unknown as HTMLElement],
            danger: true,
            className: "custom-dialog",
        });

        const dlg = handle.dialog as unknown as FakeElement;
        const form = handle.form as unknown as FakeElement;
        const title = handle.titleEl as unknown as FakeElement;
        const actions = handle.actionsEl as unknown as FakeElement;

        expect(dlg.open).toBe(true);
        expect(dlg.parentElement).toBe(body);
        expect(dlg.className).toBe("dialog dialog--danger custom-dialog");
        expect(title.tagName).toBe("h2");
        expect(title.id).toMatch(/^dialog-title-[0-9a-f]{8}$/);
        expect(title.textContent).toBe("Edit item");
        expect(dlg.getAttribute("aria-labelledby")).toBe(title.id);
        expect(form.method).toBe("dialog");
        expect(form.children).toEqual([title, note, actions]);
        expect(actions.className).toBe("dialog-actions");
        expect(actions.children).toEqual([cancel, save]);
        expect(activeElement).toBe(cancel);

        dlg.close();
        expect(dlg.parentElement).toBeNull();
        expect(activeElement).toBe(trigger);
    });

    test("supports array title, initialFocus, and explicit returnFocus", () => {
        const trigger = new FakeElement("button");
        const other = new FakeElement("button");
        body.append(trigger, other);
        trigger.focus();

        const span = new FakeElement("span");
        span.append("Dune");
        const cancel = new FakeElement("button");
        const go = new FakeElement("button");

        const { dialog, titleEl } = dialogMod.openDialog({
            title: ["Delete ", span as unknown as Node, "?"],
            body: [],
            actions: [cancel as unknown as HTMLElement, go as unknown as HTMLElement],
            initialFocus: go as unknown as HTMLElement,
            returnFocus: other as unknown as HTMLElement,
        });

        expect((titleEl as unknown as FakeElement).textContent).toBe("Delete Dune?");
        expect(activeElement).toBe(go);

        (dialog as unknown as FakeElement).close();
        expect(activeElement).toBe(other);
    });

    test("skips focus restoration when returnFocus is null or opener is disconnected", () => {
        const trigger = new FakeElement("button");
        body.append(trigger);
        trigger.focus();

        const btn = new FakeElement("button");
        const { dialog } = dialogMod.openDialog({
            title: "Notice",
            body: [],
            actions: [btn as unknown as HTMLElement],
            returnFocus: null,
        });
        (dialog as unknown as FakeElement).close();
        expect(activeElement).toBe(btn);

        trigger.focus();
        const { dialog: dialog2 } = dialogMod.openDialog({
            title: "Notice 2",
            body: [],
            actions: [btn as unknown as HTMLElement],
        });
        trigger.remove();
        (dialog2 as unknown as FakeElement).close();
        expect(activeElement).toBe(btn);
    });

    test("closes on backdrop click by default and respects backdropClose: false", () => {
        const btn = new FakeElement("button");
        const { dialog } = dialogMod.openDialog({
            title: "Backdrop default",
            body: [],
            actions: [btn as unknown as HTMLElement],
        });
        const dlg = dialog as unknown as FakeElement;

        // Click inside dialog bounds does not close.
        dlg.dispatch("click", { target: dlg, clientX: 200, clientY: 200 });
        expect(dlg.open).toBe(true);

        // Click outside dialog bounds closes.
        dlg.dispatch("click", { target: dlg, clientX: 10, clientY: 10 });
        expect(dlg.open).toBe(false);

        // backdropClose: false keeps dialog open on outside click.
        const { dialog: dialog2 } = dialogMod.openDialog({
            title: "No backdrop close",
            body: [],
            actions: [btn as unknown as HTMLElement],
            backdropClose: false,
        });
        const dlg2 = dialog2 as unknown as FakeElement;
        dlg2.dispatch("click", { target: dlg2, clientX: 10, clientY: 10 });
        expect(dlg2.open).toBe(true);
        dlg2.close();
    });

    test("wires onSubmit and onClose callbacks", () => {
        let submitted = false;
        let closed = false;
        const go = new FakeElement("button");

        const { dialog, form } = dialogMod.openDialog({
            title: "Save",
            body: [],
            actions: [go as unknown as HTMLElement],
            onSubmit: (_e, d) => {
                submitted = d === dialog;
            },
            onClose: () => {
                closed = true;
            },
        });

        submitDialogForm(dialog as unknown as FakeElement, form as unknown as FakeElement);
        expect(submitted).toBe(true);
        expect(closed).toBe(true);
    });
});

describe("confirmDialog", () => {
    test("splits multi-paragraph string body, focuses confirm by default, and resolves true on submit", async () => {
        const promise = dialogMod.confirmDialog({
            title: "Publish changes?",
            body: "First paragraph.\n\nSecond paragraph.",
            confirmLabel: "Publish",
        });

        const dlg = body.children[0]!;
        const form = dlg.children[0]!;
        const paragraphs = form.children.filter((c) => c.tagName === "p");
        const actions = form.children[form.children.length - 1]!;
        const [cancel, go] = actions.children;

        expect(dlg.className).toBe("dialog");
        expect(paragraphs.map((p) => p.textContent)).toEqual(["First paragraph.", "Second paragraph."]);
        expect(cancel!.textContent).toBe("Cancel");
        expect(go!.textContent).toBe("Publish");
        expect(go!.className).toBe("btn-standard btn-primary");
        expect(activeElement).toBe(go);

        submitDialogForm(dlg, form);
        expect(await promise).toBe(true);
        expect(body.children.length).toBe(0);
    });

    test("danger mode uses dialog--danger, btn-danger, focuses cancel, and resolves false on cancel", async () => {
        const promise = dialogMod.confirmDialog({
            title: "Delete 3 books?",
            body: "This cannot be undone.",
            confirmLabel: "Delete",
            cancelLabel: "Keep",
            danger: true,
        });

        const dlg = body.children[0]!;
        const form = dlg.children[0]!;
        const actions = form.children[form.children.length - 1]!;
        const [cancel, go] = actions.children;

        expect(dlg.className).toBe("dialog dialog--danger");
        expect(cancel!.textContent).toBe("Keep");
        expect(go!.className).toBe("btn-standard btn-danger");
        expect(activeElement).toBe(cancel);

        cancel!.dispatch("click");
        expect(await promise).toBe(false);
    });

    test("resolves false when dismissed without clicking a button", async () => {
        const promise = dialogMod.confirmDialog({
            title: "Dismiss me",
            body: "Press Escape.",
            confirmLabel: "OK",
        });

        const dlg = body.children[0]!;
        dlg.close();
        expect(await promise).toBe(false);
    });
});

describe("confirmCheckDialog", () => {
    test("required checkbox disables confirm button until checked and resolves { confirmed, checked }", async () => {
        const promise = dialogMod.confirmCheckDialog({
            title: "Import this data into your account?",
            body: "2 parts will be added.",
            confirmLabel: "Import",
            checkbox: {
                label: "I understand",
                required: true,
                className: "move-choice",
            },
        });

        const dlg = body.children[0]!;
        const form = dlg.children[0]!;
        const label = form.children.find((c) => c.tagName === "label")!;
        const box = label.children[0]!;
        const actions = form.children[form.children.length - 1]!;
        const [cancel, go] = actions.children;

        expect(label.className).toBe("move-choice");
        expect(label.textContent).toBe("I understand");
        expect(box.type).toBe("checkbox");
        expect(box.checked).toBe(false);
        expect(go!.disabled).toBe(true);
        expect(activeElement).toBe(cancel);

        // Attempting to submit while unchecked is prevented.
        expect(submitDialogForm(dlg, form)).toBe(false);
        expect(dlg.open).toBe(true);

        // Checking enables confirm; unchecking disables again.
        box.checked = true;
        box.dispatch("change");
        expect(go!.disabled).toBe(false);

        box.checked = false;
        box.dispatch("change");
        expect(go!.disabled).toBe(true);

        box.checked = true;
        box.dispatch("change");
        expect(submitDialogForm(dlg, form)).toBe(true);
        expect(await promise).toEqual({ confirmed: true, checked: true });
    });

    test("optional checkbox starts enabled and resolves checked state on cancel and submit", async () => {
        const p1 = dialogMod.confirmCheckDialog({
            title: "Remove tag?",
            body: "Removes it from selected books.",
            confirmLabel: "Remove",
            checkbox: { label: "Also hide tag", checked: true },
        });

        const dlg1 = body.children[0]!;
        const form1 = dlg1.children[0]!;
        const actions1 = form1.children[form1.children.length - 1]!;
        const [cancel1, go1] = actions1.children;

        expect(go1!.disabled).toBe(false);
        expect(activeElement).toBe(go1);
        cancel1!.dispatch("click");
        expect(await p1).toEqual({ confirmed: false, checked: true });

        const p2 = dialogMod.confirmCheckDialog({
            title: "Remove tag?",
            body: "Removes it from selected books.",
            confirmLabel: "Remove",
            checkbox: { label: "Also hide tag" },
        });

        const dlg2 = body.children[0]!;
        const form2 = dlg2.children[0]!;
        submitDialogForm(dlg2, form2);
        expect(await p2).toEqual({ confirmed: true, checked: false });
    });
});
