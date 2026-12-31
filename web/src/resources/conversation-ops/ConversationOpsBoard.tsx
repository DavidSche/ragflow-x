import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { api, ApiError } from "../../lib/api";

interface Envelope<T> { code: number; data: T }
interface PageEnvelope<T> { items: T[]; total: number; page: number; page_size: number }
interface AttributionGaps { retrieved_complete: number; retrieved_partial: number; retrieved_unknown: number; cited_complete: number; cited_partial: number; cited_unknown: number; missing_dataset_events: number }
interface Summary { total_turns: number; active_users: number; active_sessions: number; legacy_owner_turns: number; unassigned_turns: number; completed: number; no_answer: number; failed: number; citation_rate: number; no_answer_rate: number; failure_rate: number; tokens_in: number; tokens_out: number; avg_duration_ms: number; attribution_coverage: number; attribution_gaps: AttributionGaps }
interface TrendPoint { date: string; turns: number; active_users: number; active_sessions: number }
interface TopDataset { dataset_id: string; dataset_name?: string; turns: number; citations: number; last_cited_at: string; dataset_exists: boolean }
interface OpsUser { user_id: string; turns: number; active_sessions: number; completed: number; no_answer: number; failed: number; citations: number; avg_duration_ms: number; last_at: string }
interface Dashboard { date_from: string; date_to: string; metadata_only: boolean; summary: Summary; trend: TrendPoint[]; top_datasets: TopDataset[]; by_user: OpsUser[]; legacy_attribution_note: string }
interface Session { session_id: string; user_id: string; app_type: string; app_id: string; first_at: string; last_at: string; turns: number; completed: number; no_answer: number; failed: number; legacy_owner_turns: number; citations: number; tokens_in: number; tokens_out: number; avg_duration_ms: number; retrieved_complete: number; retrieved_partial: number; retrieved_unknown: number; cited_complete: number; cited_partial: number; cited_unknown: number; missing_dataset_events: number }
interface Turn { id: string; request_id: string; user_id: string; attribution_source: string; app_type: string; app_id: string; status: string; citations_count: number; duration_ms: number; tokens_in: number; tokens_out: number; created_at: string; retrieved_attribution_completeness: string; cited_attribution_completeness: string; has_retrieved_dataset_set: boolean }
interface Detail { metadata_only: boolean; session: Session; turns: Turn[] }

const emptyGaps: AttributionGaps = { retrieved_complete: 0, retrieved_partial: 0, retrieved_unknown: 0, cited_complete: 0, cited_partial: 0, cited_unknown: 0, missing_dataset_events: 0 };
const emptySummary: Summary = { total_turns: 0, active_users: 0, active_sessions: 0, legacy_owner_turns: 0, unassigned_turns: 0, completed: 0, no_answer: 0, failed: 0, citation_rate: 0, no_answer_rate: 0, failure_rate: 0, tokens_in: 0, tokens_out: 0, avg_duration_ms: 0, attribution_coverage: 0, attribution_gaps: emptyGaps };

