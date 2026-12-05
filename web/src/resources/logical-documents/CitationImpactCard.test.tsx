import { act, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { CitationImpactCard } from "./CitationImpactCard";
import type { CitationImpact } from "./citation-impact-types";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  notify: vi.fn(),
}));

// The panel's words are asserted by key: the i18n bundle has its own gates, and a test that
// pinned English strings would break on a translation edit without anything being wrong.
const translate = (key: string, options?: Record<string, unknown>) =>
  options && Object.keys(options).length > 0 ? `${key}(${JSON.stringify(options)})` : key;

vi.mock("ra-core", () => ({
  useNotify: () => mocks.notify,
  useParams: () => ({ id: "doc-1" }),
  useTranslate: () => translate,
}));

vi.mock("@/lib/api", () => ({
  api: { get: mocks.apiGet },
  ApiError: class ApiError extends Error {
    displayMessage = "boom";
  },
  unwrap: (promise: Promise<{ data: { data: unknown } }>) =>
    promise.then((response) => response.data.data),
}));

const answer = (impact: CitationImpact) => {
  mocks.apiGet.mockImplementation(() => Promise.resolve({ data: { code: 0, data: impact } }));
};

const offlineImpact: CitationImpact = {
  logical_document_id: "doc-1",
  status: "computed",
  totals: { citations: 4, chats: 2, sessions: 3 },
  offline: { citations: 3, revisions: 2 },
  revisions: [
    { version_id: "v3", version: 3, status: "active", is_active: true, citations: 1, sessions: 1, last_cited_at: "2026-12-05T09:00:00Z" },
    { version_id: "v2", version: 2, status: "superseded", is_active: false, citations: 2, sessions: 1, last_cited_at: "2026-12-04T09:00:00Z" },
    { version_id: "v1", version: 1, status: "archived", is_active: false, citations: 1, sessions: 1, last_cited_at: null },
  ],
  chats: [{ chat_id: "chat-live", name: "Policy assistant", citations: 3, sessions: 2, last_cited_at: "2026-12-04T09:00:00Z" }],
  chats_truncated: false,
};

describe("CitationImpactCard", () => {
  beforeEach(() => {
    mocks.apiGet.mockReset();
    mocks.notify.mockReset();
  });

  it("asks the document's own citation-impact route", async () => {
    answer(offlineImpact);
    render(<CitationImpactCard logicalDocumentID="doc-1" />);
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalled());
    expect(mocks.apiGet.mock.calls[0][0]).toBe("/logical-documents/doc-1/citation-impact");
  });

  it("says how many citations quote a revision that is no longer online", async () => {
    answer(offlineImpact);
    render(<CitationImpactCard logicalDocumentID="doc-1" />);
    const verdict = await screen.findByTestId("citation-impact-offline");
    expect(verdict.dataset.verdict).toBe("offline_citations");
    expect(verdict.textContent).toContain("logical_documents.citation_impact_offline");
    // The totals are printed as the server computed them, not re-derived from the rows.
    expect(screen.getByTestId("citation-impact-totals").textContent).toContain('"citations":4');
    expect(screen.getByTestId("citation-impact-totals").textContent).toContain('"sessions":3');
  });

  it("prints the revision lines, including the ones nothing cited recently", async () => {
    answer(offlineImpact);
    render(<CitationImpactCard logicalDocumentID="doc-1" />);
    const rows = await screen.findAllByTestId("citation-impact-revision-row");
    expect(rows.map((row) => row.dataset.version)).toEqual(["3", "2", "1"]);
    expect(rows[0].dataset.online).toBe("true");
    expect(rows[1].dataset.online).toBe("false");
    // A null timestamp is "never cited", never a fabricated date.
    expect(rows[2].textContent).toContain("logical_documents.citation_impact_never_cited");
  });

  it("prints the chats that cite it, by name", async () => {
    answer(offlineImpact);
    render(<CitationImpactCard logicalDocumentID="doc-1" />);
    const chat = await screen.findByTestId("citation-impact-chat-row");
    expect(chat.dataset.chatId).toBe("chat-live");
    expect(chat.textContent).toContain("Policy assistant");
  });

  // The defect this card is written against: a refused survey reports zeros, and a card that
  // rendered "0 citations" would say the opposite of "we did not count".
  it("says it did not survey instead of printing zeros", async () => {
    answer({
      logical_document_id: "doc-1",
      status: "unavailable",
      reason: "revision_history_too_long",
      totals: { citations: 0, chats: 0, sessions: 0 },
      offline: { citations: 0, revisions: 0 },
      revisions: [],
      chats: [],
    });
    render(<CitationImpactCard logicalDocumentID="doc-1" />);
    const blocked = await screen.findByTestId("citation-impact-unavailable");
    expect(blocked.textContent).toContain("logical_documents.citation_impact_reason_revision_history_too_long");
    expect(screen.queryByTestId("citation-impact-totals")).toBeNull();
    expect(screen.queryByTestId("citation-impact-none")).toBeNull();
  });

  it("says zero out loud when the survey ran and nothing cited the document", async () => {
    answer({
      logical_document_id: "doc-1",
      status: "computed",
      totals: { citations: 0, chats: 0, sessions: 0 },
      offline: { citations: 0, revisions: 0 },
      revisions: [{ version_id: "v1", version: 1, status: "active", is_active: true, citations: 0 }],
      chats: [],
    });
    render(<CitationImpactCard logicalDocumentID="doc-1" />);
    expect(await screen.findByTestId("citation-impact-none")).toBeTruthy();
    expect(screen.getByTestId("citation-impact-no-chats")).toBeTruthy();
    // The revision is still listed: "asked and zero" is not "missing from the answer".
    expect(screen.getAllByTestId("citation-impact-revision-row")).toHaveLength(1);
  });

  it("reports a disagreement between the revision lines and the total", async () => {
    answer({ ...offlineImpact, totals: { citations: 9, chats: 2, sessions: 3 } });
    render(<CitationImpactCard logicalDocumentID="doc-1" />);
    const mismatch = await screen.findByTestId("citation-impact-sum-mismatch");
    expect(mismatch.textContent).toContain('"sum":4');
    expect(mismatch.textContent).toContain('"total":9');
  });

  it("says when the chat list was cut, without pretending the totals were", async () => {
    answer({ ...offlineImpact, chats_truncated: true });
    render(<CitationImpactCard logicalDocumentID="doc-1" />);
    const cut = await screen.findByTestId("citation-impact-chats-truncated");
    expect(cut.textContent).toContain('"count":1');
    expect(screen.getByTestId("citation-impact-totals").textContent).toContain('"chats":2');
  });

  // doc/383: this card has no timer (nothing it shows moves by itself), so the only freshness it has
  // is the one a person asks for by coming back to the tab. Without the wiring below, a card left open
  // on a second monitors keeps reporting the citations of whatever was true when it was opened.
  it("re-reads when the operator comes back to the tab", async () => {
    answer(offlineImpact);
    render(<CitationImpactCard logicalDocumentID="doc-1" />);
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(1));

    // The two transitions are separated by a flush on purpose: the hook records "was hidden" in an
    // effect, so a hidden/visible pair fired in one batch is a tab that was never hidden.
    await act(async () => {
      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);

    await act(async () => {
      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
  });

  it("shows a load failure instead of an empty survey", async () => {
    mocks.apiGet.mockImplementation(() => Promise.reject(new Error("network")));
    render(<CitationImpactCard logicalDocumentID="doc-1" />);
    expect(await screen.findByTestId("citation-impact-error")).toBeTruthy();
    expect(screen.queryByTestId("citation-impact-none")).toBeNull();
  });
});
