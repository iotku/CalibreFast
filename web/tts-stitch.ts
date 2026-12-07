/**
 * An AI voice's sentences put together as one clip, with pauses we set
 * (tts-ai.ts). Engines differ in the silence they leave around a clip and
 * in the pause they make at a full stop inside one, and few let it be set
 * (Kokoro-FastAPI's [pause:…] tag is read out loud by the others). So each
 * sentence is fetched on its own, its silence trimmed, and the sentences
 * joined with a fixed pause, the same with any engine.
 *
 * The volume is set here too, in the samples rather than with the <audio>'s
 * volume (which iOS ignores, and which can't go above 100%), and so is
 * evening out loudness: each sentence brought to the same level, so voices,
 * engines and sentences that come out louder or quieter than the rest don't.
 */

/** Decoded at 48 kHz, like the rest of what read aloud plays (tts.ts). */
const RATE = 48000;
/** Between two sentences, and after the last (before the next chunk). */
export const SENTENCE_PAUSE_S = 0.35;
/** Quieter than this (about -40 dB) is silence. */
const QUIET = 0.01;
/** Kept around the sound, so a soft start or end isn't cut off. */
const MARGIN_S = 0.03;

let ctx: OfflineAudioContext | null = null;

/** The clip as mono samples. Rejects where the browser can't decode it. */
async function decode(blob: Blob): Promise<Float32Array> {
    ctx ??= new OfflineAudioContext(1, 1, RATE);
    const buf = await ctx.decodeAudioData(await blob.arrayBuffer());
    const out = new Float32Array(buf.length);
    for (let c = 0; c < buf.numberOfChannels; c++) {
        const ch = buf.getChannelData(c);
        for (let i = 0; i < out.length; i++) out[i] += ch[i] / buf.numberOfChannels;
    }
    return out;
}

/** Without the silence at either end. */
export function trimSilence(s: Float32Array, rate = RATE): Float32Array {
    let a = 0;
    while (a < s.length && Math.abs(s[a]) < QUIET) a++;
    let b = s.length;
    while (b > a && Math.abs(s[b - 1]) < QUIET) b--;
    if (a >= b) return s.subarray(0, 0);
    const m = Math.round(MARGIN_S * rate);
    return s.subarray(Math.max(0, a - m), Math.min(s.length, b + m));
}

/** 16-bit mono WAV. */
export function wav(parts: Float32Array[], pause: number, rate = RATE): Blob {
    const gap = Math.round(pause * rate);
    const samples = parts.reduce((n, p) => n + p.length + gap, 0);
    const b = new DataView(new ArrayBuffer(44 + samples * 2));
    const s = (o: number, t: string): void => [...t].forEach((c, i) => b.setUint8(o + i, c.charCodeAt(0)));
    s(0, "RIFF");
    b.setUint32(4, 36 + samples * 2, true);
    s(8, "WAVEfmt ");
    b.setUint32(16, 16, true);
    b.setUint16(20, 1, true); // PCM
    b.setUint16(22, 1, true); // mono
    b.setUint32(24, rate, true);
    b.setUint32(28, rate * 2, true);
    b.setUint16(32, 2, true);
    b.setUint16(34, 16, true);
    s(36, "data");
    b.setUint32(40, samples * 2, true);
    let o = 44;
    for (const p of parts) {
        for (let i = 0; i < p.length; i++, o += 2) {
            const v = Math.max(-1, Math.min(1, p[i]));
            b.setInt16(o, v < 0 ? v * 0x8000 : v * 0x7fff, true);
        }
        o += gap * 2; // zeros: the pause after it
    }
    return new Blob([b.buffer], { type: "audio/wav" });
}

/** Loud speech, as RMS: about -20 dBFS, where engines' voices mostly sit. */
const TARGET_RMS = 0.1;
/** Blocks this long are measured; quieter than GATE ones (breaths, pauses) aren't counted. */
const BLOCK_S = 0.05;
const GATE = 0.005; // about -46 dBFS
/** How far a sentence is turned up or down to even it out (+18 dB / -12 dB). */
const MAX_BOOST = 8;
const MAX_CUT = 0.25;
/** Above this, peaks are rounded off (soft clipping) rather than clipped. */
const KNEE = 0.8;

/** How loud the clip is while there's speech: the RMS of its blocks that aren't near silence. */
export function speechRms(s: Float32Array, rate = RATE): number {
    const n = Math.max(1, Math.round(BLOCK_S * rate));
    let sum = 0;
    let count = 0;
    for (let i = 0; i < s.length; i += n) {
        const end = Math.min(s.length, i + n);
        let b = 0;
        for (let j = i; j < end; j++) b += s[j] * s[j];
        if (Math.sqrt(b / (end - i)) < GATE) continue;
        sum += b;
        count += end - i;
    }
    return count ? Math.sqrt(sum / count) : 0;
}

/** The gain that brings a clip to the common loudness. */
export function evenGain(s: Float32Array, rate = RATE): number {
    const rms = speechRms(s, rate);
    return rms ? Math.min(MAX_BOOST, Math.max(MAX_CUT, TARGET_RMS / rms)) : 1;
}

/** Turned up or down by gain, with peaks above the knee rounded off so they never clip. */
export function applyGain(s: Float32Array, gain: number): Float32Array {
    if (gain === 1) return s;
    const out = new Float32Array(s.length);
    const room = 1 - KNEE;
    for (let i = 0; i < s.length; i++) {
        const v = s[i] * gain;
        const a = Math.abs(v);
        out[i] = a <= KNEE ? v : Math.sign(v) * (KNEE + room * Math.tanh((a - KNEE) / room));
    }
    return out;
}

export interface Loudness {
    /** 1 is as the engine made it; above 1 is louder. */
    volume: number;
    /** Each sentence brought to the same loudness first. */
    even: boolean;
}

/**
 * Each sentence's clip decoded and trimmed, ready for render(). Null where
 * the browser can't decode them (no Web Audio): play them as they come.
 */
export async function decodeClips(clips: Blob[]): Promise<Float32Array[] | null> {
    if (typeof OfflineAudioContext !== "function") return null;
    try {
        const parts = (await Promise.all(clips.map(decode))).map((p) => trimSilence(p)).filter((p) => p.length);
        return parts.length ? parts : null;
    } catch {
        return null;
    }
}

/** The sentences as one clip, at the volume asked, each followed by the pause. */
export function render(parts: Float32Array[], loud: Loudness): Blob {
    const volume = Math.max(0, loud.volume);
    return wav(
        parts.map((p) => applyGain(p, volume * (loud.even ? evenGain(p) : 1))),
        SENTENCE_PAUSE_S,
    );
}
