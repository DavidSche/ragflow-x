import { describe, expect, it } from "vitest";
import type { CitationImpact } from "./citation-impact-types";
import {
  ROLLBACK_REASON_MAX,
  rollbackAcknowledges,
  rollbackNeedsAcknowledgment,
  rollbackOutcome,
  rollbackReasonProblem,
  rollbackRefusalBranch,
  rollbackSubmitBlocked,
  rollbackTargetable,
  revisionCitationReading,
} from "./rollback-types";

const impact = (overrides: Partial<CitationImpact> = {}): CitationImpact => ({
  status: "computed",
  revisions: [
    { version_id: "ver-1", version: 1, citations: 7, status: "superseded" },
    { version_id: "ver-2", version: 2, citations: 0, status: "active" },
  ],
  ...overrides,
});

describe("rollbackTargetable", () => {
  it("offers the door only on a superseded revision", () => {
    // The service refuses everything else (40995) and an archived revision's engine document is
    // gone, so a button there would be a promise the server cannot keep.
    expect(rollbackTargetable({ status: "superseded" })).toBe(true);
    expect(rollbackTargetable({ status: "active" })).toBe(false);
    expect(rollbackTargetable({ status: "archived" })).toBe(false);
    expect(rollbackTargetable({ status: "draft" })).toBe(false);
    expect(rollbackTargetable({ status: null })).toBe(false);
    expect(rollbackTargetable({})).toBe(false);
  });
});

describe("revisionCitationReading", () => {
  it("reads this revision's own line", () => {
    expect(revisionCitationReading(impact(), "ver-1")).toBe(7);
    expect(revisionCitationReading(impact(), "ver-2")).toBe(0);
  });

  it("refuses to read a zero out of a survey that answered with no status", () => {
    // `computed` is the server saying "this is a count". Without it the zeros belong to the
    // refusal, not to the document: printing "no citations" there would state the opposite of
    // what may be true, which is why the form says the number is unavailable instead.
    expect(revisionCitationReading(impact({ status: "unavailable" }), "ver-1")).toBeNull();
    expect(revisionCitationReading(impact({ status: undefined }), "ver-1")).toBeNull();
    expect(revisionCitationReading(null, "ver-1")).toBeNull();
  });

  it("treats a missing line as a counted zero but a malformed counter as unknown", () => {
    // The survey lists every revision it counted, so a computed answer without this line is a
    // zero — but a line whose counter is not a non-negative integer is not a number at all, and
    // rounding it to 0 would turn a malformed payload into "nothing cites this".
    expect(revisionCitationReading(impact(), "ver-9")).toBe(0);
    expect(
      revisionCitationReading(impact({ revisions: [{ version_id: "ver-1", version: 1 }] }), "ver-1"),
    ).toBeNull();
    expect(
      revisionCitationReading(
        impact({ revisions: [{ version_id: "ver-1", version: 1, citations: 2.5 }] }),
        "ver-1",
      ),
    ).toBeNull();
  });
});

describe("the acknowledgement is about a number", () => {
  it("needs no tick for a counted zero, one for a counted presence, and cannot ask for unknown", () => {
    expect(rollbackNeedsAcknowledgment(0)).toBe(false);
    expect(rollbackNeedsAcknowledgment(3)).toBe(true);
    expect(rollbackNeedsAcknowledgment(null)).toBe(false);
  });

  it("never sends a confirmation of a number nobody saw", () => {
    expect(rollbackAcknowledges(null, true)).toBe(false);
    expect(rollbackAcknowledges(0, true)).toBe(false);
    expect(rollbackAcknowledges(4, false)).toBe(false);
    expect(rollbackAcknowledges(4, true)).toBe(true);
  });

  it("keeps submit disabled for each refusal the server would also answer", () => {
    const base = { reason: "退回上一版", citations: 0, acknowledged: false, submitting: false };
    expect(rollbackSubmitBlocked(base)).toBe(false);
    expect(rollbackSubmitBlocked({ ...base, citations: 2 })).toBe(true);
    expect(rollbackSubmitBlocked({ ...base, citations: 2, acknowledged: true })).toBe(false);
    expect(rollbackSubmitBlocked({ ...base, reason: "  " })).toBe(true);
    expect(rollbackSubmitBlocked({ ...base, submitting: true })).toBe(true);
  });
});

describe("rollbackReasonProblem", () => {
  it("mirrors the service's trimmed 1–512 rule without rewriting the sentence", () => {
    expect(rollbackReasonProblem("")).toBe("reason_required");
    expect(rollbackReasonProblem("   ")).toBe("reason_required");
    expect(rollbackReasonProblem("退回")).toBe("");
    expect(rollbackReasonProblem("x".repeat(ROLLBACK_REASON_MAX))).toBe("");
    expect(rollbackReasonProblem("x".repeat(ROLLBACK_REASON_MAX + 1))).toBe("reason_too_long");
    // Padding is not content: the service trims before measuring, so a 512-character sentence
    // with a trailing newline is accepted, and the console must not refuse it first.
    expect(rollbackReasonProblem(`${"x".repeat(ROLLBACK_REASON_MAX)}\n`)).toBe("");
  });
});

describe("rollbackRefusalBranch", () => {
  it("sends each refusal to the surface that can fix it", () => {
    expect(rollbackRefusalBranch(41201)).toBe("citations_stale");
    expect(rollbackRefusalBranch(41202)).toBe("source_removed");
    expect(rollbackRefusalBranch(40995)).toBe("not_rollbackable");
    expect(rollbackRefusalBranch(403)).toBe("forbidden");
    expect(rollbackRefusalBranch(404)).toBe("not_found");
    // Anything else keeps the server's own sentence instead of inventing a branch.
    expect(rollbackRefusalBranch(500)).toBe("");
  });

  it("keeps the two rollback refusals on different branches", () => {
    // Both are 409 and both are about a revision that cannot come back this way; the remedies are
    // a re-read of a number versus a different screen with a clock, so one branch would send half
    // the operators to a panel that cannot help them.
    expect(rollbackRefusalBranch(41201)).not.toBe(rollbackRefusalBranch(41202));
  });
});

describe("rollbackOutcome", () => {
  it("reads the answer the server sent instead of assuming one", () => {
    expect(rollbackOutcome({ published_version: 2, previous_version: 3 })).toEqual({
      kind: "published",
      result: { published_version: 2, previous_version: 3 },
    });
    expect(rollbackOutcome({ id: "a1", state: "blocked", blocked_reason: "citations" })).toEqual({
      kind: "held",
      intent: { id: "a1", state: "blocked", blocked_reason: "citations" },
    });
  });

  it("calls a payload it cannot name unknown, never a success", () => {
    // A second click could publish a second time; the caller refreshes the list instead.
    expect(rollbackOutcome(null).kind).toBe("unknown");
    expect(rollbackOutcome({}).kind).toBe("unknown");
    expect(rollbackOutcome({ published_version: "2" }).kind).toBe("unknown");
    expect(rollbackOutcome("ok").kind).toBe("unknown");
  });
});
