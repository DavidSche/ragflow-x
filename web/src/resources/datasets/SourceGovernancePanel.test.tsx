import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { SourceGovernancePanel } from "./SourceGovernancePanel";
import {
  announceDatasetMutation,
  resetDatasetFacts,
  subscribeDatasetFacts,
} from "@/lib/dataset-refresh";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  apiPost: vi.fn(),
  apiPut: vi.fn(),
  notify: vi.fn(),
  access: {} as Record<string, boolean>,
}));

const translate = (key: string) => key;

vi.mock("ra-core", () => ({
  useGetIdentity: () => ({ data: { tenant_id: "tenant-1" }, isLoading: false }),
  useRecordContext: () => ({ id: "ds-1" }),
  useNotify: () => mocks.notify,
  useTranslate: () => translate,
  useCanAccess: ({ resource, action }: { resource: string; action: string }) => ({
    canAccess: mocks.access[`${resource}:${action}`] ?? true,
    isPending: false,
  }),
}));

vi.mock("@/lib/api", () => ({
  api: { get: mocks.apiGet, post: mocks.apiPost, put: mocks.apiPut },
  ApiError: class ApiError extends Error {
    status = 400;
    displayMessage = "boom";
  },
  unwrap: (promise: Promise<{ data: { data: unknown } }>) =>
    promise.then((response) => response.data.data),
}));

type Payload = { identities?: unknown[]; projections?: unknown[]; connectors?: unknown[] };

