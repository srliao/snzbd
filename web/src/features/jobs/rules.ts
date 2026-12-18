import type { IdleReason, Job, JobReason, JobState, PauseReason } from "@/api/generated/api";

export type Tone = "neutral" | "active" | "success" | "warning" | "danger";

export type JobStatus = { label: string; tone: Tone };

const states = {
  queued: { label: "Queued", tone: "neutral" },
  downloading: { label: "Downloading", tone: "active" },
  downloaded: { label: "Waiting to process", tone: "neutral" },
  verifying: { label: "Verifying", tone: "active" },
  repairing: { label: "Repairing", tone: "active" },
  extracting: { label: "Extracting", tone: "active" },
  moving: { label: "Moving", tone: "active" },
  completed: { label: "Completed", tone: "success" },
  failed: { label: "Failed", tone: "danger" },
  deleted: { label: "Deleted", tone: "neutral" },
} as const satisfies Record<JobState, JobStatus>;

const paused: JobStatus = { label: "Paused", tone: "warning" };

export function jobStatus(job: Pick<Job, "state" | "paused">): JobStatus {
  return job.paused ? paused : states[job.state];
}

const reasons = {
  missing_articles: "Too many articles are missing to repair",
  encrypted: "The archive is encrypted",
  unsafe_entry: "The archive holds a path outside its folder",
  repair_failed: "par2 repair failed",
  tool_failed: "An unpack tool failed",
  publish_failed: "Could not move the files to complete/",
} as const satisfies Record<JobReason, string>;

export function reasonText(reason: JobReason): string {
  return reasons[reason];
}

const pauseReasons = {
  user: "Paused",
  disk_full: "Disk full",
  storage_error: "Storage error",
  no_provider: "No usable provider",
} as const satisfies Record<PauseReason, string>;

export function pauseReasonText(reason: PauseReason): string {
  return pauseReasons[reason];
}

const idleReasons = {
  no_work: "Nothing to download",
  paused: "Paused",
  provider_backoff: "Providers are backing off",
  backfill: "Fetching missing articles from backup providers",
  buffer_wait: "Waiting on disk writes",
  conns_saturated: "Every connection is busy",
} as const satisfies Record<IdleReason, string>;

export function idleReasonText(reason: IdleReason): string {
  return idleReasons[reason];
}
