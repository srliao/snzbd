import { HttpResponse, http } from "msw";
import type { AddResult, Job, JobList, Settings, Status } from "@/api/generated/api";
import { job, settings, status } from "../fixtures";

export type FakeServer = {
  jobs: Job[];
  status: Status;
  settings: Settings;
  // The real passwords behind the "[redacted]" mask, by host.
  passwords: Record<string, string>;
  requests: { method: string; path: string }[];
};

export function fakeServer(init: Partial<FakeServer> = {}): FakeServer {
  return { jobs: [], status: status(), settings: settings(), passwords: {}, requests: [], ...init };
}

const mask = "[redacted]";
const finalStates: string[] = ["completed", "failed"];

// The server's rules that the settings page relies on: a masked password
// keeps the stored one for the same host, and invalid fields come back as 422.
function putSettings(srv: FakeServer, next: Settings) {
  const fields: { field: string; message: string }[] = [];
  next.providers.forEach((p, i) => {
    if (p.port < 1 || p.port > 65535 || Number.isNaN(p.port)) {
      fields.push({ field: `providers[${i}].port`, message: "must be 1 to 65535" });
    }
    if (p.password === mask && !srv.settings.providers.some((s) => s.host === p.host && s.password === mask)) {
      fields.push({
        field: `providers[${i}].password`,
        message: "no stored password for this host and user; enter the password",
      });
    }
  });
  if (next.categories.filter((c) => c.default).length !== 1) {
    fields.push({ field: "categories", message: "need exactly one default category" });
  }
  if (fields.length > 0) {
    const error = `invalid settings: ${fields.map((f) => `${f.field}: ${f.message}`).join("; ")}`;
    return HttpResponse.json({ error, fields }, { status: 422 });
  }
  for (const p of next.providers) {
    if (p.password !== mask && p.password !== "") srv.passwords[p.host] = p.password;
  }
  srv.settings = {
    ...next,
    providers: next.providers.map((p) => ({ ...p, password: p.password === "" ? "" : mask })),
  };
  return HttpResponse.json<Settings>(srv.settings);
}

// Handlers for the native API over an in-memory server, recording each request.
export function apiHandlers(srv: FakeServer) {
  const seen = ({ request }: { request: Request }) => {
    srv.requests.push({ method: request.method, path: new URL(request.url).pathname });
  };
  return [
    http.get("/api/v1/jobs", (info) => {
      seen(info);
      const q = new URL(info.request.url).searchParams;
      const final = q.get("final") === "true";
      const state = q.get("state");
      const page = Number(q.get("page") ?? 1);
      const perPage = Number(q.get("per_page") ?? 50);
      const matching = srv.jobs.filter(
        (j) => finalStates.includes(j.state) === final && (state === null || j.state === state),
      );
      const jobs = matching.slice((page - 1) * perPage, page * perPage);
      return HttpResponse.json<JobList>({ jobs, total: matching.length, page, per_page: perPage });
    }),
    http.post("/api/v1/jobs", async (info) => {
      seen(info);
      const nzb = (await info.request.formData()).get("nzb");
      if (!(nzb instanceof File) || !nzb.name.endsWith(".nzb")) {
        return HttpResponse.json({ error: "invalid nzb: not an NZB file" }, { status: 400 });
      }
      const name = nzb.name.replace(/\.nzb$/, "");
      const existing = srv.jobs.find((j) => j.name === name);
      if (existing) return HttpResponse.json<AddResult>({ id: existing.id, existed: true });
      const id = `job-${srv.jobs.length + 1}`;
      srv.jobs.push(job({ id, name }));
      return HttpResponse.json<AddResult>({ id, existed: false }, { status: 201 });
    }),
    http.delete("/api/v1/jobs/:id", (info) => {
      seen(info);
      srv.jobs = srv.jobs.filter((j) => j.id !== info.params.id);
      return new HttpResponse(null, { status: 204 });
    }),
    http.get("/api/v1/status", (info) => {
      seen(info);
      return HttpResponse.json<Status>(srv.status);
    }),
    http.get("/api/v1/settings", (info) => {
      seen(info);
      return HttpResponse.json<Settings>(srv.settings);
    }),
    http.put("/api/v1/settings", async (info) => {
      seen(info);
      return putSettings(srv, (await info.request.json()) as Settings);
    }),
    http.post("/api/v1/pause", (info) => {
      seen(info);
      srv.status = { ...srv.status, pause_reasons: ["user", ...srv.status.pause_reasons] };
      return new HttpResponse(null, { status: 204 });
    }),
    http.post("/api/v1/resume", (info) => {
      seen(info);
      srv.status = { ...srv.status, pause_reasons: srv.status.pause_reasons.filter((r) => r !== "user") };
      return new HttpResponse(null, { status: 204 });
    }),
  ];
}
