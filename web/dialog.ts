// Shared, Trusted-Types-safe modal <dialog> helpers built on web/dom.ts.

import { closeOnBackdropClick, el, randomHex } from "./dom.js";

export interface OpenDialogOptions {
    title: string | (Node | string)[];
    body: (Node | string)[];
    actions: HTMLElement[];
    danger?: boolean;
    className?: string;
    /** Element to focus on open (defaults to first focusable button in actions). */
    initialFocus?: HTMLElement;
    /** Close on backdrop click (default true). */
    backdropClose?: boolean;
    /** Return focus here on close (defaults to document.activeElement at open time). */
    returnFocus?: HTMLElement | null;
    onSubmit?: (e: SubmitEvent, dialog: HTMLDialogElement) => void;
    onClose?: () => void;
}

export interface DialogHandle {
    dialog: HTMLDialogElement;
    form: HTMLFormElement;
    titleEl: HTMLHeadingElement;
    actionsEl: HTMLDivElement;
}

export interface ConfirmOptions {
    title: string | (Node | string)[];
    body: string | (Node | string)[];
    confirmLabel: string;
    cancelLabel?: string;
    danger?: boolean;
    className?: string;
    defaultFocus?: "cancel" | "confirm";
    returnFocus?: HTMLElement | null;
}

export interface ConfirmCheckOptions extends ConfirmOptions {
    checkbox: {
        label: string;
        checked?: boolean;
        /** If true, the confirm button is disabled until checked (e.g. account-move.ts). */
        required?: boolean;
        className?: string;
    };
}

/** Wrap a plain string body into one or more <p> elements (splitting on blank lines). */
function normalizeBody(body: string | (Node | string)[]): (Node | string)[] {
    if (typeof body !== "string") return body;
    const paragraphs = body.split("\n\n").filter((p) => p.length > 0);
    return (paragraphs.length > 0 ? paragraphs : [body]).map((p) => el("p", {}, p));
}

/**
 * Open a modal <dialog> with a labelled heading, body nodes, and action buttons.
 * Removes itself from the DOM and restores focus when closed.
 */
export function openDialog(opts: OpenDialogOptions): DialogHandle {
    const back =
        opts.returnFocus !== undefined
            ? opts.returnFocus
            : document.activeElement instanceof HTMLElement
              ? document.activeElement
              : null;

    const titleId = `dialog-title-${randomHex(4)}`;
    const titleChildren = typeof opts.title === "string" ? [opts.title] : opts.title;
    const titleEl = el("h2", { id: titleId }, ...titleChildren);
    const actionsEl = el("div", { className: "dialog-actions" }, ...opts.actions);
    const form = el("form", { method: "dialog" }, titleEl, ...opts.body, actionsEl);

    const classes = ["dialog"];
    if (opts.danger) classes.push("dialog--danger");
    if (opts.className) classes.push(opts.className);
    const dialog = el("dialog", { className: classes.join(" ") }, form);
    dialog.setAttribute("aria-labelledby", titleId);

    if (opts.backdropClose !== false) closeOnBackdropClick(dialog);
    if (opts.onSubmit) {
        const onSubmit = opts.onSubmit;
        form.addEventListener("submit", (e) => onSubmit(e, dialog));
    }

    dialog.addEventListener("close", () => {
        dialog.remove();
        opts.onClose?.();
        if (back?.isConnected) back.focus();
    });

    document.body.append(dialog);
    dialog.showModal();

    const defaultFocus =
        opts.actions.find((a) => !("disabled" in a && (a as HTMLButtonElement).disabled)) ?? opts.actions[0];
    (opts.initialFocus ?? defaultFocus)?.focus();

    return { dialog, form, titleEl, actionsEl };
}

/** Show a modal confirm dialog and resolve with true on submit or false on cancel/dismiss. */
export function confirmDialog(opts: ConfirmOptions): Promise<boolean> {
    return new Promise((resolve) => {
        const danger = opts.danger ?? false;
        const cancelLabel = opts.cancelLabel ?? "Cancel";
        const defaultFocus = opts.defaultFocus ?? (danger ? "cancel" : "confirm");

        const cancel = el("button", { type: "button", className: "btn-standard" }, cancelLabel);
        const go = el(
            "button",
            { type: "submit", className: `btn-standard ${danger ? "btn-danger" : "btn-primary"}` },
            opts.confirmLabel,
        );

        let confirmed = false;
        const { dialog } = openDialog({
            title: opts.title,
            body: normalizeBody(opts.body),
            actions: [cancel, go],
            danger,
            className: opts.className,
            initialFocus: defaultFocus === "cancel" ? cancel : go,
            returnFocus: opts.returnFocus,
            onSubmit: () => {
                confirmed = true;
            },
            onClose: () => resolve(confirmed),
        });
        cancel.addEventListener("click", () => dialog.close());
    });
}

/**
 * Show a modal confirm dialog with an opt-in or required checkbox.
 * Resolves with `{ confirmed, checked }` when closed.
 */
export function confirmCheckDialog(opts: ConfirmCheckOptions): Promise<{ confirmed: boolean; checked: boolean }> {
    return new Promise((resolve) => {
        const danger = opts.danger ?? false;
        const cancelLabel = opts.cancelLabel ?? "Cancel";

        const box = el("input", { type: "checkbox", checked: opts.checkbox.checked ?? false });
        const labelProps = opts.checkbox.className ? { className: opts.checkbox.className } : {};
        const label = el("label", labelProps, box, opts.checkbox.label);

        const cancel = el("button", { type: "button", className: "btn-standard" }, cancelLabel);
        const go = el(
            "button",
            { type: "submit", className: `btn-standard ${danger ? "btn-danger" : "btn-primary"}` },
            opts.confirmLabel,
        );

        if (opts.checkbox.required) {
            go.disabled = !box.checked;
            box.addEventListener("change", () => {
                go.disabled = !box.checked;
            });
        }

        const defaultFocus = opts.defaultFocus ?? (danger || go.disabled ? "cancel" : "confirm");
        let confirmed = false;
        const { dialog } = openDialog({
            title: opts.title,
            body: [...normalizeBody(opts.body), label],
            actions: [cancel, go],
            danger,
            className: opts.className,
            initialFocus: defaultFocus === "cancel" ? cancel : go,
            returnFocus: opts.returnFocus,
            onSubmit: (e) => {
                if (opts.checkbox.required && !box.checked) {
                    e.preventDefault();
                    return;
                }
                confirmed = true;
            },
            onClose: () => resolve({ confirmed, checked: box.checked }),
        });
        cancel.addEventListener("click", () => dialog.close());
    });
}
