/**
 * The book page's tags (book.html, .book-tags): as many rows of them as
 * the CSS's --tag-lines says (one beside the cover, two on narrow screens
 * and in the list view's pane), the rest behind "+N more". How many fit
 * depends on the width, so the rows are measured after layout and again
 * whenever they change size; the server's own "+N more" (past the 10th
 * tag) gives way to this.
 */
import { el } from "./dom.js";

const observed = new WeakSet<HTMLElement>();
const resize = new ResizeObserver((entries) => {
    for (const e of entries) if (e.target instanceof HTMLElement) fitRow(e.target);
});

/** Hide the tags past the allowed rows, and say how many on "+N more". */
function fitRow(list: HTMLElement): void {
    if (list.classList.contains("show-all")) {
        resize.unobserve(list);
        return;
    }
    let toggle = list.querySelector<HTMLButtonElement>(":scope > .more-toggle");
    if (!toggle) {
        toggle = el("button", { type: "button", className: "tag more-toggle" });
        toggle.setAttribute("aria-expanded", "false");
        list.append(toggle);
    }
    const tags = [...list.querySelectorAll<HTMLElement>(":scope > .tag:not(.more-toggle)")];
    tags.forEach((t) => t.classList.remove("more-extra"));
    list.style.removeProperty("--tag-first-max");
    toggle.hidden = true;
    if (tags.length === 0 || list.offsetParent === null) return; // not laid out (yet)

    const first = tags[0]!;
    const top = first.offsetTop;
    const lines = Math.max(1, parseInt(getComputedStyle(list).getPropertyValue("--tag-lines"), 10) || 1);
    const firstStyle = getComputedStyle(first);
    const step = first.offsetHeight + parseFloat(firstStyle.marginTop) + parseFloat(firstStyle.marginBottom);
    const onRow = (n: HTMLElement): boolean => n.offsetTop <= top + (lines - 1) * step + 2;
    // A tag too long for the row is cut short with an ellipsis (CSS):
    // "Show all" brings back its whole name.
    const cut = (t: HTMLElement): boolean => t.scrollWidth > t.clientWidth + 1;
    if (onRow(tags[tags.length - 1]!) && !tags.some(cut)) return; // all fit

    toggle.hidden = false;
    let hidden = 0;
    const label = (): void => {
        toggle.textContent = hidden > 0 ? `+${hidden} more` : "Show all";
    };
    label();
    // The first tag alone (always shown) may be wider than the row: make
    // room for the toggle beside it rather than leave it on a hidden line.
    const squeeze = (): void => {
        if (onRow(toggle)) return;
        const gap = parseFloat(getComputedStyle(first).marginRight) + parseFloat(getComputedStyle(toggle).marginRight);
        const room = list.clientWidth - toggle.getBoundingClientRect().width - gap - 1;
        list.style.setProperty("--tag-first-max", `${Math.max(0, Math.floor(room))}px`);
    };
    if (tags.length === 1) {
        squeeze();
        return;
    }
    // Hide from the end until "+N more" itself fits on the shown rows
    // (always leaving the first tag).
    for (let i = tags.length - 1; i > 0; i--) {
        tags[i]!.classList.add("more-extra");
        hidden++;
        label();
        if (onRow(toggle) && (i === 1 || onRow(tags[i - 1]!))) break;
    }
    squeeze();
}

/** Start fitting the tag rows under `root` (a book page or popup that arrived). */
export function fitTagRows(root: ParentNode): void {
    root.querySelectorAll<HTMLElement>(".book-page .book-tags").forEach((list) => {
        if (observed.has(list)) return;
        observed.add(list);
        resize.observe(list);
        fitRow(list);
    });
}
