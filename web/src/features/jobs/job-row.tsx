import { useState } from "react";
import type { Job } from "@/api/generated/api";
import { formatBytes } from "@/shared/format/bytes";
import { formatDuration } from "@/shared/format/duration";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/shared/ui/alert-dialog";
import { Button } from "@/shared/ui/button";
import { TableCell, TableRow } from "@/shared/ui/table";
import { useDeleteJob } from "./queries";
import { reasonText } from "./rules";
import { StateBadge } from "./state-badge";

export function JobRow({ job }: { job: Job }) {
  return (
    <TableRow>
      <TableCell className="max-w-md">
        <div className="truncate font-medium" title={job.name}>
          {job.name}
        </div>
        <div className="text-xs text-muted-foreground">
          {job.category}
          {job.stale && " · past the cleanup days"}
        </div>
      </TableCell>
      <TableCell>
        <StateBadge job={job} />
        {job.reason && <div className="mt-1 text-xs text-destructive">{reasonText(job.reason)}</div>}
      </TableCell>
      <TableCell className="w-40">
        <div
          role="progressbar"
          aria-label={`${job.name} progress`}
          aria-valuenow={job.percent}
          aria-valuemin={0}
          aria-valuemax={100}
          className="h-1.5 rounded-full bg-muted"
        >
          <div className="h-full rounded-full bg-primary" style={{ width: `${job.percent}%` }} />
        </div>
        <div className="mt-1 text-xs text-muted-foreground tabular-nums">{job.percent.toFixed(1)}%</div>
      </TableCell>
      <TableCell className="tabular-nums">
        {formatBytes(job.downloaded)} / {formatBytes(job.size)}
      </TableCell>
      <TableCell className="tabular-nums">{formatDuration(job.time_left)}</TableCell>
      <TableCell className="text-right">
        <DeleteButton job={job} />
      </TableCell>
    </TableRow>
  );
}

function DeleteButton({ job }: { job: Job }) {
  const del = useDeleteJob();
  const [open, setOpen] = useState(false);
  return (
    <AlertDialog open={open} onOpenChange={setOpen}>
      <AlertDialogTrigger render={<Button variant="ghost" size="sm" />}>Delete</AlertDialogTrigger>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Delete {job.name}?</AlertDialogTitle>
          <AlertDialogDescription>
            Its download or post-processing stops and its incomplete files are removed.
          </AlertDialogDescription>
          {del.error && <p className="text-sm text-destructive">{del.error.message}</p>}
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>Cancel</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            onClick={() => del.mutate(job.id, { onSuccess: () => setOpen(false) })}
          >
            Delete
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
