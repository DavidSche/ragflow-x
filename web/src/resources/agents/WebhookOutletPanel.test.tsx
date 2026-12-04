/**
 * Guards for WebhookOutletPanel (doc/372).
 *
 * The panel's job is narrow and every one of its mistakes is silent, so each test below picks
 * the fixture where the wrong implementation still renders something plausible:
 *
 *  * "the address exists only while it is on screen" — issue, close, reopen: a panel that
 *    cached the grant (localStorage, a module-level variable) shows the URL and the honest one
 *    shows the issue button. Nothing else distinguishes them.
 *  * "masked by default" — the URL is on screen either way; only the credential characters
 *    differ.
 *  * "no address is invented" — a grant without `webhook_url` must print the refusal sentence;
 *    a panel that falls back to `window.location.origin` renders a URL here.
 *  * "an Immediately answer is not an envelope" — the body `ok` must be printed verbatim; a
 *    reader that insisted on JSON prints "invalid answer" for a working webhook.
 *  * "the cursor is the server's" — the refresh after a cursor-less answer must carry no
 *    `since_ts`; substituting `Date.now()` also renders fine, and only the request body tells.
 *  * "no verdict from silence" — events without `finished` are "running", empty is "empty", and
 *    only `finished + success:true` is "success".
 *  * "the permission is four-way" — denied prints a sentence, unknown prints a different one,
 *    and neither shows the control.
 *  * "regenerate says it invalidates first" — the dialog is the only place that sentence lives,
 *    and no POST may happen before the click on confirm.
 *  * "a missing required body key is a warning" — the send button stays enabled and the request
 *    still goes out, because the engine already answers that question.
 */
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { TEST_CONTENT_TYPES, WebhookOutletPanel } from "./WebhookOutletPanel";

const mocks = vi.hoisted(() => ({
  request: vi.fn(),
  post: vi.fn(),
  notify: vi.fn(),
  permissions: { manage: true, execute: true, read: true } as Record<string, boolean>,
  permissionError: null as Error | null,
  clipboard: vi.fn(),
}));

/**
 * Keys whose *text* the assertions depend on get a template here; every other key comes back
 * as itself (that is the style the other panel tests use, and it keeps the failure readable).
 * Substitution is what makes "the panel passed the key it read" visible: without a template an
 * implementation that dropped `keys` or `traceId` renders the same string.
 */
const TEMPLATES: Record<string, string> = {
  "agents.webhook_outlet_methods": "accepts %{methods}",
  "agents.webhook_outlet_test_envelope_refused": "refused %{code}",
  "agents.webhook_outlet_test_gateway_failed": "gateway %{code}",
  "agents.webhook_outlet_test_missing_required": "missing %{keys}",
  "agents.webhook_outlet_test_trace_id": "trace %{traceId}",
  // The visibility note is static text; it is in the map so the assertion below reads a
  // sentence instead of a key, and so a panel that stops rendering it fails loudly.
  "agents.webhook_outlet_trace_visible_to_readers": "readable by whoever can read this canvas",
};

const translate = (key: string, options?: Record<string, unknown>) => {
  const template = TEMPLATES[key] ?? key;
  if (!options) return template;
  return Object.entries(options).reduce(
    (text, [name, value]) => (name === "_" ? text : text.replace(`%{${name}}`, String(value))),
    template,
  );
};

vi.mock("ra-core", () => ({
  useNotify: () => mocks.notify,
  useTranslate: () => translate,
  useCanAccess: ({ action }: { action: string }) => ({
    // A lookup that failed never grants: `error` is what the panel must read, not absence.
    canAccess: mocks.permissionError ? false : mocks.permissions[action] === true,
    isPending: false,
    error: mocks.permissionError,
  }),
}));

