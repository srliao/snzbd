import { HttpResponse, http } from "msw";
import type { AddResult, Job, JobList, Status } from "@/api/generated/api";
import { job, status } from "../fixtures";

export type FakeServer = {
  jobs: Job[];
  status: Status;
  requests: { method: string; path: string }[];
};

export function fakeServer(init: Partial<FakeServer> = {}): FakeServer {
  return { jobs: [], status: status(), requests: [], ...init };
}

// Handlers for the native API over an in-memory server, recording each request.
export function apiHandlers(srv: FakeServer) {
  const seen = ({ request }: { request: Request }) => {
    srv.requests.push({ method: request.method, path: new URL(request.url).pathname });
  };
  return [
    http.get("/api/v1/jobs", (info) => {
      seen(info);
      return HttpResponse.json<JobList>({ jobs: srv.jobs, total: srv.jobs.length, page: 1, per_page: 500 });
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
