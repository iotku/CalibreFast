import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { audioEngine, AudioNotAllowedError, TTSError, voiceRouter, type MyEngine } from "../web/tts-ai.ts";
import type { SpeakOptions, SpeechEngine } from "../web/tts.ts";

class FakeAudio {
    static instances: FakeAudio[] = [];
    static nextPlayError: Error | null = null;
    src = "";
    preload = "";
    loop = false;
    paused = true;
    ended = false;
    volume = 1;
    playbackRate = 1;
    preservesPitch = true;
    onended: (() => void) | null = null;
    onerror: (() => void) | null = null;
    onloadedmetadata: (() => void) | null = null;
    playCalls = 0;
    private listeners = new Map<string, Set<() => void>>();

    constructor(src?: string) {
        if (src) this.src = src;
        FakeAudio.instances.push(this);
    }

    addEventListener(type: string, fn: () => void): void {
        let set = this.listeners.get(type);
        if (!set) {
            set = new Set();
            this.listeners.set(type, set);
        }
        set.add(fn);
    }

    emit(type: string): void {
        for (const fn of this.listeners.get(type) ?? []) fn();
    }

    play(): Promise<void> {
        this.playCalls++;
        if (FakeAudio.nextPlayError) {
            const err = FakeAudio.nextPlayError;
            FakeAudio.nextPlayError = null;
            return Promise.reject(err);
        }
        this.paused = false;
        this.ended = false;
        this.emit("playing");
        return Promise.resolve();
    }

    pause(): void {
        const wasPlaying = !this.paused;
        this.paused = true;
        if (wasPlaying) this.emit("pause");
    }
}

const origAudio = (globalThis as Record<string, unknown>).Audio;
const origWindow = (globalThis as Record<string, unknown>).window;
const origCreateURL = URL.createObjectURL;
const origRevokeURL = URL.revokeObjectURL;

let createdUrls: string[] = [];
let revokedUrls: string[] = [];

beforeEach(() => {
    FakeAudio.instances = [];
    FakeAudio.nextPlayError = null;
    createdUrls = [];
    revokedUrls = [];
    (globalThis as Record<string, unknown>).Audio = FakeAudio;
    (globalThis as Record<string, unknown>).window = {
        setTimeout: globalThis.setTimeout.bind(globalThis),
        clearTimeout: globalThis.clearTimeout.bind(globalThis),
    };
    let seq = 0;
    URL.createObjectURL = () => {
        const u = `blob:test-${++seq}`;
        createdUrls.push(u);
        return u;
    };
    URL.revokeObjectURL = (u: string) => {
        revokedUrls.push(u);
    };
});

afterEach(() => {
    (globalThis as Record<string, unknown>).Audio = origAudio;
    (globalThis as Record<string, unknown>).window = origWindow;
    URL.createObjectURL = origCreateURL;
    URL.revokeObjectURL = origRevokeURL;
});

const OPTS: SpeakOptions = { rate: 1.25, voice: "af_heart", lang: "en-US", volume: 1, evenLoudness: false };

