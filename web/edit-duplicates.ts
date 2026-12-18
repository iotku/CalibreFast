// The metadata editor's "Possible duplicate" note, for a library book or
// one in the import queue (templates/book-edit.html): the server draws it
// for the book as it is, and it's checked again here as its title or
// authors are edited (GET /book/edit/{uuid}/duplicates or
// /import/{id}/duplicates, duplicates.go), so a change that makes it
// another book's twin says so before it's applied or added. A library
// book's ticked duplicates can be merged into it.

import { el } from "./dom.js";
import type { DuplicateBook, DuplicateCheck } from "./types.js";

/** How long typing pauses before the check runs. */
const DEBOUNCE_MS = 400;

/** The book the editor edits: in the library, or waiting in the import queue. */
type Target = { uuid: string; importId?: undefined } | { uuid?: undefined; importId: string };

function why(b: DuplicateBook): string {
  return b.same_file ? "identical file" : b.same_authors ? "same title & authors" : b.same_isbn ? "same ISBN" : "";
}

function bookItem(b: DuplicateBook, pick: boolean, mergeFrom?: string): HTMLLIElement {
  const li = el("li");
  if (pick) {
    const box = el("input", { type: "checkbox", value: b.uuid, checked: b.same_file });
    box.setAttribute("aria-label", `Merge “${b.title}” into this book`);
    li.append(box, " ");
  }
  li.append(
    el("a", { href: `/book/get/${encodeURIComponent(b.uuid)}`, target: "_blank" }, `“${b.title}”`),
    b.authors?.length ? ` by ${b.authors.join(" & ")}` : "",
    " ",
    el("span", { className: "duplicate-why" }, why(b)),
  );
  // A waiting book that may be this one in another format: straight to
  // the merge editor, which adds its files to the library's book.
  if (mergeFrom) {
    li.append(
      " ",
      el(
        "a",
        {
          className: "btn-standard duplicate-merge",
          href: `/book/add-format/${encodeURIComponent(b.uuid)}/${encodeURIComponent(mergeFrom)}`,
          title: `Add this book's files to “${b.title}”: pick each field's value and which file to keep where both have one, then back to the import queue`,
        },
        "Merge into it",
      ),
    );
  }
  return li;
}

/** The note's words, as the template has them for each case. */
function message(target: Target, sameFile: boolean): HTMLParagraphElement {
  if (target.importId) {
    return sameFile
      ? el("p", {}, el("strong", {}, "Already in the library."), " One of this book's files is identical to one in the library, so it can't be added again: discard it from the queue.")
      : el("p", {}, el("strong", {}, "Possibly already in the library."), " A book with the same title and authors is there. You can still add this one; you'll be asked to confirm. (It's checked again with your changes when you add it.)");
  }
  return el(
    "p",
    {},
    el("strong", {}, "Possible duplicate."),
    sameFile ? " Another book in the library has an identical file." : " Another book in the library has the same title and authors.",
  );
}

function render(note: HTMLElement, target: Target, check: DuplicateCheck): void {
  const books = check.books ?? [];
  const sameFile = books.some((b) => b.same_file);
  note.hidden = books.length === 0;
  note.classList.toggle("same-file", sameFile);
  // Adding a file the library has can't work: the import's button says so.
  if (target.importId) document.getElementById("btn-save")?.classList.toggle("btn-blocked", sameFile);
  if (!books.length) {
    note.replaceChildren();
    return;
  }
  const pick = !!target.uuid;
  const mergeFrom = target.importId && !sameFile ? target.importId : undefined;
  const list = el("ul", {}, ...books.map((b) => bookItem(b, pick, mergeFrom)));
  if (!pick) {
    // The import's Compare… (web/metadata.ts opens it).
    const compare = el(
      "button",
      { type: "button", id: "duplicate-compare", className: "btn-standard duplicate-merge-selected", title: "This book beside the library's, field by field" },
      "Compare…",
    );
    note.replaceChildren(message(target, sameFile), list, compare);
    return;
  }
  list.id = "duplicate-list";
  list.className = "duplicate-pick";
  note.replaceChildren(
    message(target, sameFile),
    list,
    el("button", { type: "button", id: "duplicate-merge-selected", className: "btn-standard duplicate-merge-selected" }, "Merge Selected"),
  );
  syncMerge(note);
}

function picked(note: HTMLElement): string[] {
  return [...note.querySelectorAll<HTMLInputElement>("#duplicate-list input:checked")].map((c) => c.value);
}

function syncMerge(note: HTMLElement): void {
  const btn = note.querySelector<HTMLButtonElement>("#duplicate-merge-selected");
  if (btn) btn.disabled = picked(note).length === 0;
}

/**
 * Wires the note up, if the editor has one (a library book or an import,
 * not a merge): Merge Selected at once, and the re-check by the returned
 * function, to call once the editor has filled in the book's values.
 */
export function mountDuplicateNote(form: HTMLFormElement): () => void {
  const note = document.getElementById("duplicate-note");
  const { uuid, import: importId } = note?.dataset ?? {};
  const target: Target | null = importId ? { importId } : uuid ? { uuid } : null;
  if (!note || !target) return () => {};

  if (target.uuid) {
    const keep = target.uuid;
    note.addEventListener("change", () => syncMerge(note));
    note.addEventListener("click", (e) => {
      if (!(e.target instanceof Element) || !e.target.closest("#duplicate-merge-selected")) return;
      const ids = [keep, ...picked(note)].map(encodeURIComponent).join(",");
      location.assign(`/book/merge?ids=${ids}&keep=${encodeURIComponent(keep)}`);
    });
    syncMerge(note);
  }
  return () => watchFields(form, note, target);
}

function watchFields(form: HTMLFormElement, note: HTMLElement, target: Target): void {
  const title = form.querySelector<HTMLInputElement>('[name="title"]');
  const creators = form.querySelector<HTMLInputElement>('[name="creators"]');
  if (!title || !creators) return;
  const endpoint =
    target.importId !== undefined
      ? `/import/${encodeURIComponent(target.importId)}/duplicates`
      : `/book/edit/${encodeURIComponent(target.uuid)}/duplicates`;

  // The fields hold the book's own values now, which the server has
  // already checked: only a change from those is checked again.
  const key = (): string => `${title.value.trim().replace(/\s+/g, " ").toLowerCase()}\n${creators.value.trim().toLowerCase()}`;
  let last = key();
  let timer: ReturnType<typeof setTimeout> | undefined;
  let pending: AbortController | undefined;

  const check = async (): Promise<void> => {
    const k = key();
    if (k === last) return;
    last = k;
    pending?.abort();
    const ctrl = (pending = new AbortController());
    const params = new URLSearchParams({ title: title.value, creators: creators.value });
    try {
      const res = await fetch(`${endpoint}?${params}`, { signal: ctrl.signal });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const result = (await res.json()) as DuplicateCheck;
      if (ctrl.signal.aborted) return;
      render(note, target, result);
    } catch (err) {
      if (ctrl.signal.aborted) return;
      last = ""; // try again on the next edit
      console.warn("duplicate check:", err);
    }
  };

  form.addEventListener("input", (e) => {
    if (e.target !== title && e.target !== creators) return;
    clearTimeout(timer);
    timer = setTimeout(() => void check(), DEBOUNCE_MS);
  });
}
