// The metadata editor's "Possible duplicate" note for a library book
// (templates/book-edit.html): the server draws it for the book as it is,
// and it's checked again here as its title or authors are edited
// (GET /book/edit/{uuid}/duplicates, duplicates.go), so a change that makes
// it another book's twin says so before it's applied. Ticked books can be
// merged into this one.

import { el } from "./dom.js";
import type { DuplicateBook, DuplicateCheck } from "./types.js";

/** How long typing pauses before the check runs. */
const DEBOUNCE_MS = 400;

function why(b: DuplicateBook): string {
  return b.same_file ? "identical file" : b.same_authors ? "same title & authors" : b.same_isbn ? "same ISBN" : "";
}

function bookItem(b: DuplicateBook): HTMLLIElement {
  const box = el("input", { type: "checkbox", value: b.uuid, checked: b.same_file });
  box.setAttribute("aria-label", `Merge “${b.title}” into this book`);
  const link = el("a", { href: `/book/get/${encodeURIComponent(b.uuid)}`, target: "_blank" }, `“${b.title}”`);
  return el(
    "li",
    {},
    box,
    " ",
    link,
    b.authors?.length ? ` by ${b.authors.join(" & ")}` : "",
    " ",
    el("span", { className: "duplicate-why" }, why(b)),
  );
}

function render(note: HTMLElement, uuid: string, check: DuplicateCheck): void {
  const books = check.books ?? [];
  const sameFile = books.some((b) => b.same_file);
  note.hidden = books.length === 0;
  note.classList.toggle("same-file", sameFile);
  if (!books.length) {
    note.replaceChildren();
    return;
  }
  const list = el("ul", { id: "duplicate-list", className: "duplicate-pick" }, ...books.map(bookItem));
  list.dataset.uuid = uuid;
  note.replaceChildren(
    el(
      "p",
      {},
      el("strong", {}, "Possible duplicate."),
      sameFile
        ? " Another book in the library has an identical file."
        : " Another book in the library has the same title and authors.",
    ),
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
 * Wires the note up, if the editor has one (a library book, not an import
 * or a merge): Merge Selected at once, and the re-check by the returned
 * function, to call once the editor has filled in the book's values.
 */
export function mountDuplicateNote(form: HTMLFormElement): () => void {
  const note = document.getElementById("duplicate-note");
  const uuid = note?.dataset.uuid;
  if (!note || !uuid) return () => {};

  note.addEventListener("change", () => syncMerge(note));
  note.addEventListener("click", (e) => {
    if (!(e.target instanceof Element) || !e.target.closest("#duplicate-merge-selected")) return;
    const ids = [uuid, ...picked(note)].map(encodeURIComponent).join(",");
    location.assign(`/book/merge?ids=${ids}&keep=${encodeURIComponent(uuid)}`);
  });
  syncMerge(note);
  return () => watchFields(form, note, uuid);
}

function watchFields(form: HTMLFormElement, note: HTMLElement, uuid: string): void {
  const title = form.querySelector<HTMLInputElement>('[name="title"]');
  const creators = form.querySelector<HTMLInputElement>('[name="creators"]');
  if (!title || !creators) return;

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
      const res = await fetch(`/book/edit/${encodeURIComponent(uuid)}/duplicates?${params}`, { signal: ctrl.signal });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const result = (await res.json()) as DuplicateCheck;
      if (ctrl.signal.aborted) return;
      render(note, uuid, result);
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