describe("audioEngine", () => {
    test("cancel() resolves speak() promise with cancelled and revokes blob URL", async () => {
        const engine = audioEngine(
            async () => new Blob(["fake-audio"], { type: "audio/mpeg" }),
            async () => ({ voices: [], complete: true }),
        );

        const speakPromise = engine.speak("Hello world.", OPTS);
        await new Promise((r) => setTimeout(r, 10));
        expect(createdUrls.length).toBeGreaterThanOrEqual(1);
        const speechBlobUrl = createdUrls[createdUrls.length - 1]!;

        engine.cancel();
        const result = await speakPromise;
        expect(result).toBe("cancelled");
        expect(revokedUrls).toContain(speechBlobUrl);
    });

    test("prime() unlocks both silence (keep) and speech (audio) elements inside the tap", async () => {
        const engine = audioEngine(
            async () => new Blob(["fake-audio"], { type: "audio/mpeg" }),
            async () => ({ voices: [], complete: true }),
        );
        const [audioEl, keepEl] = FakeAudio.instances;
        expect(audioEl).toBeDefined();
        expect(keepEl).toBeDefined();

        engine.prime?.(OPTS);
        await new Promise((r) => setTimeout(r, 10));

        expect(keepEl!.playCalls).toBe(1);
        expect(audioEl!.playCalls).toBe(1);
        expect(audioEl!.paused).toBe(true);
    });

    test("hold(false) aborts in-flight prefetched requests", async () => {
        let aborted = 0;
        const engine = audioEngine(
            async (_text, _voice, signal) =>
                new Promise<Blob>((_resolve, reject) => {
                    signal.addEventListener("abort", () => {
                        aborted++;
                        reject(new DOMException("aborted", "AbortError"));
                    });
                }),
            async () => ({ voices: [], complete: true }),
        );

        engine.hold?.(true, OPTS);
        engine.prefetch?.(["Next one.", "Next two."], OPTS);
        engine.hold?.(false, OPTS);
        expect(aborted).toBe(2);
    });

    test("paused() does not kill startup while a slow fetch is in flight and keep never played", async () => {
        let interrupted = 0;
        let resolveFetch!: (b: Blob) => void;
        const engine = audioEngine(
            () => new Promise<Blob>((r) => (resolveFetch = r)),
            async () => ({ voices: [], complete: true }),
        );
        engine.onInterrupted = () => interrupted++;

        const [audioEl, keepEl] = FakeAudio.instances;
        // Simulate keep.play() being blocked on initial hold while fetch is slow.
        FakeAudio.nextPlayError = new DOMException("blocked", "NotAllowedError");
        engine.hold?.(true, OPTS);

        const p = engine.speak("Slow first sentence.", OPTS);
        // Trigger pause event on keep while fetch is still pending for >300 ms.
        keepEl!.emit("pause");
        await new Promise((r) => setTimeout(r, 340));
        expect(interrupted).toBe(0);

        resolveFetch(new Blob(["mp3"], { type: "audio/mpeg" }));
        await new Promise((r) => setTimeout(r, 10));
        audioEl!.onended?.();
        expect(await p).toBe("done");
    });

    test("surfaces AudioNotAllowedError when browser blocks audio.play()", async () => {
        const engine = audioEngine(
            async () => new Blob(["fake"], { type: "audio/mpeg" }),
            async () => ({ voices: [], complete: true }),
        );
        FakeAudio.nextPlayError = new DOMException("no gesture", "NotAllowedError");
        await expect(engine.speak("Hello.", OPTS)).rejects.toBeInstanceOf(AudioNotAllowedError);
    });

    test("emits onBuffering around fetch/play and updates playbackRate live via setRate()", async () => {
        const events: boolean[] = [];
        let resolveFetch!: (b: Blob) => void;
        const engine = audioEngine(
            () => new Promise<Blob>((r) => (resolveFetch = r)),
            async () => ({ voices: [], complete: true }),
        );
        engine.onBuffering = (b) => events.push(b);

        const [audioEl] = FakeAudio.instances;
        expect(engine.setRate?.(1.75)).toBe(false); // not playing yet

        const p = engine.speak("Buffered sentence.", OPTS);
        expect(events).toEqual([true]);

        resolveFetch(new Blob(["fake"], { type: "audio/mpeg" }));
        await new Promise((r) => setTimeout(r, 10));
        expect(events).toEqual([true, false]);

        expect(engine.setRate?.(1.75)).toBe(true);
        expect(audioEl!.playbackRate).toBe(1.75);

        audioEl!.onended?.();
        expect(await p).toBe("done");
    });
});

