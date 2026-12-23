/**
 * Reading aloud, for any reader: a speech engine behind a small interface,
 * and a narrator that speaks a list of chunks (sentences) one at a time,
 * with play/pause and skipping. The reader supplies the chunks and is told
 * when each starts (to highlight it and turn the page) and when the list
 * runs out (to load the next chapter or page).
 *
 * Engines: the browser's own (speechSynthesis, here) and self-hosted AI
 * voices (tts-ai.ts), which implement SpeechEngine the same way.
 *
 * Reading on with the screen locked (a phone, an installed app): a page in
 * the background keeps running only while it plays audio, and the lock
 * screen's controls (tts-media.ts) appear only for a page playing media. So
 * while the narrator plays, an engine "holds" the audio: an <audio> of its
 * own plays silence on a loop the whole time, under the sentences. A pause that comes from outside (a phone call, another app's
 * audio) stops the narrator: through onInterrupted, or as a cancelled chunk.
 */

export interface Voice {
    id: string;
    label: string;
    /** "" when the engine doesn't say. */
    lang: string;
    /** The heading it's listed under in the voice menu, if not the browser's. */
    group?: string;
}

export interface SpeakOptions {
    /** 1 is normal speed. */
    rate: number;
    /** A Voice id, or "" for the engine's choice for the language. */
    voice: string;
    lang: string;
    /** AI voices: 1 is as the engine makes it. (The browser's voices mostly ignore a volume, so they get none.) */
    volume?: number;
    /** AI voices: each sentence brought to the same loudness. */
    evenLoudness?: boolean;
}

/** "done": spoken to the end. "cancelled": cancel() stopped it. */
export type SpeakResult = "done" | "cancelled";

export interface VoiceListResult {
    voices: Voice[];
    /** False when a configured engine failed to answer and should be retried later. */
    complete: boolean;
}

export interface SpeechEngine {
    /** Speaks one chunk, resolving when it ends; rejects when the engine fails. */
    speak(text: string, opts: SpeakOptions): Promise<SpeakResult>;
    cancel(): void;
    voices(): Promise<Voice[]>;
    /** Like voices(), plus whether every configured engine answered cleanly. */
    voicesResult?(): Promise<VoiceListResult>;
    /** Clear transient failure backoffs (user retry, voice change, server reconnected). */
    clearFailures?(): void;
    /** Update playback speed live on the currently playing audio; true if handled without restart. */
    setRate?(rate: number): boolean;
    /** Whether an engine that couldn't be reached can be now. */
    reachable?(): Promise<boolean>;
    /** About how much of the chunk being spoken has been said, 0 to 1; 0 before it starts. */
    progress?(): number;
    /** The chunks likely to come next: an engine that fetches audio can start on them. */
    prefetch?(texts: string[], opts: SpeakOptions): void;
    /** Called in a click handler: lets audio start later, out of it (Safari asks for a tap). */
    prime?(opts: SpeakOptions): void;
    /**
     * While on, keeps audio playing between chunks (silence), so a page in
     * the background isn't suspended and the lock screen keeps its controls.
     * opts: the voice that will read, so only its engine holds the audio.
     */
    hold?(on: boolean, opts: SpeakOptions): void;
    /** Set by the narrator: the system paused the audio (a call, another app). */
    onInterrupted?: () => void;
    /** Set by the narrator: waiting for audio to fetch/decode before playback begins. */
    onBuffering?: (buffering: boolean) => void;
    /** Called when an engine's available voice list changed (e.g. a saved voice was removed). */
    onVoicesChanged?: () => void;
}

// ---- silence ----------------------------------------------------------------------

let silentUrl: string | null = null;

/**
 * Ten seconds of silence as a WAV (blob: URL), played on a loop to hold the
 * audio. Chrome on Android takes full audio focus, shows the media controls
 * and keeps a hidden page running only for media at least five seconds
 * long: well past that, so rounding never makes it "transient".
 *
 * At 48 kHz, 16-bit, like the voices: Chrome on Android may open its audio
 * output at the rate of the first thing played, and silence at a phone's
 * 8 kHz then had every voice after it sounding like a phone call.
 */
