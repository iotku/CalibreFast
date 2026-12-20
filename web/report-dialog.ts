/**
 * Report a problem with a book's copy (server/reports.go): the book page's
 * and popup's "Report a problem" button (book.html, [data-report-book]).
 * A small dialog asks what's wrong, in which file, and for a note. Sending
 * is optimistic: the dialog closes and a note by the button says it was
 * sent and where to follow it (anchored-note.ts, which screen readers hear
 * too); if the server refuses, the note goes and the dialog opens again
 * with what was entered and why. Signed out, the button goes to sign in
 * first.
 *
 * Everything here is built with DOM APIs: the title and formats come from
 * the book's metadata (hostile).
 */

import { api, closeOnBackdropClick, el, errorMessage } from "./dom.js";
import { dismissNote, showAnchoredNote } from "./anchored-note.js";
import { lastKnownUser } from "./local-keys.js";

/** What a report may say (reportReasons in server/reports.go), in order. */
const REASONS: [key: string, label: string][] = [
    ["scan", "Bad scan or OCR"],
    ["pages", "Missing or out-of-order pages"],
    ["formatting", "Broken formatting"],
    ["wrong", "Wrong book in the file"],
    ["cover", "Wrong or poor cover"],
    ["broken", "Won't open, or has DRM"],
    ["other", "Something else"],
];

interface Draft {
    reason: string;
    format: string;
    note: string;
}

let dialog: HTMLDialogElement | null = null;

function openDialog(uuid: string, title: string, formats: string[], draft: Draft | null, error: string, back: HTMLElement): void {
    dialog?.remove();
    const d = el("dialog", { className: "dialog report-dialog" });
    d.setAttribute("aria-labelledby", "report-dialog-title");
    const form = el("form", { method: "dialog" });
    const heading = el("h2", { id: "report-dialog-title" }, "Report a problem");
    const sub = el("p", { className: "auth-muted report-dialog-book" }, title);

    const reasons = el("fieldset", { className: "report-reasons" }, el("legend", {}, "What's wrong?"));
    for (const [key, label] of REASONS) {
        const input = el("input", { type: "radio", name: "reason", value: key, required: true });
        if (draft?.reason === key) input.checked = true;
        reasons.append(el("label", { className: "report-reason" }, input, label));
    }

    const format = el("select", { name: "format" });
    format.append(el("option", { value: "" }, "Every file"));
    for (const f of formats) {
        const opt = el("option", { value: f.toLowerCase() }, f.toUpperCase());
        if (draft?.format === f.toLowerCase()) opt.selected = true;
        format.append(opt);
    }
    const formatRow = el("label", { className: "report-field" }, "In which file", format);
    if (formats.length < 2) formatRow.hidden = true;

    const note = el("textarea", { name: "note", rows: 3, maxLength: 2000 });
    note.value = draft?.note ?? "";
    const noteRow = el("label", { className: "report-field" }, "Note for the editors", note);

    // A cover isn't in one file: the file question is off for that reason
    // (off, not hidden, so the dialog doesn't change size), and the note's
    // hint asks about the cover.
    const fitReason = (): void => {
        const cover = form.querySelector<HTMLInputElement>('input[name="reason"]:checked')?.value === "cover";
        format.disabled = cover;
        note.placeholder = cover ? "What's wrong with it, or where a better one is (optional)" : "Which pages, what you saw… (optional)";
    };
    reasons.addEventListener("change", fitReason);

    const errorLine = el("p", { className: "auth-error", role: "alert" }, error);
    errorLine.hidden = !error;

    const cancel = el("button", { type: "button", className: "btn-standard" }, "Cancel");
    const send = el("button", { type: "submit", className: "btn-standard btn-primary" }, "Send report");
    cancel.addEventListener("click", () => d.close());

    form.append(heading, sub, reasons, formatRow, noteRow, errorLine, el("div", { className: "dialog-actions" }, cancel, send));
    fitReason();
    d.append(form);
    form.addEventListener("submit", (e) => {
        e.preventDefault();
        const checked = form.querySelector<HTMLInputElement>('input[name="reason"]:checked');
        if (!checked) return;
        const sent: Draft = { reason: checked.value, format: checked.value === "cover" ? "" : format.value, note: note.value };
        d.close();
        showAnchoredNote("Report sent. Thank you: an editor will look at it. Your requests and reports, in your menu, shows what they decide.", { anchor: back });
        api("POST", `/api/books/${encodeURIComponent(uuid)}/reports`, sent).catch((err: unknown) => {
            // Put it back, with what was entered and why.
            dismissNote();
            openDialog(uuid, title, formats, sent, `Not sent: ${errorMessage(err)}`, back);
        });
    });
    d.addEventListener("close", () => {
        d.remove();
        if (dialog === d) dialog = null;
        if (back.isConnected) back.focus();
    });
    closeOnBackdropClick(d);
    document.body.append(d);
    dialog = d;
    d.showModal();
    (form.querySelector<HTMLInputElement>('input[name="reason"]:checked') ?? form.querySelector<HTMLInputElement>('input[name="reason"]'))?.focus();
}

document.addEventListener("click", (e) => {
    const btn = (e.target as Element | null)?.closest<HTMLElement>("[data-report-book]");
    if (!btn) return;
    e.preventDefault();
    if (!lastKnownUser()) {
        location.href = `/login?next=${encodeURIComponent(location.pathname + location.search + location.hash)}`;
        return;
    }
    const uuid = btn.dataset["reportBook"] ?? "";
    const formats = (btn.dataset["formats"] ?? "").split(" ").filter(Boolean);
    openDialog(uuid, btn.dataset["title"] ?? "", formats, null, "", btn);
});
