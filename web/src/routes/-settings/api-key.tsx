import { useState } from "react";
import type { Settings } from "@/api/generated/api";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/shared/ui/alert-dialog";
import { Button } from "@/shared/ui/button";
import { Input } from "@/shared/ui/input";
import { useSaveSettings } from "./queries";

// 32 hex characters, the shape of a SABnzbd key. crypto.randomUUID exists
// only in secure contexts, and users reach snzbd over plain http on the LAN.
function newKey() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
}

export function ApiKey({ settings }: { settings: Settings }) {
  const save = useSaveSettings();
  const [open, setOpen] = useState(false);
  return (
    <div className="space-y-2">
      <p className="text-sm text-muted-foreground">
        Sonarr and Radarr send this key to the SABnzbd API at /api. Paste it into their download client settings.
      </p>
      <div className="flex gap-2">
        <Input
          readOnly
          aria-label="API key"
          value={settings.api_key}
          className="max-w-sm font-mono"
          onFocus={(e) => e.target.select()}
        />
        <AlertDialog open={open} onOpenChange={setOpen}>
          <AlertDialogTrigger render={<Button variant="outline" />}>Regenerate</AlertDialogTrigger>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>Regenerate the API key?</AlertDialogTitle>
              <AlertDialogDescription>
                Sonarr and Radarr are refused until you paste the new key into them.
              </AlertDialogDescription>
              {save.error && <p className="text-sm text-destructive">{save.error.message}</p>}
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>Cancel</AlertDialogCancel>
              <AlertDialogAction
                onClick={() => save.mutate({ ...settings, api_key: newKey() }, { onSuccess: () => setOpen(false) })}
              >
                Regenerate
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </div>
    </div>
  );
}
