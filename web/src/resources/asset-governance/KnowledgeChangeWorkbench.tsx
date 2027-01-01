import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useGetIdentity, useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { api, unwrap, ApiError, type ApiEnvelope } from "../../lib/api";

interface ImpactItem {
  id: string; dependency_type: string; source_type: string; source_id: string;
  source_version: string; target_type: string; target_id: string; target_version: string;
  impact_status: string; required_action: string; reason: string;
}
interface ChangeCase {
  id: string; asset_type: string; asset_id: string; change_type: string; state: string;
  close_reason?: string | null; impact_level: string; impact_index_status: string;
  impact_index_reasons_json: string; validation_decision: string; validation_coverage: string;
  validation_run_id: string; approval_id: string; publish_attempt_id: string;
  last_error: string; attempt_count: number; row_version: number; updated_at: string;
  risk_accepted_by?: string | null; risk_accepted_at?: string | null;
  risk_acceptance_reason?: string | null;
}
interface CaseList { items: ChangeCase[]; total: number; page: number; page_size: number; }
interface CaseDetail { case: ChangeCase; impact_items: ImpactItem[]; }

const primaryAction = (item: ChangeCase): { path: string; key: string; field: string } | null => {
  switch (item.state) {
    case "detected":
    case "impact_pending":
      return { path: "impact-analysis", key: "change_action_analyze", field: "" };
    case "impact_ready":
      return { path: "validation", key: "change_action_validate", field: "validation_run_id" };
    case "validation_pending":
    case "validation_failed":
      return { path: "validation", key: "change_action_retry_validation", field: "validation_run_id" };
    case "approval_pending":
      return { path: "approval", key: "change_action_submit_approval", field: "" };
    case "publish_pending":
      return { path: "publish", key: "change_action_publish", field: "" };
    default:
      return null;
  }
};

const stateTone = (state: string) =>
  state === "published" ? "bg-emerald-500/10 text-emerald-700"
    : state === "validation_failed" || state === "cancelled" ? "bg-destructive/10 text-destructive"
      : state === "retired" || state === "retirement_pending" ? "bg-muted"
        : "bg-amber-500/10 text-amber-700";

