import { expect, historyRow, test } from "./fixtures";

test("a job with an article no server has fails, and the history says why", async ({ app, page }, testInfo) => {
  const nzb = await app.nzb("Broken.Release.2026", { lost: [2] });
  await page.goto(app.url);

  await page.getByLabel("NZB files").setInputFiles(nzb);
  await expect(page.getByText("Broken.Release.2026.nzb: added to the queue")).toBeVisible();

  const row = await historyRow(page, app, "Broken.Release.2026", "failed");
  await expect(page.getByLabel("Show")).toHaveValue("failed");
  await expect(row.getByText("Failed")).toBeVisible();
  await expect(row.getByText("Too many articles are missing to repair")).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath("history-failed.png"), fullPage: true });

  await page.getByLabel("Show").selectOption("completed");
  await expect(page).toHaveURL(/\/history\?state=completed$/);
  await expect(page.getByText("No completed jobs.")).toBeVisible();
});
