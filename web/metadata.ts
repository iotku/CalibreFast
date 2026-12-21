import { createChipInput, parseList, uniqueItems, type ChipInput } from "./chips.js";
import { attachSuggest } from "./suggest.js";
import { languageChipLabel, languageKey, languageName, loadLanguageCodes, preferredLanguageCode } from "./languages.js";
import { importEditsKey, type BookTarget } from "./book-target.js";
import { createDescriptionEditor } from "./description.js";
import { mountTagCleanup } from "./tag-cleanup.js";
import { closeOnBackdropClick, el as tag, errorMessage, maybeId } from "./dom.js";
import { isbnDigits, mountIsbnTools, worldcatIsbnUrl, worldcatLink } from "./isbn-tools.js";
import { parseInert } from "./trusted.js";
import { joinAuthors, splitAuthors, tidyAuthors } from "./authors.js";
import { mountStarRating, ratingLabel } from "./rating.js";
import type { DuplicateBook, DuplicateCheck, MetaSource, PlaceholderChoice, ValueSuggestion } from "./types.js";
import { collectCustom, customChanges, markCustomSaved, mountCustomFields, type CustomValue } from "./custom-fields.js";
import { mountQueueBar, queueNextUrl, queuePosition } from "./edit-queue.js";

type FieldKind = "string" | "date" | "list" | "identifiers";
type FieldKey =
  | "title"
  | "creators"
  | "description"
  | "publisher"
  | "rating"
  | "series"
  | "series_index"
  | "date"
  | "languages"
  | "subjects"
  | "identifiers";
type TextKey = Exclude<FieldKey, "identifiers">;

/** An identifier as the editor sends it (Go: identifierList). */
interface Ident {
  scheme: string;
  value: string;
  id: string;
}

/** What the editor sends to /metadata/<uuid>/apply. */
export type FormValues = Partial<Record<TextKey, string>> & {
  identifiers?: Ident[];
  /** The library's custom columns, by label (custom-fields.ts); only for a book in the library. */
  custom?: Record<string, CustomValue>;
};

/** One changed field, for the compare views. */
type Change = { key: FieldKey | "custom"; label: string } & (
  | { kind: "list"; added: string[]; removed: string[]; reordered: boolean; before: string[]; after: string[] }
  | { kind: "string"; before: string; after: string }
);

const FIELDS: { key: FieldKey; kind: FieldKind }[] = [
  { key: "title", kind: "string" },
  { key: "creators", kind: "list" },
  { key: "description", kind: "string" },
  { key: "publisher", kind: "string" },
  // Calibre's rating, 0–10 half-stars as a string ("" none); sent always.
  { key: "rating", kind: "string" },
  // Sent always, so saving sets the book's series (empty: none).
  { key: "series", kind: "string" },
  { key: "series_index", kind: "string" },
  { key: "date", kind: "date" },
  { key: "languages", kind: "list" }, // several per book; order kept
  { key: "subjects", kind: "list" },
  { key: "identifiers", kind: "identifiers" },
];

function capitalize(s: string): string {
  return s.charAt(0).toUpperCase() + s.slice(1);
}

// UploadedBookMeta embeds OPFMetadata anonymously in Go, so the JSON is
// flattened — Title/Creators/etc. live directly on the meta object
// alongside Format/FileName.
function metaProp(meta: MetaSource, key: FieldKey): unknown {
  const prop = key === "series_index" ? "SeriesIndex" : capitalize(key);
  return (meta as unknown as Record<string, unknown>)[prop];
}
function metaList(meta: MetaSource | null, key: FieldKey): string[] {
  const v = meta ? metaProp(meta, key) : null;
  // A source's tags or languages without repeats (any case), as the chips hold them.
  return Array.isArray(v) ? uniqueItems(v as string[]) : [];
}

function fieldValue(meta: MetaSource, key: FieldKey, kind: FieldKind): string {
  switch (kind) {
    case "string":
    case "date": {
      const v = metaProp(meta, key);
      if (typeof v === "number") return v > 0 ? String(v) : ""; // the rating
      return typeof v === "string" ? v : "";
    }
    case "list":
      // Authors' names can hold commas ("Donovan, Alan"): "A & B", as Calibre.
      return key === "creators" ? joinAuthors(metaList(meta, key)) : metaList(meta, key).join(", ");
    case "identifiers":
      return (meta.Identifiers || [])
        .map((id) => `${id.Scheme}: ${id.Value}`)
        .join(", ");
  }
}

function sourceLabel(meta: MetaSource): string {
  return meta.FileName ? `${meta.Format} (${meta.FileName})` : meta.Format;
}

/** A source pill under a field. */
function sourceButton(meta: MetaSource, title: string): HTMLButtonElement {
  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = "meta-source-btn";
  btn.textContent = sourceLabel(meta);
  btn.title = title;
  btn.dataset["format"] = meta.Format;
  if (meta.External) btn.dataset["external"] = "true";
  return btn;
}

/** A lookup source without values: adding it only removes that source's pills. */
function emptyLookup(format: string): MetaSource {
  return {
    Format: format, FileName: "", Title: "", Creators: null, Description: "", Publisher: "", Date: "",
    Languages: null, Subjects: null, Identifiers: null, External: true,
  };
}

/** The lookup sources a pill stands for ("Open Library", "Open Library 2", …). */
function lookupFormats(btn: HTMLElement): string[] {
  return (btn.dataset["formats"] ?? btn.dataset["format"] ?? "").split("\n").filter(Boolean);
}

/**
 * Lookup sources with the same value share one pill, named after the first
 * ("Open Library +2"); its tooltip names them all.
 */
function setLookupFormats(btn: HTMLButtonElement, formats: string[]): void {
  const [first = "", ...rest] = formats;
  btn.dataset["formats"] = formats.join("\n");
  btn.dataset["format"] = first;
  btn.textContent = rest.length ? `${first} +${rest.length}` : first;
  btn.title = `Click to ${btn.dataset["verb"] ?? "use"} from ${formats.join(", ")}: "${btn.dataset["shown"] ?? ""}"`;
}

/**
 * Adds a lookup source to the pill that already offers the same value
 * (by `same`); false when there's none.
 */
function joinLookupPill(buttons: HTMLButtonElement[], meta: MetaSource, same: (b: HTMLButtonElement) => boolean): boolean {
  const b = buttons.find((b) => b.dataset["external"] && same(b));
  if (!b) return false;
  setLookupFormats(b, [...lookupFormats(b), meta.Format]);
  return true;
}

/**
 * A newer answer from a lookup replaces that source's earlier pill: the
 * source leaves its pill, which goes when no other source shares it.
 */
function dropOldLookup(buttons: HTMLButtonElement[], meta: MetaSource): void {
  if (!meta.External) return;
  for (let i = buttons.length - 1; i >= 0; i--) {
    const b = buttons[i];
    if (!b?.dataset["external"]) continue;
    const formats = lookupFormats(b);
    if (!formats.includes(meta.Format)) continue;
    const rest = formats.filter((f) => f !== meta.Format);
    if (rest.length) {
      setLookupFormats(b, rest);
    } else {
      b.remove();
      buttons.splice(i, 1);
    }
  }
}

export async function fetchMetas(book: BookTarget): Promise<MetaSource[]> {
  const res = await fetch(book.metadata, { credentials: "same-origin" });
  if (!res.ok) throw new Error(`Failed to load metadata: HTTP ${res.status}`);
  const metas = (await res.json()) as MetaSource[];
  // The import review's form as it was, when it differs from what its files say.
  if (book.importSource) {
    try {
      const raw = localStorage.getItem(importEditsKey(book.importSource));
      const edited = raw ? (JSON.parse(raw) as MetaSource) : null;
      const files = metas.find((m) => m.Format === "import");
      if (edited && (!files || computeChanges(files, metaValues(edited)).length)) metas.push({ ...edited, Format: "import (edited)", FileName: "" });
    } catch {
      /* storage blocked: the files' metadata is still offered */
    }
  }
  return metas;
}

/** A source as the form's values, for comparing. */
function metaValues(m: MetaSource): FormValues {
  const v: FormValues = {};
  for (const { key, kind } of FIELDS) {
    if (kind === "identifiers") v.identifiers = (m.Identifiers ?? []).map((i) => ({ scheme: i.Scheme, value: i.Value, id: i.ID ?? "" }));
    else v[key as TextKey] = fieldValue(m, key, kind);
  }
  return v;
}

/**
 * "edited" source button: once the user changes a field, their latest edit is
 * kept as its own source so they can flip to "current" (or a format) to look
 * and come back without retyping.
 */
function makeEditedButton(onClick: () => void): HTMLButtonElement {
  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = "meta-source-btn meta-source-edited";
  btn.textContent = "edited";
  btn.title = "Your changes to this field (click to restore them)";
  btn.addEventListener("click", onClick);
  return btn;
}

/**
 * Per-field diff shown under a field when its "edited" button is clicked:
 * this field's changes vs the pre-existing ("current") metadata. Stays live
 * while open; clicking "edited" again (while edits are showing) hides it.
 */
const openDiffs = new Map<FieldKey, { el: HTMLElement; render: () => void }>();

function fieldDiffToggle(
  form: HTMLFormElement,
  current: MetaSource | null,
  key: FieldKey,
  buttonRow: HTMLElement,
  { alreadyShowingEdits }: { alreadyShowingEdits: boolean },
): void {
  const open = openDiffs.get(key);
  if (open && alreadyShowingEdits) {
    open.el.remove();
    openDiffs.delete(key);
    return;
  }
  if (open) return open.render();

  const el = document.createElement("div");
  el.className = "field-diff";
  const render = (): void => {
    // The series' diff has its number's too (the number has no pills).
    const changes = computeChanges(current, collectValues(form)).filter((c) => c.key === key || (key === "series" && c.key === "series_index"));
    el.replaceChildren(...renderChanges(changes, { compact: true }));
  };
  (buttonRow.closest("fieldset, .book-banner-rating") ?? buttonRow).append(el);
  openDiffs.set(key, { el, render });
  render();
}