vi.mock("@/lib/api", () => ({
  api: { request: mocks.request, post: mocks.post },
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

const AGENT_ID = "agent-1";
const URL_ONE = "https://gw.example.com/api/v1/agents/agent-1/webhook?credential=cap-one-secret";
const MASKED_ONE = "https://gw.example.com/api/v1/agents/agent-1/webhook?credential=" + "•".repeat(12);

/** The engine envelope the logs route relays. */
const logsEnvelope = (data: unknown, code = 0, message = "ok") => ({
  status: 200,
  data: JSON.stringify({ code, message, data }),
});

const traceData = (overrides: Record<string, unknown> = {}) => ({
  webhook_id: "wh-1",
  events: [],
  next_since_ts: 1000,
  finished: false,
  is_test: true,
  ...overrides,
});

const webhookDsl = (params: Record<string, unknown> = {}) => ({
  components: {
    begin: { obj: { component_name: "Begin", params: { mode: "Webhook", ...params } } },
  },
});

const issueGrant = (url = URL_ONE) =>
  mocks.post.mockResolvedValue({ data: { code: 0, data: { credential: "cap-one-secret", webhook_url: url } } });

const logsCalls = () => mocks.request.mock.calls.filter(([config]) => String(config.url).endsWith("/webhook/logs"));

type FakeEvent = { event: string; ts: number; data?: Record<string, unknown> };
type FakeRun = { startTS: number; events: FakeEvent[]; isTest?: boolean };

const event = (ts: number, kind: string, data?: Record<string, unknown>): FakeEvent => ({ event: kind, ts, data });
const message = (ts: number, content: string) => event(ts, "message", { content });
const error = (ts: number, reason: string) => event(ts, "error", { message: reason });
const finished = (ts: number, success: boolean) => event(ts, "finished", { success });

const run = (startTS: number, events: FakeEvent[], extra: { isTest?: boolean } = {}): FakeRun => ({
  startTS,
  events,
  ...extra,
});

/**
 * The engine's trace store, as far as this panel can see it.
 *
 * It models the two questions the logs route answers and nothing else: *"name me the next run"*
 * (no `webhook_id`, a run comes back as an id with no events) and *"describe this run"*
 * (a `webhook_id`, events come back). Writing the protocol once here is what lets each test
 * below state only the runs it cares about — a per-test `mockResolvedValueOnce` chain silently
 * encodes the protocol a second time, and the two encodings disagree the day it changes.
 *
 * `oldestFirst` reproduces an engine that reads "no cursor" as "from the beginning" (doc/373
 * §2): the newest-first answer is the one this panel is written against, and refresh has to keep
 * working on the other.
 */
const installEngine = (
  runs: FakeRun[],
  options: { oldestFirst?: boolean; omitCursor?: boolean } = {},
) => {
  mocks.request.mockImplementation((config: { url: string; params?: Record<string, string> }) => {
    if (!String(config.url).endsWith("/webhook/logs")) return Promise.resolve(logsEnvelope(traceData()));
    const params = config.params ?? {};
    const asked = params.webhook_id;
    if (asked !== undefined) {
      const selected = runs.find((candidate) => `run-${candidate.startTS}` === asked);
      if (!selected) {
        // A run the store no longer keeps: the engine ends the walk instead of replaying.
        return Promise.resolve(logsEnvelope({ webhook_id: asked, events: [], next_since_ts: 0, finished: true }));
      }
      const cursor = params.since_ts === undefined ? null : Number(params.since_ts);
      const events = selected.events.filter((item) => cursor === null || item.ts > cursor);
      const last = events.length > 0 ? events[events.length - 1].ts : cursor;
      return Promise.resolve(
        logsEnvelope({
          webhook_id: asked,
          events,
          next_since_ts: options.omitCursor ? undefined : last,
          finished: selected.events.some((item) => item.event === "finished"),
          is_test: selected.isTest,
        }),
      );
    }
    if (params.since_ts === undefined) {
      // No cursor asks a third question: "a live tail from now". The engine answers with a
      // cursor and no run - the panel has asked for nothing that has happened yet.
      return Promise.resolve(
        logsEnvelope({ webhook_id: null, events: [], next_since_ts: options.omitCursor ? undefined : 9e9, finished: false }),
      );
    }
    const cursor = Number(params.since_ts);
    // `0` is the sentinel for "the newest run in the store"; anything above it walks forward. An
    // engine that predates the distinction answers `0` by walking - hence `oldestFirst`.
    const next =
      cursor === 0
        ? options.oldestFirst
          ? runs[0]
          : runs[runs.length - 1]
        : runs.find((candidate) => candidate.startTS > cursor);
    if (!next) {
      return Promise.resolve(
        logsEnvelope({
          webhook_id: null,
          events: [],
          next_since_ts: options.omitCursor ? undefined : cursor,
          finished: false,
        }),
      );
    }
    return Promise.resolve(
      logsEnvelope({
        webhook_id: `run-${next.startTS}`,
        events: [],
        next_since_ts: options.omitCursor ? undefined : next.startTS,
        finished: false,
        is_test: next.isTest,
      }),
    );
  });
};

const renderPanel = (dsl: unknown = webhookDsl()) =>
  render(<WebhookOutletPanel agentId={AGENT_ID} dsl={dsl} />);

beforeEach(() => {
  mocks.request.mockReset();
  mocks.post.mockReset();
  mocks.notify.mockReset();
  mocks.clipboard.mockReset();
  mocks.permissions = { manage: true, execute: true, read: true };
  mocks.permissionError = null;
  mocks.request.mockResolvedValue(logsEnvelope(traceData()));
  mocks.clipboard.mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", {
    value: { writeText: mocks.clipboard },
    configurable: true,
  });
});

describe("WebhookOutletPanel – the one-time address", () => {
  it("shows the address masked, reveals it on demand, and copies the real one", async () => {
    issueGrant();
    renderPanel();
    await userEvent.click(await screen.findByTestId("webhook-credential-issue"));

    const field = (await screen.findByTestId("webhook-credential-url")) as HTMLInputElement;
    // Masked by default: the credential is the whole authentication of a production webhook.
    expect(field.value).toBe(MASKED_ONE);
    expect(field.value).not.toContain("cap-one-secret");

    await userEvent.click(screen.getByTestId("webhook-credential-reveal"));
    expect((screen.getByTestId("webhook-credential-url") as HTMLInputElement).value).toBe(URL_ONE);

    // Copy takes the real URL even while it is masked on screen.
    await userEvent.click(screen.getByTestId("webhook-credential-reveal"));
    await userEvent.click(screen.getByTestId("webhook-credential-copy"));
    await waitFor(() => expect(mocks.clipboard).toHaveBeenCalledWith(URL_ONE));
  });

  it("forgets the address when the panel is closed, instead of caching it", async () => {
    issueGrant();
    const first = renderPanel();
    await userEvent.click(await screen.findByTestId("webhook-credential-issue"));
    await screen.findByTestId("webhook-credential-url");
    first.unmount();

    // A second mount is a fresh reader: the engine keeps only a hash and the gateway keeps no
    // copy, so the only honest thing to offer is "issue one".
    renderPanel();
    expect(await screen.findByTestId("webhook-credential-issue")).toBeTruthy();
    expect(screen.queryByTestId("webhook-credential-url")).toBeNull();
  });

  it("says the engine returned no address rather than assembling one", async () => {
    issueGrant("");
    renderPanel();
    await userEvent.click(await screen.findByTestId("webhook-credential-issue"));

    expect(await screen.findByTestId("webhook-credential-no-url")).toBeTruthy();
    expect(screen.queryByTestId("webhook-credential-url")).toBeNull();
    expect(screen.queryByTestId("webhook-credential-copy")).toBeNull();
  });

  it("reports a grant without a credential as an unrecoverable answer, not as success", async () => {
    mocks.post.mockResolvedValue({ data: { code: 0, data: { webhook_url: URL_ONE } } });
    renderPanel();
    await userEvent.click(await screen.findByTestId("webhook-credential-issue"));

    expect((await screen.findByTestId("webhook-credential-error")).textContent).toBe(
      "agents.webhook_outlet_issue_no_credential",
    );
    expect(screen.queryByTestId("webhook-credential-url")).toBeNull();
  });

  it("warns that a new address invalidates the old one, and only then re-issues", async () => {
    issueGrant();
    renderPanel();
    await userEvent.click(await screen.findByTestId("webhook-credential-issue"));
    await screen.findByTestId("webhook-credential-url");

    await userEvent.click(screen.getByTestId("webhook-credential-regenerate"));
    // The sentence is the safeguard: the engine upserts on (canvas, user, tenant).
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("agents.webhook_outlet_regenerate_message")).toBeTruthy();
    expect(mocks.post).toHaveBeenCalledTimes(1);

    await userEvent.click(within(dialog).getByText("agents.webhook_outlet_regenerate"));
    await waitFor(() => expect(mocks.post).toHaveBeenCalledTimes(2));
  });
});

