/**
 * PublishQueuePanel – the operator surface of the staging queue (doc/306 §11.4, P1b).
 *
 * Reads one endpoint and, for a refused intent, writes one:
 *   GET  /datasets/:id/publish-queue?blocked=…&reason=…&page=…&page_size=…
 *   POST /logical-documents/:id/publish-intents/:intentId/decision   { decision, reason }
 *
 * Why this panel exists: P1b gave the publication gate a *queue* and a *decision*, and the only
 * way to use either was curl. A revision that stopped at `needs_review` showed up in the
 * change-event queue as one published event with nothing next to it — the same shape doc/339 §1
 * named for the freshness surface ("the backend was green and the product was 0").
 *
 * Six rules, each with a test in PublishQueuePanel.test.tsx:
 *
 *   a. the buttons come from `can_decide`, never from `blocked_reason === "needs_review"`. The
 *      service owns the definition of "a decision can settle this" (`publicationOverrideVerdict`,
 *      re-derived per read); a console that re-derived it would agree until the day the
 *      overridable set changes, and the symptom is a button that answers 409/41194.
 *   b. the reason box is not a confirm dialog. `reason` is required by the API, and
 *      「确定/取消」 would satisfy it by sending nothing worth reading. The audit row needs the
 *      sentence a person knows and the gate did not, so the control is a text field and submit
 *      stays disabled until it has one. The chosen verb is shown in the button label, so the
 *      sentence is never ambiguous about which way it went.
 *   c. after a successful decision the panel **re-reads**, and that is the one place it
 *      deliberately differs from the change-event panel. The requeue endpoint answers 200 with
 *      the updated row; this decision endpoint answers 200 with the closed *intent* and the
 *      publish result. A queue row is a projection of the revision, the open attempt and the
 *      dataset's ACL policy — three facts the response does not carry — so patching the row from
 *      it would mean inventing the two that are missing. One extra GET is the honest price.
 *   d. 41194 and 41195 are re-reads too, and they are not the same error. 41195 ("there is
 *      nothing open to decide") means the row moved while this request was in flight; 41194
 *      ("still blocked") means the gate re-ran on approval and refused again — usually an ACL
 *      that went stale in the queue. Either way the row on screen is now a claim nobody can
 *      support, so the panel refreshes instead of leaving it there.
 *   e. the buttons' gate is the routes' gate (`execute` on `logical-document` for the decision,
 *      internal/router/access.go). While the permission answer is pending there are no buttons:
 *      a control that appears and then disappears teaches the operator to distrust the screen.
 *   f. empty, failed and "everything is ready" are three different sentences, and the totals are
 *      the queue's while the rows are the page's. `ready + blocked != total` is reported rather
 *      than repaired — it means the totals and the page were read at different moments.
 *
 * Deliberately absent: a "publish all ready" button (every publish owes its own gate run and its
 * own audit row), and a create-intent action (there is no such route on purpose — `POST
 * /logical-documents/:id/supersede` *is* the request, and it answers 202 with the recorded intent
 * when the gate refuses).
 *
 * doc/383 added a timer, and only because the earlier "no timer" was a claim about the wrong thing.
 * Settling a row is still a person's job; the rows that move by themselves are the ones a worker in
 * the engine is advancing (`parsing → parsed → verifying → …`), and no call this page makes returns
 * from that work, so nothing can be announced (doc/375's `dataset-refresh.ts` has no writer to hook).
 * The panel therefore re-reads on an interval *while a row can still move*, and stops in three
 * situations it can name: nothing is in flight, the tab is hidden, or the queue answered the same
 * thing for five minutes (a stalled stage must not become a request loop). "May this row still
 * change by itself" is `stage_moving`, read off the row — never derived here from the stage word.
 */
