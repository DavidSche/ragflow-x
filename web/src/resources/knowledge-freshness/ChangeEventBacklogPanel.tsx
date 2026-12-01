/**
 * ChangeEventBacklogPanel – the workspace-level queue read (doc/344, doc/306 P0b).
 *
 * One endpoint and no write:
 *   GET /change-events?status=…&limit=…
 *
 * doc/343 gave the queue a console, and put it on the dataset page. That answers "what is this
 * dataset still working on" *after* the operator already guessed which dataset to open. This
 * panel answers the question that comes first — and it is the one surface where the freshness
 * board was previously silent: publication state can be `failed` while nothing tells you that
 * the fix is a person typing a reason on another screen.
 *
 * Five rules, each with a test in ChangeEventBacklogPanel.test.tsx:
 *
 *   a. **The counts are the message, the rows are the sample.** `totals` and `datasets` come from
 *      a `GROUP BY` and cannot truncate; `items` is one page and says so. A panel that printed
 *      `items.length` would report "1 dead letter" with three waiting — the same lie as a silent
 *      cap.
 *   b. **`totals` does not follow the filter.** It always describes the unfinished queue: the
 *      headline is "something is waiting", not "how many rows matched the dropdown". The label
 *      says so, so it cannot be read as a filtered count.
 *   c. **No requeue control here.** A requeue owes a reason, the reason belongs to one event, and
 *      the write path resolves the dataset scope. The panel therefore links to the dataset page
 *      (rule f of doc/343's panel) instead of duplicating that flow — one writer, one reason box.
 *   d. **Age comes from the server.** `oldest_waiting_seconds` is computed against the server's
 *      clock; a browser with a slow clock would shorten a week-old dead letter.
 *   e. **A deleted dataset is named as such.** Deleting a dataset does not cascade its events, so
 *      a nameless row would read as a naming bug. It gets a sentence and no link (a link to a
 *      dataset that no longer exists is a 404 the operator did not ask for).
 */
import { useCallback, useEffect, useState } from "react";
import { useCreatePath, useNotify, useTranslate } from "ra-core";
import { Link } from "react-router-dom";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { ListChecks, RefreshCw } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import {
  changeEventStatusLabelKey,
  changeEventStatusTone,
  type ChangeEventDatasetQueue,
  type TenantChangeEventFeed,
  type TenantChangeEventItem,
} from "../datasets/change-event-types";

/** Row budget of the sample. The counts above it are exact; this is the part that can be cut. */
const FEED_LIMIT = 20;

const formatTime = (value: string | null): string => {
  if (!value) return "-";
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? "-" : parsed.toLocaleString();
};

/**
 * `2 天` / `3 小时` — from the *server's* number of seconds, never from `Date.now()`.
 *
 * Below an hour it says "1 小时" rather than "0 小时": "it arrived less than an hour ago" and
 * "it has been ignored for zero hours" must not print the same words.
 */
const ageText = (seconds: number | null, t: (key: string, options?: Record<string, unknown>) => string): string | null => {
  if (seconds === null) return null;
  if (seconds >= 86400) {
    return t("datasets.change_events_backlog_age_days", { days: Math.floor(seconds / 86400) });
  }
  return t("datasets.change_events_backlog_age_hours", { hours: Math.max(1, Math.floor(seconds / 3600)) });
};

const DatasetRow = ({ row }: { row: ChangeEventDatasetQueue }) => {
  const t = useTranslate();
  const createPath = useCreatePath();
  const age = ageText(row.oldest_waiting_seconds, t);
  return (
    <div
      className="flex flex-wrap items-center gap-2 rounded-md border p-2 text-xs"
      data-testid="change-event-backlog-row"
      data-failed={row.failed}
      data-dataset-deleted={row.dataset_deleted}
    >
      {row.dataset_deleted ? (
        <span className="font-medium" data-testid="change-event-backlog-row-deleted">
          {t("datasets.change_events_backlog_dataset_deleted")}
        </span>
      ) : (
        <Link
          to={createPath({ resource: "datasets", type: "show", id: row.dataset_id })}
          className="font-medium underline-offset-2 hover:underline"
          data-testid="change-event-backlog-row-link"
        >
          {row.dataset_name || row.dataset_id}
        </Link>
      )}
      <span className="text-muted-foreground" data-testid="change-event-backlog-row-counts">
        {t("datasets.change_events_backlog_dataset_row", {
          failed: row.failed,
          busy: row.pending + row.staged,
        })}
      </span>
      {age && (
        <span className="text-muted-foreground" data-testid="change-event-backlog-oldest">
          {t("datasets.change_events_backlog_oldest", { age })}
        </span>
      )}
      {!row.dataset_deleted && (
        <Link
          to={createPath({ resource: "datasets", type: "show", id: row.dataset_id })}
          className="ml-auto underline-offset-2 hover:underline"
          data-testid="change-event-backlog-row-open"
        >
          {t("datasets.change_events_backlog_open_dataset")}
        </Link>
      )}
    </div>
  );
};

