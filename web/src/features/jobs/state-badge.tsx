import type { Job } from "@/api/generated/api";
import { Badge } from "@/shared/ui/badge";
import { jobStatus, type Tone } from "./rules";

const toneClass = {
  neutral: "bg-secondary text-secondary-foreground",
  active: "bg-sky-600/10 text-sky-700",
  success: "bg-emerald-600/10 text-emerald-700",
  warning: "bg-amber-500/15 text-amber-700",
  danger: "bg-destructive/10 text-destructive",
} as const satisfies Record<Tone, string>;

export function StateBadge({ job }: { job: Pick<Job, "state" | "paused"> }) {
  const { label, tone } = jobStatus(job);
  return <Badge className={toneClass[tone]}>{label}</Badge>;
}
