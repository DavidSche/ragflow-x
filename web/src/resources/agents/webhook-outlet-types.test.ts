/**
 * Guards for the webhook outlet vocabulary (doc/372).
 *
 * Every case here is a pair: the convenient reading and the honest one produce the same screen
 * for one fixture and differ only on the other. That is why each `it` carries both directions.
 */
import { describe, expect, it } from "vitest";
import {
  maskCredential,
  missingRequiredBody,
  readCredentialGrant,
  readEngineEnvelope,
  readWebhookAnswer,
  readWebhookTrace,
  refusalReason,
  traceAnswerText,
  traceFailureReason,
  traceVerdict,
  WEBHOOK_REFUSAL_REASONS,
  WEBHOOK_TRACE_FIRST_READ,
  WEBHOOK_TRACE_MAX_STEPS,
  webhookBinding,
  webhookTraceNextStep,
  webhookTraceWalkStart,
  type WebhookTrace,
} from "./webhook-outlet-types";

const ev = (kind: string, data: unknown, ts: number) => ({ kind, data, messageId: "", sessionId: "", ts });

const trace = (overrides: Partial<WebhookTrace> = {}): WebhookTrace => ({
  webhookId: "wh-1",
  events: [],
  nextSinceTS: 1000,
  finished: false,
  isTest: true,
  ...overrides,
});

describe("readWebhookAnswer", () => {
  it("tells the engine envelope from a canvas aggregate by structure, not by the code", () => {
    // `code: 0` + `data` is the engine envelope (the deployed `_rc3` spelling).
    expect(readWebhookAnswer('{"code":0,"message":"ok","data":{"credential":"c"}}')).toEqual({
      kind: "envelope",
      envelope: { code: 0, message: "ok", data: { credential: "c" } },
    });
    // `Streaming` mode's aggregate carries the HTTP status in `code` (200!) and no `data`.
    // A reader that keyed on "code === 0 means success" would print a refusal here.
    expect(
      readWebhookAnswer('{"code":200,"message":"done","success":true,"task_id":"t1","session_id":"s1"}'),
    ).toEqual({
      kind: "canvas",
      answer: { message: "done", success: true, sessionId: "s1" },
    });
    // The gateway's own refusal is a third vocabulary: `trace_id`, 5xxxx code, no `data`.
    expect(readWebhookAnswer('{"code":50266,"message":"engine unreachable","trace_id":"req-9"}')).toEqual({
      kind: "gateway",
      failure: { code: 50266, message: "engine unreachable", traceId: "req-9" },
    });
  });

  it("returns non-JSON bytes untouched, because Immediately mode answers with its own body", () => {
    expect(readWebhookAnswer("ok")).toEqual({ kind: "text", text: "ok" });
    expect(readWebhookAnswer("<p>accepted</p>")).toEqual({ kind: "text", text: "<p>accepted</p>" });
    expect(readWebhookAnswer("")).toEqual({ kind: "text", text: "" });
  });

  it("keeps a refusal readable in the version that omits `data`", () => {
    // Upstream main tags `data` with `omitempty`, so a *refusal* arrives as `{code, message}`
    // alone. The panel exists to print that sentence, so this shape must not fall back to raw
    // JSON — that fallback was the bug in the first version of this reader.
    expect(readEngineEnvelope({ code: 102, message: "nope" })).toEqual({
      code: 102,
      message: "nope",
      data: undefined,
    });
    expect(readWebhookAnswer('{"code":102,"message":"nope"}')).toEqual({
      kind: "envelope",
      envelope: { code: 102, message: "nope", data: undefined },
    });
    // …and the two vocabularies that share `code` are still not envelopes, with or without `data`.
    expect(readEngineEnvelope({ code: 200, message: "done", success: true, task_id: "t1" })).toBeNull();
    expect(readEngineEnvelope({ code: 50266, message: "engine unreachable", trace_id: "req-9" })).toBeNull();
    expect(readEngineEnvelope({ message: "no code at all" })).toBeNull();
    expect(readEngineEnvelope(null)).toBeNull();
  });
});

describe("readCredentialGrant", () => {
  it("requires a credential and never invents an address", () => {
    expect(readCredentialGrant({ webhook_url: "https://x/y" })).toBeNull();
    expect(readCredentialGrant({ credential: "" })).toBeNull();
    // Empty address stays empty: the panel says "the engine returned none" instead of guessing
    // an origin from `window.location`.
    expect(readCredentialGrant({ credential: "cap-1" })).toEqual({
      credential: "cap-1",
      webhook_url: "",
      extra: {},
    });
  });

  it("relays whatever else the engine added without dropping it", () => {
    expect(readCredentialGrant({ credential: "cap-1", webhook_url: "https://x/y", expires_in: 60 })).toEqual({
      credential: "cap-1",
      webhook_url: "https://x/y",
      extra: { expires_in: 60 },
    });
  });
});

