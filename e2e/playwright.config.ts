// Opt-in end-to-end smoke suite; not part of `go test`. See e2e/README.md.
import { defineConfig } from "@playwright/test";
import { execFileSync } from "node:child_process";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

// The config is read by the runner and again by each worker; the first one
// picks the run folder and port, and the workers inherit them.
if (!process.env.CF_E2E_RUN_DIR) {
  process.env.CF_E2E_RUN_DIR = mkdtempSync(join(tmpdir(), "calibrefast-e2e-"));
}
if (!process.env.CF_E2E_PORT) {
  process.env.CF_E2E_PORT = execFileSync(
    process.execPath,
    ["-e", "const s=require('net').createServer();s.listen(0,'127.0.0.1',()=>{process.stdout.write(String(s.address().port));s.close()})"],
    { encoding: "utf8" },
  ).trim();
}

const channel = process.env.CF_E2E_CHANNEL === undefined ? "chrome" : process.env.CF_E2E_CHANNEL || undefined;

export default defineConfig({
  testDir: "./tests",
  globalSetup: "./global-setup.ts",
  // One server, one library: tests that change state (a book's status, its
  // title) run one after another.
  fullyParallel: false,
  workers: 1,
  retries: 0,
  timeout: 30_000,
  expect: { timeout: 5_000 },
  forbidOnly: !!process.env.CI,
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : "list",
  use: {
    baseURL: `http://127.0.0.1:${process.env.CF_E2E_PORT}`,
    storageState: join(process.env.CF_E2E_RUN_DIR, "storage.json"),
    // The installed Google Chrome, so Playwright needn't download a browser.
    // CF_E2E_CHANNEL= (empty) uses Playwright's own Chromium instead
    // (`bunx playwright install chromium` first).
    channel,
    trace: "retain-on-failure",
    viewport: { width: 1280, height: 800 },
    ...(process.env.CF_E2E_HEADED ? { headless: false } : {}),
  },
  projects: [{ name: "chrome", use: { channel } }],
});
