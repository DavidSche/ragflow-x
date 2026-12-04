/**
 * Webhook outlet – the vocabulary shared by the panel and its tests (doc/372).
 *
 * Everything here is a *reading* of something the engine (or the canvas DSL) already said.
 * None of it decides whether a call may proceed: the engine owns that, through the per-user
 * credential in the URL and the canvas's own `mode`/`methods`/`security`/`schema`.
 *
 * The four readings that will go wrong if they are written the convenient way:
 *
 *   a. `readWebhookAnswer` names which of the four shapes actually arrived instead of assuming
 *      one. `Immediately` mode exists so a canvas can answer `"ok"` or an HTML fragment,
 *      `Streaming` mode's `{message, success, code: 200}` is not the engine envelope, and the
 *      gateway's own `{code, message, trace_id}` refusal is a third vocabulary — `code` means a
 *      different thing in each, so guessing turns a good run into a refusal or a 502 into "the
 *      engine said no".
 *   b. `readWebhookTrace` keeps a missing `next_since_ts` as `null` instead of substituting
 *      `Date.now()`. A client-invented cursor asks the engine a different question (its trace
 *      timestamps are server clock), and the symptom is silence, not an error.
 *   c. `traceVerdict` only calls a run successful on the engine's own terminal `finished` event
 *      with `success: true`. Events without `finished` mean "still running"; no events at all
 *      means "nothing recorded" — so silence is never dressed up as either outcome.
 *   c2. `readWebhookTrace` reports `isTest` instead of assuming the run was a test. The engine
 *      traces production `Immediately` runs too (the caller got its template before the canvas
 *      ran, so the trace is the only record) and does not trace production `Streaming` runs (the
 *      answer went to the caller). "Who called" is therefore a fact on the run, not a guess.
 *   d. `maskCredential` is the only place a credential is ever printed, and the unmasked form
 *      exists for exactly one render (the caller copied it) — not because the UI is shy.
 */

/** What `POST /agents/:id/webhook/credentials` grants, as the gateway relays it. */
export interface WebhookCredentialGrant {
  credential: string;
  /** Rewritten by the gateway to its own origin; the engine's own spelling points at itself. */
  webhook_url: string;
  /** Any further field the engine added. Relayed, never invented. */
  extra: Record<string, unknown>;
}

/** One engine trace event: `message` / `error` / `cancelled` / `finished` / … */
export interface WebhookTraceEvent {
  kind: string;
  data: unknown;
  messageId: string;
  sessionId: string;
  ts: number;
}

/** `GET /agents/:id/webhook/logs` — one polling step, as the engine shapes it. */
export interface WebhookTrace {
  webhookId: string | null;
  events: WebhookTraceEvent[];
  /**
   * The engine's own cursor for the next poll. `null` when it did not send a usable number:
   * the panel may then show the events it has, but must not ask again on its own.
   */
  nextSinceTS: number | null;
  finished: boolean;
  /**
   * Whether an operator's Test button started this run; `null` when the engine did not say.
   *
   * The engine writes `is_test` on the run, not on the poll request, so one list never mixes the
   * two audiences up. It is `null` rather than `false` against an engine that predates the field,
   * because "no field" is not "a customer called us" — that is the same distinction as
   * `nextSinceTS`.
   */
  isTest: boolean | null;
}

/** The engine's `{code, message, data}` envelope. */
export interface EngineEnvelope {
  code: number;
  message: string;
  data: unknown;
}

/**
 * `Streaming` mode's answer: the canvas's own aggregate, not the engine envelope.
 *
 * The two shapes are told apart structurally, not by trust: this answer carries `success` +
 * `task_id` + `session_id`, which the envelope never does, and it is checked *before* the
 * envelope because both carry a `code`. (`data` cannot be the marker in either direction: it is
 * unconditional in the deployed build — `_rc3` `internal/common/http.go:721`, `Data interface{}`
 * — and `omitempty` on upstream main — `internal/common/response.go:35` — so a refusal usually
 * has no `data` at all.) It matters because `code` means
 * two different things in them — "engine envelope code, 0 is good" versus "the HTTP status this
 * run ended with, 200 is good" — so reading one as the other turns a successful run into a
 * refusal (`code: 200` ≠ 0) or a refusal into a success.
 */