export function silence(): string {
    if (silentUrl) return silentUrl;
    const rate = 48000;
    const bytes = rate * 10 * 2; // 16-bit mono, all zero: silence
    const b = new DataView(new ArrayBuffer(44 + bytes));
    const s = (o: number, t: string): void => [...t].forEach((c, i) => b.setUint8(o + i, c.charCodeAt(0)));
    s(0, "RIFF");
    b.setUint32(4, 36 + bytes, true);
    s(8, "WAVEfmt ");
    b.setUint32(16, 16, true);
    b.setUint16(20, 1, true); // PCM
    b.setUint16(22, 1, true); // mono
    b.setUint32(24, rate, true);
    b.setUint32(28, rate * 2, true); // bytes per second
    b.setUint16(32, 2, true); // bytes per sample
    b.setUint16(34, 16, true); // bits per sample
    s(36, "data");
    b.setUint32(40, bytes, true);
    silentUrl = URL.createObjectURL(new Blob([b.buffer], { type: "audio/wav" }));
    return silentUrl;
}

/**
 * An <audio> that plays silence on a loop while held, under the browser's
 * voice. Something else may pause it (iOS may, when speech starts): it's
 * played again with each chunk. A call stops the speech itself, which the
 * narrator hears as a cancelled chunk.
 */
function silentHold(): { set(on: boolean): void; readonly held: boolean } {
    let audio: HTMLAudioElement | null = null;
    let held = false;
    return {
        get held() {
            return held;
        },
        set(on) {
            held = on;
            if (!on) {
                audio?.pause();
                return;
            }
            if (!audio) {
                audio = new Audio(silence());
                audio.loop = true;
            }
            if (audio.paused) audio.play().catch(() => {}); // not allowed yet: speech still plays in the foreground
        },
    };
}

// ---- the browser's voices ---------------------------------------------------

export const browserSpeechAvailable = (): boolean =>
    typeof window !== "undefined" && "speechSynthesis" in window && typeof SpeechSynthesisUtterance === "function";

let voiceList: Promise<SpeechSynthesisVoice[]> | null = null;
let voicesWatched = false;

/** The browser's voices. Chrome lists them only after "voiceschanged"; some browsers never fire it. */
export function browserVoices(timeoutMs = 1500): Promise<SpeechSynthesisVoice[]> {
    if (!browserSpeechAvailable()) return Promise.resolve([]);
    if (!voicesWatched) {
        voicesWatched = true;
        speechSynthesis.addEventListener("voiceschanged", () => {
            voiceList = null; // refresh whenever the browser loads new voices
        });
    }
    voiceList ??= new Promise((resolve) => {
        const now = speechSynthesis.getVoices();
        if (now.length) return resolve(now);
        let settled = false;
        const done = (): void => {
            if (settled) return;
            settled = true;
            clearTimeout(timer);
            speechSynthesis.removeEventListener("voiceschanged", done);
            const list = speechSynthesis.getVoices();
            // Don't latch an empty list forever if voiceschanged arrives after the timeout.
            if (!list.length) voiceList = null;
            resolve(list);
        };
        speechSynthesis.addEventListener("voiceschanged", done);
        const timer = setTimeout(done, timeoutMs);
    });
    return voiceList;
}

/** A usual voice at normal speed, until one has been timed. */
const LETTERS_A_SECOND = 15;

