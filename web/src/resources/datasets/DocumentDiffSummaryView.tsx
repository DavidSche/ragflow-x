/**
 * DocumentDiffSummaryView – how a `DocumentDiffSummary` is printed, once (P1c / M1 N-01).
 *
 * Two surfaces print this payload and they must not describe it differently:
 *
 *   - `PublishQueuePanel` prints the summary **stored with the revision** at publish time. That
 *     is the approver's evidence: "this is what I was shown when I said yes".
 *   - `DocumentVersionTimeline` prints a summary **computed on demand** for two revisions the
 *     reader picked (GET /logical-documents/:id/versions/:fromId/diff/:toId). Nothing is stored.
 *
 * The difference between them is where the numbers came from, not what they mean, so the two
 * share this file rather than each rendering the same four layers with its own wording — a
 * second renderer is how "+1 ~0 -0" starts meaning two things.
 *
 * Four rules, each a place where "no number" can be printed as a number:
 *
 *   a. a status with no counts (`no_previous`, `unavailable`, absent) prints a *sentence*, never
 *      `0 → 0`. Zeros claim a comparison and report it as "nothing changed", which on a publish
 *      screen reads as "safe to approve".
 *   b. denominators are always printed beside the deltas: "1 added" means nothing without
 *      "of 42", and the citation fraction is printed even at `0 / 0` because that is why the gate
 *      says `not measured`.
 *   c. the row layer distinguishes "no rows" from "rows not compared", prints the identity column
 *      with the counts (without a declared key an edited row is one removal plus one addition),
 *      prints the window when either side was truncated, and paints a ragged row red — cells are
 *      read by position, so a short row silently misattributes every later cell.
 *   d. `no_previous` still prints the row/column layers: "42 rows, 0 ragged" is the only
 *      structural claim anyone can make about a table nobody has compared yet.
 *
 * The payload types live in `../datasets/publish-queue-types` because that module carries the
 * compile-time assertions against the OpenAPI schema for them; moving the mirrors here would give
 * the same payload two homes and let the drift guard cover only one.
 */
import { useTranslate } from "ra-core";
import {
  diffShowsSomething,
  diffStatusLabelKey,
  rowDiffHasCounts,
  rowIdentityLabelKey,
  schemaColumnCount,
  schemaDiffHasComparison,
  type DocumentDiffSample,
  type DocumentDiffSummary,
  type DocumentFieldDiff,
  type DocumentRowDiff,
  type DocumentSchemaDiff,
} from "@/resources/datasets/publish-queue-types";

export interface DocumentDiffSummaryViewProps {
  diff: DocumentDiffSummary | undefined;
  /**
   * Prefix for every `data-testid`. The two surfaces keep their own probes: the queue's existing
   * `publish-queue-diff-*` ids are relied on by its tests and by the 151 UI drills, so extracting
   * this component must not rename a single one of them.
   */
  testIdPrefix?: string;
  /**
   * The queue's extra sentence. An `unavailable` diff is *why* an approval gets refused
   * (409/41195), so the queue says so next to the reason. On a read-only comparison page that
   * sentence would be false: nobody is approving anything, and the reader's next step is to fix
   * the engine read and retry.
   */
  showsApprovalHint?: boolean;
}

