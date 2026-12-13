/**
 * The user's reading stats (stats.go) as /api/me/stats sends them, and how
 * they're put in words: for the stats page (stats.ts) and the home page's
 * line (discover.ts).
 */

import { localDay, timeZone } from "./activity.js";
import { api, el, svgEl } from "./dom.js";
import { localKey } from "./local-keys.js";
import type { Book } from "./types.js";

export interface Day {
    day: string;
    pages: number;
    seconds: number;
}

/** Go: statsAnswer. */
export interface Stats {
    tracking: boolean;
    today: string;
    from: string;
    days: Day[];
    streak: { current: number; longest: number };
    today_pages: number;
    today_seconds: number;
    week_pages: number;
    week_seconds: number;
    goal: { daily_pages: number; yearly_books: number; notice: boolean };
    year: { year: number; started: number; finished: number; books: Book[] };
    totals: { pages: number; seconds: number; finished: number };
}

/** /api/me/stats as of today here. */
export function fetchStats(): Promise<Stats> {
    const q = new URLSearchParams({ today: localDay(), zone: timeZone(), tz: String(new Date().getTimezoneOffset()) });
    return api<Stats>("GET", `/api/me/stats?${q}`);
}

export const plural = (n: number, one: string, many = `${one}s`): string => `${n.toLocaleString()} ${n === 1 ? one : many}`;

/** "1 h 5 min", "12 min", "under a minute". */
export function duration(seconds: number): string {
    const m = Math.round(seconds / 60);
    if (m < 1) return seconds > 0 ? "under a minute" : "0 min";
    const h = Math.floor(m / 60);
    return h ? `${h} h${m % 60 ? ` ${m % 60} min` : ""}` : `${m} min`;
}

/** The local day n days before day (YYYY-MM-DD). */
function daysBefore(day: string, n: number): string {
    const [y, m, d] = day.split("-").map(Number);
    return localDay(new Date(y!, m! - 1, d! - n));
}

/**
 * The home page's line of stats, on the right of its heading: today's pages
 * (a small ring against the daily goal), the streak, and the books finished
 * this year (against the yearly goal). A link to the stats page. Null when
 * the user doesn't keep stats.
 */
export function statsLine(s: Stats): HTMLElement | null {
    if (!s.tracking) return null;
    const goal = s.goal.daily_pages;
    const R = 7;
    const C = 2 * Math.PI * R;
    const done = goal ? Math.min(1, s.today_pages / goal) : s.today_pages > 0 ? 1 : 0;
    const ring = svgEl(
        "svg",
        { viewBox: "0 0 18 18", width: 18, height: 18, class: "stats-ring", "aria-hidden": "true" },
        svgEl("circle", { cx: 9, cy: 9, r: R, class: "stats-ring-track" }),
        svgEl("circle", {
            cx: 9,
            cy: 9,
            r: R,
            class: `stats-ring-fill${goal && done >= 1 ? " stats-ring-done" : ""}`,
            "stroke-dasharray": `${(done * C).toFixed(1)} ${C.toFixed(1)}`,
            transform: "rotate(-90 9 9)",
        }),
    );
    const today = goal
        ? s.today_pages >= goal
            ? `Goal reached: ${plural(s.today_pages, "page")} today`
            : `${s.today_pages} of ${plural(goal, "page")} today`
        : `${plural(s.today_pages, "page")} today`;
    const streak = s.streak.current ? `${s.streak.current}-day streak` : "";
    const yearly = s.goal.yearly_books;
    const year = yearly ? `${s.year.finished} of ${yearly} books in ${s.year.year}` : `${plural(s.year.finished, "book")} in ${s.year.year}`;
    const item = (...children: (Node | string)[]): HTMLElement => el("span", { className: "head-stat" }, ...children);
    const line = el("a", { className: "head-stats-line", href: "/me/stats" }, item(ring, today));
    if (streak) line.append(item(streak));
    line.append(item(year));
    line.setAttribute("aria-label", `Reading stats: ${[today, streak, `${year} finished`].filter(Boolean).join(", ")}`);
    return line;
}

/*
 * The home page draws the line's frame at once, as a skeleton, and fills it
 * in when /api/me/stats answers, so nothing moves when it does. The
 * skeleton is the last answer's line (kept per user, so it's the same
 * size), with its words blanked; the first time, a typical one.
 */

const CACHE = "stats-summary";

/** The parts of an answer the line uses: today, and the last two weeks (kept as they were). */
export function keepStats(user: string, s: Stats): void {
    const recent = s.tracking ? daysBefore(s.today, 13) : s.today;
    const kept: Stats = { ...s, days: s.days.filter((d) => d.day >= recent), year: { ...s.year, books: [] } };
    try {
        localStorage.setItem(localKey(user, CACHE), JSON.stringify(kept));
    } catch {
        /* storage full or blocked: the typical skeleton next time */
    }
}

function keptStats(user: string): Stats | null {
    try {
        const s = JSON.parse(localStorage.getItem(localKey(user, CACHE)) ?? "null") as Stats | null;
        return s && typeof s === "object" && Array.isArray(s.days) && s.goal && s.streak && s.year ? s : null;
    } catch {
        return null;
    }
}

/** What a summary usually says, for its size before the first answer. */
function typicalStats(): Stats {
    const today = localDay();
    return {
        tracking: true,
        today,
        from: today,
        days: [],
        streak: { current: 3, longest: 3 },
        today_pages: 10,
        today_seconds: 0,
        week_pages: 120,
        week_seconds: 0,
        goal: { daily_pages: 20, yearly_books: 0, notice: false },
        year: { year: new Date().getFullYear(), started: 0, finished: 5, books: [] },
        totals: { pages: 0, seconds: 0, finished: 0 },
    };
}

/**
 * The line's skeleton for user: the last line's shape with nothing in it.
 * Null when they had stats turned off last time (no box to take away).
 */
export function statsSkeleton(user: string): HTMLElement | null {
    const line = statsLine(keptStats(user) ?? typicalStats());
    if (!line) return null;
    line.removeAttribute("href");
    line.removeAttribute("aria-label");
    line.setAttribute("aria-hidden", "true");
    line.classList.add("head-stats-skeleton");
    return line;
}