describe("WebhookOutletPanel – the test trigger", () => {
  it("prints an Immediately answer verbatim instead of calling it unreadable", async () => {
    mocks.request.mockImplementation((config: { url: string }) =>
      String(config.url).endsWith("/webhook/test")
        ? Promise.resolve({ status: 200, data: "ok" })
        : Promise.resolve(logsEnvelope(traceData())),
    );
    renderPanel();

    await userEvent.click(await screen.findByTestId("webhook-test-send"));

    expect((await screen.findByTestId("webhook-test-result-status")).textContent).toBe("HTTP 200");
    expect(screen.getByTestId("webhook-test-result-text").textContent).toBe("ok");
    expect(screen.queryByTestId("webhook-test-result-envelope")).toBeNull();
    // A status and a body are not a receipt; the panel says where the verdict lives.
    expect(screen.getByTestId("webhook-test-result-not-receipt").textContent).toBe(
      "agents.webhook_outlet_test_not_receipt",
    );
  });

  it("reads a Streaming aggregate as the canvas answering, not as the engine refusing", async () => {
    mocks.request.mockImplementation((config: { url: string }) =>
      String(config.url).endsWith("/webhook/test")
        ? Promise.resolve({
            status: 200,
            data: JSON.stringify({ code: 200, message: "order ok", success: true, task_id: "s1", session_id: "s1" }),
          })
        : Promise.resolve(logsEnvelope(traceData())),
    );
    renderPanel();

    await userEvent.click(await screen.findByTestId("webhook-test-send"));

    const canvas = await screen.findByTestId("webhook-test-result-canvas");
    expect(canvas.textContent).toContain("agents.webhook_outlet_test_canvas_ran");
    expect(canvas.textContent).toContain("order ok");
    // `code: 200` must not be read as a non-zero envelope code.
    expect(screen.queryByTestId("webhook-test-result-envelope")).toBeNull();
  });

  it("prints the engine's own sentence when it refuses, code included", async () => {
    mocks.request.mockImplementation((config: { url: string }) =>
      String(config.url).endsWith("/webhook/test")
        ? Promise.resolve({ status: 200, data: JSON.stringify({ code: 102, message: "Webhook not configured for this agent.", data: null }) })
        : Promise.resolve(logsEnvelope(traceData())),
    );
    renderPanel();

    await userEvent.click(await screen.findByTestId("webhook-test-send"));

    const envelope = await screen.findByTestId("webhook-test-result-envelope");
    expect(envelope.getAttribute("data-code")).toBe("102");
    expect(envelope.textContent).toContain("refused 102");
    expect(envelope.textContent).toContain("Webhook not configured for this agent.");
  });

  it("turns the test route's refusal reason into the fix, next to the engine's own sentence", async () => {
    mocks.request.mockImplementation((config: { url: string }) =>
      String(config.url).endsWith("/webhook/test")
        ? Promise.resolve({
            status: 200,
            data: JSON.stringify({
              code: 102,
              message: "webhook begin mode is not Webhook",
              data: { reason: "begin_mode_not_webhook" },
            }),
          })
        : Promise.resolve(logsEnvelope(traceData())),
    );
    renderPanel();

    await userEvent.click(await screen.findByTestId("webhook-test-send"));

    const reason = await screen.findByTestId("webhook-test-result-reason");
    expect(reason.getAttribute("data-reason")).toBe("begin_mode_not_webhook");
    // The advice names the fix; the engine's sentence is still there, unedited.
    expect(reason.textContent).toBe("agents.webhook_outlet_reason_begin_mode_not_webhook");
    expect(screen.getByTestId("webhook-test-result-envelope").textContent).toContain(
      "webhook begin mode is not Webhook",
    );
  });

  it("shows no advice for a reason it does not know, and none at all for a production refusal", async () => {
    // A production caller never receives `data.reason` (the engine keeps the gate private), so the
    // panel must be complete without it — and a new engine reason must not surface as a raw key.
    mocks.request.mockImplementation((config: { url: string }) =>
      String(config.url).endsWith("/webhook/test")
        ? Promise.resolve({
            status: 200,
            data: JSON.stringify({ code: 102, message: "refused", data: { reason: "brand_new_gate" } }),
          })
        : Promise.resolve(logsEnvelope(traceData())),
    );
    renderPanel();

    await userEvent.click(await screen.findByTestId("webhook-test-send"));

    expect(await screen.findByTestId("webhook-test-result-envelope")).toBeTruthy();
    expect(screen.queryByTestId("webhook-test-result-reason")).toBeNull();
  });

  it("keeps a gateway 502 apart from an engine refusal, and shows the trace id", async () => {
    mocks.request.mockImplementation((config: { url: string }) =>
      String(config.url).endsWith("/webhook/test")
        ? Promise.resolve({ status: 502, data: JSON.stringify({ code: 50266, message: "engine unreachable", trace_id: "req-77" }) })
        : Promise.resolve(logsEnvelope(traceData())),
    );
    renderPanel();

    await userEvent.click(await screen.findByTestId("webhook-test-send"));

    const gateway = await screen.findByTestId("webhook-test-result-gateway");
    expect(gateway.getAttribute("data-code")).toBe("50266");
    expect(gateway.textContent).toContain("engine unreachable");
    expect(screen.getByTestId("webhook-test-result-trace").textContent).toContain("req-77");
  });

  it("warns about a declared-but-missing body key without refusing to send", async () => {
    mocks.request.mockImplementation((config: { url: string }) =>
      String(config.url).endsWith("/webhook/test")
        ? Promise.resolve({ status: 400, data: JSON.stringify({ code: 400, message: "body missing required field: order_id", data: null }) })
        : Promise.resolve(logsEnvelope(traceData())),
    );
    renderPanel(
      webhookDsl({
        schema: { body: { type: "object", properties: { order_id: { type: "string" } }, required: ["order_id"] } },
      }),
    );

    const warning = await screen.findByTestId("webhook-test-missing-required");
    expect(warning.textContent).toContain("order_id");

    const send = screen.getByTestId("webhook-test-send") as HTMLButtonElement;
    expect(send.disabled).toBe(false);
    await userEvent.click(send);
    // The engine answers `missing required field` itself; the panel must not pre-empt it.
    expect(await screen.findByTestId("webhook-test-result-envelope")).toBeTruthy();
    const posted = mocks.request.mock.calls.find(([config]) => String(config.url).endsWith("/webhook/test"));
    expect(posted?.[0].data).toBe("{}");
  });

  it("describes the Begin node from the DSL, including 'any method'", async () => {
    renderPanel(webhookDsl({ methods: [], content_types: "application/json", execution_mode: "Immediately" }));
    const summary = await screen.findByTestId("webhook-outlet-binding");
    expect(summary.textContent).toContain("agents.webhook_outlet_methods_any");
    expect(within(summary).getByTestId("webhook-outlet-binding-content-type").textContent).toBe("application/json");
  });

  it("says the canvas is not a webhook canvas instead of offering a dead address", async () => {
    renderPanel(webhookDsl({ mode: "Conversation" }));
    expect(await screen.findByTestId("webhook-outlet-not-webhook")).toBeTruthy();
    expect(screen.queryByTestId("webhook-outlet-binding")).toBeNull();
  });
});

