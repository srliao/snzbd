import { useFieldArray, useForm } from "react-hook-form";
import type { Provider, Settings } from "@/api/generated/api";
import { Button } from "@/shared/ui/button";
import { Input } from "@/shared/ui/input";
import { Field, FormFooter } from "./field";
import { showSaveError, useSaveSettings } from "./queries";

const newProvider: Provider = {
  host: "",
  port: 563,
  user: "",
  password: "",
  connections: 8,
  group: 0,
  pipeline_depth: 4,
};

const num = { valueAsNumber: true } as const;

export function ProvidersForm({ settings }: { settings: Settings }) {
  const save = useSaveSettings();
  const form = useForm({ defaultValues: { providers: settings.providers } });
  const { fields, append, remove } = useFieldArray({ control: form.control, name: "providers" });
  const { errors, isDirty } = form.formState;

  const onSubmit = form.handleSubmit(async ({ providers }) => {
    try {
      const saved = await save.mutateAsync({ ...settings, providers });
      form.reset({ providers: saved.providers });
    } catch (err) {
      showSaveError(err, form.setError);
    }
  });

  return (
    <form onSubmit={onSubmit} aria-label="Providers" className="space-y-4">
      <p className="text-sm text-muted-foreground">Saving changed providers reconnects every provider.</p>
      {fields.length === 0 && <p className="text-sm">No providers yet. Nothing downloads until you add one.</p>}
      {fields.map((field, i) => {
        const err = errors.providers?.[i];
        return (
          <fieldset key={field.id} className="grid gap-3 rounded-lg border p-3 sm:grid-cols-4">
            <legend className="px-1 text-sm font-medium">Provider {i + 1}</legend>
            <div className="sm:col-span-3">
              <Field label="Host" error={err?.host?.message}>
                <Input {...form.register(`providers.${i}.host`)} />
              </Field>
            </div>
            <Field label="Port" error={err?.port?.message}>
              <Input type="number" {...form.register(`providers.${i}.port`, num)} />
            </Field>
            <div className="sm:col-span-2">
              <Field label="User" error={err?.user?.message}>
                <Input autoComplete="off" {...form.register(`providers.${i}.user`)} />
              </Field>
            </div>
            <div className="sm:col-span-2">
              <Field label="Password" error={err?.password?.message}>
                <Input type="password" autoComplete="new-password" {...form.register(`providers.${i}.password`)} />
              </Field>
            </div>
            <Field label="Connections" error={err?.connections?.message}>
              <Input type="number" {...form.register(`providers.${i}.connections`, num)} />
            </Field>
            <Field label="Group" error={err?.group?.message}>
              <Input type="number" {...form.register(`providers.${i}.group`, num)} />
            </Field>
            <Field label="Pipeline depth" error={err?.pipeline_depth?.message}>
              <Input type="number" {...form.register(`providers.${i}.pipeline_depth`, num)} />
            </Field>
            <div className="flex items-end justify-end">
              <Button variant="ghost" size="sm" onClick={() => remove(i)}>
                Remove provider {i + 1}
              </Button>
            </div>
          </fieldset>
        );
      })}
      <Button variant="outline" onClick={() => append(newProvider)}>
        Add provider
      </Button>
      <FormFooter error={errors.root?.server?.message} saved={save.isSuccess && !isDirty} pending={save.isPending} />
    </form>
  );
}
