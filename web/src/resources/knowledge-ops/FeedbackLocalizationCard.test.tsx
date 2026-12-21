import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { FeedbackLocalizationCard, isFeedbackLocalizationView } from "./FeedbackLocalizationCard";

const apiGet = vi.fn();

vi.mock("ra-core", () => ({
  useTranslate: () => (key: string) => key,
  useNotify: () => vi.fn(),
}));

vi.mock("../../lib/api", () => ({
  ApiError: class ApiError extends Error {},
  api: {
    get: (...args: unknown[]) => apiGet(...args),
  },
  unwrap: async (promise: Promise<{ data: { data: unknown } }>) => (await promise).data.data,
}));

const envelope = <T,>(data: T) => Promise.resolve({ data: { code: 0, data } });

const fullView = {
  event: {
    id: "ev-1",
    request_id: "req-1",
    app_type: "chat",
    app_id: "app-1",
    question: "差旅报销上限是多少？",
    answer_excerpt: "500 元",
    status: "completed",
    citations_count: 1,
    feedback_rating: "down",
    feedback_attribution: "retrieval",
    answerability: {
      answerable: true,
      confidence: 0.8,
      source: "proxy",
      abstain_reason: "none",
      citation_count: 1,
      distinct_docs: 1,
    },
    created_at: "2026-12-20T08:00:00Z",
  },
  diagnosis: {
    attribution: "retrieval",
    basis: "citation_audit_finding",
    basis_detail: "引用抽检判定不支持，支持归因检索。",
    signals: [
      {
        code: "citation_audit_reason",
        source: "rgx_chat_citation_audit_finding",
        value: "excerpt_absent_from_answer",
        supports: "generation",
      },
    ],
  },
  snapshot_id: "snap-1",
  snapshot_found: true,
  citations: [
    {
      id: "cite-1",
      title: "差旅制度",
      dataset_id: "ds-1",
      document_id: "doc-1",
      document_version: "v3",
      chunk_id: "chunk-7",
      cited_content_excerpt: "国内差旅住宿上限 500 元。",
      citation_locator: "p.3",
      citation_content_hash: "hash-7",
    },
  ],
  citations_note: "",
  retrieval: {
    top_similarity: null,
    retrieval_pushdown: {
      status: "applied",
      policy_version: "retrieval-pushdown.v1",
      condition: { sensitivity: "internal" },
    },
    sensitivity_routing: {
      policy_version: "sensitivity-routing.v1",
      sensitivity: "restricted",
      rank: 2,
      top_k: 4,
      top_n: 2,
      reason: "policy_applied",
    },
    projection_recorded: true,
    policy: "chat-retrieval",
    projection_created_at: "2026-12-20T08:00:00Z",
  },
  citation_audit: [
    {
      id: "finding-1",
      citation_id: "cite-1",
      document_id: "doc-1",
      chunk_id: "chunk-7",
      verdict: "unsupported",
      method: "qa2.v1",
      score: 0.12,
      reason: "excerpt_absent_from_answer",
      excerpt_hash: "hash-7",
      excerpt_hash_ok: true,
    },
  ],
  trace: {
    id: "trace-row-1",
    trace_id: "trace-1",
    request_id: "req-1",
    app_type: "chat",
    status: "completed",
    route_summary_json: '{"route":"hybrid"}',
  },
  eval_case: {
    eval_case_id: "case-1",
    eval_set_id: "set-1",
    status: "published",
    binding_status: "bound",
    source: "badcase",
    source_request_id: "req-1",
    evidence_snapshot_id: "evsnap-1",
    snapshot_hash: "evhash-1",
    stale_status: "fresh",
    evidence_recorded: true,
    dependencies: [{ logical_document_id: "ldoc-1", binding_type: "retrieval" }],
  },
};

const emptyView = {
  event: {
    id: "ev-2",
    request_id: "req-2",
    app_type: "chat",
    app_id: "app-1",
    question: "无快照事件",
    status: "no_answer",
    citations_count: 0,
    answerability: null,
  },
  diagnosis: {
    attribution: "unclassified",
    basis: "no_diagnostic_signal",
    basis_detail: "证据不足，未自动归因",
    signals: [],
  },
  snapshot_found: false,
  citations: [],
  citations_note: "snapshot_not_recorded",
  retrieval: {
    top_similarity: 0,
    retrieval_pushdown: null,
    sensitivity_routing: null,
    projection_recorded: false,
  },
  citation_audit: [],
  trace: null,
  eval_case: null,
};

