import { useState } from "react";
import { Link } from "react-router-dom";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { useQueryClient } from "@tanstack/react-query";
import { DataTable, List, ListLoadingBar, SelectInput } from "@/components/admin";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { api, ApiError } from "@/lib/api";
import { ConnectorDeleteDialog } from "./ConnectorDeleteDialog";
import { ConnectorWizardDialog } from "./ConnectorWizardDialog";
import { approvalHoldFromResponse } from "@/lib/approval-hold";

export type ConnectorRow = {
  id: string;
  name?: string;
  provider?: string;
  adapter_kind?: string;
  credential_version?: number;
  target_dataset_id?: string;
  schedule_kind?: string;
  schedule_value?: number;
  schedule_tz_offset_min?: number;
  enabled?: boolean;
  status?: string;
  last_run_at?: string;
  last_run_status?: string;
  has_credential?: boolean;
  created_by?: string;
};

type StatusVariant = "default" | "secondary" | "destructive" | "outline";

const statusVariant = (status?: string): StatusVariant => {
  if (status === "idle") return "default";
  if (status === "degraded") return "destructive";
  return "outline";
};

const scheduleLabel = (
  row: ConnectorRow,
  t: (key: string, options?: Record<string, unknown>) => string,
): string => {
  if (row.schedule_kind === "interval") {
    return t("connectors.schedule_every_minutes", { count: row.schedule_value ?? 0 });
  }
  if (row.schedule_kind === "daily") {
    const minutes = ((row.schedule_value ?? 0) + (row.schedule_tz_offset_min ?? 0) + 1440) % 1440;
    const hh = String(Math.floor(minutes / 60)).padStart(2, "0");
    const mm = String(minutes % 60).padStart(2, "0");
    return t("connectors.schedule_at_local", { time: `${hh}:${mm}` });
  }
  return t("connectors.schedule_manual");
};

/**
 * The delete confirmation lives at the list level, not inside the row: a dialog
 * rendered from a table cell is one row's dialog, and the row re-renders (filter,
 * refresh, focus) faster than a human can answer it — it closed itself before it
 * could be read. One dialog for the list, holding which row it is about.
 */
function ConnectorRowActions({
  row,
  onDelete,
}: {
  row: ConnectorRow;
  onDelete: (row: ConnectorRow) => void;
}) {
  const t = useTranslate();
  const notify = useNotify();
  const qc = useQueryClient();
  const { canAccess: canManage } = useCanAccess({ resource: "connector", action: "manage" });
  const [pending, setPending] = useState<string | null>(null);

  const refresh = () => qc.invalidateQueries({ queryKey: ["connectors"] });

  const run = async (row: ConnectorRow, action: "sync" | "enable" | "disable" | "preview") => {
    setPending(`${row.id}:${action}`);
    try {
      if (action === "preview") {
        const res = await api.post(`/connectors/${row.id}/preview`, { limit: 20 });
        const data = res.data?.data as
          | { added?: number; changed?: number; deleted?: number; skipped?: number }
          | undefined;
        notify(
          t("connectors.preview_result", {
            added: data?.added ?? 0,
            changed: data?.changed ?? 0,
            deleted: data?.deleted ?? 0,
            skipped: data?.skipped ?? 0,
          }),
          { type: "info" },
        );
      } else {
        const res = await api.post(`/connectors/${row.id}/${action}`, {});
        if (approvalHoldFromResponse(res)) {
          notify(t("connectors.approval_pending"), { type: "info" });
        } else {
          notify(t(`connectors.${action}_queued`), { type: "success" });
        }
        await refresh();
      }
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("connectors.action_failed"), { type: "error" });
    } finally {
      setPending(null);
    }
  };

  return (
    // 整行可点：点这一行的任何地方都会进详情页（数据表的 rowClick）。动作区必须把点击
    // 挡住，否则点「删除」先把自己送到详情页，确认框跟着页面一起消失 —— 列表上的删除
    // 从来没生效过，而没人看得出来，因为页面看起来正常地跳转了。
    <div
      className="flex flex-wrap gap-1"
      onClick={(e) => e.stopPropagation()}
      onKeyDown={(e) => e.stopPropagation()}
    >
      <Button size="sm" variant="ghost" asChild>
        <Link to={`/connectors/${row.id}/show`}>{t("connectors.detail")}</Link>
      </Button>
      {canManage ? (
        <>
          <Button
            size="sm"
            variant="outline"
            disabled={pending !== null}
            onClick={() => void run(row, "preview")}
          >
            {t("connectors.preview")}
          </Button>
          <Button
            size="sm"
            variant="outline"
            disabled={pending !== null}
            onClick={() => void run(row, "sync")}
          >
            {t("connectors.sync_now")}
          </Button>
          <Button
            size="sm"
            variant="ghost"
            disabled={pending !== null}
            onClick={() => void run(row, row.enabled === false || row.status === "disabled" ? "enable" : "disable")}
          >
            {row.enabled === false || row.status === "disabled"
              ? t("connectors.enable")
              : t("connectors.disable")}
          </Button>
          <Button size="sm" variant="ghost" onClick={() => onDelete(row)}>
            {t("connectors.delete")}
          </Button>
        </>
      ) : null}
    </div>
  );
}

