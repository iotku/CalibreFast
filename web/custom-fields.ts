// The library's custom columns in the metadata editor: the fieldsets
// templates/book-edit.html renders for them (custom-edit-field), read into
// what /metadata/<uuid>/apply takes (Go: opf.CustomValue), and compared
// with the book's values for "Compare changes".

import { createChipInput, parseList, type ChipInput } from "./chips.js";
import { createDescriptionEditor } from "./description.js";
import { joinAuthors, splitAuthors } from "./authors.js";
import { ratingLabel } from "./rating.js";

import type { CustomValue } from "./types.js";

export type { CustomValue };

/** A custom column that changed, for the compare views. */
export interface CustomChange {
  label: string;
  before: string;
  after: string;
}

/** The book's values as the page was loaded, or as last saved. */
const saved = new Map<string, CustomValue>();
/** The chip fields, whose half-typed text is added before reading. */
let chipInputs: ChipInput[] = [];

function fields(form: HTMLFormElement): HTMLFieldSetElement[] {
  return [...form.querySelectorAll<HTMLFieldSetElement>("fieldset[data-custom]")];
}

/** A text column's values from what was typed: "A & B" for names, "a, b" otherwise. */
function splitValues(f: HTMLFieldSetElement, text: string): string[] {
  if (!("multiple" in f.dataset)) return text.trim() ? [text.trim()] : [];
  if ("names" in f.dataset) return splitAuthors(text);
  return parseList(text);
}

function readField(f: HTMLFieldSetElement): CustomValue {
  const input = f.querySelector<HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement>("[data-custom-input]");
  const text = input?.value ?? "";
  switch (f.dataset["type"]) {
    case "text":
    case "enumeration": {
      const values = splitValues(f, text);
      return values.length ? { values } : {};
    }
    case "series": {
      const name = text.trim();
      if (!name) return {};
      const index = f.querySelector<HTMLInputElement>("[data-custom-index]")?.value.trim() || "1";
      return { values: [name], index };
    }
    default:
      return text.trim() ? { value: text.trim() } : {};
  }
}

/** The value as the compare view shows it. */
function show(f: HTMLFieldSetElement, v: CustomValue): string {
  const values = v.values ?? [];
  switch (f.dataset["type"]) {
    case "text":
    case "enumeration":
      return "names" in f.dataset ? joinAuthors(values) : values.join(", ");
    case "series":
      return values[0] ? `${values[0]} [${v.index || "1"}]` : "";
    case "bool":
      return v.value === "true" ? "Yes" : v.value === "false" ? "No" : "";
    case "rating":
      return v.value ? ratingLabel(v.value) : "";
    default:
      return v.value ?? "";
  }
}

const same = (f: HTMLFieldSetElement, a: CustomValue, b: CustomValue): boolean => show(f, a) === show(f, b);

/**
 * Sets up the custom columns' fields: chips for a column of several values
 * (as for tags), the description's editor for one of HTML. Remembers the
 * book's values, to tell what changed.
 */
export function mountCustomFields(form: HTMLFormElement): void {
  saved.clear();
  chipInputs = [];
  for (const f of fields(form)) {
    const label = f.dataset["custom"] ?? "";
    try {
      saved.set(label, JSON.parse(f.dataset["initial"] || "{}") as CustomValue);
    } catch {
      saved.set(label, {});
    }
    if ("readonly" in f.dataset) continue;
    const input = f.querySelector<HTMLInputElement | HTMLTextAreaElement>("[data-custom-input]");
    if (f.dataset["type"] === "text" && "multiple" in f.dataset && !("names" in f.dataset) && input instanceof HTMLInputElement) {
      chipInputs.push(createChipInput(input, { placeholder: "Add (comma separated)…" }));
    }
    if (f.dataset["type"] === "comments" && "html" in (input?.dataset ?? {}) && input instanceof HTMLTextAreaElement) {
      createDescriptionEditor(input);
    }
  }
}

/** The editable columns' values, to send; undefined without any. */
export function collectCustom(form: HTMLFormElement): Record<string, CustomValue> | undefined {
  chipInputs.forEach((c) => c.commitPending());
  const out: Record<string, CustomValue> = {};
  let any = false;
  for (const f of fields(form)) {
    if ("readonly" in f.dataset) continue;
    out[f.dataset["custom"] ?? ""] = readField(f);
    any = true;
  }
  return any ? out : undefined;
}

/** The columns whose value in custom differs from the book's. */
export function customChanges(form: HTMLFormElement, custom: Record<string, CustomValue> | undefined): CustomChange[] {
  if (!custom) return [];
  const changes: CustomChange[] = [];
  for (const f of fields(form)) {
    const label = f.dataset["custom"] ?? "";
    const now = custom[label];
    if (!now) continue;
    const before = saved.get(label) ?? {};
    if (!same(f, before, now)) {
      changes.push({ label: f.querySelector("legend")?.firstChild?.textContent?.trim() || label, before: show(f, before), after: show(f, now) });
    }
  }
  return changes;
}

/** After saving: what was sent is the book's now. */
export function markCustomSaved(custom: Record<string, CustomValue> | undefined): void {
  for (const [label, v] of Object.entries(custom ?? {})) saved.set(label, v);
}