export interface WebhookCanvasAnswer {
  message: string;
  success: boolean;
  sessionId: string;
}

/**
 * The gateway's own refusal (`response.Fail`): `{code, message, trace_id}`, no `data`.
 *
 * Its `code` sits in the gateway's 5xxxx space (e.g. 50266 "the engine is unreachable"), which is
 * *not* the engine's 1xx/4xx space: confusing the two is how "the engine refused your call" gets
 * written over "we could not reach the engine". `trace_id` is the marker — the engine never sends
 * one — and it is the string support actually needs.
 */
export interface WebhookGatewayFailure {
  code: number;
  message: string;
  traceId: string;
}

/** What one `/webhook/test` answer turned out to be. */
export type WebhookAnswer =
  | { kind: "envelope"; envelope: EngineEnvelope }
  | { kind: "canvas"; answer: WebhookCanvasAnswer }
  | { kind: "gateway"; failure: WebhookGatewayFailure }
  | { kind: "text"; text: string };

/** What one webhook answer proved. Four answers, because three of them are not "passed". */
export type WebhookTraceVerdict = "success" | "failed" | "interrupted" | "running" | "empty";

/** How the canvas's Begin node is configured, as far as this panel needs to know. */
export interface WebhookBinding {
  componentId: string;
  /** Empty means the engine accepts every method (its own default, not "nothing allowed"). */
  methods: string[];
  /** The single media type the engine compares the header to; `""` = not configured. */
  contentType: string;
  executionMode: string;
  /** Keys the canvas declared, so a test body can be read against them. */
  parameters: { query: string[]; headers: string[]; body: string[] };
  requiredBody: string[];
}

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value);

/** `JSON.parse` that answers `null` instead of throwing on the many non-JSON answers. */
const parseJSONObject = (text: string): Record<string, unknown> | null => {
  try {
    const parsed: unknown = JSON.parse(text);
    return isRecord(parsed) ? parsed : null;
  } catch {
    return null;
  }
};

const asString = (value: unknown): string => (typeof value === "string" ? value : "");

const asFiniteNumber = (value: unknown): number | null => {
  if (typeof value === "number" && Number.isFinite(value)) return value;
  // `since_ts` travels as a float over JSON; a string is the engine being loose, not a new type.
  if (typeof value === "string" && value.trim() !== "") {
    const parsed = Number(value);
    if (Number.isFinite(parsed)) return parsed;
  }
  return null;
};

/**
 * Read one engine envelope.
 *
 * `null` is a verdict, not a failure: it says "these bytes are not an envelope", and the caller
 * prints them verbatim. A canvas in `Immediately` mode answers with its own `body_template`, so
 * this happens on the success path.
 *
 * Callers must rule out the other two vocabularies first (`trace_id` → gateway, boolean
 * `success` → canvas aggregate): all three carry `code`, so `code` alone cannot name the shape.
 *
 * The first version of this function used "has a `data` key" as the envelope marker, read off the
 * deployed engine (`_rc3` `internal/common/http.go:721`, `Data interface{}` tagged `json:"data"`
 * with no `omitempty`). Upstream main has since tagged it `json:"data,omitempty"`
 * (`internal/common/response.go:35`), so every *refusal* — exactly the answers this panel exists
 * to explain — arrives without that key. The version-specific marker is gone; what remains is the
 * shape the engine has in both versions: a numeric `code`, a `message`, and neither a boolean
 * `success` nor a `trace_id`.
 */
export function readEngineEnvelope(parsed: Record<string, unknown> | null): EngineEnvelope | null {
  if (!parsed) return null;
  if (typeof parsed.code !== "number") return null;
  if (typeof parsed.success === "boolean") return null;
  if (typeof parsed.trace_id === "string") return null;
  return {
    code: parsed.code,
    message: asString(parsed.message),
    data: parsed.data,
  };
}

/**
 * The gates a webhook can be refused at, as the engine names them on the *test* route only.
 *
 * A production caller only ever gets the sentence, deliberately: naming which gate refused you
 * tells an unauthenticated prober whether the canvas has a Begin node, whether its security is
 * blank, and what the configured method is. An operator pressing Test already knows all of that.
 *
 * The list is closed on purpose. An unknown string is not forwarded to a lookup table (which
 * would print a missing-key key name at the reader); it degrades to "the engine said no" plus the
 * engine's own sentence, which is always shown anyway.
 */