describe("FeedbackLocalizationCard", () => {
  beforeEach(() => {
    apiGet.mockReset();
  });

  it("renders the joined evidence and never turns a missing similarity into 0", async () => {
    apiGet.mockImplementation(() => envelope(fullView));
    render(<FeedbackLocalizationCard eventId="ev-1" />);

    await waitFor(() => expect(screen.getByTestId("feedback-localization-view")).toBeTruthy());
    expect(apiGet).toHaveBeenCalledWith("/knowledge-ops/events/ev-1/localization");
    expect(screen.getByTestId("feedback-localization-diagnosis").textContent).toContain("citation_audit_finding");
    expect(screen.getByTestId("feedback-localization-diagnosis").textContent).toContain("excerpt_absent_from_answer");
    expect(screen.getByTestId("localization-citation").textContent).toContain("chunk-7");
    expect(screen.getByTestId("localization-citation").textContent).toContain("差旅制度");
    expect(screen.getByTestId("feedback-localization-pushdown").textContent).toContain("retrieval-pushdown.v1");
    expect(screen.getByTestId("feedback-localization-routing").textContent).toContain("policy_applied");
    expect(screen.getByTestId("localization-finding").textContent).toContain("excerpt_absent_from_answer");
    expect(screen.getByTestId("feedback-localization-trace").textContent).toContain("trace-1");
    expect(screen.getByTestId("feedback-localization-eval-case").textContent).toContain("ldoc-1");

    const retrieval = screen.getByTestId("feedback-localization-retrieval").textContent ?? "";
    expect(retrieval).toContain("knowledgeOps.localization_similarity_unavailable");
    expect(retrieval).not.toContain("0.0000");
  });

  it("keeps empty, unrecorded and not-linked states explicit", async () => {
    apiGet.mockImplementation(() => envelope(emptyView));
    render(<FeedbackLocalizationCard eventId="ev-2" />);

    await waitFor(() => expect(screen.getByTestId("feedback-localization-view")).toBeTruthy());
    expect(screen.getByTestId("feedback-localization-diagnosis").textContent).toContain("证据不足，未自动归因");
    expect(screen.getByTestId("feedback-localization-citations").textContent).toContain(
      "knowledgeOps.localization_snapshot_not_recorded",
    );
    expect(screen.getByTestId("feedback-localization-retrieval").textContent).toContain("0.0000");
    expect(screen.getByTestId("feedback-localization-retrieval").textContent).toContain(
      "knowledgeOps.localization_projection_not_recorded",
    );
    expect(screen.getByTestId("feedback-localization-citation-audit").textContent).toContain(
      "knowledgeOps.localization_citation_audit_empty",
    );
    expect(screen.getByTestId("feedback-localization-trace").textContent).toContain(
      "knowledgeOps.localization_trace_empty",
    );
    expect(screen.getByTestId("feedback-localization-eval-case").textContent).toContain(
      "knowledgeOps.localization_eval_case_empty",
    );
  });

  it("looks up an arbitrary event id from the search box", async () => {
    apiGet.mockImplementation((url: string) =>
      envelope(url.includes("/ev-2/") ? emptyView : fullView),
    );
    render(<FeedbackLocalizationCard />);
    expect(screen.getByText("knowledgeOps.localization_empty")).toBeTruthy();

    fireEvent.change(screen.getByLabelText("knowledgeOps.localization_lookup_placeholder"), {
      target: { value: " ev-2 " },
    });
    fireEvent.click(screen.getByRole("button", { name: "knowledgeOps.localization_lookup" }));

    await waitFor(() => expect(screen.getByTestId("feedback-localization-view")).toBeTruthy());
    expect(apiGet).toHaveBeenCalledWith("/knowledge-ops/events/ev-2/localization");
    expect(screen.getByTestId("feedback-localization-event").textContent).toContain("ev-2");
  });

  it("rejects malformed payloads instead of rendering partial evidence", async () => {
    expect(isFeedbackLocalizationView({ event: {}, diagnosis: {} })).toBe(false);
    apiGet.mockImplementation(() => envelope({ event: {}, diagnosis: {} }));
    render(<FeedbackLocalizationCard eventId="ev-bad" />);

    await waitFor(() =>
      expect(screen.getAllByText("knowledgeOps.localization_load_failed").length).toBeGreaterThan(0),
    );
    expect(screen.queryByTestId("feedback-localization-view")).toBeNull();
  });
});
