import { expect, test } from "bun:test";

(globalThis as { matchMedia?: unknown }).matchMedia ??= () => ({ matches: false });
const { follow } = await import("../web/tv-glide");

/** Its places at each frame, aimed at target(frame). */
function places(target: (i: number) => number, frames: number, secs = 1 / 60): number[] {
    let m = { at: 0, speed: 0 };
    return Array.from({ length: frames }, (_, i) => (m = follow(m, target(i), secs)).at);
}
const steps = (p: number[]): number[] => p.slice(1).map((x, i) => x - p[i]!);

test("it arrives without swinging past", () => {
    const p = places(() => 300, 60);
    expect(Math.max(...p)).toBeLessThanOrEqual(300);
    expect(p.at(-1)!).toBeGreaterThan(299);
    expect(p[24]!).toBeGreaterThan(270); // 0.4 s
});

test("held down, it never goes back or stops, and keeps an even speed", () => {
    // A line of 283 px more whenever the selected one is on the screen (tv.ts ahead).
    let m = { at: 0, speed: 0 };
    let target = 0;
    const p = Array.from({ length: 180 }, () => {
        if (target - m.at < 219) target += 283;
        return (m = follow(m, target, 1 / 60)).at;
    });
    expect(Math.min(...steps(p))).toBeGreaterThan(0);
    const cruise = steps(p).slice(30);
    expect(Math.min(...cruise)).toBeGreaterThan(Math.max(...cruise) * 0.7);
});

test("a late frame doesn't change where it is, only when it's drawn", () => {
    expect(places(() => 300, 5, 4 / 60).at(-1)!).toBeCloseTo(places(() => 300, 20).at(-1)!, 5);
});
