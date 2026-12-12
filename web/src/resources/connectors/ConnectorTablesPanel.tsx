import { useCallback, useEffect, useState } from "react";
import { useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { api, ApiError } from "@/lib/api";
import { ConnectorTableAdoptDialog } from "./ConnectorTableAdoptDialog";
import { ConnectorTableRetireDialog } from "./ConnectorTableRetireDialog";

export type ConnectorTableRow = {
  name: string;
  kind?: string;
  estimated_rows?: number;
  primary_key?: string[];
  columns?: Array<{ name: string; data_type?: string }>;
  configured: boolean;
  drift?: string;
  docs: number;
  last_run?: ConnectorTableRunRow;
};

export type ConnectorTableRunRow = {
  table: string;
  status?: string;
  added?: number;
  changed?: number;
  deleted?: number;
  skipped?: number;
  failed?: number;
  rows?: number;
  error?: string;
};

export type ConnectorTableGoneRow = {
  table: string;
  docs: number;
  last_run?: ConnectorTableRunRow;
};

type TablesPayload = {
  items?: ConnectorTableRow[];
  missing?: ConnectorTableGoneRow[];
  pending_new?: string[];
};

interface Envelope<T> {
  code: number;
  data: T;
  message?: string;
}

/** The server's answer when a provider has no tables to discover (doc/409 T06). */
const CODE_DISCOVERY_UNSUPPORTED = 40333;

function tableStatusVariant(status?: string): "default" | "secondary" | "destructive" | "outline" {
  if (status === "ok") return "default";
  if (status === "failed") return "destructive";
  if (status === "deferred") return "secondary";
  return "outline";
}

const formatRows = (rows?: number) => (rows && rows > 0 ? rows.toLocaleString() : "—");

/**
 * ConnectorTablesPanel – the detail page's read-only "tables" view (doc/410 §8.4,
 * §9.4).
 *
 * Three columns, because they answer three different questions: what the binding
 * publishes from, what the source has that it does not publish from, and what it
 * publishes from that the source no longer has. The last two cost money and trust
 * respectively, so each row carries the number that makes the decision concrete —
 * the live document count — and the last run's verdict on it.
 *
 * The two writes live one per column, and both are behind their own confirmation
 * (doc/410 §3.4, §12 P6): adopting a table the source grew publishes rows nobody has
 * seen yet, and taking one offline tombstones documents readers are using. The
 * panel's job is to make the drift visible with the numbers that decision needs —
 * it never writes from a row click.
 */
export function ConnectorTablesPanel({
  connectorId,
  canManage = true,
}: {
  connectorId: string;
  /**
   * The two writes below are `connector:manage` at the router
   * (`internal/router/access.go`), so a read-only role must not be shown them:
   * a button whose request answers 403 is a promise the page cannot keep. The
   * readings stay — the list itself is a GET under `connector:read`.
   */
  canManage?: boolean;
}) {
  const t = useTranslate();
  const [payload, setPayload] = useState<TablesPayload | null>(null);
  const [unsupported, setUnsupported] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [adopting, setAdopting] = useState("");
  const [retiring, setRetiring] = useState("");

  const load = useCallback(async () => {
    if (!connectorId) return;
    setLoading(true);
    setError(null);
    try {
      const res = await api.get<Envelope<TablesPayload>>(`/connectors/${connectorId}/tables`);
      if (res.data.code !== 0) {
        throw new ApiError(200, res.data.code, res.data.message || "request failed");
      }
      setPayload(res.data.data ?? {});
      setUnsupported(false);
    } catch (err) {
      // A source without tables (REST, filesystem) refuses discovery with 40333. That
      // is not a failure of this page: there is no tables section to draw, so it is
      // not drawn rather than shown as a broken panel.
      if (err instanceof ApiError && err.code === CODE_DISCOVERY_UNSUPPORTED) {
        setUnsupported(true);
        return;
      }
      setError(err instanceof ApiError ? err.displayMessage : t("connectors.tables.load_failed"));
    } finally {
      setLoading(false);
    }
  }, [connectorId, t]);

  useEffect(() => {
    void load();
  }, [load]);

  const configured = (payload?.items ?? []).filter((row) => row.configured);
  const pendingNew = payload?.pending_new ?? [];
  const missing = payload?.missing ?? [];
  const present = new Set((payload?.items ?? []).map((row) => row.name));
  const goneNames = new Set(missing.map((row) => row.table));
  // A `pending_new` name is one the source reported, so it is present by definition;
  // the filter keeps a stale pair from two different reads out of both columns.
  const pending = pendingNew.filter((name) => !goneNames.has(name) && present.has(name));

  if (unsupported) return null;

  return (
    <section className="space-y-3" aria-label={t("connectors.tables.title")}>
      <div className="flex items-center justify-between">
        <h3 className="text-sm font-semibold">{t("connectors.tables.title")}</h3>
        <Button size="sm" variant="outline" onClick={() => void load()} disabled={loading}>
          {t("connectors.tables.refresh")}
        </Button>
      </div>
      {error ? (
        <div role="alert" className="rounded border border-destructive/40 bg-destructive/5 p-3 text-sm">
          {error}
        </div>
      ) : null}
      {loading && payload === null ? (
        <div className="rounded border p-4 text-sm text-muted-foreground">{t("connectors.tables.loading")}</div>
      ) : (
        <div className="grid gap-3 lg:grid-cols-3">
          <TableColumn
            title={t("connectors.tables.configured_title")}
            hint={t("connectors.tables.configured_hint")}
            testId="configured"
            empty={t("connectors.tables.configured_empty")}
          >
            {configured.map((row) => (
              <li key={row.name} className="border-t p-2 first:border-t-0" data-configured-table={row.name}>
                <div className="flex flex-wrap items-center gap-2">
                  <code className="text-xs">{row.name}</code>
                  <span className="text-xs text-muted-foreground">
                    {row.kind === "view" ? t("connectors.tables.kind_view") : t("connectors.tables.kind_table")}
                  </span>
                  {row.last_run?.status ? (
                    <Badge variant={tableStatusVariant(row.last_run.status)}>
                      {t(`connectors.tables.status_${row.last_run.status}`)}
                    </Badge>
                  ) : null}
                </div>
                <dl className="mt-1 grid grid-cols-2 gap-x-3 gap-y-0.5 text-xs">
                  <dt className="text-muted-foreground">{t("connectors.tables.docs")}</dt>
                  <dd data-table-docs={row.name}>{row.docs}</dd>
                  <dt className="text-muted-foreground">{t("connectors.tables.primary_key")}</dt>
                  <dd className="break-all">{(row.primary_key ?? []).join(", ") || "—"}</dd>
                  <dt className="text-muted-foreground">{t("connectors.tables.estimated_rows")}</dt>
                  <dd>{formatRows(row.estimated_rows)}</dd>
                </dl>
                {row.last_run?.error ? (
                  <p className="mt-1 break-words text-xs text-destructive">{row.last_run.error}</p>
                ) : null}
                {canManage ? (
                  <Button
                    size="sm"
                    variant="ghost"
                    className="mt-2"
                    data-retire-table={row.name}
                    onClick={() => setRetiring(row.name)}
                  >
                    {t("connectors.tables.retire")}
                  </Button>
                ) : null}
              </li>
            ))}
          </TableColumn>

          <TableColumn
            title={t("connectors.tables.pending_title")}
            hint={t("connectors.tables.pending_hint")}
            testId="pending"
            empty={t("connectors.tables.pending_empty")}
          >
            {pending.map((name) => (
              <li key={name} className="border-t p-2 first:border-t-0" data-pending-table={name}>
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <code className="text-xs">{name}</code>
                  {canManage ? (
                    <Button size="sm" data-adopt-table={name} onClick={() => setAdopting(name)}>
                      {t("connectors.tables.adopt")}
                    </Button>
                  ) : null}
                </div>
              </li>
            ))}
          </TableColumn>

          <TableColumn
            title={t("connectors.tables.missing_title")}
            hint={t("connectors.tables.missing_hint")}
            testId="missing"
            empty={t("connectors.tables.missing_empty")}
          >
            {missing.map((row) => (
              <li key={row.table} className="border-t p-2 first:border-t-0" data-missing-table={row.table}>
                <div className="flex flex-wrap items-center gap-2">
                  <code className="text-xs">{row.table}</code>
                  <Badge variant="destructive">{t("connectors.tables.drift_table_missing")}</Badge>
                </div>
                <p className="mt-1 text-xs">
                  {t("connectors.tables.missing_docs", { count: row.docs })}
                </p>
                {row.last_run?.error ? (
                  <p className="mt-1 break-words text-xs text-destructive">{row.last_run.error}</p>
                ) : null}
                {canManage ? (
                  <Button
                    size="sm"
                    variant="ghost"
                    className="mt-2"
                    data-retire-table={row.table}
                    onClick={() => setRetiring(row.table)}
                  >
                    {t("connectors.tables.retire")}
                  </Button>
                ) : null}
              </li>
            ))}
          </TableColumn>
        </div>
      )}
      <ConnectorTableAdoptDialog
        connectorId={connectorId}
        table={adopting}
        open={adopting !== ""}
        onClose={() => setAdopting("")}
        onAdopted={() => {
          setAdopting("");
          void load();
        }}
      />
      <ConnectorTableRetireDialog
        connectorId={connectorId}
        table={retiring}
        open={retiring !== ""}
        onClose={() => setRetiring("")}
        onRetired={() => {
          setRetiring("");
          void load();
        }}
      />
    </section>
  );
}

function TableColumn({
  title,
  hint,
  empty,
  testId,
  children,
}: {
  title: string;
  hint: string;
  empty: string;
  testId: string;
  children: React.ReactNode;
}) {
  const hasRows = Array.isArray(children) ? children.length > 0 : Boolean(children);
  return (
    <div className="rounded border" data-table-column={testId}>
      <div className="border-b bg-muted/50 p-2">
        <p className="text-sm font-medium">{title}</p>
        <p className="text-xs text-muted-foreground">{hint}</p>
      </div>
      {hasRows ? (
        <ul className="text-sm" aria-label={title}>{children}</ul>
      ) : (
        <p className="p-3 text-sm text-muted-foreground">{empty}</p>
      )}
    </div>
  );
}