function refreshOpenDiffs(): void {
  for (const { render } of openDiffs.values()) render();
}

function insertEditedButton(buttonRow: HTMLElement, btn: HTMLButtonElement): void {
  // right after "current" (the pre-existing metadata) when present
  const first = buttonRow.firstElementChild;
  if (first instanceof HTMLElement && first.dataset["format"] === "current") first.after(btn);
  else buttonRow.prepend(btn);
}

/** Adds a source's pill to a field (a lookup's answer arrives later). */
type AddSource = (meta: MetaSource) => void;

function populateField(
  form: HTMLFormElement,
  current: MetaSource | null,
  metas: MetaSource[],
  key: FieldKey,
  kind: FieldKind,
): AddSource | null {
  const input = form.querySelector<HTMLInputElement | HTMLTextAreaElement>(`[name="${key}"]`);
  // A row can sit outside the form, naming it (the rating's, in the banner).
  const rowSel = `.meta-source-buttons[data-field="${key}"]`;
  const buttonRow =
    form.querySelector<HTMLElement>(rowSel) ?? (form.id ? document.querySelector<HTMLElement>(`${rowSel}[data-form="${form.id}"]`) : null);
  if (!input || !buttonRow) return null;

  // The series and its number are offered together, under the series
  // ("Discworld #13"): a pill sets both. The number has no pills of its own.
  if (key === "series_index") {
    buttonRow.replaceChildren();
    buttonRow.hidden = true;
    if (current) input.value = fieldValue(current, key, kind);
    return null;
  }
  const indexInput = key === "series" ? form.querySelector<HTMLInputElement>('[name="series_index"]') : null;
  /** What a pill offers: the field's value, or for the series "Name #n". */
  const offered = (meta: MetaSource): { value: string; index: string } => {
    const value = fieldValue(meta, key, kind);
    return { value, index: indexInput && value ? fieldValue(meta, "series_index", "string") : "" };
  };
  const shown = (value: string, index: string): string =>
    key === "rating" ? ratingLabel(value) : index ? `${value} #${index}` : value;
  /** What the field holds now, as a pill would show it. */
  const showing = (): string => {
    const v = input.value.trim();
    if (key === "rating") return ratingLabel(v);
    return indexInput && v ? shown(v, indexInput.value.trim()) : v;
  };

  let applying = false; // true while we set the value programmatically
  const setValue = (v: string, index?: string): void => {
    applying = true;
    input.value = v;
    if (indexInput && index !== undefined) {
      indexInput.value = index;
      indexInput.dispatchEvent(new Event("input", { bubbles: true }));
    }
    input.dispatchEvent(new Event("input", { bubbles: true }));
    applying = false;
  };

  buttonRow.replaceChildren();
  const buttons: HTMLButtonElement[] = [];

  // green if a source's value matches what's in the field, gold otherwise
  const updateHighlights = (): void => {
    const currentVal = showing();
    for (const btn of buttons) {
      const matches = (btn.dataset["shown"] ?? btn.dataset["value"] ?? "").trim() === currentVal;
      btn.classList.toggle("meta-source-match", matches);
      btn.classList.toggle("meta-source-diff", !matches);
    }
  };

  const addSource: AddSource = (meta) => {
    dropOldLookup(buttons, meta);
    const { value, index } = offered(meta);
    if (!value) return; // nothing to offer from this source
    const label = shown(value, index);
    if (meta.External && joinLookupPill(buttons, meta, (b) => b.dataset["shown"] === label)) return updateHighlights();

    const btn = sourceButton(meta, `Click to use from ${meta.Format}: "${label}"`);
    btn.dataset["value"] = value;
    btn.dataset["shown"] = label;
    btn.addEventListener("click", () => {
      setValue(value, indexInput && index ? index : undefined); // no number: the field's stays
      if (input.type !== "hidden") input.focus();
    });
    buttonRow.appendChild(btn);
    buttons.push(btn);
    updateHighlights();
  };
  metas.forEach(addSource);

  let editedBtn: HTMLButtonElement | null = null;
  const onEdit = (): void => {
    if (!applying) {
      if (!editedBtn) {
        const btn = makeEditedButton(() => {
          const edited = btn.dataset["value"] ?? "";
          const editedIndex = btn.dataset["index"];
          const same = input.value === edited && (!indexInput || indexInput.value === editedIndex);
          if (!same) setValue(edited, editedIndex);
          fieldDiffToggle(form, current, key, buttonRow, { alreadyShowingEdits: same });
        });
        editedBtn = btn;
        insertEditedButton(buttonRow, btn);
        buttons.push(btn);
      }
      editedBtn.dataset["value"] = input.value;
      if (indexInput) editedBtn.dataset["index"] = indexInput.value;
      editedBtn.dataset["shown"] = showing();
      editedBtn.title = `Your changes: "${showing()}" (click to restore)`;
    }
    updateHighlights();
  };
  input.addEventListener("input", onEdit);
  indexInput?.addEventListener("input", onEdit); // the number is part of the series' pill

  if (current) setValue(fieldValue(current, key, kind), indexInput ? fieldValue(current, "series_index", "string") : undefined);
  updateHighlights();
  return addSource;
}

// Identifiers are precious curated data: nothing is dropped unless the user
// explicitly clicks remove, and removals stay undoable until changes are applied.
const idKey = (scheme: string, value: string): string =>
  `${(scheme || "").trim().toLowerCase()}: ${(value || "").trim()}`;

function rowValues(row: HTMLElement): Ident {
  return {
    scheme: row.querySelector<HTMLInputElement>(".identifier-type-input")?.value.trim() || "",
    value: row.querySelector<HTMLInputElement>(".identifier-val-input")?.value.trim() || "",
    id: row.dataset["id"] || "",
  };
}

/** Active (not removed) identifiers currently in the form, ISBN first. */
function readIdentifiers(form: HTMLFormElement): Ident[] {
  const out: Ident[] = [];
  const isbnInput = form.querySelector<HTMLInputElement>('[name="identifier_isbn"]');
  const isbn = isbnInput?.value.trim();
  if (isbnInput && isbn) out.push({ scheme: "isbn", value: isbn, id: isbnInput.dataset["id"] || "" });
  for (const row of form.querySelectorAll<HTMLElement>(".custom-identifier-row:not(.removed)")) {
    const v = rowValues(row);
    if (v.scheme || v.value) out.push(v); // scheme-less identifiers are kept
  }
  return out;
}

interface IdentifierRowOptions {
  id?: string;
  onChange?: (() => void) | null;
  onRemove?: ((row: HTMLDivElement) => void) | null;
}

function createCustomIdentifierRow(
  scheme = "",
  value = "",
  { id = "", onChange = null, onRemove = null }: IdentifierRowOptions = {},
): HTMLDivElement {
  const row = document.createElement("div");
  row.className = "identifier-row custom-identifier-row";
  if (id) row.dataset["id"] = id;

  const typeInput = document.createElement("input");
  typeInput.type = "text";
  typeInput.className = "meta-input identifier-type-input";
  // The column is narrow (Identifiers shares a row with Tags): examples in the tooltip
  typeInput.placeholder = "Type";
  typeInput.title = "Identifier type, e.g. google, amazon, calibre, uuid";
  typeInput.value = scheme;

  const valInput = document.createElement("input");
  valInput.type = "text";
  valInput.className = "meta-input identifier-val-input";
  valInput.placeholder = "Identifier value";
  valInput.value = value;

  const removeBtn = document.createElement("button");
  removeBtn.type = "button";
  removeBtn.className = "btn-remove-id";
  removeBtn.title = "Remove identifier";
  removeBtn.textContent = "×";
  removeBtn.addEventListener("click", () => onRemove?.(row));

  if (onChange) {
    typeInput.addEventListener("input", onChange);
    valInput.addEventListener("input", onChange);
  }

  row.append(typeInput, valInput, removeBtn);
  return row;
}

/** The identifiers field, for sources added later and the ISBN finder. */
interface IdentifierField {
  addSource: AddSource;
  /** Put an ISBN in the ISBN field; a different one there is crossed out (Undo). */
  useIsbn(isbn: string): void;
  /** See IsbnToolsHost.adoptUnlabeledIsbn. */
  adoptUnlabeledIsbn(isbn13s: string[]): string | null;
}

/** Compares identifiers for merging: an ISBN by its 13 digits. */
const mergeKey = (scheme: string, value: string): string =>
  scheme.trim().toLowerCase() === "isbn" ? `isbn: ${isbnDigits(value)}` : idKey(scheme, value);

