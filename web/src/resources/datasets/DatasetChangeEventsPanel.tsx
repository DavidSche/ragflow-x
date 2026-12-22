/**
 * DatasetChangeEventsPanel – the operator surface of the change-event queue (doc/342, doc/306 P0b).
 *
 * Reads one endpoint and, for a dead letter, offers its two verdicts:
 *   GET  /datasets/:id/change-events?status=…&limit=…
 *   POST /datasets/:id/change-events/:event_id/requeue   { reason }
 *   POST /datasets/:id/change-events/:event_id/dismiss   { reason }
 *
 * Why this panel exists at all: doc/342 gave the queue a *hand* (the requeue endpoint) and a
 * *code* (46002), but the only way to use either was curl. A dead letter showed up in the
 * reconciliation report with a `last_error` sentence and no button next to it — the same shape
 * doc/339 §1 named for the freshness surface ("the backend was green and the product was 0").
 *
 * Six rules, each with a test in DatasetChangeEventsPanel.test.tsx:
 *
 *   a. each button comes from its own field (`can_requeue`, `can_dismiss`), never from `status`.
 *      The backend owns the definitions (`model.ChangeEvent.CanBeRequeued` / `CanBeDismissed`);
 *      a console that re-derived them would agree with the server until the day it silently
 *      stops agreeing, and the symptom is a button that answers 409/46002 (or 46003).
 *   b. the reason box is not a confirm dialog. "重投？[确定][取消]" would satisfy the API (`reason`
 *      is required) by sending nothing worth reading. The audit row needs the sentence a person
 *      knows and the Worker did not; so the control is a text field, and submit stays disabled
 *      until it has one.
 *   c. after a successful verdict the row is replaced **from the POST response**, and nothing is
 *      re-read. That 200-with-row (instead of 204) was a deliberate backend decision; a panel
 *      that refetches anyway would leave the operator looking at the pre-requeue row for the
 *      length of one request — exactly the window the response was meant to close.
 *   d. 46002 and 46003 are the exceptions, and they *are* re-reads: the event moved while this
 *      request was in flight, so the row we hold is stale by definition. The server's own
 *      sentence says 「刷新后查看当前状态」; the panel therefore refreshes.
 *   e. the button's gate is the route's gate (`execute` on `document`, internal/router/access.go).
 *      While the permission answer is pending there is no button — a control that appears and
 *      then disappears, or one that 403s, teaches the operator to distrust the screen.
 *   f. empty, failed and "all quiet" are three different sentences. `truncated` is printed, and
 *      `ledger_revision: null` is 「未关联」 rather than `rev 0` (a nil association is a delete of
 *      a never-uploaded key or a pre-migration-196 row — not a revision that exists).
 *
 * Deliberately absent: bulk verdicts (every verdict owes its own sentence; a bulk one would have
 * to invent one sentence for N unrelated causes), a *delete* (doc/342 §3 said a dead letter is
 * buried by a decision that did not exist yet — T28 built that decision as a terminal verdict,
 * `failed → ignored`, not as a row disappearing, because the row is the evidence of what the
 * source said), and any timer that retries on its own (that is the Worker's job, and it already
 * did it five times).
 */
import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useNotify, useRecordContext, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { CircleAlert, ListChecks, RefreshCw } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import { useDatasetScope } from "./useDatasetScope";
import {
  CHANGE_EVENT_OPEN_FILTER,
  CHANGE_EVENT_STATUSES,
  type ChangeEventListing,
  type ChangeEventSummary,
  changeEventIgnoredReasonLabelKey,
  changeEventOpLabelKey,
  changeEventStatusLabelKey,
  changeEventStatusTone,
  dismissable,
  ledgerRevisionText,
  requeueable,
} from "./change-event-types";

/** Boundary of one read, mirroring the backend's own ceiling (`changeEventListingLimit`). */
const PAGE_LIMIT = 50;

/** The filter values the dropdown offers: the unfinished queue first, then each status. */
const FILTER_VALUES = [CHANGE_EVENT_OPEN_FILTER, ...CHANGE_EVENT_STATUSES] as const;

const formatTime = (value: string): string => {
  if (!value) return "-";
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? "-" : parsed.toLocaleString();
};

const StatusBadge = ({ status }: { status: string }) => {
  const t = useTranslate();
  const tone = changeEventStatusTone(status);
  return (
    <Badge variant={tone.variant} data-status={status} data-needs-person={tone.needsPerson}>
      {t(changeEventStatusLabelKey(status), { _: status })}
    </Badge>
  );
};

