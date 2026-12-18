import { createMemoryHistory } from "@tanstack/react-router";
import type { RequestHandler } from "msw";
import { setupWorker } from "msw/browser";
import { render } from "vitest-browser-react";
import { Providers } from "@/app/providers";
import { createQueryClient } from "@/app/query-client";
import { createAppRouter } from "@/app/router";
import "@/app/index.css";
import { apiHandlers, type FakeServer } from "./handlers/api";

const worker = setupWorker();
const started = worker.start({ quiet: true });

// Renders the whole app at url against srv.
export async function renderApp(url: string, srv: FakeServer) {
  await started;
  worker.resetHandlers(...apiHandlers(srv));
  const queryClient = createQueryClient();
  const router = createAppRouter(queryClient, createMemoryHistory({ initialEntries: [url] }));
  const screen = await render(<Providers queryClient={queryClient} router={router} />);
  return { screen, router };
}

// Puts handlers in front of the fake server's until the next renderApp.
export function overrideApi(...handlers: RequestHandler[]) {
  worker.use(...handlers);
}
