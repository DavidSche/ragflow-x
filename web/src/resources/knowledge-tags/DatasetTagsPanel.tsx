import { useState } from "react";
import { useCanAccess, useRecordContext, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { TagChecklistDialog } from "./TagChecklistDialog";

/** Dataset-level knowledge tags (G3); authorization resolves through DataScope. */
export function DatasetTagsPanel() {
  const t = useTranslate();
  const record = useRecordContext<{ id?: string }>();
  const { canAccess: canRead } = useCanAccess({ resource: "knowledge-tag", action: "read" });
  const { canAccess: canManage } = useCanAccess({ resource: "knowledge-tag", action: "manage" });
  const [open, setOpen] = useState(false);
  const [nonce, setNonce] = useState(0);
  if (!record?.id || canRead !== true) return null;
  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between">
        <CardTitle className="text-base">{t("knowledgeTags.dataset_tags_title")}</CardTitle>
        {canManage && <Button size="sm" variant="outline" onClick={() => setOpen(true)}>{t("knowledgeTags.manage")}</Button>}
      </CardHeader>
      <CardContent>
        <p key={nonce} className="text-xs text-muted-foreground">{t("knowledgeTags.dataset_tags_hint")}</p>
        {open && (
          <TagChecklistDialog
            title={t("knowledgeTags.dataset_tags_title")}
            loadPath={`/datasets/${record.id}/tags`}
            savePath={`/datasets/${record.id}/tags`}
            onClose={() => setOpen(false)}
            onSaved={() => setNonce((value) => value + 1)}
          />
        )}
      </CardContent>
    </Card>
  );
}
