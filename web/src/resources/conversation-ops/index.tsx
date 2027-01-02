import type { ResourceProps } from "ra-core";
import { Activity } from "lucide-react";
import { ConversationOpsBoard } from "./ConversationOpsBoard";

export const conversationOps: ResourceProps = {
  name: "conversation-ops",
  list: ConversationOpsBoard,
  icon: Activity,
};
