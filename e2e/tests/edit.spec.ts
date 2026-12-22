import { test, expect, type Page } from "@playwright/test";
import { EPUB_TITLE, uuidOf } from "./helpers";

// The server runs on a copy of the library (global-setup.ts), but the title
// is put back anyway so the other tests find the book by it.

/** Change the title in the editor; after Apply it opens the book's page, fresh. */
async function setTitle(page: Page, uuid: string, title: string): Promise<void> {
  await page.goto(`/book/edit/${encodeURIComponent(uuid)}`);
  const input = page.locator('#metadata-form input[name="title"]');
  await expect(input).not.toHaveValue("");
  await input.fill(title);
  const applied = page.waitForResponse((r) => /\/metadata\/[^/]+\/apply$/.test(r.url()) && r.request().method() === "POST");
  await page.locator("#btn-save").click();
  expect((await applied).ok()).toBeTruthy();
  await page.waitForURL(/\/book\/get\/[^/?]+\?applied=/);
}

test("edit a book's title, see it saved, put it back", async ({ page }) => {
  const uuid = await uuidOf(page, EPUB_TITLE);
  const changed = `${EPUB_TITLE} (e2e edit)`;

  try {
    await setTitle(page, uuid, changed);
    await expect(page.locator("h1").first()).toContainText(changed);
    // And the server has it: the editor's own data for the book.
    const opts = await (await page.request.get(`/metadata/${encodeURIComponent(uuid)}`)).text();
    expect(opts).toContain(changed);
  } finally {
    await setTitle(page, uuid, EPUB_TITLE);
  }
  await expect(page.locator("h1").first()).toContainText(EPUB_TITLE);
  await expect(page.locator("h1").first()).not.toContainText("(e2e edit)");
});

test("double-clicking a tag in the library table edits that tag", async ({ page }) => {
  await page.goto("/library/edit");
  const tag = page.locator(".lt-chip-tag .lt-chip-label").first();
  await expect(tag).toBeVisible();
  const name = (await tag.textContent())!;
  await tag.dblclick();
  await expect(page.locator(".lt-chip-input")).toHaveValue(name);
  await page.keyboard.press("Escape");
  await expect(page.locator(".lt-chip-input")).toHaveCount(0);
});
