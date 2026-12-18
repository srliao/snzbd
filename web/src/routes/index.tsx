import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import { queueQuery, statusQuery } from "@/features/jobs/queries";
import { DropZone } from "./-status/drop-zone";
import { QueueTable } from "./-status/queue-table";
import { StatsPanel } from "./-status/stats-panel";

const pollMs = 2000;

export const Route = createFileRoute("/")({
  loader: ({ context: { queryClient } }) =>
    Promise.all([queryClient.ensureQueryData(queueQuery), queryClient.ensureQueryData(statusQuery)]),
  component: StatusPage,
});

function StatusPage() {
  const queue = useSuspenseQuery({ ...queueQuery, refetchInterval: pollMs });
  const status = useSuspenseQuery({ ...statusQuery, refetchInterval: pollMs });
  return (
    <div className="space-y-6">
      <StatsPanel status={status.data} />
      <DropZone />
      <QueueTable jobs={queue.data.jobs} />
    </div>
  );
}
