import type { ResourceProps } from "ra-core";
import { TimerReset } from "lucide-react";
import { KnowledgeFreshnessPage } from "./KnowledgeFreshnessPage";

export const knowledgeFreshness: ResourceProps = {
  name: "knowledge-freshness",
  list: KnowledgeFreshnessPage,
  icon: TimerReset,
};
