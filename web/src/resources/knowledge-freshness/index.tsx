import type { ResourceProps } from "ra-core";
import { TimerReset } from "lucide-react";
import { KnowledgeFreshnessPage } from "./KnowledgeFreshnessPage";

export const knowledgeFreshness: ResourceProps = {
  name: "knowledge-freshness",
  list: KnowledgeFreshnessPage,
  recordRepresentation: () => "知识更新",
  options: { label: "知识更新" },
  icon: TimerReset,
};
