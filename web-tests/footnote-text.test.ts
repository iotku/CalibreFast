import { expect, test } from "bun:test";
import { RETURN } from "../web/footnote-text.ts";

test("a link back is told by its arrow or its words", () => {
    for (const t of ["↩", "↩\ufe0e", " [↩ \ufe0f] ", "^", "^ ^ ^", "(«)", "↑ ↑)", "Back", "Return to the text", "[back to reference]"]) expect([t, RETURN.test(t)]).toEqual([t, true]);
    for (const t of ["", "1", "[ ]", "↩ 12", "see ↩", "Backwards", "] ↩"]) expect([t, RETURN.test(t)]).toEqual([t, false]);
});

test("a long run of arrows and spaces in a book doesn't hang the reader", () => {
    const start = performance.now();
    for (const t of ["^" + " ^".repeat(5000) + "x", "^" + " ".repeat(10000) + "x", "^" + ") ".repeat(5000) + "x"]) expect(RETURN.test(t)).toBe(false);
    expect(performance.now() - start).toBeLessThan(500);
});
