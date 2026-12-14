import { useCallback, useEffect, useRef, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { Loader2, RefreshCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ApiError } from "@/lib/api";
import {
  elapsedSeconds,
  enqueueSync,
  fetchRunningSync,
  formatElapsed,
  formatSince,
  type RunningSync,
} from "./document-sync";

/** How often the status line re-reads the queue, and how often its stopwatch ticks. */
const POLL_MS = 10_000;
const TICK_MS = 1_000;

/**
 * DocumentSyncPanel is the queue page's answer to "I pressed sync and nothing
 * happened" (doc/409 T25).
 *
 * Two halves, one poll: a status line that exists only while a pass is running,
 * and a button that asks for one. They share the reading because a refused press
 * and the line describe the same pass — fed from two sources they could disagree
 * for ten seconds, which is exactly the ten seconds the user is staring at.
 *
 * The line is hidden when nothing runs. "No pass running" is not news the page
 * needs to say twice (the task table below is right there), and a permanent
 * "nothing running" label is the kind of furniture people stop reading.
 */
export const DocumentSyncPanel = () => {
  const t = useTranslate();
  const notify = useNotify();
  const { canAccess, isPending } = useCanAccess({ resource: "task", action: "execute" });
  const allowed = canAccess === true && !isPending;
  const [running, setRunning] = useState<RunningSync | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const [pressing, setPressing] = useState(false);

  const alive = useRef(true);
  useEffect(
    () => () => {
      alive.current = false;
    },
    [],
  );

  // A failed read keeps the last answer rather than emptying the line: a blip is
  // not evidence that the pass finished, and the next poll corrects it either way.
  const load = useCallback(() => {
    fetchRunningSync()
      .then((next) => {
        if (alive.current) setRunning(next);
      })
      .catch(() => undefined);
  }, []);

  // Polling is gated on the permission, not just the render: a caller who may not
  // press the button may still read the queue from the table below, and this panel
  // is not allowed to spend their every-ten-seconds on a 403.
  useEffect(() => {
    if (!allowed) return;
    load();
    const poll = setInterval(load, POLL_MS);
    return () => clearInterval(poll);
  }, [allowed, load]);

  // The stopwatch only needs to move while there is something to count.
  useEffect(() => {
    if (!running) return;
    const tick = setInterval(() => setNow(Date.now()), TICK_MS);
    return () => clearInterval(tick);
  }, [running]);

  const press = async () => {
    setPressing(true);
    try {
      const out = await enqueueSync();
      if (out.enqueued) {
        notify(t("tasks.sync_enqueued"), { type: "success" });
      } else if (out.running_since) {
        // The refusal is the server's own reading of the pass that is holding this
        // press: show it now instead of waiting up to a poll interval for the line.
        setRunning({ since: out.running_since });
        setNow(Date.now());
        notify(
          t("tasks.sync_refused_running", {
            since: formatSince(out.running_since),
            elapsed: formatElapsed(out.running_for_seconds ?? elapsedSeconds(out.running_since, Date.now())),
          }),
          { type: "info" },
        );
      } else {
        // Queued and waiting for its turn (or its retry backoff): a pass exists,
        // but it is not running, so there is no honest duration to report.
        setRunning(null);
        notify(t("tasks.sync_refused_queued"), { type: "info" });
      }
    } catch (error) {
      notify(error instanceof ApiError ? error.displayMessage : t("tasks.sync_failed"), { type: "error" });
    } finally {
      setPressing(false);
    }
  };

  if (!allowed) return null;

  return (
    <div className="flex flex-wrap items-center gap-2">
      {running ? (
        <p role="status" className="text-xs text-muted-foreground tabular-nums">
          {t("tasks.sync_running", {
            since: formatSince(running.since),
            elapsed: formatElapsed(elapsedSeconds(running.since, now)),
          })}
        </p>
      ) : null}
      <Button size="sm" variant="outline" onClick={() => void press()} disabled={pressing}>
        {pressing ? <Loader2 className="size-4 animate-spin" /> : <RefreshCw className="size-4" />}
        {pressing ? t("tasks.sync_pressing") : t("tasks.sync_now")}
      </Button>
    </div>
  );
};
