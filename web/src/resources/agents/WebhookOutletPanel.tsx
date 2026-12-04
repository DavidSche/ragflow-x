/**
 * WebhookOutletPanel – the outside half of a webhook canvas (doc/372, the UI piece doc/370 §13.6
 * registered).
 *
 * doc/370 closed the loop *inside* ragflow-x: the proxy routes exist, the payload reaches the
 * Begin node, the panel writes what the engine reads. What was still missing is the part an
 * external system needs in order to call a webhook at all — an address, something to paste into
 * someone else's retry loop, and a way to see whether the last call worked. Without it the only
 * way to obtain a credential was `curl`, and the only way to read a trace was to guess Redis key
 * names.
 *
 * Rules, each with a test in WebhookOutletPanel.test.tsx:
 *
 *   a. **The address exists only while it is on screen.** The engine stores a hash and returns
 *      the plaintext exactly once; the gateway keeps no copy on purpose (a local copy would be a
 *      second source of truth that revocation, which lives in the engine, cannot reach). So the
 *      panel never claims to know whether a credential exists, and after a re-read it can only
 *      say "issue one" — not "show me the one you have".
 *   b. **Re-issuing invalidates the old one, and that is said before the click.** The engine
 *      upserts on `(canvas, user, tenant)`, so the previous capability dies the moment a new one
 *      is granted. A regenerate button without that sentence silently breaks a production
 *      integration that was working a second ago.
 *   c. **The URL is the engine's, rewritten by the gateway — never assembled here.** If the
 *      grant has no `webhook_url`, the panel says the engine returned none instead of building
 *      one from `window.location`: a guessed origin on a production canvas is a 404 for the
 *      caller, and the operator would have no way to tell it from "the canvas is broken".
 *   d. **A test answer is not a receipt.** `Immediately` mode returns the canvas's own status and
 *      body (that is the feature), and `Streaming` mode returns an aggregate; both are answers
 *      from the run, not proof the run was healthy. The verdict lives in the trace, which the
 *      panel reads separately and labels as such.
 *   e. **An engine envelope with a non-zero code is a configuration answer, not a network
 *      failure.** `102 Webhook not configured for this agent.` and `missing required field:
 *      order_id` are the two sentences an operator actually needs, and both arrive as HTTP 200.
 *   f. **The polling cursor is the server's.** `next_since_ts` is copied verbatim; when the
 *      engine does not send a usable one, the panel prints the events it has and stops asking
 *      instead of substituting the browser clock (its timestamps are the server's).
 *   g. **Only a test run is traced.** Production calls run detachless-but-untraced
 *      (`isTest` gates every trace append), so an empty trace after a real webhook call is
 *      *expected* — the panel says so instead of printing "no runs yet" and letting the operator
 *      conclude their integration never fired.
 *   h. **Permission answers stay four.** `granted` shows the control, `denied` prints one
 *      sentence, `pending` prints nothing (a banner that appears and then disappears teaches
 *      people to distrust the screen), and a failed lookup says "could not confirm" rather than
 *      "you may not" — telling an operator they lack a permission they may well have sends them
 *      to the wrong person.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { CheckCircle2, CircleAlert, Copy, KeyRound, RefreshCw, Send, ShieldOff } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import {
  maskCredential,
  missingRequiredBody,
  readCredentialGrant,
  readWebhookAnswer,
  readWebhookTrace,
  refusalReason,
  traceAnswerText,
  traceFailureReason,
  traceVerdict,
  webhookBinding,
  webhookTraceNextStep,
  webhookTraceWalkStart,
  WEBHOOK_TRACE_MAX_STEPS,
  type WebhookBinding,
  type WebhookCredentialGrant,
  type WebhookTrace,
  type WebhookTraceStep,
  type WebhookTraceVerdict,
} from "./webhook-outlet-types";

/** The verbs the engine registers for a webhook. `HEAD` is left out: it has no body to edit. */
const TEST_METHODS = ["POST", "GET", "PUT", "PATCH", "DELETE"] as const;

/**
 * The media types the panel offers. `multipart/form-data` is deliberately absent: the engine
 * answers 501 as soon as a file part arrives (doc/370 §11.2), and offering a type whose only
 * possible answer for the most common use of it — an upload — would be a control that exists to
 * produce an error. `urlencoded` is here because the engine has always accepted it; leaving it out
 * made a form-encoded canvas untestable from this page.
 */
