// Signing in a TV with a code (server/pair.go): two browsers, the TV's signed
// out and the size of its screen.
import { test, expect } from "@playwright/test";

test("a TV signs in by itself once its code is approved", async ({ page, browser, baseURL }, info) => {
  const context = await browser.newContext({ baseURL, storageState: { cookies: [], origins: [] }, viewport: { width: 960, height: 540 } });
  const tv = await context.newPage();
  await tv.goto("/login?next=%2Fbooks");
  await tv.getByRole("link", { name: "Sign in with a code" }).click();
  const code = (await tv.locator("#pair-code").textContent())!;
  expect(code).toMatch(/^[A-Z]{4}-[A-Z]{4}$/);
  // All of it is on the screen without scrolling.
  expect(await tv.locator("main").evaluate((m) => m.getBoundingClientRect().bottom)).toBeLessThanOrEqual(540);
  await tv.screenshot({ path: info.outputPath("pair-tv.png") });

  await page.goto("/account");
  await page.getByRole("link", { name: "Sign in a TV or another device" }).click();
  await page.getByLabel("Code").fill("nope");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("alert")).toContainText("No device is showing that code");
  await page.getByLabel("Code").fill(code.toLowerCase().replace("-", ""));
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading")).toHaveText("Sign in this device?");
  await expect(page.locator(".pair-facts")).toContainText("Chrome");
  await page.screenshot({ path: info.outputPath("pair-approve.png") });
  await page.getByRole("button", { name: "Approve" }).click();
  await expect(page.getByRole("status")).toContainText("is signing in as");

  await tv.waitForURL("**/books", { timeout: 10_000 });
  await expect(tv.locator(".book .book-link").first()).toBeVisible();
  await context.close();
});

test("the code is shown as on the TV while it's typed", async ({ page }) => {
  await page.goto("/link");
  const code = page.getByLabel("Code");
  await code.pressSequentially("bcdf");
  await expect(code).toHaveValue("BCDF");
  await code.pressSequentially("gh");
  await expect(code).toHaveValue("BCDF-GH");
  // Back over the dash, and on again.
  for (let i = 0; i < 3; i++) await page.keyboard.press("Backspace");
  await expect(code).toHaveValue("BCD");
  await code.pressSequentially("f-ghjk");
  await expect(code).toHaveValue("BCDF-GHJK");
  // A letter put right in the middle leaves the caret there.
  for (let i = 0; i < 7; i++) await page.keyboard.press("ArrowLeft");
  await page.keyboard.press("Backspace");
  await expect(code).toHaveValue("BDFG-HJK");
  await page.keyboard.type("x");
  await expect(code).toHaveValue("BXDF-GHJK");
  expect(await code.evaluate((f: HTMLInputElement) => f.selectionStart)).toBe(2);
  await code.fill(" bcdf ghjk ");
  await expect(code).toHaveValue("BCDF-GHJK");
});

test("a refused TV says so, and gets a new code", async ({ page, browser, baseURL }) => {
  const context = await browser.newContext({ baseURL, storageState: { cookies: [], origins: [] } });
  const tv = await context.newPage();
  await tv.goto("/pair");
  const code = (await tv.locator("#pair-code").textContent())!;
  await page.goto("/link");
  await page.getByLabel("Code").fill(code);
  await page.keyboard.press("Enter");
  await page.getByRole("button", { name: "Refuse" }).click();
  await expect(page.getByRole("heading")).toHaveText("Refused");
  await expect(tv.getByRole("heading")).toHaveText("Sign-in refused", { timeout: 10_000 });
  await tv.keyboard.press("Enter"); // the button has the focus
  await expect(tv.locator("#pair-code")).toBeVisible();
  await expect(tv.locator("#pair-code")).not.toHaveText(code);
  await context.close();
});
