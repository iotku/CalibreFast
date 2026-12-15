// The library's custom columns in the bulk editor (web/library-edit.ts;
// Go: custom_columns.go): their cells' text, typing a value into a cell,
// and the bulk dialog's "Custom columns" section.

import { el } from "./dom.js";
import { splitAuthors } from "./authors.js";
import { ratingLabel } from "./rating.js";
import type { BulkCustomEdit, BulkEdit, CustomColumnDef, CustomValue, TableBook } from "./types.js";

/** The columns, from the page (Go: tableCustomColumns); none for the import queue. */
export const CUSTOM_COLUMNS: CustomColumnDef[] = (() => {
    const raw = document.querySelector<HTMLElement>(".lt-main")?.dataset["customColumns"];
    if (!raw) return [];
    try {
        const defs = JSON.parse(raw) as unknown;
        return Array.isArray(defs) ? (defs as CustomColumnDef[]) : [];
    } catch {
        return [];
    }
})();

/** The column key ("custom:genre") of a column. */
export const customKey = (def: CustomColumnDef): `custom:${string}` => `custom:${def.label}`;

/** The column a key names, if it's a custom one. */
export function customDef(key: string): CustomColumnDef | undefined {
    if (!key.startsWith("custom:")) return undefined;
    const label = key.slice("custom:".length);
    return CUSTOM_COLUMNS.find((d) => d.label === label);
}

export const customValue = (b: TableBook, def: CustomColumnDef): CustomValue => b.custom?.[def.label] ?? {};

const sep = (def: CustomColumnDef): string => (def.is_names ? " & " : ", ");

