/**
 * doc/388 — the guard against the *next* entry point.
 *
 * A conversation can start in three places on this screen: the "new conversation"
 * button, an `@` mention, and the first message typed on a target that has no
 * thread yet. Before this slice each of the three carried its own copy of
 * "check the permission -> createSession -> load the context", and the copies had
 * drifted: one asked a merged probe, one demanded an existing thread, one cleared
 * the composer on refusal. Nobody wrote that down; it accumulated.
 *
 * The fix has one helper, and this test reads the source to keep it that way. It
 * is the same shape as `mutating-panels.test.ts` (doc/382): the invariant is about
 * *who may write*, a runtime test cannot see it, and the failure mode is a fourth
 * copy added by someone who never read this file.
 */
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const SOURCE = fs.readFileSync(path.join(HERE, "ConversationCenter.tsx"), "utf8");

/** Number of non-overlapping occurrences of `needle`. */
const count = (needle: string) => SOURCE.split(needle).length - 1;

describe("the conversation centre has one place that opens a session", () => {
  // a. One `createSession` call site. Two would mean a second entry point that can
  //    disagree about the permission check, the load, or the refusal message.
  it("calls createSession in exactly one place", () => {
    expect(count("createSession.call(")).toBe(1);
  });

  // b. One call each from the entry points: `new`, `@`, the first message,
  //    (doc/391) the retry on the unanswered-create banner, and (doc/393) the
  //    re-check that turns a granted permission into the session it was blocking.
  //    Fewer means an entry point stopped opening a session it needs; more means
  //    another path appeared without this file being updated.
  it("reaches that place from its entry points and nowhere else", () => {
    expect(count("await ensureTargetSession(")).toBe(5);
  });

  // b2. doc/391: the retry is a second *call*, not a second implementation. One
  //     definition of the opener, and it is the only place `createSession.call`
  //     lives.
  it("defines the opener once", () => {
    expect(count("const openTargetSession = async (")).toBe(1);
    expect(count("const ensureTargetSession = (")).toBe(1);
  });

  // c. Every refusal is reported through the one map, so a new failure word cannot
  //    be answered by a sentence written on the spot (`agent_requires_context` used
  //    to be the sentence for three different situations). Eight call sites: two on
  //    the `new` path (no target to open / the target refused), one at `@`, one on
  //    the first message, two on the chat probe branch (doc/393 folded the two
  //    literal `session_permission_pending` / `chat_new_denied` notifications into
  //    it), one in the retry, and one in the re-check.
  it("reports every refusal through one mapping", () => {
    expect(count("reportSessionRefusal(")).toBe(8);
    expect(count("conversationCenter.agent_requires_context")).toBe(1);
  });

  // c2. doc/393: two readers of the map, not five - the reporter (which chooses the
  //     home) and the banner (which prints the sentence). A third read is a sentence
  //     written on the spot with extra steps.
  //     doc/397 added a *second vocabulary* to the same banner (a kind refusal names
  //     no target), so the banner now reads the map once per vocabulary. The count is
  //     still "definition + reporter + banner", not "definition + reporter + several
  //     banners".
  it("reads the refusal map in two places, one reading per vocabulary", () => {
    // definition + reporter + two banner readings (target refusal, kind refusal).
    expect(count("sessionEnsureMessageKey(")).toBe(4);
  });

  // d. doc/387: the two probes are read per kind. A merged `sessionCreateKnown`
  //    (either pending -> unknown) is what made an agent answer inconclusive while
  //    only the chat probe was in flight.
  it("keeps the two permission probes apart", () => {
    expect(count("sessionCreateKnown =")).toBe(0);
    expect(count("agentSessionCreatePending =")).toBe(1);
    expect(count("chatSessionCreatePending =")).toBe(1);
  });

  // e. doc/388: the `@` refusal puts the question back in the composer rather than
  //    dropping it — the operator typed something, and an unavailable session is not
  //    an answer to it.
  it("keeps the mention text when a session cannot be opened", () => {
    expect(count("setInput(remainingText)")).toBeGreaterThanOrEqual(1);
  });
});
