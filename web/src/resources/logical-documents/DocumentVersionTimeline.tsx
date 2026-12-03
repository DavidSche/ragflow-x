/**
 * DocumentVersionTimeline – the revision list of one logical document
 * (`GET /api/v1/logical-documents/:id/versions`, doc/306 §5.4 A, §11.4, P1a).
 *
 * Why this exists next to the status page's own timeline: the status page answers
 * "where is the *newest* revision", and a revision that was published an hour ago must
 * not hide a staging revision that is waiting for review. This table is the one surface
 * where "active" and "staged" are visible at the same time and cannot be confused.
 *
 * Three rules, each with a test in DocumentVersionTimeline.test.tsx:
 *   a. `product_status` is whatever the backend projected (§5.3). Nothing here maps a
 *      lifecycle status to a product word a second time.
 *   b. A missing timestamp is a missing cell, never "0s ago" and never a fabricated
 *      `created_at`. Only `published_at` present makes a revision look live.
 *   c. A revision with no recorded `processing_stage` (written before P1a) says
 *      "未记录" instead of being guessed as `unpublished`.
 */
import { useCallback, useEffect, useState } from "react";
import { useNotify, useParams, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { RefreshCw } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import {
  VERSION_TIMELINE,
  knownProductStatus,
  knownStage,
  stageText,
  type DocumentVersionRow,
} from "./document-version-types";

/** `response.OKPage` puts the rows under `items`; a bare array is accepted too. */
function versionRows(data: unknown): DocumentVersionRow[] {
  if (Array.isArray(data)) return data as DocumentVersionRow[];
  const items = (data as { items?: DocumentVersionRow[] | null } | null)?.items;
  return items ?? [];
}

const PRODUCT_STATUS_TONE: Record<string, "default" | "secondary" | "destructive" | "outline"> = {
  published: "default",
  staging: "secondary",
  verifying: "secondary",
  review: "outline",
  publishing: "secondary",
  unpublished: "outline",
  failed: "destructive",
  superseded: "outline",
  archived: "outline",
};

export const DocumentVersionTimeline = ({ logicalDocumentID }: { logicalDocumentID?: string }) => {
  const params = useParams<{ id?: string }>();
  const t = useTranslate();
  const notify = useNotify();
  const documentID = logicalDocumentID ?? params?.id ?? "";
  const [rows, setRows] = useState<DocumentVersionRow[] | null>(null);
  const [failed, setFailed] = useState(false);

  const load = useCallback(async () => {
    if (!documentID) return;
    setFailed(false);
    try {
      const data = await unwrap(
        api.get<ApiEnvelope<unknown>>(
          `/logical-documents/${encodeURIComponent(documentID)}/versions`,
          { params: { page: 1, page_size: 50 } },
        ),
      );
      setRows(versionRows(data));
    } catch (error) {
      setFailed(true);
      setRows(null);
      if (error instanceof ApiError) {
        notify(error.displayMessage, { type: "error" });
      }
    }
  }, [documentID, notify]);

  useEffect(() => {
    void load();
  }, [load]);

  if (!documentID) return null;

  return (
    <Card data-testid="logical-document-versions">
      <CardHeader className="pb-2">
        <CardTitle className="flex items-center gap-2 text-sm">
          {t("logical_documents.versions")}
          <button
            type="button"
            className="inline-flex items-center gap-1 text-xs underline"
            onClick={() => void load()}
            data-testid="logical-document-versions-refresh"
          >
            <RefreshCw className="size-3" aria-hidden />
            {t("logical_documents.retry")}
          </button>
        </CardTitle>
      </CardHeader>
      <CardContent>
        {failed && (
          <div className="text-xs text-destructive" data-testid="logical-document-versions-error">
            {t("logical_documents.versions_load_failed")}
          </div>
        )}
        {!failed && rows === null && <Skeleton className="h-16 w-full" />}
        {!failed && rows !== null && rows.length === 0 && (
          <div className="text-xs text-muted-foreground" data-testid="logical-document-versions-empty">
            {t("logical_documents.versions_empty")}
          </div>
        )}
        {!failed && rows !== null && rows.length > 0 && (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-xs">
              <thead className="text-muted-foreground">
                <tr>
                  <th className="py-1 pr-3 font-medium">{t("logical_documents.version_revision")}</th>
                  <th className="py-1 pr-3 font-medium">{t("logical_documents.version_product_status")}</th>
                  <th className="py-1 pr-3 font-medium">{t("logical_documents.version_stage")}</th>
                  {VERSION_TIMELINE.map((column) => (
                    <th key={column.field} className="py-1 pr-3 font-medium">
                      {t(column.labelKey)}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => {
                  const stage = stageText(row);
                  const productStatus = knownProductStatus(row.product_status);
                  return (
                    <tr key={row.id} data-testid="logical-document-version-row" data-version={row.version}>
                      <td className="py-1 pr-3 font-mono">
                        v{row.version}
                        {row.status ? ` · ${row.status}` : ""}
                      </td>
                      <td className="py-1 pr-3">
                        {row.product_status ? (
                          <Badge
                            variant={PRODUCT_STATUS_TONE[row.product_status] ?? "outline"}
                            data-testid="logical-document-version-product-status"
                            data-state={row.product_status}
                          >
                            {/* Known statuses get a translated word; an unknown one is printed
                                verbatim, because a word this build does not know is still a
                                fact the backend asserted. */}
                            {productStatus
                              ? t(`logical_documents.product_status_${productStatus}`, {
                                  _: row.product_status,
                                })
                              : row.product_status}
                          </Badge>
                        ) : (
                          <span className="text-muted-foreground">{t("logical_documents.not_produced")}</span>
                        )}
                      </td>
                      <td className="py-1 pr-3" data-testid="logical-document-version-stage">
                        {stage.recorded ? (
                          knownStage(stage.stage) ? (
                            t(`logical_documents.stage_${stage.stage}`, { _: stage.stage })
                          ) : (
                            stage.stage
                          )
                        ) : (
                          <span className="text-muted-foreground">
                            {t("logical_documents.version_stage_not_recorded")}
                          </span>
                        )}
                      </td>
                      {VERSION_TIMELINE.map((column) => {
                        const value = row[column.field];
                        return (
                          <td
                            key={column.field}
                            className="py-1 pr-3 font-mono"
                            data-testid={`logical-document-version-${column.field}`}
                            data-produced={Boolean(value)}
                          >
                            {value ? (
                              String(value)
                            ) : (
                              <span className="text-muted-foreground">
                                {t("logical_documents.not_produced")}
                              </span>
                            )}
                          </td>
                        );
                      })}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </CardContent>
    </Card>
  );
};
