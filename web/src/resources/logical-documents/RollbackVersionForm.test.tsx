/**
 * Guards for the rollback form (M1 / N-02, doc/411).
 *
 * Each test is here because the other implementation would look the same on screen:
 *
 *  * "the count is read" vs "the count is assumed zero" — both render a form with a submit
 *    button; only a survey with a non-zero count for *this* revision shows whether the tick was
 *    required.
 *  * "a refused survey says nothing is cited" vs "a refused survey says the number is unknown" —
 *    both render an empty state; the difference is whether the operator is told to confirm a
 *    number that was never counted.
 *  * `41201` vs `41202` — both are 409 about a revision that will not come back. Only the pair
 *    (one re-reads the survey, the other does not) shows the form read the code rather than the
 *    status, and only the second proves it pointed at another screen instead of retrying.
 *  * "202 is a receipt" vs "202 is a failure" — the status is gone after `unwrap`, so the test
 *    supplies a payload without `published_version` and checks that the caller was told "held".
 */
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/lib/api";
import { RollbackVersionForm } from "./RollbackVersionForm";
import type { CitationImpact } from "./citation-impact-types";
import type { DocumentVersionRow } from "./document-version-types";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  apiPost: vi.fn(),
  notify: vi.fn(),
}));

const translate = (key: string, options?: Record<string, unknown>) => {
  if (!options) return key;
  return Object.entries(options).reduce(
    (text, [name, value]) => text.replace(`%{${name}}`, String(value)),
    key,
  );
};

vi.mock("ra-core", () => ({
  useNotify: () => mocks.notify,
  useTranslate: () => translate,
}));

vi.mock("@/lib/api", () => ({
  api: { get: mocks.apiGet, post: mocks.apiPost },
  ApiError: class ApiError extends Error {
    readonly status: number;
    readonly code: number;
    readonly displayMessage: string;
    constructor(status: number, code: number, message: string, displayMessage?: string) {
      super(message);
      this.status = status;
      this.code = code;
      this.displayMessage = displayMessage ?? message;
    }
  },
  unwrap: (promise: Promise<{ data: { data: unknown } }>) =>
    promise.then((response) => response.data.data),
}));

const row = (overrides: Partial<DocumentVersionRow> = {}): DocumentVersionRow => ({
  id: "ver-1",
  logical_document_id: "doc-1",
  ragflow_document_id: "rf-1",
  version: 1,
  status: "superseded",
  effective_from: "2026-12-01T00:00:00Z",
  content_hash: "h1",
  change_summary: "first",
  created_by: "admin",
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
  ...overrides,
});

const survey = (overrides: Partial<CitationImpact> = {}): CitationImpact => ({
  status: "computed",
  revisions: [
    { version_id: "ver-1", version: 1, citations: 4, status: "superseded" },
    { version_id: "ver-2", version: 2, citations: 0, status: "active" },
  ],
  ...overrides,
});

const mockSurvey = (data: CitationImpact | null, reject?: boolean) => {
  mocks.apiGet.mockImplementation(() =>
    reject
      ? Promise.reject(new Error("impact unavailable"))
      : Promise.resolve({ data: { code: 0, message: "ok", data } }),
  );
};

const renderForm = (versionRow: DocumentVersionRow = row()) => {
  const onPublished = vi.fn();
  const onHeld = vi.fn();
  const onCancel = vi.fn();
  render(
    <RollbackVersionForm
      logicalDocumentID="doc-1"
      row={versionRow}
      onPublished={onPublished}
      onHeld={onHeld}
      onCancel={onCancel}
    />,
  );
  return { onPublished, onHeld, onCancel };
};

const submit = () => screen.getByTestId("logical-document-rollback-submit") as HTMLButtonElement;
const ack = () => screen.getByTestId("logical-document-rollback-citations-ack") as HTMLInputElement;

beforeEach(() => {
  mocks.apiGet.mockReset();
  mocks.apiPost.mockReset();
  mocks.notify.mockReset();
});

