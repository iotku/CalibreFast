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
    private classes = new Set<string>();
    classList = {
        add: (c: string) => this.classes.add(c),
        remove: (c: string) => this.classes.delete(c),
        contains: (c: string) => this.classes.has(c),
    };
    private listeners = new Map<string, Set<(e: unknown) => void>>();

    constructor(public tagName: string) {}

    setAttribute(k: string, v: string): void {
        this.attrs.set(k, v);
    }
    removeAttribute(k: string): void {
        this.attrs.delete(k);
    }
    getAttribute(k: string): string | null {
        return this.attrs.get(k) ?? null;
    }
    closest(sel: string): FakeElement | null {
        if (sel.includes(this.tagName.toLowerCase())) return this;
        return null;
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
    const sleep = mk("tts-sleep", "select");
    const close = mk("tts-close");
    const back = mk("tts-back");
    const forward = mk("tts-forward");
    const aiVol = new FakeElement("div");
    aiVol.className = "r-tts-ai";
    aiVol.hidden = true;
    bar.append(play, rate, voice, sleep, close, back, forward, aiVol);

    const store = new Map<string, string>();
    const fakeLS = {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => store.set(k, v),
        removeItem: (k: string) => store.delete(k),
    };
    const fakeDoc = {
        visibilityState: "visible",
        getElementById: (id: string) => byIdMap.get(id) ?? null,
        querySelector: () => null,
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

    return { btn, bar, play, close, voice, sleep, aiVol, store };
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
        const controls = setupReadAloudControls<Chunk>({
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

        expect(controls).not.toBeNull();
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

    test("with no voices of the browser's, the menu starts on an AI one, and reads with it", async () => {
        const { btn, voice } = setupDom();
        const setupReadAloudControls = await loadSetupReadAloudControls();
        const used: string[] = [];
        const ai = (id: string) => ({ id, label: id, lang: "", group: id.split(":")[0]! });
        const engine: SpeechEngine = {
            async speak(_t, opts) {
                used.push(opts.voice);
                await new Promise((r) => setTimeout(r, 5));
                return "done";
            },
            cancel() {},
            voices: async () => [],
            voicesResult: async () => ({ voices: [ai("server:af_heart"), ai("mine:v1")], complete: true }),
        };
        setupReadAloudControls<Chunk>({
            lang: () => "en",
            startHere: (n) => (n.load([{ text: "One." }, { text: "Two." }], 0), true),
            onChunk() {},
            onEnd: async () => false,
            onClose() {},
            onVisible() {},
            mediaInfo: () => ({ title: "Book", author: "Author", cover: "" }),
            toast: () => {},
            engine,
        });
        btn.click();
        await new Promise((r) => setTimeout(r, 40));
        expect(voice.value).toBe("mine:v1");
        expect(voice.children.map((c) => c.tagName)).toEqual(["optgroup", "optgroup"]);
        expect(used.at(-1)).toBe("mine:v1");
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

        const controls = setupReadAloudControls<Chunk>({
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
        expect(controls?.narrator.playing).toBe(false);
        expect(speakCalls).toBe(0);
    });

    test("Play waits for a page that isn't drawn yet, unless it's closed meanwhile", async () => {
        const { btn, bar, play } = setupDom();
        const setupReadAloudControls = await loadSetupReadAloudControls();
        const toasts: string[] = [];
        const spoken: string[] = [];
        const wait = (ms: number) => new Promise((r) => setTimeout(r, ms));
        let drawn = false;
        const engine: SpeechEngine = {
            speak(text) {
                spoken.push(text);
                return new Promise(() => {});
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
            startHere: (n) => {
                if (!drawn) return "loading";
                n.load([{ text: "One." }], 0);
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

        // Closed while it waits: nothing starts.
        btn.click();
        await wait(15);
        btn.click();
        drawn = true;
        await wait(120);
        expect(bar.hidden).toBe(true);
        expect(spoken).toEqual([]);
        expect(toasts).toEqual([]);

        // It says so once it takes a moment, and starts by itself.
        drawn = false;
        btn.click();
        await wait(250);
        expect(spoken).toEqual([]);
        expect(toasts).toEqual(["Loading the book…"]);
        drawn = true;
        await wait(120);
        expect(spoken).toEqual(["One."]);
        expect(play.getAttribute("aria-label")).toBe("Pause");
    });

    test("delays buffering indicator by 100ms, honors end-of-chapter sleep timer, startFrom(), and keyboard shortcuts", async () => {
        const { bar, play, sleep } = setupDom();
        const setupReadAloudControls = await loadSetupReadAloudControls();
        const toasts: string[] = [];
        const spoken: string[] = [];
        let finishSpeak!: () => void;

        const engine: SpeechEngine = {
            async speak(text) {
                spoken.push(text);
                engine.onBuffering?.(true);
                await new Promise<void>((r) => (finishSpeak = r));
                engine.onBuffering?.(false);
                return "done";
            },
            cancel() {
                engine.onBuffering?.(false);
                finishSpeak?.();
            },
            async voices() {
                return [];
            },
            async voicesResult() {
                return { voices: [], complete: true };
            },
        };

        let onEndCalls = 0;
        const controls = setupReadAloudControls<Chunk>({
            lang: () => "en",
            startHere: () => false,
            onChunk() {},
            onEnd: async (n) => {
                onEndCalls++;
                n.load([{ text: "Next chapter." }], 0);
                return true;
            },
            onClose() {},
            onVisible() {},
            mediaInfo: () => ({ title: "Book", author: "Author", cover: "" }),
            toast: (m) => toasts.push(m),
            engine,
        });

        // Closed bar ignores Space shortcut.
        expect(
            controls!.handleKey({
                key: " ",
                ctrlKey: false,
                metaKey: false,
                altKey: false,
                target: new FakeElement("div"),
                preventDefault() {},
            } as unknown as KeyboardEvent),
        ).toBe(false);

        // startFrom opens the bar and begins at the requested chunk.
        controls!.startFrom((n) => {
            n.load([{ text: "First." }, { text: "Selected sentence." }], 1);
            return true;
        });
        await new Promise((r) => setTimeout(r, 20));
        expect(bar.hidden).toBe(false);
        expect(spoken).toEqual(["Selected sentence."]);
        // Must NOT show buffering spinner before 100 ms.
        expect(play.classList.contains("is-buffering")).toBe(false);

        // After >100 ms of waiting, buffering indicator appears.
        await new Promise((r) => setTimeout(r, 110));
        expect(play.classList.contains("is-buffering")).toBe(true);
        expect(play.getAttribute("aria-busy")).toBe("true");

        // Enable end-of-chapter sleep timer, finish chunk -> pauses without calling source.onEnd.
        sleep.value = "chapter";
        sleep.dispatch("change");
        finishSpeak();
        await new Promise((r) => setTimeout(r, 20));
        expect(onEndCalls).toBe(0);
        expect(controls!.narrator.playing).toBe(false);
        expect(sleep.value).toBe("");
        expect(play.classList.contains("is-buffering")).toBe(false);
        expect(toasts).toContain("Paused at end of chapter.");

        // Keyboard shortcuts work when open and target is not an input.
        let prevented = false;
        expect(
            controls!.handleKey({
                key: " ",
                ctrlKey: false,
                metaKey: false,
                altKey: false,
                target: new FakeElement("div"),
                preventDefault() {
                    prevented = true;
                },
            } as unknown as KeyboardEvent),
        ).toBe(true);
        expect(prevented).toBe(true);
        expect(controls!.narrator.playing).toBe(true);
        await new Promise((r) => setTimeout(r, 20));
        expect(onEndCalls).toBe(1);
        expect(spoken).toEqual(["Selected sentence.", "Next chapter."]);

        // Shortcuts never steal keys from inputs.
        expect(
            controls!.handleKey({
                key: " ",
                ctrlKey: false,
                metaKey: false,
                altKey: false,
                target: new FakeElement("input"),
                preventDefault() {},
            } as unknown as KeyboardEvent),
        ).toBe(false);

        controls!.narrator.pause();
    });
});