export const ConversationOpsBoard = () => {
  const t = useTranslate();
  const notify = useNotify();
  const { canAccess: canExport } = useCanAccess({ resource: "conversation-ops-export", action: "read" });
  const [dateFrom, setDateFrom] = useState("");
  const [dateTo, setDateTo] = useState("");
  const [appType, setAppType] = useState("");
  const [appID, setAppID] = useState("");
  const [userID, setUserID] = useState("");
  const [datasetID, setDatasetID] = useState("");
  const [dashboard, setDashboard] = useState<Dashboard | null>(null);
  const [sessions, setSessions] = useState<Session[]>([]);
  const [page, setPage] = useState(1);
  const [total, setTotal] = useState(0);
  const [detail, setDetail] = useState<Detail | null>(null);
  const [loading, setLoading] = useState(false);

  const query = useCallback(() => {
    const params = new URLSearchParams();
    if (dateFrom) params.set("date_from", dateFrom);
    if (dateTo) params.set("date_to", dateTo);
    if (appType) params.set("app_type", appType);
    if (appID) params.set("app_id", appID);
    if (userID) params.set("user_id", userID);
    if (datasetID) params.set("dataset_id", datasetID);
    return params;
  }, [dateFrom, dateTo, appType, appID, userID, datasetID]);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const base = query();
      const [summaryResponse, sessionsResponse] = await Promise.all([
        api.get<Envelope<Dashboard>>(`/conversation-ops/summary?${base.toString()}`),
        api.get<Envelope<PageEnvelope<Session>>>(`/conversation-ops/sessions?${base.toString()}&page=${page}&page_size=20`),
      ]);
      setDashboard(summaryResponse.data.data);
      setSessions(sessionsResponse.data.data.items ?? []);
      setTotal(sessionsResponse.data.data.total ?? 0);
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("conversationOps.load_failed"), { type: "error" });
    } finally {
      setLoading(false);
    }
  }, [notify, page, query, t]);

  useEffect(() => { void load(); }, [load]);

  const openDetail = async (sessionID: string) => {
    try {
      const response = await api.get<Envelope<Detail>>(`/conversation-ops/sessions/${encodeURIComponent(sessionID)}?${query().toString()}`);
      setDetail(response.data.data);
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("conversationOps.load_failed"), { type: "error" });
    }
  };

  const exportCSV = async () => {
    try {
      const response = await api.get(`/conversation-ops/sessions/export?${query().toString()}`, { responseType: "blob" });
      const url = URL.createObjectURL(new Blob([response.data], { type: "text/csv;charset=utf-8" }));
      const anchor = document.createElement("a");
      anchor.href = url;
      anchor.download = `conversation-ops-${new Date().toISOString().slice(0, 10)}.csv`;
      anchor.click();
      URL.revokeObjectURL(url);
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("conversationOps.export_failed"), { type: "error" });
    }
  };

  const summary = dashboard?.summary ?? emptySummary;
  return (
    <div className="space-y-4 p-4">
      <Card>
        <CardHeader><CardTitle>{t("conversationOps.title")}</CardTitle></CardHeader>
        <CardContent className="space-y-3">
          <div className="flex flex-wrap items-end gap-2">
            <Input aria-label={t("conversationOps.date_from")} type="date" value={dateFrom} onChange={(event) => { setDateFrom(event.target.value); setPage(1); }} />
            <Input aria-label={t("conversationOps.date_to")} type="date" value={dateTo} onChange={(event) => { setDateTo(event.target.value); setPage(1); }} />
            <Input aria-label={t("conversationOps.app_type")} placeholder={t("conversationOps.app_type")} value={appType} onChange={(event) => { setAppType(event.target.value); setPage(1); }} />
            <Input aria-label={t("conversationOps.app_id")} placeholder={t("conversationOps.app_id")} value={appID} onChange={(event) => { setAppID(event.target.value); setPage(1); }} />
            <Input aria-label={t("conversationOps.user_id")} placeholder={t("conversationOps.user_id")} value={userID} onChange={(event) => { setUserID(event.target.value); setPage(1); }} />
            <Input aria-label={t("conversationOps.dataset_id")} placeholder={t("conversationOps.dataset_id")} value={datasetID} onChange={(event) => { setDatasetID(event.target.value); setPage(1); }} />
            <Button size="sm" onClick={() => void load()} disabled={loading}>{t("ra.action.refresh")}</Button>
            {canExport && <Button size="sm" variant="outline" onClick={() => void exportCSV()}>{t("conversationOps.export_csv")}</Button>}
          </div>
          <p className="text-xs text-muted-foreground">{t("conversationOps.metadata_only")} · {dashboard?.legacy_attribution_note ?? ""}</p>
          <div className="grid grid-cols-2 gap-2 md:grid-cols-4">
            {([
              ["total_turns", summary.total_turns], ["active_users", summary.active_users],
              ["active_sessions", summary.active_sessions], ["legacy_owner_turns", summary.legacy_owner_turns],
              ["completed", summary.completed], ["no_answer", summary.no_answer], ["failed", summary.failed],
              ["attribution_coverage", summary.attribution_coverage],
            ] as [string, number][]).map(([key, value]) => (
              <div key={key} className="rounded border p-2">
                <div className="text-xs text-muted-foreground">{t(`conversationOps.kpi.${key}`)}</div>
                <div className="text-lg font-medium">{typeof value === "number" && key.endsWith("rate") ? value : Math.round(value * 100) / 100}</div>
              </div>
            ))}
          </div>
        </CardContent>
      </Card>
      <div className="grid gap-4 md:grid-cols-2">
        <Card>
          <CardHeader><CardTitle>{t("conversationOps.trend")}</CardTitle></CardHeader>
          <CardContent>
            <div className="space-y-1">
              {(dashboard?.trend ?? []).map((point) => (
                <div key={point.date} className="flex items-center gap-2 text-xs">
                  <span className="w-20 shrink-0 text-muted-foreground">{point.date}</span>
                  <span className="h-2 rounded bg-primary" style={{ width: `${Math.min(100, point.turns * 4)}%` }} />
                  <span>{point.turns}</span>
                </div>
              ))}
            </div>
          </CardContent>
        </Card>
        <Card>
          <CardHeader><CardTitle>{t("conversationOps.top_datasets")}</CardTitle></CardHeader>
          <CardContent>
            {(dashboard?.top_datasets ?? []).length === 0 ? <p className="text-sm text-muted-foreground">{t("conversationOps.empty")}</p> : (
              <table className="w-full text-sm">
                <thead><tr className="text-left text-muted-foreground">
                  <th className="p-1">{t("conversationOps.dataset")}</th><th className="p-1">{t("conversationOps.turns")}</th><th className="p-1">{t("conversationOps.citations")}</th>
                </tr></thead>
                <tbody>
                  {(dashboard?.top_datasets ?? []).map((dataset) => (
                    <tr key={dataset.dataset_id} className="border-t">
                      <td className="p-1">{dataset.dataset_exists ? dataset.dataset_name || dataset.dataset_id : `${dataset.dataset_id} (${t("conversationOps.dataset_missing")})`}</td>
                      <td className="p-1">{dataset.turns}</td><td className="p-1">{dataset.citations}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </CardContent>
        </Card>
      </div>
      <div className="grid gap-4 md:grid-cols-2">
        <Card>
          <CardHeader><CardTitle>{t("conversationOps.attribution_gaps")}</CardTitle></CardHeader>
          <CardContent>
            <div className="grid grid-cols-2 gap-2 text-xs md:grid-cols-4">
              {([
                ["retrieved_complete", summary.attribution_gaps?.retrieved_complete ?? 0],
                ["retrieved_partial", summary.attribution_gaps?.retrieved_partial ?? 0],
                ["retrieved_unknown", summary.attribution_gaps?.retrieved_unknown ?? 0],
                ["cited_complete", summary.attribution_gaps?.cited_complete ?? 0],
                ["cited_partial", summary.attribution_gaps?.cited_partial ?? 0],
                ["cited_unknown", summary.attribution_gaps?.cited_unknown ?? 0],
                ["missing_dataset_events", summary.attribution_gaps?.missing_dataset_events ?? 0],
              ] as [string, number][]).map(([key, value]) => (
                <div key={key} className="rounded border p-2">
                  <div className="text-muted-foreground">{t(`conversationOps.gap.${key}`)}</div>
                  <div className="font-medium">{value}</div>
                </div>
              ))}
            </div>
            <p className="mt-2 text-xs text-muted-foreground">{t("conversationOps.attribution_gaps_hint")}</p>
          </CardContent>
        </Card>
        <Card>
          <CardHeader><CardTitle>{t("conversationOps.by_user")}</CardTitle></CardHeader>
          <CardContent>
            {(dashboard?.by_user ?? []).length === 0 ? <p className="text-sm text-muted-foreground">{t("conversationOps.empty")}</p> : (
              <table className="w-full text-sm">
                <thead><tr className="text-left text-muted-foreground">
                  <th className="p-1">{t("conversationOps.user")}</th><th className="p-1">{t("conversationOps.turns")}</th>
                  <th className="p-1">{t("conversationOps.kpi.completed")}</th><th className="p-1">{t("conversationOps.kpi.no_answer")}</th>
                </tr></thead>
                <tbody>
                  {(dashboard?.by_user ?? []).map((user) => (
                    <tr key={user.user_id} className="border-t">
                      <td className="p-1">{user.user_id}</td><td className="p-1">{user.turns}</td>
                      <td className="p-1">{user.completed}</td><td className="p-1">{user.no_answer}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </CardContent>
        </Card>
      </div>
      <Card>
        <CardHeader><CardTitle>{t("conversationOps.sessions")}</CardTitle></CardHeader>
        <CardContent className="overflow-x-auto">
          <table className="w-full text-sm">
            <thead><tr className="text-left text-muted-foreground">
              <th className="p-2">{t("conversationOps.session")}</th><th className="p-2">{t("conversationOps.user")}</th>
              <th className="p-2">{t("conversationOps.app")}</th><th className="p-2">{t("conversationOps.turns")}</th>
              <th className="p-2">{t("conversationOps.last_at")}</th>
            </tr></thead>
            <tbody>
              {sessions.length === 0 && <tr><td colSpan={5} className="p-3 text-muted-foreground">{t("conversationOps.empty")}</td></tr>}
              {sessions.map((session) => (
                <tr key={session.session_id} className="border-t">
                  <td className="p-2"><Button size="sm" variant="outline" onClick={() => void openDetail(session.session_id)}>{session.session_id}</Button></td>
                  <td className="p-2">{session.user_id || "—"}</td>
                  <td className="p-2">{session.app_type} · {session.app_id}</td>
                  <td className="p-2">{session.turns}</td>
                  <td className="p-2">{session.last_at}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <div className="mt-2 flex items-center gap-2">
            <Button size="sm" variant="outline" disabled={page <= 1} onClick={() => setPage((value) => value - 1)}>‹</Button>
            <span className="text-xs">{page} / {Math.max(1, Math.ceil(total / 20))}</span>
            <Button size="sm" variant="outline" disabled={page * 20 >= total} onClick={() => setPage((value) => value + 1)}>›</Button>
          </div>
        </CardContent>
      </Card>
      {detail && (
        <Card>
          <CardHeader><CardTitle>{t("conversationOps.session_detail")} · {detail.session.session_id}</CardTitle></CardHeader>
          <CardContent className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead><tr className="text-left text-muted-foreground">
                <th className="p-2">{t("conversationOps.request")}</th><th className="p-2">{t("conversationOps.status")}</th>
                <th className="p-2">{t("conversationOps.citations")}</th><th className="p-2">{t("conversationOps.duration_ms")}</th>
                <th className="p-2">{t("conversationOps.created_at")}</th>
              </tr></thead>
              <tbody>
                {detail.turns.map((turn) => (
                  <tr key={turn.id} className="border-t">
                    <td className="p-2">{turn.request_id}</td>
                    <td className="p-2">{turn.status}</td>
                    <td className="p-2">{turn.citations_count}</td>
                    <td className="p-2">{turn.duration_ms}</td>
                    <td className="p-2">{turn.created_at}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </CardContent>
        </Card>
      )}
    </div>
  );
};