export function browserEngine(): SpeechEngine {
    // Held until it ends: Chrome drops an utterance nothing refers to, and
    // its end event never comes.
    let current: SpeechSynthesisUtterance | null = null;
    let settle: ((r: SpeakResult) => void) | null = null;
    // How far the voice is: where it last said a word starts, for voices that
    // tell; else by the time since it started, at the pace of the ones before.
    let word: number | null = null;
    let started = 0;
    let pace = LETTERS_A_SECOND;
    // Speech isn't media: silence plays under it, to keep the page running
    // with the screen locked and to give the lock screen its controls.
    const keep = silentHold();

    return {
        async speak(text, opts) {
            if (keep.held) keep.set(true); // paused by something else since: again
            const voices = await browserVoices();
            return new Promise<SpeakResult>((resolve, reject) => {
                const u = new SpeechSynthesisUtterance(text);
                u.lang = opts.lang;
                u.rate = opts.rate;
                const v = (opts.voice && voices.find((x) => x.voiceURI === opts.voice)) || null;
                if (v) u.voice = v;
                let over = false;
                const finish = (r: SpeakResult | Error): void => {
                    if (over) return;
                    over = true;
                    const took = (performance.now() - started) / 1000;
                    if (r === "done" && current === u && started && took > 1) {
                        const now = text.length / took / opts.rate;
                        if (now > 5 && now < 40) pace = now; // else it was cut short, or never said it ended
                    }
                    clearTimeout(watchdog);
                    if (current === u) current = null;
                    if (settle === wrapped) settle = null;
                    if (r instanceof Error) reject(r);
                    else resolve(r);
                };
                const wrapped = (r: SpeakResult): void => finish(r);
                settle = wrapped;
                u.onstart = () => {
                    if (current === u) started = performance.now();
                };
                u.onboundary = (e) => {
                    if (current === u && e.name !== "sentence") word = e.charIndex;
                };
                u.onend = () => finish("done");
                u.onerror = (e) => finish(e.error === "interrupted" || e.error === "canceled" ? "cancelled" : new Error(`speech: ${e.error}`));
                // Some engines (Chrome's online voices) stop now and then
                // without an end event: move on after far longer than the
                // chunk could take.
                const watchdog = setTimeout(() => finish("done"), 10_000 + (text.length * 200) / Math.max(opts.rate, 0.25));
                current = u;
                word = null;
                started = 0;
                // Chrome and Safari can leave speechSynthesis stuck paused from another tab/session.
                if (speechSynthesis.paused) speechSynthesis.resume();
                speechSynthesis.speak(u);
            });
        },
        cancel() {
            const s = settle;
            settle = null;
            current = null;
            speechSynthesis.cancel();
            s?.("cancelled");
        },
        progress() {
            if (!current) return 0;
            const length = Math.max(1, current.text.length);
            if (word !== null) return Math.min(1, word / length);
            return started ? Math.min(1, (((performance.now() - started) / 1000) * pace * current.rate) / length) : 0;
        },
        async voices() {
            return (await browserVoices()).map((v) => ({ id: v.voiceURI, label: v.name, lang: v.lang }));
        },
        async voicesResult() {
            const list = await browserVoices();
            return {
                voices: list.map((v) => ({ id: v.voiceURI, label: v.name, lang: v.lang })),
                complete: list.length > 0,
            };
        },
        prime() {
            keep.set(true); // in the tap, so it may play; hold(false) stops it if nothing is read
        },
        hold(on) {
            keep.set(on);
        },
    };
}

// ---- narrator -----------------------------------------------------------------

export interface Chunk {
    text: string;
}

/** Chunks after the one being spoken that an engine may fetch ahead. */
const PREFETCH = 2;

/** Skips the same way closer together than this (ms) are a run of them: a button held down, or pressed quickly. */
const RUN_OF_SKIPS = 600;
/** How long after the last of a run its sentence is spoken (ms). */
const SKIPS_OVER = 300;

export interface NarratorHooks<C extends Chunk> {
    /** Before a chunk is spoken (highlight it, bring it on screen). */
    onChunk(chunk: C, index: number): Promise<void> | void;
    /** The chunks ran out: load() more and resolve true, or false at the end of the book. */
    onEnd(): Promise<boolean>;
    /** Skipped backward past chunk 0: load() the previous chapter/page at its last chunk and resolve true. */
    onStart?(): Promise<boolean>;
    /** Playing or paused (to update the controls). */
    onState(playing: boolean): void;
    /** Waiting for audio to fetch/decode before playback starts. */
    onBuffering?(buffering: boolean): void;
    onError(err: unknown): void;
    options(): SpeakOptions;
}

export class Narrator<C extends Chunk> {
    private chunks: C[] = [];
    private index = 0;
    private run = 0;
    private skipped = { at: -Infinity, dir: 0 };
    playing = false;

    constructor(
        private engine: SpeechEngine,
        private hooks: NarratorHooks<C>,
    ) {
        engine.onInterrupted = () => this.pause();
        engine.onBuffering = (b) => this.hooks.onBuffering?.(b);
    }

    /** The chunks to speak, starting at start. Keeps playing if it was. */
    load(chunks: C[], start = 0): void {
        this.chunks = chunks;
        this.index = Math.max(0, Math.min(start, chunks.length));
        if (this.playing) this.restart();
    }

