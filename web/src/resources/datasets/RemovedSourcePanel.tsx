/**
 * RemovedSourcePanel – "which sources did a scan delete, and which can still be switched back on"
 * (B-2, doc/371 §2).
 *
 *   GET  /datasets/:id/incremental/removed                        → the list + per-row verdict
 *   POST /datasets/:id/incremental/restore  { source_key, reason } → the restore
 *
 * Why this panel exists: the restore endpoint has been there since doc/363, but its only client was
 * `curl`. An operator who noticed a document vanish had to find the `source_key` in RAGFlow and
 * hand-write a reason — and the row that tells them *what happened* (the ledger's `tombstone`) is
 * not on any screen. The removal closed loop was complete on the server and invisible to the
 * person it was built for.
 *
 * Five rules, each with a test in RemovedSourcePanel.test.tsx:
 *
 *   a. **The verdict is the server's.** Whether a row gets a button comes from `can_restore`, and
 *      "why not" comes from `restore_refusal` / `restore_detail`. Comparing `state === "tombstone"`
 *      here would offer restores for rows the write endpoint refuses (no revision, or a revision
 *      that cannot go online) — a control whose only output is an error.
 *   b. **Totals are the dataset's and come first.** `removed / restorable / expired` describe the
 *      whole dataset, and `expired` is what answers "why is there no button on any of these".
 *   c. **Two repairs, two promises.** A `republish` button says it will publish revision N again
 *      (the publish gate runs again — restore is a publication decision, doc/363 §4); a `reenable`
 *      button says it will only switch the engine document back on. The label is the promise.
 *   d. **The reason is required and never rewritten** — trimmed 1–512 is the server's rule
 *      (`400/40090`); the form mirrors it so nobody learns it from a refused request, and refuses
 *      locally in the same two words.
 *   e. **The receipt is the server's.** It prints what the response says happened
 *      (`revision_restored`, `published_version`, and the ledger row as stored), and the list is
 *      re-read rather than patched: the restore changes the row's state, and a patched row is the
 *      console's guess at what the server wrote.
 */
