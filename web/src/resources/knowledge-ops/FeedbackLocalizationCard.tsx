import { useCallback, useEffect, useState } from "react";
import { useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { api, unwrap, ApiError, type ApiEnvelope } from "../../lib/api";
import { AnswerabilityBadge } from "../workbench/AnswerabilityBadge";
import type { AnswerabilityClaim } from "../workbench/workbench-types";

// Feedback localization (doc/develop/427 §3, 432 §5): the read-only drill-down
// behind one knowledge-ops event. The server joins existing evidence and never
// reads the full answer body; this card only renders what the payload states.
//
// Display discipline shared with the quality cards:
//   - `top_similarity: null` is 暂无判定 / not measured, never 0.
//   - "not recorded", "empty" and "not linked" are three different sentences.
//   - the diagnosis always shows its signals; an unclassified result says the
//     evidence was insufficient instead of forcing a bucket.

interface LocalizationEvent {
  id: string;
  request_id: string;
  app_type: string;
  app_id: string;
  session_id?: string;
  question: string;
  answer_excerpt?: string;
  status: string;
  citations_count: number;
  feedback_rating?: string;
  feedback_attribution?: string;
  answerability?: AnswerabilityClaim | null;
  created_at?: string;
}

interface LocalizationSignal {
  code: string;
  source: string;
  value: string;
  supports: string;
}

interface LocalizationDiagnosis {
  attribution: string;
  basis: string;
  basis_detail: string;
  signals: LocalizationSignal[];
}

interface LocalizationCitation {
  id?: string;
  title?: string;
  dataset_id?: string;
  document_id?: string;
  document_version?: string;
  chunk_id?: string;
  cited_content_excerpt?: string;
  citation_locator?: string;
  citation_content_hash?: string;
}

interface RetrievalPushdown {
  status: string;
  policy_version?: string;
  condition?: Record<string, unknown> | null;
  reason?: string;
}

interface SensitivityRouting {
  policy_version?: string;
  sensitivity?: string;
  rank?: number;
  model_alias?: string;
  top_k?: number;
  top_n?: number;
  min_similarity_threshold?: number;
  egress_class?: string;
  degraded?: boolean;
  reason?: string;
}

interface LocalizationRetrieval {
  top_similarity: number | null;
  retrieval_pushdown: RetrievalPushdown | null;
  sensitivity_routing: SensitivityRouting | null;
  projection_recorded: boolean;
  policy?: string;
  projection_created_at?: string;
}

interface CitationAuditFinding {
  id: string;
  citation_id?: string;
  document_id?: string;
  chunk_id?: string;
  verdict: string;
  method: string;
  score: number;
  reason: string;
  excerpt_hash?: string;
  excerpt_hash_ok: boolean;
  created_at?: string;
}

interface TraceRun {
  id: string;
  trace_id: string;
  request_id: string;
  session_id?: string;
  app_type?: string;
  status?: string;
  route_summary_json?: string;
  retrieval_summary_json?: string;
  model_summary_json?: string;
  tool_summary_json?: string;
  governance_summary_json?: string;
}

interface EvalCaseDependency {
  logical_document_id: string;
  binding_type: string;
}

interface LocalizationEvalCase {
  eval_case_id: string;
  eval_set_id?: string;
  status?: string;
  binding_status?: string;
  source?: string;
  source_request_id?: string;
  evidence_snapshot_id?: string;
  snapshot_hash?: string;
  stale_status?: string;
  stale_detected_at?: string;
  revalidated_at?: string;
  evidence_recorded: boolean;
  dependencies: EvalCaseDependency[];
}

export interface FeedbackLocalizationView {
  event: LocalizationEvent;
  diagnosis: LocalizationDiagnosis;
  snapshot_id?: string;
  snapshot_found: boolean;
  citations: LocalizationCitation[];
  citations_note?: string;
  retrieval: LocalizationRetrieval;
  citation_audit: CitationAuditFinding[];
  trace: TraceRun | null;
  eval_case: LocalizationEvalCase | null;
}

/**
 * Shape guard: a malformed 200 body must fail locally instead of throwing during
 * render and taking the whole board down with it.
 */
export function isFeedbackLocalizationView(value: unknown): value is FeedbackLocalizationView {
  if (!value || typeof value !== "object") return false;
  const candidate = value as Partial<FeedbackLocalizationView>;
  return (
    typeof candidate.event === "object" &&
    candidate.event !== null &&
    typeof candidate.diagnosis === "object" &&
    candidate.diagnosis !== null &&
    Array.isArray(candidate.citations) &&
    Array.isArray(candidate.citation_audit) &&
    typeof candidate.retrieval === "object" &&
    candidate.retrieval !== null
  );
}

function formatJsonSummary(value?: string) {
  if (!value) return "—";
  try {
    const parsed = JSON.parse(value) as Record<string, unknown>;
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return JSON.stringify(parsed);
    const entries = Object.entries(parsed);
    if (entries.length === 0) return "—";
    return entries.map(([key, item]) => `${key}: ${String(item)}`).join("\n");
  } catch {
    return value;
  }
}

export function FeedbackLocalizationCard({ eventId }: { eventId?: string }) {
  const t = useTranslate();
  const notify = useNotify();
  const [query, setQuery] = useState(eventId ?? "");
  const [view, setView] = useState<FeedbackLocalizationView | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);

  const load = useCallback(
    async (id: string) => {
      const eventID = id.trim();
      if (!eventID) {
        notify(t("knowledgeOps.localization_lookup_required"), { type: "warning" });
        return;
      }
      setLoading(true);
      setFailed(false);
      try {
        const data = await unwrap(
          api.get<ApiEnvelope<FeedbackLocalizationView>>(
            `/knowledge-ops/events/${encodeURIComponent(eventID)}/localization`,
          ),
        );
        if (!isFeedbackLocalizationView(data)) {
          setView(null);
          setFailed(true);
          return;
        }
        setView(data);
      } catch (err) {
        setView(null);
        setFailed(true);
        notify(
          err instanceof ApiError ? err.displayMessage : t("knowledgeOps.localization_load_failed"),
          { type: "error" },
        );
      } finally {
        setLoading(false);
      }
    },
    [notify, t],
  );

  useEffect(() => {
    if (!eventId) return;
    setQuery(eventId);
    void load(eventId);
  }, [eventId, load]);

  const attributionLabel = (attribution: string) =>
    t(`knowledgeOps.attribution_${["knowledge", "retrieval", "generation"].includes(attribution) ? attribution : "unclassified"}`);

  const retrieval = view?.retrieval;
  const pushdown = retrieval?.retrieval_pushdown ?? null;
  const routing = retrieval?.sensitivity_routing ?? null;
  const evalCase = view?.eval_case ?? null;

  return (
    <Card>
      <CardHeader className="pb-2">
        <CardTitle className="text-sm font-medium">{t("knowledgeOps.localization_title")}</CardTitle>
        <p className="text-xs text-muted-foreground">{t("knowledgeOps.localization_subtitle")}</p>
      </CardHeader>
      <CardContent className="space-y-3">
        <form
          className="flex flex-col gap-2 sm:flex-row"
          onSubmit={(event) => {
            event.preventDefault();
            void load(query);
          }}
        >
          <input
            className="min-w-0 flex-1 rounded border bg-background px-2 py-1 text-sm"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder={t("knowledgeOps.localization_lookup_placeholder")}
            aria-label={t("knowledgeOps.localization_lookup_placeholder")}
          />
          <Button type="submit" size="sm" disabled={loading}>
            {t("knowledgeOps.localization_lookup")}
          </Button>
        </form>

        {loading ? (
          <p className="text-sm text-muted-foreground">{t("knowledgeOps.localization_loading")}</p>
        ) : failed ? (
          <p className="text-sm text-destructive">{t("knowledgeOps.localization_load_failed")}</p>
        ) : null}

        {view ? (
          <div className="space-y-4" data-testid="feedback-localization-view">
            <section className="rounded border p-3" data-testid="feedback-localization-event">
              <p className="text-xs font-medium text-muted-foreground">
                {t("knowledgeOps.localization_event_summary")}
              </p>
              <div className="mt-2 flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                <span className="rounded bg-muted px-1.5 py-0.5">{view.event.app_type}</span>
                <span>{view.event.status}</span>
                {view.event.feedback_rating ? (
                  <span className="rounded bg-primary/10 px-1.5 py-0.5 text-primary">
                    {view.event.feedback_rating}
                    {view.event.feedback_attribution
                      ? ` · ${t(`knowledgeOps.attribution_${view.event.feedback_attribution}`)}`
                      : ""}
                  </span>
                ) : null}
                <AnswerabilityBadge claim={view.event.answerability} showEvidence />
                <span>{t("knowledgeOps.localization_event_id")}: {view.event.id}</span>
                {view.event.request_id ? (
                  <span>{t("knowledgeOps.trace_request_id")}: {view.event.request_id}</span>
                ) : null}
                {view.event.created_at ? <span>{new Date(view.event.created_at).toLocaleString()}</span> : null}
              </div>
              <p className="mt-2 text-sm font-medium">{view.event.question}</p>
              {view.event.answer_excerpt ? (
                <p className="mt-1 text-xs text-muted-foreground">{view.event.answer_excerpt}</p>
              ) : null}
            </section>

            <section className="rounded border p-3" data-testid="feedback-localization-diagnosis">
              <p className="text-xs font-medium text-muted-foreground">
                {t("knowledgeOps.localization_diagnosis_title")}
              </p>
              <div className="mt-1 flex flex-wrap items-center gap-2">
                <span className="rounded bg-muted px-2 py-0.5 text-sm font-medium">
                  {t("knowledgeOps.localization_attribution")}: {attributionLabel(view.diagnosis.attribution)}
                </span>
                <span className="font-mono text-xs text-muted-foreground">{view.diagnosis.basis}</span>
              </div>
              <p className="mt-2 text-sm">{view.diagnosis.basis_detail}</p>
              {view.diagnosis.signals.length === 0 ? (
                <p className="mt-2 text-xs text-muted-foreground">
                  {t("knowledgeOps.localization_signals_empty")}
                </p>
              ) : (
                <ul className="mt-2 space-y-1">
                  {view.diagnosis.signals.map((signal, index) => (
                    <li
                      key={`${signal.code}-${signal.value}-${index}`}
                      className="rounded bg-muted/50 px-2 py-1 text-xs"
                      data-testid="feedback-localization-signal"
                    >
                      <span className="font-mono">{signal.code}</span>
                      {" · "}
                      <span className="text-muted-foreground">{signal.source}</span>
                      {" = "}
                      <span className="font-mono">{signal.value}</span>
                      {" → "}
                      <span>{attributionLabel(signal.supports)}</span>
                    </li>
                  ))}
                </ul>
              )}
            </section>

            <section className="rounded border p-3" data-testid="feedback-localization-citations">
              <p className="text-xs font-medium text-muted-foreground">
                {t("knowledgeOps.localization_citations_title")}
              </p>
              {!view.snapshot_found ? (
                <p className="mt-2 text-sm text-muted-foreground">
                  {t("knowledgeOps.localization_snapshot_not_recorded")}
                </p>
              ) : view.citations_note === "citations_json_unparseable" ? (
                <p className="mt-2 text-sm text-destructive">
                  {t("knowledgeOps.localization_snapshot_unparseable")}
                </p>
              ) : view.citations.length === 0 ? (
                <p className="mt-2 text-sm text-muted-foreground">
                  {t("knowledgeOps.localization_citations_empty")}
                </p>
              ) : (
                <ul className="mt-2 space-y-2">
                  {view.citations.map((citation, index) => (
                    <li
                      key={`${citation.id ?? "citation"}-${index}`}
                      className="rounded border p-2 text-xs"
                      data-testid="localization-citation"
                    >
                      <p className="text-sm font-medium">{citation.title || citation.id || "—"}</p>
                      <dl className="mt-1 grid gap-1 text-muted-foreground md:grid-cols-2">
                        <div>
                          <dt className="inline">{t("knowledgeOps.localization_doc")}: </dt>
                          <dd className="inline font-mono">{citation.document_id || "—"}</dd>
                          {citation.document_version ? (
                            <span className="font-mono"> ({citation.document_version})</span>
                          ) : null}
                        </div>
                        <div>
                          <dt className="inline">{t("knowledgeOps.localization_chunk")}: </dt>
                          <dd className="inline font-mono">{citation.chunk_id || "—"}</dd>
                        </div>
                        <div>
                          <dt className="inline">{t("knowledgeOps.localization_locator")}: </dt>
                          <dd className="inline font-mono">{citation.citation_locator || "—"}</dd>
                        </div>
                        <div>
                          <dt className="inline">{t("knowledgeOps.localization_content_hash")}: </dt>
                          <dd className="inline break-all font-mono">
                            {citation.citation_content_hash || "—"}
                          </dd>
                        </div>
                      </dl>
                      {citation.cited_content_excerpt ? (
                        <div className="mt-1">
                          <p className="text-muted-foreground">{t("knowledgeOps.localization_excerpt")}</p>
                          <p className="mt-1 whitespace-pre-wrap rounded bg-muted/50 p-1.5">
                            {citation.cited_content_excerpt}
                          </p>
                        </div>
                      ) : null}
                    </li>
                  ))}
                </ul>
              )}
            </section>

            <section className="rounded border p-3" data-testid="feedback-localization-retrieval">
              <p className="text-xs font-medium text-muted-foreground">
                {t("knowledgeOps.localization_retrieval_title")}
              </p>
              <div className="mt-2 text-sm">
                <span className="text-muted-foreground">{t("knowledgeOps.localization_top_similarity")}: </span>
                {retrieval?.top_similarity === null || retrieval?.top_similarity === undefined ? (
                  <span>{t("knowledgeOps.localization_similarity_unavailable")}</span>
                ) : (
                  <span className="font-mono">{retrieval.top_similarity.toFixed(4)}</span>
                )}
              </div>
              {!retrieval?.projection_recorded ? (
                <p className="mt-2 text-sm text-muted-foreground">
                  {t("knowledgeOps.localization_projection_not_recorded")}
                </p>
              ) : (
                <div className="mt-2 space-y-2 text-xs">
                  <p className="text-muted-foreground">
                    {t("knowledgeOps.localization_projection_policy")}: {retrieval.policy || "—"}
                    {retrieval.projection_created_at ? ` · ${retrieval.projection_created_at}` : ""}
                  </p>
                  <div className="rounded bg-muted/50 p-2" data-testid="feedback-localization-pushdown">
                    <p className="font-medium">{t("knowledgeOps.localization_pushdown")}</p>
                    {pushdown ? (
                      <div className="mt-1 space-y-1">
                        <p>
                          {t("knowledgeOps.localization_pushdown_status")}: {pushdown.status}
                          {pushdown.policy_version ? ` · ${pushdown.policy_version}` : ""}
                        </p>
                        {pushdown.reason ? (
                          <p>{t("knowledgeOps.localization_pushdown_reason")}: {pushdown.reason}</p>
                        ) : null}
                        {pushdown.condition ? (
                          <p className="break-all font-mono">
                            {t("knowledgeOps.localization_pushdown_condition")}: {JSON.stringify(pushdown.condition)}
                          </p>
                        ) : null}
                      </div>
                    ) : (
                      <p className="mt-1 text-muted-foreground">
                        {t("knowledgeOps.localization_pushdown_not_recorded")}
                      </p>
                    )}
                  </div>
                  <div className="rounded bg-muted/50 p-2" data-testid="feedback-localization-routing">
                    <p className="font-medium">{t("knowledgeOps.localization_routing")}</p>
                    {routing ? (
                      <div className="mt-1 grid gap-1 md:grid-cols-2">
                        <p>{t("knowledgeOps.localization_routing_policy")}: {routing.policy_version || "—"}</p>
                        <p>
                          {t("knowledgeOps.localization_routing_sensitivity")}: {routing.sensitivity || "—"}
                          {typeof routing.rank === "number" ? ` (#${routing.rank})` : ""}
                        </p>
                        <p>
                          {t("knowledgeOps.localization_routing_caps")}: top_k={routing.top_k ?? 0} · top_n=
                          {routing.top_n ?? 0}
                          {routing.min_similarity_threshold
                            ? ` · min_sim=${routing.min_similarity_threshold}`
                            : ""}
                        </p>
                        <p>{t("knowledgeOps.localization_routing_reason")}: {routing.reason || "—"}</p>
                      </div>
                    ) : (
                      <p className="mt-1 text-muted-foreground">
                        {t("knowledgeOps.localization_routing_not_recorded")}
                      </p>
                    )}
                  </div>
                </div>
              )}
            </section>

            <section className="rounded border p-3" data-testid="feedback-localization-citation-audit">
              <p className="text-xs font-medium text-muted-foreground">
                {t("knowledgeOps.localization_citation_audit_title")}
              </p>
              {view.citation_audit.length === 0 ? (
                <p className="mt-2 text-sm text-muted-foreground">
                  {t("knowledgeOps.localization_citation_audit_empty")}
                </p>
              ) : (
                <ul className="mt-2 space-y-2">
                  {view.citation_audit.map((finding) => (
                    <li key={finding.id} className="rounded border p-2 text-xs" data-testid="localization-finding">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="rounded bg-muted px-1.5 py-0.5">
                          {t(`knowledgeOps.audit_verdict_${finding.verdict}`)}
                        </span>
                        <span className="font-mono">{finding.reason}</span>
                        <span className="text-muted-foreground">{finding.method}</span>
                        <span className="font-mono">score={finding.score}</span>
                        <span className="text-muted-foreground">
                          {t("knowledgeOps.localization_hash_ok")}: {String(finding.excerpt_hash_ok)}
                        </span>
                      </div>
                      <p className="mt-1 text-muted-foreground">
                        {t("knowledgeOps.localization_doc")}: <span className="font-mono">{finding.document_id || "—"}</span>
                        {" · "}
                        {t("knowledgeOps.localization_chunk")}: <span className="font-mono">{finding.chunk_id || "—"}</span>
                      </p>
                    </li>
                  ))}
                </ul>
              )}
            </section>

            <section className="rounded border p-3" data-testid="feedback-localization-trace">
              <p className="text-xs font-medium text-muted-foreground">
                {t("knowledgeOps.localization_trace_title")}
              </p>
              {view.trace ? (
                <div className="mt-2 space-y-2 text-xs">
                  <dl className="grid gap-1 md:grid-cols-2">
                    <div>
                      <dt className="inline text-muted-foreground">{t("knowledgeOps.trace_trace_id")}: </dt>
                      <dd className="inline font-mono">{view.trace.trace_id}</dd>
                    </div>
                    <div>
                      <dt className="inline text-muted-foreground">{t("knowledgeOps.trace_request_id")}: </dt>
                      <dd className="inline font-mono">{view.trace.request_id || "—"}</dd>
                    </div>
                    <div>
                      <dt className="inline text-muted-foreground">{t("knowledgeOps.trace_status")}: </dt>
                      <dd className="inline">{view.trace.status || "—"}</dd>
                    </div>
                    <div>
                      <dt className="inline text-muted-foreground">{t("knowledgeOps.trace_app_type")}: </dt>
                      <dd className="inline">{view.trace.app_type || "—"}</dd>
                    </div>
                  </dl>
                  {[
                    ["route_summary_json", "trace_route_summary"],
                    ["retrieval_summary_json", "trace_retrieval_summary"],
                    ["model_summary_json", "trace_model_summary"],
                    ["tool_summary_json", "trace_tool_summary"],
                    ["governance_summary_json", "trace_governance_summary"],
                  ].map(([field, label]) => (
                    <div key={field} className="rounded bg-muted/50 p-2">
                      <p className="text-muted-foreground">{t(`knowledgeOps.${label}`)}</p>
                      <pre className="mt-1 whitespace-pre-wrap break-all">
                        {formatJsonSummary(view.trace?.[field as keyof TraceRun] as string | undefined)}
                      </pre>
                    </div>
                  ))}
                </div>
              ) : (
                <p className="mt-2 text-sm text-muted-foreground">
                  {t("knowledgeOps.localization_trace_empty")}
                </p>
              )}
            </section>

            <section className="rounded border p-3" data-testid="feedback-localization-eval-case">
              <p className="text-xs font-medium text-muted-foreground">
                {t("knowledgeOps.localization_eval_case_title")}
              </p>
              {evalCase ? (
                <div className="mt-2 space-y-2 text-xs">
                  <dl className="grid gap-1 md:grid-cols-2">
                    <div>
                      <dt className="inline text-muted-foreground">{t("knowledgeOps.localization_eval_case_id")}: </dt>
                      <dd className="inline font-mono">{evalCase.eval_case_id}</dd>
                    </div>
                    <div>
                      <dt className="inline text-muted-foreground">{t("knowledgeOps.localization_eval_set_id")}: </dt>
                      <dd className="inline font-mono">{evalCase.eval_set_id || "—"}</dd>
                    </div>
                    <div>
                      <dt className="inline text-muted-foreground">{t("knowledgeOps.localization_eval_status")}: </dt>
                      <dd className="inline">{evalCase.status || "—"}</dd>
                    </div>
                    <div>
                      <dt className="inline text-muted-foreground">{t("knowledgeOps.localization_eval_binding_status")}: </dt>
                      <dd className="inline">{evalCase.binding_status || "—"}</dd>
                    </div>
                    <div>
                      <dt className="inline text-muted-foreground">{t("knowledgeOps.localization_eval_source")}: </dt>
                      <dd className="inline">{evalCase.source || "—"}</dd>
                    </div>
                    <div>
                      <dt className="inline text-muted-foreground">{t("knowledgeOps.localization_eval_source_request")}: </dt>
                      <dd className="inline font-mono">{evalCase.source_request_id || "—"}</dd>
                    </div>
                  </dl>
                  {!evalCase.evidence_recorded ? (
                    <p className="text-muted-foreground">
                      {t("knowledgeOps.localization_evidence_not_recorded")}
                    </p>
                  ) : (
                    <div className="rounded bg-muted/50 p-2">
                      <p className="font-medium">{t("knowledgeOps.localization_evidence_snapshot")}</p>
                      <p className="mt-1">
                        {t("knowledgeOps.localization_evidence_snapshot_id")}:{" "}
                        <span className="font-mono">{evalCase.evidence_snapshot_id || "—"}</span>
                      </p>
                      <p>
                        {t("knowledgeOps.localization_evidence_snapshot_hash")}:{" "}
                        <span className="break-all font-mono">{evalCase.snapshot_hash || "—"}</span>
                      </p>
                      <p>
                        {t("knowledgeOps.localization_evidence_stale_status")}: {evalCase.stale_status || "—"}
                        {evalCase.stale_detected_at ? ` · ${evalCase.stale_detected_at}` : ""}
                        {evalCase.revalidated_at ? ` · ${evalCase.revalidated_at}` : ""}
                      </p>
                      <div className="mt-1">
                        <p className="text-muted-foreground">
                          {t("knowledgeOps.localization_evidence_dependencies")}
                        </p>
                        {evalCase.dependencies.length === 0 ? (
                          <p className="text-muted-foreground">
                            {t("knowledgeOps.localization_evidence_dependencies_empty")}
                          </p>
                        ) : (
                          <ul className="mt-1 space-y-1">
                            {evalCase.dependencies.map((dependency, index) => (
                              <li key={`${dependency.logical_document_id}-${dependency.binding_type}-${index}`}>
                                <span className="font-mono">{dependency.logical_document_id}</span>
                                {" · "}
                                {dependency.binding_type}
                              </li>
                            ))}
                          </ul>
                        )}
                      </div>
                    </div>
                  )}
                </div>
              ) : (
                <p className="mt-2 text-sm text-muted-foreground">
                  {t("knowledgeOps.localization_eval_case_empty")}
                </p>
              )}
            </section>
          </div>
        ) : null}

        {!view && !loading && !failed ? (
          <p className="text-sm text-muted-foreground">{t("knowledgeOps.localization_empty")}</p>
        ) : null}
      </CardContent>
    </Card>
  );
}