export const DocumentDiffSummaryView = ({
  diff,
  testIdPrefix = "document-diff",
  showsApprovalHint = false,
}: DocumentDiffSummaryViewProps) => {
  const t = useTranslate();
  const id = (suffix: string) => `${testIdPrefix}-${suffix}`;
  if (!diff) {
    return (
      <div className="mt-1 text-muted-foreground" data-testid={id("diff")} data-diff-status="absent">
        {t("datasets.publish_queue_diff_absent")}
      </div>
    );
  }
  if (!diffShowsSomething(diff)) {
    return (
      <div className="mt-1" data-testid={id("diff")} data-diff-status={diff.status}>
        <span className="text-destructive">{t(diffStatusLabelKey(diff.status), { _: diff.status })}</span>
        <div className="text-muted-foreground" data-testid={id("diff-reason")}>
          {diff.reason || t("datasets.publish_queue_diff_no_reason")}
        </div>
        {showsApprovalHint && (
          <div className="text-muted-foreground">{t("datasets.publish_queue_diff_blocks_approval")}</div>
        )}
      </div>
    );
  }
  if (diff.status === "no_previous") {
    return (
      <div className="mt-1 space-y-1" data-testid={id("diff")} data-diff-status="no_previous">
        <div className="text-muted-foreground">
          {t("datasets.publish_queue_diff_no_previous", { chunks: diff.chunks.current })}
        </div>
        <RowLayerBlock rows={diff.rows} schema={diff.schema} testIdPrefix={testIdPrefix} />
      </div>
    );
  }
  const counts = diff.chunks;
  return (
    <div className="mt-1 space-y-1" data-testid={id("diff")} data-diff-status="computed">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium">{t("datasets.publish_queue_diff_title")}</span>
        <span data-testid={id("diff-total")}>
          {t("datasets.publish_queue_diff_total", { previous: counts.previous, current: counts.current })}
        </span>
        <span data-testid={id("diff-modified")}>
          {t("datasets.publish_queue_diff_modified", { count: counts.modified })}
        </span>
        <span data-testid={id("diff-added")}>
          {t("datasets.publish_queue_diff_added", { count: counts.added })}
        </span>
        <span data-testid={id("diff-removed")}>
          {t("datasets.publish_queue_diff_removed", { count: counts.removed })}
        </span>
        <span className="text-muted-foreground" data-testid={id("diff-unchanged")}>
          {t("datasets.publish_queue_diff_unchanged", { count: counts.unchanged })}
        </span>
        {counts.samples_truncated && (
          <span className="text-muted-foreground">{t("datasets.publish_queue_diff_truncated")}</span>
        )}
      </div>
      {/* The citation denominator (doc/306 §8.4 引用完整性), printed even at 0 / 0. */}
      <div
        className="text-muted-foreground"
        data-testid={id("diff-locators")}
        data-unlocatable={counts.unlocatable}
        data-total={counts.locatable + counts.unlocatable}
      >
        {t("datasets.publish_queue_diff_locators", {
          locatable: counts.locatable,
          total: counts.locatable + counts.unlocatable,
        })}
      </div>
      {counts.injections > 0 && (
        <div className="text-muted-foreground" data-testid={id("diff-injections")} data-injections={counts.injections}>
          {t("datasets.publish_queue_diff_injections", {
            count: counts.injections,
            marker: counts.injection_marker || t("datasets.publish_queue_diff_injection_unnamed"),
          })}
        </div>
      )}
      <RowLayerBlock rows={diff.rows} schema={diff.schema} testIdPrefix={testIdPrefix} />
      <FieldDiffList fields={diff.fields} testIdPrefix={testIdPrefix} />
      <DiffSamples samples={counts.modified_samples} testIdPrefix={testIdPrefix} />
      <DiffSamples samples={counts.added_samples} testIdPrefix={testIdPrefix} />
      <DiffSamples samples={counts.removed_samples} testIdPrefix={testIdPrefix} />
    </div>
  );
};

/**
 * Up to three excerpts per kind, with the match percentage when the service sent one.
 *
 * The count is never truncated, only the excerpts (`samples_truncated` says so above), because
 * "3 of 412 shown" is evidence and "3" alone is a census.
 */
