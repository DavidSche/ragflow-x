import type { ResourceProps } from "ra-core";
import { Activity } from "lucide-react";
import { ConversationOpsBoard } from "./ConversationOpsBoard";

export const conversationOps: ResourceProps = {
  name: "conversation-ops",
  list: ConversationOpsBoard,
  recordRepresentation: () => "对话运营",
  options: { label: "对话运营" },
  icon: Activity,
};
