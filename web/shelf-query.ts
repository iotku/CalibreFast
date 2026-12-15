// The search box of a dynamic shelf (shelf_dynamic.go): a Calibre search,
// checked as it's typed (GET /api/shelves/query-check), which says how many
// books it finds or why it can't be used. Used by the shelf editor
// (shelf-edit.ts) and the New shelf forms on /shelves (shelves.ts).
//
// The search and the server's answer are shown as text only.

import { api, el, icon, lineIcon } from "./dom.js";

export interface QueryField {
    /** The label, box, check line and help, to put in a form. */
    box: HTMLElement;
    input: HTMLTextAreaElement;
    /** The search as typed, trimmed. */
    value(): string;
}

interface CheckResponse {
    count?: number;
    error?: string;
}

let fields = 0;

/** How long typing must pause before the search is checked. */
const CHECK_DELAY = 300;

/**
 * A search box. name: the shelf's name as it stands (vl: may not name the
 * shelf itself); global: a global shelf, whose vl: names only global ones.
 */
export function queryField(initial: string, name: () => string, global: boolean): QueryField {
    const id = `shelf-query-${++fields}`;
    const input = el("textarea", { id, name: "query", rows: 2, maxLength: 1000, value: initial, spellcheck: false, autocomplete: "off" });
    input.classList.add("shelf-query-input");
    input.setAttribute("autocapitalize", "off");
    const line = el("p", { className: "shelf-query-check", role: "status" });
    const box = el(
        "div",
        { className: "shelf-edit-field shelf-query-field" },
        el("span", { className: "shelf-query-head" }, el("label", { htmlFor: id }, "Calibre search"), help()),
        input,
        line,
    );

    let timer = 0;
    let asked = "";
    const check = async (): Promise<void> => {
        const q = input.value.trim();
        if (q === asked) return;
        asked = q;
        if (!q) {
            say("Type a search, such as tags:\"=Fantasy\" and not formats:pdf", false);
            return;
        }
        const params = new URLSearchParams({ q, name: name() });
        if (global) params.set("global", "1");
        try {
            const res = await api<CheckResponse>("GET", `/api/shelves/query-check?${params}`);
            if (input.value.trim() !== q) return; // typed on meanwhile
            if (res.error) say(res.error, true);
            else say(`Finds ${res.count ?? 0} ${res.count === 1 ? "book" : "books"} now`, false);
        } catch {
            asked = "";
        }
    };
    const say = (text: string, bad: boolean): void => {
        line.textContent = text;
        line.classList.toggle("shelf-query-bad", bad);
        input.setAttribute("aria-invalid", String(bad));
    };
    input.addEventListener("input", () => {
        clearTimeout(timer);
        timer = window.setTimeout(() => void check(), CHECK_DELAY);
    });
    // Enter would add a line the search doesn't need: submit the form instead.
    input.addEventListener("keydown", (e) => {
        if (e.key === "Enter" && !e.shiftKey) {
            e.preventDefault();
            input.form?.requestSubmit();
        }
    });
    void check();
    return { box, input, value: () => input.value.trim() };
}

/** What a search can say, behind an ⓘ (help.css). */
function help(): HTMLDetailsElement {
    const i = icon(lineIcon(16, 1.8), ["circle", { cx: 12, cy: 12, r: 10 }], "M12 11v6", ["circle", { cx: 12, cy: 7.5, r: 0.6, fill: "currentColor" }]);
    i.classList.add("info-tip-i");
    const code = (s: string): HTMLElement => el("code", {}, s);
    return el(
        "details",
        { className: "info-tip" },
        el("summary", { className: "info-tip-btn", title: "What a search can say" }, i, el("span", { className: "sr-only" }, "What a search can say")),
        el(
            "div",
            { className: "info-tip-body" },
            el("p", {}, "The shelf holds every book the search finds, and follows the library as it changes. It's written as in Calibre's virtual libraries:"),
            el(
                "ul",
                {},
                el("li", {}, code("tags:\"=Science Fiction\""), " exactly; ", code("tags:\"=.History\""), " and the tags under it"),
                el("li", {}, code("title:dragon"), " contains; ", code("authors:\"~^Terry\""), " a regular expression"),
                el("li", {}, code("series:true"), ", ", code("rating:>=4"), ", ", code("formats:epub"), ", ", code("languages:eng")),
                el("li", {}, code("date:>30daysago"), ", ", code("pubdate:<2000"), ", ", code("identifiers:isbn:")),
                el("li", {}, code("#genre:\"=Fantasy\""), ", ", code("#read:yes"), ", ", code("#pages:>300"), " custom columns"),
                el("li", {}, code("vl:\"Other shelf\""), " another dynamic shelf's books"),
                el("li", {}, code("and"), ", ", code("or"), ", ", code("not"), ", ", code("( )")),
            ),
            el("p", {}, "Plain words, descriptions and long-text custom columns can't be searched here."),
        ),
    );
}
