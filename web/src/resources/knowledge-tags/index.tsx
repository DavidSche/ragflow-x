import type { ResourceProps } from "ra-core";
import { Tags } from "lucide-react";
import { KnowledgeTagsBoard } from "./KnowledgeTagsBoard";

export const knowledgeTags: ResourceProps = {
  name: "knowledge-tags",
  list: KnowledgeTagsBoard,
  recordRepresentation: (record: { name?: string }) => record.name ?? "",
  options: { label: "知识标签" },
  icon: Tags,
};