describe("RollbackVersionForm", () => {
  it("requires the tick for a revision that is still cited, and sends it", async () => {
    mockSurvey(survey());
    mocks.apiPost.mockResolvedValue({
      data: { code: 0, message: "ok", data: { published_version: 1, previous_version: 2 } },
    });
    const { onPublished } = renderForm();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-citations").getAttribute("data-state")).toBe(
        "present",
      ),
    );
    // The sentence carries the number the operator is confirming.
    expect(screen.getByTestId("logical-document-rollback-citations-count").textContent).toBe(
      "logical_documents.rollback_citations_present".replace("%{citations}", "4"),
    );

    await userEvent.type(screen.getByTestId("logical-document-rollback-reason"), "退回上一版");
    // A reason alone is not a confirmation of a count.
    expect(submit().disabled).toBe(true);

    await userEvent.click(ack());
    expect(submit().disabled).toBe(false);
    await userEvent.click(submit());

    await waitFor(() => expect(mocks.apiPost).toHaveBeenCalledTimes(1));
    expect(mocks.apiPost.mock.calls[0][0]).toBe("/logical-documents/doc-1/rollback");
    expect(mocks.apiPost.mock.calls[0][1]).toEqual({
      version_id: "ver-1",
      reason: "退回上一版",
      acknowledge_citations: true,
    });
    await waitFor(() => expect(onPublished).toHaveBeenCalledWith({ published_version: 1, previous_version: 2 }));
  });

  it("asks for nothing when the survey counted zero", async () => {
    mockSurvey(survey({ revisions: [{ version_id: "ver-1", version: 1, citations: 0 }] }));
    mocks.apiPost.mockResolvedValue({
      data: { code: 0, message: "ok", data: { published_version: 1 } },
    });
    renderForm();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-citations").getAttribute("data-state")).toBe(
        "none",
      ),
    );
    expect(screen.queryByTestId("logical-document-rollback-citations-ack")).not.toBeInTheDocument();

    await userEvent.type(screen.getByTestId("logical-document-rollback-reason"), "纠正脏数据");
    expect(submit().disabled).toBe(false);
    await userEvent.click(submit());

    await waitFor(() => expect(mocks.apiPost).toHaveBeenCalledTimes(1));
    // A confirmation of a zero would say on an audit row that a human vouched for a number
    // nobody needed to look at.
    expect(mocks.apiPost.mock.calls[0][1]).toEqual({
      version_id: "ver-1",
      reason: "纠正脏数据",
      acknowledge_citations: false,
    });
  });

  it("says the count is unknown, not zero, when the survey refuses", async () => {
    mockSurvey(survey({ status: "unavailable", reason: "revision_history_too_long", revisions: [] }));
    renderForm();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-citations").getAttribute("data-state")).toBe(
        "unavailable",
      ),
    );
    // No tick, because there is no number to confirm — and no "nothing cites this" either.
    expect(screen.queryByTestId("logical-document-rollback-citations-ack")).not.toBeInTheDocument();
    expect(screen.queryByTestId("logical-document-rollback-citations-count")).not.toBeInTheDocument();

    await userEvent.type(screen.getByTestId("logical-document-rollback-reason"), "客户要求回退");
    expect(submit().disabled).toBe(false);
    await userEvent.click(submit());
    await waitFor(() => expect(mocks.apiPost).toHaveBeenCalledTimes(1));
    expect(mocks.apiPost.mock.calls[0][1].acknowledge_citations).toBe(false);
  });

  it("says the count is unknown when the read fails outright", async () => {
    mockSurvey(null, true);
    renderForm();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-citations").getAttribute("data-state")).toBe(
        "unavailable",
      ),
    );
  });

  it("re-reads the count and drops the tick when the confirmation went stale", async () => {
    // The operator saw 4 and ticked it; meanwhile one more answer cited the revision. The server
    // refuses (41201) rather than accepting a confirmation of a number that is no longer true.
    mockSurvey(survey());
    mocks.apiGet.mockResolvedValueOnce({
      data: { code: 0, message: "ok", data: survey() },
    });
    mocks.apiGet.mockResolvedValueOnce({
      data: { code: 0, message: "ok", data: survey({ revisions: [{ version_id: "ver-1", version: 1, citations: 5 }] }) },
    });
    mocks.apiPost.mockRejectedValue(
      new ApiError(409, 41201, "conflict", "the citation count of this revision changed"),
    );
    const { onPublished } = renderForm();

    await waitFor(() => expect(ack().checked).toBe(false));
    await userEvent.type(screen.getByTestId("logical-document-rollback-reason"), "回退");
    await userEvent.click(ack());
    await userEvent.click(submit());

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-refusal").getAttribute("data-branch")).toBe(
        "citations_stale",
      ),
    );
    // The sentence is the server's, printed verbatim.
    expect(screen.getByTestId("logical-document-rollback-refusal-sentence").textContent).toBe(
      "the citation count of this revision changed",
    );
    // The tick does not survive the refusal, and the new number is on screen.
    await waitFor(() => expect(ack().checked).toBe(false));
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
    expect(screen.getByTestId("logical-document-rollback-citations-count").textContent).toBe(
      "logical_documents.rollback_citations_present".replace("%{citations}", "5"),
    );
    expect(submit().disabled).toBe(true);
    expect(onPublished).not.toHaveBeenCalled();
  });

  it("sends a removed source to the panel that can restore it, not to a retry", async () => {
    mockSurvey(survey({ revisions: [{ version_id: "ver-1", version: 1, citations: 0 }] }));
    mocks.apiPost.mockRejectedValue(
      new ApiError(
        409,
        41202,
        "conflict",
        "this revision's source was removed by a scan: restore it from the removed-sources panel while its observation window is open",
      ),
    );
    renderForm();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-citations").getAttribute("data-state")).toBe(
        "none",
      ),
    );
    await userEvent.type(screen.getByTestId("logical-document-rollback-reason"), "回退");
    await userEvent.click(submit());

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-refusal").getAttribute("data-branch")).toBe(
        "source_removed",
      ),
    );
    expect(screen.getByTestId("logical-document-rollback-refusal-branch").textContent).toBe(
      "logical_documents.rollback_refused_source_removed",
    );
    // 41202 is not a stale count: the survey is not re-read, because re-reading cannot help.
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);
  });

  it("reports a held intent as an answer, not a failure", async () => {
    mockSurvey(survey({ revisions: [{ version_id: "ver-1", version: 1, citations: 0 }] }));
    mocks.apiPost.mockResolvedValue({
      data: {
        code: 0,
        message: "ok",
        data: { id: "att-9", state: "blocked", kind: "rollback", blocked_reason: "review_gate" },
      },
    });
    const { onHeld, onPublished } = renderForm();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-citations").getAttribute("data-state")).toBe(
        "none",
      ),
    );
    await userEvent.type(screen.getByTestId("logical-document-rollback-reason"), "回退");
    await userEvent.click(submit());

    await waitFor(() => expect(onHeld).toHaveBeenCalledWith(expect.objectContaining({ id: "att-9" })));
    expect(onPublished).not.toHaveBeenCalled();
  });

  it("keeps an unknown answer from inviting a second click", async () => {
    mockSurvey(survey({ revisions: [{ version_id: "ver-1", version: 1, citations: 0 }] }));
    mocks.apiPost.mockResolvedValue({ data: { code: 0, message: "ok", data: "ok" } });
    const { onCancel, onHeld, onPublished } = renderForm();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-citations").getAttribute("data-state")).toBe(
        "none",
      ),
    );
    await userEvent.type(screen.getByTestId("logical-document-rollback-reason"), "回退");
    await userEvent.click(submit());

    // The write may have happened in a shape this build cannot read; a retry could publish twice,
    // so the form closes and the caller re-reads instead.
    await waitFor(() => expect(onCancel).toHaveBeenCalled());
    expect(onHeld).not.toHaveBeenCalled();
    expect(onPublished).not.toHaveBeenCalled();
    expect(mocks.notify).toHaveBeenCalled();
  });

  it("will not send a reason the service would refuse", async () => {
    mockSurvey(survey({ revisions: [{ version_id: "ver-1", version: 1, citations: 0 }] }));
    renderForm();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-citations").getAttribute("data-state")).toBe(
        "none",
      ),
    );
    expect(screen.getByTestId("logical-document-rollback-reason-problem").textContent).toBe(
      "logical_documents.rollback_reason_required",
    );
    expect(submit().disabled).toBe(true);

    fireEvent.change(screen.getByTestId("logical-document-rollback-reason"), {
      target: { value: "x".repeat(513) },
    });
    expect(screen.getByTestId("logical-document-rollback-reason-problem").textContent).toBe(
      "logical_documents.rollback_reason_too_long",
    );
    expect(submit().disabled).toBe(true);
    expect(mocks.apiPost).not.toHaveBeenCalled();
  });
});
