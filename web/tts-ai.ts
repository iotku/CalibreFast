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
import { decodeClips, render } from "./tts-stitch.js";
import { browserEngine, silence, type SpeakOptions, type SpeakResult, type SpeechEngine, type Voice } from "./tts.js";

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

type FetchAudio = (text: string, voice: string, signal: AbortSignal) => Promise<Blob>;

/** A chunk's sentences, decoded; or its audio as it came, where the browser can't decode it. */
type ChunkAudio = { parts: Float32Array[] } | { raw: Blob };

/** Audio is kept for this many chunks (the one playing and those fetched ahead). */
const CACHE = 6;

function audioEngine(fetchAudio: FetchAudio, listVoices: () => Promise<Voice[]>): SpeechEngine {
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
    let settle: ((r: SpeakResult) => void) | null = null;
    let speaking = 0; // each speak() and cancel() moves it on
    let held = false;

    /** The silence playing, if held (again: something else may have paused it). */
    const gap = (): void => {
        if (held && keep.paused) keep.play().catch(() => {});
    };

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
            held = false;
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

    const engine: SpeechEngine = {
        async speak(text, opts) {
            const run = ++speaking;
            gap();
            // Wanted now: this chunk, and those the narrator just prefetched
            // after it. Anything else still being fetched is from before a skip.
            const key = keyOf(text, opts);
            keepOnly(new Set([key, ...ahead]));
            let chunk: ChunkAudio;
            try {
                chunk = await audioFor(text, opts);
            } catch (err) {
                if (run !== speaking) return "cancelled"; // moved on meanwhile (its fetch may have been aborted)
                throw err;
            }
            if (run !== speaking) return "cancelled"; // cancel() came while it was fetched
            const volume = Math.max(0, opts.volume ?? 1);
            const blob = "parts" in chunk ? render(chunk.parts, { volume, even: !!opts.evenLoudness }) : chunk.raw;
            return new Promise<SpeakResult>((resolve, reject) => {
                const url = URL.createObjectURL(blob);
                const finish = (r: SpeakResult | Error): void => {
                    if (settle !== done) return;
                    settle = null;
                    audio.onended = audio.onerror = null;
                    URL.revokeObjectURL(url);
                    // Silence again at once, if iOS paused it, still in the
                    // "ended" event: a hidden page may not be let start audio later.
                    if (r === "done") gap();
                    if (r instanceof Error) reject(r);
                    else resolve(r);
                };
                const done = (r: SpeakResult): void => finish(r);
                settle?.("cancelled");
                settle = done;
                audio.onended = () => finish("done");
                audio.onerror = () => finish(new Error("the voice's audio can't be played"));
                audio.src = url;
                // Not decoded (no Web Audio): only quieter, and not on iOS.
                audio.volume = "parts" in chunk ? 1 : Math.min(1, volume);
                audio.playbackRate = opts.rate;
                audio.preservesPitch = true;
                audio.play().catch((err: unknown) => {
                    if (err instanceof DOMException && err.name === "AbortError") return; // another source took over
                    if (err instanceof DOMException && err.name === "NotAllowedError") {
                        // No tap yet, or the system has the audio: stop
                        // reading rather than call the voice broken.
                        finish("cancelled");
                        return;
                    }
                    finish(err instanceof Error ? err : new Error(String(err)));
                });
            });
        },
        cancel() {
            speaking++;
            const s = settle;
            settle = null;
            audio.onended = audio.onerror = null;
            audio.pause();
            gap();
            s?.("cancelled");
        },
        voices: listVoices,
        prefetch(texts, opts) {
            ahead = new Set(texts.map((t) => keyOf(t, opts)));
            for (const t of texts) void audioFor(t, opts).catch(() => {});
        },
        prime() {
            // In the tap: audio starts now, so the voice's may play later.
            held = true;
            gap();
        },
        hold(on) {
            held = on;
            if (on) {
                gap();
                return;
            }
            keep.pause();
            if (!settle) audio.pause();
        },
    };
    return engine;
}

