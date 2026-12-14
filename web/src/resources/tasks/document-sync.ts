import { api } from "@/lib/api";

/**
 * The converge pass's own job kind, and the one endpoint that reports a running
 * pass (doc/409 T25).
 *
 * Why this file exists rather than three lines inside the component: the two
 * numbers a person needs — "when did the pass holding my press start" and "how
 * long has it been going" — each have a fallback (a pass claimed before
 * migration 214 has no `started_at`, and the refusal body carries a server-side
 * duration while the status line has to derive one from the clock). Deciding
 * those twice is how the line and the toast start disagreeing.
 */

export const DOCUMENT_SYNC_KIND = "document_sync";

/** One row of `GET /tasks/jobs`, narrowed to what the status line reads. */
export interface JobRow {
  id: string;
  kind: string;
  status: string;
  /** When the attempt running *now* began; absent on rows claimed before migration 214. */
  started_at?: string | null;
  created_at: string;
}

export interface Page<T> {
  items: T[];
  total: number;
  page: number;
  page_size: number;
}

/** A pass that is running right now, anchored at the moment it began working. */
export interface RunningSync {
  since: string;
}

/** `POST /tasks/sync`'s payload: either the press enqueued a pass, or one is already in flight. */
export interface SyncEnqueue {
  enqueued: boolean;
  running_since: string | null;
  running_for_seconds: number | null;
}

/**
 * runningSyncOf picks the pass the status line should describe, or `null` when
 * nothing is running.
 *
 * The enqueue time is deliberately the fallback and not the default: a retry's
 * backoff sits between "queued" and "started", so an enqueue-anchored age claims
 * minutes of work that has not begun. A row whose times do not parse yields
 * `null` — the line stays silent rather than printing an age it made up.
 */
export function runningSyncOf(jobs: JobRow[] | null | undefined): RunningSync | null {
  for (const job of jobs ?? []) {
    if (job.status !== "running") continue;
    const since = job.started_at || job.created_at;
    if (!since || Number.isNaN(Date.parse(since))) return null;
    return { since };
  }
  return null;
}

/** Seconds a pass has been running, floored and never negative (two clocks, not one). */
export function elapsedSeconds(since: string, now: number): number {
  const started = Date.parse(since);
  if (Number.isNaN(started)) return 0;
  return Math.max(0, Math.floor((now - started) / 1000));
}

/**
 * formatElapsed renders a duration the way a person reads a stopwatch — `3:12`,
 * `1:02:05` — and stays language-neutral on purpose: the sentence around it is
 * translated, the number is not. Unit words would need plural rules in some
 * languages and a second formatting path in each.
 */
export function formatElapsed(seconds: number): string {
  const total = Math.max(0, Math.floor(seconds));
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const secs = total % 60;
  const pad = (value: number) => String(value).padStart(2, "0");
  return hours > 0 ? `${hours}:${pad(minutes)}:${pad(secs)}` : `${minutes}:${pad(secs)}`;
}

/** Wall-clock time of day for `since`, matching how every other timestamp on the page is shown. */
export function formatSince(since: string): string {
  const parsed = Date.parse(since);
  return Number.isNaN(parsed) ? since : new Date(parsed).toLocaleTimeString();
}

/**
 * fetchRunningSync reads the status line's source. `GET /tasks/jobs` rather than
 * `POST /tasks/sync`: opening the queue page must never enqueue work.
 */
export async function fetchRunningSync(): Promise<RunningSync | null> {
  const res = await api.get<{ code: number; data: Page<JobRow> }>("/tasks/jobs", {
    params: { kind: DOCUMENT_SYNC_KIND, status: "running", page: 1, page_size: 1 },
  });
  return runningSyncOf(res.data?.data?.items);
}

/** enqueueSync presses "sync now": one pass, refused when one is already in flight. */
export async function enqueueSync(): Promise<SyncEnqueue> {
  const res = await api.post<{ code: number; data: SyncEnqueue }>("/tasks/sync");
  return res.data.data;
}