function populateIdentifiers(form: HTMLFormElement, current: MetaSource | null, metas: MetaSource[]): IdentifierField | null {
  const isbnEl = form.querySelector<HTMLInputElement>('[name="identifier_isbn"]');
  const listEl = form.querySelector<HTMLElement>("#custom-identifiers-list");
  const rowEl = form.querySelector<HTMLElement>('.meta-source-buttons[data-field="identifiers"]');
  const addBtn = form.querySelector<HTMLButtonElement>("#btn-add-identifier");

  if (!isbnEl || !listEl || !rowEl) return null;
  // Non-null from here on (also inside the closures below).
  const isbnInput: HTMLInputElement = isbnEl;
  const customList: HTMLElement = listEl;
  const buttonRow: HTMLElement = rowEl;

  const buttons: HTMLButtonElement[] = [];

  const normalize = (ids: Ident[]): string =>
    ids
      .filter((id) => (id.scheme || id.value))
      .map((id) => idKey(id.scheme, id.value))
      .sort()
      .join(", ");

  const fromMeta = (meta: MetaSource): Ident[] =>
    (meta.Identifiers || []).map((id) => ({
      scheme: (id.Scheme || "").trim(),
      value: (id.Value || "").trim(),
      id: id.ID || "",
    }));

  const updateHighlights = (): void => {
    const active = readIdentifiers(form);
    const cur = normalize(active);
    const have = new Set(active.map((i) => mergeKey(i.scheme, i.value)));
    for (const btn of buttons) {
      // A lookup's identifiers are added rather than switched to, so its
      // pill matches once they're all there.
      const keys = btn.dataset["keys"];
      const matches = keys !== undefined ? keys.split("\n").every((k) => have.has(k)) : btn.dataset["normalized"] === cur;
      btn.classList.toggle("meta-source-match", matches);
      btn.classList.toggle("meta-source-diff", !matches);
    }
  };

  const firstRemoved = (): Element | null => customList.querySelector(".custom-identifier-row.removed");

  // Crossed-out rows (with Undo) are only for identifiers the book had, each
  // once. Anything else, such as an ISBN tried and then replaced, just goes.
  const original = new Set(current ? fromMeta(current).map((i) => idKey(i.scheme, i.value)) : []);
  const isCrossedOut = (key: string): boolean =>
    [...customList.querySelectorAll<HTMLElement>(".custom-identifier-row.removed")]
      .some((row) => idKey(rowValues(row).scheme, rowValues(row).value) === key);
  const keepCrossedOut = (scheme: string, value: string): boolean => {
    const key = idKey(scheme, value);
    return original.has(key) && !isCrossedOut(key);
  };
  /** Cross out an identifier the book had; drop any other. */
  function park(scheme: string, value: string, id: string): void {
    if (keepCrossedOut(scheme, value)) customList.appendChild(makeRow(scheme, value, id, true));
  }

  function setRemoved(row: HTMLElement, removed: boolean): void {
    row.classList.toggle("removed", removed);
    for (const input of row.querySelectorAll("input")) input.disabled = removed;
    const btn = row.querySelector<HTMLButtonElement>(".btn-remove-id");
    if (!btn) return;
    btn.textContent = removed ? "Undo" : "×";
    btn.title = removed ? "Restore identifier" : "Remove identifier";
    btn.classList.toggle("btn-undo-id", removed);
  }

  /** Remove click: soft-remove to the bottom; second click (Undo) restores. */
  // "edited" source for identifiers: snapshot of the user's latest state.
  let editedBtn: HTMLButtonElement | null = null;
  let editedIds: Ident[] = [];
  function userChanged(): void {
    editedIds = readIdentifiers(form).map(({ scheme, value, id }) => ({ scheme, value, id }));
    if (!editedBtn) {
      const btn = makeEditedButton(() => {
        const showing = normalize(readIdentifiers(form)) === btn.dataset["normalized"];
        if (!showing) setIdentifiers(editedIds, { keepMissing: true });
        fieldDiffToggle(form, current, "identifiers", buttonRow, { alreadyShowingEdits: showing });
      });
      editedBtn = btn;
      insertEditedButton(buttonRow, btn);
      buttons.push(btn);
    }
    editedBtn.dataset["normalized"] = normalize(editedIds);
    updateHighlights();
  }

  function toggleRemove(row: HTMLElement): void {
    if (row.classList.contains("removed")) {
      setRemoved(row, false);
      customList.insertBefore(row, firstRemoved()); // back above the removed block
    } else {
      const v = rowValues(row);
      if (!keepCrossedOut(v.scheme, v.value)) {
        row.remove(); // not one the book had (or already crossed out): nothing to lose
      } else {
        setRemoved(row, true);
        customList.appendChild(row);
      }
    }
    userChanged();
  }

  const makeRow = (scheme: string, value: string, id: string, removed = false): HTMLDivElement => {
    const row = createCustomIdentifierRow(scheme, value, {
      id,
      onChange: userChanged,
      onRemove: toggleRemove,
    });
    if (removed) setRemoved(row, true);
    return row;
  };

  /**
   * Replace the active identifiers with `ids`. With keepMissing, anything
   * currently active that isn't in `ids` is soft-removed (undoable) rather
   * than discarded, and matching identifiers keep their existing OPF id.
   */
  function setIdentifiers(ids: Ident[], { keepMissing = false }: { keepMissing?: boolean } = {}): void {
    const previous = keepMissing ? readIdentifiers(form) : [];
    const prevIds = new Map(previous.map((p) => [idKey(p.scheme, p.value), p.id]));
    const incoming = new Set(ids.map((i) => idKey(i.scheme, i.value)));

    for (const row of customList.querySelectorAll<HTMLElement>(".custom-identifier-row")) {
      const removed = row.classList.contains("removed");
      // Drop active rows (re-added below); drop removed rows the new set restores.
      if (!removed || incoming.has(idKey(rowValues(row).scheme, rowValues(row).value))) {
        row.remove();
      }
    }
    isbnInput.value = "";
    delete isbnInput.dataset.id;

    for (const i of ids) {
      if (!i.scheme && !i.value) continue;
      const id = prevIds.get(idKey(i.scheme, i.value)) || i.id;
      if (i.scheme.toLowerCase() === "isbn" && !isbnInput.value) {
        isbnInput.value = i.value;
        if (id) isbnInput.dataset.id = id;
      } else {
        // Extra ISBNs land here too instead of overwriting the first.
        customList.insertBefore(makeRow(i.scheme, i.value, id), firstRemoved());
      }
    }

    for (const p of previous) {
      if (!incoming.has(idKey(p.scheme, p.value))) park(p.scheme, p.value, p.id);
    }
    updateHighlights();
  }

  /**
   * Add `ids` (from a lookup) without removing anything: ones already there
   * are skipped, crossed-out ones are restored, and an ISBN fills the ISBN
   * field if it's empty.
   */
  function mergeIdentifiers(ids: Ident[]): void {
    const have = new Set(readIdentifiers(form).map((i) => mergeKey(i.scheme, i.value)));
    for (const i of ids) {
      const k = mergeKey(i.scheme, i.value);
      if (have.has(k)) continue;
      have.add(k);
      const removed = [...customList.querySelectorAll<HTMLElement>(".custom-identifier-row.removed")]
        .find((row) => mergeKey(rowValues(row).scheme, rowValues(row).value) === k);
      if (removed) {
        setRemoved(removed, false);
        customList.insertBefore(removed, firstRemoved());
      } else if (i.scheme.toLowerCase() === "isbn" && !isbnInput.value.trim()) {
        isbnInput.value = i.value;
      } else {
        customList.insertBefore(makeRow(i.scheme, i.value, ""), firstRemoved());
      }
    }
    updateHighlights();
  }

  /**
   * Add a source's identifiers on top of the active ones (a file's, or a
   * placeholder's, picked by its pill): nothing else goes, so Hardcover
   * links and the like stay. A book has one value per type (Calibre keys
   * them by type), so the source's ISBN, and any type it has, replaces the
   * one there; that one is crossed out (Undo) if the book had it. Ones
   * without a type are just added.
   */
  function stackIdentifiers(ids: Ident[]): void {
    const crossedOut = (k: string) =>
      [...customList.querySelectorAll<HTMLElement>(".custom-identifier-row.removed")]
        .find((row) => mergeKey(rowValues(row).scheme, rowValues(row).value) === k);
    for (const i of ids) {
      const scheme = i.scheme.trim();
      const type = scheme.toLowerCase();
      if (!scheme && !i.value) continue;
      const k = mergeKey(scheme, i.value);
      if (type === "isbn") {
        const old = isbnInput.value.trim();
        if (old && isbnDigits(old) === isbnDigits(i.value)) continue;
        if (old) park("isbn", old, isbnInput.dataset["id"] || "");
        isbnInput.value = i.value;
        const back = crossedOut(k);
        if (back?.dataset["id"]) isbnInput.dataset["id"] = back.dataset["id"];
        else if (i.id) isbnInput.dataset["id"] = i.id;
        else delete isbnInput.dataset["id"];
        back?.remove();
        continue;
      }
      const active = [...customList.querySelectorAll<HTMLElement>(".custom-identifier-row:not(.removed)")];
      if (active.some((row) => mergeKey(rowValues(row).scheme, rowValues(row).value) === k)) continue;
      // Its type's other value gives way (one per type); untyped ones stack.
      if (type) {
        for (const row of active) {
          const v = rowValues(row);
          if (v.scheme.toLowerCase() !== type) continue;
          row.remove();
          park(v.scheme, v.value, v.id);
        }
      }
      const back = crossedOut(k);
      if (back) {
        setRemoved(back, false);
        customList.insertBefore(back, firstRemoved());
      } else {
        customList.insertBefore(makeRow(scheme, i.value, i.id), firstRemoved());
      }
    }
    updateHighlights();
  }

  function useIsbn(isbn: string): void {
    const old = isbnInput.value.trim();
    if (old && isbnDigits(old) === isbnDigits(isbn)) return;
    if (old) park("isbn", old, isbnInput.dataset["id"] || "");
    isbnInput.value = isbn;
    delete isbnInput.dataset["id"];
    // Back to an ISBN the book had: it's no longer crossed out.
    const back = [...customList.querySelectorAll<HTMLElement>(".custom-identifier-row.removed")]
      .find((row) => mergeKey(rowValues(row).scheme, rowValues(row).value) === mergeKey("isbn", isbn));
    if (back) {
      if (back.dataset["id"]) isbnInput.dataset["id"] = back.dataset["id"];
      back.remove();
    }
    // As if typed: the lookup bar, the ISBN's search button and Apply follow.
    isbnInput.dispatchEvent(new Event("input", { bubbles: true }));
  }

  /**
   * The book's ISBN saved as an identifier without a scheme (a common
   * mix-up): when it's one of isbn13s (found in the book's files) and the
   * ISBN field is empty, it moves there, keeping its OPF id. Nothing is
   * crossed out: the value stays, now labelled.
   */
  function adoptUnlabeledIsbn(isbn13s: string[]): string | null {
    if (isbnInput.value.trim()) return null;
    const wanted = new Set(isbn13s);
    const row = [...customList.querySelectorAll<HTMLElement>(".custom-identifier-row:not(.removed)")].find((r) => {
      const v = rowValues(r);
      return !v.scheme && wanted.has(isbnDigits(v.value));
    });
    if (!row) return null;
    const { value, id } = rowValues(row);
    row.remove();
    // "urn:isbn:978…" and the like: just the ISBN.
    isbnInput.value = /^[0-9Xx\s-]+$/.test(value) ? value : isbnDigits(value);
    if (id) isbnInput.dataset["id"] = id;
    else delete isbnInput.dataset["id"];
    isbnInput.dispatchEvent(new Event("input", { bubbles: true }));
    return value;
  }

  if (current) setIdentifiers(fromMeta(current));

  if (addBtn && !addBtn.dataset["bound"]) {
    addBtn.dataset["bound"] = "true";
    addBtn.addEventListener("click", () => {
      const row = makeRow("", "", "");
      customList.insertBefore(row, firstRemoved());
      row.querySelector<HTMLInputElement>(".identifier-type-input")?.focus();
    });
  }

  isbnInput.addEventListener("input", userChanged);

  const addSource: AddSource = (meta) => {
    dropOldLookup(buttons, meta);
    const ids = fromMeta(meta);
    if (ids.length === 0 && meta.Format !== "current") return;

    const displayVal = ids.map((id) => `${id.scheme}: ${id.value}`).join(", ");
    if (meta.External) {
      const keys = ids.map((i) => mergeKey(i.scheme, i.value)).join("\n");
      if (joinLookupPill(buttons, meta, (b) => b.dataset["keys"] === keys)) return updateHighlights();
      const btn = sourceButton(meta, `Click to add from ${meta.Format}: "${displayVal}"`);
      btn.dataset["keys"] = keys;
      btn.dataset["shown"] = displayVal;
      btn.dataset["verb"] = "add";
      btn.addEventListener("click", () => mergeIdentifiers(ids));
      buttonRow.appendChild(btn);
      buttons.push(btn);
    } else if (meta.Format !== "current") {
      // A file's or the placeholder's: added on top (stackIdentifiers), so
      // its pill matches once they're all there.
      const btn = sourceButton(meta, `Click to add from ${meta.Format}: "${displayVal}"`);
      btn.dataset["keys"] = ids.map((i) => mergeKey(i.scheme, i.value)).join("\n");
      btn.dataset["verb"] = "add";
      btn.addEventListener("click", () => stackIdentifiers(ids));
      buttonRow.appendChild(btn);
      buttons.push(btn);
    } else {
      // What the book has now: back to exactly that.
      const btn = sourceButton(meta, `Click to use from ${meta.Format}: "${displayVal}"`);
      btn.dataset["normalized"] = normalize(ids);
      btn.addEventListener("click", () => setIdentifiers(ids, { keepMissing: true }));
      buttonRow.appendChild(btn);
      buttons.push(btn);
    }
    updateHighlights();
  };

  buttonRow.replaceChildren();
  metas.forEach(addSource);
  updateHighlights();
  return { addSource, useIsbn, adoptUnlabeledIsbn };
}

