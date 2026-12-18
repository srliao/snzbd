import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { dropFile, expect, test } from "./fixtures";

test("a dropped NZB downloads, completes and shows in the history", async ({ app, page }, testInfo) => {
  const nzb = await app.nzb("Dropped.Release.2026");
  await page.goto(app.url);
  await expect(page.getByText("The queue is empty.")).toBeVisible();

  await dropFile(page, nzb, "Dropped.Release.2026.nzb");

  await expect(page.getByText("Dropped.Release.2026.nzb: added to the queue")).toBeVisible();
  await expect(page.getByText("The queue is empty.")).toBeVisible();

  await page.getByRole("link", { name: "History" }).click();
  const row = page.getByRole("table", { name: "History" }).getByRole("row", { name: /Dropped\.Release\.2026/ });
  await expect(row.getByText("Completed")).toBeVisible();
  await expect(row.getByText(join(app.work, "complete", "default", "Dropped.Release.2026"))).toBeVisible();
  await expect(row).not.toContainText("0 B");
  await page.screenshot({ path: testInfo.outputPath("history-completed.png"), fullPage: true });
});

test("a file that is not an NZB is refused with one clear message", async ({ app, page }) => {
  const empty = join(app.work, "empty.nzb");
  await writeFile(empty, "");
  await page.goto(app.url);

  await dropFile(page, empty, "empty.nzb");

  await expect(page.getByText("empty.nzb: invalid nzb: EOF", { exact: true })).toBeVisible();
  await expect(page.getByText("The queue is empty.")).toBeVisible();
});
