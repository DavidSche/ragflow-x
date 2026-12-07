import { useEffect, useState } from "react";
import { useTranslate } from "ra-core";

/**
 * "The network is gone" said out loud (doc/403 §3 acceptance).
 *
 * The shell can render offline — that is the whole point of the service worker — and
 * that is also the trap: a cached shell with no API behind it looks like a working app
 * whose data happens to be empty. `navigator.onLine` and the two window events are the
 * cheapest honest signal the browser gives us; the sentence below is what turns a blank
 * screen into a reason.
 *
 * It deliberately does *not* try to retry, queue, or replay anything: this release ships
 * an offline shell, not an offline client (doc/403 §3 last bullet).
 */
export function OfflineNotice() {
  const translate = useTranslate();
  const [online, setOnline] = useState(() => (typeof navigator === "undefined" ? true : navigator.onLine));

  useEffect(() => {
    const up = () => setOnline(true);
    const down = () => setOnline(false);
    window.addEventListener("online", up);
    window.addEventListener("offline", down);
    return () => {
      window.removeEventListener("online", up);
      window.removeEventListener("offline", down);
    };
  }, []);

  if (online) return null;
  return (
    <div
      role="status"
      aria-live="polite"
      data-testid="offline-notice"
      className="fixed inset-x-0 top-0 z-[100] bg-amber-500 px-4 py-1.5 text-center text-sm font-medium text-amber-950 shadow-sm"
    >
      {translate("app.offline_notice")}
    </div>
  );
}
