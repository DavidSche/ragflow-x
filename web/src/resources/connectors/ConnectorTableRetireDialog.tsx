import { useCallback, useEffect, useState } from "react";
import { useNotify, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { api, ApiError } from "@/lib/api";

interface Envelope<T> {
  code: number;
  data: T;
  message?: string;
}

export type ConnectorTableRetireRow = { table: string; documents: number; missing?: boolean };

/** GET `/connectors/:id/tables/retire` (doc/410 §3.4). */
export type ConnectorTableRetirePreview = {
  tables?: ConnectorTableRetireRow[];
  live_documents?: number;
  documents?: number;
  mass_removal_required?: boolean;
  refusal?: string;
};

export type ConnectorTableRetireResult = {
  tables?: string[];
  tombstoned?: number;
  mass_removal_approved?: boolean;
};

export interface ConnectorTableRetireDialogProps {
  connectorId: string;
  /** The table being retired; empty while the dialog is closed. */
  table: string;
  open: boolean;
  onClose: () => void;
  /** Called after the server retired the table, so the panel can re-read the view. */
  onRetired: (result: ConnectorTableRetireResult) => void;
}

/**
 * ConnectorTableRetireDialog – "下线这张表" (doc/410 §3.4, §8.4, §12 P6).
 *
 * Retiring a table does two things at once — it stops publishing from the table and
 * it tombstones the documents the table already produced — so the dialog shows the
 * two numbers that make the second half concrete (this table's live documents, and
 * the dataset's), and asks for a second, separate word when the removal is large
 * enough that the server would refuse it without one.
 *
 * The preview and the write are computed by the same rule on the server, so the
 * checkbox appears exactly when the request would be refused without it: a dialog
 * that guessed would either hide a required approval or demand a needless one.
 */
export function ConnectorTableRetireDialog({
  connectorId,
  table,
  open,
  onClose,
  onRetired,
}: ConnectorTableRetireDialogProps) {
  const t = useTranslate();
  const notify = useNotify();
  const [preview, setPreview] = useState<ConnectorTableRetirePreview | null>(null);
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [approved, setApproved] = useState(false);

  // `keepError` is for the re-read after a refused write: the refusal is the answer
  // the operator needs to see, and the refresh that follows it must not erase it.
  const load = useCallback(async (options: { keepError?: boolean } = {}) => {
    if (!connectorId || !table) return;
    setLoading(true);
    if (!options.keepError) setError(null);
    setApproved(false);
    try {
      const res = await api.get<Envelope<ConnectorTableRetirePreview>>(
        `/connectors/${connectorId}/tables/retire`,
        { params: { table } },
      );
      if (res.data.code !== 0) {
        throw new ApiError(200, res.data.code, res.data.message || "request failed");
      }
      setPreview(res.data.data ?? {});
    } catch (err) {
      setError(err instanceof ApiError ? err.displayMessage : t("connectors.tables.retire_failed"));
    } finally {
      setLoading(false);
    }
  }, [connectorId, table, t]);

  useEffect(() => {
    if (open) void load();
  }, [open, load]);

  const required = preview?.mass_removal_required === true;
  const blocked = error !== null || loading || saving || (required && !approved);

  const submit = async () => {
    setSaving(true);
    setError(null);
    try {
      const res = await api.post<Envelope<ConnectorTableRetireResult>>(
        `/connectors/${connectorId}/tables/retire`,
        { tables: [table], mass_removal_approved: required ? approved : false },
      );
      if (res.data.code !== 0) {
        throw new ApiError(200, res.data.code, res.data.message || "request failed");
      }
      notify(
        t("connectors.tables.retire_done", { table, count: res.data.data?.tombstoned ?? 0 }),
        { type: "success" },
      );
      onRetired(res.data.data ?? {});
    } catch (err) {
      // The refusal is a real answer, not a failed click: the server recomputes the
      // rule at write time, and a dataset that grew between the preview and the
      // confirmation can turn a small removal into one that needs the second word.
      setError(err instanceof ApiError ? err.displayMessage : t("connectors.tables.retire_failed"));
      setApproved(false);
      void load({ keepError: true });
    } finally {
      setSaving(false);
    }
  };

  if (!open) return null;

  const row = preview?.tables?.find((item) => item.table === table);

  return (
    <Dialog open={open} onOpenChange={(next) => (next ? undefined : onClose())}>
      <DialogContent className="sm:max-w-xl" data-retire-dialog={table}>
        <DialogHeader>
          <DialogTitle>{t("connectors.tables.retire_title", { table })}</DialogTitle>
        </DialogHeader>
        <p className="text-sm text-muted-foreground">{t("connectors.tables.retire_hint")}</p>
        {error ? (
          <div role="alert" className="rounded border border-destructive/40 bg-destructive/5 p-3 text-sm">
            {error}
          </div>
        ) : null}
        {loading ? (
          <div className="rounded border p-4 text-sm text-muted-foreground">
            {t("connectors.tables.retire_loading")}
          </div>
        ) : null}
        {preview ? (
          <dl className="grid grid-cols-2 gap-x-4 gap-y-1 rounded border p-3 text-sm">
            <dt className="text-muted-foreground">{t("connectors.tables.docs")}</dt>
            <dd data-retire-documents={row?.documents ?? 0}>{row?.documents ?? 0}</dd>
            <dt className="text-muted-foreground">{t("connectors.tables.retire_live")}</dt>
            <dd data-retire-live={preview.live_documents ?? 0}>{preview.live_documents ?? 0}</dd>
            {row?.missing ? (
              <>
                <dt className="text-muted-foreground">{t("connectors.tables.retire_reason")}</dt>
                <dd>
                  <Badge variant="destructive">{t("connectors.tables.drift_table_missing")}</Badge>
                </dd>
              </>
            ) : null}
          </dl>
        ) : null}
        <p className="text-sm">
          {t("connectors.tables.retire_summary", {
            count: preview?.documents ?? 0,
            live: preview?.live_documents ?? 0,
          })}
        </p>
        {required ? (
          <label className="flex items-start gap-2 rounded border border-destructive/40 bg-destructive/5 p-3 text-sm">
            <Checkbox
              checked={approved}
              data-retire-approve
              onCheckedChange={(checked) => setApproved(checked === true)}
            />
            <span>
              {t("connectors.tables.retire_approve")}
              {preview?.refusal ? (
                <span className="mt-0.5 block text-xs text-destructive" data-retire-refusal>
                  {preview.refusal}
                </span>
              ) : null}
            </span>
          </label>
        ) : null}
        <DialogFooter>
          <Button variant="outline" onClick={onClose} disabled={saving}>
            {t("connectors.tables.cancel")}
          </Button>
          <Button variant="destructive" onClick={() => void submit()} disabled={blocked} data-retire-submit>
            {saving ? t("connectors.tables.retire_saving") : t("connectors.tables.retire_submit")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
