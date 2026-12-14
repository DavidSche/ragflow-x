// ScenarioID: SC-TASKS-SYNC-PANEL-001
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/lib/api";
import { DocumentSyncPanel } from "./DocumentSyncPanel";

const mocks = vi.hoisted(() => ({
  useCanAccess: vi.fn(),
  useNotify: vi.fn(),
  notify: vi.fn(),
  fetchRunningSync: vi.fn(),
  enqueueSync: vi.fn(),
}));

vi.mock("ra-core", () => ({
  // Keys, not sentences: the assertions then compare translations by identity and
  // do not break every time the wording changes. Interpolated values are kept so a
  // sentence that renders placeholders verbatim still fails.
  useTranslate: () => (key: string, params?: Record<string, unknown>) =>
    params ? `${key}|${Object.entries(params).map(([k, v]) => `${k}=${v}`).join(",")}` : key,
  useNotify: mocks.useNotify,
  useCanAccess: mocks.useCanAccess,
}));

vi.mock("./document-sync", async () => {
  const actual = await vi.importActual<typeof import("./document-sync")>("./document-sync");
  return {
    ...actual,
    fetchRunningSync: mocks.fetchRunningSync,
    enqueueSync: mocks.enqueueSync,
  };
});

const RUNNING_SINCE = "2026-12-14T12:00:00Z";

beforeEach(() => {
  mocks.useCanAccess.mockReset().mockReturnValue({ canAccess: true, isPending: false });
  mocks.useNotify.mockReset().mockReturnValue(mocks.notify);
  mocks.notify.mockReset();
  mocks.fetchRunningSync.mockReset().mockResolvedValue(null);
  mocks.enqueueSync.mockReset();
});

describe("DocumentSyncPanel", () => {
  it("says nothing about a pass when none is running", async () => {
    render(<DocumentSyncPanel />);
    // The button is the only thing on screen; a permanent "idle" label is
    // furniture people stop reading.
    expect(await screen.findByRole("button", { name: /tasks\.sync_now/ })).toBeInTheDocument();
    await waitFor(() => expect(mocks.fetchRunningSync).toHaveBeenCalled());
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("describes the pass that is running, with when it began and how long it has been going", async () => {
    mocks.fetchRunningSync.mockResolvedValue({ since: RUNNING_SINCE });
    render(<DocumentSyncPanel />);

    const line = await screen.findByRole("status");
    expect(line.textContent).toContain("tasks.sync_running");
    // A real stopwatch value, not an empty placeholder.
    expect(line.textContent).toMatch(/elapsed=\d+:\d{2}/);
  });

  it("reports a queued pass as enqueued", async () => {
    mocks.enqueueSync.mockResolvedValue({ enqueued: true, running_since: null, running_for_seconds: null });
    render(<DocumentSyncPanel />);

    await userEvent.click(await screen.findByRole("button", { name: /tasks\.sync_now/ }));

    await waitFor(() =>
      expect(mocks.notify).toHaveBeenCalledWith("tasks.sync_enqueued", { type: "success" }),
    );
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("shows the pass holding the press instead of pretending it enqueued one", async () => {
    mocks.enqueueSync.mockResolvedValue({
      enqueued: false,
      running_since: RUNNING_SINCE,
      running_for_seconds: 91,
    });
    render(<DocumentSyncPanel />);

    await userEvent.click(await screen.findByRole("button", { name: /tasks\.sync_now/ }));

    await waitFor(() =>
      expect(mocks.notify).toHaveBeenCalledWith(
        expect.stringContaining("tasks.sync_refused_running"),
        { type: "info" },
      ),
    );
    // The duration in the toast is the server's own reading, not a guess.
    expect(mocks.notify.mock.calls[0][0]).toContain("elapsed=1:31");
    // The refusal is itself the reading: the line appears without waiting a poll.
    const line = await screen.findByRole("status");
    expect(line.textContent).toContain("tasks.sync_running");
  });

  it("distinguishes a pass that is queued from one that is running", async () => {
    mocks.enqueueSync.mockResolvedValue({ enqueued: false, running_since: null, running_for_seconds: null });
    render(<DocumentSyncPanel />);

    await userEvent.click(await screen.findByRole("button", { name: /tasks\.sync_now/ }));

    await waitFor(() =>
      expect(mocks.notify).toHaveBeenCalledWith("tasks.sync_refused_queued", { type: "info" }),
    );
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("surfaces the server's message when the press fails", async () => {
    const failure = new ApiError(403, 40304, "forbidden");
    mocks.enqueueSync.mockRejectedValue(failure);
    render(<DocumentSyncPanel />);

    await userEvent.click(await screen.findByRole("button", { name: /tasks\.sync_now/ }));

    await waitFor(() =>
      expect(mocks.notify).toHaveBeenCalledWith(failure.displayMessage, { type: "error" }),
    );
  });

  it("is absent for a caller who may not execute a sync", async () => {
    mocks.useCanAccess.mockReturnValue({ canAccess: false, isPending: false });
    render(<DocumentSyncPanel />);

    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    // Not merely hidden: it must not spend the caller's requests on a poll whose
    // only possible answer is 403.
    expect(mocks.fetchRunningSync).not.toHaveBeenCalled();
  });
});