describe("WebhookOutletPanel – the trace", () => {
  it("reads the newest run, in the two requests the engine answers it with", async () => {
    // The engine names a run in one answer and describes it in the next. A panel that stops at
    // the first answer renders "No events" for a run that just failed - and nothing on screen
    // says it did not look.
    installEngine([
      run(1000, [message(1001, "old"), finished(1002, true)]),
      run(2000, [message(2001, "first"), error(2002, "quota exceeded"), finished(2003, false)]),
    ]);
    renderPanel();

    await waitFor(() =>
      expect(screen.getByTestId("webhook-trace-verdict").getAttribute("data-verdict")).toBe("failed"),
    );
    expect(logsCalls()).toHaveLength(2);
    // The first request carries the sentinel cursor, not a timestamp: "how did the last run go".
    expect(logsCalls()[0][0].params).toEqual({ since_ts: "0" });
    // The second request is the one that turns a run id into events.
    expect(logsCalls()[1][0].params).toEqual({ since_ts: "2000", webhook_id: "run-2000" });
  });

  it("says there is nothing newer instead of blanking the log it is showing", async () => {
    installEngine([run(1000, [finished(1001, true)]), run(2000, [error(2001, "quota exceeded"), finished(2002, false)])]);
    renderPanel();

    await waitFor(() =>
      expect(screen.getByTestId("webhook-trace-verdict").getAttribute("data-verdict")).toBe("failed"),
    );

    const before = logsCalls().length;
    await userEvent.click(screen.getByTestId("webhook-trace-refresh"));
    // A refresh asks for the run *after* the one on screen; on the newest run there is none.
    expect(await screen.findByTestId("webhook-trace-unchanged")).toBeTruthy();
    // The failure stays readable: emptying it would read as "that run never happened".
    expect(screen.getByTestId("webhook-trace-verdict").getAttribute("data-verdict")).toBe("failed");
    expect(screen.getByTestId("webhook-trace-reason").textContent).toBe("quota exceeded");
    // One request, carrying the cursor of the run on screen and no run id: the question is
    // "what came after this", not "describe this again".
    const refreshCalls = logsCalls().slice(before);
    expect(refreshCalls).toHaveLength(1);
    expect(refreshCalls[0][0].params).toEqual({ since_ts: "2002" });
  });

  it("walks forward on an engine that still answers with the oldest run", async () => {
    // Older engines treat "no cursor" as "from the beginning", so opening the panel lands on the
    // oldest run they keep. Refresh has to move, or the panel would be stuck on it forever.
    installEngine([run(1000, [error(1001, "first failure")]), run(2000, [error(2001, "last failure")])], {
      oldestFirst: true,
    });
    renderPanel();

    await waitFor(() => expect(screen.getByTestId("webhook-trace-reason").textContent).toBe("first failure"));

    await userEvent.click(screen.getByTestId("webhook-trace-refresh"));
    await waitFor(() => expect(screen.getByTestId("webhook-trace-reason").textContent).toBe("last failure"));
    expect(screen.queryByTestId("webhook-trace-unchanged")).toBeNull();
  });

  it("keeps the log it has when the run it just triggered has recorded nothing yet", async () => {
    // An `Immediately` call is traced when it finishes, so the first look after pressing Test
    // legitimately finds a run with no events. Replacing the failure on screen with an empty log
    // would read as "that failure never happened".
    const runs = [run(1000, [error(1001, "quota exceeded"), finished(1002, false)])];
    installEngine(runs);
    renderPanel();
    await waitFor(() => expect(screen.getByTestId("webhook-trace-reason").textContent).toBe("quota exceeded"));

    // The run the test call just created: named by the engine, no events yet.
    runs.push(run(3000, []));
    await userEvent.click(screen.getByTestId("webhook-test-send"));

    const notice = await screen.findByTestId("webhook-trace-unchanged");
    expect(notice.getAttribute("data-notice")).toBe("newest_silent");
    // The failure that was on screen is still on screen, now labelled as the run before.
    expect(screen.getByTestId("webhook-trace-reason").textContent).toBe("quota exceeded");
  });

  it("does not invent a cursor when the engine sends none", async () => {
    installEngine([run(1000, [event(1001, "message", { content: "working" })])], { omitCursor: true });
    renderPanel();
    await waitFor(() => expect(logsCalls().length).toBeGreaterThan(0));

    await userEvent.click(screen.getByTestId("webhook-trace-refresh"));
    await waitFor(() => expect(screen.getByTestId("webhook-trace-cursor-missing")).toBeTruthy());
    // A `Date.now()` substitute would appear here, asking the engine a different question. The
    // only cursor this panel may choose is the sentinel; every other one comes from the engine.
    expect(
      logsCalls().every(([config]) => {
        const cursor = (config.params ?? {}).since_ts;
        return cursor === undefined || cursor === "0";
      }),
    ).toBe(true);
  });

  it("says who else can read the log it just showed", async () => {
    // Reading a trace needs only read:agent on the canvas, and a trace carries the caller's
    // payload (doc/372 §10.2). Narrowing that permission is a separate decision; showing the
    // log without saying who else can read it is not something this panel should do.
    installEngine([run(2000, [finished(2001, true)])]);
    renderPanel();
    const note = await screen.findByTestId("webhook-trace-visibility");
    expect(note.textContent).toBe("readable by whoever can read this canvas");
  });

  it("says whether the traced run came from the Test button or from a customer", async () => {
    installEngine([run(1000, [finished(1001, true)], { isTest: true }), run(2000, [finished(2001, true)], { isTest: false })]);
    renderPanel();
    await waitFor(() =>
      expect(screen.getByTestId("webhook-trace-origin").getAttribute("data-origin")).toBe("production"),
    );
  });

  it("attributes nothing when the engine does not say who made the call", async () => {
    installEngine([run(2000, [finished(2001, true)])]);
    renderPanel();
    await waitFor(() => expect(logsCalls().length).toBe(2));
    // An engine that does not send `is_test` did not attribute the run; silence is not "production".
    expect(screen.queryByTestId("webhook-trace-origin")).toBeNull();
  });

  it("never calls a run successful without the engine's finished+success event", async () => {
    installEngine([run(2000, [event(2001, "message", { content: "working" })])]);
    renderPanel();
    await waitFor(() =>
      expect(screen.getByTestId("webhook-trace-verdict").getAttribute("data-verdict")).toBe("running"),
    );
    // Two different questions, two different answers: nothing recorded versus recorded and unfinished.
    expect(screen.queryByTestId("webhook-trace-empty")).toBeNull();
    expect(screen.getByTestId("webhook-trace-answer")).toBeTruthy();
  });

  it("prints the engine's refusal instead of showing an empty trace", async () => {
    mocks.request.mockResolvedValue(logsEnvelope(null, 102, "Webhook not configured for this agent."));
    renderPanel();
    expect((await screen.findByTestId("webhook-trace-error")).textContent).toBe("Webhook not configured for this agent.");
    expect(screen.queryByTestId("webhook-trace-verdict")).toBeNull();
  });
});

