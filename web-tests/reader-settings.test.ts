import { afterEach, expect, test } from "bun:test";

const g = globalThis as Record<string, unknown>;
const origLS = g.localStorage;
const origDoc = g.document;
afterEach(() => {
    g.localStorage = origLS;
    g.document = origDoc;
});

let visit = 0;
/** The settings as a new page load reads them. */
async function settingsWith(stored: Record<string, unknown>) {
    g.localStorage = { getItem: (k: string) => (k === "cf-reader-settings" ? JSON.stringify(stored) : null), setItem() {} };
    g.document = {};
    const mod = (await import(`../web/reader-settings.ts?visit=${++visit}`)) as typeof import("../web/reader-settings.ts");
    return mod.getSettings();
}

test("AI voices are normalized unless turned off", async () => {
    expect((await settingsWith({})).ttsNormalize).toBe(true);
    expect((await settingsWith({ ttsNormalize: false })).ttsNormalize).toBe(false);
});

test("the old off default, saved along with other settings, doesn't keep normalizing off", async () => {
    const s = await settingsWith({ ttsRate: 1.5, ttsEvenLoudness: false });
    expect(s.ttsNormalize).toBe(true);
    expect(s.ttsRate).toBe(1.5);
});