import { useCallback, useEffect, useRef, useState } from "react";
import { useCanAccess, useNotify, useRecordContext, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { CircleAlert, ListChecks, RefreshCw } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import { useDatasetFacts } from "@/lib/dataset-refresh";
import { POLL_INTERVAL_MS, usePollWhileMoving } from "@/lib/page-freshness";
import {
  PUBLISH_BLOCKED_REASONS,
  PUBLISH_QUEUE_FILTERS,
  PUBLISH_QUEUE_ORDERS,
  PUBLISH_QUEUE_ORDER_DEFAULT,
  knownPublishQueueOrder,
  blockedReasonLabelKey,
  decidable,
  diffShowsSomething,
  diffStatusLabelKey,
  gateCheckLabelKey,
  gateChecks,
  gateMeasured,
  gateStatusLabelKey,
  PUBLISH_QUEUE_WAIT_FILTERS,
  queueGateWaits,
  gateWaitLabelKey,
  queueRowsMovingByThemselves,
  queueStageFingerprint,
  revisionText,
  rowDiffHasCounts,
  rowIdentityLabelKey,
  schemaColumnCount,
  schemaDiffHasComparison,
  stageLabelKey,
  totalsConsistent,
  type DocumentDiffSample,
  type DocumentDiffSummary,
  type DocumentFieldDiff,
  type DocumentGateReport,
  type DocumentGateWait,
  type DocumentRowDiff,
  type DocumentSchemaDiff,
  type PublishDecision,
  type PublishIntentDecision,
  type PublishQueue,
  type PublishQueueFilterValue,
  type PublishQueueItem,
  type PublishQueueOrder,
  type PublishQueueWaitFilterValue,
} from "./publish-queue-types";

/**
 * Boundary of one read: the backend caps `page_size` at 200 and defaults to 20
 * (`ListPublishQueue` in `publication_gate.go`). 50 is the page the panel opens on, and
 * the sizes offered below are values the backend accepts as-is — nothing here offers a
 * number it would silently clamp.
 */
const PAGE_SIZE_DEFAULT = 50;
const PAGE_SIZES = [20, 50, 100, 200] as const;

/** 41195 – "there is nothing open to decide"; the row is stale by definition. */
const CODE_INTENT_NOT_OPEN = 41195;
/** 41194 – "the refusal cannot be overridden, or the gate refused again on approval". */
const CODE_INTENT_BLOCKED = 41194;

const formatTime = (value: string | undefined): string => {
  if (!value) return "-";
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? "-" : parsed.toLocaleString();
};

const ProductStatusBadge = ({ item }: { item: PublishQueueItem }) => {
  const t = useTranslate();
  if (!item.product_status) return <span className="text-muted-foreground">{t("datasets.publish_queue_not_projected")}</span>;
  return (
    <Badge variant={item.product_status === "blocked" ? "destructive" : "secondary"} data-status={item.product_status}>
      {t(`logical_documents.product_status_${item.product_status}`, { _: item.product_status })}
    </Badge>
  );
};

const BlockedBadge = ({ item }: { item: PublishQueueItem }) => {
  const t = useTranslate();
  if (!item.blocked) {
    return (
      <Badge variant="outline" data-blocked="false">
        {t("datasets.publish_queue_ready")}
      </Badge>
    );
  }
  return (
    <Badge variant="destructive" data-blocked="true" data-reason={item.blocked_reason ?? ""}>
      {item.blocked_reason
        ? t(blockedReasonLabelKey(item.blocked_reason), { _: item.blocked_reason })
        : t("datasets.publish_queue_blocked_unnamed")}
    </Badge>
  );
};

/**
 * The diff (P1c, doc/306 §8.3). This is the panel's answer to "what am I approving", and the
 * three statuses are three different sentences on purpose:
 *
 *   - `computed` prints the four counts and up to three excerpts per kind. The denominators are
 *     always printed beside the deltas, because "1 added" means nothing without "of 42".
 *   - `no_previous` says there was nothing to compare. It does not print zeros: zeros would
 *     claim a comparison and report it as "nothing changed".
 *   - `unavailable` names the reason and says the approval will be refused. The refusal itself
 *     stays in the backend (409/41195) — the panel only stops the operator from being surprised
 *     by it after writing a reason.
 *
 * Absent diff (`diff === undefined`) is its own sentence: a row from before P1c, or a column
 * the service could not parse.
 */
const DiffSamples = ({ samples }: { samples: DocumentDiffSample[] | undefined }) => {
  if (!samples || samples.length === 0) return null;
  return (
    <ul className="mt-1 space-y-0.5 text-muted-foreground">
      {samples.map((sample, index) => (
        <li key={`${sample.chunk_id ?? sample.previous_chunk_id ?? "sample"}-${index}`} data-testid="publish-queue-diff-sample">
          {sample.similarity === undefined ? "" : `${Math.round(sample.similarity * 100)}% · `}
          {sample.excerpt}
        </li>
      ))}
    </ul>
  );
};

/**
 * The field-level half of the diff (§8.3 layer 3). Two sentences, and the empty one matters as
 * much as the populated one: "nothing this row records moved" is the answer for a re-parse that
 * changed the text while every provenance column stayed put, and it is the case an approver most
 * needs stated — a screen that printed nothing there would look like a missing payload.
 *
 * Absent (`fields === undefined`) is a third sentence: a summary stored before this release, or
 * a first revision. It is not printed as "nothing moved", because that would be a claim.
 */
const FieldDiffList = ({ fields }: { fields: DocumentFieldDiff[] | undefined }) => {
  const t = useTranslate();
  if (fields === undefined) return null;
  if (fields.length === 0) {
    return (
      <div className="text-muted-foreground" data-testid="publish-queue-diff-fields" data-fields="none">
        {t("datasets.publish_queue_diff_fields_none")}
      </div>
    );
  }
  return (
    <div data-testid="publish-queue-diff-fields" data-fields="present">
      <span className="text-muted-foreground">{t("datasets.publish_queue_diff_fields_title")}</span>
      <ul className="space-y-0.5">
        {fields.map((field) => (
          <li key={field.field} className="text-muted-foreground" data-testid="publish-queue-diff-field" data-field={field.field}>
            {t("datasets.publish_queue_diff_field", {
              field: field.field,
              previous: field.previous || t("datasets.publish_queue_diff_field_absent"),
              current: field.current || t("datasets.publish_queue_diff_field_absent"),
            })}
          </li>
        ))}
      </ul>
    </div>
  );
};

/**
 * The row and column layers (doc/381): "how many rows, and which of them moved".
 *
 * This is the layer a table operator actually approves on. Without it, a revision that rewrote
 * one row of 42 arrives as `1 of 900 chunks modified` beside `0 added, 0 removed` at the row
 * layer's absence — the numbers are true and the operator cannot tell a one-row edit from a
 * table swap.
 *
 * Four rules, because each of them is a place where "no number" can be printed as a number:
 *
 *   a. a status that has no counts (`not_tabular`, `unavailable`, absent) prints a *sentence*,
 *      never `0 → 0`. A table with no rows and a PDF with no rows are not the same fact.
 *   b. `identity` is printed with the counts. Without a declared key an edited row is one
 *      removal plus one addition, and `modified: 0` would otherwise read as "no row was edited".
 *   c. the window is printed whenever either side is truncated: `0 ragged` about the first 2000
 *      of 12000 rows is a true count and a false census.
 *   d. a ragged row is red. It is the one row-layer defect a reviewer cannot accept: cells are
 *      read by position, so a short row attributes every later cell to the wrong column.
 */
const RowLayerBlock = ({ rows, schema }: { rows?: DocumentRowDiff; schema?: DocumentSchemaDiff }) => {
  const t = useTranslate();
  if (!rows && !schema) return null;
  const counts = rowDiffHasCounts(rows) ? rows : undefined;
  const status = rows?.status ?? "absent";
  return (
    <div className="space-y-0.5" data-testid="publish-queue-diff-rows" data-rows-status={status}>
      {counts && counts.status === "computed" && (
        <div data-testid="publish-queue-diff-row-total">
          {t("datasets.publish_queue_diff_rows", {
            previous: counts.previous ?? 0,
            current: counts.current ?? 0,
            added: counts.added ?? 0,
            removed: counts.removed ?? 0,
            unchanged: counts.unchanged ?? 0,
          })}
        </div>
      )}
      {counts && counts.status === "no_previous" && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-row-total">
          {t("datasets.publish_queue_diff_rows_first", { current: counts.current ?? 0 })}
        </div>
      )}
      {rows && !counts && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-row-absence">
          {status === "unavailable"
            ? t("datasets.publish_queue_diff_rows_unavailable", { reason: rows.reason || "" })
            : t("datasets.publish_queue_diff_rows_none", { format: rows.format || "" })}
        </div>
      )}
      {counts && counts.identity && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-row-identity" data-identity={counts.identity}>
          {t(rowIdentityLabelKey(counts.identity), { _: counts.identity })}
        </div>
      )}
      {counts && counts.truncated && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-row-window" data-truncated="true">
          {t("datasets.publish_queue_diff_rows_window", {
            current: counts.current ?? 0,
            source: counts.source_rows ?? counts.current ?? 0,
          })}
        </div>
      )}
      {counts && (counts.ragged ?? 0) > 0 && (
        <div
          className="text-destructive"
          data-testid="publish-queue-diff-row-ragged"
          data-ragged={counts.ragged}
          data-ragged-first={counts.ragged_first ?? 0}
        >
          {t("datasets.publish_queue_diff_rows_ragged", {
            count: counts.ragged ?? 0,
            width: counts.width ?? 0,
            first: counts.ragged_first ?? 0,
          })}
        </div>
      )}
      {counts && (counts.duplicate_rows ?? 0) > 0 && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-row-duplicates" data-duplicates={counts.duplicate_rows}>
          {t("datasets.publish_queue_diff_rows_duplicates", { count: counts.duplicate_rows ?? 0 })}
        </div>
      )}
      {counts && (counts.empty_rows ?? 0) > 0 && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-row-empty" data-empty={counts.empty_rows}>
          {t("datasets.publish_queue_diff_rows_empty", { count: counts.empty_rows ?? 0 })}
        </div>
      )}
      <SchemaLine schema={schema} />
    </div>
  );
};

