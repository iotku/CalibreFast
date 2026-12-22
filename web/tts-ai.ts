/**
 * Self-hosted AI voices for read aloud: engines speaking the OpenAI-
 * compatible speech API (POST {base}/audio/speech → audio), such as
 * Kokoro-FastAPI. Two of them, side by side with the browser's voices in the
 * reader's voice menu:
 *
 * - the server's: set up by an admin; the server passes each sentence on to
 *   it (POST /api/tts, Go: tts.go), so its key stays on the server;
 * - the user's own (on their computer, say): set in Preferences, kept on
 *   this device only, and called by the browser directly, so it must allow
 *   this site (CORS). See docs/TTS.md.
 *
 * Each chunk's audio is fetched (two ahead, as the narrator asks; requests
 * for chunks no longer wanted, after a skip, are aborted so the engine isn't
 * kept busy with them), set to the
 * volume asked (tts-stitch.ts), played in an <audio>, and sped up with
 * playbackRate, which keeps the pitch. Another <audio> plays silence under
 * it the whole time the narrator reads.
 */

import { sentencesIn } from "./sentences.js";
import { onTV } from "./shell.js";
import { decodeClips, render } from "./tts-stitch.js";
import {
    browserEngine,
    browserSpeechAvailable,
    silence,
    type SpeakOptions,
    type SpeakResult,
    type SpeechEngine,
    type Voice,
    type VoiceListResult,
} from "./tts.js";

/** Thrown when the browser blocks audio.play() (autoplay policy); not an engine failure. */
export class AudioNotAllowedError extends Error {
    constructor(message = "Tap Play to allow audio on this device.") {
        super(message);
        this.name = "AudioNotAllowedError";
    }
}

/** HTTP failure from an AI speech engine, preserving status for retry/recovery decisions. */
export class TTSError extends Error {
    constructor(
        message: string,
        readonly status?: number,
    ) {
        super(message);
        this.name = "TTSError";
    }
}

// ---- the user's own engine (localStorage) ---------------------------------------

export const MY_ENGINE_KEY = "cf-tts-engine";

export interface MyEngine {
    /** The API's base, such as http://localhost:8880/v1. */
    url: string;
    model: string;
    /** Sent as a bearer token, if set. */
    key: string;
    /** Empty: ask the engine (GET {base}/audio/voices). */
    voices: string[];
}

export function myEngine(): MyEngine | null {
    try {
        const v = JSON.parse(localStorage.getItem(MY_ENGINE_KEY) ?? "null") as Partial<MyEngine> | null;
        if (!v || typeof v.url !== "string" || !engineUrlOk(v.url)) return null;
        return {
            url: v.url,
            model: typeof v.model === "string" ? v.model : "",
            key: typeof v.key === "string" ? v.key : "",
            voices: Array.isArray(v.voices) ? v.voices.filter((x): x is string => typeof x === "string") : [],
        };
    } catch {
        return null;
    }
}

export function setMyEngine(e: MyEngine | null): void {
    if (e) localStorage.setItem(MY_ENGINE_KEY, JSON.stringify(e));
    else localStorage.removeItem(MY_ENGINE_KEY);
}

/** An http(s) URL with a host, and nothing that would carry it elsewhere. */
export function engineUrlOk(s: string): boolean {
    try {
        const u = new URL(s);
        return (u.protocol === "http:" || u.protocol === "https:") && !!u.host && !u.username && !u.password && !u.search && !u.hash;
    } catch {
        return false;
    }
}

/** Voice names out of an engine's GET /audio/voices: a list of names or {id|name}. */
export function voiceNames(body: unknown): string[] {
    const o = body && typeof body === "object" ? (body as { voices?: unknown; data?: unknown }) : {};
    // {"voices": [...]} (Kokoro-FastAPI), {"data": [...]} (mlx-audio), or a bare list.
    const list = Array.isArray(body) ? body : Array.isArray(o.voices) ? o.voices : Array.isArray(o.data) ? o.data : [];
    const out: string[] = [];
    for (const v of list) {
        const name = typeof v === "string" ? v : v && typeof v === "object" ? ((v as { id?: unknown }).id ?? (v as { name?: unknown }).name) : null;
        if (typeof name === "string" && name && name.length <= 100 && !out.includes(name)) out.push(name);
    }
    return out.slice(0, 200);
}

// ---- playing fetched audio ------------------------------------------------------

export type FetchAudio = (text: string, voice: string, signal: AbortSignal) => Promise<Blob>;

