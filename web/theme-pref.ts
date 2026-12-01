/**
 * The app's light/dark theme on this device: the choice on /preferences,
 * kept in localStorage. Every app page's <head> applies it before the first
 * paint, and follows the system and other tabs (themeScript in sw.go); this
 * applies a new choice to the page it's made on. Keep the two in step. The
 * readers have their own themes (reader-settings.ts).
 */

export const THEME_KEY = "cf-theme";
export const THEME_PREFS = ["system", "light", "dark"] as const;
export type ThemePref = (typeof THEME_PREFS)[number];

export function themePref(): ThemePref {
    let v: string | null = null;
    try {
        v = localStorage.getItem(THEME_KEY);
    } catch {
        // Storage blocked: follow the system.
    }
    return v === "light" || v === "dark" ? v : "system";
}

export function setThemePref(pref: ThemePref): void {
    try {
        if (pref === "system") localStorage.removeItem(THEME_KEY);
        else localStorage.setItem(THEME_KEY, pref);
    } catch {
        // Storage blocked: the choice lasts for this page only.
    }
    const light = pref === "light" || (pref === "system" && matchMedia("(prefers-color-scheme: light)").matches);
    const root = document.documentElement;
    root.dataset.theme = light ? "light" : "dark";
    const meta = document.querySelector<HTMLMetaElement>('meta[name="theme-color"]');
    const bg = getComputedStyle(root).getPropertyValue("--bg-primary").trim();
    if (meta && bg) meta.content = bg;
}
