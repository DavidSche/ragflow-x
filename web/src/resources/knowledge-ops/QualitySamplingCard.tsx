import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { api, unwrap, ApiError, type ApiEnvelope } from "../../lib/api";

interface PageEnvelope<T> {
  items: T[];
  total: number;
}

interface QualitySampleBatch {
  id: string;
  tenant_id: string;
  period_start: string;
  period_end: string;
  quota: number;
  sampled_count: number;
  triggered_by: string;
  created_by?: string;
  created_at: string;
  updated_at: string;
}

interface QualitySampleItem {
  id: string;
  batch_id: string;
  period_start: string;
  request_id: string;
  event_id: string;
  app_type: string;
  question: string;
  answer_excerpt?: string;
  turn_status: string;
  citations_count: number;
  tier: string;
  max_sensitivity: string;
  review_status: string;
  attribution?: string;
  review_note?: string;
  assigned_to?: string;
  assigned_at?: string;
  eval_set_id?: string;
  eval_case_id?: string;
  content_redacted?: boolean;
}

interface UserOption {
  id: string;
  username: string;
}

interface EvalSetOption {
  id: string;
  name: string;
}

interface SamplingRunResponse {
  batch: QualitySampleBatch;
  result: { batch_id: string; period_start: string; quota: number; added: number };
}

const ATTRIBUTIONS = ["knowledge", "retrieval", "generation"] as const;

/**
 * Weekly human quality sampling (doc/develop/432 TASK-e3-phase2): the sampled
 * turns of the previous completed UTC ISO week, with review, attribution,
 * assignment and conversion of an issue into an eval case.
 */
