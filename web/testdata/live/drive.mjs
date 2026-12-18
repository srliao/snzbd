// Drives the built UI served by ./main.go in headless Chromium: drops the
// fixture NZB on /, screenshots the queue, then counts requests over 10 s
// while / is open and again after navigating away from it.
//
//	node web/testdata/live/drive.mjs http://127.0.0.1:8412 WORK/Some.Movie.2026.nzb OUT_DIR
import { readFile } from "node:fs/promises";
import { basename, join } from "node:path";
import { chromium } from "playwright";

const [base, fixture, out] = process.argv.slice(2);
const windowMs = 10_000;

const browser = await chromium.launch();
const page = await browser.newPage({ viewport: { width: 1280, height: 720 } });
const requests = [];
page.on("request", (r) => requests.push({ at: Date.now(), method: r.method(), url: r.url() }));
const since = (t) => requests.filter((r) => r.at >= t).map((r) => `${r.method} ${new URL(r.url).pathname}`);

await page.goto(`${base}/elsewhere`);
await page.getByText("This page does not exist.").waitFor();
await page.getByRole("link", { name: "Back to the queue" }).click();
await page.getByText("The queue is empty.").waitFor();

const nzb = (await readFile(fixture)).toString("base64");
await page.getByRole("region", { name: "Add NZB" }).evaluate(
  (zone, { name, b64 }) => {
    const bytes = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0));
    const data = new DataTransfer();
    data.items.add(new File([bytes], name, { type: "application/x-nzb" }));
    for (const type of ["dragover", "drop"]) {
      zone.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, dataTransfer: data }));
    }
  },
  { name: basename(fixture), b64: nzb },
);
await page.getByText(`${basename(fixture)}: added to the queue`).waitFor();
const queue = page.getByRole("table", { name: "Queue" });
await queue.getByText("Some.Movie.2026").waitFor();
await queue.getByText("Downloading").waitFor();
await page.waitForTimeout(3000);
await page.screenshot({ path: join(out, "queue.png"), fullPage: true });
console.log("queue row:", (await queue.locator("tbody tr").first().innerText()).replaceAll(/\s+/g, " "));

let t = Date.now();
await page.waitForTimeout(windowMs);
const open = since(t);
console.log(`requests over ${windowMs / 1000} s with / open: ${open.length}`, open);

await page.goBack();
await page.getByText("This page does not exist.").waitFor();
await page.waitForTimeout(500);
t = Date.now();
await page.waitForTimeout(windowMs);
const away = since(t);
console.log(`requests over ${windowMs / 1000} s after leaving /: ${away.length}`, away);

await browser.close();
process.exit(away.length === 0 && open.length > 0 ? 0 : 1);