/** A chunk's sentences, decoded; or its audio as it came, where the browser can't decode it. */
type ChunkAudio = { parts: Float32Array[] } | { raw: Blob };

/** Audio is kept for this many chunks (the one playing and those fetched ahead). */
const CACHE = 6;

export function audioEngine(fetchAudio: FetchAudio, listVoices: () => Promise<VoiceListResult>, reachable?: () => Promise<boolean>): SpeechEngine {
    // Two elements: the sentences, and silence on a loop that plays the whole
    // time the narrator does (see tts.ts). The silence has to be its own,
    // never swapped out: a sentence is mostly shorter than five seconds, and
    // Chrome on Android drops the media controls and lets a hidden page be
    // suspended while only audio that short plays.
    const audio = new Audio();
    audio.preload = "auto";
    const keep = new Audio(silence());
    keep.loop = true;
    // Chunks' audio by key, oldest first. An entry still being fetched can be
    // aborted: when the narrator moves on (a skip, a new voice), the chunks it
    // no longer wants would otherwise keep the engine (which mostly speaks one
    // request at a time) busy ahead of the one it wants now.
    type Entry = { p: Promise<ChunkAudio>; ctl: AbortController; fetched: boolean };
    const cache = new Map<string, Entry>();
    let ahead = new Set<string>(); // the keys last prefetched
    let settle: ((r: SpeakResult | Error) => void) | null = null;
    let speaking = 0; // each speak() and cancel() moves it on
    let held = false;
    let keepPlaying = false; // true once keep actually started playing since hold(true)
    let fetching = false; // true while speak() is awaiting fetch/decode
    let audioPrimed = false; // true once audio.play() has succeeded inside a user gesture

    /** The silence playing, if held (again: something else may have paused it). */
    const gap = (): void => {
        if (held && keep.paused) keep.play().catch(() => {});
    };

    keep.addEventListener("playing", () => {
        keepPlaying = true;
    });

    // A pause that isn't ours (held is off by then, cancel() clears settle,
    // the end of a sentence is ended too) is the system's: a call, another
    // app. Checked a moment later, once both elements have heard of it: iOS
    // may pause the silence for the sentence, which then plays on.
    let check = 0;
    const paused = (): void => {
        if (!held || check) return;
        check = window.setTimeout(() => {
            check = 0;
            const sentence = !!settle && !audio.paused && !audio.ended;
            if (!held || !keep.paused || sentence) return;
            // While fetching/decoding a slow first sentence, an unstarted silence
            // loop isn't an OS interruption.
            if (fetching && !keepPlaying) return;
            held = false;
            keepPlaying = false;
            audio.pause();
            engine.onInterrupted?.();
        }, 300);
    };
    keep.addEventListener("pause", paused);
    audio.addEventListener("pause", () => {
        if (settle && !audio.ended) paused();
    });

    /**
     * A chunk's audio: each sentence fetched on its own, decoded and trimmed,
     * to be put together with our pauses at the volume asked (tts-stitch.ts),
     * as the engine reads it, where the browser can't. What's kept is the
     * decoded sentences, so a new volume doesn't fetch them again.
     */
    const chunkAudio = async (text: string, voice: string, lang: string, signal: AbortSignal): Promise<ChunkAudio> => {
        const sentences = sentencesIn(text, lang);
        const clips =
            sentences.length < 2 ? [await fetchAudio(text, voice, signal)] : await Promise.all(sentences.map((p) => fetchAudio(p, voice, signal)));
        const parts = await decodeClips(clips);
        if (parts) return { parts };
        return { raw: clips.length === 1 ? clips[0] : await fetchAudio(text, voice, signal) };
    };

    const keyOf = (text: string, opts: SpeakOptions): string => `${opts.voice}\n${opts.lang}\n${text}`;

    const audioFor = (text: string, opts: SpeakOptions): Promise<ChunkAudio> => {
        const key = keyOf(text, opts);
        let e = cache.get(key);
        if (e) {
            cache.delete(key); // to the newest end
        } else {
            const ctl = new AbortController();
            const entry: Entry = { p: chunkAudio(text, opts.voice, opts.lang, ctl.signal), ctl, fetched: false };
            entry.p.then(
                () => (entry.fetched = true),
                () => {
                    if (cache.get(key) === entry) cache.delete(key); // a failure isn't kept
                },
            );
            e = entry;
        }
        cache.set(key, e);
        while (cache.size > CACHE) cache.delete(cache.keys().next().value as string);
        return e.p;
    };

    /** Abort the chunks still being fetched that aren't wanted now. */
    const keepOnly = (wanted: Set<string>): void => {
        for (const [key, e] of cache) {
            if (e.fetched || wanted.has(key)) continue;
            e.ctl.abort();
            cache.delete(key);
        }
    };

    const applyRate = (rate: number): void => {
        audio.playbackRate = rate;
        audio.preservesPitch = true;
    };

    const engine: SpeechEngine = {
        async speak(text, opts) {
            const run = ++speaking;
            gap();
            // Wanted now: this chunk, and those the narrator just prefetched
            // after it. Anything else still being fetched is from before a skip.
            const key = keyOf(text, opts);
            keepOnly(new Set([key, ...ahead]));
            let chunk: ChunkAudio;
            fetching = true;
            engine.onBuffering?.(true);
            try {
                chunk = await audioFor(text, opts);
            } catch (err) {
                if (run === speaking) engine.onBuffering?.(false);
                if (run !== speaking) return "cancelled"; // moved on meanwhile (its fetch may have been aborted)
                throw err;
            } finally {
                if (run === speaking) fetching = false;
            }
            if (run !== speaking) return "cancelled"; // cancel() came while it was fetched
            const volume = Math.max(0, opts.volume ?? 1);
            const blob = "parts" in chunk ? render(chunk.parts, { volume, even: !!opts.evenLoudness }) : chunk.raw;
            return new Promise<SpeakResult>((resolve, reject) => {
                const url = URL.createObjectURL(blob);
                const finish = (r: SpeakResult | Error): void => {
                    if (settle !== done) return;
                    settle = null;
                    engine.onBuffering?.(false);
                    audio.onended = audio.onerror = audio.onloadedmetadata = null;
                    URL.revokeObjectURL(url);
                    // Silence again at once, if iOS paused it, still in the
                    // "ended" event: a hidden page may not be let start audio later.
                    if (r === "done") gap();
                    if (r instanceof Error) reject(r);
                    else resolve(r);
                };
                const done = (r: SpeakResult | Error): void => finish(r);
                settle?.("cancelled");
                settle = done;
                audio.onended = () => finish("done");
                audio.onerror = () => finish(new Error("the voice's audio can't be played"));
                // Safari may reset playbackRate to 1 when a new source's metadata loads.
                audio.onloadedmetadata = () => applyRate(opts.rate);
                audio.src = url;
                // Not decoded (no Web Audio): only quieter, and not on iOS.
                audio.volume = "parts" in chunk ? 1 : Math.min(1, volume);
                applyRate(opts.rate);
                audio
                    .play()
                    .then(() => {
                        audioPrimed = true;
                        if (settle === done) {
                            engine.onBuffering?.(false);
                            applyRate(opts.rate);
                        }
                    })
                    .catch((err: unknown) => {
                        if (err instanceof DOMException && err.name === "AbortError") return; // another source took over
                        if (err instanceof DOMException && err.name === "NotAllowedError") {
                            // Autoplay blocked: tell the user to tap Play without marking the AI voice broken.
                            finish(new AudioNotAllowedError());
                            return;
                        }
                        finish(err instanceof Error ? err : new Error(String(err)));
                    });
            });
        },
        cancel() {
            speaking++;
            fetching = false;
            engine.onBuffering?.(false);
            // Call settle BEFORE clearing it or pausing audio: finish() checks
            // settle === done, revokes the blob URL, resolves the speak() Promise,
            // and clears settle so audio.pause() doesn't trigger paused().
            settle?.("cancelled");
            audio.onended = audio.onerror = audio.onloadedmetadata = null;
            audio.pause();
            gap();
        },
        progress() {
            // Not this chunk's audio yet (being fetched), or its length isn't known.
            if (!settle || !Number.isFinite(audio.duration) || audio.duration <= 0) return 0;
            return Math.min(1, audio.currentTime / audio.duration);
        },
        setRate(rate) {
            if (!settle || audio.paused || audio.ended) return false;
            applyRate(rate);
            return true;
        },
        async voices() {
            return (await listVoices()).voices;
        },
        voicesResult: listVoices,
        reachable,
        prefetch(texts, opts) {
            ahead = new Set(texts.map((t) => keyOf(t, opts)));
            for (const t of texts) void audioFor(t, opts).catch(() => {});
        },
        prime() {
            // In the tap: unlock BOTH keep (silence) and audio (sentences), since
            // Safari/iOS blesses autoplay per HTMLMediaElement.
            held = true;
            gap();
            if (!settle && !audioPrimed) {
                audio.onended = audio.onerror = audio.onloadedmetadata = null;
                audio.src = silence();
                audio
                    .play()
                    .then(() => {
                        audioPrimed = true;
                        if (!settle) audio.pause();
                    })
                    .catch(() => {
                        /* handled if speak() hits NotAllowedError */
                    });
            }
        },
        hold(on) {
            held = on;
            if (on) {
                gap();
                return;
            }
            keepPlaying = false;
            keep.pause();
            if (!settle) audio.pause();
            // Pausing or closing: stop hammering the engine with prefetched chunks.
            keepOnly(new Set());
        },
    };
    return engine;
}