/**
 * The column-set line. `computed` prints what moved; `no_previous` prints why there is nothing
 * to compare; a column set that is not a table is left to the row sentence above (printing it
 * twice would make the absence look like two findings). A passing comparison still names the
 * half it did not examine: a CSV declares no types, so a retyped column is invisible here.
 */
const SchemaLine = ({ schema }: { schema: DocumentSchemaDiff | undefined }) => {
  const t = useTranslate();
  if (!schema) return null;
  const removed = schema.removed ?? [];
  const added = schema.added ?? [];
  return (
    <div data-testid="publish-queue-diff-schema" data-schema-status={schema.status}>
      {schemaDiffHasComparison(schema) && removed.length > 0 && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-schema-removed" data-removed={removed.length}>
          {t("datasets.publish_queue_diff_schema_removed", { columns: removed.join(", ") })}
        </div>
      )}
      {schemaDiffHasComparison(schema) && added.length > 0 && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-schema-added" data-added={added.length}>
          {t("datasets.publish_queue_diff_schema_added", { columns: added.join(", ") })}
        </div>
      )}
      {schemaDiffHasComparison(schema) && schema.reordered && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-schema-reordered">
          {t("datasets.publish_queue_diff_schema_reordered", { count: schemaColumnCount(schema) })}
        </div>
      )}
      {schemaDiffHasComparison(schema) && removed.length === 0 && added.length === 0 && !schema.reordered && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-schema-same">
          {t("datasets.publish_queue_diff_schema_same", { count: schemaColumnCount(schema) })}
        </div>
      )}
      {schema.status === "no_previous" && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-schema-first">
          {t("datasets.publish_queue_diff_schema_no_previous", { count: schemaColumnCount(schema) })}
        </div>
      )}
      {schemaDiffHasComparison(schema) && schema.types_declared !== true && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-schema-types">
          {t("datasets.publish_queue_diff_schema_types_undeclared")}
        </div>
      )}
    </div>
  );
};

const DiffSummaryBlock = ({ diff }: { diff: DocumentDiffSummary | undefined }) => {
  const t = useTranslate();
  if (!diff) {
    return (
      <div className="mt-1 text-muted-foreground" data-testid="publish-queue-diff" data-diff-status="absent">
        {t("datasets.publish_queue_diff_absent")}
      </div>
    );
  }
  if (!diffShowsSomething(diff)) {
    return (
      <div className="mt-1" data-testid="publish-queue-diff" data-diff-status={diff.status}>
        <span className="text-destructive">{t(diffStatusLabelKey(diff.status), { _: diff.status })}</span>
        <div className="text-muted-foreground" data-testid="publish-queue-diff-reason">
          {diff.reason || t("datasets.publish_queue_diff_no_reason")}
        </div>
        <div className="text-muted-foreground">{t("datasets.publish_queue_diff_blocks_approval")}</div>
      </div>
    );
  }
  if (diff.status === "no_previous") {
    return (
      <div className="mt-1 space-y-1" data-testid="publish-queue-diff" data-diff-status="no_previous">
        <div className="text-muted-foreground">
          {t("datasets.publish_queue_diff_no_previous", { chunks: diff.chunks.current })}
        </div>
        {/*
         * A first revision still has a row plane, and its counts are evidence: "42 rows, 0
         * ragged" is the only structural claim anyone can make about a table nobody has
         * compared yet. Leaving this branch without it made the first revision the one screen
         * where a ragged CSV looked clean.
         */}
        <RowLayerBlock rows={diff.rows} schema={diff.schema} />
      </div>
    );
  }
  const counts = diff.chunks;
  return (
    <div className="mt-1 space-y-1" data-testid="publish-queue-diff" data-diff-status="computed">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium">{t("datasets.publish_queue_diff_title")}</span>
        <span data-testid="publish-queue-diff-total">
          {t("datasets.publish_queue_diff_total", { previous: counts.previous, current: counts.current })}
        </span>
        <span data-testid="publish-queue-diff-modified">
          {t("datasets.publish_queue_diff_modified", { count: counts.modified })}
        </span>
        <span data-testid="publish-queue-diff-added">
          {t("datasets.publish_queue_diff_added", { count: counts.added })}
        </span>
        <span data-testid="publish-queue-diff-removed">
          {t("datasets.publish_queue_diff_removed", { count: counts.removed })}
        </span>
        <span className="text-muted-foreground" data-testid="publish-queue-diff-unchanged">
          {t("datasets.publish_queue_diff_unchanged", { count: counts.unchanged })}
        </span>
        {counts.samples_truncated && (
          <span className="text-muted-foreground">{t("datasets.publish_queue_diff_truncated")}</span>
        )}
      </div>
      {/*
       * The citation denominator (doc/306 §8.4 引用完整性). Printed for every computed diff, including
       * `0 / 0`: "this parse has no locators" is why the gate row says `not measured`, and an
       * operator who cannot see the fraction cannot tell that from a lost citation.
       */}
      <div
        className="text-muted-foreground"
        data-testid="publish-queue-diff-locators"
        data-unlocatable={counts.unlocatable}
        data-total={counts.locatable + counts.unlocatable}
      >
        {t("datasets.publish_queue_diff_locators", {
          locatable: counts.locatable,
          total: counts.locatable + counts.unlocatable,
        })}
      </div>
      {counts.injections > 0 && (
        <div className="text-muted-foreground" data-testid="publish-queue-diff-injections" data-injections={counts.injections}>
          {t("datasets.publish_queue_diff_injections", {
            count: counts.injections,
            marker: counts.injection_marker || t("datasets.publish_queue_diff_injection_unnamed"),
          })}
        </div>
      )}
      <RowLayerBlock rows={diff.rows} schema={diff.schema} />
      <FieldDiffList fields={diff.fields} />
      <DiffSamples samples={counts.modified_samples} />
      <DiffSamples samples={counts.added_samples} />
      <DiffSamples samples={counts.removed_samples} />
    </div>
  );
};

