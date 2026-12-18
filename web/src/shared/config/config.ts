import * as z from "zod/mini";

const Env = z.object({
  VITE_API_BASE: z._default(z.string(), ""),
});

const env = Env.parse(import.meta.env);

export const config = { apiBase: env.VITE_API_BASE };