const respond = ({ identities = [], projections = [], connectors = [] }: Payload) => {
  mocks.apiGet.mockImplementation((url: string) => {
    if (url.endsWith("/source-identities")) {
      return Promise.resolve({ data: { data: { items: identities, total: identities.length } } });
    }
    if (url.endsWith("/acl-projections")) {
      return Promise.resolve({ data: { data: { items: projections } } });
    }
    if (url === "/connectors") {
      return Promise.resolve({ data: { data: { items: connectors, total: connectors.length } } });
    }
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
};

const identity = (overrides: Record<string, unknown> = {}) => ({
  id: "ident-1",
  logical_document_id: "doc-1",
  source_key: "s3:hr/handbook.docx",
  status: "pending",
  origin: "connector",
  confidence: "derived",
  ...overrides,
});

describe("SourceGovernancePanel", () => {
  beforeEach(() => {
    mocks.apiGet.mockReset();
    mocks.apiPost.mockReset();
    mocks.apiPut.mockReset();
    mocks.notify.mockReset();
    mocks.access = {};
    resetDatasetFacts();
  });

  it("re-reads the identity rows a restore on this page just switched back on", async () => {
    // doc/375: the restore button is two cards above this panel and writes a ledger row this panel
    // never reads through its own routes, so without the announcement the identity below keeps
    // saying `pending` about a source that is active again. One load is three requests.
    respond({ identities: [identity()] });
    render(<SourceGovernancePanel />);
    await waitFor(() => expect(screen.getByTestId("source-identity-row")).toBeInTheDocument());
    expect(mocks.apiGet).toHaveBeenCalledTimes(3);

    act(() => {
      announceDatasetMutation("restore");
    });

    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(6));
  });

  it("prints a pending mapping as pending instead of painting it active", async () => {
    respond({ identities: [identity()] });
    render(<SourceGovernancePanel />);

    await waitFor(() => expect(screen.getByTestId("source-identity-row")).toBeInTheDocument());
    const row = screen.getByTestId("source-identity-row");
    expect(row.getAttribute("data-status")).toBe("pending");
    expect(screen.getByTestId("source-identity-status").textContent).toBe(
      "datasets.identity_status_pending",
    );
    expect(screen.queryByText("datasets.identity_status_active")).not.toBeInTheDocument();
  });

  it("refuses to submit a confirm without a destination and a reason", async () => {
    respond({ identities: [identity()] });
    render(<SourceGovernancePanel />);

    await waitFor(() => expect(screen.getByTestId("source-identity-row")).toBeInTheDocument());
    fireEvent.click(screen.getByTestId("source-identity-select-ident-1"));
    const submit = screen.getByTestId("source-identity-confirm-submit") as HTMLButtonElement;
    expect(submit.disabled).toBe(true);

    fireEvent.change(screen.getByTestId("source-identity-confirm-reason"), {
      target: { value: "two sources, one document" },
    });
    // The target is prefilled from the row, so reason alone is enough to be a decision.
    expect(submit.disabled).toBe(false);

    fireEvent.change(screen.getByTestId("source-identity-confirm-target"), { target: { value: "" } });
    expect(submit.disabled).toBe(true);
    expect(mocks.apiPost).not.toHaveBeenCalled();
  });

  it("posts a confirm with the named destination and never deletes the mapping", async () => {
    respond({ identities: [identity()] });
    mocks.apiPost.mockImplementation(() =>
      Promise.resolve({ data: { data: { id: "ident-1", status: "active" } } }),
    );
    render(<SourceGovernancePanel />);

    await waitFor(() => expect(screen.getByTestId("source-identity-row")).toBeInTheDocument());
    fireEvent.click(screen.getByTestId("source-identity-select-ident-1"));
    fireEvent.change(screen.getByTestId("source-identity-confirm-reason"), {
      target: { value: "confirmed by hand" },
    });
    fireEvent.click(screen.getByTestId("source-identity-confirm-submit"));

    await waitFor(() => expect(mocks.apiPost).toHaveBeenCalled());
    const [url, body] = mocks.apiPost.mock.calls[0];
    expect(url).toBe("/datasets/ds-1/source-identities/ident-1/confirm");
    expect(body).toEqual({ logical_document_id: "doc-1", reason: "confirmed by hand" });
    // Disable is a POST, never a DELETE: the fact that this source belonged to the
    // document is what the next scan needs in order not to re-register it as new.
    for (const call of mocks.apiPost.mock.calls) {
      expect(String(call[0])).not.toContain("delete");
    }
  });

  it("says `public` needs evidence before the backend has to refuse it", async () => {
    respond({ connectors: [{ id: "conn-1", name: "S3 HR" }] });
    mocks.apiGet.mockImplementation((url: string) => {
      if (url === "/connectors/conn-1/acl-policy") {
        return Promise.resolve({
          data: {
            data: {
              connector_id: "conn-1",
              mode: "restricted",
              public_evidence: "",
              max_stale_seconds: 86400,
              policy_version: 3,
            },
          },
        });
      }
      if (url === "/connectors") {
        return Promise.resolve({ data: { data: { items: [{ id: "conn-1", name: "S3 HR" }] } } });
      }
      if (url.endsWith("/source-identities")) {
        return Promise.resolve({ data: { data: { items: [] } } });
      }
      return Promise.resolve({ data: { data: { items: [] } } });
    });
    render(<SourceGovernancePanel />);

    await waitFor(() => expect(screen.getByTestId("acl-policy-connector")).toBeInTheDocument());
    fireEvent.change(screen.getByTestId("acl-policy-connector"), { target: { value: "conn-1" } });
    await waitFor(() => expect(screen.getByTestId("acl-policy-mode")).toHaveValue("restricted"));

    fireEvent.change(screen.getByTestId("acl-policy-mode"), { target: { value: "public" } });
    const save = screen.getByTestId("acl-policy-save") as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    expect(screen.getByTestId("acl-policy-evidence-required")).toBeInTheDocument();

    fireEvent.change(screen.getByTestId("acl-policy-evidence"), {
      target: { value: "website:about" },
    });
    expect(save.disabled).toBe(false);
  });

  it("never draws an outdated projection as healthy and offers a refresh", async () => {
    respond({
      projections: [
        {
          id: "proj-1",
          ragflow_document_id: "rf-9",
          mode: "inherit",
          acl_status: "outdated",
          acl_observed_at: null,
        },
      ],
    });
    mocks.apiPost.mockImplementation(() => Promise.resolve({ data: { data: {} } }));
    render(<SourceGovernancePanel />);

    await waitFor(() => expect(screen.getByTestId("acl-projection-row")).toBeInTheDocument());
    const row = screen.getByTestId("acl-projection-row");
    expect(row.getAttribute("data-status")).toBe("outdated");
    expect(screen.getByTestId("acl-projection-status").textContent).toBe("datasets.acl_status_outdated");
    // A projection with no observation says "never observed" rather than an empty cell.
    expect(row.textContent).toContain("datasets.acl_projection_never");

    fireEvent.click(screen.getByTestId("acl-projection-refresh"));
    await waitFor(() => expect(mocks.apiPost).toHaveBeenCalled());
    expect(mocks.apiPost.mock.calls[0][0]).toBe("/datasets/ds-1/acl-projections/rf-9/refresh");
  });

  /**
   * doc/382: the queue's `acl_integrity` is computed from these projections at read time, so a
   * policy edit or a projection refresh changes the verdict on a row this panel never fetches.
   * `sources` is deliberately *not* announced: this panel is the writer and the reader of those
   * rows, and it already re-reads them itself.
   */
  const watchFacts = () => {
    const sources = vi.fn();
    const publication = vi.fn();
    subscribeDatasetFacts(["sources"], sources);
    subscribeDatasetFacts(["publication"], publication);
    return { sources, publication };
  };

  it("tells the queue about a policy edit, and not itself", async () => {
    respond({ connectors: [{ id: "conn-1", name: "S3 HR" }] });
    mocks.apiGet.mockImplementation((url: string) => {
      if (url === "/connectors/conn-1/acl-policy") {
        return Promise.resolve({
          data: { data: { connector_id: "conn-1", mode: "restricted", public_evidence: "", max_stale_seconds: 86400 } },
        });
      }
      if (url === "/connectors") {
        return Promise.resolve({ data: { data: { items: [{ id: "conn-1", name: "S3 HR" }] } } });
      }
      return Promise.resolve({ data: { data: { items: [] } } });
    });
    mocks.apiPut.mockImplementation(() =>
      Promise.resolve({ data: { data: { connector_id: "conn-1", mode: "public" } } }),
    );
    const { sources, publication } = watchFacts();
    render(<SourceGovernancePanel />);

    await waitFor(() => expect(screen.getByTestId("acl-policy-connector")).toBeInTheDocument());
    fireEvent.change(screen.getByTestId("acl-policy-connector"), { target: { value: "conn-1" } });
    await waitFor(() => expect(screen.getByTestId("acl-policy-mode")).toHaveValue("restricted"));
    fireEvent.change(screen.getByTestId("acl-policy-mode"), { target: { value: "public" } });
    fireEvent.change(screen.getByTestId("acl-policy-evidence"), { target: { value: "website:about" } });
    fireEvent.change(screen.getByTestId("acl-policy-reason"), { target: { value: "go public" } });
    fireEvent.click(screen.getByTestId("acl-policy-save"));

    await waitFor(() => expect(publication).toHaveBeenCalledTimes(1));
    expect(sources).not.toHaveBeenCalled();
  });

  it("tells nobody when the policy save was refused", async () => {
    respond({ connectors: [{ id: "conn-1", name: "S3 HR" }] });
    mocks.apiGet.mockImplementation((url: string) => {
      if (url === "/connectors/conn-1/acl-policy") {
        return Promise.resolve({
          data: { data: { connector_id: "conn-1", mode: "public", public_evidence: "x", max_stale_seconds: 86400 } },
        });
      }
      if (url === "/connectors") {
        return Promise.resolve({ data: { data: { items: [{ id: "conn-1", name: "S3 HR" }] } } });
      }
      return Promise.resolve({ data: { data: { items: [] } } });
    });
    mocks.apiPut.mockRejectedValue(new Error("boom"));
    const { sources, publication } = watchFacts();
    render(<SourceGovernancePanel />);

    await waitFor(() => expect(screen.getByTestId("acl-policy-connector")).toBeInTheDocument());
    fireEvent.change(screen.getByTestId("acl-policy-connector"), { target: { value: "conn-1" } });
    await waitFor(() => expect(screen.getByTestId("acl-policy-mode")).toHaveValue("public"));
    fireEvent.change(screen.getByTestId("acl-policy-reason"), { target: { value: "go public" } });
    fireEvent.click(screen.getByTestId("acl-policy-save"));

    await waitFor(() => expect(mocks.notify).toHaveBeenCalled());
    expect(sources).not.toHaveBeenCalled();
    expect(publication).not.toHaveBeenCalled();
  });

  it("tells the queue about a projection refresh, and not itself", async () => {
    respond({
      projections: [
        { id: "proj-1", ragflow_document_id: "rf-9", mode: "inherit", acl_status: "outdated", acl_observed_at: null },
      ],
    });
    mocks.apiPost.mockImplementation(() => Promise.resolve({ data: { data: {} } }));
    const { sources, publication } = watchFacts();
    render(<SourceGovernancePanel />);

    await waitFor(() => expect(screen.getByTestId("acl-projection-row")).toBeInTheDocument());
    fireEvent.click(screen.getByTestId("acl-projection-refresh"));

    await waitFor(() => expect(publication).toHaveBeenCalledTimes(1));
    expect(sources).not.toHaveBeenCalled();
  });

  it("loads identities and projections without connector access and says why the policy card is empty", async () => {
    mocks.access = { "connector:read": false, "connector:manage": false, "dataset:manage": false };
    respond({ identities: [identity()] });
    render(<SourceGovernancePanel />);

    await waitFor(() => expect(screen.getByTestId("source-identity-row")).toBeInTheDocument());
    expect(screen.getByTestId("acl-policy-no-permission")).toBeInTheDocument();
    expect(mocks.apiGet.mock.calls.some(([url]) => url === "/connectors")).toBe(false);
    expect(screen.queryByTestId("source-identity-confirm-form")).not.toBeInTheDocument();
    expect(screen.queryByTestId("acl-projection-refresh")).not.toBeInTheDocument();
    expect(screen.getByTestId("source-governance-read-only")).toBeInTheDocument();
  });

  it("lets a connector reader inspect a policy without offering the manage controls", async () => {
    mocks.access = { "connector:read": true, "connector:manage": false, "dataset:manage": false };
    respond({ connectors: [{ id: "conn-1", name: "S3 HR" }] });
    mocks.apiGet.mockImplementation((url: string) => {
      if (url === "/connectors/conn-1/acl-policy") {
        return Promise.resolve({
          data: { data: { connector_id: "conn-1", mode: "restricted", public_evidence: "", max_stale_seconds: 86400 } },
        });
      }
      if (url === "/connectors") {
        return Promise.resolve({ data: { data: { items: [{ id: "conn-1", name: "S3 HR" }] } } });
      }
      return Promise.resolve({ data: { data: { items: [] } } });
    });
    render(<SourceGovernancePanel />);

    await waitFor(() => expect(screen.getByTestId("acl-policy-connector")).toBeInTheDocument());
    fireEvent.change(screen.getByTestId("acl-policy-connector"), { target: { value: "conn-1" } });
    await waitFor(() => expect(screen.getByTestId("acl-policy-mode")).toHaveValue("restricted"));
    expect(screen.getByTestId("acl-policy-mode")).toBeDisabled();
    expect(screen.getByTestId("acl-policy-max-stale")).toBeDisabled();
    expect(screen.queryByTestId("acl-policy-save")).not.toBeInTheDocument();
    expect(screen.queryByTestId("acl-policy-reason")).not.toBeInTheDocument();
    expect(screen.getByTestId("acl-policy-read-only")).toBeInTheDocument();
    expect(mocks.apiPut).not.toHaveBeenCalled();
  });

  it("tells nobody when the identity confirm was refused", async () => {
    respond({ identities: [identity()] });
    mocks.apiPost.mockRejectedValue(new Error("boom"));
    const { sources, publication } = watchFacts();
    render(<SourceGovernancePanel />);

    await waitFor(() => expect(screen.getByTestId("source-identity-row")).toBeInTheDocument());
    fireEvent.click(screen.getByTestId("source-identity-select-ident-1"));
    fireEvent.change(screen.getByTestId("source-identity-confirm-reason"), {
      target: { value: "confirmed by hand" },
    });
    fireEvent.click(screen.getByTestId("source-identity-confirm-submit"));

    await waitFor(() => expect(mocks.notify).toHaveBeenCalled());
    expect(sources).not.toHaveBeenCalled();
    expect(publication).not.toHaveBeenCalled();
  });
});
