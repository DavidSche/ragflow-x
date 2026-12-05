import { describe, expect, it } from "vitest";
import {
  IMPACT_REASONS,
  chatImpactLabel,
  citationImpactVerdict,
  citationSumMatches,
  impactOffline,
  impactTimestamp,
  impactTotals,
  isRevisionOnline,
  revisionCitationSum,
  type CitationImpact,
} from "./citation-impact-types";

/**
 * doc/374: the vocabulary rules behind the citation-impact card. Each case here is a way an
 * answer could be read as something it did not say.
 */

const base: CitationImpact = {
  logical_document_id: "doc-1",
  dataset_id: "ds-1",
  status: "computed",
  totals: { citations: 4, chats: 2, sessions: 3 },
  offline: { citations: 3, revisions: 2 },
  revisions: [
    { version_id: "v3", version: 3, status: "active", is_active: true, citations: 1, sessions: 1 },
    { version_id: "v2", version: 2, status: "superseded", is_active: false, citations: 2, sessions: 1 },
    { version_id: "v1", version: 1, status: "archived", is_active: false, citations: 1, sessions: 1 },
  ],
  chats: [],
  chats_truncated: false,
};

describe("citationImpactVerdict", () => {
  it("says offline when citations quote a revision that is not the online one", () => {
    expect(citationImpactVerdict(base)).toBe("offline_citations");
  });

  it("says all online when every citation quotes the online revision", () => {
    const impact: CitationImpact = { ...base, offline: { citations: 0, revisions: 0 } };
    expect(citationImpactVerdict(impact)).toBe("all_online");
  });

  it("says none when the survey ran and found nothing", () => {
    const impact: CitationImpact = {
      ...base,
      totals: { citations: 0, chats: 0, sessions: 0 },
      offline: { citations: 0, revisions: 0 },
      revisions: [],
    };
    expect(citationImpactVerdict(impact)).toBe("no_citations");
  });

  // The whole point of `status`/`reason`: a refused survey reports zeros, and zeros must not
  // be read as "nothing cited this document".
  it("says unavailable over the zeros of a refused survey", () => {
    const impact: CitationImpact = {
      logical_document_id: "doc-1",
      status: "unavailable",
      reason: IMPACT_REASONS[0],
      totals: { citations: 0, chats: 0, sessions: 0 },
      offline: { citations: 0, revisions: 0 },
      revisions: [],
    };
    expect(citationImpactVerdict(impact)).toBe("unavailable");
  });

  it("treats a missing or unknown status as unavailable, not as zero citations", () => {
    expect(citationImpactVerdict({ logical_document_id: "doc-1" })).toBe("unavailable");
    expect(citationImpactVerdict({ status: "weird" })).toBe("unavailable");
  });
});

describe("citationSumMatches", () => {
  it("agrees when the revision lines add up to the total", () => {
    expect(revisionCitationSum(base)).toBe(4);
    expect(citationSumMatches(base)).toBe(true);
  });

  it("reports a mismatch instead of picking one of the two numbers", () => {
    const impact: CitationImpact = { ...base, totals: { citations: 5, chats: 2, sessions: 3 } };
    expect(citationSumMatches(impact)).toBe(false);
  });

  // With a refused survey both sides are zero for the same uninteresting reason; claiming
  // agreement would turn "we did not look" into "we checked".
  it("does not claim agreement about a survey that never ran", () => {
    const impact: CitationImpact = {
      status: "unavailable",
      totals: { citations: 7, chats: 1, sessions: 1 },
      revisions: [],
    };
    expect(citationSumMatches(impact)).toBe(true);
  });
});

describe("impactTotals / impactOffline", () => {
  it("never invents a count the answer did not send", () => {
    expect(impactTotals({})).toEqual({ citations: 0, chats: 0, sessions: 0 });
    expect(impactOffline({ offline: { citations: 2 } })).toEqual({ citations: 2, revisions: 0 });
  });

  it("does not turn a negative or non-integer payload into a count", () => {
    expect(impactTotals({ totals: { citations: -3, chats: 1.5, sessions: 2 } })).toEqual({
      citations: 0,
      chats: 0,
      sessions: 2,
    });
  });
});

describe("isRevisionOnline", () => {
  // The pointer's answer, not the status word: a missing flag is not "online".
  it("only trusts an explicit true", () => {
    expect(isRevisionOnline({ version: 1, is_active: true })).toBe(true);
    expect(isRevisionOnline({ version: 1, is_active: false })).toBe(false);
    expect(isRevisionOnline({ version: 1, is_active: null })).toBe(false);
    expect(isRevisionOnline({ version: 1 })).toBe(false);
  });
});

describe("chatImpactLabel", () => {
  it("uses the name when the shadow exists", () => {
    expect(chatImpactLabel({ chat_id: "chat-1", name: "Policy assistant" })).toBe("Policy assistant");
  });

  // Citation evidence outlives the chat; an id is a fact, an empty label is not.
  it("falls back to the id when the name is missing or blank", () => {
    expect(chatImpactLabel({ chat_id: "chat-1" })).toBe("chat-1");
    expect(chatImpactLabel({ chat_id: "chat-1", name: "   " })).toBe("chat-1");
  });
});

describe("impactTimestamp", () => {
  it("keeps a timestamp and reports an absent one as absent", () => {
    expect(impactTimestamp("2026-12-01T10:00:00Z")).toBe("2026-12-01T10:00:00Z");
    expect(impactTimestamp(null)).toBeNull();
    expect(impactTimestamp(undefined)).toBeNull();
    expect(impactTimestamp("")).toBeNull();
  });
});
