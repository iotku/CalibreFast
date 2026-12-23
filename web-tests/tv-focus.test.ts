import { expect, test } from "bun:test";
import { beside, columnOf, nextLine, type Box, type Dir, type Stop } from "../web/tv-focus";

const box = (left: number, top: number, w = 100, h = 150): Box => ({ left, top, right: left + w, bottom: top + h });

/** A page: controls by name, "part/part/name" saying what they're in. rooms: parts bigger than their controls. */
function page(controls: Record<string, Box>, rooms: Record<string, Box> = {}) {
    const stops: Stop<string>[] = Object.entries(controls).map(([name, b]) => {
        const path = name.split("/").map((_, i, all) => all.slice(0, i + 1).join("/"));
        return { item: path[path.length - 1]!.split("/").pop()!, box: b, path };
    });
    const boxOf = (part: unknown): Box => {
        const inside = stops.filter((s) => s.path.includes(part)).map((s) => s.box);
        return (
            rooms[String(part)] ?? {
                left: Math.min(...inside.map((b) => b.left)),
                top: Math.min(...inside.map((b) => b.top)),
                right: Math.max(...inside.map((b) => b.right)),
                bottom: Math.max(...inside.map((b) => b.bottom)),
            }
        );
    };
    /** Where some presses lead; the column is kept between ups and downs, as in tv.ts. */
    return (start: string, ...keys: Dir[]): string => {
        let at = stops.find((s) => s.item === start)!;
        let column: number | null = null;
        for (const dir of keys) {
            const others = stops.filter((s) => s !== at);
            if (dir === "left" || dir === "right") column = null;
            const to = dir === "left" || dir === "right" ? beside(at, others, dir, boxOf) : nextLine(at, others, dir, (column ??= columnOf(at.box)));
            at = stops.find((s) => s.item === to) ?? at;
        }
        return at.item;
    };
}

const grid = page({
    "row1/a1": box(0, 50), "row1/a2": box(110, 50), "row1/a3": box(220, 50),
    "row2/b1": box(0, 250), "row2/b2": box(110, 250), "row2/b3": box(220, 250),
    "row3/c1": box(0, 450),
    "row4/d1": box(0, 650), "row4/d2": box(110, 650), "row4/d3": box(220, 650),
});

test("along a row, and it ends", () => {
    expect(grid("a1", "right")).toBe("a2");
    expect(grid("a3", "left")).toBe("a2");
    expect(grid("a3", "right")).toBe("a3");
    expect(grid("a1", "left")).toBe("a1");
});

test("up and down keep the column, also through a shorter row", () => {
    expect(grid("a2", "down")).toBe("b2");
    expect(grid("b3", "up")).toBe("a3");
    expect(grid("b3", "down")).toBe("c1");
    expect(grid("b3", "down", "down")).toBe("d3");
    expect(grid("d3", "up", "up")).toBe("b3");
    // Moving sideways starts a new one.
    expect(grid("b3", "down", "right", "down")).toBe("d1");
    expect(grid("d2", "down")).toBe("d2");
});

test("no line is passed over, however far aside its controls are", () => {
    const home = page({
        "bar/library": box(30, 10, 70, 30), "bar/user": box(1120, 10, 120, 30),
        "stats": box(1000, 70, 240, 20),
        "shuffle/again": box(1150, 300, 90, 30),
        "shuffle/row/s1": box(30, 340), "shuffle/row/s2": box(140, 340), "shuffle/row/s8": box(1100, 340),
    });
    expect(home("library", "down")).toBe("stats");
    expect(home("library", "down", "down")).toBe("again");
    expect(home("library", "down", "down", "down")).toBe("s1");
    expect(home("user", "down", "down", "down")).toBe("s8");
    expect(home("s1", "up", "up", "up")).toBe("library");
});

// The home page's top: the book being read, and beside it what's up next, which starts a little higher.
const columns = page({
    "bar/library": box(30, 10, 70, 30), "bar/user": box(1120, 10, 120, 30),
    "top/reading/title": box(220, 220, 200, 30), "top/reading/resume": box(220, 300, 120, 50), "top/reading/more/m1": box(30, 470),
    "top/next/heading": box(935, 125, 200, 30), "top/next/n1": box(1009, 183, 200, 60), "top/next/n2": box(1009, 279, 200, 60),
    "below/b1": box(30, 740), "below/b8": box(1000, 740),
});

test("a column is gone through by itself, and entered sideways", () => {
    expect(columns("library", "down")).toBe("title");
    expect(columns("user", "down")).toBe("heading");
    expect(columns("resume", "down")).toBe("m1");
    expect(columns("title", "up")).toBe("library");
    expect(columns("n1", "down", "down")).toBe("b8");
    expect(columns("b1", "up")).toBe("m1");
    expect(columns("b8", "up")).toBe("n2");
    expect(columns("resume", "right")).toBe("n2");
    expect(columns("n2", "left")).toBe("resume");
});

test("the popup's halves: sideways where the lines don't match", () => {
    const popup = page(
        {
            "side/marks/favorite": box(24, 24, 105, 44), "side/marks/status": box(150, 24, 140, 44), "side/marks/rating": box(124, 431, 146, 30),
            "side/cover": box(50, 80, 216, 345), "side/read": box(24, 485, 270, 44),
            "main/author": box(380, 82, 150, 20), "main/language": box(583, 284, 52, 20),
            "close": box(1226, 18, 36, 36),
        },
        { side: box(0, 0, 315, 720), main: box(316, 0, 964, 720) },
    );
    expect(popup("read", "right")).toBe("language");
    expect(popup("author", "left")).toBe("cover");
    // Drawn between the marks and the stars, though not between them in the page.
    expect(popup("status", "down")).toBe("cover");
    expect(popup("status", "down", "down")).toBe("rating");
    expect(popup("rating", "up")).toBe("cover");
    // The end of a column is an end, but a button by itself isn't one.
    expect(popup("language", "down")).toBe("language");
    expect(popup("close", "down")).toBe("author");
});

test("cards that overlap a little still count as beside each other", () => {
    expect(page({ a: box(0, 0), b: box(98, 0) })("a", "right")).toBe("b");
});
