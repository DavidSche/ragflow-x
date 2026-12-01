/**
 * ChangeEventOrphansPanel – the reconciler's first reader (doc/345, doc/306 §1473).
 *
 * One endpoint and no write:
 *   GET /change-events/orphans?kind=…&limit=…
 *
 * doc/340 S6 built `ReconcileChangeEvents` and pinned its rule in the function header: **report,
 * do not repair**. doc/344 then gave the queue a workspace read and left this gap open on
 * purpose — the queue answers "who is waiting", not "what does the queue claim that the rest of
 * the schema does not corroborate". This panel is that second question.
 *
 * Seven rules, each with a test in ChangeEventOrphansPanel.test.tsx:
 *
 *   a. **Two kinds, two sentences, never one number.** A "3 findings" badge would be a number
 *      nobody can act on: the two classes need different decisions and are discovered by
 *      different queries. Each class is rendered even when its count is zero, because "none of
 *      this shape" is an answer and a missing section is a question.
 *   b. **The denominator is printed next to the findings.** "0 findings" over "0 events scanned"
 *      is not health, it is a sweep that looked at nothing — so the two readings get different
 *      sentences and the empty-scanned case never borrows the reassuring one.
 *   c. **Truncation is per class.** The sweep pages each class, so a truncated class's count is a
 *      floor; the panel prints 「至少 N」 for that class only. One boolean would make both counts
 *      sound equally exact.
 *   d. **No repair button, and a sentence saying why.** Requeue only accepts `failed`, so a
 *      button here would lie for the published kind; and for the open kind it would compete with
 *      the Worker's lease. Every repair below needs P1b's Intent. The panel therefore links to
 *      the dataset's queue — where the one write path lives — and presses nothing itself.
 *   e. **The reason is a localized sentence; `detail` is the fallback.** The backend sends a
 *      closed-set `reason` (plus `reason_state` / `holder_event_id` arguments) and an English
 *      log sentence. An unknown reason prints the server's sentence rather than "unknown": the
 *      backend's own words are more actionable than a guess, but they are not a translation.
 *   f. **A deleted dataset is named as such.** The finding is then unrepairable in the strictest
 *      sense — the row contradicts the schema and there is nowhere to apply the answer — so it
 *      gets a sentence and no link, like the queue panel's deleted rows.
 *   g. **Age comes from the server.** `age_seconds` is computed against the server's clock; a
 *      browser with a slow clock would turn a week-old contradiction into a fresh one.
 */
import { useCallback, useEffect, useState } from "react";
import { useCreatePath, useNotify, useTranslate } from "ra-core";
import { Link } from "react-router-dom";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { RefreshCw, ShieldAlert } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import {
  CHANGE_EVENT_ORPHAN_KINDS,
  changeEventStatusLabelKey,
  type ChangeEventOrphanKind,
  type TenantChangeEventOrphan,
  type TenantChangeEventOrphanListing,
} from "../datasets/change-event-types";

/**
 * Rows per kind. The sweep's own default is 200, but this panel answers "is anything wrong" —
 * a dozen findings are already a reading, and the two per-class truncation flags keep the sample
 * from being mistaken for the total.
 */
const ORPHAN_LIMIT = 20;

const formatTime = (value: string): string => {
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? "-" : parsed.toLocaleString();
};

/**
 * `12 天` / `3 小时` — from the *server's* number of seconds, never from `Date.now()`.
 * Below an hour it says "1 小时": "less than an hour ago" and "zero hours" must not read alike.
 */
const ageText = (
  seconds: number | null,
  t: (key: string, options?: Record<string, unknown>) => string,
): string | null => {
  if (seconds === null) return null;
  if (seconds >= 86400) {
    return t("datasets.change_event_orphans_age_days", { days: Math.floor(seconds / 86400) });
  }
  return t("datasets.change_event_orphans_age_hours", { hours: Math.max(1, Math.floor(seconds / 3600)) });
};

/**
 * One localized sentence per closed-set reason.
 *
 * The `default` branch is not defensiveness theatre: `reason` is a closed set the backend owns,
 * and a version skew (older bundle, newer server) is exactly when the panel must still say
 * something true. Printing the server's English `detail` is worse than a translation and better
 * than "unknown".
 */
