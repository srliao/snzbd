import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { ApiKey } from "./-settings/api-key";
import { CategoriesForm } from "./-settings/categories-form";
import { CleanupForm } from "./-settings/cleanup-form";
import { ProvidersForm } from "./-settings/providers-form";
import { settingsQuery } from "./-settings/queries";

export const Route = createFileRoute("/settings")({
  loader: ({ context: { queryClient } }) => queryClient.ensureQueryData(settingsQuery),
  component: SettingsPage,
});

function SettingsPage() {
  const { data: settings } = useSuspenseQuery(settingsQuery);
  return (
    <div className="space-y-6">
      <h1 className="text-lg font-semibold">Settings</h1>
      <Section title="Providers">
        <ProvidersForm settings={settings} />
      </Section>
      <Section title="Categories">
        <CategoriesForm settings={settings} />
      </Section>
      <Section title="Cleanup">
        <CleanupForm settings={settings} />
      </Section>
      <Section title="API key">
        <ApiKey settings={settings} />
      </Section>
    </div>
  );
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section aria-label={title} className="space-y-3 rounded-xl border p-4">
      <h2 className="font-medium">{title}</h2>
      {children}
    </section>
  );
}