/**
 * The structural gate (P1c, doc/306 §8.4). Two checks are implemented, four statuses, and the
 * panel's job is to stop the fourth from being read as the third:
 *
 *   - `skipped` is printed with its reason and never styled like `passed`. A report that hides
 *     what it did not measure is worse than no report, because it reads as a green one.
 *   - `blocking` is red and says the refusal is not a person's to settle. The authoritative
 *     refusal stays in the backend (`parse_integrity` in `blocked_reason`); this is the evidence
 *     beside it.
 *   - `advisory` says a human is being asked — which is exactly why the row can reach
 *     `needs_review` and be settled by a decision below.
 *
 * An absent report is its own sentence (a row from before this release, or a column the service
 * could not parse) — same discipline as the diff.
 */
/**
 * The original-bytes line (doc/376). The approver's question is "if I say yes, can anyone
 * re-read what I approved" — and that is a fact about a file, not about a column, so the
 * backend sends a verdict. Three recorded words get one sentence each; an absent field is
 * its own sentence, because a payload from before this release must not be reported as
 * `not_recorded` (a claim about the copy, not about the response); and a word this build
 * does not know is printed as itself rather than folded into either.
 */
const SnapshotLine = ({ status }: { status: string | undefined }) => {
  const t = useTranslate();
  if (!status) {
    return (
      <div className="mt-1 text-muted-foreground" data-testid="publish-queue-snapshot" data-state="absent">
        {t("datasets.publish_queue_snapshot_unknown")}
      </div>
    );
  }
  const known = (["present", "missing", "not_recorded"] as readonly string[]).includes(status);
  return (
    <div
      className={status === "missing" ? "mt-1 text-destructive" : "mt-1 text-muted-foreground"}
      data-testid="publish-queue-snapshot"
      data-state={known ? status : "unknown"}
    >
      {known ? t(`datasets.publish_queue_snapshot_${status}`) : status}
    </div>
  );
};

