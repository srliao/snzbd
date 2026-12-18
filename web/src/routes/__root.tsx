import { type QueryClient, useQuery } from "@tanstack/react-query";
import { createRootRouteWithContext, Link, Outlet } from "@tanstack/react-router";
import { statusQuery, useSetPaused } from "@/features/jobs/queries";
import { pauseReasonText } from "@/features/jobs/rules";
import { Button } from "@/shared/ui/button";

export const Route = createRootRouteWithContext<{ queryClient: QueryClient }>()({
  component: Shell,
  notFoundComponent: NotFound,
});

function Shell() {
  return (
    <div className="min-h-screen">
      <header className="border-b">
        <div className="mx-auto flex max-w-6xl items-center gap-6 px-4 py-3">
          <Link to="/" className="font-semibold">
            snzbd
          </Link>
          <nav className="flex gap-4 text-sm">
            <Link
              to="/"
              activeOptions={{ exact: true }}
              className="text-muted-foreground data-[status=active]:text-foreground"
            >
              Queue
            </Link>
            <Link to="/history" className="text-muted-foreground data-[status=active]:text-foreground">
              History
            </Link>
            <Link to="/settings" className="text-muted-foreground data-[status=active]:text-foreground">
              Settings
            </Link>
          </nav>
          <div className="ml-auto">
            <PauseToggle />
          </div>
        </div>
      </header>
      <main className="mx-auto max-w-6xl px-4 py-6">
        <Outlet />
      </main>
    </div>
  );
}

function PauseToggle() {
  const status = useQuery(statusQuery);
  const setPaused = useSetPaused();
  const reasons = status.data?.pause_reasons ?? [];
  const userPaused = reasons.includes("user");
  const others = reasons.filter((r) => r !== "user");
  return (
    <div className="flex items-center gap-3">
      {others.length > 0 && <span className="text-sm text-amber-700">{others.map(pauseReasonText).join(", ")}</span>}
      <Button
        variant={userPaused ? "default" : "outline"}
        disabled={!status.data || setPaused.isPending}
        onClick={() => setPaused.mutate(!userPaused)}
      >
        {userPaused ? "Resume all" : "Pause all"}
      </Button>
    </div>
  );
}

function NotFound() {
  return (
    <div className="space-y-2">
      <p>This page does not exist.</p>
      <Link to="/" className="underline">
        Back to the queue
      </Link>
    </div>
  );
}
