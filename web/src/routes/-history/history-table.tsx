import type { Job } from "@/api/generated/api";
import { reasonText } from "@/features/jobs/rules";
import { StateBadge } from "@/features/jobs/state-badge";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/shared/ui/table";

export function HistoryTable({ jobs, empty }: { jobs: Job[]; empty: string }) {
  if (jobs.length === 0) {
    return <p className="text-sm text-muted-foreground">{empty}</p>;
  }
  return (
    <Table aria-label="History">
      <TableHeader>
        <TableRow>
          <TableHead>Name</TableHead>
          <TableHead>State</TableHead>
          <TableHead>Finished</TableHead>
          <TableHead>Location</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {jobs.map((job) => (
          <TableRow key={job.id}>
            <TableCell className="max-w-md">
              <div className="truncate font-medium" title={job.name}>
                {job.name}
              </div>
              <div className="text-xs text-muted-foreground">{job.category}</div>
            </TableCell>
            <TableCell>
              <StateBadge job={job} />
              {job.reason && <div className="mt-1 text-xs text-destructive">{reasonText(job.reason)}</div>}
            </TableCell>
            <TableCell className="text-sm tabular-nums">
              {job.finished && new Date(job.finished).toLocaleString()}
            </TableCell>
            <TableCell className="max-w-xs truncate font-mono text-xs" title={job.output_path}>
              {job.output_path}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
