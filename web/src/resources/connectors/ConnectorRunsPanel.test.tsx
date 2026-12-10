import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { api } from "@/lib/api";
import { ConnectorRunsPanel } from "./ConnectorRunsPanel";

const t = (key: string) => key;

vi.mock("ra-core", async (importOriginal) => ({
  ...(await importOriginal<typeof import("ra-core")>()),
  useTranslate: () => t,
}));

vi.mock("@/lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/api")>()),
  api: { get: vi.fn() },
}));

const get = vi.mocked(api.get);

describe("ConnectorRunsPanel", () => {
  beforeEach(() => {
    get.mockReset();
  });

  it("shows the triggering actor and lazily loads per-object skip reasons", async () => {
    get
      .mockResolvedValueOnce({
        data: {
          code: 0,
          data: {
            items: [
              {
                id: "run-1",
                trigger: "manual",
                triggered_by: "u-operator",
                status: "failed",
                skipped: 1,
                failed: 1,
                error_summary: "one object failed",
              },
            ],
            total: 1,
          },
        },
      })
      .mockResolvedValueOnce({
        data: {
          code: 0,
          data: {
            id: "run-1",
            detail: {
              skipped: [{ key: "huge.bin", reason: "large", size: 26 << 20 }],
              skipped_unchanged: 2,
              pipeline: { uploaded: 1, parsing: 2, verified: 3, failed: 4 },
            },
          },
        },
      });

    render(<ConnectorRunsPanel connectorId="conn-1" />);

    expect(await screen.findByText("u-operator")).toBeInTheDocument();
    expect(screen.getByText("one object failed")).toBeInTheDocument();
    expect(get).toHaveBeenCalledTimes(1);

    await userEvent.click(screen.getByRole("button", { name: "connectors.runs.show_details" }));

    expect(await screen.findByText("huge.bin")).toBeInTheDocument();
    expect(screen.getByText(/26 MiB/)).toBeInTheDocument();
    expect(get).toHaveBeenLastCalledWith("/connectors/conn-1/runs/run-1");
    // doc/306 §75: four numbers, four different values. Any two stages sharing a
    // value (or the panel printing one "success" total) makes this unreadable, so
    // each stage is asserted on its own attribute rather than on the rendered text.
    for (const [stage, count] of [
      ["uploaded", "1"],
      ["parsing", "2"],
      ["verified", "3"],
      ["failed", "4"],
    ] as const) {
      expect(
        document.querySelector(`[data-pipeline-stage="${stage}"]`)?.getAttribute("data-count"),
      ).toBe(count);
    }
    expect(document.querySelectorAll("[data-pipeline-stage]")).toHaveLength(4);
  });

  it("splits a multi-table run into per-table readings and names the budget", async () => {
    get
      .mockResolvedValueOnce({
        data: {
          code: 0,
          data: {
            items: [{ id: "run-2", trigger: "scheduled", status: "running", added: 4, changed: 0, failed: 1 }],
            total: 1,
          },
        },
      })
      .mockResolvedValueOnce({
        data: {
          code: 0,
          data: {
            id: "run-2",
            detail: {
              tables: [
                { table: "public.orders", status: "ok", added: 2, changed: 1, deleted: 0, skipped: 3 },
                {
                  table: "public.customers",
                  status: "failed",
                  error: "schema drift: in effect abc, observed def",
                },
                { table: "public.invoices", status: "deferred", added: 0 },
              ],
              budget: { max_docs_per_run: 2, published: 2, deferred_tables: 1 },
              failures: ["public.customers: schema drift: in effect abc, observed def"],
            },
          },
        },
      });

    render(<ConnectorRunsPanel connectorId="conn-1" />);
    await screen.findByText("connectors.runs.show_details");
    await userEvent.click(screen.getByRole("button", { name: "connectors.runs.show_details" }));

    // doc/410 §4.7: the run's own counters stay the totals (one row, above); the detail
    // says which table failed and which one never started. `deferred` is not `failed`
    // and not `skipped`: nothing was read, so nothing can be inferred from it.
    expect(await screen.findByText("public.orders")).toBeInTheDocument();
    expect(document.querySelector('[data-run-table="public.orders"]')?.getAttribute("data-status")).toBe("ok");
    expect(document.querySelector('[data-run-table="public.customers"]')?.getAttribute("data-status")).toBe("failed");
    expect(
      document.querySelector('[data-run-table="public.customers"]')?.textContent,
    ).toContain("schema drift: in effect abc, observed def");
    expect(document.querySelector('[data-run-table="public.invoices"]')?.getAttribute("data-status")).toBe("deferred");
    expect(document.querySelector("[data-run-tables]")?.getAttribute("data-run-tables")).toBe("3");
    // The fingerprint pair is unreadable anywhere but in a failure line, so both the
    // per-table error and the run-level failure list have to show it verbatim.
    expect(screen.getByText("public.customers: schema drift: in effect abc, observed def")).toBeInTheDocument();
    expect(document.querySelector("[data-budget-block]")?.getAttribute("data-budget-block")).toBe("2");
    expect(screen.getByText("connectors.runs.budget")).toBeInTheDocument();
  });

  it("labels a partial run as partial instead of printing the raw status key", async () => {
    // `partial` is what a multi-table run reports when the budget ran out with tables
    // still to read (doc/410 §4.8). Its label is reached through a dynamic key, so no
    // i18n gate sees it: this test is the only thing that would catch a missing one.
    get.mockResolvedValueOnce({
      data: {
        code: 0,
        data: { items: [{ id: "run-budget", trigger: "manual", status: "partial" }], total: 1 },
      },
    });

    render(<ConnectorRunsPanel connectorId="conn-1" />);

    expect(await screen.findByText("connectors.runs.status_partial")).toBeInTheDocument();
    expect(document.querySelector("[data-run-status='partial']")).not.toBeNull();
  });

  it("says a run has no per-object reading instead of printing four zeros", async () => {
    get
      .mockResolvedValueOnce({
        data: {
          code: 0,
          data: { items: [{ id: "run-old", trigger: "manual", status: "succeeded" }], total: 1 },
        },
      })
      .mockResolvedValueOnce({
        data: { code: 0, data: { id: "run-old", detail: { skipped_unchanged: 0 } } },
      });

    render(<ConnectorRunsPanel connectorId="conn-1" />);
    await screen.findByText("connectors.runs.show_details");
    await userEvent.click(screen.getByRole("button", { name: "connectors.runs.show_details" }));

    expect(await screen.findByText("connectors.runs.pipeline_absent")).toBeInTheDocument();
    expect(document.querySelectorAll("[data-pipeline-stage]")).toHaveLength(0);
  });
});