/** C8 default layer: "needs my action" list with a unique primary action. */
export const KnowledgeChangeWorkbench = () => {
  const t = useTranslate();
  const notify = useNotify();
  const { data: identityData } = useGetIdentity();
  const identityRole = (identityData as { role?: string } | undefined)?.role;
  const { canAccess: canManageLifecycle } = useCanAccess({ resource: "knowledge-lifecycle", action: "manage" });
  const { canAccess: canExecuteLogicalDocument } = useCanAccess({ resource: "logical-document", action: "execute" });
  const canAcceptRisk = canManageLifecycle && identityRole === "tenant_admin";
  const [cases, setCases] = useState<ChangeCase[]>([]);
  const [total, setTotal] = useState(0);
  const [stateFilter, setStateFilter] = useState("");
  const [selected, setSelected] = useState<CaseDetail | null>(null);
  const [runID, setRunID] = useState("");
  const [reason, setReason] = useState("");
  const [expectedVersion, setExpectedVersion] = useState("");
  const [busy, setBusy] = useState(false);
  const [loading, setLoading] = useState(true);

  const fail = useCallback((error: unknown) => {
    notify(error instanceof ApiError ? error.displayMessage : error instanceof Error ? error.message : t("assetGovernance.operation_failed"), { type: "error" });
  }, [notify, t]);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const query = new URLSearchParams({ page: "1", page_size: "50" });
      if (stateFilter) query.set("state", stateFilter);
      const data = await unwrap(api.get<ApiEnvelope<CaseList>>(`/knowledge-ops/change-cases?${query.toString()}`));
      setCases(data.items ?? []);
      setTotal(data.total ?? 0);
    } catch (error) {
      fail(error);
    } finally {
      setLoading(false);
    }
  }, [fail, stateFilter]);

  useEffect(() => { void load(); }, [load]);

  const openDetail = async (item: ChangeCase) => {
    try {
      const data = await unwrap(api.get<ApiEnvelope<CaseDetail>>(`/knowledge-ops/change-cases/${item.id}`));
      setSelected(data);
      setExpectedVersion(String(data.case.row_version));
      setReason("");
      setRunID(data.case.validation_run_id || "");
    } catch (error) {
      fail(error);
    }
  };

  const act = async (item: ChangeCase, path: string) => {
    const allowed = path === "publish" ? canExecuteLogicalDocument : path === "risk-acceptance" ? canAcceptRisk : canManageLifecycle;
    if (!allowed) return;
    const version = Number(expectedVersion || item.row_version);
    const body: Record<string, unknown> = { expected_row_version: version };
    if (path === "publish" || path === "cancel" || path === "approval" || path === "risk-acceptance") body.reason = reason;
    if (path === "validation") {
      body.validation_run_id = runID;
      body.decision = "";
    }
    setBusy(true);
    try {
      await api.post(`/knowledge-ops/change-cases/${item.id}/${path}`, body);
      notify(t("assetGovernance.change_action_success"), { type: "success" });
      await load();
      await openDetail(item);
    } catch (error) {
      fail(error);
    } finally {
      setBusy(false);
    }
  };

  const retryCleanup = async (item: ChangeCase) => {
    if (!canManageLifecycle) return;
    setBusy(true);
    try {
      await api.post(`/knowledge-lifecycle/retirements/${item.id}/cleanup-retry`, {});
      notify(t("assetGovernance.change_action_success"), { type: "success" });
      await openDetail(item);
    } catch (error) {
      fail(error);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="space-y-4" data-testid="knowledge-change-workbench">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h2 className="text-base font-semibold">{t("assetGovernance.change_title")}</h2>
          <p className="text-xs text-muted-foreground">{t("assetGovernance.change_subtitle")}</p>
        </div>
        <div className="flex gap-2">
          <select
            aria-label={t("assetGovernance.change_state_filter")}
            className="rounded border bg-background px-2 py-1 text-sm"
            value={stateFilter}
            onChange={(event) => setStateFilter(event.target.value)}
          >
            <option value="">{t("assetGovernance.change_all_states")}</option>
            {["detected", "impact_pending", "impact_ready", "validation_pending", "validation_failed", "approval_pending", "publish_pending", "published", "retirement_pending", "retired", "cancelled"].map((state) => (
              <option key={state} value={state}>{t(`assetGovernance.change_state_${state}`)}</option>
            ))}
          </select>
          <Button variant="outline" size="sm" onClick={() => void load()} disabled={busy}>{t("assetGovernance.refresh")}</Button>
        </div>
      </div>

      {loading ? <p className="text-sm text-muted-foreground">{t("assetGovernance.change_loading")}</p> : null}
      {!loading && cases.length === 0 ? <p className="text-sm text-muted-foreground">{t("assetGovernance.change_empty")}</p> : null}

      <div className="space-y-2">
        {cases.map((item) => {
          const action = primaryAction(item);
          const canRunPrimary = action !== null && (action.path === "publish" ? canExecuteLogicalDocument : canManageLifecycle);
          return (
            <Card key={item.id}>
              <CardHeader className="pb-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <CardTitle className="text-sm">
                    {item.asset_type} · {item.asset_id}
                  </CardTitle>
                  <span className={`rounded px-2 py-1 text-xs ${stateTone(item.state)}`}>
                    {t(`assetGovernance.change_state_${item.state}`)}
                  </span>
                </div>
              </CardHeader>
              <CardContent className="space-y-2">
                <div className="flex flex-wrap gap-2 text-xs text-muted-foreground">
                  <span>{t("assetGovernance.change_change_type")}: {item.change_type}</span>
                  <span>{t("assetGovernance.change_impact")}: {item.impact_level}</span>
                  <span>
                    {item.impact_index_status === "not_built"
                      ? t("assetGovernance.change_index_not_built")
                      : item.impact_index_status}
                  </span>
                  {item.validation_decision ? <span>{t("assetGovernance.change_validation")}: {item.validation_decision}</span> : null}
                  {item.last_error ? <span className="text-destructive">{t("assetGovernance.change_last_error")}: {item.last_error}</span> : null}
                </div>
                <div className="flex flex-wrap gap-2">
                  {action && canRunPrimary ? (
                    <Button size="sm" disabled={busy} onClick={() => void act(item, action.path)}>
                      {t(`assetGovernance.${action.key}`)}
                    </Button>
                  ) : null}
                  <Button size="sm" variant="outline" onClick={() => void openDetail(item)}>
                    {t("assetGovernance.change_expert_view")}
                  </Button>
                </div>
              </CardContent>
            </Card>
          );
        })}
      </div>
      <p className="text-xs text-muted-foreground">{t("assetGovernance.change_total")}: {total}</p>

      {selected ? (
        <Card data-testid="knowledge-change-expert">
          <CardHeader>
            <CardTitle className="text-sm">{t("assetGovernance.change_expert_title")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3 text-xs">
            <div className="grid gap-2 md:grid-cols-2">
              <div>{t("assetGovernance.change_analysis_seq")}: {selected.case.impact_level} / {selected.case.impact_index_status}</div>
              <div>{t("assetGovernance.change_attempts")}: {selected.case.attempt_count}</div>
              <div>{t("assetGovernance.change_validation_run")}: {selected.case.validation_run_id || "-"}</div>
              <div>{t("assetGovernance.change_approval")}: {selected.case.approval_id || "-"}</div>
              <div>{t("assetGovernance.change_publish_attempt")}: {selected.case.publish_attempt_id || "-"}</div>
              <div>{t("assetGovernance.change_row_version")}: {selected.case.row_version}</div>
              {selected.case.risk_accepted_at ? (
                <div className="md:col-span-2 rounded border bg-muted/40 px-2 py-1">
                  <div className="font-medium">{t("assetGovernance.change_risk_accepted")}</div>
                  <div>{t("assetGovernance.change_risk_accepted_by")}: {selected.case.risk_accepted_by || "-"}</div>
                  <div>{t("assetGovernance.change_risk_accepted_at")}: {selected.case.risk_accepted_at}</div>
                  <div>{t("assetGovernance.change_risk_acceptance_reason")}: {selected.case.risk_acceptance_reason || "-"}</div>
                </div>
              ) : null}
            </div>
            <div className="grid gap-3 md:grid-cols-2">
              <div className="space-y-1">
                <Label htmlFor="change-expected-version" className="text-xs">{t("assetGovernance.change_expected_version")}</Label>
                <Input id="change-expected-version" type="number" min={1} value={expectedVersion} onChange={(event) => setExpectedVersion(event.target.value)} />
              </div>
              <div className="space-y-1">
                <Label htmlFor="change-validation-run" className="text-xs">{t("assetGovernance.change_validation_run")}</Label>
                <Input id="change-validation-run" placeholder={t("assetGovernance.change_validation_run_placeholder")} value={runID} onChange={(event) => setRunID(event.target.value)} />
              </div>
              <div className="space-y-1 md:col-span-2">
                <Label htmlFor="change-reason" className="text-xs">{t("assetGovernance.change_reason")}</Label>
                <Input id="change-reason" placeholder={t("assetGovernance.change_reason")} value={reason} onChange={(event) => setReason(event.target.value)} />
              </div>
            </div>
            <div className="space-y-1">
              <div className="font-medium">{t("assetGovernance.change_impact_items")}</div>
              {selected.impact_items.length === 0 ? (
                <p className="text-muted-foreground">
                  {selected.case.impact_index_status === "not_built"
                    ? t("assetGovernance.change_index_not_built")
                    : t("assetGovernance.change_no_impacts")}
                </p>
              ) : selected.impact_items.map((impact) => (
                <div key={impact.id} className="rounded border bg-muted/40 px-2 py-1">
                  <div className="font-medium">{impact.dependency_type} · {impact.target_type}:{impact.target_id}</div>
                  <div className="text-muted-foreground">
                    {impact.impact_status} · {impact.required_action} · {impact.reason || "-"}
                  </div>
                </div>
              ))}
            </div>
            {canManageLifecycle ? (
              <div className="flex flex-wrap gap-2">
                {canAcceptRisk && ["validation_pending", "approval_pending"].includes(selected.case.state) ? (
                  <>
                    <span className="self-center text-muted-foreground">{t("assetGovernance.change_risk_acceptance_hint")}</span>
                    <Button size="sm" variant="outline" disabled={busy} onClick={() => void act(selected.case, "risk-acceptance")}>
                      {t("assetGovernance.change_action_accept_risk")}
                    </Button>
                  </>
                ) : null}
                {selected.case.state === "retirement_pending" ? (
                  <Button size="sm" variant="outline" disabled={busy} onClick={() => void retryCleanup(selected.case)}>
                    {t("assetGovernance.change_action_retry_cleanup")}
                  </Button>
                ) : null}
                {!["published", "retired", "cancelled"].includes(selected.case.state) ? (
                  <Button size="sm" variant="outline" disabled={busy} onClick={() => void act(selected.case, "cancel")}>
                    {t("assetGovernance.change_action_cancel")}
                  </Button>
                ) : null}
              </div>
            ) : null}
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
};
