/**
 * One-click set-ups for the read-aloud voice forms (the admin's Server page
 * and Preferences): the usual address and model for the engines most people
 * run. Each remembers, on this device, the address it was last saved with,
 * so after its host or port is changed once, a click brings that back.
 */

import { el } from "./dom.js";

export interface TTSPreset {
    id: string;
    label: string;
    port: number;
    model: string;
}

export const TTS_PRESETS: TTSPreset[] = [
    // docker run -p 8880:8880 ghcr.io/remsky/kokoro-fastapi-cpu
    { id: "kokoro-fastapi", label: "Kokoro-FastAPI", port: 8880, model: "kokoro" },
    // mlx_audio.server --host … --port 8000 (Apple Silicon)
    { id: "mlx-audio", label: "mlx-audio (Mac)", port: 8000, model: "mlx-community/Kokoro-82M-bf16" },
];

/** "server": the admin's form (addresses as the server sees them); "mine": Preferences (as this browser does). */
export type PresetScope = "server" | "mine";

const key = (scope: PresetScope): string => `cf-tts-presets-${scope}`;

function saved(scope: PresetScope): Record<string, string> {
    try {
        const v = JSON.parse(localStorage.getItem(key(scope)) ?? "{}") as unknown;
        return v && typeof v === "object" ? (v as Record<string, string>) : {};
    } catch {
        return {};
    }
}

/** The preset a model belongs to, if any. */
export const presetFor = (model: string): TTSPreset | undefined => TTS_PRESETS.find((p) => p.model === model);

/** Remembers url as the address of the preset model belongs to. */
export function rememberPresetUrl(scope: PresetScope, model: string, url: string): void {
    const p = presetFor(model);
    if (!p || !url) return;
    localStorage.setItem(key(scope), JSON.stringify({ ...saved(scope), [p.id]: url }));
}

/** Where a preset is: the address it was last saved with, or the usual one on host. */
export function presetUrl(scope: PresetScope, p: TTSPreset, host: string): string {
    const url = saved(scope)[p.id];
    return typeof url === "string" && url ? url : `http://${host}:${p.port}/v1`;
}

/** A row of preset buttons; pick(p) fills the form. */
export function presetButtons(pick: (p: TTSPreset) => void): HTMLElement {
    return el(
        "div",
        { className: "tts-actions tts-presets" },
        el("span", { className: "auth-muted", textContent: "Set up for" }),
        ...TTS_PRESETS.map((p) => {
            const b = el("button", { type: "button", className: "btn-standard", textContent: p.label });
            b.addEventListener("click", () => pick(p));
            return b;
        }),
    );
}