/**
 * The two verdicts on one dead letter, as data.
 *
 * They are one component below because they are one interaction — a sentence, a submit, a
 * refusal that means "the row moved" — and two hand-written copies would drift in exactly the
 * places that matter (the disabled-until-a-reason rule, the refusal handling). What differs is
 * this table and nothing else, so a third verdict would be a row here rather than a third form.
 *
 * `refusedCode` is per verdict on purpose: 46002 and 46003 are two different sentences in
 * `src/lib/errors.ts`, because the two buttons sit side by side and a shared code would tell the
 * operator their press was the other press.
 */
const VERDICT_SPEC = {
  requeue: {
    path: "requeue",
    refusedCode: 46002,
    buttonKey: "datasets.change_events_requeue",
    submitKey: "datasets.change_events_requeue_submit",
    cancelKey: "datasets.change_events_requeue_cancel",
    successKey: "datasets.change_events_requeued",
    failureKey: "datasets.change_events_requeue_failed",
    reasonLabelKey: "datasets.change_events_reason_label",
    reasonPlaceholderKey: "datasets.change_events_reason_placeholder",
    hintKey: "datasets.change_events_reason_hint",
  },
  dismiss: {
    path: "dismiss",
    refusedCode: 46003,
    buttonKey: "datasets.change_events_dismiss",
    submitKey: "datasets.change_events_dismiss_submit",
    cancelKey: "datasets.change_events_dismiss_cancel",
    successKey: "datasets.change_events_dismissed",
    failureKey: "datasets.change_events_dismiss_failed",
    reasonLabelKey: "datasets.change_events_dismiss_reason_label",
    reasonPlaceholderKey: "datasets.change_events_dismiss_reason_placeholder",
    hintKey: "datasets.change_events_dismiss_hint",
  },
} as const;

type Verdict = keyof typeof VERDICT_SPEC;