const DiffSamples = ({ samples, testIdPrefix }: { samples: DocumentDiffSample[] | undefined; testIdPrefix: string }) => {
  if (!samples || samples.length === 0) return null;
  return (
    <ul className="mt-1 space-y-0.5 text-muted-foreground">
      {samples.map((sample, index) => (
        <li
          key={`${sample.chunk_id ?? sample.previous_chunk_id ?? "sample"}-${index}`}
          data-testid={`${testIdPrefix}-diff-sample`}
        >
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
const FieldDiffList = ({ fields, testIdPrefix }: { fields: DocumentFieldDiff[] | undefined; testIdPrefix: string }) => {
  const t = useTranslate();
  if (fields === undefined) return null;
  if (fields.length === 0) {
    return (
      <div className="text-muted-foreground" data-testid={`${testIdPrefix}-diff-fields`} data-fields="none">
        {t("datasets.publish_queue_diff_fields_none")}
      </div>
    );
  }
  return (
    <div data-testid={`${testIdPrefix}-diff-fields`} data-fields="present">
      <span className="text-muted-foreground">{t("datasets.publish_queue_diff_fields_title")}</span>
      <ul className="space-y-0.5">
        {fields.map((field) => (
          <li
            key={field.field}
            className="text-muted-foreground"
            data-testid={`${testIdPrefix}-diff-field`}
            data-field={field.field}
          >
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
 * table swap. Rules (a)–(d) of the file header are enforced in the order they can go wrong.
 */
const RowLayerBlock = ({
  rows,
  schema,
  testIdPrefix,
}: {
  rows?: DocumentRowDiff;
  schema?: DocumentSchemaDiff;
  testIdPrefix: string;
}) => {
  const t = useTranslate();
  const id = (suffix: string) => `${testIdPrefix}-${suffix}`;
  if (!rows && !schema) return null;
  const counts = rowDiffHasCounts(rows) ? rows : undefined;
  const status = rows?.status ?? "absent";
  return (
    <div className="space-y-0.5" data-testid={id("diff-rows")} data-rows-status={status}>
      {counts && counts.status === "computed" && (
        <div data-testid={id("diff-row-total")}>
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
        <div className="text-muted-foreground" data-testid={id("diff-row-total")}>
          {t("datasets.publish_queue_diff_rows_first", { current: counts.current ?? 0 })}
        </div>
      )}
      {rows && !counts && (
        <div className="text-muted-foreground" data-testid={id("diff-row-absence")}>
          {status === "unavailable"
            ? t("datasets.publish_queue_diff_rows_unavailable", { reason: rows.reason || "" })
            : t("datasets.publish_queue_diff_rows_none", { format: rows.format || "" })}
        </div>
      )}
      {counts && counts.identity && (
        <div className="text-muted-foreground" data-testid={id("diff-row-identity")} data-identity={counts.identity}>
          {t(rowIdentityLabelKey(counts.identity), { _: counts.identity })}
        </div>
      )}
      {counts && counts.truncated && (
        <div className="text-muted-foreground" data-testid={id("diff-row-window")} data-truncated="true">
          {t("datasets.publish_queue_diff_rows_window", {
            current: counts.current ?? 0,
            source: counts.source_rows ?? counts.current ?? 0,
          })}
        </div>
      )}
      {counts && (counts.ragged ?? 0) > 0 && (
        <div
          className="text-destructive"
          data-testid={id("diff-row-ragged")}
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
        <div className="text-muted-foreground" data-testid={id("diff-row-duplicates")} data-duplicates={counts.duplicate_rows}>
          {t("datasets.publish_queue_diff_rows_duplicates", { count: counts.duplicate_rows ?? 0 })}
        </div>
      )}
      {counts && (counts.empty_rows ?? 0) > 0 && (
        <div className="text-muted-foreground" data-testid={id("diff-row-empty")} data-empty={counts.empty_rows}>
          {t("datasets.publish_queue_diff_rows_empty", { count: counts.empty_rows ?? 0 })}
        </div>
      )}
      <SchemaLine schema={schema} testIdPrefix={testIdPrefix} />
    </div>
  );
};

/**
 * The column-set line. `computed` prints what moved; `no_previous` prints why there is nothing
 * to compare; a column set that is not a table is left to the row sentence above (printing it
 * twice would make the absence look like two findings). A passing comparison still names the
 * half it did not examine: a CSV declares no types, so a retyped column is invisible here.
 */
const SchemaLine = ({ schema, testIdPrefix }: { schema: DocumentSchemaDiff | undefined; testIdPrefix: string }) => {
  const t = useTranslate();
  const id = (suffix: string) => `${testIdPrefix}-${suffix}`;
  if (!schema) return null;
  const removed = schema.removed ?? [];
  const added = schema.added ?? [];
  return (
    <div data-testid={id("diff-schema")} data-schema-status={schema.status}>
      {schemaDiffHasComparison(schema) && removed.length > 0 && (
        <div className="text-muted-foreground" data-testid={id("diff-schema-removed")} data-removed={removed.length}>
          {t("datasets.publish_queue_diff_schema_removed", { columns: removed.join(", ") })}
        </div>
      )}
      {schemaDiffHasComparison(schema) && added.length > 0 && (
        <div className="text-muted-foreground" data-testid={id("diff-schema-added")} data-added={added.length}>
          {t("datasets.publish_queue_diff_schema_added", { columns: added.join(", ") })}
        </div>
      )}
      {schemaDiffHasComparison(schema) && schema.reordered && (
        <div className="text-muted-foreground" data-testid={id("diff-schema-reordered")}>
          {t("datasets.publish_queue_diff_schema_reordered", { count: schemaColumnCount(schema) })}
        </div>
      )}
      {schemaDiffHasComparison(schema) && removed.length === 0 && added.length === 0 && !schema.reordered && (
        <div className="text-muted-foreground" data-testid={id("diff-schema-same")}>
          {t("datasets.publish_queue_diff_schema_same", { count: schemaColumnCount(schema) })}
        </div>
      )}
      {schema.status === "no_previous" && (
        <div className="text-muted-foreground" data-testid={id("diff-schema-first")}>
          {t("datasets.publish_queue_diff_schema_no_previous", { count: schemaColumnCount(schema) })}
        </div>
      )}
      {schemaDiffHasComparison(schema) && schema.types_declared !== true && (
        <div className="text-muted-foreground" data-testid={id("diff-schema-types")}>
          {t("datasets.publish_queue_diff_schema_types_undeclared")}
        </div>
      )}
    </div>
  );
};
