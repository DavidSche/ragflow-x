/**
 * DocumentVersionTimeline – the revision list of one logical document
 * (`GET /api/v1/logical-documents/:id/versions`, doc/306 §5.4 A, §11.4, P1a).
 *
 * Why this exists next to the status page's own timeline: the status page answers
 * "where is the *newest* revision", and a revision that was published an hour ago must
 * not hide a staging revision that is waiting for review. This table is the one surface
 * where "active" and "staged" are visible at the same time and cannot be confused.
 *
 * Six rules, each with a test in DocumentVersionTimeline.test.tsx:
 *   a. `product_status` is whatever the backend projected (§5.3). Nothing here maps a
 *      lifecycle status to a product word a second time.
 *   b. A missing timestamp is a missing cell, never "0s ago" and never a fabricated
 *      `created_at`. Only `published_at` present makes a revision look live.
 *   c. A revision with no recorded `processing_stage` (written before P1a) says
 *      "未记录" instead of being guessed as `unpublished`.
 *   d. The original-bytes cell prints the backend's `content_snapshot_status`, never the
 *      presence of `content_snapshot_path` (doc/376). A stored path is an intention; the
 *      three statuses are three different sentences, and only one of them means the bytes
 *      can be re-read here.
 *   e. The compare card (M1 / N-01) shows a diff **computed for the pair the reader picked**
 *      and stores nothing. It is not the queue's stored preview: that one compares a revision
 *      with whatever was online at publish time, so it cannot answer "what changed between v2
 *      and v5". The card prints through the same component the queue uses, so `+1 ~0 -0`
 *      cannot mean two things in one product. Two sentences this card must keep apart:
 *      `unavailable` (the engine could not be read — retry, and never print 0/0/0) and
 *      "only one revision" (nothing to compare, no card at all).
 *   f. The rollback entry (M1 / N-02) appears only on a `superseded` revision — the one shape the
 *      service can bring back (40995 refuses the rest) — and it opens a form, never a second
 *      publish path: the form posts to `/rollback`, which goes through the same gate as supersede
 *      and answers 200 (online now) or 202 (an intent is waiting for approval). A published
 *      rollback re-reads this table and announces `version_rollback`, because the fact that moved
 *      is "which revision is online" and every panel printing that fact is now stale.
 */