const VerdictForm = ({
  verdict,
  datasetId,
  scopePath,
  item,
  onDone,
  onRefused,
  onCancel,
}: {
  verdict: Verdict;
  datasetId: string;
  scopePath: (path: string) => string;
  item: ChangeEventSummary;
  onDone: (updated: ChangeEventSummary) => void;
  onRefused: () => void;
  onCancel: () => void;
}) => {
  const spec = VERDICT_SPEC[verdict];
  const t = useTranslate();
  const notify = useNotify();
  const [reason, setReason] = useState("");
  const [submitting, setSubmitting] = useState(false);
  // Every testid of one verdict shares one prefix, so the live probe that certifies this panel
  // finds the whole interaction under one name. `-reason` is part of the family deliberately: it
  // was once `change-events-reason`, and a probe spent its whole timeout waiting for a testid
  // nothing rendered while the box was on screen.
  const testId = `change-events-${verdict}`;

  const submit = async () => {
    const trimmed = reason.trim();
    // The server refuses an empty reason too (400/40000). This check is not a duplicate of that
    // rule, it is the reason the rule is never exercised from here: a form that lets you send a
    // request it already knows is invalid teaches the operator the refusal by round trip.
    if (!trimmed || submitting) return;
    setSubmitting(true);
    try {
      const updated = await unwrap(
        api.post<ApiEnvelope<ChangeEventSummary>>(
          scopePath(`/datasets/${encodeURIComponent(datasetId)}/change-events/${encodeURIComponent(item.id)}/${spec.path}`),
          { reason: trimmed },
        ),
      );
      notify(t(spec.successKey), { type: "success" });
      onDone(updated);
    } catch (error) {
      // 46002/46003 mean "it is no longer failed" — the row on screen is now wrong, and the
      // mapped sentence tells the operator to refresh. Refreshing for them is the helpful answer.
      if (error instanceof ApiError && error.code === spec.refusedCode) {
        notify(error.displayMessage, { type: "error" });
        onRefused();
        return;
      }
      notify(error instanceof ApiError ? error.displayMessage : t(spec.failureKey), { type: "error" });
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="mt-1 space-y-1" data-testid={`${testId}-form`}>
      <label className="text-xs text-muted-foreground" htmlFor={`${testId}-reason-${item.id}`}>
        {t(spec.reasonLabelKey)}
      </label>
      <Textarea
        id={`${testId}-reason-${item.id}`}
        value={reason}
        rows={2}
        className="text-xs"
        placeholder={t(spec.reasonPlaceholderKey)}
        onChange={(event) => setReason(event.target.value)}
        data-testid={`${testId}-reason`}
      />
      <div className="flex items-center gap-2">
        <Button
          type="button"
          size="sm"
          disabled={!reason.trim() || submitting}
          onClick={() => void submit()}
          data-testid={`${testId}-submit`}
        >
          {t(spec.submitKey)}
        </Button>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          onClick={onCancel}
          data-testid={`${testId}-cancel`}
        >
          {t(spec.cancelKey)}
        </Button>
        <span className="text-xs text-muted-foreground">{t(spec.hintKey)}</span>
      </div>
    </div>
  );
};

/**
 * `datasetId` travels as a prop rather than being read from the row: a row carries no tenant or
 * dataset id (the endpoint is already scoped), and a module-level "current dataset" would make
 * two panels on one page write to whichever rendered last.
 */
const EventRow = ({
  datasetId,
  scopePath,
  item,
  canAct,
  onUpdated,
  onRefused,
}: {
  datasetId: string;
  scopePath: (path: string) => string;
  item: ChangeEventSummary;
  canAct: boolean;
  onUpdated: (updated: ChangeEventSummary) => void;
  onRefused: () => void;
}) => {
  const t = useTranslate();
  // One box at a time: the two verdicts are opposite answers to the same question, and two open
  // reason fields would invite one sentence submitted twice.
  const [open, setOpen] = useState<Verdict | null>(null);
  const revision = ledgerRevisionText(item);
  return (
    <div className="rounded-md border p-2 text-xs" data-testid="change-events-row" data-status={item.status}>
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium" data-testid="change-events-source-key">
          {item.source_key}
        </span>
        <Badge variant="outline" data-op={item.op}>
          {t(changeEventOpLabelKey(item.op), { _: item.op })}
        </Badge>
        <StatusBadge status={item.status} />
        <span className="text-muted-foreground" data-testid="change-events-seq">
          #{item.source_event_seq}
        </span>
        {revision ? (
          <span className="text-muted-foreground" data-testid="change-events-revision">
            {revision}
          </span>
        ) : (
          <span className="text-muted-foreground" data-testid="change-events-revision">
            {t("datasets.change_events_revision_unassociated")}
          </span>
        )}
        <span className="text-muted-foreground" data-testid="change-events-attempts">
          {t("datasets.change_events_attempts", { count: item.attempts })}
        </span>
        <span className="text-muted-foreground" data-testid="change-events-observed-at">
          {formatTime(item.observed_at)}
        </span>
        {item.next_retry_at && (
          <span className="text-muted-foreground" data-testid="change-events-next-retry">
            {t("datasets.change_events_next_retry", { time: formatTime(item.next_retry_at) })}
          </span>
        )}
        {item.observation_count > 1 && (
          <span className="text-muted-foreground" data-testid="change-events-observations">
            {t("datasets.change_events_observations", { count: item.observation_count })}
          </span>
        )}
        {canAct && requeueable(item) && open !== "requeue" && (
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={() => setOpen("requeue")}
            data-testid="change-events-requeue"
          >
            {t(VERDICT_SPEC.requeue.buttonKey)}
          </Button>
        )}
        {canAct && dismissable(item) && open !== "dismiss" && (
          // Quiet on purpose: requeue is the recovery, dismiss is the end. A destructive-looking
          // button next to a recovery one makes ending look like the easier press.
          <Button
            type="button"
            size="sm"
            variant="ghost"
            className="text-muted-foreground"
            onClick={() => setOpen("dismiss")}
            data-testid="change-events-dismiss"
          >
            {t(VERDICT_SPEC.dismiss.buttonKey)}
          </Button>
        )}
      </div>
      {item.last_error && (
        <div className="mt-1 text-destructive" data-testid="change-events-last-error">
          {item.last_error}
        </div>
      )}
      {item.ignored_reason && (
        <div className="mt-1 text-muted-foreground" data-testid="change-events-ignored-reason">
          {t(changeEventIgnoredReasonLabelKey(item.ignored_reason), { _: item.ignored_reason })}
        </div>
      )}
      {open && (
        <VerdictForm
          verdict={open}
          datasetId={datasetId}
          scopePath={scopePath}
          item={item}
          onDone={(updated) => {
            setOpen(null);
            onUpdated(updated);
          }}
          onRefused={() => {
            setOpen(null);
            onRefused();
          }}
          onCancel={() => setOpen(null)}
        />
      )}
    </div>
  );
};

export const DatasetChangeEventsPanel = () => {
  const record = useRecordContext<{ id?: string; tenant_id?: string }>();
  const datasetId = record?.id;
  const { scopePath, ready } = useDatasetScope(record);
  const t = useTranslate();
  const notify = useNotify();
  // The route behind the requeue is `execute` on `document` (internal/router/access.go). Asking
  // the same question here is what keeps the button and the endpoint from disagreeing.
  const { canAccess, isPending } = useCanAccess({ resource: "document", action: "execute" });

  const [status, setStatus] = useState<string>(CHANGE_EVENT_OPEN_FILTER);
  const [listing, setListing] = useState<ChangeEventListing | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);
  const [reloadTick, setReloadTick] = useState(0);

  const load = useCallback(async () => {
    if (!datasetId || !ready) return;
    setLoading(true);
    setFailed(false);
    try {
      const next = await unwrap(
        api.get<ApiEnvelope<ChangeEventListing>>(
          scopePath(`/datasets/${encodeURIComponent(datasetId)}/change-events`),
          { params: { status, limit: PAGE_LIMIT } },
        ),
      );
      setListing(next);
    } catch (error) {
      setFailed(true);
      setListing(null);
      notify(error instanceof ApiError ? error.displayMessage : t("datasets.change_events_load_failed"), {
        type: "error",
      });
    } finally {
      setLoading(false);
    }
  }, [datasetId, notify, ready, scopePath, status, t]);

  useEffect(() => {
    void load();
  }, [load, reloadTick]);

  const replaceRow = (updated: ChangeEventSummary) => {
    setListing((current) =>
      current === null
        ? current
        : { ...current, items: current.items.map((row) => (row.id === updated.id ? updated : row)) },
    );
  };

  const header = (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div className="flex items-center gap-2">
        <ListChecks className="size-4" aria-hidden />
        <span className="font-medium">{t("datasets.change_events_title")}</span>
        <span className="text-xs text-muted-foreground">{t("datasets.change_events_subtitle")}</span>
      </div>
      <div className="flex items-center gap-2">
        <label className="text-xs text-muted-foreground" htmlFor="change-events-filter">
          {t("datasets.change_events_filter")}
        </label>
        <select
          id="change-events-filter"
          className="h-7 rounded-md border bg-background px-1 text-xs"
          value={status}
          onChange={(event) => setStatus(event.target.value)}
          data-testid="change-events-filter"
        >
          {FILTER_VALUES.map((value) => (
            <option key={value} value={value}>
              {value === CHANGE_EVENT_OPEN_FILTER
                ? t("datasets.change_events_filter_open")
                : t(changeEventStatusLabelKey(value), { _: value })}
            </option>
          ))}
        </select>
        <button
          type="button"
          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
          onClick={() => setReloadTick((tick) => tick + 1)}
          aria-label={t("datasets.change_events_refresh")}
          data-testid="change-events-refresh"
        >
          <RefreshCw className="size-3" aria-hidden />
          {t("datasets.change_events_refresh")}
        </button>
      </div>
    </div>
  );

  if (loading && !listing) {
    return (
      <Card data-testid="change-events-panel">
        <CardHeader>{header}</CardHeader>
        <CardContent>
          <Skeleton className="h-16 w-full" data-testid="change-events-loading" />
        </CardContent>
      </Card>
    );
  }

  if (failed) {
    return (
      <Card data-testid="change-events-panel">
        <CardHeader>{header}</CardHeader>
        <CardContent>
          <div className="text-xs text-destructive" data-testid="change-events-error">
            {t("datasets.change_events_load_failed")}
          </div>
        </CardContent>
      </Card>
    );
  }

  const items = listing?.items ?? [];
  // One permission for both verdicts: the two routes behind them are the same access rule
  // (`execute` on `document`, internal/router/access.go), so one answer gates two buttons. A
  // second hook here would ask the same question twice and could render a row with one press
  // and not the other.
  const mayDecide = canAccess === true && !isPending;

  return (
    <Card data-testid="change-events-panel">
      <CardHeader>{header}</CardHeader>
      <CardContent className="space-y-2">
        {items.length === 0 ? (
          // Not an error, and not a green badge either: "nothing is waiting" is a sentence, and
          // which sentence depends on the filter the reader chose.
          <div className="text-xs text-muted-foreground" data-testid="change-events-empty">
            {status === CHANGE_EVENT_OPEN_FILTER
              ? t("datasets.change_events_empty_open")
              : t("datasets.change_events_empty_filtered")}
          </div>
        ) : (
          <div className="space-y-1" data-testid="change-events-list">
            {items.map((item) => (
              <EventRow
                key={item.id}
                datasetId={datasetId ?? ""}
                scopePath={scopePath}
                item={item}
                canAct={mayDecide}
                onUpdated={replaceRow}
                onRefused={() => setReloadTick((tick) => tick + 1)}
              />
            ))}
          </div>
        )}
        {listing?.truncated && (
          <div className="flex items-start gap-1 text-xs text-muted-foreground" data-testid="change-events-truncated">
            <CircleAlert className="mt-0.5 size-3 shrink-0" aria-hidden />
            <span>{t("datasets.change_events_truncated", { count: PAGE_LIMIT })}</span>
          </div>
        )}
      </CardContent>
    </Card>
  );
};
