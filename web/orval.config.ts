import { defineConfig } from "orval";

export default defineConfig({
  api: {
    input: "../internal/httpapi/openapi.yaml",
    output: {
      target: "src/api/generated/api.ts",
      client: "fetch",
      override: {
        mutator: { path: "src/api/fetch.ts", name: "apiFetch" },
        fetch: { includeHttpResponseReturnType: false },
      },
    },
  },
});
