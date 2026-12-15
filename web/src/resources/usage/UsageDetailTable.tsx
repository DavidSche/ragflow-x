import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { StackedTable } from "@/components/ui/stacked-table";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { api, ApiError, unwrap, type ApiEnvelope } from "../../lib/api";
import {
  UsageFilterCombobox,
  UsageFilterSelect,
  useUsageFilterOptions,
} from "./UsageFilterSelect";

interface CostMetric {
  id: string;
  request_id: string;
  tenant_id: string;
  user_id: string;
  key_id: string;
  model: string;
  scenario: string;
  chat_id: string;
  session_id: string;
  dataset_ids: string;
  tokens_in: number;
  tokens_out: number;
  estimated_cost: number;
  created_at: string;
}

interface PageEnvelope<T> {
  items: T[];
  total: number;
}

export interface UsageDetailFilters {
  tenant_id: string;
  user_id: string;
  key_id: string;
  chat_id: string;
  model: string;
  scenario: string;
}

const emptyFilters = {
  tenant_id: "", user_id: "", key_id: "", chat_id: "", model: "", scenario: "",
};

export const buildUsageDetailParams = (
  filters: typeof emptyFilters,
  governanceScope: boolean,
): URLSearchParams => {
  const params = new URLSearchParams({ page: "1", page_size: "20" });
  if (governanceScope) params.set("scope", "all");
  for (const [key, value] of Object.entries(filters)) {
    if (value.trim()) params.set(key, value.trim());
  }
  return params;
};

const shortID = (value: string) => (value ? `${value.slice(0, 8)}…` : "-");
const formatTime = (value: string) => (value ? new Date(value).toLocaleString() : "-");

export const UsageDetailPanel = () => {
  const t = useTranslate();
  const { data: governanceScope } = useCanAccess({
    resource: "usage",
    action: "governance.read",
  });
  const [filters, setFilters] = useState(emptyFilters);
  const filterOptions = useUsageFilterOptions();
  const [page, setPage] = useState(1);
  const [items, setItems] = useState<CostMetric[]>([]);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const result = await unwrap(api.get<ApiEnvelope<PageEnvelope<CostMetric>>>(
        `/usage/details?${buildUsageDetailParams(filters, governanceScope === true)}`,
      ));
      setItems(result.items ?? []);
      setTotal(result.total ?? 0);
      setError("");
    } catch (err) {
      setItems([]);
      setTotal(0);
      setError(err instanceof ApiError ? err.displayMessage : t("usage.detail_load_failed"));
    } finally {
      setLoading(false);
    }
  }, [filters, governanceScope, t]);

  useEffect(() => {
    void load();
  }, [load, page]);

  const setFilter = (key: keyof typeof emptyFilters, value: string) => {
    setPage(1);
    setFilters((prev) => ({ ...prev, [key]: value }));
  };
  const totalPages = Math.max(1, Math.ceil(total / 20));

  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle className="text-sm font-medium">{t("usage.detail_title")}</CardTitle>
      </CardHeader>
      <CardContent>
        <div className="grid gap-2 md:grid-cols-3 xl:grid-cols-6">
          {/* Dropdowns, because every one of these dimensions is an ID or a
              closed vocabulary (model, scenario) that the caller should pick
              from data, not retype. */}
          <UsageFilterSelect filterKey="model" value={filters.model} options={filterOptions.models} onChange={(value) => setFilter("model", value)} />
          <UsageFilterSelect filterKey="scenario" value={filters.scenario} options={filterOptions.scenarios} onChange={(value) => setFilter("scenario", value)} />
          <UsageFilterCombobox filterKey="chat_id" dimension="chats" value={filters.chat_id} options={filterOptions.chats} onChange={(value) => setFilter("chat_id", value)} />
          <UsageFilterSelect filterKey="user_id" value={filters.user_id} options={filterOptions.users} onChange={(value) => setFilter("user_id", value)} />
          <UsageFilterSelect filterKey="key_id" value={filters.key_id} options={filterOptions.keys} onChange={(value) => setFilter("key_id", value)} />
          {governanceScope ? (
            <UsageFilterSelect filterKey="tenant_id" value={filters.tenant_id} options={filterOptions.tenants} onChange={(value) => setFilter("tenant_id", value)} />
          ) : null}
        </div>
        {loading ? (
          <Skeleton className="mt-3 h-24 w-full" />
        ) : error ? (
          <p className="mt-3 text-sm text-destructive">{error}</p>
        ) : items.length === 0 ? (
          <p className="mt-3 text-sm text-muted-foreground">{t("usage.detail_empty")}</p>
        ) : (
          <StackedTable
            testId="usage-detail"
            minWidth="md:min-w-[900px]"
            rowKey={(item) => item.request_id}
            rows={items}
            columns={[
              { key: "created_at", label: t("usage.created_at"), render: (item) => formatTime(item.created_at) },
              { key: "request_id", label: t("usage.request_id"), className: "font-mono text-xs", render: (item) => shortID(item.request_id) },
              { key: "assistant", label: t("usage.assistant"), className: "font-mono text-xs", render: (item) => shortID(item.chat_id) },
              { key: "model", label: t("usage.model"), render: (item) => item.model || "-" },
              { key: "scenario", label: t("usage.scenario"), render: (item) => item.scenario || "-" },
              { key: "tokens_in", label: t("usage.tokens_in"), className: "tabular-nums", render: (item) => item.tokens_in },
              { key: "tokens_out", label: t("usage.tokens_out"), className: "tabular-nums", render: (item) => item.tokens_out },
              { key: "estimated_cost", label: t("usage.estimated_cost"), className: "tabular-nums", render: (item) => Number(item.estimated_cost ?? 0).toFixed(4) },
            ]}
          />
        )}
        <div className="mt-3 flex items-center justify-between text-sm">
          <span className="text-muted-foreground">{t("usage.total")}: {total}</span>
          <div className="flex gap-2">
            <Button variant="outline" size="sm" disabled={page <= 1 || loading} onClick={() => setPage((value) => Math.max(1, value - 1))}>
              {t("usage.previous")}
            </Button>
            <span className="self-center">{page} / {totalPages}</span>
            <Button variant="outline" size="sm" disabled={page >= totalPages || loading} onClick={() => setPage((value) => value + 1)}>
              {t("usage.next")}
            </Button>
          </div>
        </div>
      </CardContent>
    </Card>
  );
};
