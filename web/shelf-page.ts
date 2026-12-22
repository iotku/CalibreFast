// A shelf's own page (/shelf/N, templates/filtered.html): Pin to home, Edit
// shelf (its owner, or admins and editors on a global shelf: shelf-edit.ts),
// Make global (admins and editors their own personal shelf, admins anyone's:
// POST /api/shelves/{id}/promote), and for admins on a global shelf, Feature;
// on a dynamic shelf someone else edits, Copy to my shelves (POST
// /api/shelves/{id}/copy); a tag's page (/tag/X) and a series'
// (/series/X): Pin to home (shelf_pins.go, series_pins.go).
import { showAnchoredNote } from "./anchored-note.js";
import { confirmDialog } from "./dialog.js";
import { api, errorMessage } from "./dom.js";
import { editShelf } from "./shelf-edit.js";

const LABELS: Record<string, [string, string]> = {
    pin: ["Pin to home", "On home"],
    "pin-tag": ["Pin to home", "On home"],
    "pin-series": ["Pin to home", "On home"],
    feature: ["Feature", "Featured"],
};

for (const btn of document.querySelectorAll<HTMLButtonElement>(".shelf-page-btn")) {
    btn.addEventListener("click", async () => {
        const action = btn.dataset["shelfAction"] ?? "";
        const id = btn.dataset["id"] ?? "";
        if (action === "edit") {
            const res = await editShelf({
                id,
                name: btn.dataset["name"] ?? "",
                description: btn.dataset["description"] ?? "",
                global: btn.dataset["global"] === "true",
                shared: btn.dataset["shared"] === "true",
                private: btn.dataset["private"] === "true",
                managePeople: btn.dataset["manage"] === "true",
                ...(btn.dataset["dynamic"] === "true" ? { query: btn.dataset["query"] ?? "" } : {}),
            });
            if (res?.deleted) location.assign("/shelves");
            else if (res) location.reload();
            return;
        }
        if (action === "promote") {
            await promote(btn, id);
            return;
        }
        if (action === "copy") {
            btn.disabled = true;
            try {
                const copy = await api<{ id: number }>("POST", `/api/shelves/${encodeURIComponent(id)}/copy`);
                location.assign(`/shelf/${encodeURIComponent(String(copy.id))}`);
            } catch (err) {
                showAnchoredNote(errorMessage(err), { anchor: btn });
                btn.disabled = false;
            }
            return;
        }
        const on = btn.getAttribute("aria-pressed") !== "true";
        const paint = (pressed: boolean): void => {
            btn.setAttribute("aria-pressed", String(pressed));
            const label = btn.querySelector(".tb-label");
            if (label) label.textContent = LABELS[action]?.[pressed ? 1 : 0] ?? "";
        };
        paint(on); // first; back again if the server refuses
        btn.disabled = true;
        try {
            if (action === "pin") await api(on ? "PUT" : "DELETE", `/api/me/pins/${id}`);
            else if (action === "pin-tag") await api(on ? "PUT" : "DELETE", `/api/me/tag-pins/${encodeURIComponent(btn.dataset["tag"] ?? "")}`);
            else if (action === "pin-series") await api(on ? "PUT" : "DELETE", `/api/me/series-pins/${encodeURIComponent(btn.dataset["series"] ?? "")}`);
            else await api("PATCH", `/api/shelves/${id}`, { featured: on });
        } catch (err) {
            paint(!on);
            showAnchoredNote(errorMessage(err), { anchor: btn });
        } finally {
            btn.disabled = false;
        }
    });
}

/** Makes the personal shelf global, once confirmed; the page then shows it as one. */
async function promote(btn: HTMLButtonElement, id: string): Promise<void> {
    const name = btn.dataset["name"] ?? "";
    const own = btn.dataset["own"] === "true";
    const owner = btn.dataset["owner"] ?? "";
    const whose = own ? "You keep editing it" : `${owner} keeps editing it`;
    if (
        !(await confirmDialog({
            title: `Make “${name}” a global shelf?`,
            body:
                `Everyone can see it, and admins and editors can edit it. ${whose}, and its link stays the same.\n\n` +
                "The people helping with it keep helping, and are told; invites not yet answered are withdrawn. Admins can change who helps in Edit shelf.",
            confirmLabel: "Make global",
            danger: true,
        }))
    )
        return;
    btn.disabled = true;
    try {
        await api("POST", `/api/shelves/${encodeURIComponent(id)}/promote`);
        location.reload();
    } catch (err) {
        showAnchoredNote(errorMessage(err), { anchor: btn });
        btn.disabled = false;
    }
}
