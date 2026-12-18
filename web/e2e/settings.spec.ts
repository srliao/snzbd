import { apiKey, dropFile, expect, historyRow, test } from "./fixtures";

test("settings persist, keep the masked password and regenerate the API key", async ({ app, page }, testInfo) => {
  await page.goto(`${app.url}/settings`);
  const providers = page.getByRole("region", { name: "Providers" });
  await expect(providers.getByLabel("Password")).toHaveValue("[redacted]");
  await expect(providers.getByLabel("Password")).toHaveAttribute("type", "password");
  await expect(providers.getByText("Saving changed providers reconnects every provider.")).toBeVisible();
  await expect(page.getByRole("region", { name: "API key" }).getByRole("textbox")).toHaveValue(apiKey);
  await page.screenshot({ path: testInfo.outputPath("settings.png"), fullPage: true });

  await providers.getByLabel("Port").fill("70000");
  await providers.getByRole("button", { name: "Save" }).click();
  await expect(providers.getByText("must be 1 to 65535")).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath("settings-field-error.png"), fullPage: true });

  await page.reload();
  await providers.getByLabel("Connections").fill("2");
  await providers.getByRole("button", { name: "Save" }).click();
  await expect(providers.getByText("Saved.")).toBeVisible();
  expect((await app.api("GET", "/api/v1/diagnostics")).providers[0].connections).toBe(2);

  const cleanup = page.getByRole("region", { name: "Cleanup" });
  await cleanup.getByLabel("Days", { exact: true }).fill("30");
  await cleanup.getByRole("button", { name: "Save" }).click();
  await expect(cleanup.getByText("Saved.")).toBeVisible();

  const key = page.getByRole("region", { name: "API key" }).getByRole("textbox");
  await page.getByRole("button", { name: "Regenerate" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Regenerate" }).click();
  await expect(key).not.toHaveValue(apiKey);
  const newKey = await key.inputValue();
  expect(newKey).toMatch(/^[0-9a-f]{32}$/);

  const sab = (k: string) => fetch(`${app.url}/api?mode=queue&output=json&apikey=${k}`).then((r) => r.text());
  expect(JSON.parse(await sab(newKey))).toHaveProperty("queue");
  expect(await sab(apiKey)).toContain("API Key Incorrect");

  // Every setting survives a restart, on a new port. A download then proves
  // the masked password kept the stored one.
  await app.restart();
  await page.goto(`${app.url}/settings`);
  await expect(providers.getByLabel("Connections")).toHaveValue("2");
  await expect(cleanup.getByLabel("Days", { exact: true })).toHaveValue("30");
  await expect(key).toHaveValue(newKey);
  const diag = await app.api("GET", "/api/v1/diagnostics");
  expect(diag.providers[0].connections).toBe(2);

  await page.getByRole("link", { name: "Queue" }).click();
  await dropFile(page, await app.nzb("After.Restart.2026"), "After.Restart.2026.nzb");
  await expect(page.getByText("After.Restart.2026.nzb: added to the queue")).toBeVisible();
  const row = await historyRow(page, app, "After.Restart.2026", "completed");
  await expect(row.getByText("Completed")).toBeVisible();
});
