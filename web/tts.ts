/**
 * Reading aloud, for any reader: a speech engine behind a small interface,
 * and a narrator that speaks a list of chunks (sentences) one at a time,
 * with play/pause and skipping. The reader supplies the chunks and is told
 * when each starts (to highlight it and turn the page) and when the list
 * runs out (to load the next chapter or page).
 *
 * Engines: the browser's own (speechSynthesis, here) and self-hosted AI
 * voices (tts-ai.ts), which implement SpeechEngine the same way.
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
}

/** "done": spoken to the end. "cancelled": cancel() stopped it. */
export type SpeakResult = "done" | "cancelled";

export interface SpeechEngine {
    /** Speaks one chunk, resolving when it ends; rejects when the engine fails. */
    speak(text: string, opts: SpeakOptions): Promise<SpeakResult>;
    cancel(): void;
    voices(): Promise<Voice[]>;
    /** The chunks likely to come next: an engine that fetches audio can start on them. */
    prefetch?(texts: string[], opts: SpeakOptions): void;
    /** Called in a click handler: lets audio start later, out of it (Safari asks for a tap). */
    prime?(): void;
}

// ---- the browser's voices ---------------------------------------------------

export const browserSpeechAvailable = (): boolean => "speechSynthesis" in window && typeof SpeechSynthesisUtterance === "function";

let voiceList: Promise<SpeechSynthesisVoice[]> | null = null;

/** The browser's voices. Chrome lists them only after "voiceschanged"; some browsers never fire it. */
function browserVoices(): Promise<SpeechSynthesisVoice[]> {
    voiceList ??= new Promise((resolve) => {
        const now = speechSynthesis.getVoices();
        if (now.length) return resolve(now);
        const done = (): void => resolve(speechSynthesis.getVoices());
        speechSynthesis.addEventListener("voiceschanged", done, { once: true });
        setTimeout(done, 1500);
    });
    return voiceList;
}

export function browserEngine(): SpeechEngine {
    // Held until it ends: Chrome drops an utterance nothing refers to, and
    // its end event never comes.
    let current: SpeechSynthesisUtterance | null = null;
    let settle: ((r: SpeakResult) => void) | null = null;

    return {
        async speak(text, opts) {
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
                    clearTimeout(watchdog);
                    if (current === u) current = null;
                    if (settle === wrapped) settle = null;
                    if (r instanceof Error) reject(r);
                    else resolve(r);
                };
                const wrapped = (r: SpeakResult): void => finish(r);
                settle = wrapped;
                u.onend = () => finish("done");
                u.onerror = (e) => finish(e.error === "interrupted" || e.error === "canceled" ? "cancelled" : new Error(`speech: ${e.error}`));
                // Some engines (Chrome's online voices) stop now and then
                // without an end event: move on after far longer than the
                // chunk could take.
                const watchdog = setTimeout(() => finish("done"), 10_000 + (text.length * 200) / Math.max(opts.rate, 0.25));
                current = u;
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
        async voices() {
            return (await browserVoices()).map((v) => ({ id: v.voiceURI, label: v.name, lang: v.lang }));
        },
    };
}

// ---- narrator -----------------------------------------------------------------

export interface Chunk {
    text: string;
}

/** Chunks after the one being spoken that an engine may fetch ahead. */
const PREFETCH = 2;

export interface NarratorHooks<C extends Chunk> {
    /** Before a chunk is spoken (highlight it, bring it on screen). */
    onChunk(chunk: C, index: number): Promise<void> | void;
    /** The chunks ran out: load() more and resolve true, or false at the end of the book. */
    onEnd(): Promise<boolean>;
    /** Playing or paused (to update the controls). */
    onState(playing: boolean): void;
    onError(err: unknown): void;
    options(): SpeakOptions;
}

export class Narrator<C extends Chunk> {
    private chunks: C[] = [];
    private index = 0;
    private run = 0;
    playing = false;

    constructor(
        private engine: SpeechEngine,
        private hooks: NarratorHooks<C>,
    ) {}

    /** The chunks to speak, starting at start. Keeps playing if it was. */
    load(chunks: C[], start = 0): void {
        this.chunks = chunks;
        this.index = Math.max(0, Math.min(start, chunks.length));
        if (this.playing) this.restart();
    }

    get current(): C | null {
        return this.chunks[this.index] ?? null;
    }

    play(): void {
        if (this.playing) return;
        this.playing = true;
        this.hooks.onState(true);
        void this.loop(++this.run);
    }

    pause(): void {
        if (!this.playing) return;
        this.playing = false;
        this.run++;
        this.engine.cancel();
        this.hooks.onState(false);
    }

    toggle(): void {
        if (this.playing) this.pause();
        else this.play();
    }

    /** Forward (1) or back (-1) a chunk. */
    skip(dir: 1 | -1): void {
        this.index = Math.max(0, Math.min(this.index + dir, this.chunks.length));
        if (this.playing) this.restart();
        else if (this.current) void this.hooks.onChunk(this.current, this.index);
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
