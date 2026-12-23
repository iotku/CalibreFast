import { afterEach, describe, expect, test } from "bun:test";
import { browserEngine, browserVoices, Narrator, type Chunk, type SpeakOptions, type SpeechEngine } from "../web/tts.ts";

const origWindow = globalThis.window;
const origSpeech = (globalThis as Record<string, unknown>).speechSynthesis;
const origUtterance = (globalThis as Record<string, unknown>).SpeechSynthesisUtterance;

afterEach(() => {
    (globalThis as Record<string, unknown>).window = origWindow;
    (globalThis as Record<string, unknown>).speechSynthesis = origSpeech;
    (globalThis as Record<string, unknown>).SpeechSynthesisUtterance = origUtterance;
});

describe("Narrator", () => {
    test("speaks chunks sequentially, advances through onEnd, and pauses at book end", async () => {
        const spoken: string[] = [];
        const states: boolean[] = [];
        const engine: SpeechEngine = {
            async speak(text) {
                spoken.push(text);
                return "done";
            },
            cancel() {},
            async voices() {
                return [];
            },
        };

        let chapter = 0;
        const narrator = new Narrator<Chunk>(engine, {
            options: (): SpeakOptions => ({ rate: 1, voice: "", lang: "en" }),
            onChunk() {},
            async onEnd() {
                if (chapter === 0) {
                    chapter = 1;
                    narrator.load([{ text: "Chapter two." }], 0);
                    return true;
                }
                return false;
            },
            onState: (p) => states.push(p),
            onError: (err) => {
                throw err;
            },
        });

        narrator.load([{ text: "First." }, { text: "Second." }], 0);
        narrator.play();
        await new Promise((r) => setTimeout(r, 20));

        expect(spoken).toEqual(["First.", "Second.", "Chapter two."]);
        expect(narrator.playing).toBe(false);
        expect(states).toEqual([true, false]);
    });

    test("skip(-1) at index 0 invokes onStart to jump to the previous chapter's last chunk", async () => {
        const spoken: string[] = [];
        let resolveSpeak!: () => void;
        const engine: SpeechEngine = {
            async speak(text) {
                spoken.push(text);
                if (spoken.length === 1) {
                    await new Promise<void>((r) => (resolveSpeak = r));
                    return "cancelled";
                }
                return "done";
            },
            cancel() {
                resolveSpeak?.();
            },
            async voices() {
                return [];
            },
        };

        let onStartCalls = 0;
        const narrator = new Narrator<Chunk>(engine, {
            options: (): SpeakOptions => ({ rate: 1, voice: "", lang: "en" }),
            onChunk() {},
            async onStart() {
                onStartCalls++;
                narrator.load([{ text: "Prev A." }, { text: "Prev B." }], 1);
                return true;
            },
            async onEnd() {
                return false;
            },
            onState() {},
            onError: (err) => {
                throw err;
            },
        });

        narrator.load([{ text: "Ch2 start." }], 0);
        narrator.play();
        await new Promise((r) => setTimeout(r, 10));
        narrator.skip(-1);
        await new Promise((r) => setTimeout(r, 25));

        expect(onStartCalls).toBe(1);
        expect(spoken).toEqual(["Ch2 start.", "Prev B."]);
    });

    test("setRate updates live without restarting when engine.setRate returns true", async () => {
        let speaks = 0;
        const liveRates: number[] = [];
        let finishSpeak!: () => void;
        const engine: SpeechEngine = {
            async speak() {
                speaks++;
                await new Promise<void>((r) => (finishSpeak = r));
                return "done";
            },
            cancel() {
                finishSpeak?.();
            },
            async voices() {
                return [];
            },
            setRate(rate) {
                liveRates.push(rate);
                return true;
            },
        };

        const narrator = new Narrator<Chunk>(engine, {
            options: (): SpeakOptions => ({ rate: 1, voice: "", lang: "en" }),
            onChunk() {},
            async onEnd() {
                return false;
            },
            onState() {},
            onError: (err) => {
                throw err;
            },
        });

        narrator.load([{ text: "Sentence." }], 0);
        narrator.play();
        await new Promise((r) => setTimeout(r, 10));
        narrator.setRate(1.5);
        await new Promise((r) => setTimeout(r, 10));

        expect(speaks).toBe(1);
        expect(liveRates).toEqual([1.5]);
        finishSpeak();
        narrator.pause();
    });
});

