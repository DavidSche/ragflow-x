import { useEffect, useState } from "react";
import { useNotify, useTranslate } from "ra-core";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { Checkbox } from "@/components/ui/checkbox";
import { api, ApiError } from "@/lib/api";
import { approvalHoldFromResponse } from "@/lib/approval-hold";

export interface ConnectorDeleteDialogProps {
  open: boolean;
  connectorId: string;
  connectorName: string;
  onClose: () => void;
  /** Called once the server accepted the delete (or held it for approval). */
  onDeleted: () => void;
}

/**
 * ConnectorDeleteDialog – "删除连接器" with its one real consequence spelled out.
 *
 * Deleting a binding stops future syncs, and says nothing about what it already
 * published. That silence used to be a second delete nobody could perform: a source
 * removed and re-created came back as a duplicate copy of every document, and one
 * withdrawn binding could only be taken down by hand (doc/225 F4, doc/306 §8.6).
 *
 * So the dialog asks the two outcomes as a checkbox rather than deciding either way:
 * leave the documents searchable (the default — a delete that silently unpublishes
 * verified material is the surprising one), or take them down with the binding. The
 * server does the same two things, and the wording of each is what the operator is
 * agreeing to.
 */
export function ConnectorDeleteDialog({
  open,
  connectorId,
  connectorName,
  onClose,
  onDeleted,
}: ConnectorDeleteDialogProps) {
  const t = useTranslate();
  const notify = useNotify();
  const [withdraw, setWithdraw] = useState(false);
  const [busy, setBusy] = useState(false);

  // Reopening the dialog must not remember the previous answer: the checkbox is a
  // decision about this delete, and one that stays ticked is a decision nobody made.
  useEffect(() => {
    if (open) {
      setWithdraw(false);
      setBusy(false);
    }
  }, [open]);

  const remove = async () => {
    setBusy(true);
    try {
      const res = await api.delete(`/connectors/${connectorId}`, {
        params: withdraw ? { withdraw_documents: true } : {},
      });
      if (approvalHoldFromResponse(res)) {
        notify(t("connectors.approval_pending"), { type: "info" });
      } else {
        notify(t("connectors.deleted"), { type: "success" });
      }
      onDeleted();
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("connectors.delete_failed"), { type: "error" });
    } finally {
      setBusy(false);
      onClose();
    }
  };

  return (
    <ConfirmDialog
      open={open}
      onOpenChange={(next) => (next ? undefined : onClose())}
      title={t("connectors.delete_title")}
      message={t("connectors.delete_message", { name: connectorName })}
      confirmLabel={t("connectors.delete")}
      cancelLabel={t("connectors.wizard.cancel")}
      loading={busy}
      onConfirm={() => void remove()}
    >
      <label className="flex items-start gap-2 rounded border p-3 text-sm">
        <Checkbox
          checked={withdraw}
          data-delete-withdraw
          disabled={busy}
          onCheckedChange={(checked) => setWithdraw(checked === true)}
        />
        <span>
          {t("connectors.delete_withdraw")}
          <span className="mt-0.5 block text-xs text-muted-foreground">
            {t("connectors.delete_withdraw_hint")}
          </span>
        </span>
      </label>
    </ConfirmDialog>
  );
}
