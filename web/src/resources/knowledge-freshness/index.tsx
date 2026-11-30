import type { ResourceProps } from "ra-core";
import { TimerReset } from "lucide-react";
import { KnowledgeFreshnessBoard } from "./KnowledgeFreshnessBoard";

export const knowledgeFreshness: ResourceProps = {
  name: "knowledge-freshness",
  list: KnowledgeFreshnessBoard,
  recordRepresentation: () => "知识更新",
  options: { label: "知识更新" },
  icon: TimerReset,
};
