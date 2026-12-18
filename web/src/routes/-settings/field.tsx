import type { ReactNode } from "react";
import { Button } from "@/shared/ui/button";
import { Label } from "@/shared/ui/label";

export function Field({ label, error, children }: { label: string; error?: string | undefined; children: ReactNode }) {
  return (
    <div className="space-y-1">
      <Label className="flex-col items-start gap-1">
        <span>{label}</span>
        {children}
      </Label>
      {error && <p className="text-xs text-destructive">{error}</p>}
    </div>
  );
}

export function FormFooter({
  error,
  saved,
  pending,
}: {
  error?: string | undefined;
  saved: boolean;
  pending: boolean;
}) {
  return (
    <div className="flex items-center gap-3">
      <Button type="submit" disabled={pending}>
        Save
      </Button>
      {error ? (
        <p className="text-sm text-destructive">{error}</p>
      ) : (
        saved && <p className="text-sm text-muted-foreground">Saved.</p>
      )}
    </div>
  );
}