/** The editor after loading: more sources can be added (from a lookup). */
export interface MetadataForm {
  addSource: AddSource;
  /** Take a lookup's pills (by its Format) away again. */
  removeSource(format: string): void;
  useIsbn(isbn: string): void;
  adoptUnlabeledIsbn(isbn13s: string[]): string | null;
  /** What taking every value a lookup has would change, vs current. */
  preview(meta: MetaSource): HTMLElement[];
  /**
   * Take every value a lookup has (its pills), then apply. A book waiting in
   * the import queue isn't applied: that would add it to the library before
   * its cover and the rest are looked at.
   */
  acceptAll(meta: MetaSource): void;
  /** Take every value the source called format has (its pills), applying nothing. */
  useSource(format: string): void;
}

export function populateMetadataForm(form: HTMLFormElement, metas: MetaSource[], { applyOnAccept = true } = {}): MetadataForm {
  const current = metas.find((m) => m.Format === "current") || metas[0] || null;
  const adders: AddSource[] = [];
  let identifiers: IdentifierField | null = null;
  for (const { key, kind } of FIELDS) {
    if (kind === "identifiers") {
      identifiers = populateIdentifiers(form, current, metas);
      if (identifiers) adders.push(identifiers.addSource);
    } else {
      const add = populateField(form, current, metas, key, kind);
      if (add) adders.push(add);
    }
  }
  return {
    addSource: (meta) => adders.forEach((add) => add(meta)),
    // A lookup source with no values: each field drops that source's pill.
    removeSource: (format) => adders.forEach((add) => add(emptyLookup(format))),
    useIsbn: (isbn) => identifiers?.useIsbn(isbn),
    adoptUnlabeledIsbn: (isbns) => identifiers?.adoptUnlabeledIsbn(isbns) ?? null,
    preview: (meta) => renderChanges(computeChanges(current, withSource(collectValues(form), meta))),
    acceptAll: (meta) => {
      for (const btn of form.querySelectorAll<HTMLButtonElement>(".meta-source-btn[data-external]")) {
        if (lookupFormats(btn).includes(meta.Format)) btn.click();
      }
      if (applyOnAccept) form.requestSubmit();
    },
    useSource: (format) => {
      for (const btn of form.querySelectorAll<HTMLButtonElement>(".meta-source-btn")) {
        if (lookupFormats(btn).includes(format)) btn.click();
      }
    },
  };
}

/** values with every field meta has taken from it; identifiers are added. */
function withSource(values: FormValues, meta: MetaSource): FormValues {
  const out: FormValues = { ...values };
  for (const { key, kind } of FIELDS) {
    if (kind === "identifiers") {
      const ids = [...(values.identifiers ?? [])];
      const have = new Set(ids.map((i) => mergeKey(i.scheme, i.value)));
      for (const id of meta.Identifiers ?? []) {
        if (!have.has(mergeKey(id.Scheme, id.Value))) ids.push({ scheme: id.Scheme, value: id.Value, id: "" });
      }
      out.identifiers = ids;
    } else {
      const v = fieldValue(meta, key, kind);
      if (v) out[key as TextKey] = v;
    }
  }
  return out;
}

export function collectValues(form: HTMLFormElement): FormValues {
  const values: FormValues = {};
  for (const { key, kind } of FIELDS) {
    if (kind === "identifiers") {
      // Sent as structured objects so commas, colons and empty schemes survive.
      values.identifiers = readIdentifiers(form);
    } else {
      const input = form.querySelector<HTMLInputElement | HTMLTextAreaElement>(`[name="${key}"]`);
      if (input) values[key as TextKey] = input.value;
    }
  }
  const custom = collectCustom(form);
  if (custom) values.custom = custom;
  return values;
}

/** What applying answers; next is the import queue's next book, if any. */
export interface ApplyResult {
  uuid: string;
  title: string;
  next?: string;
  /** Merged, but something went wrong on the way (Go: mergeApplyHandler). */
  warning?: string;
  /** A library book's last_modified as this save left it: what the editor saves against next (Go: foreign_writes.go). */
  modified?: string;
  /** What became of the reader's suggestion the editor was opened for: "accepted", "partial", or "" (Go: settleSuggestion). */
  suggestion?: string;
}

/**
 * Adding a waiting book was refused: it looks like one already in the
 * library (Go: duplicateError in duplicates.go). Unless the library holds
 * one of its files, sending it again with override adds it.
 */
export class DuplicateError extends Error {
  constructor(message: string, readonly check: DuplicateCheck) {
    super(message);
  }
  get sameFile(): boolean {
    return this.check.books.some((b) => b.same_file);
  }
}

/**
 * Adding a waiting book was refused: it matches more than one placeholder
 * (Go: tooManyPlaceholdersError). Sending it again with placeholders "all"
 * or "none" says whether it replaces them.
 */
export class PlaceholdersError extends Error {
  constructor(message: string, readonly placeholders: PlaceholderChoice[]) {
    super(message);
  }
}

/**
 * The book was changed elsewhere (Calibre, another window) since the editor
 * was opened or last saved, and nothing was saved (Go: errChangedElsewhere, 409).
 */
export class ChangedElsewhereError extends Error {}

export async function applyValues(
  book: BookTarget,
  values: FormValues,
  { override = false, placeholders = "" }: { override?: boolean; placeholders?: "" | "all" | "none" } = {},
): Promise<ApplyResult> {
  const res = await fetch(book.apply, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({
      ...values,
      ...book.extra?.(),
      ...(book.modified && { modified: book.modified }),
      ...(override && { override: true }),
      ...(placeholders && { placeholders }),
    }),
  });
  if (!res.ok) {
    const text = await res.text();
    if (res.status === 409 && res.headers.get("content-type")?.includes("json")) {
      const body = JSON.parse(text) as {
        error?: string;
        duplicate?: DuplicateCheck;
        placeholders?: PlaceholderChoice[];
        changed_elsewhere?: boolean;
      };
      if (body.changed_elsewhere) throw new ChangedElsewhereError(body.error ?? "This book was changed elsewhere since you opened it.");
      if (body.duplicate) throw new DuplicateError(body.error ?? "Possibly already in the library", body.duplicate);
      if (body.placeholders?.length) throw new PlaceholdersError(body.error ?? "It matches several placeholders", body.placeholders);
    }
    throw new Error(text || `HTTP ${res.status}`);
  }
  const result = (await res.json()) as ApplyResult;
  // Its own save moved last_modified: the next one (a page kept, or brought
  // back with the back button) is checked against that, not the first.
  if (book.modified && result.modified) book.modified = result.modified;
  return result;
}

