/**
 * PublishAttemptPanel – the evidence page of a stuck publish (D2 read side, doc/366).
 *
 * Reads one endpoint and writes nothing:
 *   GET /datasets/:id/publish-attempts?state=…&resolvable=…&page=…&page_size=…
 *
 * Why this panel exists: `50331` and the D2 slice gave the publish path a dead end with a
 * deliberately narrow exit — a row that stopped at `manual_review`, spent its retry budget, or
 * holds `compensation_required` is the *only* thing that keeps the document's partial unique
 * index occupied, and before this panel the only way to see one was `curl`. The publish queue
 * next door reads *staged revisions*, which is the other question: a revision can be perfectly
 * publishable while an old attempt still holds the slot for its document.
 *
 * Five rules, each with a test in PublishAttemptPanel.test.tsx:
 *
 *   a. the badge is `provable_phase`, never `engine_phase`. The first is what the row proves on
 *      its own (`model.VersionPublishEnginePhase`); the second is what the writer claimed at the
 *      time. When they disagree the row prints the claim *as a claim* — the disagreement is
 *      evidence, and putting the claim in the badge would let a crashed `preparing` row read as
 *      "the engine already has it".
 *   b. the waiting badge and the refusal sentence come from `can_resolve` / `resolve_refusal`,
 *      never from `state === "manual_review"`. The service owns that derivation; a console that
 *      re-derived it would agree until the releasable set grows, and the symptom is a button that
 *      answers 409/41196.
 *   c. the three buckets are printed as the *dataset's*, and the page range is printed without a
 *      denominator when a filter is on. `totals` is computed before the filter, so under a
 *      filter `totals.open` is not the number of rows being paged through.
 *   d. the buckets are checked (`resolvable + blocked + reconciling == open`) and a broken sum is
 *      reported, never repaired: it means the counters and the rows were read at different
 *      moments.
 *   e. `rev 0` is not a revision. An attempt that points at a deleted revision says so; printing
 *      `rev 0` would name a revision that never existed.
 *   f. the release control needs **two** gates: the row must be waiting for a human
 *      (`can_resolve`, the service's reading) *and* this operator must be allowed to release it
 *      (`execute` on `logical-document`, the route's own gate). One gate alone produces the two
 *      opposite bugs — a button that answers 409/41196, and a truth nobody can act on. When the
 *      permission is settled *against* the operator and the dataset still has waiting rows, the
 *      panel says so in one sentence: rows that are visible and not actionable are a message, not
 *      a silence. While the permission answer is pending there is no control and no sentence —
 *      a banner that appears and then disappears teaches the operator to distrust the screen.
 *   g. after a release the panel **re-reads** and shows the server's receipt. It does not patch
 *      the row: a released attempt becomes `committed` or `compensated` (both leave the open
 *      index) *and* the revision, the previous revision and the old engine document change with
 *      it. Guessing which of those happened is exactly what the response is for.
 *   h. a successful release is the only thing here that is a *mutation of the page's facts*, and
 *      it announces exactly that: `publish_settled` moves `publication` and nothing else. The
 *      publish queue two panels up reads tiers/`blocked` rows from the same tables, so a settled
 *      attempt that nobody announced leaves it printing a row this operator just closed
 *      (doc/375). A refusal is not a mutation — `41197` changed nothing on the server, and
 *      `41196` only means *our list* is stale (the row left the waiting set at some earlier
 *      moment), so neither may move another panel's reading.
 */
import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useNotify, useRecordContext, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { CircleAlert, RefreshCw } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import { announceDatasetMutation } from "@/lib/dataset-refresh";
import { useDatasetScope } from "./useDatasetScope";
import {
  PUBLISH_ATTEMPT_RESOLVABLE_FILTERS,
  PUBLISH_ATTEMPT_STATES,
  attemptBucketsConsistent,
  attemptPreviousRevisionText,
  attemptRevisionText,
  attemptIntentKind,
  attemptStateLabelKey,
  provablePhase,
  provablePhaseLabelKey,
  recordedPhaseDiffers,
  resolutionLabelKey,
  resolvable,
  type PublishAttemptItem,
  type PublishAttemptList,
  type PublishAttemptResolutionEcho,
  type PublishAttemptResolvableFilter,
  type PublishAttemptState,
} from "./publish-attempt-types";
import { PublishAttemptReleaseForm, PublishAttemptReleaseReceipt } from "./PublishAttemptReleaseForm";

