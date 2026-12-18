import { HttpResponse, http } from "msw";
import { describe, expect, it } from "vitest";
import { page } from "vitest/browser";
import { fakeServer } from "@/test/handlers/api";
import { overrideApi, renderApp } from "@/test/render";

const section = (name: string) => page.getByRole("region", { name });

describe("settings page", () => {
  it("shows the settings with the password masked and the reconnect note", async () => {
    await renderApp("/settings", fakeServer());

    const providers = section("Providers");
    await expect.element(providers.getByLabelText("Host")).toHaveValue("news.example.com");
    const password = providers.getByLabelText("Password");
    await expect.element(password).toHaveAttribute("type", "password");
    await expect.element(password).toHaveValue("[redacted]");
    await expect.element(providers.getByText("Saving changed providers reconnects every provider.")).toBeVisible();
    await expect.element(section("API key").getByRole("textbox")).toHaveValue("0123456789abcdef0123456789abcdef");
    await expect.element(section("Cleanup").getByLabelText("Days")).toHaveValue(14);
  });

  it("saves the cleanup rule and keeps the other settings", async () => {
    const srv = fakeServer();
    const before = srv.settings;
    await renderApp("/settings", srv);

    const cleanup = section("Cleanup");
    await cleanup.getByLabelText("Days").fill("30");
    await cleanup.getByRole("checkbox").click();
    await cleanup.getByRole("button", { name: "Save" }).click();

    await expect.element(cleanup.getByText("Saved.")).toBeVisible();
    expect(srv.settings).toEqual({ ...before, cleanup: { arr_delete: false, days: 30 } });
  });

  it("adds a provider with its password and sends the stored one masked", async () => {
    const srv = fakeServer({ passwords: { "news.example.com": "old-secret" } });
    await renderApp("/settings", srv);

    const providers = section("Providers");
    await providers.getByRole("button", { name: "Add provider" }).click();
    const second = providers.getByRole("group", { name: "Provider 2" });
    await second.getByLabelText("Host").fill("backup.example.com");
    await second.getByLabelText("Password").fill("new-secret");
    await second.getByLabelText("Group").fill("1");
    await providers.getByRole("button", { name: "Save" }).click();

    await expect.element(providers.getByText("Saved.")).toBeVisible();
    expect(srv.settings.providers.map((p) => [p.host, p.group, p.password])).toEqual([
      ["news.example.com", 0, "[redacted]"],
      ["backup.example.com", 1, "[redacted]"],
    ]);
    expect(srv.passwords).toEqual({ "news.example.com": "old-secret", "backup.example.com": "new-secret" });
  });

  it("shows the server's field errors next to the fields", async () => {
    const srv = fakeServer();
    const before = srv.settings;
    await renderApp("/settings", srv);

    const providers = section("Providers");
    await providers.getByLabelText("Host").fill("other.example.com");
    await providers.getByLabelText("Port").fill("70000");
    await providers.getByRole("button", { name: "Save" }).click();

    await expect.element(providers.getByText("must be 1 to 65535")).toBeVisible();
    await expect
      .element(providers.getByText("no stored password for this host and user; enter the password"))
      .toBeVisible();
    await expect.element(providers.getByText("Fix the marked fields and save again.")).toBeVisible();
    expect(srv.settings).toBe(before);
  });

  it("moves the default to a new category", async () => {
    const srv = fakeServer();
    await renderApp("/settings", srv);

    const categories = section("Categories");
    await categories.getByRole("button", { name: "Add category" }).click();
    const third = categories.getByRole("group", { name: "Category 3" });
    await third.getByLabelText("Name").fill("movies");
    await third.getByLabelText("Folder").fill("movies");
    await third.getByLabelText("Default").click();
    await categories.getByRole("button", { name: "Save" }).click();

    await expect.element(categories.getByText("Saved.")).toBeVisible();
    expect(srv.settings.categories).toEqual([
      { name: "default", folder: "default", default: false },
      { name: "tv", folder: "tv", default: false },
      { name: "movies", folder: "movies", default: true },
    ]);
  });

  it("regenerates the API key after confirmation", async () => {
    const srv = fakeServer();
    await renderApp("/settings", srv);

    await page.getByRole("button", { name: "Regenerate" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "Regenerate" }).click();

    await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
    expect(srv.settings.api_key).toMatch(/^[0-9a-f]{32}$/);
    expect(srv.settings.api_key).not.toBe("0123456789abcdef0123456789abcdef");
    await expect.element(section("API key").getByRole("textbox")).toHaveValue(srv.settings.api_key);
  });

  it("keeps the dialog open with the error when regenerating fails", async () => {
    const srv = fakeServer();
    const before = srv.settings.api_key;
    await renderApp("/settings", srv);
    overrideApi(http.put("/api/v1/settings", () => HttpResponse.json({ error: "disk full" }, { status: 500 })));

    await page.getByRole("button", { name: "Regenerate" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "Regenerate" }).click();

    await expect.element(page.getByRole("alertdialog").getByText("disk full")).toBeVisible();
    expect(srv.settings.api_key).toBe(before);
  });
});