import { useCallback, useEffect, useRef, useState } from "react";
import { useNotify, useParams, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { RefreshCw } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import { announceDatasetMutation } from "@/lib/dataset-refresh";
import { useVisibleReload } from "@/lib/page-freshness";
import { DocumentDiffSummaryView } from "@/resources/datasets/DocumentDiffSummaryView";
import type { DocumentDiffSummary } from "@/resources/datasets/publish-queue-types";
import { RollbackVersionForm } from "./RollbackVersionForm";
import {
  rollbackTargetable,
  type RollbackIntentEcho,
  type RollbackPublishEcho,
} from "./rollback-types";
import {
  VERSION_TIMELINE,
  knownContentSnapshotStatus,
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

/**
 * The compare card's four states. `ready` carries the summary as sent, including `undefined`:
 * "the backend answered without a payload" is a sentence of its own, not a loading state.
 */
type CompareState =
  | { kind: "idle" }
  | { kind: "loading" }
  | { kind: "ready"; summary: DocumentDiffSummary | undefined }
  | { kind: "failed"; message: string };

/**
 * SnapshotCell is the original-bytes cell. Three recorded statuses get a translated
 * word; an unknown word is printed verbatim (a fact this build does not know is still a
 * fact the backend asserted), and an *absent* field is its own sentence — a row from a
 * backend that predates the status must not be dressed up as `not_recorded`, which is a
 * claim about the copy rather than about the payload.
 */
const SnapshotCell = ({ row }: { row: DocumentVersionRow }) => {
  const t = useTranslate();
  if (!row.content_snapshot_status) {
    return (
      <span className="text-muted-foreground" data-testid="logical-document-version-snapshot-absent">
        {t("logical_documents.version_snapshot_unknown")}
      </span>
    );
  }
  const known = knownContentSnapshotStatus(row.content_snapshot_status);
  return (
    <span
      data-testid="logical-document-version-snapshot-word"
      data-state={known ?? "unknown"}
      className={known === "missing" ? "text-destructive" : undefined}
    >
      {known
        ? t(`logical_documents.version_snapshot_${known}`)
        : row.content_snapshot_status}
    </span>
  );
};

export const DocumentVersionTimeline = ({ logicalDocumentID }: { logicalDocumentID?: string }) => {
  const params = useParams<{ id?: string }>();
  const t = useTranslate();
  const notify = useNotify();
  const documentID = logicalDocumentID ?? params?.id ?? "";
  const [rows, setRows] = useState<DocumentVersionRow[] | null>(null);
  const [failed, setFailed] = useState(false);
  const [fromId, setFromId] = useState("");
  const [toId, setToId] = useState("");
  const [compare, setCompare] = useState<CompareState>({ kind: "idle" });
  // Which revision the rollback form was opened for, and what the last rollback answered. The
  // form lives under the table (a form inside a table cell is a different layout problem), and
  // the receipt outlives it: a 202 is not a failure, and the intent id is what an approver needs.
  const [rollbackFor, setRollbackFor] = useState<string | null>(null);
  const [rollbackReceipt, setRollbackReceipt] = useState<
    { kind: "published"; result: RollbackPublishEcho } | { kind: "held"; intent: RollbackIntentEcho } | null
  >(null);
  // Two reads can be in flight at once (the reader flips the pair while the first is still
  // loading), and the slower one must not win: its answer describes revisions nobody has
  // selected anymore.
  const compareToken = useRef(0);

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

  // The default pair is "latest two revisions", taken from `version` and not from the row
  // order: the endpoint's order is the backend's to change, and a card that compared the
  // bottom two rows of a reversed list would still look plausible.
  useEffect(() => {
    if (!rows || rows.length < 2) return;
    const known = new Set(rows.map((item) => item.id));
    if (known.has(fromId) && known.has(toId) && fromId !== toId) return;
    const byVersion = [...rows].sort((a, b) => b.version - a.version);
    setToId(byVersion[0].id);
    setFromId(byVersion[1].id);
  }, [rows, fromId, toId]);

  const loadCompare = useCallback(async () => {
    if (!documentID || !fromId || !toId || fromId === toId) {
      setCompare({ kind: "idle" });
      return;
    }
    const token = compareToken.current + 1;
    compareToken.current = token;
    setCompare({ kind: "loading" });
    try {
      const data = await unwrap(
        api.get<ApiEnvelope<DocumentDiffSummary | undefined>>(
          `/logical-documents/${encodeURIComponent(documentID)}/versions/${encodeURIComponent(fromId)}/diff/${encodeURIComponent(toId)}`,
        ),
      );
      if (compareToken.current !== token) return;
      // An answer without a payload is `absent`, which the shared view prints as its own
      // sentence — not as "0 changed".
      setCompare({ kind: "ready", summary: data ?? undefined });
    } catch (error) {
      if (compareToken.current !== token) return;
      setCompare({
        kind: "failed",
        message: error instanceof ApiError ? error.displayMessage : String(error),
      });
    }
  }, [documentID, fromId, toId]);

  useEffect(() => {
    void loadCompare();
  }, [loadCompare]);
  // doc/383: nothing on this card moves on its own, so there is no timer — but the revision this card
  // describes *can* be published, superseded or re-parsed from another tab, and coming back to this
  // one is the moment the operator asks whether it happened. One read per return, none while hidden.
  useVisibleReload(load);

  if (!documentID) return null;

  // Version numbers of the picked pair, for the "v3 → v4" label. A pair that is no longer in
  // `rows` (a refresh dropped a revision) prints an empty label rather than a stale number, and
  // the default-pair effect above replaces it on the next pass.
  const fromRow = rows?.find((item) => item.id === fromId);
  const toRow = rows?.find((item) => item.id === toId);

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
                  <th className="py-1 pr-3 font-medium">{t("logical_documents.compare_pick")}</th>
                  <th className="py-1 pr-3 font-medium">{t("logical_documents.version_revision")}</th>
                  <th className="py-1 pr-3 font-medium">{t("logical_documents.version_product_status")}</th>
                  <th className="py-1 pr-3 font-medium">{t("logical_documents.version_stage")}</th>
                  <th className="py-1 pr-3 font-medium">{t("logical_documents.version_snapshot")}</th>
                  {VERSION_TIMELINE.map((column) => (
                    <th key={column.field} className="py-1 pr-3 font-medium">
                      {t(column.labelKey)}
                    </th>
                  ))}
                  <th className="py-1 pr-3 font-medium">{t("logical_documents.rollback_column")}</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => {
                  const stage = stageText(row);
                  const productStatus = knownProductStatus(row.product_status);
                  return (
                    <tr key={row.id} data-testid="logical-document-version-row" data-version={row.version}>
                      <td
                        className="py-1 pr-3"
                        data-testid="logical-document-compare-select"
                        data-version={row.version}
                      >
                        <span className="inline-flex items-center gap-2 whitespace-nowrap">
                          {/*
                           * Two radio groups rather than checkboxes: the URL takes a *direction*
                           * (`from` → `to`), and added/removed swap with it. Each group disables
                           * the revision the other one holds, so "compare a revision with itself"
                           * (400/40350) cannot be built from the UI in the first place.
                           */}
                          {(
                            [
                              { group: "from", labelKey: "logical_documents.compare_from", value: fromId, set: setFromId, blocked: toId },
                              { group: "to", labelKey: "logical_documents.compare_to", value: toId, set: setToId, blocked: fromId },
                            ] as const
                          ).map((picker) => (
                            <label key={picker.group} className="inline-flex items-center gap-1">
                              <input
                                type="radio"
                                className="size-3"
                                name={`logical-document-compare-${picker.group}-${documentID}`}
                                checked={picker.value === row.id}
                                disabled={picker.blocked === row.id}
                                onChange={() => picker.set(row.id)}
                                data-testid={`logical-document-compare-${picker.group}`}
                                data-version={row.version}
                              />
                              {t(picker.labelKey)}
                            </label>
                          ))}
                        </span>
                      </td>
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
                      <td
                        className="py-1 pr-3"
                        data-testid="logical-document-version-snapshot"
                        data-state={row.content_snapshot_status ?? "absent"}
                      >
                        <SnapshotCell row={row} />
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
                      <td className="py-1 pr-3" data-testid="logical-document-version-rollback-cell">
                        {rollbackTargetable(row) && (
                          <button
                            type="button"
                            className="whitespace-nowrap text-xs underline"
                            onClick={() => {
                              setRollbackReceipt(null);
                              setRollbackFor(row.id);
                            }}
                            data-testid="logical-document-rollback-open"
                            data-version={row.version}
                          >
                            {t("logical_documents.rollback_action")}
                          </button>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
        {!failed && rows !== null && rows.length === 1 && (
          <div className="mt-2 text-xs text-muted-foreground" data-testid="logical-document-compare-single">
            {t("logical_documents.compare_single_revision")}
          </div>
        )}
        {!failed && rows !== null && rows.length > 1 && (
          <div className="mt-3 border-t pt-2" data-testid="logical-document-compare">
            <div className="flex flex-wrap items-center gap-2 text-xs">
              <span className="font-medium">{t("logical_documents.compare_title")}</span>
              <span
                className="font-mono text-muted-foreground"
                data-testid="logical-document-compare-pair"
                data-from={fromRow?.version ?? ""}
                data-to={toRow?.version ?? ""}
              >
                {t("logical_documents.compare_pair", { from: fromRow?.version ?? 0, to: toRow?.version ?? 0 })}
              </span>
              <button
                type="button"
                className="inline-flex items-center gap-1 text-xs underline"
                onClick={() => void loadCompare()}
                data-testid="logical-document-compare-refresh"
              >
                <RefreshCw className="size-3" aria-hidden />
                {t("logical_documents.retry")}
              </button>
            </div>
            {compare.kind === "loading" && (
              <div className="mt-1 text-xs text-muted-foreground" data-testid="logical-document-compare-loading">
                {t("logical_documents.compare_loading")}
              </div>
            )}
            {compare.kind === "failed" && (
              <div className="mt-1 text-xs text-destructive" data-testid="logical-document-compare-failed">
                {t("logical_documents.compare_failed", { message: compare.message })}
              </div>
            )}
            {compare.kind === "ready" && (
              <DocumentDiffSummaryView diff={compare.summary} testIdPrefix="logical-document-compare" />
            )}
          </div>
        )}
        {rollbackFor && rows && (() => {
          const target = rows.find((item) => item.id === rollbackFor);
          // The revision left the list while the form was open (another tab published it, or a
          // refresh dropped it): there is nothing addressable left, so the form goes away rather
          // than posting at a row this screen no longer shows.
          if (!target) return null;
          return (
            <RollbackVersionForm
              logicalDocumentID={documentID}
              row={target}
              onPublished={(result) => {
                // `publication` is the fact that moved: "which revision is online". This table
                // re-reads itself (it performed the write), and the announcement tells the other
                // panels printing that fact — not `sources`, which this write never touched.
                setRollbackReceipt({ kind: "published", result });
                setRollbackFor(null);
                void load();
                announceDatasetMutation("version_rollback");
              }}
              onHeld={(intent) => {
                // A 202 published nothing: the revision list is unchanged, so nothing is re-read
                // and nothing is announced. The intent id is what the approval screen needs.
                setRollbackReceipt({ kind: "held", intent });
                setRollbackFor(null);
              }}
              onCancel={() => setRollbackFor(null)}
            />
          );
        })()}
        {rollbackReceipt && (
          <div
            className="mt-3 rounded-md border border-dashed p-2 text-xs"
            data-testid="logical-document-rollback-receipt"
            data-outcome={rollbackReceipt.kind}
          >
            {rollbackReceipt.kind === "published" ? (
              <div data-testid="logical-document-rollback-receipt-published">
                {t("logical_documents.rollback_published", {
                  version: rollbackReceipt.result.published_version ?? 0,
                })}
              </div>
            ) : (
              <div data-testid="logical-document-rollback-receipt-held">
                {t("logical_documents.rollback_held")}
                {rollbackReceipt.intent.id ? ` (${rollbackReceipt.intent.id})` : ""}
              </div>
            )}
          </div>
        )}
      </CardContent>
    </Card>
  );
};