/**
 * ConnectorList – connector bindings with status, schedule, last run and the
 * scoped operations (preview/sync/disable/delete). Runs on the shared
 * ra-core List so pagination/filtering match the rest of the console (doc/225
 * §11.2). The per-row actions receive the row through the DataTable render prop.
 */
export function ConnectorList() {
  const t = useTranslate();
  const qc = useQueryClient();
  const [confirmDelete, setConfirmDelete] = useState<ConnectorRow | null>(null);
  const filters = [
    <SelectInput
      source="status"
      key="status"
      label={t("connectors.status")}
      choices={[
        { id: "idle", name: t("connectors.status_idle") },
        { id: "degraded", name: t("connectors.status_degraded") },
        { id: "disabled", name: t("connectors.status_disabled") },
      ]}
    />,
  ];

  return (
    <List
      perPage={20}
      filters={filters}
      actions={
        <div className="flex gap-2">
          <ConnectorWizardDialog />
        </div>
      }
      aria-label={t("connectors.list_title")}
    >
      <ListLoadingBar />
      <DataTable
        aria-label={t("connectors.data_table")}
        empty={
          <div className="p-6 text-center text-sm text-muted-foreground">{t("connectors.empty")}</div>
        }
      >
        <DataTable.Col
          source="name"
          label={t("connectors.name")}
          render={(row: ConnectorRow) => (
            <Link className="font-medium underline-offset-2 hover:underline" to={`/connectors/${row.id}/show`}>
              {row.name || row.id}
            </Link>
          )}
        />
        <DataTable.Col source="provider" label={t("connectors.provider")} />
        <DataTable.Col
          source="status"
          label={t("connectors.status")}
          render={(row: ConnectorRow) => (
            <Badge variant={statusVariant(row.status)}>{t(`connectors.status_${row.status ?? "idle"}`)}</Badge>
          )}
        />
        <DataTable.Col
          source="schedule_kind"
          label={t("connectors.schedule")}
          className="hidden md:table-cell"
          render={(row: ConnectorRow) => scheduleLabel(row, t)}
        />
        <DataTable.Col
          source="last_run_at"
          label={t("connectors.last_run")}
          className="hidden lg:table-cell"
          render={(row: ConnectorRow) =>
            row.last_run_at ? new Date(row.last_run_at).toLocaleString() : "—"
          }
        />
        <DataTable.Col source="target_dataset_id" label={t("connectors.target_dataset")} className="hidden xl:table-cell" />
        <DataTable.Col
          source="id"
          label={t("connectors.actions")}
          render={(row: ConnectorRow) => <ConnectorRowActions row={row} onDelete={setConfirmDelete} />}
        />
      </DataTable>
      <ConnectorDeleteDialog
        open={confirmDelete !== null}
        connectorId={confirmDelete?.id ?? ""}
        connectorName={confirmDelete?.name ?? confirmDelete?.id ?? ""}
        onClose={() => setConfirmDelete(null)}
        onDeleted={() => void qc.invalidateQueries({ queryKey: ["connectors"] })}
      />
    </List>
  );
}
