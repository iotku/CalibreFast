import { expect, test } from "bun:test";
import { toward, type Box, type Dir } from "../web/tv-focus";

const box = (left: number, top: number, w = 100, h = 150): Box => ({ left, top, right: left + w, bottom: top + h });
/** Two rows of three cards, a button above on the right, a short row below. */
const page: Record<string, Box> = {
    more: box(400, 0, 60, 30),
    a1: box(0, 50), a2: box(110, 50), a3: box(220, 50),
    b1: box(0, 250), b2: box(110, 250), b3: box(220, 250),
    c1: box(0, 450),
};
const go = (from: string, dir: Dir): string | undefined =>
    toward(page[from]!, Object.entries(page).filter(([n]) => n !== from).map(([item, b]) => ({ item, box: b })), dir)[0];

test("along a row, and it ends", () => {
    expect(go("a1", "right")).toBe("a2");
    expect(go("a3", "left")).toBe("a2");
    expect(go("a3", "right")).toBeUndefined();
    expect(go("a1", "left")).toBeUndefined();
});

test("up and down keep the column", () => {
    expect(go("a2", "down")).toBe("b2");
    expect(go("b3", "up")).toBe("a3");
});

test("a shorter row, or a control off to the side, is still reached", () => {
    expect(go("b3", "down")).toBe("c1");
    expect(go("a1", "up")).toBe("more");
});

test("nothing below the last row", () => {
    expect(go("c1", "down")).toBeUndefined();
});

test("cards that overlap a little still count as beside each other", () => {
    expect(toward(box(0, 0), [{ item: "x", box: box(98, 0) }], "right")).toEqual(["x"]);
});
