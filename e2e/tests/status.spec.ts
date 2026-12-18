import { test, expect, type Route } from "@playwright/test";
import { openGrid, openPopup } from "./helpers";

// DESIGN.md, Speed: "Optimistic by default ... If the server refuses, put
// the screen back and say why, in words."

const STATUS_URL = /\/api\/me\/books\/[^/]+\/status$/;

test("status shows at once, before the server answers", async ({ page }) => {
  await openGrid(page);
  const uuid = await openPopup(page, 3);
  const select = page.locator("#modal-body select.book-status");
  const want = page.locator("#modal-body .btn-want");
  await expect(select).toHaveValue("");

  let release!: () => void;
  const gate = new Promise<void>((r) => (release = r));
  let held: Route | null = null;
  await page.route(STATUS_URL, async (route) => {
    held = route;
    await gate;
    await route.continue();
  });

  const sent = page.waitForRequest(STATUS_URL);
  await select.selectOption("reading");
  await sent;
  // The request is still held: the screen already says Reading.
  expect(held).not.toBeNull();
  await expect(want).toHaveText("Reading");
  await expect(select).toHaveValue("reading");

  const answered = page.waitForResponse(STATUS_URL);
  release();
  expect((await answered).ok()).toBeTruthy();
  const state = await (await page.request.get(`/api/me/books/${uuid}`)).json();
  expect(state.status).toBe("reading");

  // Put it back for the other tests.
  await page.unroute(STATUS_URL);
  const back = page.waitForResponse(STATUS_URL);
  await select.selectOption("");
  expect((await back).ok()).toBeTruthy();
  expect((await (await page.request.get(`/api/me/books/${uuid}`)).json()).status).toBe("");
});

test("a status the server refuses is put back, with a message", async ({ page }) => {
  // Known app bug (found by this suite): after a refusal for good (400, 404,
  // 409) send-pending.ts drops the queued mark (dropMark) but nothing repaints
  // the popup or says anything, so the screen keeps the refused status until
  // a reload. Remove this line once it's fixed; Playwright fails the test if
  // it starts passing, so it can't be forgotten.
  test.fail(true, "app bug: refused status is neither rolled back nor reported (web/send-pending.ts sendMarkOf / web/user.ts sendNoted)");
  await openGrid(page);
  const uuid = await openPopup(page, 4);
  const select = page.locator("#modal-body select.book-status");
  const want = page.locator("#modal-body .btn-want");
  await expect(select).toHaveValue("");

  // 409: refused for good (send-pending.ts refusedForGood), not "try later".
  await page.route(STATUS_URL, (route) =>
    route.fulfill({ status: 409, contentType: "application/json", body: JSON.stringify({ error: "refused by the e2e test" }) }),
  );
  const refused = page.waitForResponse(STATUS_URL);
  await select.selectOption("finished");
  await refused;
  // The server never had it.
  expect((await (await page.request.get(`/api/me/books/${uuid}`)).json()).status).toBe("");

  await expect(select).toHaveValue("", { timeout: 2_000 });
  await expect(want).not.toHaveText("Finished");
  // Some visible words about it (a toast, notice or the status note).
  await expect(page.getByText(/couldn.t|could not|refused|failed|not saved/i).first()).toBeVisible({ timeout: 2_000 });
});
