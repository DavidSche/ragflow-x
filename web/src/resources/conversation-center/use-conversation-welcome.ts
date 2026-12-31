import { useEffect, useState } from "react";
import { api } from "../../lib/api";
import type { ConversationKind } from "./types";

export interface ConversationWelcomeMode {
  id: string;
  name: string;
  description: string;
  kinds: string[];
}

export interface ConversationWelcome {
  modes: ConversationWelcomeMode[];
  mode?: string;
  kind?: string;
  target_id?: string;
  welcome: string;
  suggested_questions: string[];
  source: "default" | "template" | "assistant" | string;
}

interface UseConversationWelcomeOptions {
  kind?: ConversationKind | "";
  targetId?: string;
  enabled?: boolean;
}

const EMPTY: ConversationWelcome = {
  modes: [],
  welcome: "",
  suggested_questions: [],
  source: "default",
};

function currentLang(): string {
  if (typeof document !== "undefined" && document.documentElement.lang) {
    return document.documentElement.lang.slice(0, 2);
  }
  if (typeof navigator !== "undefined" && navigator.language) {
    return navigator.language.slice(0, 2);
  }
  return "zh";
}

/**
 * Fetches the server-authored G5 welcome material: the explicit mode catalog
 * plus the current target's welcome copy and suggested questions. Copy is
 * resolved server-side (template -> assistant -> localized defaults) and this
 * hook never invents a fallback sentence when the request fails.
 */
export function useConversationWelcome({ kind = "", targetId = "", enabled = true }: UseConversationWelcomeOptions) {
  const [welcome, setWelcome] = useState<ConversationWelcome>(EMPTY);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    if (!enabled) return;
    let active = true;
    const controller = new AbortController();
    const params = new URLSearchParams({ lang: currentLang() });
    if (kind) params.set("kind", kind);
    if (targetId) params.set("target_id", targetId);
    setLoading(true);
    setFailed(false);
    Promise.resolve()
      .then(() => api.get(`/conversation/welcome?${params.toString()}`, { signal: controller.signal }))
      .then((response) => {
        if (!active) return;
        const envelope = response.data as { code?: number; data?: ConversationWelcome };
        if (envelope.code === 0 && envelope.data) {
          setWelcome({
            ...EMPTY,
            ...envelope.data,
            modes: envelope.data.modes ?? [],
            suggested_questions: envelope.data.suggested_questions ?? [],
          });
        } else {
          setFailed(true);
        }
      })
      .catch((error) => {
        if (!active || (error instanceof DOMException && error.name === "AbortError")) return;
        setFailed(true);
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
      controller.abort();
    };
  }, [enabled, kind, targetId]);

  return { welcome, loading, failed };
}

export function welcomeModeIdForKind(kind: ConversationKind | ""): string {
  switch (kind) {
    case "chat":
      return "knowledge_qa";
    case "search":
      return "deep_analysis";
    case "agent":
      return "tool_task";
    default:
      return "";
  }
}