export const WEBHOOK_REFUSAL_REASONS = [
  "begin_missing",
  "begin_mode_not_webhook",
  "security_fail_closed",
  "security_rejected",
  "method_not_allowed",
  "content_type_mismatch",
  "schema_invalid",
  "response_invalid",
] as const;

export type WebhookRefusalReason = (typeof WEBHOOK_REFUSAL_REASONS)[number];

/** Read `data.reason` off a refusal, or `null` when the engine named a gate we do not know. */
export function refusalReason(data: unknown): WebhookRefusalReason | null {
  if (!isRecord(data)) return null;
  const named = data.reason;
  if (typeof named !== "string") return null;
  const known = WEBHOOK_REFUSAL_REASONS.find((reason) => reason === named);
  return known ?? null;
}

/**
 * Read one `/webhook/test` answer without deciding which shape it should have been.
 *
 * Three shapes reach this function and each one is a legitimate answer: the engine envelope
 * (`Webhook not configured for this agent.`, `missing required field: …`), `Streaming` mode's
 * canvas aggregate, or the raw bytes a canvas chose in `Immediately` mode — `"ok"`, HTML, a
 * status code and nothing else. The panel prints whichever it got, and the *trace* is what says
 * whether the run worked.
 */
export function readWebhookAnswer(text: string): WebhookAnswer {
  const parsed = parseJSONObject(text);
  if (parsed) {
    // Order matters: the gateway and the canvas aggregate are recognised by keys the engine
    // envelope never has, then whatever is left with a numeric `code` is the envelope.
    if (typeof parsed.code === "number" && typeof parsed.trace_id === "string") {
      return {
        kind: "gateway",
        failure: {
          code: parsed.code,
          message: asString(parsed.message),
          traceId: parsed.trace_id,
        },
      };
    }
    if (typeof parsed.success === "boolean") {
      return {
        kind: "canvas",
        answer: {
          message: asString(parsed.message),
          success: parsed.success,
          sessionId: asString(parsed.session_id) || asString(parsed.task_id),
        },
      };
    }
    const envelope = readEngineEnvelope(parsed);
    if (envelope) return { kind: "envelope", envelope };
  }
  return { kind: "text", text };
}

/** Read the one-time credential grant. `null` means the envelope carried no credential. */
export function readCredentialGrant(data: unknown): WebhookCredentialGrant | null {
  if (!isRecord(data)) return null;
  const credential = asString(data.credential);
  if (credential === "") return null;
  const { credential: _credential, webhook_url: webhookURL, ...extra } = data;
  return { credential, webhook_url: asString(webhookURL), extra };
}

/**
 * Read one polling step of the webhook trace.
 *
 * Lenient about `events` (a missing list is "no events yet" — the engine sends `[]`), strict
 * about the cursor: a trace whose `next_since_ts` is not a finite number keeps `null` there so
 * the panel cannot poll with a value it made up.
 */
export function readWebhookTrace(data: unknown): WebhookTrace | null {
  if (!isRecord(data)) return null;
  const rawEvents = Array.isArray(data.events) ? data.events : [];
  const events: WebhookTraceEvent[] = rawEvents.filter(isRecord).map((event) => ({
    kind: asString(event.event),
    data: event.data,
    messageId: asString(event.message_id),
    sessionId: asString(event.session_id) || asString(event.task_id),
    ts: asFiniteNumber(event.ts) ?? 0,
  }));
  return {
    webhookId: asString(data.webhook_id) === "" ? null : asString(data.webhook_id),
    events,
    nextSinceTS: asFiniteNumber(data.next_since_ts),
    finished: data.finished === true,
    isTest: typeof data.is_test === "boolean" ? data.is_test : null,
  };
}

/**
 * How many requests one refresh may spend before it shows what it has.
 *
 * The engine answers one run per step, not a page of runs: two steps reach a run's events (the
 * first names the run, the second reads it). Three leaves room for one engine version that adds
 * a step, and stops a walk that keeps answering "here is another run id" from turning a refresh
 * into a loop over the twenty runs the store keeps.
 */