export const QualitySamplingCard = () => {
  const t = useTranslate();
  const notify = useNotify();
  const { canAccess: canManage } = useCanAccess({ resource: "knowledge-ops", action: "manage" });
  const { canAccess: canManageEvalSet } = useCanAccess({ resource: "eval-set", action: "manage" });
  const [batches, setBatches] = useState<QualitySampleBatch[]>([]);
  const [batchId, setBatchId] = useState("");
  const [items, setItems] = useState<QualitySampleItem[]>([]);
  const [itemTotal, setItemTotal] = useState(0);
  const [filter, setFilter] = useState("");
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState<string | null>(null);
  const [users, setUsers] = useState<UserOption[]>([]);
  const [evalSets, setEvalSets] = useState<EvalSetOption[]>([]);
  const [evalSetId, setEvalSetId] = useState("");
  const [assignees, setAssignees] = useState<Record<string, string>>({});
  const [issueDraft, setIssueDraft] = useState<Record<string, { attribution: string; note: string }>>({});

  const fail = useCallback(
    (error: unknown, fallbackKey: string) => {
      notify(
        error instanceof ApiError
          ? error.displayMessage
          : error instanceof Error
            ? error.message
            : t(fallbackKey),
        { type: "error" },
      );
    },
    [notify, t],
  );

  const loadItems = useCallback(
    async (id: string, statusFilter: string) => {
      if (!id) {
        setItems([]);
        setItemTotal(0);
        return;
      }
      const query = new URLSearchParams({ page: "1", page_size: "100" });
      if (statusFilter) query.set("review_status", statusFilter);
      try {
        const data = await unwrap(
          api.get<ApiEnvelope<PageEnvelope<QualitySampleItem>>>(
            `/knowledge-ops/samples/batches/${id}/items?${query.toString()}`,
          ),
        );
        setItems(data?.items ?? []);
        setItemTotal(data?.total ?? data?.items?.length ?? 0);
      } catch (error) {
        fail(error, "knowledgeOps.sampling_load_failed");
      }
    },
    [fail],
  );

  const loadBatches = useCallback(
    async (preferredBatchId?: string) => {
      try {
        const data = await unwrap(
          api.get<ApiEnvelope<PageEnvelope<QualitySampleBatch>>>(
            "/knowledge-ops/samples/batches?page=1&page_size=20",
          ),
        );
        const rows = data?.items ?? [];
        setBatches(rows);
        const nextId =
          preferredBatchId && rows.some((row) => row.id === preferredBatchId)
            ? preferredBatchId
            : batchId || rows[0]?.id || "";
        setBatchId(nextId);
        await loadItems(nextId, filter);
      } catch (error) {
        fail(error, "knowledgeOps.sampling_load_failed");
      } finally {
        setLoading(false);
      }
    },
    [batchId, fail, filter, loadItems],
  );

  useEffect(() => {
    void loadBatches();
    // Only on mount: subsequent refreshes pass the preferred batch explicitly.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    if (!batchId) return;
    void loadItems(batchId, filter);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [batchId, filter]);

  useEffect(() => {
    if (!canManage) return;
    let alive = true;
    (async () => {
      try {
        const data = await unwrap(
          api.get<ApiEnvelope<PageEnvelope<UserOption>>>("/users?page=1&page_size=200"),
        );
        if (alive) setUsers(data?.items ?? []);
      } catch {
        /* assignment selector stays empty; review still works */
      }
      try {
        const data = await unwrap(
          api.get<ApiEnvelope<PageEnvelope<EvalSetOption>>>("/eval-sets?page=1&page_size=100"),
        );
        if (alive) setEvalSets(data?.items ?? []);
      } catch {
        /* conversion selector stays empty; review still works */
      }
    })();
    return () => {
      alive = false;
    };
  }, [canManage]);

  const runSampling = async () => {
    setBusy("run");
    try {
      const data = await unwrap(
        api.post<ApiEnvelope<SamplingRunResponse>>("/knowledge-ops/samples/run", {}),
      );
      notify(
        t("knowledgeOps.sampling_run_done", {
          added: data?.result?.added ?? 0,
          sampled: data?.batch?.sampled_count ?? 0,
        }),
        { type: "success" },
      );
      await loadBatches(data?.batch?.id);
    } catch (error) {
      fail(error, "knowledgeOps.sampling_run_failed");
    } finally {
      setBusy(null);
    }
  };

  const review = async (
    item: QualitySampleItem,
    status: "passed" | "issue",
    attribution?: string,
    note?: string,
  ) => {
    setBusy(item.id);
    try {
      await unwrap(
        api.post<ApiEnvelope<QualitySampleItem>>(
          `/knowledge-ops/samples/items/${item.id}/review`,
          { status, attribution: attribution ?? "", note: note ?? "" },
        ),
      );
      notify(t("knowledgeOps.sampling_reviewed"), { type: "success" });
      setIssueDraft((prev) => {
        const next = { ...prev };
        delete next[item.id];
        return next;
      });
      await loadItems(item.batch_id, filter);
    } catch (error) {
      fail(error, "knowledgeOps.sampling_review_failed");
    } finally {
      setBusy(null);
    }
  };

  const assign = async (item: QualitySampleItem) => {
    const assignee = assignees[item.id] ?? item.assigned_to ?? "";
    if (!assignee) {
      notify(t("knowledgeOps.sampling_assignee_required"), { type: "warning" });
      return;
    }
    setBusy(item.id);
    try {
      await unwrap(
        api.post<ApiEnvelope<QualitySampleItem>>(
          `/knowledge-ops/samples/items/${item.id}/assign`,
          { assignee_id: assignee },
        ),
      );
      notify(t("knowledgeOps.sampling_assigned"), { type: "success" });
      await loadItems(item.batch_id, filter);
    } catch (error) {
      fail(error, "knowledgeOps.sampling_assign_failed");
    } finally {
      setBusy(null);
    }
  };

  const convert = async (item: QualitySampleItem) => {
    if (!evalSetId) {
      notify(t("knowledgeOps.select_eval_set_required"), { type: "warning" });
      return;
    }
    setBusy(item.id);
    try {
      await unwrap(
        api.post<ApiEnvelope<unknown>>(
          `/knowledge-ops/samples/items/${item.id}/convert`,
          { eval_set_id: evalSetId },
        ),
      );
      notify(t("knowledgeOps.sampling_converted"), { type: "success" });
      await loadItems(item.batch_id, filter);
    } catch (error) {
      fail(error, "knowledgeOps.sampling_convert_failed");
    } finally {
      setBusy(null);
    }
  };

  const batch = batches.find((row) => row.id === batchId);
  const counts = { pending: 0, passed: 0, issue: 0 };
  for (const item of items) {
    if (item.review_status === "passed") counts.passed++;
    else if (item.review_status === "issue") counts.issue++;
    else counts.pending++;
  }

  return (
    <Card data-testid="quality-sampling-card">
      <CardHeader className="pb-2">
        <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
          <div>
            <CardTitle className="text-sm font-medium">{t("knowledgeOps.sampling_title")}</CardTitle>
            <p className="text-xs text-muted-foreground">{t("knowledgeOps.sampling_subtitle")}</p>
          </div>
          {canManage ? (
            <Button size="sm" variant="outline" disabled={busy === "run"} onClick={() => void runSampling()}>
              {t("knowledgeOps.sampling_run")}
            </Button>
          ) : null}
        </div>
      </CardHeader>
      <CardContent className="space-y-3">
        {loading ? (
          <p className="py-4 text-center text-sm text-muted-foreground">{t("knowledgeOps.sampling_loading")}</p>
        ) : batches.length === 0 ? (
          <p className="py-4 text-center text-sm text-muted-foreground">{t("knowledgeOps.sampling_empty")}</p>
        ) : (
          <>
            <div className="flex flex-col gap-2 sm:flex-row sm:items-center">
              <select
                className="h-9 flex-1 rounded border bg-background px-2 text-sm"
                aria-label={t("knowledgeOps.sampling_batch")}
                value={batchId}
                onChange={(event) => setBatchId(event.target.value)}
              >
                {batches.map((row) => (
                  <option key={row.id} value={row.id}>
                    {row.period_start} ~ {row.period_end}
                  </option>
                ))}
              </select>
              <select
                className="h-9 rounded border bg-background px-2 text-sm"
                aria-label={t("knowledgeOps.sampling_filter")}
                value={filter}
                onChange={(event) => setFilter(event.target.value)}
              >
                <option value="">{t("knowledgeOps.sampling_filter_all")}</option>
                <option value="pending">{t("knowledgeOps.sampling_status_pending")}</option>
                <option value="passed">{t("knowledgeOps.sampling_status_passed")}</option>
                <option value="issue">{t("knowledgeOps.sampling_status_issue")}</option>
              </select>
            </div>

            {batch ? (
              <p className="text-xs text-muted-foreground" data-testid="quality-sampling-summary">
                {t("knowledgeOps.sampling_summary", {
                  quota: batch.quota,
                  sampled: batch.sampled_count,
                  pending: counts.pending,
                  passed: counts.passed,
                  issue: counts.issue,
                })}{" "}
                · {t(`knowledgeOps.sampling_trigger_${batch.triggered_by}`)} · {itemTotal}
              </p>
            ) : null}

            {canManage && evalSets.length > 0 && canManageEvalSet ? (
              <div className="flex items-center gap-2">
                <select
                  className="h-9 flex-1 rounded border bg-background px-2 text-sm"
                  aria-label={t("knowledgeOps.sampling_eval_set")}
                  value={evalSetId}
                  onChange={(event) => setEvalSetId(event.target.value)}
                >
                  <option value="">{t("knowledgeOps.select_eval_set")}</option>
                  {evalSets.map((set) => (
                    <option key={set.id} value={set.id}>{set.name}</option>
                  ))}
                </select>
              </div>
            ) : null}

            {items.length === 0 ? (
              <p className="py-4 text-center text-sm text-muted-foreground">
                {t("knowledgeOps.sampling_items_empty")}
              </p>
            ) : (
              <div className="space-y-2">
                {items.map((item) => {
                  const draft = issueDraft[item.id] ?? {
                    attribution: item.attribution || "",
                    note: "",
                  };
                  return (
                    <div key={item.id} className="rounded border p-3" data-testid={`quality-sample-item-${item.id}`}>
                      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                        <span className="rounded bg-muted px-1.5 py-0.5">
                          {t(`knowledgeOps.sampling_tier_${item.tier}`, { defaultValue: item.tier })}
                        </span>
                        <span className="rounded bg-muted px-1.5 py-0.5">
                          {t(`knowledgeOps.sampling_status_${item.review_status}`, {
                            defaultValue: item.review_status,
                          })}
                        </span>
                        <span>{item.turn_status}</span>
                        <span>{t("knowledgeOps.citations_count", { count: item.citations_count })}</span>
                        {item.max_sensitivity ? (
                          <span>{t("knowledgeOps.sampling_sensitivity")}: {item.max_sensitivity}</span>
                        ) : null}
                        {item.attribution ? <span>{item.attribution}</span> : null}
                        {item.assigned_to ? (
                          <span>{t("knowledgeOps.sampling_assigned_to")}: {item.assigned_to}</span>
                        ) : null}
                      </div>
                      <p className="mt-2 line-clamp-2 text-sm font-medium">{item.question}</p>
                      {item.answer_excerpt ? (
                        <p className="mt-1 line-clamp-2 text-xs text-muted-foreground">{item.answer_excerpt}</p>
                      ) : null}
                      {item.content_redacted ? (
                        <span className="mt-1 inline-block rounded bg-amber-100 px-1.5 py-0.5 text-[10px] text-amber-900 dark:bg-amber-900/40 dark:text-amber-100">
                          {t("knowledgeOps.content_redacted_badge")}
                        </span>
                      ) : null}
                      {item.eval_case_id ? (
                        <p className="mt-1 text-xs text-emerald-700">
                          {t("knowledgeOps.sampling_linked_eval_case")}: {item.eval_case_id}
                        </p>
                      ) : null}

                      {canManage ? (
                        <div className="mt-3 flex flex-col gap-2 border-t pt-2">
                          <div className="flex flex-wrap items-center gap-2">
                            <Button
                              size="sm"
                              variant="outline"
                              disabled={busy === item.id || Boolean(item.content_redacted)}
                              onClick={() => void review(item, "passed")}
                            >
                              {t("knowledgeOps.sampling_mark_passed")}
                            </Button>
                            <select
                              className="h-8 rounded border bg-background px-2 text-xs"
                              aria-label={t("knowledgeOps.sampling_attribution")}
                              value={draft.attribution}
                              onChange={(event) =>
                                setIssueDraft((prev) => ({
                                  ...prev,
                                  [item.id]: { ...draft, attribution: event.target.value },
                                }))
                              }
                            >
                              <option value="">{t("knowledgeOps.sampling_attribution")}</option>
                              {ATTRIBUTIONS.map((value) => (
                                <option key={value} value={value}>
                                  {t(`knowledgeOps.sampling_attribution_${value}`)}
                                </option>
                              ))}
                            </select>
                            <input
                              className="h-8 min-w-40 flex-1 rounded border bg-background px-2 text-xs"
                              aria-label={t("knowledgeOps.sampling_note")}
                              placeholder={t("knowledgeOps.sampling_note")}
                              value={draft.note}
                              onChange={(event) =>
                                setIssueDraft((prev) => ({
                                  ...prev,
                                  [item.id]: { ...draft, note: event.target.value },
                                }))
                              }
                            />
                            <Button
                              size="sm"
                              variant="destructive"
                              disabled={busy === item.id || Boolean(item.content_redacted)}
                              onClick={() =>
                                void review(item, "issue", draft.attribution, draft.note)
                              }
                            >
                              {t("knowledgeOps.sampling_mark_issue")}
                            </Button>
                          </div>
                          <div className="flex flex-wrap items-center gap-2">
                            <select
                              className="h-8 rounded border bg-background px-2 text-xs"
                              aria-label={t("knowledgeOps.sampling_assignee")}
                              value={assignees[item.id] ?? item.assigned_to ?? ""}
                              onChange={(event) =>
                                setAssignees((prev) => ({ ...prev, [item.id]: event.target.value }))
                              }
                            >
                              <option value="">{t("knowledgeOps.sampling_assignee")}</option>
                              {users.map((user) => (
                                <option key={user.id} value={user.id}>{user.username}</option>
                              ))}
                            </select>
                            <Button
                              size="sm"
                              variant="secondary"
                              disabled={busy === item.id}
                              onClick={() => void assign(item)}
                            >
                              {t("knowledgeOps.sampling_assign")}
                            </Button>
                            {item.review_status === "issue" && !item.eval_case_id && canManageEvalSet ? (
                              <Button
                                size="sm"
                                variant="outline"
                                disabled={busy === item.id || Boolean(item.content_redacted)}
                                onClick={() => void convert(item)}
                              >
                                {t("knowledgeOps.sampling_convert")}
                              </Button>
                            ) : null}
                          </div>
                        </div>
                      ) : null}
                    </div>
                  );
                })}
              </div>
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
};
