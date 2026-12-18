import type { ResourceProps } from "ra-core";
import { Bell } from "lucide-react";
import { NotificationList } from "./NotificationList";

// User-level notification centre (doc/develop/419 row 6, G13 in doc/412).
// The resource is the caller's own inbox: the list is per-user by construction
// (the backend has no tenant-wide read), and marking a row read is `manage` on
// the caller's own row.
export const notifications: ResourceProps = {
  name: "notifications",
  list: NotificationList,
  icon: Bell,
};
