import * as z from "zod/mini";
import { config } from "@/shared/config/config";

const FieldErrorBody = z.object({ field: z.string(), message: z.string() });
const ErrorBody = z.object({ error: z.string(), fields: z.optional(z.array(FieldErrorBody)) });

export type FieldError = z.infer<typeof FieldErrorBody>;

export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
    readonly fields: FieldError[] = [],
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
    throw apiError(res, text);
  }
  return JSON.parse(text || "null");
}

function apiError(res: Response, text: string): ApiError {
  try {
    const body = ErrorBody.safeParse(JSON.parse(text));
    if (body.success) return new ApiError(res.status, body.data.error, body.data.fields);
  } catch {}
  return new ApiError(res.status, `${res.status} ${res.statusText}`.trim());
}
