import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useTranslate } from "ra-core";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { StackedTable } from "@/components/ui/stacked-table";
import { api, ApiError, unwrap, type ApiEnvelope } from "../../lib/api";
import {
  UsageFilterCombobox,
  UsageFilterSelect,
  useUsageFilterOptions,
} from "./UsageFilterSelect";

interface OperationalAttributionRow {
  tenant_id: string;
  project_id: string;
  assistant_id: string;
  assistant_release_id: string;
  scenario: string;
  requests: number;
  failed: number;
  no_answer: number;
  tokens_in: number;
  tokens_out: number;
  estimated_cost: number;
  avg_latency_ms: number;
  quota_consumed_tokens: number;
}

const emptyFilters = {
  project_id: "",
  assistant_id: "",
  assistant_release_id: "",
  scenario: "",
  tenant_id: "",
  date_from: "",
  date_to: "",
};

export const buildOperationalAttributionParams = (
  filters: typeof emptyFilters,
  governanceScope: boolean,
): URLSearchParams => {
  const source = governanceScope ? filters : { ...filters, tenant_id: "" };
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(source)) {
    if (value.trim()) params.set(key, value.trim());
  }
  return params;
};

const shortID = (value: string) => (value ? `${value.slice(0, 8)}…` : "-");

export const OperationalAttributionPanel = () => {
  const t = useTranslate();
  const { data: governanceScope } = useCanAccess({
    resource: "usage",
    action: "governance.read",
  });
  const [filters, setFilters] = useState(emptyFilters);
  const filterOptions = useUsageFilterOptions();
  const [items, setItems] = useState<OperationalAttributionRow[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const result = await unwrap(api.get<ApiEnvelope<OperationalAttributionRow[]>>(
        `/usage/attribution?${buildOperationalAttributionParams(filters, governanceScope === true)}`,
      ));
      setItems(result ?? []);
      setError("");
    } catch (err) {
      setItems([]);
      setError(err instanceof ApiError ? err.displayMessage : t("usage.attribution_load_failed"));
    } finally {
      setLoading(false);
    }
  }, [filters, governanceScope, t]);

  useEffect(() => {
    void load();
  }, [load]);

  const setFilter = (key: keyof typeof emptyFilters, value: string) => {
    setFilters((prev) => ({ ...prev, [key]: value }));
  };

  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle className="text-sm font-medium">{t("usage.attribution_title")}</CardTitle>
      </CardHeader>
      <CardContent>
        <div className="grid gap-2 md:grid-cols-3 xl:grid-cols-6">
          {/* Attribution dimensions are IDs from the trace ledger; picking them
              from the data beats asking an operator to paste a 32-char ID. */}
          <UsageFilterSelect filterKey="project_id" value={filters.project_id} options={filterOptions.projects} onChange={(value) => setFilter("project_id", value)} />
          <UsageFilterCombobox filterKey="assistant_id" dimension="assistants" value={filters.assistant_id} options={filterOptions.assistants} onChange={(value) => setFilter("assistant_id", value)} />
          <UsageFilterSelect filterKey="assistant_release_id" value={filters.assistant_release_id} options={filterOptions.releases} onChange={(value) => setFilter("assistant_release_id", value)} />
          <UsageFilterSelect filterKey="scenario" value={filters.scenario} options={filterOptions.scenarios} onChange={(value) => setFilter("scenario", value)} />
          <Input
            type="date"
            aria-label={t("usage.filter_date_from")}
            value={filters.date_from}
            onChange={(event) => setFilter("date_from", event.target.value)}
          />
          <Input
            type="date"
            aria-label={t("usage.filter_date_to")}
            value={filters.date_to}
            onChange={(event) => setFilter("date_to", event.target.value)}
          />
          {governanceScope ? (
            <UsageFilterSelect filterKey="tenant_id" value={filters.tenant_id} options={filterOptions.tenants} onChange={(value) => setFilter("tenant_id", value)} />
          ) : null}
        </div>
        {loading ? (
          <Skeleton className="mt-3 h-24 w-full" />
        ) : error ? (
          <p className="mt-3 text-sm text-destructive">{error}</p>
        ) : items.length === 0 ? (
          <p className="mt-3 text-sm text-muted-foreground">{t("usage.attribution_empty")}</p>
        ) : (
          <StackedTable
            testId="usage-attribution"
            minWidth="md:min-w-[1400px]"
            rowKey={(item) => `${item.tenant_id}-${item.project_id}-${item.assistant_id}-${item.assistant_release_id}-${item.scenario}`}
            rows={items}
            columns={[
              { key: "project_id", label: t("usage.project"), className: "font-mono text-xs", render: (item) => shortID(item.project_id) },
              { key: "assistant_id", label: t("usage.assistant"), className: "font-mono text-xs", render: (item) => shortID(item.assistant_id) },
              { key: "assistant_release_id", label: t("usage.assistant_release"), className: "font-mono text-xs", render: (item) => shortID(item.assistant_release_id) },
              { key: "scenario", label: t("usage.scenario"), render: (item) => item.scenario || "-" },
              { key: "requests", label: t("usage.requests"), className: "tabular-nums", render: (item) => item.requests },
              { key: "failed", label: t("usage.failed"), className: "tabular-nums", render: (item) => item.failed },
              { key: "no_answer", label: t("usage.no_answer"), className: "tabular-nums", render: (item) => item.no_answer },
              { key: "tokens_in", label: t("usage.tokens_in"), className: "tabular-nums", render: (item) => item.tokens_in },
              { key: "tokens_out", label: t("usage.tokens_out"), className: "tabular-nums", render: (item) => item.tokens_out },
              { key: "estimated_cost", label: t("usage.estimated_cost"), className: "tabular-nums", render: (item) => `$${Number(item.estimated_cost ?? 0).toFixed(4)}` },
              { key: "avg_latency_ms", label: t("usage.avg_latency"), className: "tabular-nums", render: (item) => `${Math.round(Number(item.avg_latency_ms ?? 0))} ms` },
              { key: "quota_consumed_tokens", label: t("usage.quota_tokens"), className: "tabular-nums", render: (item) => item.quota_consumed_tokens },
            ]}
          />
        )}
      </CardContent>
    </Card>
  );
};
