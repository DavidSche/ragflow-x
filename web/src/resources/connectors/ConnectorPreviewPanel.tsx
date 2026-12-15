import { useCallback, useState } from "react";
import { useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { api, ApiError } from "@/lib/api";

/**
 * The dry-run answer (POST /connectors/{id}/preview). Only the fields this panel
 * renders are declared: the response has more, and a local mirror of it would be
 * a second description of the contract to keep in step.
 */
export type ConnectorPreviewEntryRow = {
  key: string;
  kind?: string;
  size?: number;
  revision?: string;
  change: string;
};

export type ConnectorPreviewTableRow = {
  table: string;
  status?: string;
  added?: number;
  changed?: number;
  deleted?: number;
  partial?: boolean;
  error?: string;
};

type PreviewPayload = {
  entries?: ConnectorPreviewEntryRow[];
  added?: number;
  changed?: number;
  deleted?: number;
  skipped?: number;
  schema_changed?: boolean;
  truncated?: boolean;
  tables?: ConnectorPreviewTableRow[];
};

/** One sampled entry (POST /connectors/{id}/sample). */
export type ConnectorSampleItemRow = {
  key: string;
  kind?: string;
  size?: number;
  revision?: string;
  text?: string;
  truncated?: boolean;
  omitted?: string;
  error?: string;
};

type SamplePayload = {
  items?: ConnectorSampleItemRow[];
  read?: number;
  failed?: number;
};

interface Envelope<T> {
  code: number;
  data: T;
  message?: string;
}

const changeVariant = (change: string): "default" | "secondary" | "destructive" | "outline" => {
  if (change === "added") return "default";
  if (change === "changed") return "secondary";
  if (change === "deleted") return "destructive";
  return "outline";
};

const formatBytes = (size?: number) => {
  if (!size || size <= 0) return "—";
  if (size < 1024) return `${size} B`;
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`;
  return `${(size / (1024 * 1024)).toFixed(1)} MB`;
};

/**
 * ConnectorPreviewPanel – the dry-run's numbers, on the page instead of in a toast.
 *
 * A toast that says "预览完成" answers the wrong question: the operator clicked
 * preview to find out *what* would change, and the four numbers plus the entries
 * they summarise are the answer. Nothing is written here, so the panel is safe to
 * run against a live source (doc/225 §7.2).
 *
 * Zero entries is stated as "this source has nothing to read right now" rather
 * than shown as an empty table: an empty table reads as "loading failed", which
 * is the one thing preview is meant to rule out.
 */
export function ConnectorPreviewPanel({ connectorId }: { connectorId: string }) {
  const t = useTranslate();
  const [payload, setPayload] = useState<PreviewPayload | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [sample, setSample] = useState<SamplePayload | null>(null);
  // Off by default: one page answers "what is new" in a second, and a full walk of a
  // large source is the operator's choice, made for the one question that needs it.
  const [full, setFull] = useState(false);

  const run = useCallback(async () => {
    if (!connectorId) return;
    setLoading(true);
    setError(null);
    try {
      const res = await api.post<Envelope<PreviewPayload>>(`/connectors/${connectorId}/preview`, { full });
      if (res.data.code !== 0) {
        throw new ApiError(200, res.data.code, res.data.message || t("connectors.preview_panel.failed"));
      }
      setPayload(res.data.data ?? null);
      setSample(null);
    } catch (err) {
      setError(err instanceof ApiError ? err.displayMessage : t("connectors.preview_panel.failed"));
    } finally {
      setLoading(false);
    }
  }, [connectorId, full, t]);

  const entries = payload?.entries ?? [];
  const tables = payload?.tables ?? [];

  return (
    <section className="space-y-3" aria-label={t("connectors.preview_panel.title")} data-testid="connector-preview-panel">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h3 className="text-sm font-semibold">{t("connectors.preview_panel.title")}</h3>
          <p className="text-xs text-muted-foreground">{t("connectors.preview_panel.hint")}</p>
        </div>
        <div className="flex flex-wrap items-center gap-3">
          {/* doc/411 T10: a shallow preview cannot count a deletion — it never reaches
              the end of the source, so "deleted: 0" would be a claim it did not check.
              The switch is the operator asking for that one answer. */}
          <label className="flex items-center gap-2 text-xs text-muted-foreground" title={t("connectors.preview_panel.full_hint")}>
            <input
              type="checkbox"
              className="h-3.5 w-3.5"
              checked={full}
              disabled={loading}
              onChange={(event) => setFull(event.target.checked)}
              data-testid="connector-preview-full"
            />
            {t("connectors.preview_panel.full")}
          </label>
          <Button
            size="sm"
            variant="outline"
            disabled={loading || !connectorId}
            onClick={() => void run()}
            data-testid="connector-preview-run"
          >
            {loading ? t("connectors.preview_panel.running") : t("connectors.preview_panel.run")}
          </Button>
        </div>
      </div>

      {error ? (
        <div className="rounded border border-destructive/40 p-3 text-sm text-destructive" data-testid="connector-preview-error">
          {error}
        </div>
      ) : null}

      {!payload && !error ? (
        <div className="rounded border p-4 text-sm text-muted-foreground" data-testid="connector-preview-idle">
          {t("connectors.preview_panel.idle")}
        </div>
      ) : null}

      {payload ? (
        <div className="overflow-hidden rounded border">
          <div className="flex flex-wrap gap-6 border-b bg-muted/30 px-4 py-3" data-testid="connector-preview-tally">
            <Tally label={t("connectors.preview_panel.added")} value={payload.added ?? 0} />
            <Tally label={t("connectors.preview_panel.changed")} value={payload.changed ?? 0} />
            <Tally label={t("connectors.preview_panel.deleted")} value={payload.deleted ?? 0} />
            <Tally label={t("connectors.preview_panel.skipped")} value={payload.skipped ?? 0} />
            {payload.schema_changed ? (
              <div className="ml-auto self-center">
                <Badge variant="secondary">{t("connectors.preview_panel.schema_changed")}</Badge>
              </div>
            ) : null}
          </div>

          {payload.truncated ? (
            <div className="border-b bg-muted/30 px-4 py-2 text-xs text-muted-foreground" data-testid="connector-preview-truncated">
              {t("connectors.preview_panel.truncated")}
            </div>
          ) : null}

          {entries.length === 0 ? (
            <div className="px-4 py-3 text-sm text-muted-foreground" data-testid="connector-preview-empty">
              {t("connectors.preview_panel.empty")}
            </div>
          ) : (
            <table className="w-full text-left text-sm">
              <thead className="text-xs text-muted-foreground">
                <tr>
                  <th className="px-4 py-2 font-medium">{t("connectors.preview_panel.key")}</th>
                  <th className="px-4 py-2 font-medium">{t("connectors.preview_panel.size")}</th>
                  <th className="px-4 py-2 font-medium">{t("connectors.preview_panel.revision")}</th>
                  <th className="px-4 py-2 font-medium">{t("connectors.preview_panel.change")}</th>
                </tr>
              </thead>
              <tbody>
                {entries.map((entry) => (
                  <tr key={`${entry.change}:${entry.key}`} className="border-t" data-testid="connector-preview-entry">
                    <td className="break-all px-4 py-2 font-mono text-xs">{entry.key}</td>
                    <td className="px-4 py-2">{formatBytes(entry.size)}</td>
                    <td className="break-all px-4 py-2 font-mono text-xs">{entry.revision || "—"}</td>
                    <td className="px-4 py-2">
                      <Badge variant={changeVariant(entry.change)}>
                        {t(`connectors.preview_panel.change_${entry.change}`)}
                      </Badge>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}

          {tables.length > 0 ? (
            <div className="border-t bg-muted/20 px-4 py-3">
              <p className="mb-2 text-xs font-semibold text-muted-foreground">{t("connectors.preview_panel.tables_title")}</p>
              <ul className="space-y-1 text-sm">
                {tables.map((table) => (
                  <li key={table.table} className="flex flex-wrap items-center gap-2" data-testid="connector-preview-table">
                    <span className="font-mono text-xs">{table.table}</span>
                    <Badge variant={table.status === "failed" ? "destructive" : "outline"}>
                      {t(`connectors.preview_panel.table_status_${table.status ?? "ok"}`)}
                    </Badge>
                    {table.status === "failed" ? (
                      <span className="text-xs text-destructive">{table.error}</span>
                    ) : (
                      <span className="text-xs text-muted-foreground">
                        {table.partial ? `${t("connectors.preview_panel.table_partial")} · ` : ""}
                        {t("connectors.preview_panel.table_counts", {
                          added: table.added ?? 0,
                          changed: table.changed ?? 0,
                          deleted: table.deleted ?? 0,
                        })}
                      </span>
                    )}
                  </li>
                ))}
              </ul>
            </div>
          ) : null}

          <ConnectorSampleSection connectorId={connectorId} sample={sample} setSample={setSample} />
        </div>
      ) : null}
    </section>
  );
}

/**
 * ConnectorSampleSection – the first few entries, read for real.
 *
 * Counts alone cannot separate "the prefix is wrong" from "the source is empty"
 * from "every object is unreadable"; three excerpts can. It lives inside the
 * preview result because that is the moment the operator is asking that question,
 * and it is read-only (no document, no cursor).
 *
 * A failure is stated in the block it belongs to, never as a toast: the answer
 * being read is *which* entry failed, and a toast disappears before it can be
 * compared with the row above it.
 */
function ConnectorSampleSection({
  connectorId,
  sample,
  setSample,
}: {
  connectorId: string;
  sample: SamplePayload | null;
  setSample: (value: SamplePayload | null) => void;
}) {
  const t = useTranslate();
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const run = async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await api.post<Envelope<SamplePayload>>(`/connectors/${connectorId}/sample`, { limit: 3 });
      if (res.data.code !== 0) {
        throw new ApiError(200, res.data.code, res.data.message || t("connectors.sample.failed"));
      }
      setSample(res.data.data ?? null);
    } catch (err) {
      setError(err instanceof ApiError ? err.displayMessage : t("connectors.sample.failed"));
    } finally {
      setLoading(false);
    }
  };

  const items = sample?.items ?? [];

  return (
    <div className="border-t px-4 py-3" data-testid="connector-sample-panel">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <p className="text-sm font-semibold">{t("connectors.sample.title")}</p>
          <p className="text-xs text-muted-foreground">{t("connectors.sample.hint")}</p>
        </div>
        <Button
          size="sm"
          variant="outline"
          disabled={loading || !connectorId}
          onClick={() => void run()}
          data-testid="connector-sample-run"
        >
          {loading ? t("connectors.sample.running") : t("connectors.sample.run")}
        </Button>
      </div>

      {error ? (
        <div className="mt-2 rounded border border-destructive/40 p-3 text-sm text-destructive" data-testid="connector-sample-error">
          {error}
        </div>
      ) : null}

      {sample && items.length === 0 ? (
        <div className="mt-2 text-sm text-muted-foreground" data-testid="connector-sample-empty">
          {t("connectors.sample.empty")}
        </div>
      ) : null}

      {items.length > 0 ? (
        <div className="mt-2 space-y-2">
          <p className="text-xs text-muted-foreground" data-testid="connector-sample-counts">
            {t("connectors.sample.counts", { read: sample?.read ?? 0, failed: sample?.failed ?? 0 })}
          </p>
          {items.map((item) => (
            <div key={item.key} className="overflow-hidden rounded border" data-testid="connector-sample-item">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/30 px-3 py-1.5 text-xs">
                <span className="break-all font-mono">{item.key}</span>
                <span className="text-muted-foreground">
                  {formatBytes(item.size)}
                  {item.revision ? ` · ${item.revision}` : ""}
                </span>
              </div>
              {item.text ? (
                <pre
                  className="max-h-56 overflow-auto whitespace-pre-wrap break-words px-3 py-2 font-mono text-xs"
                  data-testid="connector-sample-text"
                >
                  {item.text}
                </pre>
              ) : (
                <p className="px-3 py-2 text-xs text-muted-foreground" data-testid="connector-sample-reason">
                  {item.error
                    ? t("connectors.sample.reason_error", { message: item.error })
                    : t(`connectors.sample.omitted_${item.omitted ?? "empty"}`)}
                </p>
              )}
              {item.text && item.truncated ? (
                <p className="px-3 pb-2 text-xs text-muted-foreground" data-testid="connector-sample-truncated">
                  {t("connectors.sample.truncated")}
                </p>
              ) : null}
            </div>
          ))}
        </div>
      ) : null}
    </div>
  );
}

function Tally({ label, value }: { label: string; value: number }) {
  return (
    <div data-testid="connector-preview-tally-item">
      <div className="text-lg font-semibold leading-tight">{value}</div>
      <div className="text-xs text-muted-foreground">{label}</div>
    </div>
  );
}
