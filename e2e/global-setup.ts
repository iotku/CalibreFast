// Starts a throwaway CalibreFast for the smoke suite: builds the server,
// copies the test library into a temporary folder (so the repository's files
// never change, even when a test edits a book), creates an admin with
// -create-user, starts the server with -allow-writes on a free port and signs
// in once, saving the session for every test (storageState).
//
// Everything lives under CF_E2E_RUN_DIR (made in playwright.config.ts) and is
// removed afterwards unless CF_E2E_KEEP=1.
import { chromium, type FullConfig } from "@playwright/test";
import { spawn, spawnSync, type ChildProcess } from "node:child_process";
import { cpSync, existsSync, mkdirSync, rmSync, openSync } from "node:fs";
import { join, resolve } from "node:path";

// Test-only account in the temporary -datadir made for each run; it exists
// nowhere else.
export const E2E_USER = "e2e-admin";
export const E2E_PASSWORD = "e2e-smoke-password-not-secret";

const repoRoot = resolve(__dirname, "..");

function libraryDir(): string {
  const lib = resolve(process.env.CF_E2E_LIBRARY ?? join(repoRoot, "TestData", "Library"));
  if (!existsSync(join(lib, "metadata.db"))) {
    throw new Error(
      `e2e: no Calibre library at ${lib} (TestData/Library isn't in git). ` +
        `Put the test library there or set CF_E2E_LIBRARY to a library folder (it is copied, never changed).`,
    );
  }
  return lib;
}

async function waitForServer(url: string, server: ChildProcess, logFile: string) {
  const deadline = Date.now() + 60_000;
  while (Date.now() < deadline) {
    if (server.exitCode !== null) throw new Error(`e2e: the server exited (${server.exitCode}); see ${logFile}`);
    try {
      const r = await fetch(url + "/login", { redirect: "manual" });
      if (r.status < 500) return;
    } catch {
      // not listening yet
    }
    await new Promise((r) => setTimeout(r, 100));
  }
  throw new Error(`e2e: the server didn't answer within 60 s; see ${logFile}`);
}

export default async function globalSetup(config: FullConfig) {
  const run = process.env.CF_E2E_RUN_DIR!;
  try {
    return await start(config, run);
  } catch (e) {
    if (process.env.CF_E2E_KEEP !== "1") rmSync(run, { recursive: true, force: true });
    throw e;
  }
}

async function start(config: FullConfig, run: string) {
  const port = process.env.CF_E2E_PORT!;
  const baseURL = `http://127.0.0.1:${port}`;
  const bin = join(run, "calibrefast");
  const lib = join(run, "library");
  const data = join(run, "data");
  const cache = join(run, "cache");
  mkdirSync(data, { recursive: true });
  mkdirSync(cache, { recursive: true });

  const src = libraryDir();
  cpSync(src, lib, { recursive: true });

  if (process.env.CF_E2E_BINARY) {
    cpSync(process.env.CF_E2E_BINARY, bin);
  } else {
    const b = spawnSync("go", ["build", "-tags", "sqlite_fts5", "-o", bin, "./server"], {
      cwd: repoRoot,
      stdio: "inherit",
    });
    if (b.status !== 0) throw new Error("e2e: go build failed");
  }

  const common = ["-basedir", lib, "-datadir", data, "-cachedir", cache];
  const cu = spawnSync(bin, [...common, "-create-user", E2E_USER, "-admin"], {
    cwd: repoRoot,
    env: { ...process.env, CF_PASSWORD: E2E_PASSWORD },
    encoding: "utf8",
  });
  if (cu.status !== 0) throw new Error(`e2e: -create-user failed: ${cu.stderr}`);

  const logFile = join(run, "server.log");
  const out = openSync(logFile, "a");
  const server = spawn(
    bin,
    [
      ...common,
      "-port", port,
      "-allow-writes",
      "-backups=false",
      "-no-lookups",
      "-no-hardcover",
      "-no-hardcover-sync",
      "-no-web-push",
    ],
    { cwd: repoRoot, stdio: ["ignore", out, out] },
  );
  const stop = async () => {
    if (server.exitCode === null) {
      server.kill("SIGTERM");
      await new Promise((r) => server.once("exit", r));
    }
  };
  try {
    await waitForServer(baseURL, server, logFile);
    await signIn(config, baseURL, join(run, "storage.json"));
  } catch (e) {
    await stop();
    throw e;
  }

  return async () => {
    await stop();
    if (process.env.CF_E2E_KEEP === "1") {
      console.log(`e2e: kept ${run}`);
    } else {
      rmSync(run, { recursive: true, force: true });
    }
  };
}

/** Sign in once; every test starts from this session (storageState). */
async function signIn(config: FullConfig, baseURL: string, storage: string) {
  const browser = await chromium.launch({ channel: config.projects[0]?.use.channel });
  try {
    const page = await browser.newPage({ baseURL });
    await page.goto("/login");
    await page.locator('form[action="/login"] input[name="username"]').fill(E2E_USER);
    await page.locator('form[action="/login"] input[name="password"]').fill(E2E_PASSWORD);
    await Promise.all([
      page.waitForURL((u) => !u.pathname.startsWith("/login")),
      page.locator('form[action="/login"] button[type="submit"]').click(),
    ]);
    await page.context().storageState({ path: storage });
  } finally {
    await browser.close();
  }
}
