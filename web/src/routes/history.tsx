import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute, Link, Navigate, useNavigate } from "@tanstack/react-router";
import * as z from "zod/mini";
import { type HistoryFilter, historyQuery, historyStates } from "@/features/jobs/queries";
import { buttonVariants } from "@/shared/ui/button";
import { HistoryTable } from "./-history/history-table";

const Search = z.object({
  page: z.catch(z.optional(z.int().check(z.positive())), undefined),
  state: z.catch(z.optional(z.enum(historyStates)), undefined),
});

export const Route = createFileRoute("/history")({
  validateSearch: Search,
  loaderDeps: ({ search }): HistoryFilter => ({ page: search.page ?? 1, state: search.state }),
  loader: ({ context: { queryClient }, deps }) => queryClient.ensureQueryData(historyQuery(deps)),
  component: HistoryPage,
});

const stateLabels = { completed: "Completed", failed: "Failed" } as const;

function HistoryPage() {
  const filter = Route.useLoaderDeps();
  const { data } = useSuspenseQuery(historyQuery(filter));
  const navigate = useNavigate({ from: Route.fullPath });
  const pages = Math.max(1, Math.ceil(data.total / data.per_page));
  if (filter.page > pages) {
    return (
      <Navigate
        from={Route.fullPath}
        to="."
        search={{ state: filter.state, page: pages > 1 ? pages : undefined }}
        replace
      />
    );
  }
  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between gap-4">
        <h1 className="text-lg font-semibold">History</h1>
        <select
          aria-label="Show"
          className="h-8 rounded-lg border border-input bg-transparent px-2"
          value={filter.state ?? ""}
          onChange={(e) => {
            const state = historyStates.find((s) => s === e.target.value);
            void navigate({ search: { state } });
          }}
        >
          <option value="">All</option>
          {historyStates.map((s) => (
            <option key={s} value={s}>
              {stateLabels[s]}
            </option>
          ))}
        </select>
      </div>
      <HistoryTable jobs={data.jobs} empty={filter.state ? `No ${filter.state} jobs.` : "No finished jobs yet."} />
      {pages > 1 && (
        <nav aria-label="Pages" className="flex items-center justify-end gap-3 text-sm">
          <Link
            to="."
            search={{ state: filter.state, page: filter.page > 2 ? filter.page - 1 : undefined }}
            disabled={filter.page <= 1}
            className={buttonVariants({ variant: "outline", size: "sm" })}
          >
            Previous
          </Link>
          <span className="tabular-nums">
            Page {filter.page} of {pages}
          </span>
          <Link
            to="."
            search={{ state: filter.state, page: filter.page + 1 }}
            disabled={filter.page >= pages}
            className={buttonVariants({ variant: "outline", size: "sm" })}
          >
            Next
          </Link>
        </nav>
      )}
    </div>
  );
}