async function failure(res: Response): Promise<Error> {
    const text = (await res.text().catch(() => "")).trim().slice(0, 200);
    return new Error(text || `HTTP ${res.status}`);
}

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
            const res = await fetch("/api/tts/voices", { credentials: "same-origin" });
            if (!res.ok) return [];
            const { on, voices } = (await res.json()) as { on: boolean; voices: string[] };
            if (!on) return [];
            const list = voices.length ? voices : [""];
            return list.map((v) => ({ id: v, label: v || "Default", lang: "", group: "This server's AI voice" }));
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
            if (!names.length) {
                try {
                    const res = await fetch(`${base}/audio/voices?model=${encodeURIComponent(model)}`, { credentials: "omit", headers: auth });
                    if (res.ok) names = voiceNames(await res.json());
                } catch {
                    // not reachable now: speaking will say so
                }
            }
            const list = names.length ? names : [""];
            return list.map((v) => ({ id: v, label: v || "Default", lang: "", group: "My AI voice" }));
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

/**
 * All the voices there are, as one engine: each chunk goes to the engine its
 * voice names. When an AI voice fails, the browser's reads on (onFallback
 * says so, once) and the AI voice is tried again a minute later.
 */
export function voiceRouter(onFallback: (err: unknown) => void): SpeechEngine {
    const browser = browserEngine();
    const engines: Partial<Record<EngineName, SpeechEngine>> = { browser, server: serverEngine() };
    const mine = myEngine();
    if (mine) engines.mine = userEngine(mine);
    const failedAt: Partial<Record<EngineName, number>> = {};
    // The engine holding the audio (tts.ts): only one at a time, the one reading.
    let held = false;
    let holder: EngineName | null = null;
    const holdBy = (name: EngineName | null, opts: SpeakOptions): void => {
        if (holder && holder !== name) engines[holder]?.hold?.(false, opts);
        holder = name;
        if (name) engines[name]?.hold?.(true, opts);
    };

    const pick = (opts: SpeakOptions): { engine: SpeechEngine; opts: SpeakOptions; name: EngineName } => {
        const { engine: name, voice } = split(opts.voice);
        const e = engines[name];
        if (!e || (failedAt[name] ?? -Infinity) > Date.now() - RETRY_MS) return { engine: browser, opts: { ...opts, voice: "" }, name: "browser" };
        return { engine: e, opts: { ...opts, voice }, name };
    };

    const router: SpeechEngine = {
        async speak(text, opts) {
            const p = pick(opts);
            if (held && holder !== p.name) holdBy(p.name, p.opts);
            try {
                return await p.engine.speak(text, p.opts);
            } catch (err) {
                if (p.name === "browser") throw err;
                failedAt[p.name] = Date.now();
                onFallback(err);
                if (held) holdBy("browser", opts);
                return browser.speak(text, { ...opts, voice: "" });
            }
        },
        cancel() {
            for (const e of Object.values(engines)) e.cancel();
        },
        async voices() {
            const lists = await Promise.all(
                (Object.entries(engines) as [EngineName, SpeechEngine][]).map(async ([name, e]) => {
                    const vs = await e.voices().catch(() => [] as Voice[]);
                    return name === "browser" ? vs : vs.map((v) => ({ ...v, id: `${name}:${v.id}` }));
                }),
            );
            return lists.flat();
        },
        prefetch(texts, opts) {
            const p = pick(opts);
            p.engine.prefetch?.(texts, p.opts);
        },
        prime(opts) {
            const p = pick(opts);
            if (holder && holder !== p.name) engines[holder]?.hold?.(false, opts);
            holder = p.name; // released by hold(false) if nothing is read
            p.engine.prime?.(p.opts);
        },
        hold(on, opts) {
            held = on;
            if (on) holdBy(pick(opts).name, opts);
            else holdBy(null, opts);
        },
    };
    for (const e of Object.values(engines)) e.onInterrupted = () => router.onInterrupted?.();
    return router;
}
