import { useFieldArray, useForm } from "react-hook-form";
import type { Settings } from "@/api/generated/api";
import { Button } from "@/shared/ui/button";
import { Input } from "@/shared/ui/input";
import { Field, FormFooter } from "./field";
import { showSaveError, useSaveSettings } from "./queries";

export function CategoriesForm({ settings }: { settings: Settings }) {
  const save = useSaveSettings();
  const form = useForm({ defaultValues: { categories: settings.categories } });
  const { fields, append, remove } = useFieldArray({ control: form.control, name: "categories" });
  const categories = form.watch("categories");
  const { errors, isDirty } = form.formState;

  const onSubmit = form.handleSubmit(async ({ categories }) => {
    try {
      const saved = await save.mutateAsync({ ...settings, categories });
      form.reset({ categories: saved.categories });
    } catch (err) {
      showSaveError(err, form.setError);
    }
  });

  const makeDefault = (i: number) =>
    categories.forEach((_, j) => {
      form.setValue(`categories.${j}.default`, j === i, { shouldDirty: true });
    });

  return (
    <form onSubmit={onSubmit} aria-label="Categories" className="space-y-4">
      <p className="text-sm text-muted-foreground">
        Each category publishes into its folder under complete/. Uploads from this page and unknown categories use the
        default.
      </p>
      {fields.map((field, i) => {
        const err = errors.categories?.[i];
        return (
          <fieldset key={field.id} className="grid items-end gap-3 sm:grid-cols-[1fr_1fr_auto_auto]">
            <legend className="sr-only">Category {i + 1}</legend>
            <Field label="Name" error={err?.name?.message}>
              <Input {...form.register(`categories.${i}.name`)} />
            </Field>
            <Field label="Folder" error={err?.folder?.message}>
              <Input {...form.register(`categories.${i}.folder`)} />
            </Field>
            <label className="flex h-8 items-center gap-2 text-sm">
              <input
                type="radio"
                name="default-category"
                checked={categories[i]?.default ?? false}
                onChange={() => makeDefault(i)}
              />
              Default
            </label>
            <Button variant="ghost" size="sm" onClick={() => remove(i)}>
              Remove category {i + 1}
            </Button>
          </fieldset>
        );
      })}
      {errors.categories?.message && <p className="text-xs text-destructive">{errors.categories.message}</p>}
      <Button variant="outline" onClick={() => append({ name: "", folder: "", default: fields.length === 0 })}>
        Add category
      </Button>
      <FormFooter error={errors.root?.server?.message} saved={save.isSuccess && !isDirty} pending={save.isPending} />
    </form>
  );
}