export const TEST_CONTENT_TYPES = [
  "application/json",
  "application/x-www-form-urlencoded",
  "text/plain",
] as const;

type Permission = "granted" | "denied" | "pending" | "unknown";

/**
 * Why the trace on screen is older than the newest run the engine named. `""` means it is not:
 * the log below is the newest answer. Both non-empty values are statements about the run that is
 * displayed, never about a run that is not.
 */
type TraceNotice = "" | "no_newer" | "newest_silent";

function useAgentPermission(action: string): Permission {
  const { canAccess, isPending, error } = useCanAccess({ resource: "agent", action });
  // Four answers, never three: a failed lookup is "unknown", not a denial.
  if (canAccess === true) return "granted";
  if (error) return "unknown";
  if (isPending) return "pending";
  return "denied";
}

/**
 * One raw request whose body is not ours to parse.
 *
 * `validateStatus` + an identity `transformResponse` are both load-bearing: the default
 * interceptors turn a non-2xx into an `ApiError` that keeps only the HTTP number (a canvas's
 * 400 with `missing required field: order_id` arrives as "请求失败 (400)"), and the default
 * transform parses JSON before we can say which shape arrived.
 */
async function rawRequest(
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE",
  url: string,
  options: { params?: Record<string, string>; body?: string; contentType?: string } = {},
): Promise<{ status: number; text: string }> {
  const response = await api.request({
    method,
    url,
    params: options.params,
    data: options.body,
    headers: options.contentType ? { "Content-Type": options.contentType } : undefined,
    responseType: "text",
    transformResponse: [(data: unknown) => data],
    validateStatus: () => true,
  });
  const raw = response.data;
  return { status: response.status, text: typeof raw === "string" ? raw : JSON.stringify(raw ?? "") };
}

const verdictTone: Record<WebhookTraceVerdict, string> = {
  success: "border-emerald-500/40 text-emerald-600",
  failed: "border-destructive/40 text-destructive",
  interrupted: "border-amber-500/40 text-amber-600",
  running: "border-sky-500/40 text-sky-600",
  empty: "border-muted-foreground/30 text-muted-foreground",
};

const verdictKey = (verdict: WebhookTraceVerdict) => `agents.webhook_outlet_trace_${verdict}`;

const formatEventTime = (ts: number): string => {
  if (!Number.isFinite(ts) || ts <= 0) return "-";
  const parsed = new Date(ts * 1000);
  return Number.isNaN(parsed.getTime()) ? "-" : parsed.toLocaleTimeString();
};

const describeError = (error: unknown, fallback: string): string => {
  if (error instanceof ApiError) return error.displayMessage;
  return fallback;
};

/**
 * The engine's answer, printed as what it is: a status, a body, and (when it is an envelope) the
 * sentence inside it. `non_zero_code` is the interesting case — HTTP 200 carrying
 * `{"code":102,"message":"Webhook not configured…"}` is the most common failure an operator hits
 * while wiring a canvas up.
 */