describe("WebhookOutletPanel – the test form's vocabulary", () => {
  it("offers exactly the media types the engine can actually answer", () => {
    // `urlencoded` has always been accepted by the engine and was missing here, which made a
    // form-encoded canvas untestable from this page. `multipart` is out because a file part gets
    // 501 today (doc/370 §11.2): a control whose only job is to produce an error is not a choice.
    expect([...TEST_CONTENT_TYPES]).toEqual([
      "application/json",
      "application/x-www-form-urlencoded",
      "text/plain",
    ]);
  });
});

describe("WebhookOutletPanel – permissions", () => {
  it("offers neither control to a denied user, and says which permission is missing", async () => {
    mocks.permissions = { manage: false, execute: false, read: false };
    renderPanel();

    const manage = await screen.findByTestId("webhook-credential-permission");
    expect(manage.getAttribute("data-permission")).toBe("denied");
    expect(manage.textContent).toBe("agents.webhook_outlet_needs_manage");
    expect(screen.queryByTestId("webhook-credential-issue")).toBeNull();

    const execute = screen.getByTestId("webhook-test-permission");
    expect(execute.getAttribute("data-permission")).toBe("denied");
    expect(screen.queryByTestId("webhook-test-send")).toBeNull();
  });

  it("does not ask for the trace at all when the caller cannot read it", async () => {
    // The logs route checks `read:agent`; asking first would paint a 403 over a panel whose
    // other two sections this operator may use freely. The absent request is the assertion.
    mocks.permissions = { manage: true, execute: true, read: false };
    renderPanel();

    const permission = await screen.findByTestId("webhook-trace-permission");
    expect(permission.getAttribute("data-permission")).toBe("denied");
    expect(permission.textContent).toBe("agents.webhook_outlet_needs_read");
    expect(logsCalls()).toHaveLength(0);
    expect(screen.queryByTestId("webhook-trace-refresh")).toBeNull();
    // No visibility note either: told to someone who was just refused, it is noise.
    expect(screen.queryByTestId("webhook-trace-visibility")).toBeNull();
    // The other two sections are unaffected: the same operator still gets the address control.
    expect(screen.queryByTestId("webhook-credential-issue")).not.toBeNull();
  });

  it("says 'could not confirm' when the permission lookup failed, instead of 'you may not'", async () => {
    mocks.permissionError = new Error("network");
    renderPanel();

    const manage = await screen.findByTestId("webhook-credential-permission");
    expect(manage.getAttribute("data-permission")).toBe("unknown");
    expect(manage.textContent).toBe("agents.webhook_outlet_permission_unknown");
    expect(screen.queryByTestId("webhook-credential-issue")).toBeNull();
    // Same rule for the trace: no request, and the sentence says "could not confirm".
    expect(logsCalls()).toHaveLength(0);
    expect(screen.getByTestId("webhook-trace-permission").textContent).toBe(
      "agents.webhook_outlet_permission_unknown",
    );
  });
});

