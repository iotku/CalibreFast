import { test, expect } from "@playwright/test";
import { EPUB_TITLE, uuidOf } from "./helpers";

// A book hidden from the recommendations is listed on /me/not-interested,
// and Undo there takes it back at once, or not if the server refuses.

const URL_RE = /\/api\/me\/books\/[^/]+\/not-interested$/;

test("a hidden book can be taken back from the Not interested page", async ({ page }) => {
  await page.goto("/books");
  const uuid = await uuidOf(page, EPUB_TITLE);
  const put = await page.evaluate(
    async (u) => (await fetch(`/api/me/books/${u}/not-interested`, { method: "PUT", headers: { "content-type": "application/json" }, body: '{"not_interested":true}' })).status,
    uuid,
  );
  expect(put).toBe(200);

  await page.goto("/me/not-interested");
  const row = page.locator(`.hidden-book[data-uuid="${uuid}"]`);
  await expect(row).toContainText(EPUB_TITLE);
  const undo = row.getByRole("button");
  await expect(undo).toHaveText("Undo");

  // Refused: back as it was, with a message.
  await page.route(URL_RE, (route) => route.fulfill({ status: 500, body: "refused by the e2e test" }));
  await undo.click();
  // The note itself: screen readers get the same words from a live region (announce.ts).
  await expect(page.locator(".anchored-note").getByText("refused by the e2e test")).toBeVisible();
  await expect(undo).toHaveText("Undo");
  await page.unroute(URL_RE);

  // Painted before the server answers; nothing moves.
  let release!: () => void;
  const gate = new Promise<void>((r) => (release = r));
  await page.route(URL_RE, async (route) => {
    await gate;
    await route.continue();
  });
  const before = await row.boundingBox();
  const answered = page.waitForResponse(URL_RE);
  await undo.click();
  await expect(undo).toHaveText("Hide again");
  await expect(row).toContainText("Can be recommended again");
  expect(await row.boundingBox()).toEqual(before);
  release();
  expect((await answered).ok()).toBeTruthy();

  await page.reload();
  await expect(row).toHaveCount(0);
});
