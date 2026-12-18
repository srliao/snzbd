import { useForm } from "react-hook-form";
import type { Settings } from "@/api/generated/api";
import { Input } from "@/shared/ui/input";
import { Field, FormFooter } from "./field";
import { showSaveError, useSaveSettings } from "./queries";

export function CleanupForm({ settings }: { settings: Settings }) {
  const save = useSaveSettings();
  const form = useForm({ defaultValues: { cleanup: settings.cleanup } });
  const { errors, isDirty } = form.formState;

  const onSubmit = form.handleSubmit(async ({ cleanup }) => {
    try {
      const saved = await save.mutateAsync({ ...settings, cleanup });
      form.reset({ cleanup: saved.cleanup });
    } catch (err) {
      showSaveError(err, form.setError);
    }
  });

  return (
    <form onSubmit={onSubmit} aria-label="Cleanup" className="space-y-4">
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" {...form.register("cleanup.arr_delete")} />
        Delete Sonarr and Radarr downloads still in complete/ after the days below
      </label>
      <div className="max-w-40">
        <Field label="Days" error={errors.cleanup?.days?.message}>
          <Input type="number" {...form.register("cleanup.days", { valueAsNumber: true })} />
        </Field>
      </div>
      <FormFooter error={errors.root?.server?.message} saved={save.isSuccess && !isDirty} pending={save.isPending} />
    </form>
  );
}
