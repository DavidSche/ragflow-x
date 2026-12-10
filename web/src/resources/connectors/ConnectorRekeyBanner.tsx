import { useCallback, useEffect, useState } from "react";
import { useNotify, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { api, ApiError } from "@/lib/api";

export type ConnectorRekeySample = { from: string; to: string };

/** GET/POST `/connectors/:id/rekey` (doc/410 §4.3). */
export type ConnectorRekeyPreview = {
  needs_rekey: boolean;
  approved_at?: string;
  required: boolean;
  from_prefix?: string;
  to_prefix?: string;
  tables?: string[];
  will_tombstone: number;
  will_publish: number;
  attributed?: boolean;
  estimated_unsearchable_seconds: number;
  sample?: ConnectorRekeySample[];
};

interface Envelope<T> {
  code: number;
  data: T;
  message?: string;
}

/**
 * ConnectorRekeyBanner – the one approval that lets a v2 binding move documents to
 * their table-scoped keys (doc/410 §4.3, §9.2).
 *
 * It is a banner rather than a settings field because of what it costs: an approved
 * re-key retires every document still under the old identity and republishes it, and
 * between the two the dataset answers from neither. So the numbers come first, the
 * sample keys come with them, and the confirmation is a separate click inside the
 * preview dialog — a button that both explains and does would be the wrong shape for
 * something that makes documents unsearchable for a while.
 *
 * `required` is a different statement from `needs_rekey`: a v2 binding refuses to run
 * until it is approved, while a v1 binding keeps publishing under its own keys and the
 * numbers are only the offer to upgrade.
 */
export function ConnectorRekeyBanner({ connectorId, canManage }: { connectorId: string; canManage: boolean }) {
  const t = useTranslate();
  const notify = useNotify();
  const [preview, setPreview] = useState<ConnectorRekeyPreview | null>(null);
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    if (!connectorId) return;
    try {
      const res = await api.get<Envelope<ConnectorRekeyPreview>>(`/connectors/${connectorId}/rekey`);
      if (res.data.code !== 0) {
        throw new ApiError(200, res.data.code, res.data.message || "request failed");
      }
      setPreview(res.data.data ?? null);
    } catch (err) {
      // A banner that fails to read its own numbers must not pretend there is nothing
      // to do: silence here would hide the block on a v2 binding that cannot run.
      setError(err instanceof ApiError ? err.displayMessage : t("connectors.rekey.load_failed"));
    }
  }, [connectorId, t]);

  useEffect(() => {
    void load();
  }, [load]);

  const confirm = async () => {
    setBusy(true);
    try {
      const res = await api.post<Envelope<ConnectorRekeyPreview>>(`/connectors/${connectorId}/rekey`, {
        confirm: true,
      });
      if (res.data.code !== 0) {
        throw new ApiError(200, res.data.code, res.data.message || "request failed");
      }
      setPreview(res.data.data ?? preview);
      setOpen(false);
      notify(t("connectors.rekey.confirmed"), { type: "success" });
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("connectors.action_failed"), { type: "error" });
    } finally {
      setBusy(false);
    }
  };

  if (error && !preview) {
    return (
      <div role="alert" className="rounded border border-destructive/40 bg-destructive/5 p-3 text-sm">
        {error}
      </div>
    );
  }
  if (!preview || !preview.needs_rekey) return null;
  const approved = Boolean(preview.approved_at);

  return (
    <section
      className="space-y-2 rounded border border-amber-400/60 bg-amber-50 p-3 text-sm dark:bg-amber-950/20"
      aria-label={t("connectors.rekey.title")}
      data-rekey-banner={preview.required ? "required" : "optional"}
    >
      <div className="flex flex-wrap items-center gap-2">
        <p className="font-medium">{t("connectors.rekey.title")}</p>
        {preview.required ? (
          <Badge variant="destructive">{t("connectors.rekey.blocking")}</Badge>
        ) : (
          <Badge variant="secondary">{t("connectors.rekey.optional")}</Badge>
        )}
        {approved ? <Badge variant="outline">{t("connectors.rekey.approved")}</Badge> : null}
      </div>
      <p className="text-xs text-muted-foreground">
        {t("connectors.rekey.summary", { count: preview.will_tombstone })}
      </p>
      {approved ? <p className="text-xs text-muted-foreground">{t("connectors.rekey.pending_run")}</p> : null}
      {canManage ? (
        <Button size="sm" variant="outline" onClick={() => setOpen(true)} disabled={busy || approved}>
          {approved ? t("connectors.rekey.confirmed_label") : t("connectors.rekey.preview")}
        </Button>
      ) : null}

      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>{t("connectors.rekey.dialog_title")}</DialogTitle>
          </DialogHeader>
          <div className="space-y-3 text-sm">
            <dl className="grid grid-cols-2 gap-x-4 gap-y-1">
              <dt className="text-muted-foreground">{t("connectors.rekey.will_tombstone")}</dt>
              <dd data-rekey-field="will_tombstone">{preview.will_tombstone}</dd>
              <dt className="text-muted-foreground">{t("connectors.rekey.will_publish")}</dt>
              <dd data-rekey-field="will_publish">{preview.will_publish}</dd>
              <dt className="text-muted-foreground">{t("connectors.rekey.unsearchable")}</dt>
              <dd data-rekey-field="unsearchable">{preview.estimated_unsearchable_seconds}</dd>
              <dt className="text-muted-foreground">{t("connectors.rekey.from_prefix")}</dt>
              <dd className="break-all font-mono text-xs">{preview.from_prefix || "—"}</dd>
              <dt className="text-muted-foreground">{t("connectors.rekey.to_prefix")}</dt>
              <dd className="break-all font-mono text-xs">
                {preview.to_prefix || (preview.tables ?? []).join(", ") || "—"}
              </dd>
            </dl>
            {preview.sample?.length ? (
              <div>
                <p className="font-medium">{t("connectors.rekey.sample_title")}</p>
                <ul className="mt-1 space-y-1">
                  {preview.sample.map((pair) => (
                    <li key={pair.from} className="break-all font-mono text-xs" data-rekey-sample={pair.from}>
                      <span className="text-muted-foreground">{pair.from}</span> → {pair.to}
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}
            <p className="text-xs text-muted-foreground">{t("connectors.rekey.warning")}</p>
          </div>
          <DialogFooter>
            <Button size="sm" variant="outline" onClick={() => setOpen(false)} disabled={busy}>
              {t("connectors.wizard.cancel")}
            </Button>
            <Button size="sm" variant="destructive" onClick={() => void confirm()} disabled={busy}>
              {t("connectors.rekey.confirm")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </section>
  );
}
