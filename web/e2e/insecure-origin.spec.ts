import { apiKey, expect, test } from "./fixtures";

// Users open snzbd as http://nas:8080, which is not a secure context, so
// browser APIs gated on one (crypto.randomUUID, clipboard) are missing.
// 127.0.0.1 counts as secure, so this spec maps a plain name onto it.
test.use({ launchOptions: { args: ["--host-resolver-rules=MAP snzbd.test 127.0.0.1"] } });

test("regenerates the API key from a plain http origin", async ({ app, page }) => {
  const origin = app.url.replace("127.0.0.1", "snzbd.test");
  await page.goto(`${origin}/settings`);
  expect(await page.evaluate(() => window.isSecureContext)).toBe(false);

  const key = page.getByRole("region", { name: "API key" }).getByRole("textbox");
  await expect(key).toHaveValue(apiKey);
  await page.getByRole("button", { name: "Regenerate" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Regenerate" }).click();
  await expect(page.getByRole("alertdialog")).toBeHidden();
  await expect(key).not.toHaveValue(apiKey);
  const newKey = await key.inputValue();
  expect(newKey).toMatch(/^[0-9a-f]{32}$/);

  const queue = (k: string) => fetch(`${app.url}/api?mode=queue&output=json&apikey=${k}`).then((r) => r.text());
  expect(JSON.parse(await queue(newKey))).toHaveProperty("queue");
  expect(await queue(apiKey)).toContain("API Key Incorrect");
});