/** The cell's text: "Fantasy, Horror", "Whales [2]", "Yes", "3½ stars". */
export function customText(def: CustomColumnDef, v: CustomValue): string {
    const values = v.values ?? [];
    switch (def.datatype) {
        case "text":
        case "enumeration":
            return values.join(sep(def));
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

/** What a cell's box starts with: as customText, but a rating in stars ("3.5"). */
export function customEditText(def: CustomColumnDef, v: CustomValue): string {
    if (def.datatype === "rating") return v.value ? String(Number(v.value) / 2) : "";
    return customText(def, v);
}

/** The number a column sorts by, for numbers and ratings. */
export function customNum(def: CustomColumnDef, v: CustomValue): number | undefined {
    if (def.datatype !== "int" && def.datatype !== "float" && def.datatype !== "rating") return undefined;
    return v.value ? Number(v.value) : -Infinity;
}

/** The values a column of several holds, as chips. */
export const customItems = (def: CustomColumnDef, v: CustomValue): string[] => (def.datatype === "text" && def.multiple ? (v.values ?? []) : []);

/** Splits what was typed for a text column into its values. */
function typedValues(def: CustomColumnDef, text: string): string[] {
    if (!def.multiple) return text.trim() ? [text.trim()] : [];
    if (def.is_names) return splitAuthors(text);
    return text.split(",").map((s) => s.trim()).filter(Boolean);
}

/** The value typed in a cell ("Whales [2]", "yes", "3.5" stars). */
export function typedValue(def: CustomColumnDef, text: string): CustomValue {
    const t = text.trim();
    if (!t) return {};
    switch (def.datatype) {
        case "text":
        case "enumeration":
            return { values: typedValues(def, t) };
        case "series": {
            const m = /^(.*?)\s*\[\s*([^\]]*?)\s*\]$/.exec(t);
            return m ? { values: [m[1]!], index: m[2] || "1" } : { values: [t] };
        }
        case "rating":
            return { value: String(Math.round(Number(t) * 2)) };
        default:
            return { value: t };
    }
}

/** The bulk edit that sets the column to what was typed. */
export function customFieldEdit(def: CustomColumnDef, text: string): BulkEdit {
    return { custom: { [def.label]: { set: typedValue(def, text) } } };
}

/** The type of input a cell's box is, and what it says. */
export function customInputAttrs(def: CustomColumnDef): { type: string; title: string; placeholder?: string } {
    switch (def.datatype) {
        case "datetime":
            return { type: "date", title: `${def.name}: a date` };
        case "int":
        case "float":
            return { type: "number", title: `${def.name}: a number` };
        case "rating":
            return { type: "number", title: "Stars, 0 to 5; empty for none" };
        case "bool":
            return { type: "text", title: "Yes or no; empty for neither", placeholder: "yes / no" };
        case "series":
            return { type: "text", title: "The series and the book's number: Whales [2]. Empty: none.", placeholder: "Series [1]" };
        case "enumeration":
            return { type: "text", title: `One of: ${(def.enum_values ?? []).join(", ")}` };
        default:
            return { type: "text", title: def.multiple ? `Separated by ${def.is_names ? "&" : "commas"}. Empty: none.` : `${def.name}. Empty: none.` };
    }
}

/** A short account of a custom column edit, for the summary and failures. */
export function describeCustom(edits: Record<string, BulkCustomEdit> | undefined): string[] {
    const parts: string[] = [];
    for (const [label, e] of Object.entries(edits ?? {})) {
        const def = CUSTOM_COLUMNS.find((d) => d.label === label);
        const name = def?.name ?? label;
        if (e.set) {
            const text = def ? customText(def, e.set) : "";
            parts.push(text ? `${name} “${text}”` : `clear ${name}`);
        }
        if (e.add?.length) parts.push(`add ${e.add.map((v) => `“${v}”`).join(", ")} to ${name}`);
        if (e.remove?.length) parts.push(`remove ${e.remove.map((v) => `“${v}”`).join(", ")} from ${name}`);
    }
    return parts;
}

/**
 * The bulk dialog's custom columns: a "set" row for each editable one
 * (ticked by typing, like the dialog's others), and Add and Remove for a
 * column of several values. build() is what they ask for.
 */
export function mountBulkCustom(form: HTMLFormElement, before: Element, changed: () => void): { build(): Record<string, BulkCustomEdit> | undefined } {
    const defs = CUSTOM_COLUMNS.filter((d) => d.editable);
    const rows: { def: CustomColumnDef; on: HTMLInputElement; input: HTMLInputElement | HTMLSelectElement; add?: HTMLInputElement; remove?: HTMLInputElement }[] = [];
    if (!defs.length) return { build: () => undefined };
    const box = el("fieldset", { className: "lt-fieldset" }, el("legend", {}, "Custom columns"));
    for (const def of defs) {
        const on = el("input", { type: "checkbox" });
        let input: HTMLInputElement | HTMLSelectElement;
        if (def.datatype === "enumeration" || def.datatype === "bool" || def.datatype === "rating") {
            const options: [string, string][] =
                def.datatype === "bool"
                    ? [["", "—"], ["true", "Yes"], ["false", "No"]]
                    : def.datatype === "rating"
                      ? [["", "No rating"], ...[...Array(10).keys()].map((i) => String(i + 1)).filter((r) => def.half_stars || Number(r) % 2 === 0).map((r): [string, string] => [r, ratingLabel(r)])]
                      : [["", "—"], ...(def.enum_values ?? []).map((v): [string, string] => [v, v])];
            input = el("select", {}, ...options.map(([value, text]) => el("option", { value }, text)));
        } else {
            const attrs = customInputAttrs(def);
            input = el("input", { type: attrs.type === "number" && def.datatype === "int" ? "number" : attrs.type, autocomplete: "off", title: attrs.title, placeholder: attrs.placeholder ?? "(empty: none)" });
            if (def.datatype === "float") input.setAttribute("step", "any");
        }
        input.setAttribute("aria-label", def.name);
        input.addEventListener("input", () => {
            on.checked = true;
            changed();
        });
        box.append(el("label", { className: "lt-field" }, el("span", {}, on, ` ${def.name}`), input));
        const row: (typeof rows)[number] = { def, on, input };
        if (def.datatype === "text" && def.multiple) {
            const placeholder = def.is_names ? "Name & Another" : "value, another";
            row.add = el("input", { autocomplete: "off", placeholder, ariaLabel: `Add to ${def.name}` });
            row.remove = el("input", { autocomplete: "off", placeholder, ariaLabel: `Remove from ${def.name}` });
            box.append(
                el("label", { className: "lt-field lt-field-sub" }, "Add", row.add),
                el("label", { className: "lt-field lt-field-sub" }, "Remove", row.remove),
            );
        }
        rows.push(row);
    }
    form.insertBefore(box, before);
    return {
        build() {
            const out: Record<string, BulkCustomEdit> = {};
            for (const { def, on, input, add, remove } of rows) {
                const e: BulkCustomEdit = {};
                if (on.checked) e.set = def.datatype === "rating" ? (input.value ? { value: input.value } : {}) : typedValue(def, input.value);
                const added = add ? typedValues(def, add.value) : [];
                const removed = remove ? typedValues(def, remove.value) : [];
                if (added.length) e.add = added;
                if (removed.length) e.remove = removed;
                if (e.set || e.add || e.remove) out[def.label] = e;
            }
            return Object.keys(out).length ? out : undefined;
        },
    };
}
