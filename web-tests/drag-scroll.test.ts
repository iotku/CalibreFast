import { expect, test } from "bun:test";
import { flickFrame, flickOver } from "../web/drag-scroll";

/** A flick let go at speed (px/ms), drawn every ms: how far it goes, and for how long. */
function glide(speed: number, ms: number): { px: number; time: number } {
    let px = 0;
    let time = 0;
    while (!flickOver(speed)) {
        const f = flickFrame(speed, ms);
        px += f.by;
        speed = f.speed;
        time += ms;
    }
    return { px, time };
}

test("a flick goes on about as far as on a phone", () => {
    const { px, time } = glide(2, 1000 / 60);
    expect(px).toBeGreaterThan(700);
    expect(px).toBeLessThan(900);
    expect(time).toBeLessThan(2000);
});

test("the screen's rate makes no difference", () => {
    expect(Math.abs(glide(2, 1000 / 120).px - glide(2, 1000 / 60).px)).toBeLessThan(20);
});

test("a slow window doesn't make it last longer, or jump", () => {
    expect(glide(6, 200).time).toBeLessThan(glide(6, 1000 / 60).time + 200);
    expect(flickFrame(6, 5000).by).toBeLessThan(200);
});

test("a frame stamped before the last movement doesn't go back", () => {
    expect(flickFrame(2, -3)).toEqual({ by: 0, speed: 2 });
});
