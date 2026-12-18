import * as z from "zod/mini";
import { config } from "@/shared/config/config";

const ErrorBody = z.object({ error: z.string() });

export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
    this.name = "ApiError";
  }
}

// Orval's mutator. The server is generated from the same openapi.yaml and
// ships in the same binary, so success bodies are trusted as typed. Error
// bodies may come from a proxy in front of it, so they are parsed.
export async function apiFetch<T>(url: string, init: RequestInit): Promise<T> {
  const res = await fetch(`${config.apiBase}${url}`, init);
  const text = await res.text();
  if (!res.ok) {
    throw new ApiError(res.status, errorMessage(res, text));
  }
  return JSON.parse(text || "null");
}

function errorMessage(res: Response, text: string): string {
  try {
    const body = ErrorBody.safeParse(JSON.parse(text));
    if (body.success) return body.data.error;
  } catch {}
  return `${res.status} ${res.statusText}`.trim();
}
