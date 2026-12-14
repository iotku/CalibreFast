import { describe, expect, test } from "bun:test";
import { isServerDownStatus } from "../web/server-status.ts";

describe("isServerDownStatus", () => {
    test("recognizes standard reverse proxy gateway errors (502-504)", () => {
        for (const code of [502, 503, 504]) {
            expect(isServerDownStatus(code)).toBe(true);
        }
    });

    test("recognizes Cloudflare origin and tunnel errors (520-530, including 530 / Error 1033)", () => {
        for (const code of [520, 521, 522, 523, 524, 525, 526, 527, 528, 529, 530]) {
            expect(isServerDownStatus(code)).toBe(true);
        }
    });

    test("excludes application errors (500), client errors (4xx), redirects, and success codes", () => {
        for (const code of [0, 200, 204, 302, 304, 400, 401, 403, 404, 408, 429, 500, 501, 505, 519, 531]) {
            expect(isServerDownStatus(code)).toBe(false);
        }
    });
});