describe("WebhookOutletPanel – revoking", () => {
  it("drops the address from the screen once the engine revoked it", async () => {
    issueGrant();
    mocks.request.mockImplementation((config: { method: string; url: string }) => {
      if (config.method === "DELETE") return Promise.resolve({ status: 200, data: JSON.stringify({ code: 0, message: "ok", data: true }) });
      return Promise.resolve(logsEnvelope(traceData()));
    });
    renderPanel();
    await userEvent.click(await screen.findByTestId("webhook-credential-issue"));
    await screen.findByTestId("webhook-credential-url");

    await userEvent.click(screen.getByTestId("webhook-credential-revoke"));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("agents.webhook_outlet_revoke_message")).toBeTruthy();
    // Radix parks `pointer-events: none` on <body> while a modal is open; jsdom has no layout
    // to undo it, so the check is off — the click still lands on the action button.
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    await user.click(within(dialog).getByText("agents.webhook_outlet_revoke"));

    // A dead address with a copy button hands out 102s, so it leaves the screen.
    await waitFor(() => expect(screen.queryByTestId("webhook-credential-url")).toBeNull());
    expect(screen.getByTestId("webhook-credential-revoked")).toBeTruthy();
  });

  it("keeps the address when the engine refuses the revoke", async () => {
    issueGrant();
    mocks.request.mockImplementation((config: { method: string; url: string }) => {
      if (config.method === "DELETE") return Promise.resolve({ status: 200, data: JSON.stringify({ code: 102, message: "no active credential", data: null }) });
      return Promise.resolve(logsEnvelope(traceData()));
    });
    renderPanel();
    await userEvent.click(await screen.findByTestId("webhook-credential-issue"));
    await screen.findByTestId("webhook-credential-url");

    await userEvent.click(screen.getByTestId("webhook-credential-revoke"));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("agents.webhook_outlet_revoke_message")).toBeTruthy();
    // Radix parks `pointer-events: none` on <body> while a modal is open; jsdom has no layout
    // to undo it, so the check is off — the click still lands on the action button.
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    await user.click(within(dialog).getByText("agents.webhook_outlet_revoke"));

    expect((await screen.findByTestId("webhook-credential-error")).textContent).toBe("no active credential");
    // An HTTP 200 envelope with code 102 is a refusal, not a success.
    expect(screen.queryByTestId("webhook-credential-revoked")).toBeNull();
  });
});
