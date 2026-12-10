import { useCallback, useEffect, useState } from "react";
import { useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { api, ApiError } from "@/lib/api";
import { TableMappingRow } from "./TableMappingRow";
import {
  editMapping,
  initialState,
  resetToSuggestion,
  toggleExpanded,
  type TableStepState,
  type TableSuggestion,
} from "./tableStepState";

interface Envelope<T> {
  code: number;
  data: T;
  message?: string;
}

type SuggestPayload = { tables?: TableSuggestion[] };

export type ConnectorTableAdoptResult = {
  table: string;
  estimated_rows?: number;
};

export interface ConnectorTableAdoptDialogProps {
  connectorId: string;
  /** The table being adopted; empty while the dialog is closed. */
  table: string;
  open: boolean;
  onClose: () => void;
  /** Called after the server accepted the table, so the panel can re-read the view. */
  onAdopted: (result: ConnectorTableAdoptResult) => void;
}

/**
 * ConnectorTableAdoptDialog – "纳入这张表" (doc/410 §3.4, §8.4, §12 P6).
 *
 * The mapping editor is the wizard's own row component, not a second one: a table
 * adopted here is published by the same code that publishes a table picked in the
 * wizard, and two editors would eventually disagree about which fields exist.
 *
 * The dialog asks for one decision, so it shows one table and offers one write. The
 * server validates it again — statically, and with the real probe unless the
 * operator unticks it — because the dialog only ever saw a suggestion, and a
 * suggestion is a claim about the catalog, not an answer about the rows.
 */
export function ConnectorTableAdoptDialog({
  connectorId,
  table,
  open,
  onClose,
  onAdopted,
}: ConnectorTableAdoptDialogProps) {
  const t = useTranslate();
  const notify = useNotify();
  const [step, setStep] = useState<TableStepState | null>(null);
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [probe, setProbe] = useState(true);

  const load = useCallback(async () => {
    if (!connectorId || !table) return;
    setLoading(true);
    setError(null);
    setStep(null);
    try {
      const res = await api.get<Envelope<SuggestPayload>>(
        `/connectors/${connectorId}/tables/suggest`,
        { params: { table } },
      );
      const suggestion = res.data.data?.tables?.[0];
      if (!suggestion) {
        setError(t("connectors.tables.adopt_no_suggestion"));
        return;
      }
      // The editor is what the operator came for, so the row starts expanded rather
      // than asking for a second click to see the fields it exists to show.
      const state = initialState([suggestion]);
      setStep({ ...state, rows: state.rows.map((row) => ({ ...row, expanded: true })) });
    } catch (err) {
      setError(err instanceof ApiError ? err.displayMessage : t("connectors.tables.adopt_failed"));
    } finally {
      setLoading(false);
    }
  }, [connectorId, table, t]);

  useEffect(() => {
    // `probe` is a per-dialog choice; a second table must not inherit the first one's
    // "skip the probe" tick.
    if (open) {
      setProbe(true);
      void load();
    }
  }, [open, load]);

  if (!open) return null;

  const row = step?.rows[0];
  const submit = async () => {
    if (!row) return;
    setSaving(true);
    setError(null);
    try {
      const res = await api.post<Envelope<ConnectorTableAdoptResult>>(`/connectors/${connectorId}/tables`, {
        table: row.table,
        mapping: row.mapping,
        probe,
      });
      if (res.data.code !== 0) {
        throw new ApiError(200, res.data.code, res.data.message || "request failed");
      }
      notify(t("connectors.tables.adopt_done", { table: row.table }), { type: "success" });
      onAdopted(res.data.data);
    } catch (err) {
      setError(err instanceof ApiError ? err.displayMessage : t("connectors.tables.adopt_failed"));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={(next) => (next ? undefined : onClose())}>
      <DialogContent className="sm:max-w-3xl" data-adopt-dialog={table}>
        <DialogHeader>
          <DialogTitle>{t("connectors.tables.adopt_title", { table })}</DialogTitle>
        </DialogHeader>
        <p className="text-sm text-muted-foreground">{t("connectors.tables.adopt_hint")}</p>
        {error ? (
          <div role="alert" className="rounded border border-destructive/40 bg-destructive/5 p-3 text-sm">
            {error}
          </div>
        ) : null}
        {loading ? (
          <div className="rounded border p-4 text-sm text-muted-foreground">
            {t("connectors.tables.adopt_loading")}
          </div>
        ) : null}
        {row ? (
          <div className="overflow-auto rounded border">
            <table className="w-full text-sm">
              <thead className="bg-muted/80 text-left text-xs">
                <tr>
                  <th className="p-2">{t("connectors.wizard.tables.col_table")}</th>
                  <th className="p-2">{t("connectors.wizard.tables.col_rows")}</th>
                  <th className="p-2">{t("connectors.wizard.tables.col_identity")}</th>
                  <th className="p-2">{t("connectors.wizard.tables.col_content")}</th>
                  <th className="p-2">{t("connectors.wizard.tables.col_timestamp")}</th>
                  <th className="p-2" />
                </tr>
              </thead>
              <tbody>
                <TableMappingRow
                  row={row}
                  homogeneousCount={0}
                  onToggleSelected={() => undefined}
                  onToggleExpanded={() => setStep((prev) => (prev ? toggleExpanded(prev, row.table) : prev))}
                  onEdit={(patch) => setStep((prev) => (prev ? editMapping(prev, row.table, patch) : prev))}
                  onReset={() => setStep((prev) => (prev ? resetToSuggestion(prev, row.table) : prev))}
                  onApplyHomogeneous={() => undefined}
                />
              </tbody>
            </table>
          </div>
        ) : null}
        <label className="flex items-start gap-2 text-sm">
          <Checkbox
            checked={probe}
            data-adopt-probe
            onCheckedChange={(checked) => setProbe(checked === true)}
          />
          <span>
            {t("connectors.tables.adopt_probe")}
            <span className="mt-0.5 block text-xs text-muted-foreground">
              {t("connectors.tables.adopt_probe_hint")}
            </span>
          </span>
        </label>
        <DialogFooter>
          <Button variant="outline" onClick={onClose} disabled={saving}>
            {t("connectors.tables.cancel")}
          </Button>
          <Button onClick={() => void submit()} disabled={saving || !row} data-adopt-submit>
            {saving ? t("connectors.tables.adopt_saving") : t("connectors.tables.adopt_submit")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
