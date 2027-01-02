import type { ResourceProps } from "ra-core";
import { TrendingUp } from "lucide-react";
import { KnowledgeOpsBoard } from "./KnowledgeOpsBoard";

export const knowledgeOps: ResourceProps = {
  name: "knowledge-ops",
  list: KnowledgeOpsBoard,
  icon: TrendingUp,
};