/** Plain text of a description's HTML, cut short. */
function plainText(html: string, max = 280): string {
  const text = (parseInert(html, "text/html").body.textContent ?? "").replace(/\s+/g, " ").trim();
  return text.length > max ? `${text.slice(0, max)}…` : text;
}

/** One library book beside the book being added, field by field; rows that differ are marked. */
function duplicateComparison(b: DuplicateBook, lib: MetaSource, adding: MetaSource, formats: string[], cover: string): HTMLElement {
  const why = b.same_file
    ? `identical file${b.same_files?.length ? `: ${b.same_files.join(", ")}` : ""}`
    : b.same_authors ? "same title & authors" : b.same_isbn ? "same ISBN" : "";
  const coverCell = (src: string, label: string): HTMLElement =>
    tag("td", { className: "dup-cover-cell" }, src
      ? tag("img", { className: "dup-cover", src, alt: `Cover: ${label}`, loading: "lazy" })
      : tag("span", { className: "dup-nocover" }, "No cover"));
  const table = tag("table", { className: "dup-table" },
    tag("thead", {}, tag("tr", {}, tag("th", {}), tag("th", {}, tag("a", { href: `/book/get/${encodeURIComponent(b.uuid)}`, target: "_blank" }, "In the library")), tag("th", {}, "Adding"))),
  );
  const body = tag("tbody", {}, tag("tr", {}, tag("th", { scope: "row" }, "Cover"), coverCell(`/cover-thumb/${encodeURIComponent(b.uuid)}`, b.title), coverCell(cover, "adding")));
  const row = (label: string, a: string, c: string): void => {
    if (!a && !c) return;
    const differ = a.trim().toLowerCase() !== c.trim().toLowerCase();
    const tr = tag("tr", { className: differ ? "dup-differ" : "" }, tag("th", { scope: "row" }, label), tag("td", {}, a || "—"), tag("td", {}, c || "—"));
    tr.dataset["field"] = label;
    body.append(tr);
  };
  for (const { key, kind } of FIELDS) {
    if (key === "series_index") continue;
    const v = (m: MetaSource): string => {
      if (key === "description") return plainText(fieldValue(m, key, kind));
      if (key === "series") return m.Series ? `${m.Series}${m.SeriesIndex ? ` #${m.SeriesIndex}` : ""}` : "";
      if (key === "rating") return ratingLabel(fieldValue(m, key, kind));
      if (key === "languages") return metaList(m, key).map(languageName).join(", ");
      if (key === "identifiers") return (m.Identifiers ?? []).map((i) => (i.Scheme ? `${i.Scheme}: ${i.Value}` : i.Value)).join(", ");
      return fieldValue(m, key, kind);
    };
    row(FIELD_LABELS[key], v(lib), v(adding));
  }
  row("Formats", (b.formats ?? []).join(", "), formats.join(", "));
  table.append(body);
  return tag("section", { className: "dup-compare" },
    tag("p", { className: "dup-why" }, `“${b.title}”${why ? ` · ${why}` : ""}`),
    table);
}

// ---------------------------------------------------------------------------
// Compare: pre-existing ("current") metadata vs what's in the form now
// ---------------------------------------------------------------------------

const FIELD_LABELS: Record<FieldKey, string> = {
  title: "Title",
  creators: "Authors",
  publisher: "Publisher",
  rating: "Rating",
  series: "Series",
  series_index: "Number in series",
  date: "Publication date",
  languages: "Languages",
  subjects: "Tags",
  identifiers: "Identifiers",
  description: "Description",
};

function listDiff(before: string[], after: string[]) {
  const b = new Set(before.map((x) => x.toLowerCase()));
  const a = new Set(after.map((x) => x.toLowerCase()));
  const added = after.filter((x) => !b.has(x.toLowerCase()));
  const removed = before.filter((x) => !a.has(x.toLowerCase()));
  const reordered =
    !added.length && !removed.length &&
    before.map((x) => x.toLowerCase()).join("\n") !== after.map((x) => x.toLowerCase()).join("\n");
  return { added, removed, reordered, before, after };
}

export function computeChanges(current: MetaSource | null, values: FormValues): Change[] {
  const changes: Change[] = [];
  for (const { key, kind } of FIELDS) {
    const label = FIELD_LABELS[key] || key;
    if (kind === "list") {
      const after = key === "creators" ? splitAuthors(values.creators) : parseList(values[key as TextKey]);
      const d = listDiff(metaList(current, key), after);
      if (d.added.length || d.removed.length || d.reordered) changes.push({ key, label, kind: "list", ...d });
    } else if (kind === "identifiers") {
      const fmt = (scheme: string, value: string): string => `${scheme || "(no type)"}: ${value}`;
      const before = (current?.Identifiers || []).map((i) => fmt(i.Scheme, i.Value));
      const after = (values.identifiers || []).map((i) => fmt(i.scheme, i.value));
      const d = listDiff(before, after);
      if (d.added.length || d.removed.length) changes.push({ key, label, kind: "list", ...d, reordered: false });
    } else {
      const before = (current ? fieldValue(current, key, kind) : "").trim();
      const after = (values[key as TextKey] || "").trim();
      // An unparseable stored date shows as an empty date input and is kept
      // by the server, so an empty field there isn't a change.
      if (kind === "date" && !after && before && !/^\d{4}-\d{2}-\d{2}$/.test(before)) continue;
      if (before !== after) {
        const show = key === "rating" ? ratingLabel : (v: string): string => v;
        changes.push({ key, label, kind: "string", before: show(before), after: show(after) });
      }
    }
  }
  const form = document.querySelector<HTMLFormElement>("#metadata-form");
  if (form) {
    for (const c of customChanges(form, values.custom)) changes.push({ key: "custom", kind: "string", ...c });
  }
  return changes;
}

