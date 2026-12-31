/**
 * DatasetShow – dataset detail page with documents and configuration panels.
 *
 * Sub-components are split into:
 * - dataset-types.ts       (types, utils)
 * - ConfigurationPanel.tsx  (dataset config editor)
 * - DocumentsPanel.tsx      (document list, upload, parse, chunks)
 */
import { Show } from "@/components/admin";
import { useRecordContext, useTranslate } from "ra-core";
import { ConfigurationPanel } from "./ConfigurationPanel";
import { DocumentsPanel } from "./DocumentsPanel";
import { DatasetConnectorsPanel } from "./DatasetConnectorsPanel";
import { DatasetChangeEventsPanel } from "./DatasetChangeEventsPanel";
import { PublishQueuePanel } from "./PublishQueuePanel";
import { PublishAttemptPanel } from "./PublishAttemptPanel";
import { RemovedSourcePanel } from "./RemovedSourcePanel";
import { DatasetFreshnessPanel } from "./DatasetFreshnessPanel";
import { SourceGovernancePanel } from "./SourceGovernancePanel";
import { KnowledgeCompilationPanel } from "./KnowledgeCompilationPanel";
import { KnowledgeGraphPanel } from "./KnowledgeGraphPanel";
import { RetrievalTestPanel } from "./RetrievalTestPanel";
import { DatasetTagsPanel } from "../knowledge-tags/DatasetTagsPanel";

export const DatasetShow = () => {
  const t = useTranslate();
  return (
  <Show aria-label={t("datasets.aria_dataset_detail")}>
    <DatasetDetail />
  </Show>
  );
};

const DatasetDetail = () => {
  const record = useRecordContext<{ name?: string }>();
  const t = useTranslate();
  return (
    <div className="space-y-2">
      <div className="text-sm text-muted-foreground">
        {t("datasets.name")}：{record?.name ?? "-"}
      </div>
      <DocumentsPanel />
      <DatasetConnectorsPanel />
      <DatasetChangeEventsPanel />
      {/* Staging gate: what is waiting to be published, and who may settle a refusal (§11.4). */}
      <PublishQueuePanel />
      {/* Publish attempts: the rows stuck inside the system, with no exit until a human speaks (doc/366). */}
      <PublishAttemptPanel />
      <DatasetFreshnessPanel />
      {/* Removed sources: the read side of restore (doc/363/371). Mounted here in doc/375 — the
          panel existed, was tested, and was imported below but never rendered, so the only console
          path to a restore was a curl. */}
      <RemovedSourcePanel />
      {/* Identity + ACL: the two surfaces that decide what retrieval may answer (§11.7/§11.8). */}
      <SourceGovernancePanel />
      <RetrievalTestPanel />
      <DatasetTagsPanel />
      <ConfigurationPanel />
      <KnowledgeGraphPanel />
      <KnowledgeCompilationPanel />
    </div>
  );
};
