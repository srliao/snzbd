import { queryOptions, useMutation, useQueryClient } from "@tanstack/react-query";
import type { FieldValues, Path, UseFormSetError } from "react-hook-form";
import { ApiError } from "@/api/fetch";
import { getSettings, putSettings, type Settings } from "@/api/generated/api";
import { statusKey } from "@/features/jobs/queries";

export const settingsKey = ["settings"] as const;

export const settingsQuery = queryOptions({
  queryKey: settingsKey,
  queryFn: ({ signal }) => getSettings({ signal }),
});

export function useSaveSettings() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (s: Settings) => putSettings(s),
    onSuccess: (saved) => qc.setQueryData(settingsKey, saved),
    onSettled: () =>
      Promise.all([qc.invalidateQueries({ queryKey: settingsKey }), qc.invalidateQueries({ queryKey: statusKey })]),
  });
}

// Puts the server's per-field errors on the form. Each form's values are
// keyed like Settings, so "providers[0].port" names the field
// "providers.0.port".
export function showSaveError<T extends FieldValues>(err: unknown, setError: UseFormSetError<T>) {
  const fields = err instanceof ApiError ? err.fields : [];
  for (const f of fields) {
    setError(f.field.replaceAll(/\[(\d+)\]/g, ".$1") as Path<T>, { message: f.message });
  }
  const message = err instanceof Error ? err.message : String(err);
  setError("root.server", { message: fields.length > 0 ? "Fix the marked fields and save again." : message });
}
