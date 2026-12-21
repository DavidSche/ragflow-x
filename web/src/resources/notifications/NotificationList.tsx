import { DataTable, List, ListLoadingBar, SelectInput } from "@/components/admin";
import { useNotify, useRecordContext, useRefresh, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Bell, Check } from "lucide-react";
import { api, unwrap, ApiError } from "../../lib/api";
import { NotificationSubscriptionPanel } from "./NotificationSubscriptionPanel";

interface NotificationRow {
  id: string;
  category: string;
  event_type: string;
  title: string;
  body: string;
  resource: string;
  resource_id: string;
  action_url: string;
  read_at?: string | null;
  created_at: string;
}

/** Route that marks one notification read (per-user; the caller is the scope). */
export const notificationReadPath = (id: string) => `/notifications/${id}/read`;

const categoryColor = (category: string) =>
  category === "approval"
    ? "destructive"
    : category === "sync"
      ? "secondary"
      : category === "quality"
        ? "default"
        : "outline";

const categoryLabelKey = (category: string) => `system.notification_category_${category}`;

const NotificationActions = () => {
  const record = useRecordContext<NotificationRow>();
  const notify = useNotify();
  const refresh = useRefresh();
  const t = useTranslate();
  if (!record || !record.id || record.read_at) return null;

  const markRead = async () => {
    try {
      await unwrap(api.post(notificationReadPath(record.id)));
      notify(t("system.notification_marked_read"), { type: "success" });
      refresh();
    } catch (error) {
      notify(
        error instanceof ApiError
          ? error.displayMessage
          : error instanceof Error
            ? error.message
            : t("system.notification_update_failed"),
        { type: "error" },
      );
    }
  };

  return (
    <Button size="sm" variant="outline" onClick={markRead} aria-label={t("system.notification_mark_read")}>
      <Check className="size-4" />
    </Button>
  );
};

const EmptyNotifications = () => {
  const t = useTranslate();
  return (
    <div className="flex flex-col items-center gap-3 rounded border border-dashed p-8 text-center">
      <Bell className="size-10 text-muted-foreground/50" />
      <p className="text-sm">{t("system.notification_empty")}</p>
    </div>
  );
};

export const NotificationList = () => {
  const t = useTranslate();
  const filters = [
    <SelectInput
      key="category"
      source="category"
      alwaysOn
      choices={[
        { id: "approval", name: t("system.notification_category_approval") },
        { id: "report", name: t("system.notification_category_report") },
        { id: "sync", name: t("system.notification_category_sync") },
        { id: "quality", name: t("system.notification_category_quality") },
      ]}
    />,
    <SelectInput
      key="unread"
      source="unread"
      alwaysOn
      choices={[{ id: "true", name: t("system.notification_unread_only") }]}
    />,
  ];

  return (
    <List perPage={20} filters={filters} aria-label={t("system.notification_title")}>
      <NotificationSubscriptionPanel />
      <ListLoadingBar />
      <DataTable aria-label={t("system.notification_data_table")} empty={<EmptyNotifications />}>
        <DataTable.Col
          source="created_at"
          label={t("system.notification_created_at")}
          render={(row) => new Date(row.created_at).toLocaleString()}
        />
        <DataTable.Col
          source="category"
          label={t("system.notification_category")}
          render={(row) => (
            <Badge variant={categoryColor(row.category)}>
              {t(categoryLabelKey(row.category), { defaultValue: row.category })}
            </Badge>
          )}
        />
        <DataTable.Col source="title" label={t("system.notification_title_col")} />
        <DataTable.Col source="body" label={t("system.notification_body")} className="hidden md:table-cell" />
        <DataTable.Col
          source="read_at"
          label={t("system.notification_read")}
          render={(row) => (row.read_at ? t("system.notification_read_yes") : t("system.notification_read_no"))}
        />
        <DataTable.Col label="">
          <NotificationActions />
        </DataTable.Col>
      </DataTable>
    </List>
  );
};