export const WEBHOOK_TRACE_MAX_STEPS = 3;

/**
 * The cursor that asks "how did the last run go".
 *
 * The engine reads it in three ways: no `since_ts` is a live tail (a cursor from now, no run),
 * `0` is the newest run in the store, and anything above `0` is "the run after this cursor". Only
 * the last two are read here, and `0` is the only value the panel is allowed to choose: every
 * other cursor has to come back from the engine.
 */
export const WEBHOOK_TRACE_FIRST_READ = 0;

/** One request of a trace walk: the cursor to send, and the run to address (or none). */
export interface WebhookTraceStep {
  cursor: number | null;
  runId: string | null;
}

/**
 * The first request of a walk.
 *
 * With nothing on screen the panel asks the engine's first question — no cursor, no run — which
 * the engine answers with *the newest run*: the one an operator opening the panel came to read.
 * With a run on screen the walk continues from its cursor and asks for the run *after* it, which
 * is what a refresh means once you have read one.
 */
export function webhookTraceWalkStart(shown: WebhookTrace | null): WebhookTraceStep {
  // "Nothing on screen yet" and "no cursor in the engine's answer" are different: the first is a
  // question about the newest run, the second is a cursor the engine refused to give. Sending 0
  // asks the first (it is not a timestamp - it is the store's own beginning); sending nothing
  // would ask a third question, "a live tail from now", and come back with no run at all.
  if (shown === null) return { cursor: WEBHOOK_TRACE_FIRST_READ, runId: null };
  return { cursor: shown.nextSinceTS, runId: null };
}

/**
 * The next request of a walk, or `null` when this walk has its answer.
 *
 * `asked` is the run id the previous request carried, and it is what separates the two ways a
 * step can come back empty: a run the panel has not read yet (the engine named it, its events are
 * one request away) and a run the panel already asked for (it exists and has produced nothing —
 * asking again is the same question). Without that distinction a first read shows "no events" for
 * a run that is sitting right there in the store, which is the panel inventing an empty log.
 */
export function webhookTraceNextStep(trace: WebhookTrace, asked: string | null): WebhookTraceStep | null {
  if (trace.events.length > 0 || trace.finished) return null;
  if (trace.webhookId === null) return null;
  if (trace.webhookId === asked) return null;
  return { cursor: trace.nextSinceTS, runId: trace.webhookId };
}

/**
 * The one-line verdict of a trace.
 *
 * The engine's `finished` event carries `{success}` and is appended last; an `error` or
 * `cancelled` event is appended *before* it, so this reads the terminal event first and falls
 * back to the failure events only when there is no terminal one. `finished: true` with no
 * terminal event is the engine telling us the run ended and not how — that is `failed`, because
 * a trace that cannot say "success" has not said it.
 */
export function traceVerdict(trace: WebhookTrace): WebhookTraceVerdict {
  for (let index = trace.events.length - 1; index >= 0; index -= 1) {
    const event = trace.events[index];
    if (event.kind === "finished") {
      return isRecord(event.data) && event.data.success === true ? "success" : "failed";
    }
    if (event.kind === "cancelled" || event.kind === "interrupted") return "interrupted";
    if (event.kind === "error") return "failed";
  }
  if (trace.finished) return "failed";
  return trace.events.length > 0 ? "running" : "empty";
}

/**
 * The engine's own sentence for a failed / interrupted run, or `""` when it gave none.
 *
 * Gated on the verdict rather than on "the first failure-ish event I can find": the engine
 * appends the `error` event *first* and the terminal `finished` event last, so a scan that stops
 * at `finished` returns nothing for the shape that actually occurs. A run that ended successfully
 * also has no reason to show, whatever came before.
 */
export function traceFailureReason(trace: WebhookTrace): string {
  const verdict = traceVerdict(trace);
  if (verdict !== "failed" && verdict !== "interrupted") return "";
  for (let index = trace.events.length - 1; index >= 0; index -= 1) {
    const event = trace.events[index];
    if (event.kind !== "error" && event.kind !== "cancelled" && event.kind !== "interrupted") continue;
    if (!isRecord(event.data)) continue;
    const message = asString(event.data.message) || asString(event.data.reason);
    if (message !== "") return message;
  }
  // Some terminal events carry the sentence themselves (`finished` with `success: false`).
  const last = trace.events[trace.events.length - 1];
  if (last && isRecord(last.data)) return asString(last.data.message);
  return "";
}

