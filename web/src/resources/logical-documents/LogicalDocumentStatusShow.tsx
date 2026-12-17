/**
 * LogicalDocumentStatusShow – the evidence page behind `actions: ["view_status"]`
 * (`GET /api/v1/logical-documents/:id/status`, doc/306 §9, doc/330/331).
 *
 * The phase-A defect this page closes (doc/339 §4 N-04) was an advertised entry point with
 * no route behind it. The backend now advertises only `view_status`, and this is the surface
 * it points at — so the chip is a link, not a label. The reverse mistake is just as easy, so
 * the page is registered as a resource and reachable by URL, not only by that chip.
 *
 * Same three rules as the freshness panel (see freshness-types.ts):
 *   a. three dimensions, printed as sent, never merged and never totalled;
 *   b. `unknown` is muted and carries the backend's reason;
 *   c. a null timestamp or a null lag is "not produced", never 0.
 */
import { useCallback, useEffect, useState } from "react";
import { useNotify, useParams, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { StackedTable } from "@/components/ui/stacked-table";
import { CircleAlert, Info, RefreshCw } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import {
  ITEM_DIMENSION_KEYS,
  stateTone,
  type FreshnessDimension,
  type StateWithReason,
} from "../datasets/freshness-types";
import { CitationImpactCard } from "./CitationImpactCard";
import { DocumentVersionTimeline } from "./DocumentVersionTimeline";
import {
  TIMELINE_ROWS,
  lagText,
  stageName,
  stageReason,
  type DocumentStatus,
} from "./logical-document-status";

const DIMENSION_TITLE_KEYS: Record<FreshnessDimension, string> = {
  sync_health: "datasets.freshness_sync_health",
  publication: "datasets.freshness_publication",
  validity: "datasets.freshness_validity",
};
const DIMENSIONS: FreshnessDimension[] = ["sync_health", "publication", "validity"];

const DimensionBlock = ({
  dimension,
  block,
}: {
  dimension: FreshnessDimension;
  block: StateWithReason;
}) => {
  const t = useTranslate();
  const tone = stateTone(block.state);
  return (
    <Card data-testid={`logical-document-dimension-${dimension}`} data-state={block.state}>
      <CardHeader className="pb-2">
        <CardTitle className="flex items-center gap-2 text-sm">
          {t(DIMENSION_TITLE_KEYS[dimension])}
          <Badge variant={tone.variant} data-testid="logical-document-state-badge" data-state={block.state}>
            {t(tone.labelKey, { _: block.state })}
          </Badge>
        </CardTitle>
      </CardHeader>
      <CardContent className="text-xs text-muted-foreground">
        {/* The reason is the point of the badge: "unknown" without it is a shrug. */}
        <div data-testid={`logical-document-reason-${dimension}`}>{block.reason}</div>
      </CardContent>
    </Card>
  );
};

const TimelineTable = ({ status }: { status: DocumentStatus }) => {
  const t = useTranslate();
  // The container keeps the page's own testid and names the shell off it, so the
  // label hook stays `logical-document-timeline-mobile-label` rather than a second
  // vocabulary invented by this adoption.
  return (
    <div data-testid="logical-document-timeline">
      <StackedTable
        testId="logical-document-timeline"
        ariaLabel={t("logical_documents.timeline")}
        className="text-xs text-left"
        rows={TIMELINE_ROWS}
        rowKey={(row) => row.field}
        rowProps={(row) => ({
          "data-testid": `logical-document-timeline-${row.field}`,
          "data-produced": String(Boolean(status.timeline?.[row.field])),
        })}
        columns={[
          {
            key: "stage",
            label: t("logical_documents.timeline_stage"),
            render: (row) => t(row.labelKey),
          },
          {
            key: "at",
            label: t("logical_documents.timeline_at"),
            className: "font-mono",
            render: (row) => {
              const at = status.timeline?.[row.field];
              return at ? (
                String(at)
              ) : (
                <span className="text-muted-foreground">{t("logical_documents.not_produced")}</span>
              );
            },
          },
          {
            key: "lag",
            label: t("logical_documents.timeline_lag"),
            className: "font-mono",
            // A null lag is not "0s": it says why it cannot be computed, which is
            // only knowable per stage (`row.lagField`).
            render: (row) => {
              if (!row.lagField) return "—";
              const lag = status.timeline?.[row.lagField] ?? null;
              return (
                lagText(lag as number | null) ?? (
                  <span className="text-muted-foreground">{t("logical_documents.lag_unknown")}</span>
                )
              );
            },
          },
        ]}
      />
    </div>
  );
};

const RunsTable = ({ status }: { status: DocumentStatus }) => {
  const t = useTranslate();
  const bindings = status.runs?.bindings ?? [];
  return (
    <div className="space-y-2 text-xs" data-testid="logical-document-runs">
      <div className="text-muted-foreground">
        {t("logical_documents.last_run")}：{status.runs?.last_run_id || t("logical_documents.none")}
        {status.runs?.last_run_status ? ` · ${status.runs.last_run_status}` : ""}
      </div>
      {bindings.length === 0 ? (
        <div className="text-muted-foreground" data-testid="logical-document-bindings-empty">
          {t("logical_documents.no_bindings")}
        </div>
      ) : (
        <StackedTable
          testId="logical-document-bindings"
          ariaLabel={t("logical_documents.runs")}
          className="text-xs text-left"
          rows={bindings}
          rowKey={(binding) => binding.connector_id}
          rowProps={() => ({ "data-testid": "logical-document-binding-row" })}
          columns={[
            {
              key: "provider",
              label: t("logical_documents.binding_provider"),
              render: (binding) => binding.provider,
            },
            {
              key: "status",
              label: t("logical_documents.binding_status"),
              // A disabled binding is printed, not hidden: "off" and "broken" are
              // two different answers to why nothing is arriving.
              render: (binding) =>
                binding.enabled ? binding.status : `${binding.status} · ${t("logical_documents.disabled")}`,
            },
            {
              key: "last_run",
              label: t("logical_documents.binding_last_run"),
              className: "font-mono",
              render: (binding) => binding.last_run_at || t("logical_documents.none"),
            },
            {
              key: "last_error",
              label: t("logical_documents.binding_last_error"),
              render: (binding) => binding.last_error || "—",
            },
          ]}
        />
      )}
    </div>
  );
};

const PublicationBlock = ({ status }: { status: DocumentStatus }) => {
  const t = useTranslate();
  const p = status.publication;
  const rows: Array<[string, string, boolean]> = [
    [t("logical_documents.publication_product_status"), p?.product_status || t("logical_documents.none"), Boolean(p?.product_status)],
    [
      t("logical_documents.publication_active_revision"),
      p?.active_revision === null || p?.active_revision === undefined ? t("logical_documents.none") : String(p.active_revision),
      p?.active_revision !== null && p?.active_revision !== undefined,
    ],
    [
      t("logical_documents.publication_fingerprints"),
      `${p?.active_fingerprint || "—"} / ${p?.latest_observed_fingerprint || "—"}`,
      true,
    ],
    [
      t("logical_documents.publication_open_attempt"),
      p?.open_publish_attempt_state
        ? `${p.open_publish_attempt_state}${p.open_publish_attempt_engine_phase ? ` · ${p.open_publish_attempt_engine_phase}` : ""}`
        : t("logical_documents.none"),
      Boolean(p?.open_publish_attempt_state),
    ],
    [t("logical_documents.publication_last_attempt"), p?.last_publish_attempt_state || t("logical_documents.none"), Boolean(p?.last_publish_attempt_state)],
  ];
  return (
    <div className="space-y-0.5 text-xs" data-testid="logical-document-publication">
      {rows.map(([label, value, known]) => (
        <div key={label} className="flex gap-2" data-known={known}>
          <span className="text-muted-foreground">{label}：</span>
          <span className="font-mono">{value}</span>
        </div>
      ))}
      {p?.last_publish_attempt_error && (
        <div className="text-destructive" data-testid="logical-document-publish-error">
          {p.last_publish_attempt_error}
        </div>
      )}
    </div>
  );
};

export const LogicalDocumentStatusShow = () => {
  const { id } = useParams();
  const t = useTranslate();
  const notify = useNotify();
  const [status, setStatus] = useState<DocumentStatus | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);

  const load = useCallback(async () => {
    if (!id) return;
    setLoading(true);
    setFailed(false);
    try {
      const data = await unwrap(
        api.get<ApiEnvelope<DocumentStatus>>(
          `/logical-documents/${encodeURIComponent(id)}/status`,
        ),
      );
      setStatus(data);
    } catch (error) {
      setFailed(true);
      setStatus(null);
      if (error instanceof ApiError) {
        notify(error.displayMessage, { type: "error" });
      } else {
        notify("logical_documents.load_failed", { type: "error" });
      }
    } finally {
      setLoading(false);
    }
  }, [id, notify]);

  useEffect(() => {
    void load();
  }, [load]);

  if (loading) {
    return (
      <div className="space-y-2 p-4" data-testid="logical-document-loading">
        <Skeleton className="h-6 w-64" />
        <Skeleton className="h-24 w-full" />
        <Skeleton className="h-40 w-full" />
      </div>
    );
  }

  if (failed || !status) {
    return (
      <Card className="m-4" data-testid="logical-document-error">
        <CardHeader className="pb-2">
          <CardTitle className="flex items-center gap-2 text-sm">
            <CircleAlert className="size-4" aria-hidden />
            {t("logical_documents.load_failed")}
          </CardTitle>
        </CardHeader>
        <CardContent>
          <button
            type="button"
            className="inline-flex items-center gap-1 text-xs underline"
            onClick={() => void load()}
            data-testid="logical-document-retry"
          >
            <RefreshCw className="size-3" aria-hidden />
            {t("logical_documents.retry")}
          </button>
        </CardContent>
      </Card>
    );
  }

  const stages = status.unavailable_stages ?? [];

  return (
    <div className="space-y-3 p-4" data-testid="logical-document-status">
      <div>
        <h2 className="text-base font-medium" data-testid="logical-document-name">
          {status.name || status.logical_document_id}
        </h2>
        <div className="text-xs text-muted-foreground" data-testid="logical-document-id">
          {status.logical_document_id}
          {status.dataset_id ? ` · ${t("logical_documents.dataset")} ${status.dataset_id}` : ""}
        </div>
      </div>

      <div className="grid gap-2 md:grid-cols-3" data-testid="logical-document-dimensions">
        {DIMENSIONS.map((dimension) => (
          <DimensionBlock
            key={dimension}
            dimension={dimension}
            block={status[ITEM_DIMENSION_KEYS[dimension]] as StateWithReason}
          />
        ))}
      </div>

      {status.ledger_state && (
        <Card data-testid="logical-document-ledger">
          <CardHeader className="pb-2">
            <CardTitle className="text-sm">{t("logical_documents.ledger")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-1 text-xs">
            <div>
              {t("logical_documents.ledger_state")}：<span className="font-mono">{status.ledger_state}</span>
            </div>
            {status.ledger_failure_reason && (
              <div className="text-destructive" data-testid="logical-document-ledger-failure">
                {status.ledger_failure_reason}
              </div>
            )}
          </CardContent>
        </Card>
      )}

      {stages.length > 0 && (
        <Card data-testid="logical-document-unavailable">
          <CardHeader className="pb-2">
            <CardTitle className="flex items-center gap-2 text-sm">
              <Info className="size-4" aria-hidden />
              {t("logical_documents.unavailable_stages")}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-0.5 text-xs text-muted-foreground">
            {stages.map((line) => (
              <div key={line} data-testid="logical-document-unavailable-stage">
                <span className="font-mono">{stageName(line)}</span>
                {stageReason(line) ? `：${stageReason(line)}` : ""}
              </div>
            ))}
          </CardContent>
        </Card>
      )}

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-sm">{t("logical_documents.timeline")}</CardTitle>
        </CardHeader>
        <CardContent>
          <TimelineTable status={status} />
        </CardContent>
      </Card>

      {/* The revisions, not just the newest one: "published an hour ago" must not hide a
          staging revision waiting on a human (doc/306 §11.4). */}
      <DocumentVersionTimeline logicalDocumentID={status.logical_document_id} />

      {/* doc/374: the block an approver reads before replacing a revision — which saved
          answers still quote a revision that is no longer online. */}
      <CitationImpactCard logicalDocumentID={status.logical_document_id} />

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-sm">{t("logical_documents.runs")}</CardTitle>
        </CardHeader>
        <CardContent>
          <RunsTable status={status} />
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-sm">{t("logical_documents.publication")}</CardTitle>
        </CardHeader>
        <CardContent>
          <PublicationBlock status={status} />
        </CardContent>
      </Card>
    </div>
  );
};
