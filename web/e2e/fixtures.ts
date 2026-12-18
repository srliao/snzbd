import { type ChildProcess, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { createWriteStream } from "node:fs";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { test as base, expect, type Page } from "@playwright/test";

const binDir = process.env.SNZBD_E2E_BIN;
if (!binDir) throw new Error("SNZBD_E2E_BIN is not set; run `just e2e-web`");

export const apiKey = "e2e-key";
export const providerPassword = "e2e-secret";

type Proc = { child: ChildProcess; exited: Promise<number | null> };

// Starts bin and resolves with the first submatch of the first stderr line
// matching ready. Stderr goes to logPath.
async function start(bin: string, args: string[], env: Record<string, string>, ready: RegExp, logPath: string) {
  const child = spawn(join(binDir as string, bin), args, {
    env: { ...process.env, ...env },
    stdio: ["ignore", "ignore", "pipe"],
  });
  const exited = new Promise<number | null>((resolve) => child.on("exit", resolve));
  const log = createWriteStream(logPath, { flags: "a" });
  const lines = createInterface({ input: child.stderr as NodeJS.ReadableStream });
  const value = await new Promise<string>((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(`${bin} not ready after 30s; log ${logPath}`)), 30_000);
    void exited.then((code) => reject(new Error(`${bin} exited with ${code} before it was ready; log ${logPath}`)));
    lines.on("line", (line) => {
      log.write(`${line}\n`);
      const m = ready.exec(line);
      if (m?.[1]) {
        clearTimeout(timer);
        resolve(m[1]);
      }
    });
  });
  return { proc: { child, exited } satisfies Proc, value };
}

async function stop(p: Proc, signal: NodeJS.Signals = "SIGTERM") {
  if (p.child.exitCode === null && p.child.signalCode === null) p.child.kill(signal);
  return p.exited;
}

export class App {
  url = "";
  private node: Proc | undefined;

  constructor(
    readonly work: string,
    private readonly src: string,
    private readonly env: Record<string, string>,
  ) {}

  async start() {
    const { proc, value } = await start(
      "snzbd",
      [],
      this.env,
      /msg=listening addr=(\S+)/,
      join(this.work, "snzbd.log"),
    );
    this.node = proc;
    this.url = `http://${value}`;
    for (const deadline = Date.now() + 30_000; ; ) {
      const ok = await fetch(`${this.url}/readyz`).then(
        (r) => r.ok,
        () => false,
      );
      if (ok) return;
      if (Date.now() > deadline) throw new Error("snzbd not ready after 30s");
      await new Promise((r) => setTimeout(r, 50));
    }
  }

  // Stops snzbd with SIGTERM and requires a clean exit.
  async stop() {
    if (!this.node) return;
    const code = await stop(this.node);
    this.node = undefined;
    if (code !== 0) throw new Error(`snzbd exited with ${code}; log ${join(this.work, "snzbd.log")}`);
  }

  async restart() {
    await this.stop();
    await this.start();
  }

  async kill() {
    if (this.node) await stop(this.node, "SIGKILL");
  }

  async api(method: string, path: string, body?: unknown) {
    const res = await fetch(this.url + path, {
      method,
      headers: { "Content-Type": "application/json" },
      ...(body !== undefined && { body: JSON.stringify(body) }),
    });
    if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${await res.text()}`);
    return res.status === 204 ? undefined : res.json();
  }

  // Writes an NZB for the served data file under name.nzb and returns its
  // path. lost lists segment numbers (from 1) to point at articles no
  // server has.
  async nzb(name: string, { lost = [] }: { lost?: number[] } = {}) {
    let xml = await readFile(join(this.src, "data.bin.nzb"), "utf8");
    for (const n of lost) {
      xml = xml.replace(new RegExp(`(<segment [^>]*number="${n}"[^>]*>)[^<]+`), `$1lost.${n}.${name}@e2e`);
    }
    const path = join(this.work, `${name}.nzb`);
    await writeFile(path, xml);
    return path;
  }
}

// Drops the file on the status page's drop zone, as a user dragging it
// from the desktop would.
export async function dropFile(page: Page, path: string, name: string) {
  const b64 = (await readFile(path)).toString("base64");
  await page.getByRole("region", { name: "Add NZB" }).evaluate(
    (zone, { name, b64 }) => {
      const bytes = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0));
      const data = new DataTransfer();
      data.items.add(new File([bytes], name, { type: "application/x-nzb" }));
      for (const type of ["dragover", "drop"]) {
        zone.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, dataTransfer: data }));
      }
    },
    { name, b64 },
  );
}

// Each test gets its own folders, a fakenntp serving one 384 KiB file in
// three articles behind a password, and an snzbd with that provider saved
// and restarted so it applies.
export const test = base.extend<{ app: App }>({
  // biome-ignore lint/correctness/noEmptyPattern: Playwright reads a fixture's dependencies from this pattern.
  app: async ({}, use, testInfo) => {
    const work = await mkdtemp(join(tmpdir(), "snzbd-pw-"));
    const src = join(work, "src");
    await mkdir(src);
    await mkdir(join(work, "complete"));
    await writeFile(join(src, "data.bin"), randomBytes(384 * 1024));
    const ca = join(work, "ca.pem");
    const nntp = await start(
      "fakenntp",
      ["-dir", src, "-ca", ca, "-part", "131072", "-user", "e2e", "-pass", providerPassword],
      {},
      /serving \d+ files from .* on (\S+)$/,
      join(work, "fakenntp.log"),
    );
    const app = new App(work, src, {
      SNZBD_LISTEN: "127.0.0.1:0",
      SNZBD_SEED_API_KEY: apiKey,
      SNZBD_CONFIG_DIR: work,
      SNZBD_INCOMPLETE_DIR: join(work, "incomplete"),
      SNZBD_STAGING_DIR: join(work, "staging"),
      SNZBD_COMPLETE_DIR: join(work, "complete"),
      SNZBD_E2E_ROOT_CA: ca,
    });
    try {
      await app.start();
      const [host, port] = nntp.value.split(/:(?=\d+$)/);
      const settings = await app.api("GET", "/api/v1/settings");
      settings.providers = [
        {
          host,
          port: Number(port),
          user: "e2e",
          password: providerPassword,
          connections: 4,
          group: 0,
          pipeline_depth: 4,
        },
      ];
      await app.api("PUT", "/api/v1/settings", settings);
      await app.restart();
      await use(app);
      await app.stop();
    } finally {
      await app.kill();
      await stop(nntp.proc);
      if (testInfo.status === testInfo.expectedStatus) {
        await rm(work, { recursive: true, force: true });
      } else {
        await testInfo.attach("work folder", { body: work });
      }
    }
  },
});

export { expect };

// Opens the history filtered to state and reloads until name's row shows
// there, then returns the row.
export async function historyRow(page: Page, app: App, name: string, state: "completed" | "failed") {
  await page.goto(`${app.url}/history?state=${state}`);
  const row = page.getByRole("table", { name: "History" }).getByRole("row", { name: new RegExp(name) });
  await expect(async () => {
    await page.reload();
    await expect(row).toBeVisible({ timeout: 1000 });
  }).toPass({ timeout: 60_000 });
  return row;
}
