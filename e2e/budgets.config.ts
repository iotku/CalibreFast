// `bun run budgets`: measures docs/DESIGN.md's speed budgets and prints
// tables; the results are kept in docs/GOALS.md. Not a test: it passes
// whatever the numbers are. See README.md here.
import { defineConfig } from "@playwright/test";
import config from "./playwright.config";

export default defineConfig({ ...config, testDir: "./budgets", timeout: 240_000, reporter: "line" });