/**
 * Boundary of one read: `ListDatasetPublishAttempts` caps `page_size` at 200 and defaults to 20.
 * 50 is the page the panel opens on, and the sizes offered are values the backend accepts as-is —
 * nothing here offers a number it would silently clamp.
 */
const PAGE_SIZE_DEFAULT = 50;
const PAGE_SIZES = [20, 50, 100, 200] as const;

const formatTime = (value: string | undefined): string => {
  if (!value) return "-";
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? "-" : parsed.toLocaleString();
};

/**
 * The badge answers "what can this row prove", and `unknown` is styled apart from both other
 * words on purpose: it is not "nothing was written" (that is `not_applied`) and not a failure —
 * it is the row admitting it cannot say, which is exactly when a human has to go look.
 */
const ProvablePhaseBadge = ({ item }: { item: PublishAttemptItem }) => {
  const t = useTranslate();
  const phase = provablePhase(item.provable_phase);
  return (
    <Badge
      variant={phase === "applied" ? "secondary" : phase === "not_applied" ? "outline" : "destructive"}
      data-testid="publish-attempt-provable"
      data-phase={phase}
    >
      {t(provablePhaseLabelKey(item.provable_phase), { _: phase })}
    </Badge>
  );
};

const AttemptRow = ({
  item,
  mayRelease,
  onReleased,
  onStaleList,
  scopePath,
}: {
  item: PublishAttemptItem;
  /** `execute` on `logical-document` — the release route's own gate. */
  mayRelease: boolean;
  onReleased: (result: PublishAttemptResolutionEcho) => void;
  onStaleList: () => void;
  scopePath: (path: string) => string;
}) => {
  const t = useTranslate();
  const revision = attemptRevisionText(item);
  const previous = attemptPreviousRevisionText(item);
  const waiting = resolvable(item);
  const state = (item.state ?? "").trim();
  // f: both gates. Holding one of them is not a reason to render a control.
  const canReleaseHere = waiting && mayRelease;
  const [releaseOpen, setReleaseOpen] = useState(false);
  // N-02: a blocked intent is one action waiting for a decision, so the row says *which* action.
  // A rollback also carries the citation reading its requester confirmed — removing a revision
  // that saved answers still quote is the kind of decision an approver should see, not infer.
  const intentKind = attemptIntentKind(item);
  return (
    <div
      className="rounded-md border p-2 text-xs"
      data-testid="publish-attempt-row"
      data-state={state}
      data-can-resolve={String(waiting)}
    >
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium" data-testid="publish-attempt-document">
          {item.document_name || t("datasets.publish_attempt_document_missing")}
        </span>
        <span className="text-muted-foreground" data-testid="publish-attempt-revision">
          {revision || t("datasets.publish_attempt_revision_missing")}
        </span>
        {previous && (
          <span className="text-muted-foreground" data-testid="publish-attempt-previous">
            {t("datasets.publish_attempt_previous_revision", { version: previous })}
          </span>
        )}
        <Badge variant="outline" data-testid="publish-attempt-state" data-state={state}>
          {state ? t(attemptStateLabelKey(state), { _: state }) : t("datasets.publish_attempt_state_missing")}
        </Badge>
        {intentKind !== "publish" && (
          <Badge variant="outline" data-testid="publish-attempt-kind" data-kind={intentKind}>
            {t(`datasets.publish_attempt_kind_${intentKind}`, { _: intentKind })}
          </Badge>
        )}
        <ProvablePhaseBadge item={item} />
        <Badge
          variant={waiting ? "destructive" : "secondary"}
          data-testid="publish-attempt-resolvable"
          data-can-resolve={String(waiting)}
        >
          {waiting ? t("datasets.publish_attempt_waiting") : t("datasets.publish_attempt_not_waiting")}
        </Badge>
        {(item.attempts ?? 0) > 0 && (
          <span className="text-muted-foreground" data-testid="publish-attempt-attempts">
            {t("datasets.publish_attempt_attempts", { count: item.attempts })}
          </span>
        )}
        {item.requested_by && (
          <span className="text-muted-foreground" data-testid="publish-attempt-requested-by">
            {t("datasets.publish_attempt_requested_by", { user: item.requested_by })}
          </span>
        )}
        <span className="text-muted-foreground" data-testid="publish-attempt-updated-at">
          {t("datasets.publish_attempt_updated_at", { time: formatTime(item.updated_at) })}
        </span>
      </div>
      {recordedPhaseDiffers(item) && (
        <div className="mt-1 text-muted-foreground" data-testid="publish-attempt-recorded-phase">
          {t("datasets.publish_attempt_engine_phase_recorded", { phase: item.engine_phase })}
        </div>
      )}
      {waiting ? (
        <div className="mt-1 text-muted-foreground" data-testid="publish-attempt-waiting-hint">
          {t("datasets.publish_attempt_waiting_hint")}
        </div>
      ) : (
        item.resolve_refusal && (
          <div className="mt-1 text-muted-foreground" data-testid="publish-attempt-refusal">
            {item.resolve_refusal}
          </div>
        )
      )}
      {intentKind === "rollback" && (
        <div
          className="mt-1 text-muted-foreground"
          data-testid="publish-attempt-rollback-citations"
          data-acknowledged={String(item.citations_acknowledged === true)}
        >
          {(item.citations ?? 0) > 0
            ? t("datasets.publish_attempt_rollback_citations", { count: item.citations })
            : t("datasets.publish_attempt_rollback_no_citations")}
          {(item.citations ?? 0) > 0 &&
            (item.citations_acknowledged === true
              ? t("datasets.publish_attempt_rollback_acknowledged")
              : t("datasets.publish_attempt_rollback_unacknowledged"))}
        </div>
      )}
      {item.last_error && (
        <div className="mt-1 text-destructive" data-testid="publish-attempt-last-error">
          {t("datasets.publish_attempt_last_error", { error: item.last_error })}
        </div>
      )}
      {canReleaseHere && !releaseOpen && (
        <div className="mt-1">
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={() => setReleaseOpen(true)}
            data-testid="publish-attempt-release-open"
          >
            {t("datasets.publish_attempt_release")}
          </Button>
        </div>
      )}
      {canReleaseHere && releaseOpen && (
        <PublishAttemptReleaseForm
          item={item}
          onReleased={onReleased}
          onStaleList={onStaleList}
          onCancel={() => setReleaseOpen(false)}
          scopePath={scopePath}
        />
      )}
    </div>
  );
};