import { useCallback, useEffect, useMemo, useState } from "react";
import { useCanAccess, useNotify, useRecordContext, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { CircleAlert, RefreshCw, RotateCcw } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import { announceDatasetMutation } from "@/lib/dataset-refresh";
import { useDatasetScope } from "./useDatasetScope";
import {
  RESTORE_REASON_MAX,
  removedSourceActionLabelKey,
  removedSourceRefusalLabelKey,
  removedSourceRevisionText,
  removedSourceStateLabelKey,
  restorable,
  restorableVersionText,
  restoreReasonProblem,
  restoreRefusalBranch,
  type RemovedSourceItem,
  type RemovedSourceList,
  type RemovedSourceRestoreBranch,
  type RemovedSourceRestoreEcho,
} from "./removed-source-types";

const formatTime = (value: string | null | undefined): string => {
  if (!value) return "-";
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? "-" : parsed.toLocaleString();
};

/**
 * The form: one sentence and one click, because a restore is an audited publication decision and
 * the audit row needs the reason the person made it. No declaration to choose from (unlike the
 * publish-attempt release): the server already knows what it will do — the row says `republish` or
 * `reenable` — and asking the operator to restate it would be a question with one right answer.
 */
const RemovedSourceRestoreForm = ({
  datasetId,
  scopePath,
  item,
  onRestored,
  onCancel,
}: {
  /** The panel's dataset: threaded as a prop so the form cannot post to someone else's list. */
  datasetId: string;
  scopePath: (path: string) => string;
  item: RemovedSourceItem;
  onRestored: (result: RemovedSourceRestoreEcho) => void;
  onCancel: () => void;
}) => {
  const t = useTranslate();
  const notify = useNotify();
  const [reason, setReason] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [refusal, setRefusal] = useState<{ branch: RemovedSourceRestoreBranch; sentence: string } | null>(null);

  const problem = restoreReasonProblem(reason);
  // A row without a source key cannot be addressed at all (the route answers 400/40295), so the
  // form offers nothing rather than sending a request it knows is unaddressable.
  const addressable = Boolean(item.source_key) && datasetId !== "";
  const disabled = problem !== "" || submitting || !addressable;
  const reasonId = `removed-source-restore-reason-${item.source_key ?? "row"}`;

  const submit = async () => {
    if (disabled) return;
    setSubmitting(true);
    setRefusal(null);
    try {
      const result = await unwrap(
        api.post<ApiEnvelope<RemovedSourceRestoreEcho>>(
          scopePath(`/datasets/${encodeURIComponent(datasetId)}/incremental/restore`),
          { source_key: item.source_key, reason: reason.trim() },
        ),
      );
      onRestored(result);
    } catch (error) {
      const branch = error instanceof ApiError ? restoreRefusalBranch(error.code) : "";
      const sentence = error instanceof ApiError ? error.displayMessage : t("datasets.removed_source_restore_failed");
      setRefusal({ branch, sentence });
      notify(sentence, { type: "error" });
    } finally {
      setSubmitting(false);
    }
  };
  return (
    <div className="mt-2 space-y-2 border-t pt-2" data-testid="removed-source-restore-form">
      <p className="text-xs text-muted-foreground" data-testid="removed-source-restore-explain">
        {t(`datasets.removed_source_action_explain_${(item.restore_action ?? "").trim() || "unknown"}`, {
          version: restorableVersionText(item) || "-",
        })}
      </p>
      <label className="text-xs text-muted-foreground" htmlFor={reasonId}>
        {t("datasets.removed_source_restore_reason")}
      </label>
      <Textarea
        id={reasonId}
        rows={2}
        className="text-xs"
        value={reason}
        placeholder={t("datasets.removed_source_restore_reason_placeholder")}
        onChange={(event) => setReason(event.target.value)}
        data-testid="removed-source-restore-reason"
      />
      <div className="text-xs text-muted-foreground" data-testid="removed-source-restore-reason-hint">
        {t("datasets.removed_source_restore_reason_hint", { max: RESTORE_REASON_MAX })}
      </div>
      {problem === "reason_too_long" && (
        <div className="text-xs text-destructive" data-testid="removed-source-restore-reason-problem">
          {t("datasets.removed_source_restore_reason_too_long", { max: RESTORE_REASON_MAX })}
        </div>
      )}
      {refusal && (
        <div
          className="space-y-1 text-xs text-destructive"
          data-testid="removed-source-restore-refusal"
          data-branch={refusal.branch}
        >
          {refusal.branch !== "" && (
            <div data-testid="removed-source-restore-refusal-branch">
              {t(`datasets.removed_source_restore_refused_${refusal.branch}`)}
            </div>
          )}
          {/* The server's sentence, verbatim: it names the door that does exist. */}
          <div data-testid="removed-source-restore-refusal-sentence">{refusal.sentence}</div>
        </div>
      )}
      <div className="flex flex-wrap items-center gap-2">
        <Button
          type="button"
          size="sm"
          disabled={disabled}
          onClick={() => void submit()}
          data-testid="removed-source-restore-submit"
        >
          {submitting ? t("datasets.removed_source_restore_submitting") : t("datasets.removed_source_restore_submit")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          disabled={submitting}
          onClick={onCancel}
          data-testid="removed-source-restore-cancel"
        >
          {t("datasets.removed_source_restore_cancel")}
        </Button>
      </div>
    </div>
  );
};

/**
 * What the restore actually wrote. Three sentences because the payload distinguishes three
 * outcomes, and they mean different things to the person reading:
 *
 *   - `revision_restored` → a superseded revision went through the publish gate again and is now
 *     serving (`published_version` names it);
 *   - `published_version == 0` without `revision_restored` → only the engine switch was repaired,
 *     because a previous attempt had already published and then failed (doc/363 §4 write order);
 *   - anything else → print the ledger row as stored, since the server's own words are the only
 *     claim this console is entitled to make.
 */
export const RemovedSourceRestoreReceipt = ({
  result,
  onDismiss,
}: {
  result: RemovedSourceRestoreEcho;
  onDismiss: () => void;
}) => {
  const t = useTranslate();
  const republished = result.revision_restored === true;
  const version = result.published_version ?? 0;
  const state = (result.ledger?.state ?? "").trim();
  return (
    <div
      className="rounded-md border border-dashed p-2 text-xs"
      data-testid="removed-source-restore-receipt"
      data-republished={String(republished)}
    >
      <div className="font-medium">{t("datasets.removed_source_restore_receipt_title")}</div>
      <div data-testid="removed-source-restore-receipt-outcome">
        {republished
          ? t("datasets.removed_source_restore_receipt_republished", { version })
          : t("datasets.removed_source_restore_receipt_reenabled")}
      </div>
      {state !== "" && (
        <div className="text-muted-foreground" data-testid="removed-source-restore-receipt-state">
          {t("datasets.removed_source_restore_receipt_state", {
            state: t(removedSourceStateLabelKey(state), { _: state }),
            time: formatTime(result.ledger?.last_seen_at ?? undefined),
          })}
        </div>
      )}
      <Button
        type="button"
        size="sm"
        variant="ghost"
        onClick={onDismiss}
        data-testid="removed-source-restore-receipt-dismiss"
      >
        {t("datasets.removed_source_restore_receipt_dismiss")}
      </Button>
    </div>
  );
};

const RemovedSourceRow = ({
  datasetId,
  scopePath,
  item,
  mayRestore,
  onRestored,
}: {
  datasetId: string;
  scopePath: (path: string) => string;
  item: RemovedSourceItem;
  /** `execute` on `document` — the restore route's own gate. */
  mayRestore: boolean;
  onRestored: (result: RemovedSourceRestoreEcho) => void;
}) => {
  const t = useTranslate();
  const canRestore = restorable(item);
  const action = (item.restore_action ?? "").trim();
  const revision = removedSourceRevisionText(item);
  const restorableRev = restorableVersionText(item);
  const state = (item.state ?? "").trim();
  const [formOpen, setFormOpen] = useState(false);
  // a + g: both gates. Holding one of them is not a reason to render a control.
  const canRestoreHere = canRestore && mayRestore;
  const refusalLabelKey = removedSourceRefusalLabelKey(item.restore_refusal);
  return (
    <div
      className="rounded-md border p-2 text-xs"
      data-testid="removed-source-row"
      data-state={state}
      data-can-restore={String(canRestore)}
    >
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium" data-testid="removed-source-name">
          {item.name || t("datasets.removed_source_name_missing")}
        </span>
        <span className="font-mono text-muted-foreground" data-testid="removed-source-key">
          {item.source_key || "-"}
        </span>
        <Badge variant="outline" data-testid="removed-source-state" data-state={state}>
          {t(removedSourceStateLabelKey(state), { _: state })}
        </Badge>
        <span className="text-muted-foreground" data-testid="removed-source-revision">
          {revision || t("datasets.removed_source_revision_missing")}
        </span>
        <span className="text-muted-foreground" data-testid="removed-source-tombstoned-at">
          {t("datasets.removed_source_tombstoned_at", { time: formatTime(item.tombstoned_at) })}
        </span>
        <span className="text-muted-foreground" data-testid="removed-source-purge-after">
          {t("datasets.removed_source_purge_after", { time: formatTime(item.purge_after_at) })}
        </span>
      </div>
      {canRestore ? (
        <div className="mt-1 text-muted-foreground" data-testid="removed-source-action">
          {t("datasets.removed_source_action", {
            action: t(removedSourceActionLabelKey(action), { _: action }),
            version: restorableRev || "-",
          })}
        </div>
      ) : (
        <div className="mt-1 space-y-1 text-muted-foreground" data-testid="removed-source-refusal">
          {refusalLabelKey !== "" && (
            <div data-testid="removed-source-refusal-word">{t(refusalLabelKey)}</div>
          )}
          {/* The server's sentence: the word is a closed set, the sentence is the explanation. */}
          {item.restore_detail && (
            <div data-testid="removed-source-refusal-detail">{item.restore_detail}</div>
          )}
        </div>
      )}
      {canRestoreHere && !formOpen && (
        <div className="mt-1">
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={() => setFormOpen(true)}
            data-testid="removed-source-restore-open"
          >
            <RotateCcw className="size-3" aria-hidden />
            {t("datasets.removed_source_restore")}
          </Button>
        </div>
      )}
      {canRestoreHere && formOpen && (
        <RemovedSourceRestoreForm
          datasetId={datasetId}
          scopePath={scopePath}
          item={item}
          onRestored={onRestored}
          onCancel={() => setFormOpen(false)}
        />
      )}
    </div>
  );
};

/**
 * `datasetId` comes from the record context, like the two publish panels: the endpoint is already
 * scoped, and a module-level "current dataset" would make two panels on one page write to whichever
 * rendered last.
 */
export const RemovedSourcePanel = () => {
  const record = useRecordContext<{ id?: string; tenant_id?: string }>();
  const datasetId = record?.id;
  const { scopePath, ready } = useDatasetScope(record);
  const t = useTranslate();
  const notify = useNotify();
  // The restore route is `execute` on `document` (internal/router/access.go); asking the same
  // question here is what keeps the control and the endpoint from disagreeing. The three answers
  // stay three: `true` grants, `false` denies, "still asking" renders nothing, and a failed lookup
  // is *unknown* rather than a denial — telling an operator they lack a permission they may well
  // have is a lie with consequences.
  const { canAccess, isPending, error: accessError } = useCanAccess({ resource: "document", action: "execute" });
  const permission: "granted" | "denied" | "pending" | "unknown" =
    canAccess === true ? "granted" : accessError ? "unknown" : isPending ? "pending" : "denied";
  const mayRestore = permission === "granted";

  const [list, setList] = useState<RemovedSourceList | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);
  const [reloadTick, setReloadTick] = useState(0);
  // The receipt outlives the row it came from: a restored row leaves the removed list on the very
  // next read (its state is `active` again), so a receipt rendered inside the row would vanish
  // along with it, taking the sentence about what happened to the revision with it.
  const [receipt, setReceipt] = useState<RemovedSourceRestoreEcho | null>(null);

  const load = useCallback(async () => {
    if (!datasetId || !ready) return;
    setLoading(true);
    setFailed(false);
    try {
      const next = await unwrap(
        api.get<ApiEnvelope<RemovedSourceList>>(
          scopePath(`/datasets/${encodeURIComponent(datasetId)}/incremental/removed`),
        ),
      );
      setList(next);
    } catch (error) {
      setFailed(true);
      setList(null);
      notify(error instanceof ApiError ? error.displayMessage : t("datasets.removed_source_load_failed"), {
        type: "error",
      });
    } finally {
      setLoading(false);
    }
  }, [datasetId, notify, ready, scopePath, t]);

  useEffect(() => {
    void load();
  }, [load, reloadTick]);

  const items = useMemo(() => list?.items ?? [], [list]);
  const totals = list?.totals ?? { removed: 0, restorable: 0, expired: 0 };

  const header = (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div className="flex items-center gap-2">
        <CircleAlert className="size-4" aria-hidden />
        <span className="font-medium">{t("datasets.removed_source_title")}</span>
        <span className="text-xs text-muted-foreground">{t("datasets.removed_source_subtitle")}</span>
      </div>
      <button
        type="button"
        className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
        onClick={() => setReloadTick((tick) => tick + 1)}
        aria-label={t("datasets.removed_source_refresh")}
        data-testid="removed-source-refresh"
      >
        <RefreshCw className="size-3" aria-hidden />
        {t("datasets.removed_source_refresh")}
      </button>
    </div>
  );

  if (loading && !list) {
    return (
      <Card data-testid="removed-source-panel">
        <CardHeader>{header}</CardHeader>
        <CardContent>
          <Skeleton className="h-16 w-full" data-testid="removed-source-loading" />
        </CardContent>
      </Card>
    );
  }

  if (failed) {
    return (
      <Card data-testid="removed-source-panel">
        <CardHeader>{header}</CardHeader>
        <CardContent>
          <div className="text-xs text-destructive" data-testid="removed-source-error">
            {t("datasets.removed_source_load_failed")}
          </div>
        </CardContent>
      </Card>
    );
  }

  return (
    <Card data-testid="removed-source-panel">
      <CardHeader>{header}</CardHeader>
      <CardContent className="space-y-2">
        {/* b: the counts describe the dataset, not this page, and they are printed first. */}
        <div className="flex flex-wrap items-center gap-3 text-xs text-muted-foreground" data-testid="removed-source-totals">
          <span data-testid="removed-source-totals-removed">
            {t("datasets.removed_source_totals_removed", { count: totals.removed })}
          </span>
          <span data-testid="removed-source-totals-restorable">
            {t("datasets.removed_source_totals_restorable", { count: totals.restorable })}
          </span>
          <span data-testid="removed-source-totals-expired">
            {t("datasets.removed_source_totals_expired", { count: totals.expired })}
          </span>
        </div>
        {receipt && <RemovedSourceRestoreReceipt result={receipt} onDismiss={() => setReceipt(null)} />}
        {permission !== "granted" && permission !== "pending" && totals.restorable > 0 && (
          <div
            className="flex items-start gap-1 text-xs text-muted-foreground"
            data-testid="removed-source-restore-permission"
            data-permission={permission}
          >
            <CircleAlert className="mt-0.5 size-3 shrink-0" aria-hidden />
            <span>
              {permission === "denied"
                ? t("datasets.removed_source_restore_needs_permission", { count: totals.restorable })
                : t("datasets.removed_source_restore_permission_unknown")}
            </span>
          </div>
        )}
        {items.length === 0 && (
          <div className="text-xs text-muted-foreground" data-testid="removed-source-empty">
            {t("datasets.removed_source_empty")}
          </div>
        )}
        {items.map((item) => (
          <RemovedSourceRow
            key={item.source_key || `${item.name}-${item.tombstoned_at}`}
            datasetId={datasetId ?? ""}
            scopePath={scopePath}
            item={item}
            mayRestore={mayRestore}
            onRestored={(result) => {
              setReceipt(result);
              // e: re-read instead of patching. The restore rewrites the ledger row, and a patched
              // row would be this console's guess at what the server stored.
              setReloadTick((tick) => tick + 1);
              // ...and say so out loud. This panel is not the only reader of the facts a restore
              // moves: the freshness panel below it recomputes coverage from the same ledger rows,
              // and the governance panel re-reads the identity that just walked back to `active`.
              // Without this line all three panels are individually true and jointly contradictory
              // (doc/375). The panel does not subscribe to its own announcement — it re-reads through
              // `reloadTick`, and a second subscription would send the same request twice.
              announceDatasetMutation("restore");
            }}
          />
        ))}
      </CardContent>
    </Card>
  );
};
