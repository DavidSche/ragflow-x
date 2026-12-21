import { useEffect, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useNotify, useTranslate } from "ra-core";
import { Switch } from "@/components/ui/switch";
import { api, unwrap, ApiError, type ApiEnvelope } from "../../lib/api";
import { UNREAD_NOTIFICATION_COUNT_KEY } from "./useUnreadNotificationCount";

interface SubscriptionView {
  categories: string[];
  channels: string[];
  switches: Record<string, boolean>;
  explicit: Record<string, boolean>;
}

const CATEGORY_KEY: Record<string, string> = {
  approval: "system.notification_category_approval",
  report: "system.notification_category_report",
  sync: "system.notification_category_sync",
  quality: "system.notification_category_quality",
};

const CHANNEL_KEY: Record<string, string> = {
  site: "system.notification_channel_site",
  digest: "system.notification_channel_digest",
};

/**
 * The eight switches of the user-level notification centre: four categories
 * (approval / report / sync / quality) × two channels (site / daily digest).
 * The backend defaults every switch to on; this panel only ever writes the
 * ones the user flips.
 */
export function NotificationSubscriptionPanel() {
  const t = useTranslate();
  const notify = useNotify();
  const queryClient = useQueryClient();
  const [view, setView] = useState<SubscriptionView | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  useEffect(() => {
    let alive = true;
    (async () => {
      try {
        const result = await unwrap<SubscriptionView>(
          api.get<ApiEnvelope<SubscriptionView>>("/notifications/subscriptions"),
        );
        if (alive && result) setView(result);
      } catch {
        /* the panel stays hidden; the list below is still usable */
      }
    })();
    return () => {
      alive = false;
    };
  }, []);

  if (!view) return null;

  const flip = async (key: string, next: boolean) => {
    setBusy(key);
    try {
      const result = await unwrap<SubscriptionView>(
        api.put<ApiEnvelope<SubscriptionView>>("/notifications/subscriptions", { switches: { [key]: next } }),
      );
      if (result) setView(result);
      await queryClient.invalidateQueries({ queryKey: UNREAD_NOTIFICATION_COUNT_KEY });
    } catch (error) {
      notify(
        error instanceof ApiError
          ? error.displayMessage
          : error instanceof Error
            ? error.message
            : t("system.notification_update_failed"),
        { type: "error" },
      );
    } finally {
      setBusy(null);
    }
  };

  return (
    <section aria-label={t("system.notification_subscription_title")} className="rounded border p-4">
      <h3 className="mb-3 text-sm font-medium">{t("system.notification_subscription_title")}</h3>
      <div className="grid gap-3 md:grid-cols-4">
        {view.categories.map((category) => (
          <div key={category} className="space-y-2">
            <div className="text-sm font-medium">{t(CATEGORY_KEY[category] ?? category)}</div>
            {view.channels.map((channel) => {
              const key = `${category}:${channel}`;
              return (
                <label key={key} className="flex items-center justify-between gap-2 text-sm">
                  <span>{t(CHANNEL_KEY[channel] ?? channel)}</span>
                  <Switch
                    checked={!!view.switches[key]}
                    disabled={busy === key}
                    onCheckedChange={(next) => flip(key, next)}
                    aria-label={key}
                  />
                </label>
              );
            })}
          </div>
        ))}
      </div>
    </section>
  );
}
