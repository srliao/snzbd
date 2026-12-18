import type { Job } from "@/api/generated/api";
import { JobRow } from "@/features/jobs/job-row";
import { Table, TableBody, TableHead, TableHeader, TableRow } from "@/shared/ui/table";

export function QueueTable({ jobs }: { jobs: Job[] }) {
  if (jobs.length === 0) {
    return <p className="text-sm text-muted-foreground">The queue is empty.</p>;
  }
  return (
    <Table aria-label="Queue">
      <TableHeader>
        <TableRow>
          <TableHead>Name</TableHead>
          <TableHead>State</TableHead>
          <TableHead>Progress</TableHead>
          <TableHead>Size</TableHead>
          <TableHead>Time left</TableHead>
          <TableHead />
        </TableRow>
      </TableHeader>
      <TableBody>
        {jobs.map((job) => (
          <JobRow key={job.id} job={job} />
        ))}
      </TableBody>
    </Table>
  );
}