const GateBlock = ({
  gate,
  waits,
}: {
  gate: DocumentGateReport | undefined;
  waits: { wait: DocumentGateWait; count: number }[];
}) => {
  const t = useTranslate();
  // The numerator is the backend's `measured` flag and the denominator is the closed
  // set — never `checks.length`, which a shorter report could quietly shrink.
  const measured = gateMeasured(gate);
  // "measured 9 of 12" answers how many; this answers *who unblocks the rest*. Without it the
  // three unmeasured rows are one number, and two of them are somebody's next action while the
  // third is a release (doc/385).

  if (!gate) {
    return (
      <div className="mt-1 text-muted-foreground" data-testid="publish-queue-gate" data-gate="absent">
        {t("datasets.publish_queue_gate_absent")}
      </div>
    );
  }
  return (
    <div className="mt-1 space-y-0.5" data-testid="publish-queue-gate" data-gate="present">
      <div className="flex flex-wrap items-baseline gap-2">
        <span className="text-muted-foreground">{t("datasets.publish_queue_gate_title")}</span>
        {/*
         * The headline, and the reason all twelve rows are on screen: "measured 5 of 12" is a
         * number an operator can complain about, while twelve quiet rows read as twelve passes.
         */}
        <span
          className="text-muted-foreground"
          data-testid="publish-queue-gate-measured"
          data-measured={measured.measured}
          data-total={measured.total}
        >
          {t("datasets.publish_queue_gate_measured", measured)}
        </span>
        {waits.map((wait) => (
          <span
            key={wait.wait}
            className="text-muted-foreground"
            data-testid="publish-queue-gate-wait"
            data-wait={wait.wait}
            data-count={wait.count}
          >
            {t("datasets.publish_queue_gate_waits", {
              count: wait.count,
              label: t(gateWaitLabelKey(wait.wait), { _: wait.wait }),
            })}
          </span>
        ))}
      </div>
      <ul className="space-y-0.5">
        {gateChecks(gate).map((check) => (
          <li
            key={check.key}
            className="flex flex-wrap items-baseline gap-1"
            data-testid="publish-queue-gate-check"
            data-check={check.key}
            data-status={check.status}
            data-wait={check.wait_on ?? ""}
          >
            <span>{t(gateCheckLabelKey(check.key), { _: check.key })}</span>
            <span
              className={check.status === "blocking" ? "text-destructive" : "text-muted-foreground"}
              data-testid="publish-queue-gate-status"
            >
              {t(gateStatusLabelKey(check.status), { _: check.status })}
            </span>
            {check.detail && (
              <span className="text-muted-foreground" data-testid="publish-queue-gate-detail">
                {check.detail}
              </span>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
};

/**
 * The decision form. One text box for both verbs: the sentence a person types is the same
 * evidence whether they let the revision through or stopped it, and `decision` travels in the
 * body as the verb the button named.
 */
const DecisionForm = ({
  logicalDocumentID,
  item,
  onDone,
}: {
  logicalDocumentID: string;
  item: PublishQueueItem;
  onDone: (refreshed: boolean) => void;
}) => {
  const t = useTranslate();
  const notify = useNotify();
  const [reason, setReason] = useState("");
  const [submitting, setSubmitting] = useState(false);

  const submit = async (verb: PublishDecision) => {
    const trimmed = reason.trim();
    // The server refuses an empty reason too (400/40090). Checking here is not a duplicate of
    // that rule, it is the reason the rule is never exercised from this screen: a form that lets
    // you send a request it already knows is invalid teaches the refusal by round trip.
    if (!trimmed || submitting) return;
    if (!item.publish_intent_id) return;
    setSubmitting(true);
    try {
      await unwrap(
        api.post<ApiEnvelope<PublishIntentDecision>>(
          `/logical-documents/${encodeURIComponent(logicalDocumentID)}/publish-intents/${encodeURIComponent(item.publish_intent_id)}/decision`,
          { decision: verb, reason: trimmed },
        ),
      );
      notify(
        verb === "approve" ? t("datasets.publish_queue_approved") : t("datasets.publish_queue_rejected"),
        { type: "success" },
      );
      onDone(true);
    } catch (error) {
      // d: both codes mean the row we hold no longer supports the sentence it carries.
      if (error instanceof ApiError && (error.code === CODE_INTENT_NOT_OPEN || error.code === CODE_INTENT_BLOCKED)) {
        notify(error.displayMessage, { type: "error" });
        onDone(true);
        return;
      }
      notify(
        error instanceof ApiError ? error.displayMessage : t("datasets.publish_queue_decide_failed"),
        { type: "error" },
      );
    } finally {
      setSubmitting(false);
    }
  };

  const disabled = !reason.trim() || submitting;

  return (
    <div className="mt-1 space-y-1" data-testid="publish-queue-decision-form">
      <label className="text-xs text-muted-foreground" htmlFor={`publish-queue-reason-${item.id}`}>
        {t("datasets.publish_queue_reason_label")}
      </label>
      <Textarea
        id={`publish-queue-reason-${item.id}`}
        value={reason}
        rows={2}
        className="text-xs"
        placeholder={t("datasets.publish_queue_reason_placeholder")}
        onChange={(event) => setReason(event.target.value)}
        data-testid="publish-queue-reason"
      />
      <div className="flex flex-wrap items-center gap-2">
        <Button
          type="button"
          size="sm"
          disabled={disabled}
          onClick={() => void submit("approve")}
          data-testid="publish-queue-approve-submit"
        >
          {t("datasets.publish_queue_approve_submit")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant="destructive"
          disabled={disabled}
          onClick={() => void submit("reject")}
          data-testid="publish-queue-reject-submit"
        >
          {t("datasets.publish_queue_reject_submit")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          onClick={() => onDone(false)}
          data-testid="publish-queue-decision-cancel"
        >
          {t("datasets.publish_queue_decision_cancel")}
        </Button>
        <span className="text-xs text-muted-foreground">{t("datasets.publish_queue_reason_hint")}</span>
      </div>
    </div>
  );
};

/** How many rows that left the queue stay on screen. One page's worth; the rest are noise. */
export const DEPARTED_LIMIT = 5;

/**
 * Which rows to keep after a read, from the rows this page showed before (doc/383).
 *
 * A polled re-read must never *delete* a row under the pointer: the row that just left the queue may
 * be the one whose decision form the operator is typing into, and a timer that silently shortens the
 * list is worse than a stale list — the operator loses the sentence they wrote and cannot tell why.
 * So rows that vanished are kept, marked, and only for the same window:
 *
 *  - `sameWindow` false means the page/filter/order changed, which redefines what "this list" is.
 *    A row missing from a different window did not leave the queue; the window moved.
 *  - a row that comes *back* is no longer departed, otherwise a filtered-away-and-back row would
 *    wear the badge forever.
 *  - at most `limit` of them, because an unbounded list would keep rows from an hour ago on screen
 *    and would make "the queue" mean two different things on one page.
 */
export const departedAfter = (
  previous: readonly PublishQueueItem[],
  next: readonly PublishQueueItem[],
  existing: readonly PublishQueueItem[],
  options: { sameWindow: boolean; limit?: number },
): PublishQueueItem[] => {
  if (!options.sameWindow) return [];
  const present = new Set(next.map((item) => item.id));
  const kept = existing.filter((row) => !present.has(row.id));
  const keptIds = new Set(kept.map((row) => row.id));
  const gone = previous.filter((item) => !present.has(item.id) && !keptIds.has(item.id));
  return kept.concat(gone).slice(0, options.limit ?? DEPARTED_LIMIT);
};

/**
 * `datasetId` travels as a prop rather than being read from the row: the endpoint is already
 * scoped, and a module-level "current dataset" would make two panels on one page write to
 * whichever rendered last.
 */
const QueueRow = ({
  item,
  canDecide,
  onSettled,
  departed = false,
}: {
  item: PublishQueueItem;
  canDecide: boolean;
  onSettled: (refreshed: boolean) => void;
  /** The row is no longer in the queue, but it was on screen when the last read came back. */
  departed?: boolean;
}) => {
  const t = useTranslate();
  const [open, setOpen] = useState(false);
  const stage = item.processing_stage?.trim() ?? "";
  return (
    <div className="rounded-md border p-2 text-xs" data-testid="publish-queue-row" data-blocked={String(item.blocked)}>
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium" data-testid="publish-queue-document">
          {item.document_name || item.logical_document_id}
        </span>
        <span className="text-muted-foreground" data-testid="publish-queue-revision">
          {revisionText(item)}
        </span>
        <span className="text-muted-foreground" data-testid="publish-queue-stage" data-stage={stage}>
          {stage ? t(stageLabelKey(stage), { _: stage }) : t("logical_documents.version_stage_not_recorded")}
        </span>
        <ProductStatusBadge item={item} />
        <BlockedBadge item={item} />
        <span className="text-muted-foreground" data-testid="publish-queue-verified-at">
          {t("datasets.publish_queue_verified_at", { time: formatTime(item.verified_at) })}
        </span>
        {item.publish_intent_requested_by && (
          <span className="text-muted-foreground" data-testid="publish-queue-intent-by">
            {t("datasets.publish_queue_intent_by", { user: item.publish_intent_requested_by })}
          </span>
        )}
        {departed && (
          /*
           * Not deleted, and not silently kept either: the chip is the sentence "this row is not in
           * the queue any more". Opening a *new* decision on it is not offered (the intent is closed,
           * so the server would refuse); a form that is already open stays open, because that is the
           * case the whole rule exists for.
           */
          <span className="text-muted-foreground" data-testid="publish-queue-departed">
            {t("datasets.publish_queue_departed")}
          </span>
        )}
        {canDecide && decidable(item) && !open && !departed && (
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={() => setOpen(true)}
            data-testid="publish-queue-decide"
          >
            {t("datasets.publish_queue_decide")}
          </Button>
        )}
      </div>
      {item.blocked_detail && (
        <div className="mt-1 text-muted-foreground" data-testid="publish-queue-blocked-detail">
          {item.blocked_detail}
        </div>
      )}
      <DiffSummaryBlock diff={item.diff} />
      <SnapshotLine status={item.content_snapshot_status} />
      <GateBlock gate={item.gate} waits={queueGateWaits(item)} />
      {item.decide_refusal && (
        <div className="mt-1 text-destructive" data-testid="publish-queue-decide-refusal">
          {item.decide_refusal}
        </div>
      )}
      {open && (
        <DecisionForm
          logicalDocumentID={item.logical_document_id}
          item={item}
          onDone={(refreshed) => {
            setOpen(false);
            // c/d: false means "the operator cancelled" — nothing changed, so nothing is re-read.
            if (refreshed) onSettled(true);
          }}
        />
      )}
    </div>
  );
};

/**
 * One line about the timer, because a page that re-reads itself owes the person looking at it a
 * statement of what it is doing — and, when it stops, of why. Silence plus "stopped" would be
 * indistinguishable from "the queue is empty".
 */
const PollLine = ({
  mode,
  moving,
  idleTicks,
  onReload,
}: {
  mode: "still" | "watching" | "hidden" | "stopped";
  moving: number;
  idleTicks: number;
  onReload: () => void;
}) => {
  const t = useTranslate();
  if (mode === "still") return null;
  if (mode === "watching") {
    return (
      <div className="text-xs text-muted-foreground" data-testid="publish-queue-poll" data-mode="watching">
        {t("datasets.publish_queue_poll_watching", { count: moving, seconds: POLL_INTERVAL_MS / 1000 })}
      </div>
    );
  }
  if (mode === "hidden") {
    return (
      <div className="text-xs text-muted-foreground" data-testid="publish-queue-poll" data-mode="hidden">
        {t("datasets.publish_queue_poll_hidden", { count: moving })}
      </div>
    );
  }
  return (
    <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground" data-testid="publish-queue-poll" data-mode="stopped">
      <span>{t("datasets.publish_queue_poll_stopped", { count: idleTicks })}</span>
      <button type="button" className="underline hover:text-foreground" onClick={onReload} data-testid="publish-queue-poll-reload">
        {t("datasets.publish_queue_poll_reload")}
      </button>
    </div>
  );
};

export const PublishQueuePanel = () => {
  const record = useRecordContext<{ id?: string }>();
  const datasetId = record?.id;
  const t = useTranslate();
  const notify = useNotify();
  // The decision route is `execute` on `logical-document` (internal/router/access.go); asking the
  // same question here is what keeps the button and the endpoint from disagreeing.
  const { canAccess, isPending } = useCanAccess({ resource: "logical-document", action: "execute" });

  const [filter, setFilter] = useState<PublishQueueFilterValue>("");
  // doc/386: "only show me the rows I can unblock today". A server-side filter, for the same
  // reason the order is server-side: the queue is paged there, so filtering the loaded page
  // would report this page as the queue.
  const [waitOn, setWaitOn] = useState<PublishQueueWaitFilterValue>("");
  const [reason, setReason] = useState("");
  // Which order the *server* walked the queue in. The panel never sorts `items`: the
  // queue is paged server-side, so sorting a page would order the window and leave the
  // rest of the queue in the default order — with page 2 repeating a row page 1 showed.
  // The value is sent on every read (not only when it differs from the default), so the
  // dropdown's claim and the request can never disagree.
  const [order, setOrder] = useState<PublishQueueOrder>(PUBLISH_QUEUE_ORDER_DEFAULT);
  // Paging is server-side, and the order it walks is stable (`created_at ASC, id ASC` in
  // `ListDraftDocumentVersionsByDataset`), so a page is a window on a deterministic
  // sequence rather than on "whatever the rows came back in". `page` is not reset by a
  // decision — settling the fifth row of page 3 must not throw the operator back to page
  // 1 — only by a change that redefines the queue (filter, reason, page size).
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState<number>(PAGE_SIZE_DEFAULT);
  const [queue, setQueue] = useState<PublishQueue | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);
  const [reloadTick, setReloadTick] = useState(0);
  // doc/383: rows that were on screen and are not in the newest read. See `departedAfter`.
  const [departed, setDeparted] = useState<PublishQueueItem[]>([]);
  // The rows and the window of the last successful read. Refs, not state: `load` compares them with
  // the read it just made, and a state copy would be one render behind — which is exactly the window
  // in which a poll fires.
  const previousItems = useRef<PublishQueueItem[]>([]);
  const previousQuery = useRef("");
  // A read caused by settling a row is supposed to shrink the list: that row was published or
  // rejected, so keeping it as "left the queue" would dress up the queue working as an anomaly.
  const settling = useRef(false);

  // The window this read is about. A row that is missing from a read of a *different* window did not
  // leave the queue — the page, the filter or the order moved, and comparing across that boundary
  // would report every row on page 1 as departed when the operator turns to page 2.
  const queryKey = `${page}/${pageSize}/${order}/${filter}/${reason}/${waitOn}`;

  const load = useCallback(async () => {
    if (!datasetId) return;
    setLoading(true);
    setFailed(false);
    try {
      const blocked = filter === "blocked" ? true : filter === "ready" ? false : undefined;
      const next = await unwrap(
        api.get<ApiEnvelope<PublishQueue>>(`/datasets/${encodeURIComponent(datasetId)}/publish-queue`, {
          params: {
            page,
            page_size: pageSize,
            order,
            ...(blocked === undefined ? {} : { blocked }),
            ...(reason ? { reason } : {}),
            ...(waitOn ? { wait_on: waitOn } : {}),
          },
        }),
      );
      setQueue(next);
      // Read the refs *now*: the updater below runs during the next render, by which time these two
      // have already been moved on to this read — and comparing a read with itself reports nothing.
      const previous = previousItems.current;
      const sameWindow = previousQuery.current === queryKey && !settling.current;
      setDeparted((rows) => departedAfter(previous, next.items, rows, { sameWindow }));
      previousItems.current = next.items;
      previousQuery.current = queryKey;
      settling.current = false;
    } catch (error) {
      setFailed(true);
      setQueue(null);
      notify(error instanceof ApiError ? error.displayMessage : t("datasets.publish_queue_load_failed"), {
        type: "error",
      });
    } finally {
      setLoading(false);
    }
    // `queryKey` is the expanded form of the five fields above; it is in the dependency list because
    // `load` reads it, and a stale copy would compare the new read against an old window.
  }, [datasetId, filter, notify, order, page, pageSize, queryKey, reason, t, waitOn]);

  /** A manual reload, or a read after settling: both start a clean list, so nothing is "departed". */
  const reload = useCallback(() => {
    settling.current = true;
    setDeparted([]);
    setReloadTick((tick) => tick + 1);
  }, []);

  useEffect(() => {
    void load();
  }, [load, reloadTick]);
  // A restore re-publishes a revision, which moves what is and is not still waiting in this queue.
  useDatasetFacts(["publication"], load);

  // doc/383: re-read while a row can still move, and only then. `inFlight` is a reading off the rows
  // (`stage_moving`), never a guess about the pipeline; a failed read stops the timer too, so a
  // broken endpoint is not asked every five seconds.
  const queueItems = queue?.items ?? [];
  const movingCount = queueRowsMovingByThemselves(queueItems);
  const poll = usePollWhileMoving({
    inFlight: movingCount > 0 && !failed,
    fingerprint: queueStageFingerprint(queueItems),
    onTick: load,
  });

  const header = (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div className="flex items-center gap-2">
        <ListChecks className="size-4" aria-hidden />
        <span className="font-medium">{t("datasets.publish_queue_title")}</span>
        <span className="text-xs text-muted-foreground">{t("datasets.publish_queue_subtitle")}</span>
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <label className="text-xs text-muted-foreground" htmlFor="publish-queue-filter">
          {t("datasets.publish_queue_filter")}
        </label>
        <select
          id="publish-queue-filter"
          className="h-7 rounded-md border bg-background px-1 text-xs"
          value={filter}
          onChange={(event) => {
            setFilter(event.target.value as PublishQueueFilterValue);
            // A filter redefines the queue: page 3 of the old queue is not page 3 of the
            // new one, and keeping it would show an empty page that reads as "no rows".
            setPage(1);
          }}
          data-testid="publish-queue-filter"
        >
          {PUBLISH_QUEUE_FILTERS.map((value) => (
            <option key={value || "all"} value={value}>
              {t(value === "" ? "datasets.publish_queue_filter_all" : `datasets.publish_queue_filter_${value}`, {
                _: value,
              })}
            </option>
          ))}
        </select>
        <label className="text-xs text-muted-foreground" htmlFor="publish-queue-wait">
          {t("datasets.publish_queue_wait")}
        </label>
        <select
          id="publish-queue-wait"
          className="h-7 rounded-md border bg-background px-1 text-xs"
          value={waitOn}
          onChange={(event) => {
            const next = event.target.value as PublishQueueWaitFilterValue;
            if (!(PUBLISH_QUEUE_WAIT_FILTERS as readonly string[]).includes(next)) return;
            setWaitOn(next);
            // A different wait filter is a different queue: page 3 of the old one is not page
            // 3 of the new one, and keeping it would show an empty page that reads as "nobody
            // is waiting on this".
            setPage(1);
          }}
          data-testid="publish-queue-wait"
        >
          {PUBLISH_QUEUE_WAIT_FILTERS.map((value) => (
            <option key={value || "all"} value={value}>
              {t(value === "" ? "datasets.publish_queue_wait_all" : gateWaitLabelKey(value), { _: value })}
            </option>
          ))}
        </select>
        <label className="text-xs text-muted-foreground" htmlFor="publish-queue-order">
          {t("datasets.publish_queue_order")}
        </label>
        <select
          id="publish-queue-order"
          className="h-7 rounded-md border bg-background px-1 text-xs"
          value={order}
          onChange={(event) => {
            const next = event.target.value;
            if (!knownPublishQueueOrder(next)) return;
            setOrder(next);
            // A different order is a different sequence, so page 3 of the old one is not
            // page 3 of the new one: keeping it would show rows that only look like the
            // continuation of what was on screen a moment ago.
            setPage(1);
          }}
          data-testid="publish-queue-order"
        >
          {PUBLISH_QUEUE_ORDERS.map((value) => (
            <option key={value} value={value}>
              {t(`datasets.publish_queue_order_${value}`)}
            </option>
          ))}
        </select>
        <label className="text-xs text-muted-foreground" htmlFor="publish-queue-reason-filter">
          {t("datasets.publish_queue_reason_filter")}
        </label>
        <select
          id="publish-queue-reason-filter"
          className="h-7 rounded-md border bg-background px-1 text-xs"
          value={reason}
          onChange={(event) => {
            setReason(event.target.value);
            setPage(1);
          }}
          data-testid="publish-queue-reason-filter"
        >
          <option value="">{t("datasets.publish_queue_reason_filter_all")}</option>
          {PUBLISH_BLOCKED_REASONS.map((value) => (
            <option key={value} value={value}>
              {t(blockedReasonLabelKey(value), { _: value })}
            </option>
          ))}
        </select>
        <button
          type="button"
          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
          onClick={reload}
          aria-label={t("datasets.publish_queue_refresh")}
          data-testid="publish-queue-refresh"
        >
          <RefreshCw className="size-3" aria-hidden />
          {t("datasets.publish_queue_refresh")}
        </button>
      </div>
    </div>
  );

  if (loading && !queue) {
    return (
      <Card data-testid="publish-queue-panel">
        <CardHeader>{header}</CardHeader>
        <CardContent>
          <Skeleton className="h-16 w-full" data-testid="publish-queue-loading" />
        </CardContent>
      </Card>
    );
  }

  if (failed) {
    return (
      <Card data-testid="publish-queue-panel">
        <CardHeader>{header}</CardHeader>
        <CardContent>
          <div className="text-xs text-destructive" data-testid="publish-queue-error">
            {t("datasets.publish_queue_load_failed")}
          </div>
        </CardContent>
      </Card>
    );
  }

  const items = queue?.items ?? [];
  // One list, queue rows first and rows that left the queue after them. They are rendered by the same
  // `.map` (keyed by row id) on purpose: React matches keyed children by key, so a row moving from
  // "in the queue" to "left the queue" keeps its component instance — which is what preserves an open
  // decision form and the reason typed into it.
  const rows: { item: PublishQueueItem; departed: boolean }[] = [
    ...items.map((item) => ({ item, departed: false })),
    ...departed.map((item) => ({ item, departed: true })),
  ];
  const totals = queue?.totals ?? { total: 0, ready: 0, blocked: 0, decisions: 0 };
  const mayDecide = canAccess === true && !isPending;
  const consistent = totalsConsistent(totals);
  const filtered = filter !== "" || reason !== "";
  // f: three sentences, because "nothing is waiting", "nothing matches your filter" and "all of
  // it is ready to publish" are three different states of the world.
  const emptyKey = filtered
    ? "datasets.publish_queue_empty_filtered"
    : totals.total === 0
      ? "datasets.publish_queue_empty"
      : "datasets.publish_queue_empty_ready";
  // Where this page sits in the queue. The two denominators are not interchangeable: the
  // totals above are computed *before* the filter, so under a filter `totals.total` is not the
  // number of rows being paged through and must not be printed as one.
  const firstRowOfPage = items.length === 0 ? 0 : (page - 1) * pageSize + 1;
  const lastRowOfPage = items.length === 0 ? 0 : firstRowOfPage + items.length - 1;
  // "There is a next page" is a guess the server does not answer: it reports a page, not a page
  // count. A full page is the only evidence available, so the button is enabled on exactly that
  // evidence — and a short page is trusted to be the end of the queue.
  const hasNextPage = items.length === pageSize;
  // Page 4 of a queue that shrank to 3 pages (rows settled, or the dataset changed) must say so:
  // an empty page rendered as "nothing matches your filter" blames the filter for a stale offset.
  const pastTheEnd = items.length === 0 && page > 1;
  const pageRangeText = filtered
    ? t("datasets.publish_queue_page_range_filtered", {
        page,
        first: firstRowOfPage,
        last: lastRowOfPage,
      })
    : t("datasets.publish_queue_page_range", {
        page,
        first: firstRowOfPage,
        last: lastRowOfPage,
        total: totals.total,
      });

  return (
    <Card data-testid="publish-queue-panel">
      <CardHeader>{header}</CardHeader>
      <CardContent className="space-y-2">
        {/* f: the denominator is the queue's, the rows are this page's. Printing both is the point. */}
        <div className="flex flex-wrap items-center gap-3 text-xs text-muted-foreground" data-testid="publish-queue-totals">
          <span data-testid="publish-queue-totals-total">
            {t("datasets.publish_queue_totals_total", { count: totals.total })}
          </span>
          <span data-testid="publish-queue-totals-ready">
            {t("datasets.publish_queue_totals_ready", { count: totals.ready })}
          </span>
          <span data-testid="publish-queue-totals-blocked">
            {t("datasets.publish_queue_totals_blocked", { count: totals.blocked })}
          </span>
          <span data-testid="publish-queue-totals-decisions">
            {t("datasets.publish_queue_totals_decisions", { count: totals.decisions })}
          </span>
        </div>
        {!consistent && (
          <div className="flex items-start gap-1 text-xs text-destructive" data-testid="publish-queue-totals-inconsistent">
            <CircleAlert className="mt-0.5 size-3 shrink-0" aria-hidden />
            <span>{t("datasets.publish_queue_totals_inconsistent")}</span>
          </div>
        )}
        <PollLine mode={poll.mode} moving={movingCount} idleTicks={poll.idleTicks} onReload={reload} />
        {rows.length === 0 ? (
          <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground" data-testid="publish-queue-empty">
            <span>{t(pastTheEnd ? "datasets.publish_queue_page_past_end" : emptyKey)}</span>
            {pastTheEnd && (
              <button
                type="button"
                className="underline hover:text-foreground"
                onClick={() => setPage(1)}
                data-testid="publish-queue-page-first"
              >
                {t("datasets.publish_queue_page_first")}
              </button>
            )}
          </div>
        ) : (
          <div className="space-y-1" data-testid="publish-queue-list">
            {rows.map((row) => (
              <QueueRow
                key={row.item.id}
                item={row.item}
                canDecide={mayDecide}
                departed={row.departed}
                onSettled={reload}
              />
            ))}
          </div>
        )}
        {(items.length > 0 || page > 1) && (
          <div
            className="flex flex-wrap items-center justify-between gap-2 border-t pt-2 text-xs text-muted-foreground"
            data-testid="publish-queue-pager"
          >
            <span data-testid="publish-queue-page-range">{pageRangeText}</span>
            <div className="flex flex-wrap items-center gap-2">
              <label className="text-xs text-muted-foreground" htmlFor="publish-queue-page-size">
                {t("datasets.publish_queue_page_size")}
              </label>
              <select
                id="publish-queue-page-size"
                className="h-7 rounded-md border bg-background px-1 text-xs"
                value={pageSize}
                onChange={(event) => {
                  setPageSize(Number(event.target.value));
                  // Same reasoning as the filters: a different page size makes page 3 a
                  // different set of rows, so the offset starts over.
                  setPage(1);
                }}
                data-testid="publish-queue-page-size"
              >
                {PAGE_SIZES.map((size) => (
                  <option key={size} value={size}>
                    {size}
                  </option>
                ))}
              </select>
              <button
                type="button"
                className="disabled:opacity-40"
                disabled={page <= 1}
                onClick={() => setPage((current) => Math.max(1, current - 1))}
                data-testid="publish-queue-prev"
              >
                {t("datasets.publish_queue_prev")}
              </button>
              <button
                type="button"
                className="disabled:opacity-40"
                disabled={!hasNextPage}
                onClick={() => setPage((current) => current + 1)}
                data-testid="publish-queue-next"
              >
                {t("datasets.publish_queue_next")}
              </button>
            </div>
          </div>
        )}
      </CardContent>
    </Card>
  );
};