/** The last assistant text the trace carries, for the "it ran, here is what it said" line. */
export function traceAnswerText(trace: WebhookTrace): string {
  let text = "";
  for (const event of trace.events) {
    if (event.kind !== "message" || !isRecord(event.data)) continue;
    const content = asString(event.data.content);
    if (content !== "") text = content;
  }
  return text;
}

/**
 * Print a webhook URL with its credential hidden.
 *
 * The credential is the whole authentication of a production webhook, so it is masked wherever
 * a URL is laid out (badges, tables, clipboard previews). `reveal` is passed only while the
 * operator has the one-time grant on screen.
 */
export function maskCredential(url: string, reveal = false): string {
  if (reveal) return url;
  const marker = "credential=";
  const start = url.indexOf(marker);
  if (start < 0) return url;
  const valueStart = start + marker.length;
  const next = url.indexOf("&", valueStart);
  const valueEnd = next < 0 ? url.length : next;
  if (valueEnd === valueStart) return url;
  return `${url.slice(0, valueStart)}${"•".repeat(Math.min(12, valueEnd - valueStart))}${url.slice(valueEnd)}`;
}

/** `true` when the canvas's Begin is a Webhook Begin, i.e. the engine will accept a trigger. */
export function webhookBinding(dsl: unknown): WebhookBinding | null {
  if (!isRecord(dsl) || !isRecord(dsl.components)) return null;
  for (const [componentId, component] of Object.entries(dsl.components)) {
    if (!isRecord(component) || !isRecord(component.obj)) continue;
    const { component_name: name, params } = component.obj;
    if (name !== "Begin" || !isRecord(params)) continue;
    // `mode` is compared case-insensitively: canvases saved before doc/370 carry `"webhook"`,
    // and the engine accepts those (it folds the case itself), so the panel must not claim
    // they are unconfigured.
    if (asString(params.mode).toLowerCase() !== "webhook") continue;
    const schema = isRecord(params.schema) ? params.schema : {};
    const declared = (section: unknown): { keys: string[]; required: string[] } => {
      // Two shapes reach here: the engine's JSON-Schema (what is saved) and the row list the
      // inspector edits (what a canvas looks like before the save that converts it).
      if (isRecord(section) && isRecord(section.properties)) {
        return {
          keys: Object.keys(section.properties),
          required: Array.isArray(section.required) ? section.required.map(asString) : [],
        };
      }
      if (Array.isArray(section)) {
        const rows = section.filter(isRecord);
        return {
          keys: rows.map((row) => asString(row.key)).filter((key) => key !== ""),
          required: rows.filter((row) => row.required === true).map((row) => asString(row.key)),
        };
      }
      return { keys: [], required: [] };
    };
    const body = declared(schema.body);
    return {
      componentId,
      methods: Array.isArray(params.methods) ? params.methods.map(asString).filter((m) => m !== "") : [],
      contentType: Array.isArray(params.content_types)
        ? asString(params.content_types[0])
        : asString(params.content_types),
      executionMode: asString(params.execution_mode),
      parameters: {
        query: declared(schema.query).keys,
        headers: declared(schema.headers).keys,
        body: body.keys,
      },
      requiredBody: body.required,
    };
  }
  return null;
}

/**
 * Which body keys a test body is missing, judged against the canvas's own declaration.
 *
 * This is a *warning*, never a gate: the panel reads the DSL it has, the engine reads the DSL it
 * stored, and the two can differ by one unsaved edit. A panel that refused to send would be
 * answering a question the engine already answers (`missing required field: …`).
 */
export function missingRequiredBody(binding: WebhookBinding | null, bodyText: string): string[] {
  if (!binding || binding.requiredBody.length === 0) return [];
  let parsed: unknown;
  try {
    parsed = JSON.parse(bodyText);
  } catch {
    return [];
  }
  if (!isRecord(parsed)) return [];
  return binding.requiredBody.filter((key) => !(key in parsed));
}