const FeedItem = ({ item }: { item: TenantChangeEventItem }) => {
  const t = useTranslate();
  const createPath = useCreatePath();
  const tone = changeEventStatusTone(item.status);
  return (
    <div className="rounded-md border p-2 text-xs" data-testid="change-event-backlog-item">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium" data-testid="change-event-backlog-item-key">
          {item.source_key}
        </span>
        <Badge variant={tone.variant} data-status={item.status}>
          {t(changeEventStatusLabelKey(item.status), { _: item.status })}
        </Badge>
        {item.dataset_name ? (
          <Link
            to={createPath({ resource: "datasets", type: "show", id: item.dataset_id })}
            className="text-muted-foreground underline-offset-2 hover:underline"
            data-testid="change-event-backlog-item-dataset"
          >
            {item.dataset_name}
          </Link>
        ) : (
          <span className="text-muted-foreground" data-testid="change-event-backlog-item-dataset">
            {item.dataset_id}
          </span>
        )}
        <span className="text-muted-foreground">
          {t("datasets.change_events_attempts", { count: item.attempts })}
        </span>
        <span className="text-muted-foreground" data-testid="change-event-backlog-item-observed">
          {formatTime(item.observed_at)}
        </span>
      </div>
      {item.last_error && (
        <div className="mt-1 text-muted-foreground" data-testid="change-event-backlog-item-error">
          {item.last_error}
        </div>
      )}
    </div>
  );
};

export const ChangeEventBacklogPanel = () => {
  const t = useTranslate();
  const notify = useNotify();
  const [feed, setFeed] = useState<TenantChangeEventFeed | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setFailed(false);
    try {
      // No `status` parameter on purpose: the endpoint's default (`failed`) *is* this surface's
      // question, and sending `open` here would turn a list of "waiting for a person" into the
      // Worker's in-flight work. Spelling the default out would also freeze it in the bundle.
      const next = await unwrap(
        api.get<ApiEnvelope<TenantChangeEventFeed>>("/change-events", {
          params: { limit: FEED_LIMIT },
        }),
      );
      setFeed(next);
    } catch (error) {
      setFailed(true);
      setFeed(null);
      notify(
        error instanceof ApiError ? error.displayMessage : t("datasets.change_events_load_failed"),
        { type: "error" },
      );
    } finally {
      setLoading(false);
    }
  }, [notify, t]);

  useEffect(() => {
    void load();
  }, [load]);

  const totals = feed?.totals;
  const datasets = feed?.datasets ?? [];
  const items = feed?.items ?? [];
  const waitingForAPerson = totals?.failed ?? 0;
  const inTheQueue = (totals?.pending ?? 0) + (totals?.staged ?? 0);
  const quiet = feed !== null && waitingForAPerson === 0 && inTheQueue === 0;

  return (
    <Card data-testid="change-event-backlog">
      <CardHeader className="flex flex-row items-center justify-between gap-2 pb-2">
        <div className="flex flex-wrap items-center gap-2">
          <ListChecks className="size-4" aria-hidden />
          <CardTitle className="text-sm">{t("datasets.change_events_backlog_title")}</CardTitle>
          <span className="text-xs text-muted-foreground">
            {t("datasets.change_events_backlog_subtitle")}
          </span>
        </div>
        <button
          type="button"
          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
          onClick={() => void load()}
          aria-label={t("datasets.change_events_refresh")}
          data-testid="change-event-backlog-refresh"
        >
          <RefreshCw className="size-3" aria-hidden />
          {t("datasets.change_events_refresh")}
        </button>
      </CardHeader>
      <CardContent className="space-y-2 text-xs">
        {loading && !feed && <Skeleton className="h-16 w-full" data-testid="change-event-backlog-loading" />}

        {failed && (
          <div className="text-destructive" data-testid="change-event-backlog-error">
            {t("datasets.change_events_load_failed")}
          </div>
        )}

        {quiet && (
          <div className="text-muted-foreground" data-testid="change-event-backlog-empty">
            {t("datasets.change_events_backlog_empty")}
          </div>
        )}

        {feed && !quiet && (
          <>
            <div className="flex flex-wrap items-center gap-2">
              <Badge
                variant={waitingForAPerson > 0 ? "destructive" : "outline"}
                data-testid="change-event-backlog-waiting-person"
                data-count={waitingForAPerson}
              >
                {t("datasets.change_events_backlog_waiting_person", { count: waitingForAPerson })}
              </Badge>
              <Badge variant="outline" data-testid="change-event-backlog-waiting-worker" data-count={inTheQueue}>
                {t("datasets.change_events_backlog_waiting_worker", { count: inTheQueue })}
              </Badge>
              <span className="text-muted-foreground" data-testid="change-event-backlog-datasets">
                {t("datasets.change_events_backlog_datasets", { count: totals?.datasets ?? 0 })}
              </span>
            </div>

            <div className="space-y-1" data-testid="change-event-backlog-rows">
              {datasets.map((row) => (
                <DatasetRow key={row.dataset_id} row={row} />
              ))}
            </div>

            {feed.datasets_truncated && (
              <div className="text-muted-foreground" data-testid="change-event-backlog-datasets-truncated">
                {t("datasets.change_events_backlog_datasets_truncated")}
              </div>
            )}

            <div className="pt-1 font-medium">{t("datasets.change_events_backlog_items")}</div>
            {items.length === 0 ? (
              <div className="text-muted-foreground" data-testid="change-event-backlog-items-empty">
                {t("datasets.change_events_backlog_items_empty")}
              </div>
            ) : (
              <div className="space-y-1" data-testid="change-event-backlog-items">
                {items.map((item) => (
                  <FeedItem key={item.id} item={item} />
                ))}
              </div>
            )}

            {feed.truncated && (
              <div className="text-muted-foreground" data-testid="change-event-backlog-truncated">
                {t("datasets.change_events_backlog_items_truncated", { count: items.length })}
              </div>
            )}

            <div className="text-muted-foreground" data-testid="change-event-backlog-hint">
              {t("datasets.change_events_backlog_hint")}
            </div>
          </>
        )}
      </CardContent>
    </Card>
  );
};
