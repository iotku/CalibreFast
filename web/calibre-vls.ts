// /shelves, for admins: Calibre's virtual libraries (calibre_vls.go). Each
// is listed with how it stands here; tick some to import them as global
// dynamic shelves (or to take Calibre's search again), or to write global
// dynamic shelves back to Calibre (with -allow-writes, after a
// .dialog--danger confirm: it changes another program's data).
//
// Library names and searches come from metadata.db, and are shown as text
// only.

import { api, el, errorMessage, statusLine } from "./dom.js";

interface CalibreVL {
    name: string;
    query?: string;
    state: "new" | "synced" | "calibre" | "here" | "both" | "unsupported" | "gone" | "local";
    problem?: string;
    shelf_id?: number;
    shelf_query?: string;
}

interface ListResponse {
    libraries: CalibreVL[];
    can_write: boolean;
}

interface ImportResponse {
    imported: number;
    skipped: { name: string; problem: string }[];
}

const STATES: Record<CalibreVL["state"], string> = {
    new: "Not imported",
    synced: "Imported, the same in both",
    calibre: "Changed in Calibre since imported",
    here: "Changed here",
    both: "Changed here and in Calibre",
    unsupported: "Can't be imported",
    gone: "No longer in Calibre",
    local: "Made here, not in Calibre",
};

const say = statusLine("shelf-status");
const body = document.querySelector<HTMLElement>(".calibre-vls-body");

/** Whether a row can be imported, and written back. */
const canImport = (v: CalibreVL): boolean => v.state === "new" || v.state === "calibre" || v.state === "here" || v.state === "both";
const canExport = (v: CalibreVL): boolean => !!v.shelf_id && (v.state === "here" || v.state === "both" || v.state === "gone" || v.state === "local");

async function load(): Promise<void> {
    if (!body) return;
    const res = await api<ListResponse>("GET", "/api/admin/calibre-vls");
    if (!res.libraries.length) {
        body.replaceChildren(el("p", { className: "auth-muted" }, "Calibre has no virtual libraries, and there are no global dynamic shelves to write to it."));
        return;
    }
    const picked = new Map<HTMLInputElement, CalibreVL>();
    const rows = res.libraries.map((v) => {
        const box = el("input", { type: "checkbox", disabled: !canImport(v) && !(res.can_write && canExport(v)) });
        box.setAttribute("aria-label", `Choose ${v.name}`);
        picked.set(box, v);
        const name = v.shelf_id ? el("a", { className: "meta-link calibre-vl-name", href: `/shelf/${encodeURIComponent(String(v.shelf_id))}` }, v.name) : el("span", { className: "calibre-vl-name" }, v.name);
        const info: Node[] = [el("span", { className: `calibre-vl-state calibre-vl-${v.state}` }, STATES[v.state])];
        if (v.query !== undefined) info.push(el("code", { className: "calibre-vl-query", title: "In Calibre" }, v.query || "(the whole library)"));
        if (v.shelf_query) info.push(el("code", { className: "calibre-vl-query calibre-vl-here", title: "Here" }, v.shelf_query));
        if (v.problem) info.push(el("span", { className: "auth-error calibre-vl-problem" }, v.problem));
        return el("li", { className: "calibre-vl" }, el("label", { className: "calibre-vl-pick" }, box, name), el("span", { className: "calibre-vl-info" }, ...info));
    });
    const imp = el("button", { type: "button", className: "btn-standard" }, "Import chosen");
    const exp = el("button", { type: "button", className: "btn-standard" }, "Write chosen to Calibre…");
    exp.hidden = !res.can_write;
    const chosen = (ok: (v: CalibreVL) => boolean): CalibreVL[] => [...picked].filter(([b, v]) => b.checked && ok(v)).map(([, v]) => v);
    const update = (): void => {
        imp.disabled = chosen(canImport).length === 0;
        exp.disabled = chosen(canExport).length === 0;
    };
    for (const b of picked.keys()) b.addEventListener("change", update);
    update();

    imp.addEventListener("click", async () => {
        const vs = chosen(canImport);
        const overwrite = vs.some((v) => v.state === "here" || v.state === "both");
        if (overwrite && !confirm("Some of these shelves were changed here. Importing replaces their searches with Calibre's. Go on?")) return;
        imp.disabled = true;
        try {
            const r = await api<ImportResponse>("POST", "/api/admin/calibre-vls/import", { names: vs.map((v) => v.name), overwrite });
            const skipped = r.skipped.map((s) => `${s.name}: ${s.problem}`).join("; ");
            say(`Imported ${r.imported}.${skipped ? ` Not imported: ${skipped}` : ""}`, !!skipped);
            location.reload(); // the new shelves join Global shelves
        } catch (err) {
            say(errorMessage(err), true);
            update();
        }
    });
    exp.addEventListener("click", async () => {
        const vs = chosen(canExport);
        if (!(await confirmWrite(vs))) return;
        exp.disabled = true;
        try {
            const res = await api<{ written: number; backup: string }>("POST", "/api/admin/calibre-vls/export", { ids: vs.map((v) => v.shelf_id), overwrite: true });
            say(`Wrote ${res.written} to Calibre, after saving a copy of metadata.db (${res.backup}, under Backups on the Server page). Undo it from Activity if you need to.`);
            await load();
        } catch (err) {
            say(errorMessage(err), true);
            update();
        }
    });
    body.replaceChildren(el("ul", { className: "calibre-vl-list" }, ...rows), el("div", { className: "calibre-vls-actions" }, imp, exp));
}

/** Asks before writing to metadata.db. */
function confirmWrite(vs: CalibreVL[]): Promise<boolean> {
    return new Promise((resolve) => {
        const n = vs.length;
        const title = el("h2", { id: "calibre-vl-write-title" }, `Write ${n} ${n === 1 ? "shelf" : "shelves"} to Calibre?`);
        const list = el("ul", { className: "calibre-vl-write-list" }, ...vs.map((v) => el("li", {}, v.name)));
        const note = el(
            "p",
            { className: "auth-muted" },
            "Each becomes a virtual library in Calibre with the shelf's search, replacing one of the same name. Calibre's other virtual libraries stay. A copy of metadata.db is saved first, under Backups on the Server page. Close Calibre first: one that's open may put its own list back.",
        );
        const cancel = el("button", { type: "button", className: "btn-action" }, "Cancel");
        const go = el("button", { type: "submit", className: "btn-action btn-danger" }, "Write to Calibre");
        const form = el("form", { method: "dialog" }, title, list, note, el("div", { className: "dialog-actions" }, cancel, go));
        const dialog = el("dialog", { className: "dialog dialog--danger" }, form);
        dialog.setAttribute("aria-labelledby", "calibre-vl-write-title");
        let yes = false;
        cancel.addEventListener("click", () => dialog.close());
        form.addEventListener("submit", () => (yes = true));
        dialog.addEventListener("close", () => {
            dialog.remove();
            resolve(yes);
        });
        document.body.append(dialog);
        dialog.showModal();
        cancel.focus(); // the safe answer is the default one
    });
}

load().catch((err: unknown) => {
    body?.replaceChildren(el("p", { className: "auth-error" }, errorMessage(err)));
});