describe("skipping", () => {
    const setup = () => {
        const spoken: string[] = [];
        const shown: string[] = [];
        let stop: (() => void) | null = null;
        const engine: SpeechEngine = {
            speak(text) {
                spoken.push(text);
                return new Promise((r) => (stop = () => r("cancelled")));
            },
            cancel() {
                stop?.();
                stop = null;
            },
            async voices() {
                return [];
            },
        };
        const narrator = new Narrator<Chunk>(engine, {
            options: (): SpeakOptions => ({ rate: 1, voice: "", lang: "en" }),
            onChunk: (c) => void shown.push(c.text),
            onEnd: async () => false,
            onState() {},
            onError: (err) => {
                throw err;
            },
        });
        narrator.load(Array.from({ length: 50 }, (_, i) => ({ text: `${i}` })));
        return { narrator, spoken, shown };
    };
    const wait = (ms: number): Promise<void> => new Promise((r) => setTimeout(r, ms));

    test("one skip speaks at once; a run of them shows each and speaks only the last", async () => {
        const { narrator, spoken, shown } = setup();
        narrator.play();
        await wait(5);
        narrator.skip(1);
        await wait(5);
        expect(spoken).toEqual(["0", "1"]);
        for (let i = 0; i < 10; i++) {
            narrator.skip(1);
            await wait(20);
        }
        expect(spoken).toEqual(["0", "1"]);
        expect(shown).toContain("7");
        expect(narrator.playing).toBe(true);
        await wait(350);
        expect(spoken).toEqual(["0", "1", "11"]);
    });

    test("back and then forward aren't a run: each speaks at once", async () => {
        const { narrator, spoken } = setup();
        narrator.load([{ text: "a" }, { text: "b" }, { text: "c" }], 1);
        narrator.play();
        await wait(5);
        narrator.skip(-1);
        await wait(5);
        narrator.skip(1);
        await wait(5);
        expect(spoken).toEqual(["b", "a", "b"]);
        narrator.pause();
    });

    test("paused during a run, it stays silent", async () => {
        const { narrator, spoken } = setup();
        narrator.play();
        await wait(5);
        narrator.skip(1);
        narrator.skip(1);
        narrator.pause();
        await wait(350);
        expect(narrator.playing).toBe(false);
        expect(spoken).not.toContain("2");
        narrator.play();
        await wait(5);
        expect(spoken.at(-1)).toBe("2");
        narrator.pause();
    });
});

describe("browserVoices & browserEngine", () => {
    test("does not permanently latch an empty voice list after timeout and resumes paused speechSynthesis", async () => {
        const listeners = new Map<string, Set<() => void>>();
        let currentVoices: SpeechSynthesisVoice[] = [];
        let resumeCalled = 0;
        let lastUtterance: { onend?: (() => void) | null } | null = null;

        const fakeSpeech = {
            paused: true,
            getVoices: () => currentVoices,
            addEventListener: (ev: string, fn: () => void) => {
                let set = listeners.get(ev);
                if (!set) {
                    set = new Set();
                    listeners.set(ev, set);
                }
                set.add(fn);
            },
            removeEventListener: (ev: string, fn: () => void) => {
                listeners.get(ev)?.delete(fn);
            },
            resume: () => {
                resumeCalled++;
                fakeSpeech.paused = false;
            },
            cancel: () => {},
            speak: (u: { onend?: (() => void) | null }) => {
                lastUtterance = u;
                queueMicrotask(() => u.onend?.());
            },
        };

        class FakeUtterance {
            text: string;
            lang = "";
            rate = 1;
            voice: SpeechSynthesisVoice | null = null;
            onend: (() => void) | null = null;
            onerror: ((e: { error: string }) => void) | null = null;
            constructor(text: string) {
                this.text = text;
            }
        }

        (globalThis as Record<string, unknown>).speechSynthesis = fakeSpeech;
        (globalThis as Record<string, unknown>).SpeechSynthesisUtterance = FakeUtterance;
        (globalThis as Record<string, unknown>).window = { speechSynthesis: fakeSpeech };

        // First call times out while browser still has no voices.
        const first = await browserVoices(10);
        expect(first).toEqual([]);

        // Voices arrive later: next call must pick them up instead of returning cached [].
        currentVoices = [{ voiceURI: "v1", name: "Alex", lang: "en-US" } as SpeechSynthesisVoice];
        const second = await browserVoices(10);
        expect(second.length).toBe(1);
        expect(second[0]?.name).toBe("Alex");

        // browserEngine.speak() calls resume() when speechSynthesis.paused is true.
        const engine = browserEngine();
        const res = await engine.speak("Hello world.", { rate: 1, voice: "v1", lang: "en-US" });
        expect(res).toBe("done");
        expect(resumeCalled).toBe(1);
        expect(lastUtterance).not.toBeNull();
    });

    test("progress() goes by the words the voice reports, else by the time since it started", async () => {
        type Fake = { text: string; onstart?: () => void; onboundary?: (e: unknown) => void; onend?: () => void };
        let now: Fake | null = null;
        const synth = Object.assign(new EventTarget(), {
            paused: false,
            getVoices: () => [{ voiceURI: "v", name: "V", lang: "en" }],
            speak: (u: Fake) => (now = u),
            cancel() {},
            resume() {},
        });
        (globalThis as Record<string, unknown>).window = { speechSynthesis: synth, SpeechSynthesisUtterance: class {} };
        (globalThis as Record<string, unknown>).speechSynthesis = synth;
        (globalThis as Record<string, unknown>).SpeechSynthesisUtterance = class {
            constructor(public text: string) {}
        };
        const engine = browserEngine();
        const opts: SpeakOptions = { rate: 1, voice: "", lang: "en" };
        expect(engine.progress!()).toBe(0);
        const done = engine.speak("0123456789", opts);
        await new Promise((r) => setTimeout(r, 5));
        const u = now as unknown as Fake;
        expect(engine.progress!()).toBe(0); // not started
        u.onstart!();
        await new Promise((r) => setTimeout(r, 60));
        const byTime = engine.progress!();
        expect(byTime).toBeGreaterThan(0.05); // 15 letters a second
        expect(byTime).toBeLessThan(0.6);
        u.onboundary!({ name: "word", charIndex: 7 });
        expect(engine.progress!()).toBe(0.7);
        u.onend!();
        expect(await done).toBe("done");
        expect(engine.progress!()).toBe(0);
    });
});
