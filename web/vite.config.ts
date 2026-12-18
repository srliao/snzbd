import tailwindcss from "@tailwindcss/vite";
import { tanstackRouter } from "@tanstack/router-plugin/vite";
import react from "@vitejs/plugin-react";
import { playwright } from "@vitest/browser-playwright";
import { msw } from "msw/vite";
import { defineConfig } from "vitest/config";

export default defineConfig({
  plugins: [tanstackRouter(), react(), tailwindcss(), Boolean(process.env.VITEST) && msw({ mode: "worker-only" })],
  resolve: { tsconfigPaths: true },
  server: { proxy: { "/api": "http://127.0.0.1:8080" } },
  // Pre-bundled up front, so a dependency first seen mid-run does not reload the browser tests.
  optimizeDeps: {
    include: [
      "react",
      "react-dom/client",
      "react/jsx-dev-runtime",
      "@tanstack/react-query",
      "@tanstack/react-router",
      "@base-ui/react/alert-dialog",
      "@base-ui/react/button",
      "@base-ui/react/merge-props",
      "@base-ui/react/use-render",
      "class-variance-authority",
      "clsx",
      "tailwind-merge",
      "zod/mini",
      "react-hook-form",
      "msw",
      "msw/browser",
      "vitest-browser-react",
    ],
  },
  test: {
    include: ["src/**/*.test.{ts,tsx}"],
    browser: {
      enabled: true,
      headless: true,
      provider: playwright(),
      instances: [{ browser: "chromium" }],
    },
  },
});