async function failure(res: Response): Promise<TTSError> {
    const text = (await res.text().catch(() => "")).trim().slice(0, 200);
    return new TTSError(text || `HTTP ${res.status}`, res.status);
}

/** How long GET /api/tts/status may take; the server's own probe takes up to 4 s. */
const STATUS_TIMEOUT_MS = 5000;

/** The server's voice (POST /api/tts). */
export function serverEngine(): SpeechEngine {
    return audioEngine(
        async (input, voice, signal) => {
            const res = await fetch("/api/tts", {
                method: "POST",
                signal,
                credentials: "same-origin",
                headers: { "content-type": "application/json" },
                body: JSON.stringify({ input, voice }),
            });
            if (!res.ok) throw await failure(res);
            return res.blob();
        },
        async () => {
            try {
                const res = await fetch("/api/tts/voices", { credentials: "same-origin" });
                if (!res.ok) return { voices: [], complete: false };
                const { on, voices, ok } = (await res.json()) as { on: boolean; voices: string[]; ok?: boolean };
                if (!on) return { voices: [], complete: true };
                if (ok === false && !voices.length) return { voices: [], complete: false };
                const list = voices.length ? voices : [""];
                return {
                    voices: list.map((v) => ({ id: v, label: v || "Default", lang: "", group: "This server's AI voice" })),
                    complete: ok !== false,
                };
            } catch {
                return { voices: [], complete: false };
            }
        },
        async () => {
            try {
                const res = await fetch("/api/tts/status", { credentials: "same-origin", signal: AbortSignal.timeout(STATUS_TIMEOUT_MS) });
                return res.ok && ((await res.json()) as { up: boolean }).up === true;
            } catch {
                return false; // no good connection to the server: ask again later
            }
        },
    );
}

