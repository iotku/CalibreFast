import { test, expect } from "@playwright/test";
import { EPUB_TITLE, uuidOf } from "./helpers";

test("the EPUB reader opens a book and turns a page", async ({ page }) => {
  const uuid = await uuidOf(page, EPUB_TITLE);
  await page.goto(`/read?uuid=${encodeURIComponent(uuid)}&preview=1`);
  // epub.js draws the first chapter (here the cover page) in its iframe.
  await expect(page.frameLocator("iframe").first().locator("body > *").first()).toBeAttached({ timeout: 15_000 });
  const label = page.locator("#progress-label");
  await expect(label).not.toHaveText("—");
  const before = await label.innerText();
  const scrubBefore = await page.locator("#scrubber").inputValue();

  await page.locator("#next-btn").click();
  await expect
    .poll(async () => `${await label.innerText()}|${await page.locator("#scrubber").inputValue()}`)
    .not.toBe(`${before}|${scrubBefore}`);
});
