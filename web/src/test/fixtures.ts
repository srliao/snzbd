import type { Job, Status } from "@/api/generated/api";

export function job(over: Partial<Job> & Pick<Job, "id" | "name">): Job {
  return {
    category: "movies",
    source: "ui",
    priority: 0,
    state: "queued",
    paused: false,
    size: 1024 ** 3,
    downloaded: 0,
    percent: 0,
    time_left: 0,
    output_name: "",
    output_path: "",
    stale: false,
    added: "2026-12-18T00:00:00Z",
    ...over,
  };
}

export function status(over: Partial<Status> = {}): Status {
  return {
    pause_reasons: [],
    speed: 0,
    idle_reason: "no_work",
    remaining: 0,
    time_left: 0,
    free_space: 500 * 1024 ** 3,
    ...over,
  };
}
