import { queryOptions, useMutation, useQueryClient } from "@tanstack/react-query";
import { addJob, deleteJob, getStatus, listJobs, pause, resume } from "@/api/generated/api";

export const jobKeys = {
  all: ["jobs"] as const,
  lists: () => [...jobKeys.all, "list"] as const,
  list: (filter: { final: boolean }) => [...jobKeys.lists(), filter] as const,
};

export const statusKey = ["status"] as const;

export const queueQuery = queryOptions({
  queryKey: jobKeys.list({ final: false }),
  queryFn: ({ signal }) => listJobs({ final: false, per_page: 500 }, { signal }),
});

export const statusQuery = queryOptions({
  queryKey: statusKey,
  queryFn: ({ signal }) => getStatus({ signal }),
});

export function useAddJob() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (nzb: File) => addJob({ nzb }),
    onSettled: () =>
      Promise.all([qc.invalidateQueries({ queryKey: jobKeys.lists() }), qc.invalidateQueries({ queryKey: statusKey })]),
  });
}

export function useDeleteJob() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => deleteJob(id),
    onSettled: () => qc.invalidateQueries({ queryKey: jobKeys.all }),
  });
}

export function useSetPaused() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (paused: boolean) => (paused ? pause() : resume()),
    onSettled: () =>
      Promise.all([qc.invalidateQueries({ queryKey: statusKey }), qc.invalidateQueries({ queryKey: jobKeys.lists() })]),
  });
}