/** The user's own engine, called from the browser. */
export function userEngine(e: MyEngine): SpeechEngine {
    const base = e.url.replace(/\/+$/, "");
    const model = e.model || "tts-1";
    const auth: Record<string, string> = e.key ? { authorization: `Bearer ${e.key}` } : {};
    return audioEngine(
        async (input, voice, signal) => {
            const res = await fetch(`${base}/audio/speech`, {
                method: "POST",
                signal,
                credentials: "omit",
                headers: { "content-type": "application/json", ...auth },
                body: JSON.stringify({ model, voice, input, response_format: "mp3", ...(kokoroLang(voice) ? { lang_code: kokoroLang(voice) } : {}) }),
            });
            if (!res.ok) throw await failure(res);
            return res.blob();
        },
        async () => {
            let names = e.voices;
            let complete = true;
            if (!names.length) {
                try {
                    const res = await fetch(`${base}/audio/voices?model=${encodeURIComponent(model)}`, { credentials: "omit", headers: auth });
                    if (res.ok) names = voiceNames(await res.json());
                    else complete = false;
                } catch {
                    complete = false; // not reachable now: speaking will say so, and retry on next open
                }
            }
            const list = names.length ? names : [""];
            return {
                voices: list.map((v) => ({ id: v, label: v || "Default", lang: "", group: "My AI voice" })),
                complete,
            };
        },
    );
}

/**
 * The language a Kokoro voice speaks, from its name ("bf_emma": "b", British
 * English), for engines that don't work it out (mlx-audio reads every voice
 * as American English unless told); "" for other voices. tts.go does the same.
 */
export function kokoroLang(voice: string): string {
    return /^[abefhijpz][fm]_./.test(voice) ? voice[0]! : "";
}

// ---- choosing by voice ------------------------------------------------------------

/** A voice id names its engine: "server:<voice>", "mine:<voice>", or a browser voice. */
const ENGINE_PREFIXES = ["server", "mine"] as const;
type EngineName = (typeof ENGINE_PREFIXES)[number] | "browser";