const reasonText = (
  item: TenantChangeEventOrphan,
  t: (key: string, options?: Record<string, unknown>) => string,
): string => {
  switch (item.reason) {
    case "no_active_revision":
      return t("datasets.change_event_orphans_reason_no_active_revision");
    case "newest_not_active":
      return t("datasets.change_event_orphans_reason_newest_not_active", { state: item.reason_state ?? "-" });
    case "no_head_row":
      return t("datasets.change_event_orphans_reason_no_head_row");
    case "slot_vacant":
      return t("datasets.change_event_orphans_reason_slot_vacant");
    case "slot_held_by_other":
      return t("datasets.change_event_orphans_reason_slot_held_by_other", {
        event: item.holder_event_id ?? "-",
      });
    default:
      return item.detail;
  }
};

const kindLabelKey = (kind: ChangeEventOrphanKind): string =>
  kind === "published_without_active_revision"
    ? "datasets.change_event_orphans_kind_published"
    : "datasets.change_event_orphans_kind_open";

const OrphanRow = ({ item }: { item: TenantChangeEventOrphan }) => {
  const t = useTranslate();
  const createPath = useCreatePath();
  const age = ageText(item.age_seconds, t);
  return (
    <div
      className="rounded-md border p-2 text-xs"
      data-testid="change-event-orphans-row"
      data-kind={item.kind}
      data-aged={item.age_seconds !== null}
    >
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium" data-testid="change-event-orphans-row-key">
          {item.source_key}
        </span>
        <Badge variant="outline" data-status={item.status}>
          {t(changeEventStatusLabelKey(item.status), { _: item.status })}
        </Badge>
        <span className="text-muted-foreground" data-testid="change-event-orphans-row-op">
          {item.op}
        </span>
        {item.dataset_deleted ? (
          <span className="text-muted-foreground" data-testid="change-event-orphans-row-deleted">
            {t("datasets.change_event_orphans_dataset_deleted")}
          </span>
        ) : (
          <Link
            to={createPath({ resource: "datasets", type: "show", id: item.dataset_id })}
            className="text-muted-foreground underline-offset-2 hover:underline"
            data-testid="change-event-orphans-row-dataset"
          >
            {item.dataset_name || item.dataset_id}
          </Link>
        )}
        <span className="text-muted-foreground" data-testid="change-event-orphans-row-observed">
          {formatTime(item.observed_at)}
        </span>
        {age && (
          <span className="text-muted-foreground" data-testid="change-event-orphans-row-age">
            {t("datasets.change_event_orphans_row_age", { age })}
          </span>
        )}
      </div>
      <div className="mt-1 text-muted-foreground" data-testid="change-event-orphans-row-reason">
        {reasonText(item, t)}
      </div>
    </div>
  );
};

