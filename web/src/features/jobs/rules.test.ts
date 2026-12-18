import { describe, expect, it } from "vitest";
import { IdleReason, JobReason, JobState, PauseReason } from "@/api/generated/api";
import { idleReasonText, jobStatus, pauseReasonText, reasonText } from "./rules";

const working = ["downloading", "verifying", "repairing", "extracting", "moving"] as const;

describe("jobStatus", () => {
  it.each(Object.values(JobState))("labels %s with a label no other state has", (state) => {
    const { label } = jobStatus({ state, paused: false });
    const others = Object.values(JobState)
      .filter((s) => s !== state)
      .map((s) => jobStatus({ state: s, paused: false }).label);
    expect(label).not.toBe("");
    expect(others).not.toContain(label);
  });

  it.each(working)("shows %s as active", (state) => {
    expect(jobStatus({ state, paused: false }).tone).toBe("active");
  });

  it("shows completed as success and failed as danger", () => {
    expect(jobStatus({ state: "completed", paused: false }).tone).toBe("success");
    expect(jobStatus({ state: "failed", paused: false }).tone).toBe("danger");
  });

  it("shows a job held by a queue pause as paused, whatever its state", () => {
    expect(jobStatus({ state: "queued", paused: true })).toEqual({ label: "Paused", tone: "warning" });
  });
});

function expectDistinctTexts(texts: string[]) {
  expect(texts.every((t) => t !== "")).toBe(true);
  expect(new Set(texts).size).toBe(texts.length);
}

it("gives every failure reason its own text", () => {
  expectDistinctTexts(Object.values(JobReason).map(reasonText));
});

it("gives every pause reason its own text", () => {
  expectDistinctTexts(Object.values(PauseReason).map(pauseReasonText));
});

it("gives every idle reason its own text", () => {
  expectDistinctTexts(Object.values(IdleReason).map(idleReasonText));
});
