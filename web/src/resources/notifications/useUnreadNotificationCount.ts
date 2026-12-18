import { useQuery } from "@tanstack/react-query";
import { api, unwrap, type ApiEnvelope } from "../../lib/api";

/**
 * The sidebar badge count for the caller's own inbox (doc/develop/419 row 6,
 * G13). It is a separate query from the list so the badge does not pull the
 * whole page, and it refetches when the notifications page is marked read (the
 * page calls `queryClient.invalidateQueries` on the same key).
 */
export const UNREAD_NOTIFICATION_COUNT_KEY = ["notifications", "unread-count"] as const;

export function useUnreadNotificationCount() {
  return useQuery({
    queryKey: UNREAD_NOTIFICATION_COUNT_KEY,
    queryFn: async () => {
      const result = await unwrap<{ count?: number }>(
        api.get<ApiEnvelope<{ count?: number }>>("/notifications/unread-count"),
      );
      return typeof result?.count === "number" ? result.count : 0;
    },
    staleTime: 30_000,
    retry: false,
  });
}
