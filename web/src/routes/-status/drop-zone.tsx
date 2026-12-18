import { type DragEvent, useRef, useState } from "react";
import { useAddJob } from "@/features/jobs/queries";
import { Button } from "@/shared/ui/button";
import { cn } from "@/shared/ui/utils";

type Outcome = { name: string } & ({ kind: "added" } | { kind: "existed" } | { kind: "failed"; error: string });

function describe(o: Outcome): string {
  switch (o.kind) {
    case "added":
      return "added to the queue";
    case "existed":
      return "already in the queue or complete";
    case "failed":
      return o.error;
  }
}

export function DropZone() {
  const add = useAddJob();
  const input = useRef<HTMLInputElement>(null);
  const [dragging, setDragging] = useState(false);
  const [outcomes, setOutcomes] = useState<Outcome[]>([]);

  async function upload(files: FileList | null) {
    if (!files) return;
    const next: Outcome[] = [];
    for (const file of files) {
      try {
        const res = await add.mutateAsync(file);
        next.push({ name: file.name, kind: res.existed ? "existed" : "added" });
      } catch (err) {
        next.push({ name: file.name, kind: "failed", error: err instanceof Error ? err.message : String(err) });
      }
    }
    setOutcomes(next);
  }

  function onDrop(e: DragEvent) {
    e.preventDefault();
    setDragging(false);
    void upload(e.dataTransfer.files);
  }

  return (
    <section
      aria-label="Add NZB"
      onDragOver={(e) => {
        e.preventDefault();
        setDragging(true);
      }}
      onDragLeave={() => setDragging(false)}
      onDrop={onDrop}
      className={cn(
        "rounded-xl border-2 border-dashed p-6 text-center text-sm text-muted-foreground",
        dragging && "border-primary bg-muted",
      )}
    >
      <p>
        Drop NZB files here or{" "}
        <Button variant="link" className="h-auto p-0" disabled={add.isPending} onClick={() => input.current?.click()}>
          choose files
        </Button>
      </p>
      <input
        ref={input}
        type="file"
        accept=".nzb,application/x-nzb"
        multiple
        hidden
        aria-label="NZB files"
        onChange={(e) => {
          void upload(e.target.files);
          e.target.value = "";
        }}
      />
      {add.isPending && <p className="mt-2">Uploading…</p>}
      {outcomes.length > 0 && (
        <ul className="mt-2 space-y-1">
          {outcomes.map((o) => (
            <li key={o.name} className={cn(o.kind === "failed" && "text-destructive")}>
              {o.name}: {describe(o)}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
