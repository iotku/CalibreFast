import { afterEach, describe, expect, test } from "bun:test";
import type { Chunk, SpeechEngine, VoiceListResult } from "../web/tts.ts";

// server-watch.ts registers listeners at module load time, so import tts-controls lazily after setupDom().
async function loadSetupReadAloudControls() {
    const mod = await import("../web/tts-controls.ts");
    return mod.setupReadAloudControls;
}

class FakeElement {
    id = "";
    hidden = false;
    title = "";
    value = "";
    textContent = "";
    className = "";
    type = "";
    checked = false;
    disabled = false;
    dataset: Record<string, string> = {};
    children: FakeElement[] = [];
    attrs = new Map<string, string>();
    private listeners = new Map<string, Set<(e: unknown) => void>>();

    constructor(public tagName: string) {}

    setAttribute(k: string, v: string): void {
        this.attrs.set(k, v);
    }
    getAttribute(k: string): string | null {
        return this.attrs.get(k) ?? null;
    }
    addEventListener(type: string, fn: (e: unknown) => void): void {
        let set = this.listeners.get(type);
        if (!set) {
            set = new Set();
            this.listeners.set(type, set);
        }
        set.add(fn);
    }
    dispatch(type: string, event: unknown = {}): void {
        for (const fn of this.listeners.get(type) ?? []) fn(event);
    }
    click(): void {
        this.dispatch("click", { target: this });
    }
    append(...nodes: (FakeElement | string)[]): void {
        for (const n of nodes) if (typeof n !== "string") this.children.push(n);
    }
    replaceChildren(...nodes: (FakeElement | string)[]): void {
        this.children = [];
        this.append(...nodes);
    }
    querySelector(sel: string): FakeElement | null {
        if (sel === "use") return this.children.find((c) => c.tagName === "use") ?? null;
        return null;
    }
    querySelectorAll(sel: string): FakeElement[] {
        if (sel === ".r-tts-ai") return this.children.filter((c) => c.className.includes("r-tts-ai"));
        return [];
    }
}

const origDoc = (globalThis as Record<string, unknown>).document;
const origWin = (globalThis as Record<string, unknown>).window;
const origNav = (globalThis as Record<string, unknown>).navigator;
const origOption = (globalThis as Record<string, unknown>).Option;
const origAddEventListener = (globalThis as Record<string, unknown>).addEventListener;
const origLS = (globalThis as Record<string, unknown>).localStorage;

afterEach(() => {
    (globalThis as Record<string, unknown>).document = origDoc;
    (globalThis as Record<string, unknown>).window = origWin;
    (globalThis as Record<string, unknown>).navigator = origNav;
    (globalThis as Record<string, unknown>).Option = origOption;
    (globalThis as Record<string, unknown>).addEventListener = origAddEventListener;
    (globalThis as Record<string, unknown>).localStorage = origLS;
});

function setupDom() {
    const byIdMap = new Map<string, FakeElement>();
    const mk = (id: string, tag = "button"): FakeElement => {
        const el = new FakeElement(tag);
        el.id = id;
        byIdMap.set(id, el);
        return el;
    };
    const btn = mk("tts-btn");
    const bar = mk("tts-bar", "div");
    bar.hidden = true;
    const play = mk("tts-play");
    play.append(new FakeElement("use"));
    const rate = mk("tts-rate", "select");
    const voice = mk("tts-voice", "select");
    const close = mk("tts-close");
    const back = mk("tts-back");
    const forward = mk("tts-forward");
    const aiVol = new FakeElement("div");
    aiVol.className = "r-tts-ai";
    aiVol.hidden = true;
    bar.append(play, rate, voice, close, back, forward, aiVol);

    const store = new Map<string, string>();
    const fakeLS = {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => store.set(k, v),
        removeItem: (k: string) => store.delete(k),
    };
    const fakeDoc = {
        visibilityState: "visible",
        getElementById: (id: string) => byIdMap.get(id) ?? null,
        createElement: (tag: string) => new FakeElement(tag),
        addEventListener: () => {},
    };
    const fakeWin = {
        addEventListener: () => {},
        setTimeout: globalThis.setTimeout.bind(globalThis),
        clearTimeout: globalThis.clearTimeout.bind(globalThis),
    };

    (globalThis as Record<string, unknown>).document = fakeDoc;
    (globalThis as Record<string, unknown>).window = fakeWin;
    (globalThis as Record<string, unknown>).addEventListener = () => {};
    (globalThis as Record<string, unknown>).navigator = { language: "en-US" };
    (globalThis as Record<string, unknown>).localStorage = fakeLS;
    (globalThis as Record<string, unknown>).Option = class extends FakeElement {
        constructor(text: string, value: string) {
            super("option");
            this.textContent = text;
            this.value = value;
        }
    };

    return { btn, bar, close, voice, aiVol, store };
}