export const ChangeEventOrphansPanel = () => {
  const t = useTranslate();
  const notify = useNotify();
  const [listing, setListing] = useState<TenantChangeEventOrphanListing | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setFailed(false);
    try {
      // No `kind` parameter: both classes are this panel's question, and the headline counts
      // stay unfiltered on purpose (rule a). Spelling a filter out would also freeze a choice
      // the server already made.
      const next = await unwrap(
        api.get<ApiEnvelope<TenantChangeEventOrphanListing>>("/change-events/orphans", {
          params: { limit: ORPHAN_LIMIT },
        }),
      );
      setListing(next);
    } catch (error) {
      setFailed(true);
      setListing(null);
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

  const totals = listing?.totals;
  const checked = listing?.checked;
  const items = listing?.items ?? [];
  const scanned = (checked?.scanned_published ?? 0) + (checked?.scanned_open ?? 0);
  const publishedCount = totals?.published_without_active_revision ?? 0;
  const openCount = totals?.open_without_head ?? 0;
  const found = publishedCount + openCount;
  // "The sweep read nothing" and "the sweep read rows and agreed with all of them" are two
  // different facts, and only one of them is reassuring (rule b).
  const scannedNothing = listing !== null && scanned === 0;

  const counts: Record<ChangeEventOrphanKind, number> = {
    published_without_active_revision: publishedCount,
    open_without_head: openCount,
  };
  const truncated: Record<ChangeEventOrphanKind, boolean> = {
    published_without_active_revision: listing?.published_truncated ?? false,
    open_without_head: listing?.open_truncated ?? false,
  };
  const truncatedKey: Record<ChangeEventOrphanKind, string> = {
    published_without_active_revision: "datasets.change_event_orphans_truncated_published",
    open_without_head: "datasets.change_event_orphans_truncated_open",
  };

  return (
    <Card data-testid="change-event-orphans">
      <CardHeader className="flex flex-row items-center justify-between gap-2 pb-2">
        <div className="flex flex-wrap items-center gap-2">
          <ShieldAlert className="size-4" aria-hidden />
          <CardTitle className="text-sm">{t("datasets.change_event_orphans_title")}</CardTitle>
          <span className="text-xs text-muted-foreground">
            {t("datasets.change_event_orphans_subtitle")}
          </span>
        </div>
        <button
          type="button"
          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
          onClick={() => void load()}
          aria-label={t("datasets.change_events_refresh")}
          data-testid="change-event-orphans-refresh"
        >
          <RefreshCw className="size-3" aria-hidden />
          {t("datasets.change_events_refresh")}
        </button>
      </CardHeader>
      <CardContent className="space-y-2 text-xs">
        {loading && !listing && <Skeleton className="h-16 w-full" data-testid="change-event-orphans-loading" />}

        {failed && (
          <div className="text-destructive" data-testid="change-event-orphans-error">
            {t("datasets.change_events_load_failed")}
          </div>
        )}

        {listing && (
          <>
            {scannedNothing && (
              <div className="text-muted-foreground" data-testid="change-event-orphans-nothing-scanned">
                {t("datasets.change_event_orphans_nothing_scanned")}
              </div>
            )}

            {!scannedNothing && found === 0 && (
              <div className="text-muted-foreground" data-testid="change-event-orphans-empty">
                {t("datasets.change_event_orphans_empty", { scanned })}
              </div>
            )}

            {/* Rule a: both classes get a section, always — a count of zero is an answer. */}
            {!scannedNothing &&
              CHANGE_EVENT_ORPHAN_KINDS.map((kind) => {
                const rows = items.filter((item) => item.kind === kind);
                return (
                  <div key={kind} className="space-y-1" data-testid={`change-event-orphans-section-${kind}`}>
                    <div className="flex flex-wrap items-center gap-2">
                      <Badge
                        variant={counts[kind] > 0 ? "destructive" : "outline"}
                        data-testid={`change-event-orphans-count-${kind}`}
                        data-count={counts[kind]}
                        data-truncated={truncated[kind]}
                      >
                        {truncated[kind]
                          ? t("datasets.change_event_orphans_count_at_least", { count: counts[kind] })
                          : t("datasets.change_event_orphans_count", { count: counts[kind] })}
                      </Badge>
                      <span className="font-medium">{t(kindLabelKey(kind))}</span>
                    </div>
                    {rows.map((item) => (
                      <OrphanRow key={item.event_id} item={item} />
                    ))}
                    {/* Rule c: only the class that ran out says so, and it says the count is a floor. */}
                    {truncated[kind] && (
                      <div
                        className="text-muted-foreground"
                        data-testid={`change-event-orphans-truncated-${kind}`}
                      >
                        {t(truncatedKey[kind], { count: rows.length })}
                      </div>
                    )}
                  </div>
                );
              })}

            {checked && (
              <div className="text-muted-foreground" data-testid="change-event-orphans-checked">
                {t("datasets.change_event_orphans_checked", {
                  published: checked.scanned_published,
                  open: checked.scanned_open,
                })}
              </div>
            )}

            {(checked?.dead_letters ?? 0) > 0 && (
              <div className="text-muted-foreground" data-testid="change-event-orphans-dead-letters">
                {t("datasets.change_event_orphans_dead_letters", { count: checked?.dead_letters ?? 0 })}
              </div>
            )}

            {/* Rule d: the honest absence of a button, said once, with the reason. */}
            <div className="text-muted-foreground" data-testid="change-event-orphans-hint">
              {t("datasets.change_event_orphans_hint")}
            </div>
          </>
        )}
      </CardContent>
    </Card>
  );
};
