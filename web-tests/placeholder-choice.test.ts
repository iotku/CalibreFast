import { expect, test } from "bun:test";
import { placeholderChoiceLabel, placeholderChoiceValue } from "../web/placeholder-choice.ts";

test("the add button says what the ticks mean", () => {
    expect(placeholderChoiceLabel(0, 2)).toBe("Add, replacing none");
    expect(placeholderChoiceLabel(1, 2)).toBe("Add, replacing 1 of 2");
    expect(placeholderChoiceLabel(2, 2)).toBe("Add, replacing all 2");
    expect(placeholderChoiceLabel(1, 1)).toBe("Add, replacing it");
});

test("the ticked placeholders are sent, or none", () => {
    expect(placeholderChoiceValue([])).toBe("none");
    expect(placeholderChoiceValue(["a"])).toBe("a");
    expect(placeholderChoiceValue(["a", "b"])).toBe("a,b");
});