/**
 * `datasetId` comes from the record context, like the queue panel next door: the endpoint is
 * already scoped, and a module-level "current dataset" would make two panels on one page write to
 * whichever rendered last.
 */
export const PublishAttemptPanel = () => {
  const record = useRecordContext<{ id?: string; tenant_id?: string }>();
  const datasetId = record?.id;
  const { scopePath, ready } = useDatasetScope(record);
  const t = useTranslate();
  const notify = useNotify();
  // f: the release route is `execute` on `logical-document` (internal/router/access.go); asking
  // the same question here is what keeps the control and the endpoint from disagreeing. The
  // three answers stay three: `true` grants, `false` denies, "still asking" renders nothing, and
  // a failed lookup is *unknown* rather than a denial — telling an operator they lack a
  // permission they may well have is a lie with consequences.
  const { canAccess, isPending, error: accessError } = useCanAccess({ resource: "logical-document", action: "execute" });
  const permission: "granted" | "denied" | "pending" | "unknown" =
    canAccess === true ? "granted" : accessError ? "unknown" : isPending ? "pending" : "denied";
  const mayRelease = permission === "granted";

  const [state, setState] = useState<"" | PublishAttemptState>("");
  const [resolvableFilter, setResolvableFilter] = useState<PublishAttemptResolvableFilter>("");
  // Paging is server-side over a stable order (`updated_at ASC, id ASC`), so a page is a window
  // on a deterministic sequence. `page` is reset only by an action that *redefines* the queue
  // (state, waiting-on, page size) — a refresh keeps the operator where they were.
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState<number>(PAGE_SIZE_DEFAULT);
  const [list, setList] = useState<PublishAttemptList | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);
  const [reloadTick, setReloadTick] = useState(0);
  // g: the receipt outlives the row it came from — the released attempt leaves the open index on
  // the very next read, so a receipt rendered inside the row would disappear with it, taking the
  // sentence about what happened to the revision along with it.
  const [releaseReceipt, setReleaseReceipt] = useState<PublishAttemptResolutionEcho | null>(null);

  const load = useCallback(async () => {
    if (!datasetId || !ready) return;
    setLoading(true);
    setFailed(false);
    try {
      const next = await unwrap(
        api.get<ApiEnvelope<PublishAttemptList>>(
          scopePath(`/datasets/${encodeURIComponent(datasetId)}/publish-attempts`),
          {
            params: {
              page,
              page_size: pageSize,
              // Only words the service accepts travel: an absent filter means "every open row",
              // and sending `state=` / `resolvable=` empty would be a third spelling of that.
              ...(state ? { state } : {}),
              ...(resolvableFilter ? { resolvable: resolvableFilter } : {}),
            },
          },
        ),
      );
      setList(next);
    } catch (error) {
      setFailed(true);
      setList(null);
      notify(error instanceof ApiError ? error.displayMessage : t("datasets.publish_attempt_load_failed"), {
        type: "error",
      });
    } finally {
      setLoading(false);
    }
  }, [datasetId, notify, page, pageSize, ready, resolvableFilter, scopePath, state, t]);

  useEffect(() => {
    void load();
  }, [load, reloadTick]);

  const header = (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div className="flex items-center gap-2">
        <CircleAlert className="size-4" aria-hidden />
        <span className="font-medium">{t("datasets.publish_attempt_title")}</span>
        <span className="text-xs text-muted-foreground">{t("datasets.publish_attempt_subtitle")}</span>
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <label className="text-xs text-muted-foreground" htmlFor="publish-attempt-state-filter">
          {t("datasets.publish_attempt_filter_state")}
        </label>
        <select
          id="publish-attempt-state-filter"
          className="h-7 rounded-md border bg-background px-1 text-xs"
          value={state}
          onChange={(event) => {
            setState(event.target.value as "" | PublishAttemptState);
            setPage(1);
          }}
          data-testid="publish-attempt-state-filter"
        >
          <option value="">{t("datasets.publish_attempt_filter_state_all")}</option>
          {PUBLISH_ATTEMPT_STATES.map((value) => (
            <option key={value} value={value}>
              {t(attemptStateLabelKey(value), { _: value })}
            </option>
          ))}
        </select>
        <label className="text-xs text-muted-foreground" htmlFor="publish-attempt-resolvable-filter">
          {t("datasets.publish_attempt_filter_resolvable")}
        </label>
        <select
          id="publish-attempt-resolvable-filter"
          className="h-7 rounded-md border bg-background px-1 text-xs"
          value={resolvableFilter}
          onChange={(event) => {
            setResolvableFilter(event.target.value as PublishAttemptResolvableFilter);
            setPage(1);
          }}
          data-testid="publish-attempt-resolvable-filter"
        >
          {PUBLISH_ATTEMPT_RESOLVABLE_FILTERS.map((value) => (
            <option key={value || "all"} value={value}>
              {t(`datasets.publish_attempt_filter_resolvable_${value || "all"}`, { _: value })}
            </option>
          ))}
        </select>
        <button
          type="button"
          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
          onClick={() => setReloadTick((tick) => tick + 1)}
          aria-label={t("datasets.publish_attempt_refresh")}
          data-testid="publish-attempt-refresh"
        >
          <RefreshCw className="size-3" aria-hidden />
          {t("datasets.publish_attempt_refresh")}
        </button>
      </div>
    </div>
  );

  if (loading && !list) {
    return (
      <Card data-testid="publish-attempt-panel">
        <CardHeader>{header}</CardHeader>
        <CardContent>
          <Skeleton className="h-16 w-full" data-testid="publish-attempt-loading" />
        </CardContent>
      </Card>
    );
  }

  if (failed) {
    return (
      <Card data-testid="publish-attempt-panel">
        <CardHeader>{header}</CardHeader>
        <CardContent>
          <div className="text-xs text-destructive" data-testid="publish-attempt-error">
            {t("datasets.publish_attempt_load_failed")}
          </div>
        </CardContent>
      </Card>
    );
  }

  const items = list?.items ?? [];
  const totals = list?.totals ?? { open: 0, resolvable: 0, blocked: 0, reconciling: 0 };
  const consistent = attemptBucketsConsistent(totals);
  const filtered = state !== "" || resolvableFilter !== "";
  // Three sentences, because "nothing is stuck", "nothing matches your filter" and "this page is
  // past the end" are three different states of the world.
  const emptyKey = filtered ? "datasets.publish_attempt_empty_filtered" : "datasets.publish_attempt_empty_open";
  const firstRowOfPage = items.length === 0 ? 0 : (page - 1) * pageSize + 1;
  const lastRowOfPage = items.length === 0 ? 0 : firstRowOfPage + items.length - 1;
  // "There is a next page" is not answered by the server (it reports a page, not a page count).
  // A full page is the only evidence available, so the button follows exactly that evidence.
  const hasNextPage = items.length === pageSize;
  // Page 4 of a list that shrank to 3 pages must say so: an empty page rendered as "nothing
  // matches your filter" blames the filter for a stale offset.
  const pastTheEnd = items.length === 0 && page > 1;
  // The denominator exists only when there is no filter: under a filter the totals describe the
  // dataset, not the rows being paged through.
  const pageRangeText = filtered
    ? t("datasets.publish_attempt_page_range_filtered", { page, first: firstRowOfPage, last: lastRowOfPage })
    : t("datasets.publish_attempt_page_range", {
        page,
        first: firstRowOfPage,
        last: lastRowOfPage,
        open: totals.open,
      });

  return (
    <Card data-testid="publish-attempt-panel">
      <CardHeader>{header}</CardHeader>
      <CardContent className="space-y-2">
        {/* c/d: the buckets are the dataset's, the rows are this page's, and the sum is checked. */}
        <div className="flex flex-wrap items-center gap-3 text-xs text-muted-foreground" data-testid="publish-attempt-totals">
          <span data-testid="publish-attempt-totals-open">
            {t("datasets.publish_attempt_totals_open", { count: totals.open })}
          </span>
          <span data-testid="publish-attempt-totals-resolvable">
            {t("datasets.publish_attempt_totals_resolvable", { count: totals.resolvable })}
          </span>
          <span data-testid="publish-attempt-totals-blocked">
            {t("datasets.publish_attempt_totals_blocked", { count: totals.blocked })}
          </span>
          <span data-testid="publish-attempt-totals-reconciling">
            {t("datasets.publish_attempt_totals_reconciling", { count: totals.reconciling })}
          </span>
        </div>
        {releaseReceipt && (
          <PublishAttemptReleaseReceipt result={releaseReceipt} onDismiss={() => setReleaseReceipt(null)} />
        )}
        {permission !== "granted" && permission !== "pending" && totals.resolvable > 0 && (
          <div
            className="flex items-start gap-1 text-xs text-muted-foreground"
            data-testid="publish-attempt-release-permission"
            data-permission={permission}
          >
            <CircleAlert className="mt-0.5 size-3 shrink-0" aria-hidden />
            <span>
              {permission === "denied"
                ? t("datasets.publish_attempt_release_needs_permission", { count: totals.resolvable })
                : t("datasets.publish_attempt_release_permission_unknown")}
            </span>
          </div>
        )}
        {!consistent && (
          <div
            className="flex items-start gap-1 text-xs text-destructive"
            data-testid="publish-attempt-totals-inconsistent"
          >
            <CircleAlert className="mt-0.5 size-3 shrink-0" aria-hidden />
            <span>{t("datasets.publish_attempt_totals_inconsistent")}</span>
          </div>
        )}
        {items.length === 0 ? (
          <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground" data-testid="publish-attempt-empty">
            <span>{t(pastTheEnd ? "datasets.publish_attempt_page_past_end" : emptyKey)}</span>
            {pastTheEnd && (
              <button
                type="button"
                className="underline hover:text-foreground"
                onClick={() => setPage(1)}
                data-testid="publish-attempt-page-first"
              >
                {t("datasets.publish_attempt_page_first")}
              </button>
            )}
          </div>
        ) : (
          <div className="space-y-1" data-testid="publish-attempt-list">
            {items.map((item, index) => (
              <AttemptRow
                key={item.id ?? `${item.logical_document_id ?? "attempt"}-${index}`}
                item={item}
                mayRelease={mayRelease}
                scopePath={scopePath}
                onReleased={(result) => {
                  // The word the person just declared, in their language; `_` keeps an unknown
                  // word visible as itself instead of printing a raw translation key.
                  const word = (result.resolution ?? "").trim();
                  const resolution = t(resolutionLabelKey(word), { _: word });
                  setReleaseReceipt(result);
                  notify(t("datasets.publish_attempt_release_success", { resolution }), { type: "success" });
                  // g: one re-read, and the page stays where it is — the rows above this one keep
                  // their order, so the operator's place is still meaningful.
                  setReloadTick((tick) => tick + 1);
                  // h: and the rest of the page is now reading a page that moved. Settling a
                  // blocked attempt resolves a publish, so the queue above this panel must re-read
                  // `publication`; the source rows it was blocked on are unchanged, which is why
                  // this announces `publish_settled` and not `restore`. This panel does not
                  // subscribe to its own announcement — it re-reads through `reloadTick`.
                  announceDatasetMutation("publish_settled");
                }}
                onStaleList={() => setReloadTick((tick) => tick + 1)}
              />
            ))}
          </div>
        )}
        {(items.length > 0 || page > 1) && (
          <div
            className="flex flex-wrap items-center justify-between gap-2 border-t pt-2 text-xs text-muted-foreground"
            data-testid="publish-attempt-pager"
          >
            <span data-testid="publish-attempt-page-range">{pageRangeText}</span>
            <div className="flex flex-wrap items-center gap-2">
              <label className="text-xs text-muted-foreground" htmlFor="publish-attempt-page-size">
                {t("datasets.publish_attempt_page_size")}
              </label>
              <select
                id="publish-attempt-page-size"
                className="h-7 rounded-md border bg-background px-1 text-xs"
                value={pageSize}
                onChange={(event) => {
                  setPageSize(Number(event.target.value));
                  // A different page size makes page 3 a different set of rows.
                  setPage(1);
                }}
                data-testid="publish-attempt-page-size"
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
                data-testid="publish-attempt-prev"
              >
                {t("datasets.publish_attempt_prev")}
              </button>
              <button
                type="button"
                className="disabled:opacity-40"
                disabled={!hasNextPage}
                onClick={() => setPage((current) => current + 1)}
                data-testid="publish-attempt-next"
              >
                {t("datasets.publish_attempt_next")}
              </button>
            </div>
          </div>
        )}
      </CardContent>
    </Card>
  );
};