function split(voice: string): { engine: EngineName; voice: string } {
    for (const p of ENGINE_PREFIXES) if (voice.startsWith(`${p}:`)) return { engine: p, voice: voice.slice(p.length + 1) };
    return { engine: "browser", voice };
}

/** Whether a voice id names one of the AI voices (not the browser's own). */
export function isAIVoice(voice: string): boolean {
    return split(voice).engine !== "browser";
}

/** How long an AI voice that failed is passed over before it's tried again. */
const RETRY_MS = 60_000;
/** Brief pause before retrying a 429 Too Many Requests once. */
const RATE_LIMIT_WAIT_MS = 1500;

const noVoice = (): Error =>
    new Error(
        onTV()
            ? "a TV has no voice of its own. It needs an AI voice, which whoever runs the server can set up."
            : "No speech voice is available in this browser.",
    );

export interface VoiceRouterDeps {
    browser?: SpeechEngine | null;
    server?: SpeechEngine;
    readMyEngine?: () => MyEngine | null;
    makeUserEngine?: (e: MyEngine) => SpeechEngine;
    rateLimitWaitMs?: number;
}

/**
 * All the voices there are, as one engine: each chunk goes to the engine its
 * voice names. When an AI voice fails, the browser's reads on (onFallback
 * says so, once) and the AI voice is tried again a minute later, or sooner:
 * one that couldn't be reached is asked after with each sentence read in its
 * place, and used again from the next once it answers. A browser with no voices
 * reads with an AI voice even when none was chosen.
 */
