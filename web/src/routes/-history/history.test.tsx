import { describe, expect, it } from "vitest";
import { page } from "vitest/browser";
import { job } from "@/test/fixtures";
import { fakeServer } from "@/test/handlers/api";
import { renderApp } from "@/test/render";

const done = (id: string, over: Parameters<typeof job>[0] extends infer J ? Partial<J> : never = {}) =>
  job({
    id,
    name: id,
    state: "completed",
    size: 0,
    downloaded: 0,
    percent: 100,
    output_path: `/data/complete/movies/${id}`,
    finished: "2026-12-18T10:00:00Z",
    ...over,
  });

describe("history page", () => {
  it("lists finished jobs with the failure reason and where each landed", async () => {
    const srv = fakeServer({
      jobs: [
        done("Good.Movie"),
        done("Broken.Show", { state: "failed", reason: "missing_articles", output_path: "" }),
        job({ id: "q", name: "Still.Queued" }),
      ],
    });
    await renderApp("/history", srv);

    const table = page.getByRole("table", { name: "History" });
    await expect.element(table.getByText("Good.Movie")).toBeVisible();
    await expect.element(table.getByText("Completed")).toBeVisible();
    await expect.element(table.getByText("/data/complete/movies/Good.Movie")).toBeVisible();
    await expect.element(table.getByText("Broken.Show")).toBeVisible();
    await expect.element(table.getByText("Too many articles are missing to repair")).toBeVisible();
    await expect.element(table.getByText("Still.Queued")).not.toBeInTheDocument();
    await expect.element(table.getByText("0 B")).not.toBeInTheDocument();
  });

  it("filters by state from the URL and writes the filter back to it", async () => {
    const srv = fakeServer({
      jobs: [done("Good.Movie"), done("Broken.Show", { state: "failed", reason: "encrypted" })],
    });
    const { router } = await renderApp("/history?state=failed", srv);

    const table = page.getByRole("table", { name: "History" });
    await expect.element(table.getByText("Broken.Show")).toBeVisible();
    await expect.element(table.getByText("Good.Movie")).not.toBeInTheDocument();
    await expect.element(page.getByLabelText("Show")).toHaveValue("failed");

    await page.getByLabelText("Show").selectOptions("completed");
    await expect.element(table.getByText("Good.Movie")).toBeVisible();
    await expect.element(table.getByText("Broken.Show")).not.toBeInTheDocument();
    expect(router.state.location.search).toEqual({ state: "completed" });
  });

  it("pages through the history with the page in the URL", async () => {
    const jobs = Array.from({ length: 51 }, (_, i) => done(`Job.${String(i + 1).padStart(2, "0")}`));
    const { router } = await renderApp("/history", fakeServer({ jobs }));

    await expect.element(page.getByText("Page 1 of 2")).toBeVisible();
    await expect.element(page.getByText("Job.50")).toBeVisible();
    await expect.element(page.getByText("Job.51")).not.toBeInTheDocument();

    await page.getByRole("link", { name: "Next" }).click();
    await expect.element(page.getByText("Job.51")).toBeVisible();
    await expect.element(page.getByText("Page 2 of 2")).toBeVisible();
    expect(router.state.location.search).toEqual({ page: 2 });
  });

  it("moves a page past the end to the last page", async () => {
    const jobs = Array.from({ length: 51 }, (_, i) => done(`Job.${String(i + 1).padStart(2, "0")}`));
    const { router } = await renderApp("/history?page=99", fakeServer({ jobs }));

    await expect.element(page.getByText("Page 2 of 2")).toBeVisible();
    await expect.element(page.getByText("Job.51")).toBeVisible();
    expect(router.state.location.search).toEqual({ page: 2 });
  });

  it("says so when nothing has finished", async () => {
    await renderApp("/history?state=failed", fakeServer());
    await expect.element(page.getByText("No failed jobs.")).toBeVisible();
  });

  it("is reachable from the nav", async () => {
    await renderApp("/", fakeServer({ jobs: [done("Good.Movie")] }));
    await page.getByRole("link", { name: "History" }).click();
    await expect.element(page.getByRole("table", { name: "History" }).getByText("Good.Movie")).toBeVisible();
  });
});