describe("readWebhookTrace", () => {
  it("keeps a missing cursor as null instead of substituting the browser clock", () => {
    expect(readWebhookTrace({ webhook_id: "wh-1", events: [], finished: false })?.nextSinceTS).toBeNull();
    // A string cursor is the engine being loose, not a different type.
    expect(readWebhookTrace({ next_since_ts: "12.5" })?.nextSinceTS).toBe(12.5);
    expect(readWebhookTrace({ next_since_ts: 1700000000.25 })?.nextSinceTS).toBe(1700000000.25);
  });

  it("treats a missing event list as no events, and a missing payload as unreadable", () => {
    expect(readWebhookTrace({})?.events).toEqual([]);
    expect(readWebhookTrace(null)).toBeNull();
    expect(readWebhookTrace("[]")).toBeNull();
  });

  it("reports who triggered the run, and says so only when the engine did", () => {
    // The engine writes `is_test` on the run: a test click and a customer's call are different
    // facts, and one list holds both.
    expect(readWebhookTrace({ is_test: true })?.isTest).toBe(true);
    expect(readWebhookTrace({ is_test: false })?.isTest).toBe(false);
    // An engine that predates the field said nothing. Reading that silence as "production" would
    // blame a customer for a run nobody can attribute.
    expect(readWebhookTrace({})?.isTest).toBeNull();
    expect(readWebhookTrace({ is_test: "true" })?.isTest).toBeNull();
  });

  it("reads an event's kind, session and timestamp without trusting them to be strings", () => {
    expect(
      readWebhookTrace({
        events: [{ event: "message", data: { content: "hi" }, message_id: "m1", session_id: "s1", ts: 11.5 }],
      })?.events,
    ).toEqual([{ kind: "message", data: { content: "hi" }, messageId: "m1", sessionId: "s1", ts: 11.5 }]);
  });
});

describe("refusalReason", () => {
  it("names the gate a test call was refused at", () => {
    // Only the operator's test route carries `data.reason`; the sentence alone is what a
    // production caller gets, deliberately.
    expect(refusalReason({ reason: "begin_mode_not_webhook" })).toBe("begin_mode_not_webhook");
    expect(refusalReason({ reason: "schema_invalid" })).toBe("schema_invalid");
  });

  it("returns null for an unknown gate and for a production refusal", () => {
    // A new engine reason must not reach a lookup table as a raw key name.
    expect(refusalReason({ reason: "gateway_timeout" })).toBeNull();
    // Production refusals have no `data` at all (`data,omitempty` on upstream main).
    expect(refusalReason(undefined)).toBeNull();
    expect(refusalReason(null)).toBeNull();
    expect(refusalReason({ reason: 7 })).toBeNull();
    expect(refusalReason("begin_missing")).toBeNull();
  });

  it("keeps the closed set in step with the eight gates the engine names", () => {
    expect([...WEBHOOK_REFUSAL_REASONS]).toEqual([
      "begin_missing",
      "begin_mode_not_webhook",
      "security_fail_closed",
      "security_rejected",
      "method_not_allowed",
      "content_type_mismatch",
      "schema_invalid",
      "response_invalid",
    ]);
  });
});

describe("traceVerdict", () => {
  it("calls success only on the engine's own finished+success event", () => {
    expect(traceVerdict(trace({ events: [{ kind: "finished", data: { success: true }, messageId: "", sessionId: "", ts: 3 }], finished: true }))).toBe(
      "success",
    );
    // `finished` with `success: false` is a failure, not "still running".
    expect(traceVerdict(trace({ events: [{ kind: "finished", data: { success: false }, messageId: "", sessionId: "", ts: 3 }], finished: true }))).toBe(
      "failed",
    );
  });

  it("reads finished:true with no terminal event as failed, because a trace that cannot say success has not said it", () => {
    expect(traceVerdict(trace({ events: [{ kind: "message", data: { content: "partial" }, messageId: "", sessionId: "", ts: 1 }], finished: true }))).toBe(
      "failed",
    );
    expect(traceVerdict(trace({ events: [], finished: true }))).toBe("failed");
  });

  it("keeps events-without-finished as running and no-events as empty", () => {
    expect(traceVerdict(trace({ events: [{ kind: "message", data: {}, messageId: "", sessionId: "", ts: 1 }] }))).toBe("running");
    // Silence is not an outcome: production webhook calls are never traced.
    expect(traceVerdict(trace({ events: [] }))).toBe("empty");
  });

  it("reads an error or a cancellation before it looks for a terminal event", () => {
    expect(traceVerdict(trace({ events: [{ kind: "error", data: { message: "boom" }, messageId: "", sessionId: "", ts: 2 }] }))).toBe("failed");
    expect(traceVerdict(trace({ events: [{ kind: "cancelled", data: {}, messageId: "", sessionId: "", ts: 2 }] }))).toBe("interrupted");
  });
});

