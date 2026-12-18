import { describe, expect, it } from "vitest";
import { page } from "vitest/browser";
import { job, status } from "@/test/fixtures";
import { fakeServer } from "@/test/handlers/api";
import { renderApp } from "@/test/render";

function nzb(name: string) {
  return new File(['<?xml version="1.0"?><nzb/>'], name, { type: "application/x-nzb" });
}

async function drop(file: File) {
  const zone = page.getByRole("region", { name: "Add NZB" });
  await expect.element(zone).toBeVisible();
  const target = zone.element();
  const data = new DataTransfer();
  data.items.add(file);
  target.dispatchEvent(new DragEvent("dragover", { bubbles: true, cancelable: true, dataTransfer: data }));
  target.dispatchEvent(new DragEvent("drop", { bubbles: true, cancelable: true, dataTransfer: data }));
}

describe("status page", () => {
  it("shows the queue and the server's stats", async () => {
    const srv = fakeServer({
      jobs: [
        job({ id: "a", name: "Big.Movie", state: "downloading", percent: 42.5, time_left: 90, downloaded: 1024 ** 2 }),
        job({ id: "b", name: "Next.Show", paused: true }),
      ],
      status: status({ speed: 3 * 1024 ** 2, remaining: 2 * 1024 ** 3, idle_reason: "conns_saturated" }),
    });
    await renderApp("/", srv);

    const queue = page.getByRole("table", { name: "Queue" });
    await expect.element(queue.getByText("Big.Movie")).toBeVisible();
    await expect.element(queue.getByText("Downloading")).toBeVisible();
    await expect.element(queue.getByText("42.5%")).toBeVisible();
    await expect.element(queue.getByText("1m 30s")).toBeVisible();
    await expect.element(queue.getByText("Paused")).toBeVisible();
    const stats = page.getByRole("definition");
    await expect.element(stats.getByText("3.0 MiB/s")).toBeVisible();
    await expect.element(stats.getByText("2.0 GiB")).toBeVisible();
    await expect.element(stats.getByText("Every connection is busy")).toBeVisible();
  });

  it("uploads a dropped NZB and shows it in the queue", async () => {
    const srv = fakeServer();
    await renderApp("/", srv);
    await expect.element(page.getByText("The queue is empty.")).toBeVisible();

    await drop(nzb("Dropped.Release.nzb"));

    await expect.element(page.getByText("Dropped.Release.nzb: added to the queue")).toBeVisible();
    await expect.element(page.getByRole("table", { name: "Queue" }).getByText("Dropped.Release")).toBeVisible();
  });

  it("uploads through the file picker and reports a duplicate", async () => {
    const srv = fakeServer({ jobs: [job({ id: "a", name: "Twice" })] });
    await renderApp("/", srv);

    await page.getByLabelText("NZB files").upload(nzb("Twice.nzb"));

    await expect.element(page.getByText("Twice.nzb: already in the queue or complete")).toBeVisible();
    expect(srv.jobs).toHaveLength(1);
  });

  it("shows the server's error for a rejected file", async () => {
    await renderApp("/", fakeServer());

    await drop(new File(["x"], "notes.txt"));

    await expect.element(page.getByText("notes.txt: invalid nzb: not an NZB file")).toBeVisible();
  });

  it("pauses and resumes the whole queue from the shell", async () => {
    const srv = fakeServer();
    await renderApp("/", srv);

    await page.getByRole("button", { name: "Pause all" }).click();
    await expect.element(page.getByRole("button", { name: "Resume all" })).toBeVisible();
    await expect.element(page.getByRole("definition").getByText("Paused")).toBeVisible();

    await page.getByRole("button", { name: "Resume all" }).click();
    await expect.element(page.getByRole("button", { name: "Pause all" })).toBeVisible();
    expect(srv.requests.filter((r) => r.method === "POST").map((r) => r.path)).toEqual([
      "/api/v1/pause",
      "/api/v1/resume",
    ]);
  });

  it("deletes a job after confirmation", async () => {
    const srv = fakeServer({ jobs: [job({ id: "a", name: "Unwanted" })] });
    await renderApp("/", srv);

    await page.getByRole("button", { name: "Delete" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click();

    await expect.element(page.getByText("The queue is empty.")).toBeVisible();
    expect(srv.requests).toContainEqual({ method: "DELETE", path: "/api/v1/jobs/a" });
  });

  it("polls every 2 s while open and stops after navigating away", async () => {
    const srv = fakeServer();
    const { router } = await renderApp("/", srv);
    const statusCalls = () => srv.requests.filter((r) => r.path === "/api/v1/status").length;
    const first = statusCalls();

    await expect.poll(statusCalls, { timeout: 5000 }).toBeGreaterThanOrEqual(first + 2);

    router.history.push("/elsewhere");
    await expect.element(page.getByText("This page does not exist.")).toBeVisible();
    const settled = srv.requests.length;
    await new Promise((r) => setTimeout(r, 4500));
    expect(srv.requests.slice(settled)).toEqual([]);
  }, 15_000);
});
