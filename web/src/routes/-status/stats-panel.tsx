import type { Status } from "@/api/generated/api";
import { idleReasonText, pauseReasonText } from "@/features/jobs/rules";
import { formatBytes } from "@/shared/format/bytes";
import { formatDuration } from "@/shared/format/duration";
import { formatSpeed } from "@/shared/format/speed";

export function StatsPanel({ status }: { status: Status }) {
  const why =
    status.pause_reasons.length > 0
      ? status.pause_reasons.map(pauseReasonText).join(", ")
      : idleReasonText(status.idle_reason);
  return (
    <dl aria-label="Stats" className="grid grid-cols-2 gap-4 rounded-xl border p-4 sm:grid-cols-5">
      <Stat label="Speed" value={formatSpeed(status.speed)} />
      <Stat label="Remaining" value={formatBytes(status.remaining)} />
      <Stat label="Time left" value={formatDuration(status.time_left)} />
      <Stat label="Free space" value={formatBytes(status.free_space)} />
      <Stat label="State" value={why} />
    </dl>
  );
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="font-medium tabular-nums">{value}</dd>
    </div>
  );
}