export function voiceRouter(onFallback: (err: unknown) => void, deps: VoiceRouterDeps = {}): SpeechEngine {
    const browser = deps.browser !== undefined ? deps.browser : browserSpeechAvailable() ? browserEngine() : null;
    const server = deps.server ?? serverEngine();
    const readMine = deps.readMyEngine ?? myEngine;
    const makeMine = deps.makeUserEngine ?? userEngine;
    const rateWait = deps.rateLimitWaitMs ?? RATE_LIMIT_WAIT_MS;
    const engines: Partial<Record<EngineName, SpeechEngine>> = { server };
    if (browser) engines.browser = browser;
    let mineSig = "";
    const failedAt: Partial<Record<EngineName, number>> = {};
    // Those that failed for want of a connection, and so are worth asking after.
    const unreachable = new Set<EngineName>();
    const asking = new Set<EngineName>();
    const askAfter = (name: EngineName): void => {
        const e = engines[name];
        if (!unreachable.has(name) || asking.has(name) || !e?.reachable) return;
        asking.add(name);
        void e
            .reachable()
            .then((up) => {
                if (!up) return;
                unreachable.delete(name);
                delete failedAt[name];
            })
            .finally(() => asking.delete(name));
    };
    // The engine holding the audio (tts.ts): only one at a time, the one reading.
    let held = false;
    let holder: EngineName | null = null;
    let routerGen = 0;

    const syncMyEngine = (): void => {
        const mine = readMine();
        const sig = mine ? JSON.stringify(mine) : "";
        if (sig === mineSig) return;
        mineSig = sig;
        if (engines.mine) {
            engines.mine.cancel();
            engines.mine.hold?.(false, { rate: 1, voice: "", lang: "" });
            if (holder === "mine") holder = null;
            delete engines.mine;
        }
        delete failedAt.mine;
        unreachable.delete("mine");
        if (mine) {
            const e = makeMine(mine);
            e.onInterrupted = () => router.onInterrupted?.();
            e.onBuffering = (b) => router.onBuffering?.(b);
            engines.mine = e;
        }
    };
    syncMyEngine();

    const holdBy = (name: EngineName | null, opts: SpeakOptions): void => {
        if (holder && holder !== name) engines[holder]?.hold?.(false, opts);
        holder = name;
        if (name) engines[name]?.hold?.(true, opts);
    };

    const pick = (opts: SpeakOptions): { engine: SpeechEngine | null; opts: SpeakOptions; name: EngineName } => {
        syncMyEngine();
        const { engine: name, voice } = split(opts.voice);
        const e = engines[name];
        if (!e || (failedAt[name] ?? -Infinity) > Date.now() - RETRY_MS) {
            if (browser) return { engine: browser, opts: { ...opts, voice: "" }, name: "browser" };
            // No voice of its own (a TV's web view): an AI one is all there is,
            // chosen or not.
            const only: EngineName = e ? name : engines.mine ? "mine" : "server";
            return { engine: engines[only]!, opts: { ...opts, voice: only === name ? voice : "" }, name: only };
        }
        return { engine: e, opts: { ...opts, voice }, name };
    };

    const sleepCancelable = (ms: number, gen: number): Promise<boolean> =>
        new Promise((resolve) => {
            setTimeout(() => resolve(gen === routerGen), ms);
        });

    const router: SpeechEngine = {
        async speak(text, opts) {
            const gen = routerGen;
            const p = pick(opts);
            if (!p.engine) throw noVoice();
            if (held && holder !== p.name) holdBy(p.name, p.opts);
            // Standing in for an AI voice: see whether that one is back.
            const wanted = split(opts.voice).engine;
            if (wanted !== p.name) askAfter(wanted);
            try {
                return await p.engine.speak(text, p.opts);
            } catch (err) {
                if (gen !== routerGen) return "cancelled";
                if (err instanceof AudioNotAllowedError) throw err;
                if (p.name === "browser") throw err;
                // Never chosen, and not there (or not for a guest): there's no voice at all.
                if (!browser && wanted !== p.name && err instanceof TTSError && (err.status === 404 || err.status === 401)) throw noVoice();
                // Rate limit: brief wait and retry once instead of locking out AI for 60 s.
                if (err instanceof TTSError && err.status === 429) {
                    if (!(await sleepCancelable(rateWait, gen))) return "cancelled";
                    try {
                        return await p.engine.speak(text, p.opts);
                    } catch (retryErr) {
                        if (gen !== routerGen) return "cancelled";
                        if (retryErr instanceof AudioNotAllowedError) throw retryErr;
                        err = retryErr;
                    }
                }
                // Saved voice no longer offered after an admin update: fall back to the engine's default voice.
                if (err instanceof TTSError && err.status === 400 && p.opts.voice !== "") {
                    router.onVoicesChanged?.();
                    try {
                        return await p.engine.speak(text, { ...p.opts, voice: "" });
                    } catch (retryErr) {
                        if (gen !== routerGen) return "cancelled";
                        if (retryErr instanceof AudioNotAllowedError) throw retryErr;
                        err = retryErr;
                    }
                }
                failedAt[p.name] = Date.now();
                // 503: the server can't reach the engine. TypeError: fetch got no answer.
                if ((err instanceof TTSError && err.status === 503) || err instanceof TypeError) unreachable.add(p.name);
                else unreachable.delete(p.name);
                onFallback(err);
                if (!browser) throw err;
                if (held) holdBy("browser", opts);
                askAfter(p.name);
                return browser.speak(text, { ...opts, voice: "" });
            }
        },
        cancel() {
            routerGen++;
            for (const e of Object.values(engines)) e.cancel();
        },
        clearFailures() {
            for (const k of Object.keys(failedAt) as EngineName[]) delete failedAt[k];
            unreachable.clear();
        },
        setRate(rate) {
            return holder ? (engines[holder]?.setRate?.(rate) ?? false) : false;
        },
        progress() {
            return holder ? (engines[holder]?.progress?.() ?? 0) : 0;
        },
        async voices() {
            return (await router.voicesResult!()).voices;
        },
        async voicesResult(): Promise<VoiceListResult> {
            syncMyEngine();
            let complete = true;
            const lists = await Promise.all(
                (Object.entries(engines) as [EngineName, SpeechEngine][]).map(async ([name, e]) => {
                    try {
                        const res = e.voicesResult ? await e.voicesResult() : { voices: await e.voices(), complete: true };
                        if (!res.complete) complete = false;
                        return name === "browser" ? res.voices : res.voices.map((v) => ({ ...v, id: `${name}:${v.id}` }));
                    } catch {
                        complete = false;
                        return [] as Voice[];
                    }
                }),
            );
            return { voices: lists.flat(), complete };
        },
        prefetch(texts, opts) {
            const p = pick(opts);
            p.engine?.prefetch?.(texts, p.opts);
        },
        prime(opts) {
            const p = pick(opts);
            if (!p.engine) return;
            if (holder && holder !== p.name) engines[holder]?.hold?.(false, opts);
            holder = p.name; // released by hold(false) if nothing is read
            p.engine.prime?.(p.opts);
        },
        hold(on, opts) {
            held = on;
            if (on) {
                const p = pick(opts);
                holdBy(p.engine ? p.name : null, opts);
            } else holdBy(null, opts);
        },
    };
    for (const e of Object.values(engines)) {
        e.onInterrupted = () => router.onInterrupted?.();
        e.onBuffering = (b) => router.onBuffering?.(b);
    }
    return router;
}
