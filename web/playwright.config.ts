import { defineConfig } from "@playwright/test";

// Each test starts its own snzbd and fakenntp (e2e/fixtures.ts), so the
// specs need only the built binaries in SNZBD_E2E_BIN; `just e2e-web`
// builds them.
export default defineConfig({
  testDir: "e2e",
  workers: 2,
  timeout: 90_000,
  expect: { timeout: 30_000 },
  reporter: [["list"]],
  use: {
    browserName: "chromium",
    viewport: { width: 1280, height: 800 },
    trace: "retain-on-failure",
  },
});
