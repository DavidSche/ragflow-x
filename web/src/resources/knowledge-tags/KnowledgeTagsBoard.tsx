import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { api, ApiError } from "../../lib/api";

interface Envelope<T> { code: number; data: T }
interface KnowledgeTag {
  id: string; name: string; description?: string; color?: string;
  dataset_count?: number; document_count?: number;
}
interface DatasetOption { id: string; name: string }

export const KnowledgeTagsBoard = () => {
  const t = useTranslate();
  const notify = useNotify();
  const { canAccess: canManage } = useCanAccess({ resource: "knowledge-tag", action: "manage" });
  const [tags, setTags] = useState<KnowledgeTag[]>([]);
  const [datasets, setDatasets] = useState<DatasetOption[]>([]);
  const [selected, setSelected] = useState("");
  const [name, setName] = useState("");
  const [color, setColor] = useState("#64748b");
  const [description, setDescription] = useState("");
  const [editing, setEditing] = useState<KnowledgeTag | null>(null);
  const [loading, setLoading] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const response = await api.get<Envelope<KnowledgeTag[]>>("/knowledge-tags");
      setTags(response.data.data ?? []);
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("knowledgeTags.load_failed"), { type: "error" });
    } finally {
      setLoading(false);
    }
  }, [notify, t]);

  useEffect(() => { void load(); }, [load]);

  const loadDatasets = (tagID: string) => {
    setSelected(tagID);
    if (!tagID) { setDatasets([]); return; }
    void api.get<Envelope<DatasetOption[]>>(`/knowledge-tags/${tagID}/datasets`)
      .then((response) => setDatasets(response.data.data ?? []))
      .catch((err) => notify(err instanceof ApiError ? err.displayMessage : t("knowledgeTags.load_failed"), { type: "error" }));
  };

  const save = async () => {
    if (!name.trim()) return;
    try {
      const payload = { name: name.trim(), color: color.trim(), description: description.trim() };
      if (editing) {
        await api.put(`/knowledge-tags/${editing.id}`, payload);
      } else {
        await api.post("/knowledge-tags", payload);
      }
      notify(t("knowledgeTags.saved"), { type: "success" });
      setEditing(null); setName(""); setDescription(""); setColor("#64748b");
      await load();
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("knowledgeTags.save_failed"), { type: "error" });
    }
  };

  const remove = async (tag: KnowledgeTag) => {
    try {
      await api.delete(`/knowledge-tags/${tag.id}`);
      if (selected === tag.id) { setSelected(""); setDatasets([]); }
      notify(t("knowledgeTags.deleted"), { type: "success" });
      await load();
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("knowledgeTags.delete_failed"), { type: "error" });
    }
  };

  return (
    <div className="space-y-4 p-4">
      <Card>
        <CardHeader><CardTitle>{t("knowledgeTags.title")}</CardTitle></CardHeader>
        <CardContent className="space-y-3">
          {canManage && (
            <div className="flex flex-wrap items-end gap-2">
              <Input aria-label={t("knowledgeTags.name")} placeholder={t("knowledgeTags.name")} value={name} onChange={(event) => setName(event.target.value)} />
              <Input aria-label={t("knowledgeTags.color")} className="w-28" value={color} onChange={(event) => setColor(event.target.value)} />
              <Input aria-label={t("knowledgeTags.description")} placeholder={t("knowledgeTags.description")} value={description} onChange={(event) => setDescription(event.target.value)} />
              <Button size="sm" onClick={() => void save()}>{editing ? t("ra.action.save") : t("knowledgeTags.create")}</Button>
              {editing && <Button size="sm" variant="outline" onClick={() => { setEditing(null); setName(""); setDescription(""); setColor("#64748b"); }}>{t("ra.action.cancel")}</Button>}
            </div>
          )}
          {loading ? <p className="text-sm text-muted-foreground">{t("ra.page.loading")}</p> : (
            <div className="divide-y rounded border">
              {tags.length === 0 && <p className="p-3 text-sm text-muted-foreground">{t("knowledgeTags.empty")}</p>}
              {tags.map((tag) => (
                <div key={tag.id} className="flex flex-wrap items-center gap-2 p-3">
                  <span className="size-3 rounded-full" style={{ backgroundColor: tag.color || "#64748b" }} />
                  <span className="font-medium">{tag.name}</span>
                  {tag.description && <span className="text-sm text-muted-foreground">{tag.description}</span>}
                  <span className="text-xs text-muted-foreground">{t("knowledgeTags.dataset_count")}: {tag.dataset_count ?? 0}</span>
                  <Button size="sm" variant="outline" onClick={() => loadDatasets(tag.id)}>{t("knowledgeTags.view_datasets")}</Button>
                  {canManage && (
                    <>
                      <Button size="sm" variant="outline" onClick={() => { setEditing(tag); setName(tag.name); setDescription(tag.description ?? ""); setColor(tag.color || "#64748b"); }}>{t("ra.action.edit")}</Button>
                      <Button size="sm" variant="destructive" onClick={() => void remove(tag)}>{t("ra.action.delete")}</Button>
                    </>
                  )}
                </div>
              ))}
            </div>
          )}
        </CardContent>
      </Card>
      {selected && (
        <Card>
          <CardHeader><CardTitle>{t("knowledgeTags.tagged_datasets")}</CardTitle></CardHeader>
          <CardContent>
            {datasets.length === 0 ? <p className="text-sm text-muted-foreground">{t("knowledgeTags.no_datasets")}</p> : (
              <ul className="list-disc space-y-1 pl-5 text-sm">{datasets.map((dataset) => <li key={dataset.id}>{dataset.name}</li>)}</ul>
            )}
          </CardContent>
        </Card>
      )}
    </div>
  );
};