const TestAnswer = ({ status, text }: { status: number; text: string }) => {
  const t = useTranslate();
  const answer = readWebhookAnswer(text);
  // Only the test route names the gate that refused (`data.reason`); see `refusalReason`.
  const reason = answer.kind === "envelope" ? refusalReason(answer.envelope.data) : null;
  return (
    <div className="space-y-1.5 rounded border p-3" data-testid="webhook-test-result">
      <div className="flex items-center gap-2 text-xs">
        <span className="font-mono" data-testid="webhook-test-result-status">
          HTTP {status}
        </span>
        <span className="text-muted-foreground" data-testid="webhook-test-result-not-receipt">
          {t("agents.webhook_outlet_test_not_receipt")}
        </span>
      </div>
      {answer.kind === "envelope" && (
        <div
          className={`text-xs ${answer.envelope.code === 0 ? "" : "text-destructive"}`}
          data-testid="webhook-test-result-envelope"
          data-code={answer.envelope.code}
        >
          {answer.envelope.code === 0
            ? t("agents.webhook_outlet_test_envelope_ok")
            : t("agents.webhook_outlet_test_envelope_refused", { code: answer.envelope.code })}
          {answer.envelope.message !== "" && (
            <div className="mt-0.5 font-mono text-[11px] text-muted-foreground">
              {answer.envelope.message}
            </div>
          )}
          {answer.envelope.code !== 0 && reason !== null && (
            <div className="mt-0.5 text-muted-foreground" data-testid="webhook-test-result-reason" data-reason={reason}>
              {t(`agents.webhook_outlet_reason_${reason}`)}
            </div>
          )}
        </div>
      )}
      {answer.kind === "gateway" && (
        <div className="text-xs text-destructive" data-testid="webhook-test-result-gateway" data-code={answer.failure.code}>
          {t("agents.webhook_outlet_test_gateway_failed", { code: answer.failure.code })}
          {answer.failure.message !== "" && (
            <div className="mt-0.5 font-mono text-[11px] text-muted-foreground">{answer.failure.message}</div>
          )}
          {answer.failure.traceId !== "" && (
            <div className="mt-0.5 font-mono text-[11px] text-muted-foreground" data-testid="webhook-test-result-trace">
              {t("agents.webhook_outlet_test_trace_id", { traceId: answer.failure.traceId })}
            </div>
          )}
        </div>
      )}
      {answer.kind === "canvas" && (
        <div className="text-xs" data-testid="webhook-test-result-canvas">
          <div className="mb-0.5 text-muted-foreground">
            {answer.answer.success
              ? t("agents.webhook_outlet_test_canvas_ran")
              : t("agents.webhook_outlet_test_canvas_failed")}
          </div>
          {answer.answer.message !== "" && (
            <div className="whitespace-pre-wrap font-mono text-[11px]">{answer.answer.message}</div>
          )}
        </div>
      )}
      {answer.kind === "text" && text !== "" && (
        <pre
          className="max-h-40 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/40 p-2 font-mono text-[11px]"
          data-testid="webhook-test-result-text"
        >
          {text}
        </pre>
      )}
    </div>
  );
};

/**
 * The trace, and the four things it can say. `empty` is the honest word for "nothing recorded":
 * it covers both "you have not run a test yet" and "a production call is not traced", and the
 * sentence below says which — printing "success" for silence would be the panel inventing a run.
 */
