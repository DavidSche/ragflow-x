import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  elapsedSeconds,
  enqueueSync,
  fetchRunningSync,
  formatElapsed,
  formatSince,
  runningSyncOf,
  type JobRow,
} from "./document-sync";

const mocks = vi.hoisted(() => ({ apiGet: vi.fn(), apiPost: vi.fn() }));

vi.mock("@/lib/api", () => ({
  api: { get: mocks.apiGet, post: mocks.apiPost },
}));

function job(overrides: Partial<JobRow> = {}): JobRow {
  return {
    id: "job-1",
    kind: "document_sync",
    status: "running",
    started_at: "2026-12-14T12:00:00Z",
    created_at: "2026-12-14T11:59:00Z",
    ...overrides,
  };
}

beforeEach(() => {
  mocks.apiGet.mockReset();
  mocks.apiPost.mockReset();
});

describe("runningSyncOf", () => {
  it("anchors the pass at the claim, not at the enqueue", () => {
    // The row was enqueued a minute before a worker claimed it. Reporting the
    // enqueue time would add that minute to the age of work that had not begun.
    expect(runningSyncOf([job()])).toEqual({ since: "2026-12-14T12:00:00Z" });
  });

  it("falls back to the enqueue time for a row claimed before migration 214", () => {
    expect(runningSyncOf([job({ started_at: null })])).toEqual({ since: "2026-12-14T11:59:00Z" });
  });

  it("reports nothing when no pass is running", () => {
    expect(runningSyncOf([job({ status: "queued", started_at: null })])).toBeNull();
    expect(runningSyncOf([])).toBeNull();
    expect(runningSyncOf(undefined)).toBeNull();
  });

  it("stays silent rather than inventing an age from an unparseable timestamp", () => {
    expect(runningSyncOf([job({ started_at: "", created_at: "not-a-time" })])).toBeNull();
  });
});

describe("formatting the running pass", () => {
  it("floors the elapsed time and never goes negative when the clocks disagree", () => {
    expect(elapsedSeconds("2026-12-14T12:00:00Z", Date.parse("2026-12-14T12:03:12.900Z"))).toBe(192);
    expect(elapsedSeconds("2026-12-14T12:00:05Z", Date.parse("2026-12-14T12:00:00Z"))).toBe(0);
  });

  it("reads like a stopwatch, in any language", () => {
    expect(formatElapsed(0)).toBe("0:00");
    expect(formatElapsed(9)).toBe("0:09");
    expect(formatElapsed(192)).toBe("3:12");
    expect(formatElapsed(3725)).toBe("1:02:05");
  });

  it("shows the clock time the pass began", () => {
    expect(formatSince("2026-12-14T12:00:00Z")).toBe(new Date("2026-12-14T12:00:00Z").toLocaleTimeString());
    // A value we cannot parse is shown as it arrived — never as "now".
    expect(formatSince("garbage")).toBe("garbage");
  });
});

describe("the endpoints behind the panel", () => {
  it("reads the running pass from the job list, not by pressing sync", async () => {
    mocks.apiGet.mockResolvedValue({
      data: { code: 0, data: { items: [job()], total: 1, page: 1, page_size: 1 } },
    });
    await expect(fetchRunningSync()).resolves.toEqual({ since: "2026-12-14T12:00:00Z" });
    expect(mocks.apiGet).toHaveBeenCalledWith("/tasks/jobs", {
      params: { kind: "document_sync", status: "running", page: 1, page_size: 1 },
    });
    expect(mocks.apiPost).not.toHaveBeenCalled();
  });

  it("unwraps the press's answer", async () => {
    mocks.apiPost.mockResolvedValue({
      data: { code: 0, data: { enqueued: false, running_since: "2026-12-14T12:00:00Z", running_for_seconds: 91 } },
    });
    await expect(enqueueSync()).resolves.toEqual({
      enqueued: false,
      running_since: "2026-12-14T12:00:00Z",
      running_for_seconds: 91,
    });
  });
});