describe("traceFailureReason and traceAnswerText", () => {
  it("takes the engine's own sentence for a failure, and nothing for a success", () => {
    expect(traceFailureReason(trace({ events: [ev("error", { message: "quota exceeded" }, 2)] }))).toBe("quota exceeded");
    expect(traceFailureReason(trace({ events: [ev("finished", { success: true }, 2)] }))).toBe("");
    // The engine appends `error` first and the terminal `finished` last: a scan that stopped at
    // `finished` would report no reason for the shape that actually occurs.
    expect(
      traceFailureReason(
        trace({ finished: true, events: [ev("error", { message: "quota exceeded" }, 6), ev("finished", { success: false }, 7)] }),
      ),
    ).toBe("quota exceeded");
    // A successful run keeps no reason, even when an `error` event sits earlier in the trace
    // (a node error the run recovered from): a red sentence above a green verdict is the panel
    // contradicting itself, and the verdict is the terminal event's to give.
    expect(
      traceFailureReason(
        trace({ finished: true, events: [ev("error", { message: "tool retry" }, 2), ev("finished", { success: true }, 3)] }),
      ),
    ).toBe("");
    // A terminal event that carries the sentence itself is still read.
    expect(
      traceFailureReason(trace({ finished: true, events: [ev("finished", { success: false, message: "timeout" }, 7)] })),
    ).toBe("timeout");
    // A cancelled run has a reason too; `interrupted` is the word the panel prints above it.
    expect(traceFailureReason(trace({ events: [ev("cancelled", { reason: "operator stopped it" }, 3)] }))).toBe(
      "operator stopped it",
    );
  });

  it("keeps the last assistant message so the panel can show what the canvas said", () => {
    expect(
      traceAnswerText(
        trace({
          events: [
            { kind: "message", data: { content: "first" }, messageId: "", sessionId: "", ts: 1 },
            { kind: "message_end", data: {}, messageId: "", sessionId: "", ts: 2 },
            { kind: "message", data: { content: "second" }, messageId: "", sessionId: "", ts: 3 },
          ],
        }),
      ),
    ).toBe("second");
    expect(traceAnswerText(trace())).toBe("");
  });
});

describe("maskCredential", () => {
  it("hides only the credential value and keeps the rest of the URL readable", () => {
    expect(maskCredential("https://gw/api/v1/agents/a1/webhook?credential=abcdefgh&mode=test")).toBe(
      "https://gw/api/v1/agents/a1/webhook?credential=" + "•".repeat(8) + "&mode=test",
    );
    // A long secret is capped: the panel is telling you it is masked, not how long it is.
    expect(maskCredential("https://gw/x?credential=" + "a".repeat(40))).toBe(
      "https://gw/x?credential=" + "•".repeat(12),
    );
    // Revealing is the one render that carries the secret.
    expect(maskCredential("https://gw/x?credential=abcdef", true)).toBe("https://gw/x?credential=abcdef");
    // A URL without a credential is printed as-is rather than marked up with a fake mask.
    expect(maskCredential("https://gw/x?mode=test")).toBe("https://gw/x?mode=test");
    expect(maskCredential("https://gw/x?credential=")).toBe("https://gw/x?credential=");
  });
});

describe("webhookBinding", () => {
  const begin = (params: Record<string, unknown>) => ({
    components: { begin: { obj: { component_name: "Begin", params } } },
  });

  it("accepts the lowercase mode old canvases carry, and refuses anything else", () => {
    expect(webhookBinding(begin({ mode: "webhook" }))?.componentId).toBe("begin");
    expect(webhookBinding(begin({ mode: "Webhook" }))?.componentId).toBe("begin");
    // Not a webhook Begin: the engine answers 102, so the panel must not offer an address.
    expect(webhookBinding(begin({ mode: "Conversation" }))).toBeNull();
    expect(webhookBinding({ components: {} })).toBeNull();
    expect(webhookBinding(null)).toBeNull();
  });

  it("reads content_types as either the engine's string or the row form's array", () => {
    expect(webhookBinding(begin({ mode: "Webhook", content_types: "application/json" }))?.contentType).toBe(
      "application/json",
    );
    expect(webhookBinding(begin({ mode: "Webhook", content_types: ["text/plain"] }))?.contentType).toBe("text/plain");
    expect(webhookBinding(begin({ mode: "Webhook" }))?.contentType).toBe("");
  });

  it("keeps an empty method list as 'any method', not as 'nothing allowed'", () => {
    // The engine's `methodAllowed` treats an absent list as "accept everything"; a panel that
    // printed "accepts nothing" would send the operator to edit a canvas that is fine.
    expect(webhookBinding(begin({ mode: "Webhook" }))?.methods).toEqual([]);
    expect(webhookBinding(begin({ mode: "Webhook", methods: ["POST", "PUT"] }))?.methods).toEqual(["POST", "PUT"]);
  });

  it("reads the schema in both of its shapes", () => {
    const engineShape = begin({
      mode: "Webhook",
      schema: {
        body: { type: "object", properties: { order_id: { type: "string" } }, required: ["order_id"] },
        query: { type: "object", properties: { source: { type: "string" } } },
        headers: { type: "object", properties: { "x-order-id": { type: "string" } } },
      },
    });
    expect(webhookBinding(engineShape)?.parameters).toEqual({
      query: ["source"],
      headers: ["x-order-id"],
      body: ["order_id"],
    });
    expect(webhookBinding(engineShape)?.requiredBody).toEqual(["order_id"]);

    // The inspector's row form, before the save that converts it.
    const rowShape = begin({
      mode: "Webhook",
      schema: {
        body: [
          { key: "order_id", type: "string", required: true },
          { key: "note", type: "string", required: false },
        ],
      },
    });
    expect(webhookBinding(rowShape)?.parameters.body).toEqual(["order_id", "note"]);
    expect(webhookBinding(rowShape)?.requiredBody).toEqual(["order_id"]);
  });
});