const TraceSection = ({
  trace,
  loading,
  notice,
  error,
  onRefresh,
  permission,
}: {
  trace: WebhookTrace | null;
  loading: boolean;
  /**
   * Why the log below is the one before the newest run: `""` when it is not, because the trace
   * on screen is the newest answer the engine gave.
   */
  notice: TraceNotice;
  error: string;
  onRefresh: () => void;
  /** `read:agent` is a third permission: the logs route checks it, not `manage`. */
  permission: Permission;
}) => {
  const t = useTranslate();
  const verdict = trace ? traceVerdict(trace) : "empty";
  const reason = trace ? traceFailureReason(trace) : "";
  const answerText = trace ? traceAnswerText(trace) : "";
  return (
    <Card data-testid="webhook-trace">
      <CardHeader className="flex flex-row items-center justify-between gap-2 py-3">
        <div className="flex flex-col gap-0.5">
          <div className="flex items-center gap-2">
            <span className="text-sm font-medium">{t("agents.webhook_outlet_trace_title")}</span>
            <span className="text-xs text-muted-foreground">{t("agents.webhook_outlet_trace_untraced")}</span>
          </div>
          {/* The boundary, said where the data is. Reading a trace needs only
              `read:agent` on the canvas, and a trace carries the caller's
              payload (doc/372 §10.2) — narrowing that permission is a separate
              decision, but showing the log without saying who else can read it
              is not. Only printed where the log is readable: telling someone who
              was just refused what they could see would be noise. */}
          {permission === "granted" && (
            <div className="text-[11px] text-muted-foreground" data-testid="webhook-trace-visibility">
              {t("agents.webhook_outlet_trace_visible_to_readers")}
            </div>
          )}
        </div>
        {permission === "granted" && (
          <button
            type="button"
            onClick={onRefresh}
            disabled={loading}
            className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground disabled:opacity-50"
            aria-label={t("agents.webhook_outlet_trace_refresh")}
            data-testid="webhook-trace-refresh"
          >
            <RefreshCw className={`size-3 ${loading ? "animate-spin" : ""}`} aria-hidden />
            {t("agents.webhook_outlet_trace_refresh")}
          </button>
        )}
      </CardHeader>
      <CardContent className="space-y-2 pt-0">
        {permission === "denied" && (
          <div className="text-xs text-muted-foreground" data-testid="webhook-trace-permission" data-permission="denied">
            {t("agents.webhook_outlet_needs_read")}
          </div>
        )}
        {permission === "unknown" && (
          <div className="text-xs text-muted-foreground" data-testid="webhook-trace-permission" data-permission="unknown">
            {t("agents.webhook_outlet_permission_unknown")}
          </div>
        )}
        {error !== "" && (
          <div className="text-xs text-destructive" data-testid="webhook-trace-error">
            {error}
          </div>
        )}
        {loading && !trace && <Skeleton className="h-10 w-full" data-testid="webhook-trace-loading" />}
        {notice !== "" && (
          // Only ever printed next to a trace that is still on screen: both sentences are about
          // the run below them, so neither can replace that run.
          <div className="text-xs text-muted-foreground" data-testid="webhook-trace-unchanged" data-notice={notice}>
            {notice === "no_newer"
              ? t("agents.webhook_outlet_trace_unchanged")
              : t("agents.webhook_outlet_trace_newest_silent")}
          </div>
        )}
        {trace && (
          <>
            <div className="flex flex-wrap items-center gap-2">
              <Badge variant="outline" className={verdictTone[verdict]} data-testid="webhook-trace-verdict" data-verdict={verdict}>
                {t(verdictKey(verdict))}
              </Badge>
              <span className="text-xs text-muted-foreground" data-testid="webhook-trace-count">
                {t("agents.webhook_outlet_trace_events", { count: trace.events.length })}
              </span>
              {trace.isTest !== null && (
                <span
                  className="text-xs text-muted-foreground"
                  data-testid="webhook-trace-origin"
                  data-origin={trace.isTest ? "test" : "production"}
                >
                  {trace.isTest
                    ? t("agents.webhook_outlet_trace_from_test")
                    : t("agents.webhook_outlet_trace_from_production")}
                </span>
              )}
            </div>
            {verdict === "empty" && (
              <div className="text-xs text-muted-foreground" data-testid="webhook-trace-empty">
                {t("agents.webhook_outlet_trace_empty_hint")}
              </div>
            )}
            {reason !== "" && (
              <div className="text-xs text-destructive" data-testid="webhook-trace-reason">
                {reason}
              </div>
            )}
            {answerText !== "" && (
              <div className="whitespace-pre-wrap rounded bg-muted/40 p-2 text-xs" data-testid="webhook-trace-answer">
                {answerText}
              </div>
            )}
            {trace.events.length > 0 && (
              <ol className="space-y-1" data-testid="webhook-trace-events">
                {trace.events.map((event, index) => (
                  <li
                    key={`${event.kind}-${event.ts}-${index}`}
                    className="flex items-center gap-2 text-[11px] text-muted-foreground"
                  >
                    <span className="font-mono">{formatEventTime(event.ts)}</span>
                    <span className="font-medium text-foreground">{event.kind || "?"}</span>
                    {event.messageId !== "" && <span className="truncate font-mono">{event.messageId}</span>}
                  </li>
                ))}
              </ol>
            )}
            {trace.nextSinceTS === null && (
              <div className="text-xs text-amber-600" data-testid="webhook-trace-cursor-missing">
                {t("agents.webhook_outlet_trace_cursor_missing")}
              </div>
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
};

const BindingSummary = ({ binding }: { binding: WebhookBinding }) => {
  const t = useTranslate();
  return (
    <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground" data-testid="webhook-outlet-binding">
      <Badge variant="outline">
        {binding.executionMode === "" || binding.executionMode === "Immediately"
          ? t("agents.webhook_outlet_mode_immediately")
          : binding.executionMode}
      </Badge>
      <span data-testid="webhook-outlet-binding-methods">
        {binding.methods.length === 0
          ? t("agents.webhook_outlet_methods_any")
          : t("agents.webhook_outlet_methods", { methods: binding.methods.join(", ") })}
      </span>
      <span data-testid="webhook-outlet-binding-content-type">
        {binding.contentType === ""
          ? t("agents.webhook_outlet_content_type_unset")
          : binding.contentType}
      </span>
      {binding.parameters.body.length > 0 && (
        <span data-testid="webhook-outlet-binding-params">
          {t("agents.webhook_outlet_params", { keys: binding.parameters.body.join(", ") })}
        </span>
      )}
    </div>
  );
};

export interface WebhookOutletPanelProps {
  agentId: string;
  /** The canvas DSL currently loaded on the page — used only to describe the Begin node. */
  dsl?: unknown;
}

export const WebhookOutletPanel = ({ agentId, dsl }: WebhookOutletPanelProps) => {
  const t = useTranslate();
  const notify = useNotify();
  const manage = useAgentPermission("manage");
  const execute = useAgentPermission("execute");
  const read = useAgentPermission("read");
  const binding = useMemo(() => webhookBinding(dsl), [dsl]);

  // The one-time grant stays in memory for this session only. It is *not* persisted: a copy in
  // localStorage would outlive revocation, and it would be the second source of truth the
  // gateway refuses to keep.
  const [grant, setGrant] = useState<WebhookCredentialGrant | null>(null);
  const [issuing, setIssuing] = useState(false);
  const [credentialError, setCredentialError] = useState("");
  const [revealed, setRevealed] = useState(false);
  const [copied, setCopied] = useState(false);
  const [confirmRegenerate, setConfirmRegenerate] = useState(false);
  const [confirmRevoke, setConfirmRevoke] = useState(false);
  const [revoking, setRevoking] = useState(false);
  const [revoked, setRevoked] = useState(false);

  const [method, setMethod] = useState<string>(TEST_METHODS[0]);
  const [contentType, setContentType] = useState<string>(TEST_CONTENT_TYPES[0]);
  const [body, setBody] = useState("{}");
  const [sending, setSending] = useState(false);
  const [answer, setAnswer] = useState<{ status: number; text: string } | null>(null);
  const [testError, setTestError] = useState("");

  const [trace, setTrace] = useState<WebhookTrace | null>(null);
  const [traceLoading, setTraceLoading] = useState(false);
  const [traceError, setTraceError] = useState("");
  // Why the log on screen is not the newest answer the engine gave. Not an error and not an empty
  // log: the panel keeps the trace it has and says which question came back empty, because
  // replacing a real run with an empty one would read as "that run never happened".
  const [traceNotice, setTraceNotice] = useState<TraceNotice>("");
  // The walk starts from what is on screen, and the cursor that describes it lives in the
  // engine's answer (`next_since_ts`). A ref keeps `loadTrace` stable across renders without
  // becoming a second source of truth for the cursor.
  const traceRef = useRef<WebhookTrace | null>(null);

  const resetGrant = useCallback(() => {
    setGrant(null);
    setRevealed(false);
    setCopied(false);
  }, []);

  const issue = useCallback(async () => {
    setIssuing(true);
    setCredentialError("");
    setRevoked(false);
    try {
      const data = await unwrap(
        api.post<ApiEnvelope<unknown>>(`/agents/${encodeURIComponent(agentId)}/webhook/credentials`, {}),
      );
      const granted = readCredentialGrant(data);
      if (!granted) {
        // A 200 without a credential is the one failure the caller cannot recover from: the
        // engine's single chance to show the secret has been spent.
        setCredentialError(t("agents.webhook_outlet_issue_no_credential"));
        resetGrant();
        return;
      }
      setGrant(granted);
      setRevealed(false);
      setCopied(false);
    } catch (error) {
      setCredentialError(describeError(error, t("agents.webhook_outlet_issue_failed")));
      resetGrant();
    } finally {
      setIssuing(false);
      setConfirmRegenerate(false);
    }
  }, [agentId, resetGrant, t]);

  const revoke = useCallback(async () => {
    setRevoking(true);
    setCredentialError("");
    try {
      const result = await rawRequest("DELETE", `/agents/${encodeURIComponent(agentId)}/webhook/credentials`);
      // The engine answers its own envelope here (the revoke route relays bytes untouched), so a
      // 102 must not be read as success.
      const envelope = readWebhookAnswer(result.text);
      if (result.status >= 400 || (envelope.kind === "envelope" && envelope.envelope.code !== 0)) {
        setCredentialError(
          envelope.kind === "envelope" && envelope.envelope.message !== ""
            ? envelope.envelope.message
            : t("agents.webhook_outlet_revoke_failed"),
        );
        return;
      }
      // The address is gone because the credential is: keeping a dead URL on screen would be a
      // copy button that hands out 102s.
      resetGrant();
      setRevoked(true);
      notify(t("agents.webhook_outlet_revoke_done"), { type: "success" });
    } catch (error) {
      setCredentialError(describeError(error, t("agents.webhook_outlet_revoke_failed")));
    } finally {
      setRevoking(false);
      setConfirmRevoke(false);
    }
  }, [agentId, notify, resetGrant, t]);

  const copy = useCallback(async () => {
    if (!grant) return;
    try {
      await navigator.clipboard.writeText(grant.webhook_url);
      setCopied(true);
    } catch {
      // Clipboard access can be denied; the URL is on screen, which is the fallback that always
      // works. Saying "copied" here would be a lie the operator discovers in their integration.
      notify(t("agents.webhook_outlet_copy_failed"), { type: "warning" });
    }
  }, [grant, notify, t]);

  /**
   * One read of the log. `mode` decides where the walk starts, not how far it goes:
   *
   * - `latest` (opening the panel): no cursor, which the engine answers with the newest run.
   * - `next` (pressing refresh once a run is on screen): the cursor of that run, which the engine
   *   answers with the run after it — or with nothing at all, and then the panel keeps what it has.
   *
   * Either way the walk asks until it holds a run with events, because the engine names a run in
   * one answer and describes it in the next. That second request is not an optimisation: reading
   * only the first one is how a panel ends up printing "no events" about a run it was just told
   * about.
   */
  const loadTrace = useCallback(
    async (mode: "latest" | "next") => {
      setTraceLoading(true);
      setTraceError("");
      setTraceNotice("");
      const shown = traceRef.current;
      try {
        let step: WebhookTraceStep | null = webhookTraceWalkStart(mode === "next" ? shown : null);
        let answer: WebhookTrace | null = null;
        for (let taken = 0; step !== null && taken < WEBHOOK_TRACE_MAX_STEPS; taken += 1) {
          const params: Record<string, string> = {};
          if (step.cursor !== null) params.since_ts = String(step.cursor);
          if (step.runId !== null) params.webhook_id = step.runId;
          const result = await rawRequest("GET", `/agents/${encodeURIComponent(agentId)}/webhook/logs`, { params });
          const envelope = readWebhookAnswer(result.text);
          if (envelope.kind === "envelope" && envelope.envelope.code !== 0) {
            setTraceError(
              envelope.envelope.message !== "" ? envelope.envelope.message : t("agents.webhook_outlet_trace_load_failed"),
            );
            return;
          }
          const next = readWebhookTrace(envelope.kind === "envelope" ? envelope.envelope.data : null);
          if (!next) {
            setTraceError(t("agents.webhook_outlet_trace_unreadable"));
            return;
          }
          answer = next;
          step = webhookTraceNextStep(next, step.runId);
        }
        if (!answer) {
          setTraceError(t("agents.webhook_outlet_trace_load_failed"));
          return;
        }
        const holdsARun = answer.events.length > 0 || answer.finished;
        if (!holdsARun && shown !== null) {
          // Two ways to come back with a run id and no events, and they are different facts:
          // a refresh that found nothing newer, and the run just triggered (an `Immediately` call
          // is traced when it finishes, so the first look after pressing Test is legitimately
          // empty). Keeping the run on screen is the only answer that is still true in both;
          // printing an empty log would erase the failure the operator was reading.
          setTraceNotice(mode === "next" ? "no_newer" : "newest_silent");
          return;
        }
        setTrace(answer);
        traceRef.current = answer;
      } catch (error) {
        setTraceError(describeError(error, t("agents.webhook_outlet_trace_load_failed")));
      } finally {
        setTraceLoading(false);
      }
    },
    [agentId, t],
  );

  useEffect(() => {
    // Gated on `read`: the logs route checks that permission, so asking first would paint a 403
    // ("you may not") over a panel whose other two sections the same operator may use freely.
    if (read !== "granted") return;
    void loadTrace("latest");
    // Read once on mount: the panel opening is the operator asking "how did it go last time".
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [agentId, read]);

  const send = useCallback(async () => {
    setSending(true);
    setTestError("");
    setAnswer(null);
    try {
      const result = await rawRequest(method as "GET" | "POST" | "PUT" | "PATCH" | "DELETE", `/agents/${encodeURIComponent(agentId)}/webhook/test`, {
        // Every verb is proxied; the canvas's own `methods` list decides which ones it accepts
        // (the engine answers 102 for the rest), so the panel does not pre-filter.
        body: method === "GET" ? undefined : body,
        contentType,
      });
      setAnswer(result);
      // A `Streaming` test is synchronous, an `Immediately` test runs detached: reading the trace
      // right away shows the first case and honestly shows "still running" for the second.
      // It reads the newest run, not the run after the one on screen: the call just made is the
      // newest one by definition.
      await loadTrace("latest");
    } catch (error) {
      setTestError(describeError(error, t("agents.webhook_outlet_test_failed")));
    } finally {
      setSending(false);
    }
  }, [agentId, body, contentType, loadTrace, method, t]);

  const missing = missingRequiredBody(binding, body);

  return (
    <div className="space-y-3" data-testid="webhook-outlet-panel">
      {!binding && (
        <div
          className="flex items-start gap-2 rounded border border-amber-500/40 bg-amber-500/5 px-3 py-2 text-xs leading-relaxed"
          data-testid="webhook-outlet-not-webhook"
        >
          <CircleAlert className="mt-0.5 size-3.5 shrink-0 text-amber-600" aria-hidden />
          <span>{t("agents.webhook_outlet_not_webhook")}</span>
        </div>
      )}
      {binding && <BindingSummary binding={binding} />}

      <Card data-testid="webhook-credential">
        <CardHeader className="flex flex-row items-center gap-2 py-3">
          <KeyRound className="size-4" aria-hidden />
          <span className="text-sm font-medium">{t("agents.webhook_outlet_credential_title")}</span>
        </CardHeader>
        <CardContent className="space-y-2 pt-0">
          <p className="text-xs leading-relaxed text-muted-foreground" data-testid="webhook-credential-once">
            {t("agents.webhook_outlet_credential_once")}
          </p>
          {credentialError !== "" && (
            <div className="text-xs text-destructive" data-testid="webhook-credential-error">
              {credentialError}
            </div>
          )}
          {revoked && (
            <div className="flex items-center gap-1 text-xs text-emerald-600" data-testid="webhook-credential-revoked">
              <CheckCircle2 className="size-3.5" aria-hidden />
              {t("agents.webhook_outlet_revoke_done")}
            </div>
          )}
          {manage === "denied" && (
            <div className="text-xs text-muted-foreground" data-testid="webhook-credential-permission" data-permission="denied">
              {t("agents.webhook_outlet_needs_manage")}
            </div>
          )}
          {manage === "unknown" && (
            <div className="text-xs text-muted-foreground" data-testid="webhook-credential-permission" data-permission="unknown">
              {t("agents.webhook_outlet_permission_unknown")}
            </div>
          )}
          {manage === "granted" && !grant && (
            <Button
              size="sm"
              onClick={() => void issue()}
              disabled={issuing}
              data-testid="webhook-credential-issue"
            >
              {issuing ? <RefreshCw className="mr-1 size-3.5 animate-spin" aria-hidden /> : <KeyRound className="mr-1 size-3.5" aria-hidden />}
              {issuing ? t("agents.webhook_outlet_issuing") : t("agents.webhook_outlet_issue")}
            </Button>
          )}
          {manage === "granted" && grant && (
            <div className="space-y-2" data-testid="webhook-credential-grant">
              {grant.webhook_url === "" ? (
                <div className="text-xs text-destructive" data-testid="webhook-credential-no-url">
                  {t("agents.webhook_outlet_no_url")}
                </div>
              ) : (
                <>
                  <div className="flex items-center gap-2">
                    <Input
                      readOnly
                      value={maskCredential(grant.webhook_url, revealed)}
                      className="font-mono text-xs"
                      aria-label={t("agents.webhook_outlet_url_label")}
                      data-testid="webhook-credential-url"
                      onFocus={(event) => event.currentTarget.select()}
                    />
                    <Button
                      size="sm"
                      variant="outline"
                      onClick={() => setRevealed((value) => !value)}
                      data-testid="webhook-credential-reveal"
                    >
                      {revealed ? t("agents.webhook_outlet_hide") : t("agents.webhook_outlet_reveal")}
                    </Button>
                    <Button size="sm" variant="outline" onClick={() => void copy()} data-testid="webhook-credential-copy">
                      <Copy className="mr-1 size-3.5" aria-hidden />
                      {copied ? t("agents.webhook_outlet_copied") : t("agents.webhook_outlet_copy")}
                    </Button>
                  </div>
                  {!revealed && (
                    <p className="text-[11px] text-muted-foreground" data-testid="webhook-credential-masked-hint">
                      {t("agents.webhook_outlet_masked_hint")}
                    </p>
                  )}
                </>
              )}
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => setConfirmRegenerate(true)}
                  disabled={issuing}
                  data-testid="webhook-credential-regenerate"
                >
                  {t("agents.webhook_outlet_regenerate")}
                </Button>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => setConfirmRevoke(true)}
                  disabled={revoking}
                  data-testid="webhook-credential-revoke"
                >
                  <ShieldOff className="mr-1 size-3.5" aria-hidden />
                  {t("agents.webhook_outlet_revoke")}
                </Button>
              </div>
            </div>
          )}
        </CardContent>
      </Card>

      <Card data-testid="webhook-test">
        <CardHeader className="flex flex-row items-center gap-2 py-3">
          <Send className="size-4" aria-hidden />
          <span className="text-sm font-medium">{t("agents.webhook_outlet_test_title")}</span>
          <span className="text-xs text-muted-foreground">{t("agents.webhook_outlet_test_subtitle")}</span>
        </CardHeader>
        <CardContent className="space-y-2 pt-0">
          {execute === "denied" && (
            <div className="text-xs text-muted-foreground" data-testid="webhook-test-permission" data-permission="denied">
              {t("agents.webhook_outlet_needs_execute")}
            </div>
          )}
          {execute === "unknown" && (
            <div className="text-xs text-muted-foreground" data-testid="webhook-test-permission" data-permission="unknown">
              {t("agents.webhook_outlet_permission_unknown")}
            </div>
          )}
          {execute === "granted" && (
            <>
              <div className="flex flex-wrap items-end gap-2">
                <div className="space-y-1">
                  <Label className="text-xs">{t("agents.webhook_outlet_test_method")}</Label>
                  <Select value={method} onValueChange={setMethod}>
                    <SelectTrigger className="h-8 w-[110px] text-xs" data-testid="webhook-test-method">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {TEST_METHODS.map((verb) => (
                        <SelectItem key={verb} value={verb} className="text-xs">
                          {verb}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
                <div className="space-y-1">
                  <Label className="text-xs">{t("agents.webhook_outlet_test_content_type")}</Label>
                  <Select value={contentType} onValueChange={setContentType}>
                    <SelectTrigger className="h-8 w-[190px] text-xs" data-testid="webhook-test-content-type">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {TEST_CONTENT_TYPES.map((type) => (
                        <SelectItem key={type} value={type} className="text-xs">
                          {type}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              </div>
              {method !== "GET" && (
                <div className="space-y-1">
                  <Label className="text-xs">{t("agents.webhook_outlet_test_body")}</Label>
                  <Textarea
                    value={body}
                    onChange={(event) => setBody(event.target.value)}
                    rows={4}
                    spellCheck={false}
                    className="font-mono text-xs"
                    data-testid="webhook-test-body"
                  />
                </div>
              )}
              {missing.length > 0 && (
                <div className="text-xs text-amber-600" data-testid="webhook-test-missing-required">
                  {t("agents.webhook_outlet_test_missing_required", { keys: missing.join(", ") })}
                </div>
              )}
              {testError !== "" && (
                <div className="text-xs text-destructive" data-testid="webhook-test-error">
                  {testError}
                </div>
              )}
              <Button size="sm" onClick={() => void send()} disabled={sending} data-testid="webhook-test-send">
                <Send className="mr-1 size-3.5" aria-hidden />
                {sending ? t("agents.webhook_outlet_test_sending") : t("agents.webhook_outlet_test_send")}
              </Button>
              {answer && <TestAnswer status={answer.status} text={answer.text} />}
            </>
          )}
        </CardContent>
      </Card>

      <TraceSection
        trace={trace}
        notice={traceNotice}
        loading={traceLoading}
        error={traceError}
        onRefresh={() => void loadTrace("next")}
        permission={read}
      />

      <ConfirmDialog
        open={confirmRegenerate}
        onOpenChange={setConfirmRegenerate}
        title={t("agents.webhook_outlet_regenerate_title")}
        message={t("agents.webhook_outlet_regenerate_message")}
        confirmLabel={t("agents.webhook_outlet_regenerate")}
        cancelLabel={t("agents.webhook_outlet_cancel")}
        onConfirm={() => void issue()}
        loading={issuing}
      />
      <ConfirmDialog
        open={confirmRevoke}
        onOpenChange={setConfirmRevoke}
        title={t("agents.webhook_outlet_revoke_title")}
        message={t("agents.webhook_outlet_revoke_message")}
        confirmLabel={t("agents.webhook_outlet_revoke")}
        cancelLabel={t("agents.webhook_outlet_cancel")}
        onConfirm={() => void revoke()}
        loading={revoking}
      />
    </div>
  );
};
