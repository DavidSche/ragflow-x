import { useEffect, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { api, ApiError } from "../../lib/api";

interface Envelope<T> { code: number; data: T }
interface Tag { id: string; name: string; color?: string }

interface Props {
  title: string;
  loadPath: string;
  savePath: string;
  onClose: () => void;
  onSaved?: () => void;
}

/** Reusable tag checklist backed by GET /knowledge-tags and GET/PUT tag endpoints. */
export function TagChecklistDialog({ title, loadPath, savePath, onClose, onSaved }: Props) {
  const t = useTranslate();
  const notify = useNotify();
  const { canAccess: canManage } = useCanAccess({ resource: "knowledge-tag", action: "manage" });
  const [tags, setTags] = useState<Tag[]>([]);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [loading, setLoading] = useState(false);

  useEffect(() => {
    let active = true;
    setLoading(true);
    Promise.all([
      api.get<Envelope<Tag[]>>("/knowledge-tags"),
      api.get<Envelope<Tag[]>>(loadPath),
    ]).then(([all, current]) => {
      if (!active) return;
      setTags(all.data.data ?? []);
      setSelected(new Set((current.data.data ?? []).map((tag) => tag.id)));
    }).catch((err) => {
      if (active) notify(err instanceof ApiError ? err.displayMessage : t("knowledgeTags.load_failed"), { type: "error" });
    }).finally(() => {
      if (active) setLoading(false);
    });
    return () => { active = false; };
  }, [loadPath, notify, t]);

  const toggle = (id: string) => {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id); else next.add(id);
      return next;
    });
  };

  const save = async () => {
    try {
      await api.put(savePath, { tag_ids: Array.from(selected) });
      notify(t("knowledgeTags.saved"), { type: "success" });
      onSaved?.();
      onClose();
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("knowledgeTags.save_failed"), { type: "error" });
    }
  };

  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose(); }}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader><DialogTitle>{title}</DialogTitle></DialogHeader>
        {loading ? <p className="text-sm text-muted-foreground">{t("ra.page.loading")}</p> : (
          <div className="max-h-80 space-y-1 overflow-y-auto">
            {tags.length === 0 && <p className="text-sm text-muted-foreground">{t("knowledgeTags.empty")}</p>}
            {tags.map((tag) => (
              <label key={tag.id} className="flex cursor-pointer items-center gap-2 rounded p-1.5 text-sm hover:bg-muted/40">
                <input type="checkbox" checked={selected.has(tag.id)} disabled={!canManage} onChange={() => toggle(tag.id)} />
                <span className="size-2.5 rounded-full" style={{ backgroundColor: tag.color || "#64748b" }} />
                {tag.name}
              </label>
            ))}
          </div>
        )}
        <div className="flex justify-end gap-2">
          <Button size="sm" variant="outline" onClick={onClose}>{t("ra.action.cancel")}</Button>
          {canManage && <Button size="sm" onClick={() => void save()}>{t("ra.action.save")}</Button>}
        </div>
      </DialogContent>
    </Dialog>
  );
}