describe("setupReadAloudControls", () => {
    test("works without speechSynthesis and retries fillVoices() after an incomplete fetch", async () => {
        const { btn, bar, close, voice } = setupDom();
        const setupReadAloudControls = await loadSetupReadAloudControls();
        let voiceCalls = 0;
        const engine: SpeechEngine = {
            async speak() {
                return "done";
            },
            cancel() {},
            async voices() {
                return [];
            },
            async voicesResult(): Promise<VoiceListResult> {
                voiceCalls++;
                if (voiceCalls === 1) return { voices: [], complete: false };
                return {
                    voices: [{ id: "server:af_heart", label: "af_heart", lang: "", group: "This server's AI voice" }],
                    complete: true,
                };
            },
        };

        const toasts: string[] = [];
        const narrator = setupReadAloudControls<Chunk>({
            lang: () => "en",
            startHere: (n) => {
                n.load([{ text: "Hello." }], 0);
                return true;
            },
            onChunk() {},
            onEnd: async () => false,
            onClose() {},
            onVisible() {},
            mediaInfo: () => ({ title: "Book", author: "Author", cover: "" }),
            toast: (m) => toasts.push(m),
            engine,
        });

        expect(narrator).not.toBeNull();
        expect(btn.hidden).toBe(false);

        // First open: server voice list fails (complete: false).
        btn.click();
        await new Promise((r) => setTimeout(r, 15));
        expect(voiceCalls).toBe(1);

        // Close and reopen: fillVoices() MUST retry instead of staying latched.
        close.click();
        expect(bar.hidden).toBe(true);
        btn.click();
        await new Promise((r) => setTimeout(r, 15));
        expect(voiceCalls).toBe(2);
        expect(voice.children.some((g) => g.tagName === "optgroup")).toBe(true);
        expect(toasts).toEqual([]);
    });

    test("closing the bar while async startHere() is pending prevents stale playback", async () => {
        const { btn, bar, close } = setupDom();
        const setupReadAloudControls = await loadSetupReadAloudControls();
        let speakCalls = 0;
        let resolveStart!: (ok: boolean) => void;

        const engine: SpeechEngine = {
            async speak() {
                speakCalls++;
                return "done";
            },
            cancel() {},
            async voices() {
                return [];
            },
            async voicesResult() {
                return { voices: [], complete: true };
            },
        };

        const narrator = setupReadAloudControls<Chunk>({
            lang: () => "en",
            startHere: (n) =>
                new Promise<boolean>((resolve) => {
                    resolveStart = (ok) => {
                        if (ok) n.load([{ text: "Late chunk." }], 0);
                        resolve(ok);
                    };
                }),
            onChunk() {},
            onEnd: async () => false,
            onClose() {},
            onVisible() {},
            mediaInfo: () => ({ title: "Book", author: "Author", cover: "" }),
            toast: () => {},
            engine,
        });

        btn.click();
        close.click();
        expect(bar.hidden).toBe(true);

        resolveStart(true);
        await new Promise((r) => setTimeout(r, 15));
        expect(narrator?.playing).toBe(false);
        expect(speakCalls).toBe(0);
    });

    test("shows loading message instead of no-text error when book is still loading", async () => {
        const { btn } = setupDom();
        const setupReadAloudControls = await loadSetupReadAloudControls();
        const toasts: string[] = [];
        const engine: SpeechEngine = {
            async speak() {
                return "done";
            },
            cancel() {},
            async voices() {
                return [];
            },
            async voicesResult() {
                return { voices: [], complete: true };
            },
        };

        setupReadAloudControls<Chunk>({
            lang: () => "en",
            startHere: () => "loading",
            onChunk() {},
            onEnd: async () => false,
            onClose() {},
            onVisible() {},
            mediaInfo: () => ({ title: "Book", author: "Author", cover: "" }),
            toast: (m) => toasts.push(m),
            engine,
        });

        btn.click();
        await new Promise((r) => setTimeout(r, 15));
        expect(toasts).toEqual(["Still loading the book…"]);
    });
});