    /**
     * The same chunks again, from elsewhere (the chapter as rendered, after
     * reading on in the background), with index at the one being read: swaps
     * them in without starting that chunk over.
     */
    rebase(chunks: C[], index: number): void {
        this.chunks = chunks;
        this.index = Math.max(0, Math.min(index, chunks.length));
    }

    get current(): C | null {
        return this.chunks[this.index] ?? null;
    }

    /** About how much of the current chunk has been spoken, 0 to 1; null when paused or the engine can't tell. */
    get progress(): number | null {
        return this.playing ? (this.engine.progress?.() ?? null) : null;
    }

    play(): void {
        if (this.playing) return;
        this.playing = true;
        this.engine.hold?.(true, this.hooks.options());
        this.hooks.onState(true);
        void this.loop(++this.run);
    }

    pause(): void {
        if (!this.playing) return;
        this.playing = false;
        this.run++;
        this.hooks.onBuffering?.(false);
        this.engine.hold?.(false, this.hooks.options());
        this.engine.cancel();
        this.hooks.onState(false);
    }

    toggle(): void {
        if (this.playing) this.pause();
        else this.play();
    }

    /** Forward (1) or back (-1) a chunk, or several (crossing into the previous chapter/page at index 0 when supported). */
    skip(dir: 1 | -1, sentences = 1): void {
        if (dir === -1 && this.index === 0 && this.hooks.onStart) {
            void this.stepBack();
            return;
        }
        const max = this.playing ? this.chunks.length : Math.max(0, this.chunks.length - 1);
        this.index = Math.max(0, Math.min(this.index + dir * sentences, max));
        const now = performance.now();
        const more = dir === this.skipped.dir && now - this.skipped.at < RUN_OF_SKIPS;
        this.skipped = { at: now, dir };
        if (this.playing && more) this.passOver();
        else if (this.playing) this.restart();
        else if (this.current) void this.hooks.onChunk(this.current, this.index);
    }

    /**
     * One of a run of skips: show where it is, and speak once the run is over.
     * Speaking asks an AI voice for this chunk and the next ones, so doing it
     * for each one passed over soon uses up what the server allows a minute.
     */
    private passOver(): void {
        const run = ++this.run;
        this.engine.cancel();
        if (this.current) void this.hooks.onChunk(this.current, this.index);
        setTimeout(() => {
            if (run === this.run) void this.loop(run);
        }, SKIPS_OVER);
    }

    private async stepBack(): Promise<void> {
        const run = ++this.run;
        this.engine.cancel();
        try {
            const more = await this.hooks.onStart?.();
            if (run !== this.run) return;
            if (!more) {
                if (this.playing) void this.loop(run);
                return;
            }
            if (this.playing) void this.loop(this.run);
            else if (this.current) void this.hooks.onChunk(this.current, this.index);
        } catch (err) {
            if (run !== this.run) return;
            this.pause();
            this.hooks.onError(err);
        }
    }

    /** Update playback speed: live on AI audio when playing, else restart the current chunk. */
    setRate(rate: number): void {
        if (!this.playing) return;
        if (this.engine.setRate?.(rate)) return;
        this.restart();
    }

    /** Speak the current chunk again with new options (speed, voice). */
    refresh(): void {
        if (this.playing) this.restart();
    }

    private restart(): void {
        this.run++;
        this.engine.cancel();
        void this.loop(this.run);
    }

    private async loop(run: number): Promise<void> {
        try {
            while (run === this.run && this.playing) {
                if (this.index >= this.chunks.length) {
                    const more = await this.hooks.onEnd();
                    if (run !== this.run) return;
                    if (!more) {
                        this.pause();
                        return;
                    }
                    continue;
                }
                const chunk = this.chunks[this.index];
                await this.hooks.onChunk(chunk, this.index);
                if (run !== this.run) return;
                const opts = this.hooks.options();
                this.engine.prefetch?.(
                    this.chunks.slice(this.index + 1, this.index + 1 + PREFETCH).map((c) => c.text),
                    opts,
                );
                const result = await this.engine.speak(chunk.text, opts);
                if (run !== this.run) return;
                if (result === "cancelled") {
                    // Cancelled by something else (another tab, the system): stop here.
                    this.pause();
                    return;
                }
                this.index++;
            }
        } catch (err) {
            if (run !== this.run) return;
            this.pause();
            this.hooks.onError(err);
        }
    }
}