function el(tag: keyof HTMLElementTagNameMap, cls?: string, text?: string): HTMLElement {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function renderChanges(changes: Change[], { compact = false }: { compact?: boolean } = {}): HTMLElement[] {
  if (changes.length === 0) {
    return [el("p", "compare-empty", compact ? "No changes from current." : "No changes from the current metadata.")];
  }
  return changes.map((c) => {
    const row = el("section", compact ? "compare-row compact" : "compare-row");
    row.append(el("h3", "compare-field", compact ? "Changes vs current" : c.label));
    if (c.kind === "list") {
      const items = el("div", "compare-items");
      for (const x of c.removed) items.append(el("span", "compare-chip removed", x));
      for (const x of c.added) items.append(el("span", "compare-chip added", x));
      if (c.reordered) items.append(el("span", "compare-note", `Order: ${c.before.join(", ")} → ${c.after.join(", ")}`));
      row.append(items);
    } else {
      const grid = el("div", "compare-grid");
      grid.append(
        el("span", "compare-label", "Before"),
        el("div", "compare-before", c.before || "(empty)"),
        el("span", "compare-label", "After"),
        el("div", "compare-after", c.after || "(empty)"),
      );
      row.append(grid);
    }
    return row;
  });
}

/**
 * The library's three commonest languages as one-click pills under the
 * Languages field ("English" rather than typing "eng"). A language the book
 * already has, under any code, isn't offered.
 */
function mountCommonLanguages(form: HTMLFormElement, chips: ChipInput): void {
  const row = tag("div", { className: "common-languages", hidden: true });
  chips.after(row);
  let common: { code: string; count: number }[] = [];

  const render = (): void => {
    const have = new Set(chips.activeValues().map(languageKey));
    const offer = common.filter((c) => !have.has(languageKey(c.code)));
    row.hidden = offer.length === 0;
    row.replaceChildren(
      tag("span", { className: "common-languages-label" }, "Common:"),
      ...offer.map((c) => {
        const name = languageName(c.code);
        const b = tag(
          "button",
          { type: "button", className: "meta-source-btn", title: `Add ${name} (${c.code}): ${c.count} book${c.count === 1 ? "" : "s"} in the library` },
          `+ ${name}`,
        );
        b.addEventListener("click", () => chips.addValue(c.code));
        return b;
      }),
    );
  };

  void Promise.all([
    fetch("/api/groups/language/values").then((r): Promise<ValueSuggestion[]> | ValueSuggestion[] => (r.ok ? r.json() : [])),
    loadLanguageCodes(),
  ])
    .then(([values]) => {
      // "en" and "eng" are one language: their books count together.
      const byKey = new Map<string, { code: string; count: number }>();
      for (const v of values) {
        if (!v.count || languageKey(v.value) === "und" || languageKey(v.value) === "c") continue;
        const k = languageKey(v.value);
        const c = byKey.get(k) ?? { code: preferredLanguageCode(v.value), count: 0 };
        c.count += v.count;
        byKey.set(k, c);
      }
      common = [...byKey.values()].sort((a, b) => b.count - a.count).slice(0, 3);
      render();
    })
    .catch(() => {}); // no pills; typing still works

  // The chips change by typing, the pills under the field, and Undo.
  form.addEventListener("input", render);
  form.addEventListener("click", () => requestAnimationFrame(render));
}

// form must already exist in the DOM with inputs named per FIELDS
// and a `.meta-source-buttons[data-field="key"]` container next to each one.
// For a book waiting in the import queue (book.pending), applying adds it to
// the library with the form's values, changed or not.
export async function mountMetadataEditor(book: BookTarget, form: HTMLFormElement): Promise<MetaSource[] | undefined> {
  const statusEl = maybeId("edit-status");
  const saveBtn = maybeId("btn-save", HTMLButtonElement) ?? form.querySelector<HTMLButtonElement>('button[type="submit"]');
  const headerTitle = maybeId("edit-header-title");
  const ratingInput = form.querySelector<HTMLInputElement>('input[name="rating"]');
  const ratingStars = maybeId("edit-rating-stars");
  // Before the fields are filled, so the stars follow the rating's value.
  if (ratingInput && ratingStars) mountStarRating(ratingStars, ratingInput);
  // Editing books one by one (edit-queue.ts): Apply saves and opens the next.
  const inQueue = !book.pending && !book.merge && !book.suggest ? queuePosition(book.id) : null;
  if (inQueue) {
    mountQueueBar(form, inQueue);
    if (saveBtn) saveBtn.textContent = inQueue.next ? "Apply & next" : "Apply & finish";
  }
  const applyLabel = saveBtn?.textContent ?? "Apply Changes";
  // A waiting book can always be added, and books always merged: changed or not.
  const always = book.pending || !!book.merge;

  try {
    // Tags and languages are edited as chips over their (hidden) inputs.
    const languages = {
      // Chips read "English (eng)"; suggestions prefer the 3-letter code and
      // skip languages the book already has under any code ("en" vs "eng").
      labelFor: languageChipLabel,
      canonical: preferredLanguageCode,
      key: languageKey,
    };
    const chipFields: {
      name: string;
      placeholder: string;
      category: string;
      placeholders: string[];
      chooseSplit?: boolean;
      lang?: typeof languages;
    }[] = [
      // Tags: split on any separator, like the bulk editor's "Split tags…".
      { name: "subjects", placeholder: "Add tags (comma separated)…", category: "tag", placeholders: [], chooseSplit: true },
      // "und" (undetermined) and "C" (the POSIX locale, which PDF tools often
      // write) disappear as soon as a real language is added.
      { name: "languages", placeholder: "e.g. eng, fra, deu", category: "language", placeholders: ["und", "c"], lang: languages },
    ];
    const chipInputs = chipFields
      .map(({ name, placeholder, category, placeholders, chooseSplit, lang }) => {
        const backing = form.querySelector<HTMLInputElement>(`[name="${name}"]`);
        if (!backing) return null;
        const chips = createChipInput(backing, { placeholder, placeholders, chooseSplit, ...(lang && { labelFor: lang.labelFor }) });
        attachSuggest(chips.textInput, {
          category,
          multi: true,
          exclude: chips.activeValues,
          ...(lang && { canonical: lang.canonical, key: lang.key }),
          onPick: () => chips.commitPending(), // picking a suggestion adds it
        });
        if (lang) {
            void loadLanguageCodes().then(() => chips.rerender());
            mountCommonLanguages(form, chips);
        }
        return chips;
      })
      .filter((c): c is ChipInput => c !== null);

    // Description: formatted preview + raw HTML tabs over the textarea.
    const descriptionInput = form.querySelector<HTMLTextAreaElement>('[name="description"]');
    const descEditor = descriptionInput ? createDescriptionEditor(descriptionInput) : null;
    mountCustomFields(form); // the library's custom columns (custom-fields.ts)
    const subjectsInput = form.querySelector<HTMLInputElement>('[name="subjects"]');
    if (subjectsInput) mountTagCleanup(form, subjectsInput, descriptionInput);

    // Library-backed suggestions for the plain list/single-value fields.
    const creatorsInput = form.querySelector<HTMLInputElement>('[name="creators"]');
    if (creatorsInput) {
      attachSuggest(creatorsInput, { category: "author", multi: true, separators: "&" });
      // Authors written another way ("Hailu, Gebreyesus; Negash, Ghirmai", or
      // "Last, First") are saved as written; Split rewrites them, only when
      // clicked (the "current" pill undoes it).
      const splitNote = maybeId("creators-split");
      const splitBtn = maybeId("btn-split-authors", HTMLButtonElement);
      const splitPreview = maybeId("creators-split-preview");
      if (splitNote && splitBtn && splitPreview) {
        creatorsInput.addEventListener("input", () => {
          const asIs = splitAuthors(creatorsInput.value);
          const tidy = tidyAuthors(creatorsInput.value);
          splitNote.hidden = joinAuthors(tidy) === joinAuthors(asIs);
          splitBtn.textContent = tidy.length > asIs.length ? `Split into ${tidy.length} authors` : "First name first";
          splitPreview.textContent = joinAuthors(tidy);
        });
        splitBtn.addEventListener("click", () => {
          creatorsInput.value = joinAuthors(tidyAuthors(creatorsInput.value));
          creatorsInput.dispatchEvent(new Event("input", { bubbles: true }));
        });
      }
    }
    const publisherInput = form.querySelector<HTMLInputElement>('[name="publisher"]');
    if (publisherInput) attachSuggest(publisherInput, { category: "publisher" });
    const seriesInput = form.querySelector<HTMLInputElement>('[name="series"]');
    if (seriesInput) attachSuggest(seriesInput, { category: "series" });

    // Swap title and author (often mixed up in imported metadata). Firing
    // "input" on both updates the edited markers, diffs and unsaved guard.
    const titleInput = form.querySelector<HTMLInputElement>('[name="title"]');
    maybeId("swap-title-author")?.addEventListener("click", () => {
      if (!titleInput || !creatorsInput) return;
      [titleInput.value, creatorsInput.value] = [creatorsInput.value, titleInput.value];
      for (const input of [titleInput, creatorsInput]) input.dispatchEvent(new Event("input", { bubbles: true }));
    });

    const commitPending = (): void => chipInputs.forEach((c) => c.commitPending());

    const metas = await fetchMetas(book);
    const editor = populateMetadataForm(form, metas, { applyOnAccept: !book.pending });
    // Suggesting, the note to the editors counts too (sent with the form: book.extra).
    const snapshot = (): string => JSON.stringify(book.suggest ? [collectValues(form), book.extra?.()] : collectValues(form));
    let currentBaseline = snapshot();
    // Suggesting again or reviewing a suggestion: start from its values.
    if (book.startFrom && metas.some((m) => m.Format === book.startFrom)) editor.useSource(book.startFrom);

    const currentIsbn = (): string => form.querySelector<HTMLInputElement>('[name="identifier_isbn"]')?.value.trim() ?? "";

    // WorldCat often has good descriptions: put its ISBN link in the
    // description editor's toolbar too, following the form's ISBN field.
    const descTools = descEditor?.querySelector(".desc-tools");
    if (descTools) {
      const descWorldcat = worldcatLink("desc-tool desc-worldcat");
      descTools.append(descWorldcat.link);
      const syncDescWorldcat = (): void => descWorldcat.sync(currentIsbn());
      syncDescWorldcat();
      form.addEventListener("input", syncDescWorldcat);
      form.addEventListener("click", () => requestAnimationFrame(syncDescWorldcat));
    }

    // Find ISBNs in the book's files; look the book up online.
    mountIsbnTools({
      book,
      form,
      currentIsbn,
      titleAndAuthor: () => ({
        title: titleInput?.value.trim() ?? "",
        author: tidyAuthors(creatorsInput?.value)[0] ?? "", // a search hint, not saved
      }),
      useIsbn: editor.useIsbn,
      adoptUnlabeledIsbn: editor.adoptUnlabeledIsbn,
      addSource: editor.addSource,
      removeSource: editor.removeSource,
      preview: editor.preview,
      acceptAll: editor.acceptAll,
    });

    // Keep any open per-field diffs in sync with further edits.
    let diffFrame = 0;
    const scheduleDiffRefresh = (): void => {
      if (!openDiffs.size || diffFrame) return;
      diffFrame = requestAnimationFrame(() => {
        diffFrame = 0;
        refreshOpenDiffs();
      });
    };
    form.addEventListener("input", scheduleDiffRefresh);
    form.addEventListener("click", scheduleDiffRefresh);

    const compareBtn = maybeId("btn-compare");
    const compareDialog = maybeId("compare-dialog", HTMLDialogElement);
    if (compareBtn && compareDialog) {
      closeOnBackdropClick(compareDialog);
      compareBtn.addEventListener("click", () => openCompare({ leaving: false }));
    }

    /**
     * leaving: opened because the user cancelled the browser's "leave page?"
     * prompt — title and footer ask whether to apply the unapplied changes.
     */
    function openCompare({ leaving }: { leaving: boolean }): void {
      if (!compareDialog) return;
      commitPending();
      const current = metas.find((m) => m.Format === "current") || null;
      maybeId("compare-body")?.replaceChildren(...renderChanges(computeChanges(current, collectValues(form))));
      const title = maybeId("compare-title");
      if (title) title.textContent = leaving
        ? "You have unapplied changes"
        : "Changes vs current metadata";
      const footer = document.getElementById("compare-leave-actions");
      if (footer) footer.hidden = !leaving;
      if (!compareDialog.open) compareDialog.showModal();
    }

    maybeId("compare-apply")?.addEventListener("click", () => {
      compareDialog?.close();
      form.requestSubmit(); // same path as Apply Changes
    });

    // -----------------------------------------------------------------------
    // Unapplied-changes guard. "Dirty" = form differs from what was loaded or
    // last applied, or there's half-typed text in a chip box.
    // -----------------------------------------------------------------------
    let baseline = snapshot();
    let saving = false;
    let added = false; // a waiting book, now in the library
    // Discarded from the import queue (the page's Discard): nothing left to lose.
    form.addEventListener("metadata-discarded", () => {
      added = true;
    });
    // Off to add this book's files to a library book, with its edits: no
    // "leave page?" prompt. Back again (bfcache): the guard is back on.
    let handedOver = false;
    window.addEventListener("pageshow", () => {
      handedOver = false;
    });
    const hasPendingChips = (): boolean => chipInputs.some((c) => c.textInput.value.trim());
    const isDirty = (): boolean =>
      !saving && !added && !handedOver && (hasPendingChips() || snapshot() !== baseline);
    // Reviewing a suggestion pre-applies it: Apply/Accept is enabled when the
    // form differs from the book's current values, even before manual edits.
    const canApply = (): boolean =>
      !saving && !added && (hasPendingChips() || snapshot() !== (!book.suggest && book.startFrom ? currentBaseline : baseline));

    // Apply Changes is only for changes the admin made: off until the form
    // differs from what was loaded (what the editor itself filled in or tidied
    // is part of that), and off again when the changes are undone.
    const updateApply = (): void => {
      if (!saveBtn || saving || always) return;
      const dirty = canApply();
      saveBtn.disabled = !dirty;
      saveBtn.title = dirty ? "" : book.suggest ? "Nothing to send: no field has been changed" : "Nothing to apply: no field has been changed";
    };
    let applyFrame = 0;
    const scheduleApply = (): void => {
      if (applyFrame) return;
      applyFrame = requestAnimationFrame(() => {
        applyFrame = 0;
        updateApply();
      });
    };
    for (const type of ["input", "change", "click"]) form.addEventListener(type, scheduleApply);
    updateApply();

    window.addEventListener("beforeunload", (e) => {
      if (!isDirty()) return;
      e.preventDefault();
      e.returnValue = ""; // older browsers need this to show the prompt
      // Timers are paused while the browser's prompt is open. "Leave" unloads
      // the page so this never runs; "Cancel" (stay) runs it and we show what
      // would have been lost, offering to apply it.
      setTimeout(() => openCompare({ leaving: true }), 100);
    });

    const current = metas.find((m) => m.Format === "current") || metas[0];
    if (current && headerTitle) {
      headerTitle.textContent = current.Title || "Untitled Book";
    }
    const headerAuthor = maybeId("edit-header-author");
    if (current && headerAuthor) headerAuthor.textContent = joinAuthors(metaList(current, "creators"));
    const headerIsbn = maybeId("edit-header-isbn");
    const isbn = current?.Identifiers?.find((i) => i.Scheme.trim().toLowerCase() === "isbn" && i.Value.trim())?.Value.trim();
    const isbnBadge = headerIsbn?.querySelector(".uuid-badge");
    if (headerIsbn && isbnBadge && isbn) {
      // A link to the ISBN on WorldCat, when it's an ISBN's shape.
      const href = worldcatIsbnUrl(isbn);
      const badge = href
        ? tag("a", { className: "uuid-badge", href, target: "_blank", rel: "noopener noreferrer", title: "Look this ISBN up on WorldCat" }, isbn)
        : tag("span", { className: "uuid-badge" }, isbn);
      isbnBadge.replaceWith(badge);
      headerIsbn.hidden = false;
    }

    let overrideNext = false;
    let placeholdersNext: "" | "all" | "none" = "";
    /** The book matches several placeholders: which, and whether it replaces them all or none. */
    const showPlaceholders = (err: PlaceholdersError, override: boolean) => {
      if (!statusEl) return;
      statusEl.className = "edit-status pending";
      const list = document.createElement("ul");
      for (const p of err.placeholders) {
        const link = document.createElement("a");
        link.href = `/missing/${encodeURIComponent(p.uuid)}`;
        link.target = "_blank";
        link.textContent = p.title;
        const li = document.createElement("li");
        const where = p.series ? ` — ${p.series}${p.index ? ` #${p.index}` : ""}` : "";
        li.append(link, `${p.authors ? ` by ${p.authors}` : ""}${where} (${p.why})`);
        list.append(li);
      }
      const choice = (label: string, value: "all" | "none") => {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "btn-standard btn-override";
        b.textContent = label;
        b.addEventListener("click", () => {
          placeholdersNext = value;
          overrideNext = override; // past the duplicate check already, if it was
          form.requestSubmit();
        });
        return b;
      };
      const box = document.createElement("div");
      box.className = "ph-choice";
      const buttons = document.createElement("div");
      buttons.className = "ph-choice-buttons";
      buttons.append(choice(`Add, replacing all ${err.placeholders.length}`, "all"), choice("Add, replacing none", "none"));
      box.append(`⚠ Not added yet: it matches ${err.placeholders.length} placeholders. Adding it replaces the ones you choose.`, list, buttons);
      statusEl.replaceChildren(box);
    };
    /** The book looks already in the library: say which, and offer to add it anyway. */
    const showDuplicate = (err: DuplicateError) => {
      if (!statusEl) return;
      statusEl.className = err.sameFile ? "edit-status error" : "edit-status pending";
      const names = err.check.books
        .map((b) => `“${b.title}”${b.authors?.length ? ` by ${b.authors.join(" & ")}` : ""}`)
        .join(", ");
      if (book.adding) {
        // New files for a book: one of them is already another book's.
        statusEl.textContent = `✕ Not added: the library already has this file, in ${names}. Merge that book into this one instead: `;
        for (const b of err.check.books.filter((d) => d.same_file)) {
          const link = document.createElement("a");
          link.className = "status-link";
          link.href = `/book/merge?ids=${encodeURIComponent(book.id)},${encodeURIComponent(b.uuid)}&keep=${encodeURIComponent(book.id)}`;
          link.textContent = `Merge “${b.title}” into this book`;
          statusEl.append(link, " ");
        }
        return;
      }
      statusEl.textContent = err.sameFile
        ? `✕ Not added: the library already has this file (${names}). Discard it from the queue instead. `
        : `⚠ Not added: possibly already in the library as ${names}. `;
      // Adding it again can't work: the button says so.
      if (err.sameFile) saveBtn?.classList.add("btn-blocked");
      if (!dupDialog) return;
      const again = document.createElement("button");
      again.type = "button";
      again.className = "btn-standard btn-override";
      again.textContent = err.sameFile ? "Why?" : "Compare…";
      again.addEventListener("click", () => void openDuplicate(err.check));
      statusEl.append(again);
      void openDuplicate(err.check);
    };

    // "Possibly already in the library": the book being added beside each
    // library book it may be, before adding it anyway.
    const dupDialog = maybeId("duplicate-dialog", HTMLDialogElement);
    /** The book being added, as the form has it now. */
    const addingNow = (): MetaSource => {
      const values = collectValues(form);
      return {
        Format: "adding", FileName: "",
        Title: values.title ?? "", Creators: splitAuthors(values.creators ?? ""),
        Description: values.description ?? "", Publisher: values.publisher ?? "", Date: values.date ?? "",
        Languages: parseList(values.languages ?? ""), Subjects: parseList(values.subjects ?? ""),
        Identifiers: (values.identifiers ?? []).map((i) => ({ Scheme: i.scheme, Value: i.value, ID: i.id })),
        Series: values.series ?? "", SeriesIndex: values.series ? values.series_index ?? "" : "",
        Rating: Number(values.rating) || 0,
      };
    };
    if (dupDialog) closeOnBackdropClick(dupDialog);
    maybeId("duplicate-add")?.addEventListener("click", () => {
      dupDialog?.close();
      overrideNext = true;
      form.requestSubmit();
    });
    // The review's edits, offered in the library book's editor.
    const handOverEdits = (): void => {
      const importId = form.dataset["import"];
      if (!importId) return;
      try {
        localStorage.setItem(importEditsKey(importId), JSON.stringify(addingNow()));
      } catch {
        /* storage blocked: its files' metadata is still offered */
      }
    };
    maybeId("duplicate-edit")?.addEventListener("click", handOverEdits);
    // The page's own "Possibly already in the library" note (web/edit-duplicates.ts
    // redraws it): Compare… opens the dialog without adding first, and
    // "Merge into it" goes to the merge editor with the review's edits.
    const dupNote = form.dataset["import"] ? maybeId("duplicate-note") : null;
    dupNote?.addEventListener("click", async (e) => {
      if (!(e.target instanceof Element)) return;
      if (e.target.closest("a.duplicate-merge")) {
        handOverEdits();
        handedOver = true;
        return;
      }
      const btn = e.target.closest<HTMLButtonElement>("#duplicate-compare");
      if (!btn) return;
      const values = collectValues(form);
      const params = new URLSearchParams({ title: values.title ?? "", creators: values.creators ?? "" });
      btn.disabled = true;
      try {
        const res = await fetch(`/import/${encodeURIComponent(form.dataset["import"] ?? "")}/duplicates?${params}`, { credentials: "same-origin" });
        if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
        const check = (await res.json()) as DuplicateCheck;
        if (check.books?.length) await openDuplicate(check);
        else if (statusEl) {
          statusEl.className = "edit-status pending";
          statusEl.textContent = "No longer looks like a library book: nothing to compare.";
        }
      } catch (err) {
        if (statusEl) {
          statusEl.className = "edit-status error";
          statusEl.textContent = `✕ ${errorMessage(err)}`;
        }
      } finally {
        btn.disabled = false;
      }
    });
    maybeId("duplicate-split")?.addEventListener("click", async (e) => {
      const btn = e.currentTarget as HTMLButtonElement;
      const values = collectValues(form);
      btn.disabled = true;
      try {
        const res = await fetch(`/import/${encodeURIComponent(form.dataset["import"] ?? "")}/discard-identical`, {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({ title: values.title ?? "", creators: values.creators ?? "" }),
        });
        if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
        const { url } = (await res.json()) as { url: string };
        added = true; // nothing unsaved to warn about: these files are gone or elsewhere
        location.assign(url.startsWith("/") && !url.startsWith("//") ? url : "/import");
      } catch (err) {
        btn.disabled = false;
        dupDialog?.close();
        if (statusEl) {
          statusEl.className = "edit-status error";
          statusEl.textContent = `✕ ${errorMessage(err)}`;
        }
      }
    });
    maybeId("duplicate-discard")?.addEventListener("click", () => {
      dupDialog?.close();
      maybeId("btn-discard")?.click(); // asks first
    });
    const openDuplicate = async (check: DuplicateCheck): Promise<void> => {
      if (!dupDialog) return;
      const adding = addingNow();
      const formats = (dupDialog.dataset["formats"] ?? "").split(",").filter(Boolean).map((f) => f.toUpperCase());
      const cover = maybeId("edit-cover-img", HTMLImageElement)?.getAttribute("src") ?? "";
      const sections = await Promise.all(check.books.map(async (b) => {
        let lib: MetaSource | null = null;
        try {
          const res = await fetch(`/metadata/${encodeURIComponent(b.uuid)}`, { credentials: "same-origin" });
          const metas = res.ok ? ((await res.json()) as MetaSource[] | null) : null;
          lib = metas?.find((m) => m.Format === "current") ?? null;
        } catch { /* shown with what the check says */ }
        lib ??= { Format: "current", FileName: "", Title: b.title, Creators: b.authors, Description: "", Publisher: "", Date: "",
          Languages: null, Subjects: null, Identifiers: null };
        return duplicateComparison(b, lib, adding, formats, cover);
      }));
      const same = check.books.filter((b) => b.same_file);
      const blocked = same.length > 0;
      // The library's book says something else than this one: offer to
      // correct it there, with this one's metadata to pick from.
      const importId = form.dataset["import"];
      const editLink = maybeId("duplicate-edit", HTMLAnchorElement);
      const differing = blocked && importId
        ? check.books.find((b, i) => b.same_file && sections[i]?.querySelector('tr.dup-differ:not([data-field="Formats"])'))
        : undefined;
      if (editLink) {
        editLink.hidden = !differing;
        if (differing && importId) editLink.href = `/book/edit/${encodeURIComponent(differing.uuid)}?import=${encodeURIComponent(importId)}`;
      }
      maybeId("duplicate-body")?.replaceChildren(...sections);
      const many = check.books.length === 1 ? "" : ` (${check.books.length} books)`;
      const title = maybeId("duplicate-title");
      if (title) title.textContent = blocked ? "Already in the library" : `Possibly already in the library${many}`;
      const intro = maybeId("duplicate-intro");
      if (intro) {
        intro.hidden = !blocked;
        const files = [...new Set(same.flatMap((b) => b.same_files ?? []))].join(", ");
        const where = same.map((b) => `“${b.title}”`).join(", ");
        intro.textContent = blocked
          ? `${files || "One of this book's files"} is byte for byte the same as a file of ${where}. A file the library already has can't be added again, whatever the metadata says.`
          : "";
      }
      // Its other formats, which the library hasn't got: added to the book
      // that has the rest, the identical ones discarded.
      const identical = new Set(same.flatMap((b) => b.same_files ?? []));
      const files = [...(maybeId("duplicate-files")?.querySelectorAll<HTMLElement>("li") ?? [])]
        .map((li) => ({ name: li.dataset["name"] ?? "", format: (li.dataset["format"] ?? "").toUpperCase() }));
      const rest = files.filter((f) => !identical.has(f.name));
      const holders = [...new Map(same.map((b) => [b.uuid, b])).values()];
      const split = maybeId("duplicate-split", HTMLButtonElement);
      if (split) {
        split.hidden = !blocked || !rest.length || !form.dataset["import"];
        const gone = files.filter((f) => identical.has(f.name)).map((f) => f.format).join(", ");
        const kept = rest.map((f) => f.format).join(", ");
        split.textContent = holders.length === 1
          ? `Discard ${gone}, add ${kept} to “${holders[0]!.title}”`
          : `Discard ${gone}, keep ${kept}`;
      }
      // Maybe the same book in another format: add its files to that one,
      // in the merge editor, then back to the queue.
      const mergeInto = maybeId("duplicate-merge");
      const targets = blocked || !importId ? [] : check.books;
      mergeInto?.replaceChildren(...targets.map((b) => {
        const link = tag("a", {
          className: "btn-standard btn-primary",
          href: `/book/add-format/${encodeURIComponent(b.uuid)}/${encodeURIComponent(importId ?? "")}`,
          title: `Add this book's files to “${b.title}”: pick each field's value and which file to keep where both have one, then back to the import queue`,
        }, targets.length === 1 ? "Merge into it" : `Merge into “${b.title}”`);
        link.addEventListener("click", () => {
          handOverEdits();
          handedOver = true;
        });
        return link;
      }));
      const add = maybeId("duplicate-add");
      const discard = maybeId("duplicate-discard");
      if (add) {
        add.hidden = blocked;
        add.className = targets.length ? "btn-standard btn-secondary" : "btn-standard btn-primary";
      }
      if (discard) {
        discard.hidden = !blocked || !maybeId("btn-discard");
        discard.textContent = rest.length ? "Discard all" : "Discard from queue";
      }
      if (!dupDialog.open) dupDialog.showModal();
      (blocked ? (split && !split.hidden ? split : discard) : mergeInto?.querySelector("a") ?? add)?.focus();
    };

    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      commitPending(); // half-typed tag/language text is never dropped
      // Every way to apply (the button, Enter, Accept all, the leave prompt)
      // comes here: nothing changed, nothing saved.
      if (!always && !canApply()) {
        if (statusEl) {
          statusEl.className = "edit-status pending";
          statusEl.textContent = book.suggest ? "Nothing to send: no field has been changed." : "Nothing to apply: no field has been changed.";
        }
        updateApply();
        return;
      }
      const values = collectValues(form);

      // The label as it is now: adding files, it follows the file choices.
      const label = saveBtn?.textContent ?? applyLabel;
      if (saveBtn) {
        saveBtn.disabled = true;
        saveBtn.textContent = book.suggest ? "Sending…" : book.adding ? "Saving…" : book.merge ? "Merging…" : book.pending ? "Adding…" : "Applying Changes…";
      }
      if (statusEl) {
        statusEl.className = "edit-status pending";
        statusEl.textContent = book.suggest
          ? "Sending your suggestion…"
          : book.adding
          ? "Saving the files to the book…"
          : book.merge
          ? "Merging the books…"
          : book.pending ? "Adding the book to the Calibre library…" : "Saving metadata to Calibre library…";
      }

      // "Add anyway" on a possible duplicate: this one submit only.
      const override = overrideNext;
      overrideNext = false;
      const placeholders = placeholdersNext;
      placeholdersNext = "";
      try {
        saving = true;
        const result = await applyValues(book, values, { override, placeholders });
        baseline = JSON.stringify(values); // applied: nothing unsaved now
        currentBaseline = baseline;
        markCustomSaved(values.custom);
        added = true;
        if (statusEl) {
          statusEl.className = "edit-status success";
          statusEl.textContent = book.suggest
            ? "✓ Sent: an editor will look at it. Opening your contributions…"
            : book.adding
            ? book.fromQueue ? "✓ Added. Back to the import queue…" : "✓ Added. Opening the book…"
            : book.merge
            ? "✓ Merged. Opening the book…"
            : inQueue
            ? inQueue.next ? "✓ Metadata applied. Opening the next book…" : "✓ Metadata applied. Back to the table…"
            : !book.pending
            ? "✓ Metadata applied. Opening the book…"
            : result.next ? "✓ Added to the library. Opening the next book to review…" : "✓ Added to the library. Opening the book…";
        }
        form.dispatchEvent(
          new CustomEvent("metadata-applied", { detail: result }),
        );
        if (result.warning && statusEl) {
          // Stay, so the problem is read; the merged book is a link away.
          statusEl.className = "edit-status error";
          statusEl.textContent = `⚠ ${result.warning} `;
          const link = document.createElement("a");
          link.className = "status-link";
          link.href = `/book/get/${encodeURIComponent(result.uuid)}`;
          link.textContent = book.adding ? "Open the book" : "Open the merged book";
          statusEl.append(link);
        } else if (book.suggest) {
          location.assign("/me/contributions#suggestions");
        } else if (book.fromQueue) {
          location.assign("/import");
        } else if (inQueue) {
          location.assign(queueNextUrl(result.uuid, result.title));
        } else if (book.pending && result.next) {
          // On through the queue; the next page says what was just added.
          location.assign(`/import/${encodeURIComponent(result.next)}?added=${encodeURIComponent(result.uuid)}`);
        } else {
          // The book page with the changes (?applied= skips its 30s cache).
          location.assign(`/book/get/${encodeURIComponent(result.uuid)}?applied=${Date.now()}`);
        }
      } catch (err) {
        if (err instanceof DuplicateError && statusEl) {
          showDuplicate(err);
          return;
        }
        if (err instanceof PlaceholdersError && statusEl) {
          showPlaceholders(err, override);
          return;
        }
        if (err instanceof ChangedElsewhereError && statusEl) {
          // Nothing was saved, and the form is left as it is: the book as
          // it is now opens beside it, to compare before reloading.
          statusEl.className = "edit-status error";
          statusEl.textContent = `✕ ${err.message} `;
          const link = document.createElement("a");
          link.className = "status-link";
          link.href = `/book/get/${encodeURIComponent(book.id)}`;
          link.target = "_blank";
          link.rel = "noopener";
          link.textContent = "See the book as it is now";
          statusEl.append(link);
          return;
        }
        console.error("Apply metadata failed:", err);
        if (statusEl) {
          statusEl.className = "edit-status error";
          statusEl.textContent = book.suggest
            ? `✕ Couldn't send it: ${errorMessage(err)}`
            : book.adding
            ? `✕ Couldn't add the files: ${errorMessage(err)}`
            : book.merge
            ? `✕ Couldn't merge the books: ${errorMessage(err)}`
            : `✕ Failed to apply metadata: ${errorMessage(err)}`;
        }
      } finally {
        saving = false; // a failed apply leaves the changes unsaved (guard back on)
        if (saveBtn) {
          saveBtn.textContent = label;
          // A waiting book is gone from the queue once added: no second click.
          if (always) saveBtn.disabled = added;
        }
        updateApply();
      }
    });

    return metas;
  } catch (err) {
    console.error("Failed to load metadata options:", err);
    if (statusEl) {
      statusEl.className = "edit-status error";
      statusEl.textContent = `Failed to load book metadata: ${errorMessage(err)}`;
    }
  }
}