describe("voiceRouter", () => {
    const stubEngine = (impl: Partial<SpeechEngine> = {}): SpeechEngine => ({
        async speak() {
            return "done";
        },
        cancel() {},
        async voices() {
            return [];
        },
        ...impl,
    });

    test("a browser with no voices reads with an AI one, chosen or not", async () => {
        const voices: string[] = [];
        let mine: MyEngine | null = null;
        let error: Error | null = null;
        const speaks = (name: string) =>
            stubEngine({
                async speak(_t, opts) {
                    voices.push(`${name}:${opts.voice}`);
                    if (error) throw error;
                    return "done";
                },
            });
        const router = voiceRouter(() => {}, { browser: null, server: speaks("server"), readMyEngine: () => mine, makeUserEngine: () => speaks("mine") });
        await router.speak("Hi.", { ...OPTS, voice: "" });
        await router.speak("Hi.", { ...OPTS, voice: "server:af_heart" });
        await router.speak("Hi.", { ...OPTS, voice: "a voice of another browser" });
        mine = { url: "http://127.0.0.1:1/v1" } as MyEngine;
        await router.speak("Hi.", { ...OPTS, voice: "" });
        expect(voices).toEqual(["server:", "server:af_heart", "server:", "mine:"]);

        // The server has none: said as it is, not as a voice that failed.
        mine = null;
        error = new TTSError("the server has no voice set up", 404);
        const g = globalThis as Record<string, unknown>;
        const document = g["document"];
        g["document"] = {};
        await expect(router.speak("Hi.", { ...OPTS, voice: "" })).rejects.toThrow("No speech voice is available");
        g["document"] = { documentElement: { hasAttribute: () => true } };
        await expect(router.speak("Hi.", { ...OPTS, voice: "" })).rejects.toThrow("a TV has no voice of its own");
        g["document"] = document;
    });

    test("does not fall back or lock out AI on AudioNotAllowedError", async () => {
        let fallbacks = 0;
        let browserCalls = 0;
        let serverCalls = 0;
        const router = voiceRouter(() => fallbacks++, {
            browser: stubEngine({
                async speak() {
                    browserCalls++;
                    return "done";
                },
            }),
            server: stubEngine({
                async speak() {
                    serverCalls++;
                    if (serverCalls === 1) throw new AudioNotAllowedError();
                    return "done";
                },
            }),
            readMyEngine: () => null,
        });

        await expect(router.speak("Hi.", { ...OPTS, voice: "server:af_heart" })).rejects.toBeInstanceOf(AudioNotAllowedError);
        expect(fallbacks).toBe(0);
        expect(browserCalls).toBe(0);

        // Next call still routes to server immediately (no 60 s lockout).
        expect(await router.speak("Hi.", { ...OPTS, voice: "server:af_heart" })).toBe("done");
        expect(serverCalls).toBe(2);
    });

    test("retries once on 429 and retries with default voice on 400 unlisted voice", async () => {
        let fallbacks = 0;
        let voicesChanged = 0;
        const voicesSeen: string[] = [];
        let calls = 0;

        const router = voiceRouter(() => fallbacks++, {
            browser: stubEngine(),
            server: stubEngine({
                async speak(_t, opts) {
                    calls++;
                    voicesSeen.push(opts.voice);
                    if (calls === 1) throw new TTSError("too many requests", 429);
                    if (calls === 3) throw new TTSError("no such voice", 400);
                    return "done";
                },
            }),
            readMyEngine: () => null,
            rateLimitWaitMs: 5,
        });
        router.onVoicesChanged = () => voicesChanged++;

        expect(await router.speak("One.", { ...OPTS, voice: "server:af_heart" })).toBe("done");
        expect(calls).toBe(2);
        expect(fallbacks).toBe(0);

        expect(await router.speak("Two.", { ...OPTS, voice: "server:removed_voice" })).toBe("done");
        expect(voicesSeen.slice(-2)).toEqual(["removed_voice", ""]);
        expect(voicesChanged).toBe(1);
        expect(fallbacks).toBe(0);
    });

    test("clearFailures() resets 60s lockout and dynamically reloads myEngine()", async () => {
        let serverFails = true;
        let serverCalls = 0;
        let browserCalls = 0;
        let currentMine: MyEngine | null = null;
        let mineUrls: string[] = [];

        const router = voiceRouter(() => {}, {
            browser: stubEngine({
                async speak() {
                    browserCalls++;
                    return "done";
                },
            }),
            server: stubEngine({
                async speak() {
                    serverCalls++;
                    if (serverFails) throw new TTSError("bad gateway", 502);
                    return "done";
                },
            }),
            readMyEngine: () => currentMine,
            makeUserEngine: (e) => {
                mineUrls.push(e.url);
                return stubEngine({
                    async voicesResult() {
                        return { voices: [{ id: "v1", label: "v1", lang: "", group: "My AI voice" }], complete: true };
                    },
                });
            },
        });

        // Server fails once -> falls back to browser.
        expect(await router.speak("Hi.", { ...OPTS, voice: "server:af_heart" })).toBe("done");
        expect(serverCalls).toBe(1);
        expect(browserCalls).toBe(1);

        // Server recovers, clearFailures() lets next speak() use server immediately.
        serverFails = false;
        router.clearFailures?.();
        expect(await router.speak("Again.", { ...OPTS, voice: "server:af_heart" })).toBe("done");
        expect(serverCalls).toBe(2);
        expect(browserCalls).toBe(1);

        // User saves a personal engine without reloading the page: voicesResult() picks it up.
        currentMine = { url: "http://localhost:8880/v1", model: "kokoro", key: "", voices: [] };
        const res = await router.voicesResult!();
        expect(mineUrls).toEqual(["http://localhost:8880/v1"]);
        expect(res.voices.some((v) => v.id === "mine:v1")).toBe(true);
    });
});