describe("missingRequiredBody", () => {
  const binding = webhookBinding({
    components: {
      begin: {
        obj: {
          component_name: "Begin",
          params: {
            mode: "Webhook",
            schema: { body: { type: "object", properties: { order_id: {} }, required: ["order_id"] } },
          },
        },
      },
    },
  });

  it("names what the canvas declares and the body lacks", () => {
    expect(missingRequiredBody(binding, "{}")).toEqual(["order_id"]);
    expect(missingRequiredBody(binding, '{"order_id":"A-1"}')).toEqual([]);
  });

  it("stays quiet on bodies it cannot parse and on canvases that require nothing", () => {
    // Unparseable JSON is the engine's verdict to give (`400`), not this warning's.
    expect(missingRequiredBody(binding, "{not json")).toEqual([]);
    expect(missingRequiredBody(binding, "[]")).toEqual([]);
    expect(missingRequiredBody(null, "{}")).toEqual([]);
  });
});

describe("webhookTraceWalkStart and webhookTraceNextStep", () => {
  it("opens with the engine's first question, not with a run", () => {
    // No run id, and the sentinel cursor: "how did the last run go". Sending no cursor at all
    // would ask for a live tail and come back with no run, which is a different answer.
    expect(webhookTraceWalkStart(null)).toEqual({ cursor: WEBHOOK_TRACE_FIRST_READ, runId: null });
    expect(WEBHOOK_TRACE_FIRST_READ).toBe(0);
  });

  it("refreshes from the cursor of the run on screen, still without naming a run", () => {
    // "What came after this" is a different question from "describe this one again"; naming the
    // run here would re-read the same run forever and never show the next one.
    expect(webhookTraceWalkStart(trace({ nextSinceTS: 2002 }))).toEqual({ cursor: 2002, runId: null });
    expect(webhookTraceWalkStart(trace({ nextSinceTS: null }))).toEqual({ cursor: null, runId: null });
  });

  it("reads a named run in a second request, and stops once it has events", () => {
    const named = trace({ webhookId: "wh-9", nextSinceTS: 2000 });
    expect(webhookTraceNextStep(named, null)).toEqual({ cursor: 2000, runId: "wh-9" });
    // Answering with events ends the walk: there is nothing left to ask.
    expect(webhookTraceNextStep(trace({ events: [ev("message", { content: "hi" }, 11)] }), "wh-9")).toBeNull();
  });

  it("stops when the run it already asked about has produced nothing", () => {
    // Same run id, still no events: asking again is the same question. Spinning here would turn
    // one refresh into a loop against the engine.
    expect(webhookTraceNextStep(trace({ webhookId: "wh-9" }), "wh-9")).toBeNull();
    // No run named at all: nothing to read, and nothing to walk to.
    expect(webhookTraceNextStep(trace({ webhookId: null }), null)).toBeNull();
    // A finished run is answered even when its event list is empty.
    expect(webhookTraceNextStep(trace({ finished: true }), null)).toBeNull();
    expect(webhookTraceNextStep(trace({ events: [ev("finished", { success: true }, 11)] }), null)).toBeNull();
  });

  it("bounds the walk so a refresh cannot become a page-through", () => {
    // Two requests reach a run (name it, read it); the cap leaves one spare for an engine that
    // adds a step, and stops the walk before it becomes a loop over the twenty stored runs.
    expect(WEBHOOK_TRACE_MAX_STEPS).toBeGreaterThanOrEqual(2);
    expect(WEBHOOK_TRACE_MAX_STEPS).toBeLessThan(20);
  });
});
