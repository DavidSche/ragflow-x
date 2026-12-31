import {
  useCallback,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";
import { useCanAccess, useGetIdentity, useNotify, useTranslate } from "ra-core";
import { useSearchParams } from "react-router-dom";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Loader2, MessageSquare, Search } from "lucide-react";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { api, ApiError } from "../../lib/api";
import { useIsMobile } from "@/hooks/use-mobile";
import { ConversationShell } from "../workbench/ConversationShell";
import type { ConversationScrollPinningApi } from "../workbench/ConversationShell";
import { ConversationCitationViewer } from "./CitationViewer";
import { ContextSourceDialog } from "./ContextSourceDialog";
import { ConversationCenterInput } from "./ConversationCenterInput";
import { uploadAgentAttachment, uploadChatAttachment } from "./attachments";
import { RouteDecisionCard } from "./RouteDecisionCard";
import { AssistantEmptyState } from "./AssistantEmptyState";
import { AssistantHeader } from "./AssistantHeader";
import { ReportWorkspace, type ReportFollowUpRequest } from "./report/ReportWorkspace";
import { CrossAppSessionIndex } from "../workbench/CrossAppSessionIndex";
import type {
  AttachmentDraft,
  Message,
  UploadedFileMeta,
} from "../workbench/workbench-types";
import type { Citation } from "../workbench/workbench-types";
import { feedbackRequestId } from "../workbench/workbench-types";
import {
  createAgentAdapter,
  createChatAdapter,
  createReportAdapter,
  createSearchAdapter,
  type ReportAdapter,
} from "./adapters";
import {
  entryTimestamp,
  rememberRecentTimestamp,
  targetSubtitle,
} from "./utils";
import { useAssistantDirectory } from "./use-assistant-directory";
import { useConversationRouter } from "./use-conversation-router";
import { useTargetDirectory } from "./use-target-directory";
import { useContextList } from "./use-context-list";
import {
  DraftStore,
  RecentTargetStore,
  ConversationEventSink,
  assertConversationContext,
  isCanvasNotConversational,
  conversationKey,
  contextTitle,
  groupContextsByTime,
  isConversationTarget,
  matchesCommand,
  parseInputTrigger,
  replaceInputToken,
  slashCommandOptions,
  stripLeadingCommand,
  newConversationRunId,
  createOpaqueScope,
} from "./logic";
import {
  createCspId,
  createIdempotencyKey,
  routeAutoEligible,
  usePendingRequest,
} from "./use-pending-request";
import type {
  ActiveRun,
  ConversationAdapter,
  ConversationContext,
  ConversationKind,
  ConversationStatus,
  ConversationStream,
  ConversationTargetRef,
  ConversationTargetStatus,
  ConversationCenterTelemetryEventName,
  RecentTargetEntry,
  ReportContextRef,
  RunFinalStatus,
} from "./types";
import { noopTelemetrySink, type ConversationTelemetrySink } from "./types";

const KINDS: { kind: ConversationKind; labelKey: string }[] = [
  { kind: "chat", labelKey: "conversationCenter.kind_chat" },
  { kind: "search", labelKey: "conversationCenter.kind_search" },
  { kind: "agent", labelKey: "conversationCenter.kind_agent" },
];

const CONTEXT_TIME_GROUPS: {
  key: "today" | "yesterday" | "earlier";
  labelKey: string;
}[] = [
  { key: "today", labelKey: "conversationCenter.time_today" },
  { key: "yesterday", labelKey: "conversationCenter.time_yesterday" },
  { key: "earlier", labelKey: "conversationCenter.time_earlier" },
];

function TargetMeta({
  target,
  translate,
}: {
  target: ConversationTargetRef;
  translate: (key: string) => string;
}) {
  const scope = target.knowledgeScope?.length
    ? `${translate("conversationCenter.knowledge_scope")}${target.knowledgeScope.slice(0, 2).join("、")}${target.knowledgeScope.length > 2 ? ` +${target.knowledgeScope.length - 2}` : ""}`
    : target.description;
  return (
    <div className="min-w-0 text-left">
      <div className="truncate text-sm font-medium">{target.name}</div>
      <div className="truncate text-xs text-muted-foreground">
        {translate(`conversationCenter.kind_${target.kind}`)}
      </div>
      {scope ? (
        <div className="mt-0.5 truncate text-xs text-muted-foreground">
          {scope}
        </div>
      ) : null}
    </div>
  );
}

/**
 * doc/388: why a target that has no conversation yet could not be handed one.
 * The list is closed because each word renders exactly one sentence: a missing
 * conversation is not one failure, and telling the user "no permission" while
 * the probe is merely in flight is the strongest way to be wrong (doc/304 §4
 * E176).
 */
export type SessionEnsureRefusal =
  | "permission-pending"
  | "permission-denied"
  | "unsupported"
  // doc/393: not a permission problem and not a missing adapter - this canvas is a
  // data pipeline, so there is nothing to open and nothing to be granted.
  | "not-conversational"
  | "unknown"
  | "failed";

/**
 * doc/393: a refusal that stays on screen, together with the target it belongs to.
 * A toast disappears before the operator can act on it, and "still checking your
 * permissions" is a question with a next step, not a verdict.
 */
export interface SessionObstacle {
  refusal: SessionEnsureRefusal;
  target: ConversationTargetRef;
}

/**
 * doc/397: the whole vocabulary the center can put on screen. A session refusal
 * names one target and ends with one replayable click; `kind-denied` names no
 * target at all - the account may not *execute this kind of app* - which is why it
 * is deliberately outside `SessionEnsureRefusal`: that union is the protocol of
 * `openTargetSession`, and this word never comes out of a create call.
 */
export type ConversationRefusal = SessionEnsureRefusal | "kind-denied";

/** doc/389: one word -> one sentence, for both kinds and all three entry points. */
export function sessionEnsureMessageKey(
  refusal: ConversationRefusal,
  kind: "agent" | "chat",
): string {
  switch (refusal) {
    case "permission-pending":
      return "conversationCenter.session_permission_pending";
    // Whichever of the two ways a pipeline was discovered - the list said so, or
    // the server answered 40162 - it is one fact and one sentence (doc/393 §1).
    case "not-conversational":
      return kind === "agent"
        ? "conversationCenter.agent_type_denied"
        : "conversationCenter.chat_new_failed";
    case "permission-denied":
      return `conversationCenter.${kind}_new_denied`;
    // `unknown` is "we could not ask": for an agent the banner that already
    // exists says so, and for chat the honest word is the failed-to-start one.
    case "unknown":
      return kind === "agent"
        ? "conversationCenter.agent_session_unknown"
        : "conversationCenter.chat_new_failed";
    // No `createSession` on the adapter is the one case where the older sentence
    // is still the right advice: this target's conversations are opened
    // elsewhere, by hand.
    case "unsupported":
      return kind === "agent"
        ? "conversationCenter.agent_requires_context"
        : "conversationCenter.chat_new_failed";
    // doc/397: the one sentence that names no target, and the only one that is the
    // same for all three kinds. It is read from `execute` on chat/agent/search-app
    // - the very pair the middleware enforces - and that answer cannot tell "your
    // role was not granted this" from "this workspace switched it off". So the
    // sentence says the only thing the client knows, and offers the only action
    // that can change it (ask the probe again after an administrator grants it).
    case "kind-denied":
      return "conversationCenter.kind_execute_denied";
    default:
      return `conversationCenter.${kind}_new_failed`;
  }
}

export function ConversationCenter({
  telemetry,
}: { telemetry?: ConversationTelemetrySink } = {}) {
  const t = useTranslate();
  const notify = useNotify();
  const { data: identity, isLoading: identityLoading } = useGetIdentity();
  const chatAccessResult = useCanAccess({
    resource: "workbench",
    action: "execute",
  });
  const chatReadResult = useCanAccess({ resource: "chats", action: "show" });
  const searchAccessResult = useCanAccess({
    resource: "search-apps",
    action: "execute",
  });
  const agentAccessResult = useCanAccess({
    resource: "agents",
    action: "execute",
  });
  const agentSessionCreateResult = useCanAccess({
    resource: "agents",
    action: "session:create",
  });
  const chatSessionCreateResult = useCanAccess({
    resource: "chats",
    action: "session:create",
  });
  const reportAccessResult = useCanAccess({
    resource: "report",
    action: "execute",
  });
  const contextSourceAccessResult = useCanAccess({
    resource: "context-decision",
    action: "read",
  });
  const chatAccess = chatAccessResult?.canAccess === true;
  const chatRead = chatReadResult?.canAccess === true;
  const searchAccess = searchAccessResult?.canAccess === true;
  const agentAccess = agentAccessResult?.canAccess === true;
  const reportAccess = reportAccessResult?.canAccess === true;
  // The three kind checks resolve asynchronously and report `canAccess:
  // undefined` while pending. Reading that as "denied" makes this screen wipe a
  // deep link's targetId (it rebuilds the query with `kind` only) before the
  // user ever sees the target - a `#/workbench?chat=<id>` hand-off then lands on
  // an empty conversation centre. Wait for the checks instead of guessing.
  const kindAccessPending =
    chatAccessResult?.isPending === true ||
    searchAccessResult?.isPending === true ||
    agentAccessResult?.isPending === true ||
    reportAccessResult?.isPending === true;
  const agentSessionCreate = agentSessionCreateResult?.canAccess === true;
  // doc/304 §4 E155: opening a chat thread is `session:create` on chat, no
  // longer `manage`. Reading it as `manage` here would tell every "may only
  // talk" role that it cannot start a conversation, which is the one thing it
  // was granted.
  const chatSessionCreate = chatSessionCreateResult?.canAccess === true;
  // `canAccess: undefined` while the probe is in flight is not a refusal
  // (doc/304 §4 E176): a workspace admin who loads this screen and clicks
  // immediately used to be told they had no permission, which is the strongest
  // possible way to be wrong about the one permission they do hold.
  // doc/387: the two probes answer two different questions and are read that way.
  // A merged `sessionCreateKnown` (either probe pending -> "unknown") made an
  // `agents:session:create` answer that had already arrived inconclusive while the
  // *chat* probe was still in flight, so an agent target could be refused with
  // "still checking your permissions" by an account the server had already
  // answered yes for. One word per kind.
  const agentSessionCreatePending = agentSessionCreateResult?.isPending === true;
  const chatSessionCreatePending = chatSessionCreateResult?.isPending === true;
  const agentSessionCreateKnown = !agentSessionCreatePending;
  const chatSessionCreateKnown = !chatSessionCreatePending;
  const contextSourceAccess = contextSourceAccessResult?.canAccess === true;
  /**
   * doc/397: "may this account *execute* this kind" - the question the RBAC
   * middleware answers with a 403 for `/chat/completions`, `/agents/:id/chat/...`
   * and `/search-apps/:id/completions`. It used to be asked only for navigation:
   * the composer accepted a sentence, sent it, and the refusal arrived after the
   * user's line was already rendered as sent.
   *
   * `known` and `allowed` are kept apart on purpose (doc/304 §4 E176): a probe in
   * flight is neither, and reading `canAccess: undefined` as "no" would lock the
   * input with a sentence that is not true yet.
   */
  const kindExecuteAnswer = (
    targetKind: ConversationKind,
  ): { known: boolean; allowed: boolean } => {
    if (targetKind === "agent")
      return {
        known: agentAccessResult?.isPending !== true,
        allowed: agentAccess,
      };
    if (targetKind === "search")
      return {
        known: searchAccessResult?.isPending !== true,
        allowed: searchAccess,
      };
    if (targetKind === "report")
      return {
        known: reportAccessResult?.isPending !== true,
        allowed: reportAccess,
      };
    return {
      known: chatAccessResult?.isPending !== true,
      allowed: chatAccess,
    };
  };
  const [searchParams, setSearchParams] = useSearchParams();
  const initialUrlKind = searchParams.get("kind");
  // A deep link from the scenario-template wizard carries the datasets it already
  // picked (`?kind=report&datasets=a,b`), so the report workspace opens with the
  // same scope instead of asking for it twice. Ids the workspace cannot see are
  // dropped once it can list them.
  // Frozen at mount: the link's scope is an entry instruction. Reading it live would
  // let unrelated URL bookkeeping (a default target being restored behind the
  // workspace) silently empty the selection the reader arrived with.
  const [initialReportDatasetIds] = useState(() =>
    (searchParams.get("datasets") ?? "")
      .split(",")
      .map((id) => id.trim())
      .filter((id) => id !== ""),
  );
  const [kind, setKind] = useState<ConversationKind>(
    initialUrlKind === "chat" ||
      initialUrlKind === "search" ||
      initialUrlKind === "agent"
      ? initialUrlKind
      : "chat",
  );

  const adapters = useMemo<
    Record<ConversationKind, ConversationAdapter> & { report: ReportAdapter }
  >(
    () => ({
      chat: createChatAdapter(),
      search: createSearchAdapter(),
      agent: createAgentAdapter(),
      report: createReportAdapter(),
    }),
    [],
  );

  const scopeKey = `${String(identity?.tenant_id ?? "")}:${String(identity?.id ?? "")}`;
  // `?kind=report` is a real entry point (the wizard's report card links here), so
  // the workspace opens on mount rather than waiting for a click on a tab that
  // never carries it.
  const [reportWorkspaceOpen, setReportWorkspaceOpen] = useState(initialUrlKind === "report");
  const openReportWorkspace = useCallback(() => setReportWorkspaceOpen(true), []);
  const closeReportWorkspace = useCallback(() => {
    setReportWorkspaceOpen(false);
    // The report workspace is not one of the centre's tabs, so `kind=report` would
    // be a lie once it closes: fall back to the chat tab and drop its scope.
    if (searchParams.get("kind") !== "report" && !searchParams.has("datasets")) return;
    const params = new URLSearchParams(searchParams);
    params.set("kind", "chat");
    params.delete("datasets");
    setSearchParams(params, { replace: true });
  }, [searchParams, setSearchParams]);
  const [target, setTarget] = useState<ConversationTargetRef | null>(null);
  const [context, setContext] = useState<ConversationContext | null>(null);
  const [messages, setMessages] = useState<Message[]>([]);
  const [status, setStatus] = useState<ConversationStatus>("IDLE");
  const requestState = usePendingRequest();
  const input = requestState.composer.text;
  const attachments = requestState.composer.attachments;
  const setInput = requestState.setText;
  const setAttachments = requestState.setAttachments;
  const [messageCursor, setMessageCursor] = useState<string>();
  const [composing, setComposing] = useState(false);
  const [helpOpen, setHelpOpen] = useState(false);
  const [openCitation, setOpenCitation] = useState<Citation | null>(null);
  const [contextSourceRequest, setContextSourceRequest] = useState("");
  const [lastSubmission, setLastSubmission] = useState<{
    text: string;
    context: ConversationContext | null;
    /**
     * A14: the attachment this turn carried. Kept so 「重试」 replays the *same*
     * question — a retry that silently dropped the report would answer a different
     * one and look like a model failure.
     */
    reportContext: ReportContextRef | null;
    /**
     * G2: a retry must present the same tickets and idempotency key, otherwise a
     * consumed ticket fails as a new request instead of replaying the snapshot.
     */
    attachments: AttachmentDraft[];
    idempotencyKey?: string;
    agentRunId?: string;
  } | null>(null);
  const [sessionObstacle, setSessionObstacle] = useState<SessionObstacle | null>(
    null,
  );
  const [partialAttachmentPrompt, setPartialAttachmentPrompt] = useState<{
    text: string;
    target: ConversationTargetRef;
    context: ConversationContext | null;
    reportContext?: ReportContextRef;
    attachments: AttachmentDraft[];
    idempotencyKey?: string;
    agentRunId?: string;
  } | null>(null);

  const abortRef = useRef<ConversationStream | null>(null);
  const sessionInFlightRef = useRef<{
    key: string;
    promise: Promise<
      { context: ConversationContext } | { refusal: SessionEnsureRefusal }
    >;
  } | null>(null);
  const activeRunRef = useRef<ActiveRun | null>(null);
  const sinkRef = useRef<{
    push: (event: import("./types").ConversationEvent, run: ActiveRun) => void;
  } | null>(null);
  const submitRef = useRef<
    | ((
        text?: string,
        context?: ConversationContext,
        target?: ConversationTargetRef,
        reportContext?: ReportContextRef,
        overrideAttachments?: AttachmentDraft[],
        replay?: { idempotencyKey?: string; agentRunId?: string },
      ) => Promise<void>)
    | null
  >(null);
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const activeOption = useRef(0);
  const [activeOptionIndex, setActiveOptionIndex] = useState(0);
  const paletteId = useId();
  const composingRef = useRef(false);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const mountedRef = useRef(true);
  const savedDraftKeyRef = useRef<string | null>(null);
  const scrollPinningRef = useRef<ConversationScrollPinningApi | null>(null);
  const scrollRef = useRef<HTMLDivElement>(null);
  const defaultTargetKeyRef = useRef<string | null>(null);
  const urlRestoreRef = useRef<string | null>(null);

  const adapter = adapters[kind];
  const {
    contexts,
    contextCursor,
    contextsLoading,
    reset: resetContexts,
    update: updateContext,
    loadMore: loadMoreContexts,
  } = useContextList({
    adapter,
    identity,
    target,
    notify,
    translate: t,
  });
  const draftScope = useMemo(() => createOpaqueScope(scopeKey), [scopeKey]);
  const draftStore = useMemo(
    () => new DraftStore(sessionStorage, draftScope),
    [draftScope],
  );
  const recentStore = useMemo(
    () => new RecentTargetStore(localStorage, scopeKey),
    [scopeKey],
  );
  const [recentTargets, setRecentTargets] = useState<RecentTargetEntry[]>([]);
  const conversationId = context?.id ?? "new";
  const draftKey = conversationKey(
    scopeKey,
    kind,
    target?.id ?? "none",
    conversationId,
  );
  const busy =
    status === "PREPARING" || status === "STREAMING" || status === "CANCELLING";
  // doc/391: 「还没有会话」不是「不能说话」。This screen opens the session the first
  // question needs (doc/388), so locking the composer on `context === null` made
  // that path unreachable for a person - jsdom delivered `fireEvent.change` to the
  // disabled textarea anyway, so the suite proved the handler and hid the lock.
  // What still locks it is the one case with no way forward: a settled "no" on
  // `session:create` with nothing already open. A probe still in flight is not
  // that, and neither is an agent target that simply has no thread yet.
  const agentSessionLocked =
    kind === "agent" &&
    (!context || context.type !== "session") &&
    agentSessionCreateKnown &&
    !agentSessionCreate;
  // doc/393: a grey composer with no sentence is the same defect one layer down, so
  // the lock *is* an obstacle while it holds. Derived, not stored: the flag cannot
  // outlive the permission it describes.
  const sessionObstacleView: SessionObstacle | null =
    sessionObstacle ??
    (agentSessionLocked && target
      ? { refusal: "permission-denied", target }
      : null);
  // doc/397: the kind-level question is read from what is actually open, not from
  // the tab that happens to be selected - `selectTarget`/`selectContext` keep the
  // two in step, and the probe that decides a send is the target's.
  const activeKind: ConversationKind = target?.kind ?? kind;
  const activeExecute = kindExecuteAnswer(activeKind);
  const kindExecuteDenied = activeExecute.known && !activeExecute.allowed;
  // doc/397: a kind the account cannot execute greys the composer, and the banner
  // above it is why. `agentSessionLocked` (doc/391) is the other honest reason.
  const composerLocked = agentSessionLocked || kindExecuteDenied;
  // One banner stack, two vocabularies: a target refusal (doc/393) and a kind
  // refusal (doc/397) are both one sentence on screen with one action. The kind
  // sentence is `kind`-independent, so it does not branch on the label.
  const obstacleSentence: string | null = kindExecuteDenied
    ? t(
        sessionEnsureMessageKey(
          "kind-denied",
          activeKind === "agent" ? "agent" : "chat",
        ),
      )
    : sessionObstacleView
      ? t(
          sessionEnsureMessageKey(
            sessionObstacleView.refusal,
            sessionObstacleView.target.kind === "chat" ? "chat" : "agent",
          ),
        )
      : null;
  const [inputFocusNonce, setInputFocusNonce] = useState(0);
  useEffect(() => {
    if (inputFocusNonce > 0) inputRef.current?.focus();
  }, [inputFocusNonce]);
  const focusInput = useCallback(
    () => setInputFocusNonce((nonce) => nonce + 1),
    [],
  );
  const trigger = parseInputTrigger(
    input,
    inputRef.current?.selectionStart ?? input.length,
  );
  const commandOptions =
    trigger?.type === "command"
      ? slashCommandOptions().filter((option) =>
          matchesCommand(option, trigger.query),
        )
      : [];
  const capabilities = adapter.capabilities();
  const telemetrySink = telemetry ?? noopTelemetrySink;
  const trackEvent = useCallback(
    (
      name: ConversationCenterTelemetryEventName,
      event: Omit<
        Parameters<ConversationTelemetrySink>[0],
        "name" | "occurredAt"
      > = {},
    ) => {
      telemetrySink({ ...event, name, occurredAt: new Date().toISOString() });
    },
    [telemetrySink],
  );
  const accessibleKinds = useMemo(
    () =>
      KINDS.filter((item) =>
        item.kind === "chat"
          ? chatAccess
          : item.kind === "search"
            ? searchAccess
            : agentAccess,
      ),
    [agentAccess, chatAccess, searchAccess],
  );
  const unifiedDirectory = useAssistantDirectory({
    accessible: chatAccess || agentAccess,
    identity,
    notify,
    translate: t,
  });
  const router = useConversationRouter({
    enabled: !target && (chatAccess || agentAccess),
    notify,
    translate: t,
  });
  const searchDirectory = useTargetDirectory({
    adapter,
    accessible: kind === "search" && searchAccess,
    identity,
    notify,
    translate: t,
  });
  const activeDirectory =
    kind === "search" ? searchDirectory : unifiedDirectory;
  const {
    targetQuery,
    setTargetQuery,
    targets,
    targetTotal,
    targetsLoading,
    targetStatus,
  } = activeDirectory;
  const searchTargetCursor =
    kind === "search" ? searchDirectory.targetCursor : undefined;
  const loadMoreSearchTargets = searchDirectory.loadMore;
  const resetTargets = useCallback(() => {
    unifiedDirectory.reset();
    searchDirectory.reset();
  }, [searchDirectory, unifiedDirectory]);
  const targetOptions =
    trigger?.type === "mention"
      ? unifiedDirectory.targets.filter((item) =>
          item.name.toLowerCase().includes(trigger.query.toLowerCase()),
        )
      : [];
  const paletteOpen =
    !composing &&
    trigger !== null &&
    (commandOptions.length > 0 || targetOptions.length > 0);
  const activeOptionId = paletteOpen
    ? `${paletteId}-option-${activeOptionIndex}`
    : undefined;
  const groupedContexts = useMemo(
    () => groupContextsByTime(contexts),
    [contexts],
  );

  const syncUrl = useCallback(
    (
      nextKind: ConversationKind,
      nextTarget: ConversationTargetRef | null,
      nextContext: ConversationContext | null,
    ) => {
      const params = new URLSearchParams();
      params.set("kind", nextKind);
      if (nextTarget) params.set("targetId", nextTarget.id);
      if (nextContext && nextKind !== "search")
        params.set("contextId", nextContext.id);
      urlRestoreRef.current = `${scopeKey}:${nextKind}:${nextTarget?.id ?? ""}:${nextContext?.id ?? ""}`;
      setSearchParams(params, { replace: true });
    },
    [scopeKey, setSearchParams],
  );

  const restoreDraft = (nextKey: string) => {
    const draft = draftStore.get(nextKey);
    setInput(draft?.text ?? "");
    setAttachments([]);
    savedDraftKeyRef.current = nextKey;
  };

  const saveDraft = (nextKey: string) => {
    draftStore.set(nextKey, {
      composerDraftId: requestState.composer.composerDraftId,
      text: input,
      selectionStart: inputRef.current?.selectionStart ?? input.length,
      selectionEnd: inputRef.current?.selectionEnd ?? input.length,
      source: nextKey,
    });
  };

  const cancelActive = useCallback(
    (nextStatus: ConversationStatus = "CANCELLING") => {
      abortRef.current?.abort();
      if (abortRef.current) setStatus(nextStatus);
    },
    [],
  );

  const discardActiveRun = () => {
    abortRef.current?.abort();
    abortRef.current = null;
    activeRunRef.current = null;
    sinkRef.current = null;
  };

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      abortRef.current?.abort();
    };
  }, []);

  useEffect(() => {
    if (!scopeKey) return;
    const entries = recentStore.list();
    entries.forEach((entry) =>
      rememberRecentTimestamp(entry.target, entry.lastUsedAt),
    );
    setRecentTargets(entries);
  }, [recentStore, scopeKey]);

  useEffect(() => {
    if (!identity || !target) return;
    if (savedDraftKeyRef.current !== draftKey) return;
    saveDraft(draftKey);
  }, [attachments, draftKey, draftStore, identity, input, target]);

  const selectKind = (nextKind: ConversationKind) => {
    if (nextKind === "report") {
      // A report run is a workspace, not another inbox tab: the `/report`
      // command and any direct call open the full report editor instead of
      // dropping a fourth tab into the center sidebar.
      openReportWorkspace();
      return;
    }
    if (nextKind === kind) return;
    // 换类型不关抽屉：用户刚点开的就是这一类应用，抽屉一关就把列表藏起来了。
    discardActiveRun();
    syncUrl(nextKind, null, null);
    saveDraft(draftKey);
    setKind(nextKind);
    setTarget(null);
    setContext(null);
    setMessages([]);
    setSessionObstacle(null);
    setAttachments([]);
    resetContexts();
    resetTargets();
    setStatus("IDLE");
    restoreDraft(conversationKey(scopeKey, nextKind, "none", "new"));
  };

  // doc/398：抽屉只在"用户真的选了"之后关。目标也会被自动选上（第一个可进的应用、
  // 一条恢复的最近使用），那不是选择：把手刚拉开的抽屉在眼前自己关上，就是这条
  // 计数器存在的原因。
  const [sidebarCloseToken, setSidebarCloseToken] = useState(0);
  // 手机上把面板收走只需要改状态；把光标塞进输入框会顺带弹出软键盘，
  // 而且"焦点跑到抽屉外面"这件事本身会让抽屉立刻关掉。所以只在桌面端抢焦点。
  const isMobileLayout = useIsMobile();

  // 抽屉里每一次"选择"都要把它收走：目标、类型、会话。抽屉不知道一次点击意味着
  // 什么，所以由拿着这些状态的地方显式记账（doc/398）。
  const closePanelAfterChoice = () =>
    setSidebarCloseToken((token) => token + 1);

  const selectTarget = (nextTarget: ConversationTargetRef) => {
    discardActiveRun();
    const nextKind = nextTarget.kind;
    // doc/391: the unanswered-create banner belongs to the target it failed on.
    // Carrying it across a target switch would offer a retry for a conversation
    // the operator is no longer looking at.
    setSessionObstacle(null);
    const stagedFiles = attachments.filter(
      (item) => item.status === "staged" && item.file,
    );
    syncUrl(nextKind, nextTarget, null);
    saveDraft(draftKey);
    setKind(nextKind);
    setTarget(nextTarget);
    setContext(null);
    setMessages([]);
    setAttachments([]);
    resetContexts();
    setStatus("READY");
    setMessageCursor(undefined);
    const entries = recentStore.touch(nextTarget);
    entries.forEach((entry) =>
      rememberRecentTimestamp(entry.target, entry.lastUsedAt),
    );
    setRecentTargets(entries);
    restoreDraft(conversationKey(scopeKey, nextKind, nextTarget.id, "new"));
    setAttachments(nextKind === "search" ? [] : stagedFiles);
    trackEvent("target_selected", {
      conversationKey: draftKey,
      target: nextTarget,
      attributes: { kind: nextKind },
    });
  };

  const selectContext = async (
    nextContext: ConversationContext,
    nextTargetOverride?: ConversationTargetRef,
  ): Promise<ConversationContext | null> => {
    const activeTarget = nextTargetOverride ?? target;
    if (!activeTarget) return null;
    const safeContext = assertConversationContext(nextContext);
    if (
      safeContext.targetId !== activeTarget.id ||
      safeContext.kind !== activeTarget.kind
    ) {
      setStatus("FAILED");
      notify(t("conversationCenter.context_load_failed"), { type: "error" });
      return null;
    }
    const activeKind = activeTarget.kind;
    const activeAdapter = adapters[activeKind];
    discardActiveRun();
    saveDraft(draftKey);
    setKind(activeKind);
    syncUrl(activeKind, activeTarget, safeContext);
    setContext(safeContext);
    restoreDraft(
      conversationKey(scopeKey, activeKind, activeTarget.id, safeContext.id),
    );
    setStatus("LOADING_CONTEXT");
    setMessages([]);
    try {
      const snapshot = await activeAdapter.loadContext(safeContext);
      if (!mountedRef.current) return null;
      setSessionObstacle(null);
      setMessages(snapshot.messages);
      setMessageCursor(snapshot.nextCursor);
      setStatus("READY");
      const firstQuestion = snapshot.messages
        .find((message) => message.role === "user" && message.content.trim())
        ?.content.trim();
      if (
        safeContext.type === "session" &&
        !safeContext.title &&
        firstQuestion
      ) {
        const titledContext = { ...safeContext, title: firstQuestion };
        setContext(titledContext);
        updateContext(titledContext);
      }
      focusInput();
      trackEvent("context_opened", {
        conversationKey: conversationKey(
          scopeKey,
          activeKind,
          activeTarget.id,
          safeContext.id,
        ),
        target: activeTarget,
        attributes: {
          kind: activeKind,
          contextId: safeContext.id,
          contextType: safeContext.type,
        },
      });
    } catch (error) {
      setStatus("FAILED");
      notify(
        error instanceof ApiError
          ? error.displayMessage
          : t("conversationCenter.context_load_failed"),
        { type: "error" },
      );
      return null;
    }
    return safeContext;
  };

  /**
   * doc/388/389: the single place that turns "this target has no conversation
   * yet" into one. All three entry points (the `new` command / new-context
   * button, `@` mention, and the first message on a target) call this instead of
   * repeating create-then-load, so no entry point can be the one that forgot to
   * check a permission, or the one that skipped the load.
   *
   * It creates and *loads* the session: `agent`'s `start()` requires an existing
   * session context, so "created but not bound" is not a usable answer.
   */
  const openTargetSession = async (
    ref: ConversationTargetRef,
    /**
     * doc/393: a permission the operator just re-asked for. The render-closure copy
     * of the probe is still the old one for a tick after `refetch()` resolves, so a
     * manual re-check that trusted it would answer "you may not" to a permission it
     * had just seen granted.
     */
    freshAnswer?: { settled: boolean },
  ): Promise<
    { context: ConversationContext } | { refusal: SessionEnsureRefusal }
  > => {
    if (ref.kind !== "agent" && ref.kind !== "chat")
      return { refusal: "unsupported" };
    const refKind = ref.kind;
    const known = freshAnswer
      ? true
      : refKind === "agent"
        ? agentSessionCreateKnown
        : chatSessionCreateKnown;
    const settled = freshAnswer
      ? freshAnswer.settled
      : refKind === "agent"
        ? agentSessionCreate
        : chatSessionCreate;
    if (!known) return { refusal: "permission-pending" };
    if (!settled) return { refusal: "permission-denied" };
    const createSession = adapters[refKind].createSession;
    if (!createSession) return { refusal: "unsupported" };
    try {
      const created = await createSession.call(adapters[refKind], ref.id);
      const loaded = await selectContext(created, ref);
      if (!loaded) return { refusal: "failed" };
      return { context: loaded };
    } catch (error) {
      if (error instanceof ApiError && isCanvasNotConversational(error.code)) {
        setSessionObstacle({ refusal: "not-conversational", target: ref });
        return { refusal: "not-conversational" };
      }
      if (error instanceof ApiError && error.status === 0) {
        // The probe said yes and the network said nothing: neither a refusal nor
        // a success. doc/391 keeps *which* target that was, so the banner can
        // offer the one action that makes sense - ask again.
        setSessionObstacle({ refusal: "unknown", target: ref });
        return { refusal: "unknown" };
      }
      notify(
        error instanceof ApiError
          ? error.displayMessage
          : t(`conversationCenter.${refKind}_new_failed`),
        { type: "error" },
      );
      return { refusal: "failed" };
    }
  };

  /**
   * doc/391: one target, one create. Two entry points that land on the same
   * empty target (a double click on "new", an `@` mention while the first
   * create is still in flight) each called `createSession`: the server is
   * idempotent, the screen answered twice. The share is keyed by the target - a
   * different target must not inherit someone else's promise, or a click would
   * open a conversation for a target the operator is not looking at.
   */
  const ensureTargetSession = (
    ref: ConversationTargetRef,
    freshAnswer?: { settled: boolean },
  ) => {
    // A fresh answer must not be answered by a stale promise: the whole point of
    // asking again is that the earlier answer is no longer the truth.
    if (freshAnswer) return openTargetSession(ref, freshAnswer);
    const key = `${ref.kind}:${ref.id}`;
    const inFlight = sessionInFlightRef.current;
    if (inFlight && inFlight.key === key) return inFlight.promise;
    const promise = openTargetSession(ref).finally(() => {
      if (sessionInFlightRef.current?.promise === promise)
        sessionInFlightRef.current = null;
    });
    sessionInFlightRef.current = { key, promise };
    return promise;
  };

  const reportSessionRefusal = (
    refusal: SessionEnsureRefusal,
    kind: "agent" | "chat",
    ref: ConversationTargetRef | null = target,
  ) => {
    // doc/393: three kinds of news, three homes. "Still checking your permissions"
    // and "you may not" are questions - they stay on screen next to the one click
    // that can change the answer (doc/391 had them as toasts, which vanish before a
    // person can act). A call that threw is news: the composer is untouched, and the
    // toast is the right size for it.
    if (refusal === "failed" || !ref) {
      notify(t(sessionEnsureMessageKey(refusal, kind)), {
        type: refusal === "failed" ? "error" : "warning",
      });
      return;
    }
    setSessionObstacle({ refusal, target: ref });
  };

  /**
   * doc/391: the retry asks the same question again. The probes already said yes
   * - that is how the screen got to `unknown` - so what is replayed here is the
   * create, not the permission check. If the network is still down it lands on
   * the same banner, which is the truth, and the typed question is still there.
   */
  const retryUnknownSession = async () => {
    const obstacle = sessionObstacle;
    if (!obstacle || obstacle.refusal !== "unknown") return;
    setSessionObstacle(null);
    const ensured = await ensureTargetSession(obstacle.target);
    if ("refusal" in ensured)
      reportSessionRefusal(
        ensured.refusal,
        obstacle.target.kind === "chat" ? "chat" : "agent",
        obstacle.target,
      );
  };

  /**
   * doc/393: "still checking" and "you may not" end with the same click - ask the
   * permission probe again. A grant made in another tab, by an administrator who
   * just saved it, used to need a page reload; the answer decides the word, the word
   * decides the sentence, and a "yes" finishes the job the click started.
   */
  const recheckSessionPermission = async (obstacle: SessionObstacle) => {
    const refKind = obstacle.target.kind === "chat" ? "chat" : "agent";
    const probe =
      refKind === "agent" ? agentSessionCreateResult : chatSessionCreateResult;
    let answer: boolean | undefined;
    try {
      const fresh = await probe?.refetch?.();
      answer = typeof fresh?.data === "boolean" ? fresh.data : undefined;
    } catch {
      answer = undefined;
    }
    if (answer === undefined) {
      // Still no answer - the sentence says so again rather than pretending the
      // click did something.
      setSessionObstacle({
        refusal: "permission-pending",
        target: obstacle.target,
      });
      return;
    }
    if (!answer) {
      setSessionObstacle({
        refusal: "permission-denied",
        target: obstacle.target,
      });
      return;
    }
    setSessionObstacle(null);
    const ensured = await ensureTargetSession(obstacle.target, {
      settled: true,
    });
    if ("refusal" in ensured)
      reportSessionRefusal(ensured.refusal, refKind, obstacle.target);
  };

  /**
   * doc/397: 「重新检查权限」asks the `execute` probe the sentence was read from.
   * Nothing is stored, so a "yes" needs no follow-up - the derived flag stops
   * being denied and the banner leaves with it. A "no", or no answer at all,
   * leaves the sentence where it is: the click told us nothing new.
   */
  const recheckKindExecute = async (targetKind: ConversationKind) => {
    const probe =
      targetKind === "agent"
        ? agentAccessResult
        : targetKind === "search"
          ? searchAccessResult
          : targetKind === "report"
            ? reportAccessResult
            : chatAccessResult;
    try {
      await probe?.refetch?.();
    } catch {
      // A failed re-check is not a new fact; the banner already says the old one.
    }
  };

  const chooseRouteCandidate = async (
    candidate: NonNullable<
      ReturnType<typeof useConversationRouter>["decision"]
    >["candidates"][number],
  ) => {
    if (!router.decision || !requestState.getPending()) return;
    const routeTarget: ConversationTargetRef = {
      id: candidate.target_id,
      kind: candidate.kind,
      name: candidate.name,
      description: candidate.reasons.join(" · "),
      status: "active",
    };
    const routeDecision = router.decision;
    const stagedFiles = attachments.filter(
      (item) => item.status === "staged" && item.file,
    );
    const routeSelectionIdempotencyKey = createIdempotencyKey();
    const bootstrapIdempotencyKey = createIdempotencyKey();
    requestState.markPending({
      state: "binding-assistant",
      candidateId: candidate.id,
      candidateKind: candidate.kind,
      routeSelectionIdempotencyKey,
      bootstrapIdempotencyKey,
    });
    const selectOperation = requestState.beginOperation("select", {
      routeId: routeDecision.route_id,
      targetId: candidate.target_id,
    });
    selectTarget(routeTarget);
    setAttachments(stagedFiles);
    router.reset();
    trackEvent("route_candidate_selected", {
      conversationKey: draftKey,
      target: routeTarget,
      attributes: {
        routeId: routeDecision.route_id,
        scoreStatus: routeDecision.score_status,
      },
    });
    const result = await router.select(candidate, routeDecision.route_id, {
      routeSelectionIdempotencyKey,
      bootstrapIdempotencyKey,
      signal: selectOperation?.controller.signal,
    });
    if (
      !selectOperation ||
      requestState.rejectOperation(selectOperation, {
        kind: "select",
        routeId: routeDecision.route_id,
        targetId: candidate.target_id,
      }) ||
      !result ||
      result.operation.kind !== candidate.kind ||
      result.operation.target_id !== candidate.target_id ||
      result.operation.route_selection_id !== result.routeSelectionId ||
      result.operation.bootstrap_type !== "CREATE_SESSION" ||
      !result.operation.bootstrap_operation_id ||
      !result.operation.session_id
    ) {
      if (selectOperation)
        requestState.endOperation(selectOperation.operationId);
      requestState.failPending({
        message: router.error ?? t("conversationCenter.route_select_failed"),
        stage: "select",
        failureKind: "unknown",
        retryAuthorization: "none",
      });
      notify(router.error ?? t("conversationCenter.route_select_failed"), {
        type: "error",
      });
      return;
    }
    if (selectOperation) requestState.endOperation(selectOperation.operationId);
    requestState.markPending({
      routeSelectionId: result.routeSelectionId,
      bootstrapResourceId: result.operation.bootstrap_operation_id,
      bootstrapSessionId: result.operation.session_id,
      targetId: result.operation.target_id,
      targetKind: result.operation.kind,
      state: "loading-session",
    });
    const loadedContext = await selectContext(
      {
        id: result.operation.session_id,
        targetId: result.operation.target_id,
        kind: result.operation.kind,
        type: "session",
      },
      routeTarget,
    );
    setAttachments(stagedFiles);
    if (loadedContext) {
      requestState.markPending({
        contextId: loadedContext.id,
        bootstrapSessionId: loadedContext.id,
      });
    }
    void submitRef.current?.(
      requestState.getPending()?.textSnapshot,
      loadedContext ?? undefined,
      routeTarget,
    );
    focusInput();
  };

  useEffect(() => {
    const activePending = requestState.pending;
    if (activePending?.state !== "countdown" || !activePending.countdownEndsAt)
      return;
    const delay = Math.max(
      0,
      Date.parse(activePending.countdownEndsAt) - Date.now(),
    );
    const timer = setTimeout(() => {
      const candidate = router.decision?.selected;
      if (candidate) void chooseRouteCandidate(candidate);
    }, delay);
    return () => clearTimeout(timer);
  }, [requestState.pending, router.decision]);

  useEffect(() => {
    const onVisibilityChange = () => {
      if (!document.hidden || requestState.pending?.state !== "countdown")
        return;
      requestState.markPending({
        state: "awaiting-choice",
        countdownEndsAt: undefined,
      });
    };
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () =>
      document.removeEventListener("visibilitychange", onVisibilityChange);
  }, [requestState]);

  const resetContext = async () => {
    discardActiveRun();
    if (kind === "agent") {
      if (!target) {
        // "New conversation" on an agent with no target selected has nothing to
        // open; the same words as before, so the answer stays predictable.
        reportSessionRefusal("permission-denied", "agent", target);
        return;
      }
      const ensured = await ensureTargetSession(target);
      if ("refusal" in ensured)
        reportSessionRefusal(ensured.refusal, "agent", target);
      return;
    }
    saveDraft(draftKey);
    syncUrl(kind, target, null);
    setContext(null);
    setMessages([]);
    setStatus("READY");
    setMessageCursor(undefined);
    restoreDraft(conversationKey(scopeKey, kind, target?.id ?? "none", "new"));
    focusInput();
  };

  const urlKind = searchParams.get("kind");
  const urlTargetId = searchParams.get("targetId");
  const urlContextId = searchParams.get("contextId");
  const urlRestoreSignature = `${scopeKey}:${urlKind ?? ""}:${urlTargetId ?? ""}:${urlContextId ?? ""}`;

  useEffect(() => {
    if (
      !identity ||
      identityLoading ||
      kindAccessPending ||
      activeRunRef.current ||
      requestState.hasActivePending
    ) {
      return;
    }
    if (target || context) return;
    const kindAccess: Record<ConversationKind, boolean> = {
      chat: chatAccess === true,
      search: searchAccess === true,
      agent: agentAccess === true,
      report: reportAccess === true,
    };
    const requestedKind =
      urlKind === "chat" || urlKind === "search" || urlKind === "agent"
        ? urlKind
        : "chat";
    const clearContext = (message?: string) => {
      if (message) notify(message, { type: "warning" });
      const params = new URLSearchParams();
      params.set("kind", requestedKind);
      setSearchParams(params, { replace: true });
      if (urlTargetId) {
        const nextRecent = recentStore.invalidate(requestedKind, urlTargetId);
        setRecentTargets(nextRecent);
        draftStore.delete(
          conversationKey(
            scopeKey,
            requestedKind,
            urlTargetId,
            urlContextId ?? "new",
          ),
        );
        draftStore.delete(
          conversationKey(scopeKey, requestedKind, urlTargetId),
        );
      }
      setTarget(null);
      setContext(null);
      setMessages([]);
      setStatus("IDLE");
      setMessageCursor(undefined);
    };

    if (!kindAccess[requestedKind] || !urlTargetId) {
      if (urlTargetId || urlContextId) clearContext();
      return;
    }
    if (urlRestoreRef.current === urlRestoreSignature) return;
    urlRestoreRef.current = urlRestoreSignature;
    let active = true;
    const controller = new AbortController();

    (async () => {
      try {
        const restoredTarget = await adapter.getTarget(urlTargetId, {
          signal: controller.signal,
        });
        if (
          !active ||
          activeRunRef.current ||
          requestState.getPending() ||
          restoredTarget.id !== urlTargetId
        ) {
          return;
        }
        if (!isConversationTarget(restoredTarget)) {
          clearContext(t("conversationCenter.agent_type_denied"));
          return;
        }
        setTarget(restoredTarget);
        const entries = recentStore.touch(restoredTarget);
        entries.forEach((entry) =>
          rememberRecentTimestamp(entry.target, entry.lastUsedAt),
        );
        setRecentTargets(entries);
        if (requestedKind === "search" || !urlContextId) {
          setContext(null);
          setMessages([]);
          setMessageCursor(undefined);
          setStatus("READY");
          return;
        }
        const restoredContext = assertConversationContext({
          id: urlContextId,
          targetId: urlTargetId,
          kind: requestedKind,
          type: "session",
        });
        setContext(restoredContext);
        setStatus("LOADING_CONTEXT");
        setMessages([]);
        const snapshot = await adapter.loadContext(restoredContext);
        if (
          !active ||
          activeRunRef.current ||
          requestState.getPending()
        ) {
          return;
        }
        setMessages(snapshot.messages);
        setMessageCursor(snapshot.nextCursor);
        setStatus("READY");
      } catch (error) {
        if (!active || controller.signal.aborted) return;
        if (
          error instanceof ApiError &&
          (error.status === 403 || error.status === 404)
        ) {
          clearContext(t("conversationCenter.restore_invalid"));
        } else {
          notify(
            error instanceof ApiError
              ? error.displayMessage
              : t("conversationCenter.restore_failed"),
            { type: "error" },
          );
        }
      }
    })();

    return () => {
      active = false;
      controller.abort();
    };
  }, [
    adapter,
    agentAccess,
    chatAccess,
    identity,
    identityLoading,
    kindAccessPending,
    notify,
    recentStore,
    searchAccess,
    setSearchParams,
    t,
    urlContextId,
    urlKind,
    urlRestoreSignature,
    urlTargetId,
    requestState.hasActivePending,
  ]);

  useEffect(() => {
    if (
      !identity ||
      identityLoading ||
      reportWorkspaceOpen ||
      target ||
      urlTargetId ||
      targetQuery ||
      targetsLoading ||
      status !== "IDLE"
    )
      return;
    if (!accessibleKinds.some((item) => item.kind === kind)) return;
    const defaultKey = `${scopeKey}:${kind}`;
    if (defaultTargetKeyRef.current === defaultKey) return;

    const preferredRecent = recentTargets.find(
      (item) => item.target.kind === kind,
    )?.target;
    if (preferredRecent) {
      defaultTargetKeyRef.current = defaultKey;
      let active = true;
      const controller = new AbortController();
      adapter
        .getTarget(preferredRecent.id, { signal: controller.signal })
        .then((restoredTarget) => {
          if (!active || restoredTarget.kind !== kind) return;
          selectTarget(restoredTarget);
        })
        .catch((error) => {
          if (!active) return;
          if (
            error instanceof ApiError &&
            (error.status === 403 || error.status === 404)
          ) {
            const nextRecent = recentStore.invalidate(kind, preferredRecent.id);
            setRecentTargets(nextRecent);
            defaultTargetKeyRef.current = null;
          } else {
            notify(
              error instanceof ApiError
                ? error.displayMessage
                : t("conversationCenter.target_load_failed"),
              { type: "error" },
            );
          }
        });
      return () => {
        active = false;
        controller.abort();
      };
    }

    if (targets.length > 0) {
      defaultTargetKeyRef.current = defaultKey;
      if (targets[0].kind === kind) selectTarget(targets[0]);
    }
  }, [
    accessibleKinds,
    adapter,
    identity,
    identityLoading,
    kind,
    notify,
    recentStore,
    recentTargets,
    reportWorkspaceOpen,
    selectTarget,
    status,
    scopeKey,
    t,
    target,
    targetQuery,
    targets,
    targetsLoading,
    urlTargetId,
  ]);

  const runCommand = (commandId: string) => {
    setHelpOpen(false);
    if (commandId === "help") {
      setHelpOpen(true);
      return;
    }
    if (commandId === "new") {
      resetContext();
      return;
    }
    if (commandId === "report") {
      openReportWorkspace();
      return;
    }
    selectKind(commandId as ConversationKind);
  };

  const chooseValidatedTarget = async (nextTarget: ConversationTargetRef) => {
    const activePending = requestState.getPending();
    const remainingText =
      trigger?.type === "mention"
        ? replaceInputToken(input, trigger)
            .replace(/\s{2,}/g, " ")
            .trim()
        : undefined;
    if (trigger?.type === "mention") {
      setInput((previous) =>
        replaceInputToken(previous, trigger).replace(/\s{2,}/g, " "),
      );
    }
    try {
      const liveTarget = await adapters[nextTarget.kind].getTarget(
        nextTarget.id,
      );
      if (liveTarget.kind !== nextTarget.kind)
        throw new Error("Target kind mismatch");
      if (!isConversationTarget(liveTarget)) {
        const nextRecent = recentStore.invalidate(
          nextTarget.kind,
          nextTarget.id,
        );
        setRecentTargets(nextRecent);
        // 这一行已经不可用了，但用户还在挑：抽屉留着。桌面端把光标放回输入框。
        if (!isMobileLayout) inputRef.current?.focus();
        notify(t("conversationCenter.agent_type_denied"), { type: "warning" });
        return;
      }
      if (trigger?.type === "mention" && requestState.getPending()) {
        setInput((previous) =>
          replaceInputToken(previous, trigger).replace(/\s{2,}/g, " "),
        );
        inputRef.current?.focus();
        notify(t("conversationCenter.pending_conflict"), { type: "warning" });
        return;
      }
      selectTarget(liveTarget);
      closePanelAfterChoice();
      inputRef.current?.focus();
      if (remainingText && !activePending) {
        try {
          requestState.createPending("mention-select");
          requestState.markPending({
            textSnapshot: remainingText,
            candidateId: liveTarget.id,
            candidateKind: liveTarget.kind === "agent" ? "agent" : "chat",
            targetId: liveTarget.id,
            targetKind: liveTarget.kind === "agent" ? "agent" : "chat",
          });
          setInput(remainingText);
          if (liveTarget.kind === "search") {
            void submitRef.current?.(remainingText, undefined, liveTarget);
            return;
          }
          if (liveTarget.kind === "agent" || liveTarget.kind === "chat") {
            const loadSessionOperation = requestState.beginOperation(
              "load-session",
              { targetId: liveTarget.id },
            );
            const ensured = await ensureTargetSession(liveTarget);
            if (
              loadSessionOperation &&
              requestState.rejectOperation(loadSessionOperation, {
                kind: "load-session",
                targetId: liveTarget.id,
              })
            ) {
              loadSessionOperation.controller.abort();
              return;
            }
            if (loadSessionOperation)
              requestState.endOperation(loadSessionOperation.operationId);
            if ("refusal" in ensured) {
              // The mention text stays in the composer: the operator asked about
              // something, and the reason we could not open a session is not a
              // reason to throw the question away.
              requestState.cancelPending();
              setInput(remainingText);
              reportSessionRefusal(
                ensured.refusal,
                liveTarget.kind === "chat" ? "chat" : "agent",
                liveTarget,
              );
              return;
            }
            if (!requestState.getPending()) return;
            requestState.markPending({ contextId: ensured.context.id });
            void submitRef.current?.(
              remainingText,
              ensured.context,
              liveTarget,
            );
          }
        } catch {
          notify(t("conversationCenter.pending_conflict"), { type: "warning" });
        }
      }
    } catch (error) {
      if (
        error instanceof ApiError &&
        (error.status === 403 || error.status === 404)
      ) {
        const nextRecent = recentStore.invalidate(
          nextTarget.kind,
          nextTarget.id,
        );
        setRecentTargets(nextRecent);
        // 同上：这一行没了不代表选择结束，抽屉里还有别的应用可选。
        if (!isMobileLayout) inputRef.current?.focus();
        notify(t("conversationCenter.restore_invalid"), { type: "warning" });
        return;
      }
      inputRef.current?.focus();
      notify(
        error instanceof ApiError
          ? error.displayMessage
          : t("conversationCenter.target_load_failed"),
        { type: "error" },
      );
    }
  };

  const addFiles = async (files: File[]) => {
    if (kind === "search") {
      notify(t("conversationCenter.attachment_blocked"), { type: "warning" });
      return;
    }
    setPartialAttachmentPrompt(null);
    setAttachments((previous) => [
      ...previous,
      ...files.map((file): AttachmentDraft => ({
        id: createCspId("file"),
        name: file.name,
        size: file.size,
        mime: file.type,
        status: "staged",
        progress: 0,
        file,
      })),
    ]);
  };

  const uploadStagedAttachments = async (
    files: AttachmentDraft[],
    uploadTarget: ConversationTargetRef,
    uploadContext: ConversationContext | null,
    uploadRequestKeys?: { idempotencyKey?: string; agentRunId?: string },
  ): Promise<
    | { ok: true; prepared: AttachmentDraft[] }
    | { ok: false; error: unknown; message: string }
  > => {
    const prepared: AttachmentDraft[] = [];
    for (const item of files) {
      // A ready attachment from a partial-extraction confirmation already holds
      // a valid issued ticket. Every other attachment is uploaded for this send,
      // so a failed attempt never reuses a consumed ticket.
      if (item.status === "ready" && item.meta?.upload_ticket) {
        prepared.push(item);
        continue;
      }
      if (!item.file) {
        const message = t("conversationCenter.upload_failed");
        setAttachments((previous) =>
          previous.map((entry) =>
            entry.id === item.id
              ? { ...entry, status: "error", progress: 0, error: message }
              : entry,
          ),
        );
        return { ok: false, error: new Error(message), message };
      }
      setAttachments((previous) =>
        previous.map((entry) =>
          entry.id === item.id
            ? { ...entry, status: "uploading", progress: 0, error: undefined }
            : entry,
        ),
      );
      try {
        const meta =
          uploadTarget.kind === "chat"
            ? await uploadChatAttachment({
                chatId: uploadTarget.id,
                sessionId:
                  uploadContext?.type === "session"
                    ? uploadContext.id
                    : undefined,
                file: item.file,
                idempotencyKey: uploadRequestKeys?.idempotencyKey,
                agentRunId: uploadRequestKeys?.agentRunId,
              })
            : await uploadAgentAttachment({
                agentId: uploadTarget.id,
                file: item.file,
                idempotencyKey: uploadRequestKeys?.idempotencyKey,
                agentRunId: uploadRequestKeys?.agentRunId,
              });
        const ready: AttachmentDraft = {
          ...item,
          name: meta.name || item.name,
          size: meta.size ?? item.size,
          mime: meta.mime_type || item.mime,
          status: "ready",
          progress: 100,
          meta,
          error: undefined,
        };
        setAttachments((previous) =>
          previous.map((entry) => (entry.id === item.id ? ready : entry)),
        );
        prepared.push(ready);
      } catch (error) {
        const message =
          error instanceof ApiError
            ? error.displayMessage
            : error instanceof Error
              ? error.message
              : t("conversationCenter.upload_failed");
        setAttachments((previous) =>
          previous.map((entry) =>
            entry.id === item.id
              ? { ...entry, status: "error", progress: 0, error: message }
              : entry,
          ),
        );
        return { ok: false, error, message };
      }
    }
    return { ok: true, prepared };
  };

  const confirmPartialAttachments = () => {
    const prompt = partialAttachmentPrompt;
    if (!prompt) return;
    setPartialAttachmentPrompt(null);
    const confirmed = prompt.attachments.map((item) =>
      item.meta?.extraction_state === "partial"
        ? {
            ...item,
            meta: { ...item.meta, extraction_confirmed: true },
          }
        : item,
    );
    setAttachments(confirmed);
    void submit(
      prompt.text,
      prompt.context ?? undefined,
      prompt.target,
      prompt.reportContext,
      confirmed,
      prompt.idempotencyKey || prompt.agentRunId
        ? {
            idempotencyKey: prompt.idempotencyKey,
            agentRunId: prompt.agentRunId,
          }
        : undefined,
    );
  };

  const patchMessage = (
    messageId: string,
    patch: (message: Message) => Message,
  ) => {
    setMessages((previous) =>
      previous.map((message) =>
        message.id === messageId || message.turnId === messageId
          ? patch(message)
          : message,
      ),
    );
  };

  /**
   * doc/301 T12 (QA-1): a live turn has no claim until the ledger row exists, and the
   * ledger is the only place the claim lives — deriving one here would be a second
   * measurement that could disagree with the read path. One read of the same page a
   * reload would fetch is enough; if the claim is not there yet the badge keeps saying
   * "not recorded", which is true, instead of being filled in optimistically.
   */
  const refreshTurnAnswerability = async (messageId: string) => {
    if (!context || context.type !== "session") return;
    try {
      const snapshot = await adapter.loadContext(context);
      const claim = snapshot.messages.find(
        (item) =>
          (item.turnId ?? item.id) === messageId || item.id === messageId,
      )?.answerability;
      if (claim) {
        patchMessage(messageId, (message) => ({ ...message, answerability: claim }));
      }
    } catch {
      // A failed refresh must not turn a completed answer into an error.
    }
  };

  const submit = async (
    requestedText?: string,
    requestedContext?: ConversationContext,
    requestedTarget?: ConversationTargetRef,
    requestedReportContext?: ReportContextRef,
    overrideAttachments?: AttachmentDraft[],
    replay?: { idempotencyKey?: string; agentRunId?: string },
  ) => {
    const sourceAttachments = overrideAttachments ?? attachments;
    const pendingBeforePlainText = requestState.getPending();
    const attachmentBlocked =
      pendingBeforePlainText?.state === "attachment-blocked";
    const plainTextOverride = attachmentBlocked && requestedText !== undefined;
    if (plainTextOverride && requestedText?.trim()) {
      requestState.cancelPending();
    }
    const activePending = requestState.getPending();
    if (
      !identity ||
      busy ||
      (activePending &&
        requestedText === undefined &&
        !(attachmentBlocked && sourceAttachments.length === 0))
    )
      return;
    if (
      activePending?.state === "attachment-blocked" &&
      sourceAttachments.length === 0
    ) {
      requestState.cancelPending();
    }
    if (trigger?.type === "command" && commandOptions[0]) {
      runCommand(commandOptions[0].id);
      setInput("");
      return;
    }
    const rawInput = requestedText ?? input;
    let text =
      trigger?.type === "mention" && requestedText === undefined
        ? replaceInputToken(input, trigger)
            .replace(/\s{2,}/g, " ")
            .trim()
        : rawInput.trim();
    text = stripLeadingCommand(text);
    if (!text) return;
    const targetForSubmission = requestedTarget ?? target;
    if (!targetForSubmission) {
      try {
        requestState.createPending("direct-submit");
      } catch {
        return;
      }
      trackEvent("route_requested", {
        conversationKey: draftKey,
        attributes: { requestedMode: "suggest" },
      });
      const routeOperation = requestState.beginOperation("route");
      const decision = await router.route(
        text,
        routeOperation?.controller.signal,
      );
      if (routeOperation) requestState.endOperation(routeOperation.operationId);
      if (!decision) {
        requestState.failPending({
          message: router.error ?? t("conversationCenter.route_failed"),
          stage: "route",
          failureKind: "unknown",
          retryAuthorization: "none",
        });
        return;
      }
      const autoSelected = routeAutoEligible(
        decision,
        sourceAttachments,
        "upload-enabled",
      );
      requestState.markPending({
        state: autoSelected ? "countdown" : "awaiting-choice",
        routeId: decision.route_id,
        routeDecisionRevision: activePending?.revision ?? 1,
        routeExpiresAt: decision.expires_at,
        countdownEndsAt: autoSelected
          ? new Date(Date.now() + 3000).toISOString()
          : undefined,
      });
      return;
    }
    // doc/397: the composer is locked while the kind probe says "no", but the lock
    // belongs to the input, not to this function - a mention hand-off, a retry or a
    // programmatic submit would still reach `start()` and learn "no" from the
    // middleware *after* the user's line was rendered as sent. This refuses first.
    // It needs no sentence of its own: the banner is derived from the same probe for
    // the same kind (the guard's kind is the one on screen, because `selectTarget`
    // sets the tab from the target).
    const submitExecute = kindExecuteAnswer(targetForSubmission.kind);
    if (submitExecute.known && !submitExecute.allowed) return;
    // doc/388: an agent target is chattable from the first message. The adapter
    // needs a session context, so the honest reading of "no session yet" is
    // "open one, then send" — not "please go click something on the left". The
    // permission checks stay ahead of the create call inside the helper, so a
    // refused account still learns that before anything is written.
    if (
      targetForSubmission.kind === "agent" &&
      (!(requestedContext ?? context) ||
        (requestedContext ?? context)?.type !== "session")
    ) {
      const ensured = await ensureTargetSession(targetForSubmission);
      if ("refusal" in ensured) {
        reportSessionRefusal(ensured.refusal, "agent", targetForSubmission);
        return;
      }
      requestedContext = ensured.context;
    }
    // Starting a conversation and continuing one are different permissions
    // (doc/304 §4 E155): the first message on a chat without a session opens a
    // session server-side, so it needs `chats:session:create`. Sending without
    // this check turned "you may not open a new thread" into an HTTP 403 in the
    // middle of the stream — the message was already rendered as sent. The
    // pending branch reports neither answer, because neither is known yet.
    if (
      targetForSubmission.kind === "chat" &&
      (!context || context.type !== "session")
    ) {
      if (!chatSessionCreateKnown) {
        // doc/391: same weight as the agent path — a probe still in flight is
        // news, not a warning about a refusal. doc/393: and the same place: one
        // sentence written in two literals was two voices for one fact.
        reportSessionRefusal("permission-pending", "chat", targetForSubmission);
        return;
      }
      if (!chatSessionCreate) {
        reportSessionRefusal("permission-denied", "chat", targetForSubmission);
        return;
      }
    }
    const requestId = newConversationRunId();
    const runContext: ConversationContext | null =
      requestedContext ??
      context ??
      (kind === "search"
        ? {
            id: requestId,
            targetId: targetForSubmission.id,
            kind: "search",
            type: "run",
          }
        : null);
    if (!activePending) {
      requestState.createPending("direct-submit");
    }
    requestState.markPending({
      state: "submitting",
      submitRequestId: requestId,
      targetId: targetForSubmission.id,
      targetKind: targetForSubmission.kind,
      contextId: runContext?.id,
    });
    const attachmentIdempotencyKey =
      sourceAttachments.length > 0
        ? (replay?.idempotencyKey ?? createIdempotencyKey())
        : undefined;
    const attachmentAgentRunId =
      sourceAttachments.length > 0 && targetForSubmission.kind === "agent"
        ? (replay?.agentRunId ?? `run_${createIdempotencyKey()}`)
        : undefined;
    let readyAttachments: AttachmentDraft[] = [];
    if (sourceAttachments.length > 0) {
      const uploaded = await uploadStagedAttachments(
        sourceAttachments,
        targetForSubmission,
        runContext,
        {
          idempotencyKey: attachmentIdempotencyKey,
          agentRunId: attachmentAgentRunId,
        },
      );
      if (!uploaded.ok) {
        requestState.cancelPending();
        notify(uploaded.message, { type: "error" });
        return;
      }
      const needsPartialConfirmation = uploaded.prepared.some(
        (item) =>
          item.meta?.extraction_state === "partial" &&
          item.meta?.extraction_confirmed !== true,
      );
      if (needsPartialConfirmation) {
        requestState.cancelPending();
        setAttachments(uploaded.prepared);
        setPartialAttachmentPrompt({
          text,
          target: targetForSubmission,
          context: runContext,
          reportContext: requestedReportContext,
          attachments: uploaded.prepared,
          idempotencyKey: attachmentIdempotencyKey,
          agentRunId: attachmentAgentRunId,
        });
        notify(t("conversationCenter.attachment_partial_confirm"), {
          type: "warning",
        });
        return;
      }
      readyAttachments = uploaded.prepared;
    }
    const nextMessages: Message[] = [
      ...messages,
      {
        id: `user-${requestId}`,
        role: "user",
        content: text,
        kind,
        createdAt: new Date().toISOString(),
        files: readyAttachments.map((item) => item.meta!),
      },
      {
        id: `assistant-${requestId}`,
        turnId: `assistant-${requestId}`,
        role: "assistant",
        content: "",
        kind,
        status: "streaming",
        createdAt: new Date().toISOString(),
      },
    ];
    setMessages(nextMessages);
    setInput("");
    setAttachments([]);
    setLastSubmission({
      text,
      context: runContext,
      reportContext: requestedReportContext ?? null,
      attachments: readyAttachments,
      idempotencyKey: attachmentIdempotencyKey,
      agentRunId: attachmentAgentRunId,
    });
    trackEvent("message_submitted", {
      conversationKey: draftKey,
      target: targetForSubmission,
      runId: requestId,
      requestId,
      attributes: {
        kind,
        textLength: text.length,
        attachmentCount: readyAttachments.length,
      },
    });
    setStatus("PREPARING");
    requestState.markPending({
      state: "submitting",
      submitRequestId: requestId,
      targetId: targetForSubmission.id,
      targetKind: targetForSubmission.kind,
      contextId: runContext?.id,
    });
    const activeRun: ActiveRun = {
      runId: requestId,
      requestId,
      streamId: `stream-${requestId}`,
      conversationKey: draftKey,
      context: runContext,
    };
    const sink = new ConversationEventSink();
    sinkRef.current = sink;
    activeRunRef.current = activeRun;
    let streamConnected = false;
    try {
      const stream = adapter.start({
        target: targetForSubmission,
        context: runContext ?? undefined,
        text,
        attachments: readyAttachments,
        requestId,
        conversationKey: draftKey,
        ...(attachmentIdempotencyKey
          ? { idempotencyKey: attachmentIdempotencyKey }
          : {}),
        ...(attachmentAgentRunId
          ? { agentRunId: attachmentAgentRunId }
          : {}),
        ...(requestedReportContext
          ? { reportContext: requestedReportContext }
          : {}),
      });
      abortRef.current = stream;
      trackEvent("run_started", {
        conversationKey: draftKey,
        target: targetForSubmission,
        runId: requestId,
        requestId,
        attributes: { kind, contextId: runContext?.id ?? "" },
      });
      for await (const event of stream.events) {
        if (activeRunRef.current !== activeRun) break;
        if (
          event.target.id !== targetForSubmission.id ||
          event.target.kind !== targetForSubmission.kind
        ) {
          abortRef.current?.abort();
          requestState.failPending({
            message: t("conversationCenter.route_select_failed"),
            stage: "stream",
            failureKind: "unknown",
            retryAuthorization: "none",
          });
          break;
        }
        if (!streamConnected) {
          streamConnected = true;
          setStatus("STREAMING");
          requestState.markPending({ state: "stream-connected" });
        }
        if (event.type !== "stream.completed") {
          requestState.markPending({ state: "executing" });
        }
        sink.push(event, activeRun);
        if (event.context) {
          const eventContext = event.context;
          const contextChanged = activeRun.context?.id !== event.context.id;
          const previousTitle = activeRun.context
            ? contextTitle(activeRun.context)
            : undefined;
          const nextContext =
            eventContext.type === "run"
              ? eventContext
              : {
                  ...eventContext,
                  title: contextTitle(eventContext) || previousTitle || text,
                  ...(eventContext.updatedAt ? {} : { updatedAt: Date.now() }),
                };
          setContext(nextContext);
          updateContext(nextContext);
          activeRun.context = nextContext;
          if (contextChanged) syncUrl(kind, targetForSubmission, nextContext);
        }
        if (event.type === "message.started") {
          patchMessage(`assistant-${requestId}`, (message) => ({
            ...message,
            id: event.messageId,
            turnId: event.messageId,
          }));
        } else if (event.type === "message.delta") {
          patchMessage(event.messageId, (message) => ({
            ...message,
            content: message.content + event.delta,
          }));
        } else if (event.type === "citation.added") {
          patchMessage(event.messageId, (message) => ({
            ...message,
            citations: [
              ...(message.citations ?? []).filter(
                (item) =>
                  !(
                    item.name === event.citation.name &&
                    item.content === event.citation.content
                  ),
              ),
              event.citation,
            ],
          }));
        } else if (event.type === "message.completed") {
          patchMessage(event.messageId, (message) => ({
            ...message,
            status: "completed",
          }));
        } else if (event.type === "usage.updated") {
          patchMessage(
            event.messageId ?? `assistant-${requestId}`,
            (message) => ({ ...message, usage: event.usage }),
          );
        } else if (event.type === "error.occurred") {
          if (isCanvasNotConversational(event.error.businessCode)) {
            // doc/393: 40162 is not the model failing, it is this target refusing to
            // be a conversation. It gets the sentence the list-level guard already
            // prints, a bubble that says refused rather than broken, and a banner
            // with no action - no permission will change a pipeline into an agent.
            const sentence = t("conversationCenter.agent_type_denied");
            setSessionObstacle({
              refusal: "not-conversational",
              target: targetForSubmission,
            });
            requestState.failPending({
              businessCode: event.error.businessCode,
              message: sentence,
              stage: "stream",
              failureKind: "deterministic",
              retryAuthorization: "none",
            });
            patchMessage(event.messageId ?? `assistant-${requestId}`, (message) => ({
              ...message,
              status: "failed",
              error: sentence,
              errorCode: "unsupported_target",
            }));
            continue;
          }
          if (event.error.failureKind === "unknown") {
            requestState.markPending({
              state: "execution-unknown",
              error: {
                code: event.error.errorCode,
                message: event.error.displayMessage,
                stage: event.context ? "stream" : "submit",
                failureKind: "unknown",
                retryAuthorization: "none",
              },
            });
          } else {
            requestState.failPending({
              code: event.error.errorCode,
              message: event.error.displayMessage,
              stage: "stream",
              failureKind: "deterministic",
              retryAuthorization: event.error.retryAuthorization,
            });
          }
          patchMessage(
            event.messageId ?? `assistant-${requestId}`,
            (message) => ({
              ...message,
              status: "failed",
              error: event.error.displayMessage,
              errorCode: event.error.errorCode,
            }),
          );
        } else if (event.type === "cancelled") {
          patchMessage(
            event.messageId ?? `assistant-${requestId}`,
            (message) => ({ ...message, status: "cancelled" }),
          );
        } else if (event.type === "stream.completed") {
          const finalStatus: RunFinalStatus = event.finalStatus;
          setStatus(
            finalStatus === "completed"
              ? "COMPLETED"
              : finalStatus === "failed"
                ? "FAILED"
                : "CANCELLED",
          );
          patchMessage(`assistant-${requestId}`, (message) => ({
            ...message,
            status: finalStatus === "completed" ? "completed" : finalStatus,
          }));
          trackEvent(
            finalStatus === "completed"
              ? "run_completed"
              : finalStatus === "failed"
                ? "run_failed"
                : "run_cancelled",
            {
              conversationKey: draftKey,
              target: targetForSubmission,
              runId: requestId,
              requestId,
              traceId: event.traceId,
              attributes: { kind, finalStatus },
            },
          );
          if (finalStatus === "completed") {
            requestState.completePending();
            void refreshTurnAnswerability(
              event.messageId ?? `assistant-${requestId}`,
            );
          } else if (
            finalStatus === "failed" &&
            requestState.getPending()?.state !== "failed" &&
            requestState.getPending()?.state !== "execution-unknown"
          ) {
            requestState.failPending(
              {
                message: t("conversationCenter.run_failed"),
                stage: "stream",
                failureKind: "unknown",
                retryAuthorization: "none",
              },
              "execution-unknown",
            );
          } else if (
            finalStatus === "cancelled" &&
            requestState.getPending()?.state !== "failed" &&
            requestState.getPending()?.state !== "execution-unknown"
          ) {
            requestState.cancelPending();
          }
        }
      }
    } catch (error) {
      if (error instanceof ApiError && isCanvasNotConversational(error.code)) {
        const sentence = t("conversationCenter.agent_type_denied");
        setSessionObstacle({
          refusal: "not-conversational",
          target: targetForSubmission,
        });
        setStatus("FAILED");
        requestState.failPending({
          businessCode: error.code,
          message: sentence,
          stage: "submit",
          failureKind: "deterministic",
          retryAuthorization: "none",
        });
        patchMessage(`assistant-${requestId}`, (item) => ({
          ...item,
          status: "failed",
          error: sentence,
          errorCode: "unsupported_target",
        }));
        return;
      }
      const message =
        error instanceof ApiError
          ? error.displayMessage
          : error instanceof Error
            ? error.message
            : String(error);
      trackEvent("run_failed", {
        conversationKey: draftKey,
        target: targetForSubmission,
        runId: requestId,
        requestId,
        attributes: { kind },
      });
      setStatus("FAILED");
      if (error instanceof DOMException && error.name === "TimeoutError") {
        requestState.failPending({
          message,
          stage: "submit",
          failureKind: "unknown",
          retryAuthorization: "none",
        });
      } else {
        requestState.failPending({
          message,
          stage: "submit",
          failureKind: "deterministic",
          retryAuthorization: "none",
        });
      }
      patchMessage(`assistant-${requestId}`, (item) => ({
        ...item,
        status: "failed",
        error: message,
        errorCode: "model_failure",
      }));
      if (
        error instanceof ApiError &&
        typeof error.code === "number" &&
        error.code >= 41422 &&
        error.code <= 41427 &&
        lastSubmission?.attachments.length
      ) {
        setAttachments(
          lastSubmission.attachments.map((item) => ({
            ...item,
            status: "error",
            progress: 0,
            error: message,
          })),
        );
      }
      notify(message, { type: "error" });
    } finally {
      abortRef.current = null;
      activeRunRef.current = null;
    }
  };
  submitRef.current = submit;

  /**
   * A14: a chip in the report workspace becomes a real chat turn in *this* session.
   *
   * Not a new conversation and not a new report: the answer has to see the same
   * history the reader saw, or the follow-up would be a fresh question about a
   * document the assistant has never discussed. The attachment travels as three keys
   * — the server reads the body, so the browser cannot put words in the report.
   */
  const sendReportFollowUp = useCallback(
    (request: ReportFollowUpRequest) => {
      if (busy) {
        notify(t("conversationCenter.report_followup_busy"), {
          type: "warning",
        });
        return;
      }
      const chatContext = context?.kind === "chat" ? context : undefined;
      closeReportWorkspace();
      void submitRef.current?.(request.text, chatContext, undefined, {
        report_id: request.reportId,
        revision: request.revision,
        ...(request.sectionKey ? { section_key: request.sectionKey } : {}),
      });
    },
    [busy, closeReportWorkspace, context, notify, t],
  );

  const retry = () => {
    const activePending = requestState.getPending();
    if (
      !lastSubmission ||
      busy ||
      (activePending &&
        activePending.error?.retryAuthorization !== "safe-retry")
    )
      return;
    trackEvent("retry_clicked", {
      conversationKey: draftKey,
      target: target ?? undefined,
      attributes: { kind },
    });
    void submit(
      lastSubmission.text,
      undefined,
      undefined,
      lastSubmission.reportContext ?? undefined,
      lastSubmission.attachments.length > 0
        ? lastSubmission.attachments
        : undefined,
      {
        idempotencyKey: lastSubmission.idempotencyKey,
        agentRunId: lastSubmission.agentRunId,
      },
    );
  };

  const retryMessage = (turnId: string) => {
    const activePending = requestState.getPending();
    if (
      busy ||
      (activePending &&
        activePending.error?.retryAuthorization !== "safe-retry")
    )
      return;
    const failedIndex = messages.findIndex(
      (message) => message.id === turnId || message.turnId === turnId,
    );
    if (failedIndex < 0) {
      retry();
      return;
    }
    const userMessage = [...messages.slice(0, failedIndex)]
      .reverse()
      .find((message) => message.role === "user");
    trackEvent("retry_clicked", {
      conversationKey: draftKey,
      target: target ?? undefined,
      attributes: { kind, messageId: turnId },
    });
    const replay =
      lastSubmission &&
      (userMessage?.content ?? lastSubmission.text) === lastSubmission.text
        ? lastSubmission
        : null;
    void submit(
      userMessage?.content ?? lastSubmission?.text,
      undefined,
      undefined,
      undefined,
      replay && replay.attachments.length > 0
        ? replay.attachments
        : undefined,
      replay
        ? {
            idempotencyKey: replay.idempotencyKey,
            agentRunId: replay.agentRunId,
          }
        : undefined,
    );
  };

  const loadEarlierMessages = async () => {
    if (!context || !messageCursor || busy) return;
    try {
      const page = await adapter.loadMoreMessages(context, messageCursor);
      scrollPinningRef.current?.beginLoadEarlier(page.items.length);
      setMessages((previous) => [...page.items, ...previous]);
      setMessageCursor(page.nextCursor);
    } catch (error) {
      notify(
        error instanceof ApiError
          ? error.displayMessage
          : t("conversationCenter.context_load_failed"),
        { type: "error" },
      );
    }
  };

  const onRate = async (
    turnId: string,
    rating: "positive" | "negative",
    comment?: string,
    attribution?: string,
  ) => {
    if (!target || kind !== "chat" || !context || context.type !== "session")
      return;
    try {
      await api.post("/chat/feedback", {
        chat_id: target.id,
        session_id: context.id,
        message_id: turnId,
        request_id: feedbackRequestId(turnId),
        rating,
        ...(comment ? { comment } : {}),
        ...(rating === "negative" && attribution ? { attribution } : {}),
      });
      patchMessage(turnId, (message) => ({ ...message, feedback: rating }));
      trackEvent("feedback_submitted", {
        conversationKey: draftKey,
        target,
        attributes: { kind, rating, messageId: turnId },
      });
      notify(t("conversationCenter.feedback_saved"), { type: "success" });
    } catch (error) {
      notify(
        error instanceof ApiError
          ? error.displayMessage
          : t("conversationCenter.feedback_failed"),
        { type: "error" },
      );
    }
  };

  const createKnowledgeTask = async (turnId: string) => {
    if (!identity?.id) return;
    const requestId = feedbackRequestId(turnId);
    const assistantIndex = messages.findIndex(
      (message) => message.id === turnId || message.turnId === turnId,
    );
    const question = [
      ...messages.slice(
        0,
        assistantIndex < 0 ? messages.length : assistantIndex,
      ),
    ]
      .reverse()
      .find((message) => message.role === "user")?.content;
    const failedMessage =
      assistantIndex >= 0 ? messages[assistantIndex] : undefined;
    const description = [
      question ? `问题摘要：${question}` : "",
      failedMessage?.feedback === "negative"
        ? "反馈类型：negative"
        : "反馈类型：no_answer",
      failedMessage?.content
        ? `回答摘要：${failedMessage.content.slice(0, 500)}`
        : "",
      failedMessage?.traceId ? `Trace ID：${failedMessage.traceId}` : "",
    ]
      .filter(Boolean)
      .join("\n");
    try {
      await api.post("/knowledge-tasks", {
        source_request_id: requestId,
        title: question
          ? `跟进：${question.slice(0, 80)}`
          : `跟进无答案或负面反馈 ${requestId}`,
        description,
        category: "knowledge",
        owner_id: identity.id,
        priority: "medium",
      });
      trackEvent("knowledge_task_created", {
        conversationKey: draftKey,
        target: target ?? undefined,
        attributes: { kind, requestId, messageId: turnId },
      });
      notify(t("conversationCenter.knowledge_task_created"), {
        type: "success",
      });
    } catch (error) {
      notify(
        error instanceof ApiError
          ? error.displayMessage
          : t("conversationCenter.knowledge_task_failed"),
        { type: "error" },
      );
    }
  };

  const openContextSource = (turnId: string) => {
    const requestId = feedbackRequestId(turnId);
    if (requestId) setContextSourceRequest(requestId);
  };

  const handleKeyDown = (event: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (composingRef.current || event.nativeEvent.isComposing) return;
    if (paletteOpen) {
      if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        event.preventDefault();
        const count =
          trigger?.type === "command"
            ? commandOptions.length
            : targetOptions.length;
        const nextIndex =
          (activeOption.current + (event.key === "ArrowDown" ? 1 : count - 1)) %
          Math.max(1, count);
        activeOption.current = nextIndex;
        setActiveOptionIndex(nextIndex);
        return;
      }
      if (event.key === "Enter") {
        event.preventDefault();
        if (trigger?.type === "command")
          runCommand(
            commandOptions[activeOptionIndex]?.id ??
              commandOptions[0]?.id ??
              "",
          );
        else if (targetOptions[activeOptionIndex])
          void chooseValidatedTarget(targetOptions[activeOptionIndex]);
        return;
      }
      if (event.key === "Tab") {
        event.preventDefault();
        if (trigger?.type === "command" && commandOptions[activeOptionIndex])
          setInput(
            replaceInputToken(
              input,
              trigger,
              commandOptions[activeOptionIndex].label,
            ),
          );
        return;
      }
      if (event.key === "Escape") {
        event.preventDefault();
        if (trigger)
          setInput((previous) => replaceInputToken(previous, trigger));
        return;
      }
    }
    if (event.key === "Enter" && !event.shiftKey) {
      event.preventDefault();
      void submit();
    }
  };

  if (identityLoading) {
    return (
      <div className="flex h-full items-center justify-center text-muted-foreground">
        <Loader2 className="mr-2 size-4 animate-spin" />
        {t("conversationCenter.loading")}
      </div>
    );
  }

  if (accessibleKinds.length === 0) {
    return (
      <div className="p-10 text-muted-foreground">
        {t("conversationCenter.no_access")}
      </div>
    );
  }

  if (reportWorkspaceOpen) {
    return (
      <div className="h-full min-h-0 overflow-hidden p-4">
        <ReportWorkspace
          adapter={adapters.report}
          identity={identity}
          onClose={closeReportWorkspace}
          initialDatasetIds={initialReportDatasetIds}
          // A run started from this conversation records where it came from, so the
          // report centre can hand the reader back to the same chat and session.
          originChatId={context?.targetId ?? target?.id ?? ""}
          originSessionId={context?.id ?? ""}
          // Only a chat can answer a follow-up: from any other surface the chips are
          // not rendered at all, so there is no button that looks clickable and does
          // nothing.
          onFollowUp={
            (target?.kind ?? "chat") === "chat" ? sendReportFollowUp : undefined
          }
        />
      </div>
    );
  }

  return (
    <div className="h-full min-h-0 overflow-hidden p-4">
      <ConversationShell
        className="h-full"
        sidebarLabel={t("conversationCenter.sidebar_toggle")}
        sidebarCloseToken={sidebarCloseToken}
        messages={messages}
        busy={busy}
        emptyText={target ? t("conversationCenter.empty") : ""}
        scrollRef={scrollRef}
        scrollSessionKey={context ? `${kind}:${context.id}` : draftKey}
        scrollPinningRef={scrollPinningRef}
        messagesAriaLabel={t("conversationCenter.title")}
        sidebarClassName="w-80 shrink-0 overflow-y-auto border-r pr-3"
        beforeMessages={
          messages.length === 0 ? (
            <AssistantEmptyState
              targetId={target?.id}
              targetName={target?.name}
              kind={kind}
              onSelectPrompt={(question) => {
                setInput(question);
                focusInput();
              }}
            />
          ) : undefined
        }
        sidebar={
          <div className="flex min-h-full flex-col gap-3">
            <div
              className="grid shrink-0 grid-cols-2 gap-1"
              role="group"
              aria-label={t("conversationCenter.title")}
            >
              <Tooltip>
                <TooltipTrigger asChild>
                  <Button
                    size="icon"
                    variant={
                      kind === "chat" || kind === "agent"
                        ? "default"
                        : "outline"
                    }
                    className="h-11 w-full md:h-9"
                    disabled={!chatAccess && !agentAccess}
                    aria-label={t("conversationCenter.tab_unified")}
                    aria-pressed={kind === "chat" || kind === "agent"}
                    title={
                      kind === "agent"
                        ? t("conversationCenter.kind_agent")
                        : t("conversationCenter.kind_chat")
                    }
                    onClick={() => selectKind(chatAccess ? "chat" : "agent")}
                  >
                    <MessageSquare className="size-4" />
                  </Button>
                </TooltipTrigger>
                <TooltipContent>
                  {t("conversationCenter.tab_unified")}
                </TooltipContent>
              </Tooltip>
              <Tooltip>
                <TooltipTrigger asChild>
                  <Button
                    size="icon"
                    variant={kind === "search" ? "default" : "outline"}
                    className="h-11 w-full md:h-9"
                    disabled={!searchAccess}
                    aria-label={t("conversationCenter.kind_search")}
                    aria-pressed={kind === "search"}
                    title={t("conversationCenter.kind_search")}
                    onClick={() => selectKind("search")}
                  >
                    <Search className="size-4" />
                  </Button>
                </TooltipTrigger>
                <TooltipContent>
                  {t("conversationCenter.kind_search")}
                </TooltipContent>
              </Tooltip>
            </div>
            {kind === "search" && (
              <p className="rounded border bg-muted/40 px-2 py-1 text-xs text-muted-foreground">
                {t("conversationCenter.search_ephemeral")}
              </p>
            )}
            <div className="relative shrink-0">
              <Search className="absolute left-2 top-2.5 size-4 text-muted-foreground" />
              <Input
                value={targetQuery}
                onChange={(event) => setTargetQuery(event.target.value)}
                placeholder={t("conversationCenter.search_targets")}
                aria-label={t("conversationCenter.search_targets")}
                className="pl-8"
              />
              {targetsLoading && (
                <Loader2 className="absolute right-2 top-2 size-4 animate-spin text-muted-foreground" />
              )}
            </div>
            <div className="min-h-0 flex-1 space-y-3 overflow-y-auto pr-1">
              {recentTargets.length > 0 && (
                <div className="space-y-1">
                  <div className="text-xs font-medium text-muted-foreground">
                    {t("conversationCenter.recent")}
                  </div>
                  {recentTargets.map((entry) => (
                    <button
                      key={`${entry.target.kind}:${entry.target.id}`}
                      type="button"
                      aria-current={
                        target?.id === entry.target.id &&
                        target?.kind === entry.target.kind
                      }
                      aria-label={t("conversationCenter.target_option_label", {
                        name: entry.displayName,
                      })}
                      className={`w-full rounded px-2 py-2.5 text-left text-sm hover:bg-muted ${target?.id === entry.target.id && target?.kind === entry.target.kind ? "bg-muted" : ""}`}
                      onClick={() => void chooseValidatedTarget(entry.target)}
                    >
                      <div className="truncate">{entry.displayName}</div>
                      <div className="truncate text-xs text-muted-foreground">
                        {t(`conversationCenter.kind_${entry.target.kind}`)}
                      </div>
                      <div className="text-xs text-muted-foreground">
                        {new Date(
                          entryTimestamp(entry.target),
                        ).toLocaleString()}
                      </div>
                    </button>
                  ))}
                </div>
              )}
              <div className="text-xs font-medium text-muted-foreground">
                {targetQuery.trim()
                  ? t("conversationCenter.search_results")
                  : t("conversationCenter.available_targets")}
              </div>
              {targets.map((item) => (
                <button
                  key={`${item.kind}:${item.id}`}
                  type="button"
                  aria-current={
                    target?.id === item.id && target?.kind === item.kind
                  }
                  aria-label={t("conversationCenter.target_option_label", {
                    name: item.name,
                  })}
                  className={`w-full rounded px-2 py-2.5 text-left hover:bg-muted ${target?.id === item.id && target?.kind === item.kind ? "bg-muted" : ""}`}
                  onClick={() => void chooseValidatedTarget(item)}
                >
                  <TargetMeta target={item} translate={t} />
                </button>
              ))}
              {!targetsLoading && targets.length === 0 && (
                <div className="p-2 text-sm text-muted-foreground">
                  {t("conversationCenter.no_targets")}
                </div>
              )}
              {kind === "search" && searchTargetCursor && (
                <Button
                  size="sm"
                  variant="ghost"
                  className="mt-1 w-full"
                  disabled={targetsLoading}
                  onClick={() => void loadMoreSearchTargets()}
                >
                  {targetsLoading ? (
                    <Loader2 className="size-4 animate-spin" />
                  ) : (
                    t("conversationCenter.load_more")
                  )}
                </Button>
              )}
            </div>
            {target && (
              <div className="shrink-0 rounded border bg-muted/30 p-2">
                <div className="text-xs font-medium text-muted-foreground">
                  {t("conversationCenter.current_target")}
                </div>
                <div className="truncate text-base font-semibold">
                  {target.name}
                </div>
                <div className="truncate text-xs text-muted-foreground">
                  {targetSubtitle(target, t)}
                </div>
                {target.knowledgeScope?.length ? (
                  <div className="mt-1 truncate text-xs text-muted-foreground">
                    {t("conversationCenter.knowledge_scope")}
                    {target.knowledgeScope.slice(0, 2).join("、")}
                    {target.knowledgeScope.length > 2
                      ? ` +${target.knowledgeScope.length - 2}`
                      : ""}
                  </div>
                ) : null}
              </div>
            )}
            {target && kind !== "search" && (
              <div className="flex min-h-0 flex-1 flex-col border-t pt-2">
                <div className="mb-1 flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-muted-foreground">
                    {t("conversationCenter.contexts")}
                  </span>
                  <Button
                    size="sm"
                    // 手机上这是一颗拇指要按的按钮：`size="sm"` 的 32px 在扫查里被点名过
                    // （doc/401 的 44px 口径）。桌面保持原来的密度。
                    className="min-h-11 md:min-h-0"
                    variant={context ? "outline" : "default"}
                    disabled={
                      (kind === "agent"
                        ? agentSessionCreatePending
                        : chatSessionCreatePending) ||
                      !target ||
                      (kind === "agent"
                        ? !agentSessionCreate || !adapters.agent.createSession
                        : !chatSessionCreate || !adapters.chat.createSession)
                    }
                    aria-current={!context}
                    onClick={() => {
                      closePanelAfterChoice();
                      void resetContext();
                    }}
                  >
                    {t("conversationCenter.new_context")}
                  </Button>
                </div>
                <div className="min-h-0 flex-1 space-y-2 overflow-y-auto">
                  {contextsLoading ? (
                    <Loader2 className="size-4 animate-spin" />
                  ) : (
                    CONTEXT_TIME_GROUPS.map(({ key, labelKey }) => {
                      const group = groupedContexts[key];
                      if (!group.length) return null;
                      return (
                        <div key={key} className="space-y-1">
                          <div className="text-xs font-medium text-muted-foreground">
                            {t(labelKey)}
                          </div>
                          {group.map((item) => (
                            <button
                              key={item.id}
                              type="button"
                              aria-current={context?.id === item.id}
                              className={`min-h-11 w-full rounded px-2 py-1 text-left text-sm hover:bg-muted md:min-h-0 ${context?.id === item.id ? "bg-muted" : ""}`}
                              onClick={() => {
                                closePanelAfterChoice();
                                void selectContext(item);
                              }}
                            >
                              <div className="truncate">
                                {contextTitle(item) ||
                                  t("conversationCenter.unnamed_context")}
                              </div>
                              {item.updatedAt ? (
                                <div className="text-xs text-muted-foreground">
                                  {new Date(item.updatedAt).toLocaleString()}
                                </div>
                              ) : null}
                            </button>
                          ))}
                        </div>
                      );
                    })
                  )}
                  {contextCursor && (
                    <Button
                      size="sm"
                      variant="ghost"
                      className="mt-1 w-full"
                      disabled={contextsLoading}
                      onClick={() => void loadMoreContexts()}
                    >
                      {contextsLoading ? (
                        <Loader2 className="size-4 animate-spin" />
                      ) : (
                        t("conversationCenter.load_more")
                      )}
                    </Button>
                  )}
                </div>
              </div>
            )}
            <CrossAppSessionIndex className="shrink-0" />
          </div>
        }
        toolbar={
          <>
            <AssistantHeader
              target={target}
              status={status}
              busy={busy}
              kind={kind}
              context={context}
              messages={messages}
              exportDisabled={capabilities.export === false}
              onHelpToggle={() => setHelpOpen((previous) => !previous)}
              onExport={(format) =>
                trackEvent("export_clicked", {
                  conversationKey: draftKey,
                  target: target ?? undefined,
                  attributes: { kind, format },
                })
              }
            />
            {(capabilities.attachments ||
              (!target && (chatAccess || agentAccess))) && (
              <input
                ref={fileInputRef}
                type="file"
                multiple
                className="hidden"
                onChange={(event) => {
                  const files = Array.from(event.target.files ?? []);
                  if (files.length) void addFiles(files);
                  event.target.value = "";
                }}
              />
            )}
          </>
        }
        afterMessages={
          <>
            {messageCursor && !busy && (
              <div className="mb-2 flex justify-center">
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => void loadEarlierMessages()}
                >
                  {t("conversationCenter.load_earlier")}
                </Button>
              </div>
            )}
            {helpOpen && (
              <div className="rounded border bg-muted/30 p-3 text-sm">
                <div className="mb-1 font-medium">
                  {t("conversationCenter.help_title")}
                </div>
                <div>{t("conversationCenter.help_body")}</div>
              </div>
            )}
            {requestState.pending?.state === "attachment-blocked" ? (
              <div
                role="alert"
                className="mb-2 flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-sm"
              >
                <span>{t("conversationCenter.attachment_blocked_hint")}</span>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    const text = input.trim();
                    if (text) void submit(text);
                  }}
                >
                  {t("conversationCenter.attachment_send_plain_text")}
                </Button>
              </div>
            ) : null}
            {partialAttachmentPrompt ? (
              <div
                role="alert"
                className="mb-2 flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-sm"
              >
                <span>{t("conversationCenter.attachment_partial_confirm")}</span>
                <div className="flex gap-2">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => setPartialAttachmentPrompt(null)}
                  >
                    {t("conversationCenter.cancel")}
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    onClick={confirmPartialAttachments}
                  >
                    {t("conversationCenter.attachment_partial_confirm_action")}
                  </Button>
                </div>
              </div>
            ) : null}
            {obstacleSentence ? (
              <div
                role="alert"
                className="mb-2 flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-sm"
              >
                <span>{obstacleSentence}</span>
                {/* doc/391: the sentence alone left the operator with nothing to
                    do but guess. doc/393: the action follows the word - a create
                    that never landed is replayed, a permission that may have
                    changed is asked again, and a pipeline offers neither.
                    doc/397: a *kind* refusal also ends with 「重新检查权限」: the
                    allow may have been granted in another tab, and the probe is
                    the only thing that can turn the sentence off. */}
                {kindExecuteDenied ? (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => void recheckKindExecute(activeKind)}
                  >
                    {t("conversationCenter.recheck_permission")}
                  </Button>
                ) : sessionObstacleView?.refusal === "permission-pending" ||
                  sessionObstacleView?.refusal === "permission-denied" ? (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() =>
                      void recheckSessionPermission(sessionObstacleView)
                    }
                  >
                    {t("conversationCenter.recheck_permission")}
                  </Button>
                ) : sessionObstacleView?.refusal === "unknown" ? (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => void retryUnknownSession()}
                  >
                    {t("conversationCenter.retry")}
                  </Button>
                ) : null}
              </div>
            ) : null}
            {router.decision &&
            ((!target && router.status !== "routing") ||
              router.status === "selecting" ||
              router.status === "bootstrapping") ? (
              <RouteDecisionCard
                decision={router.decision}
                status={router.status}
                autoEligible={routeAutoEligible(
                  router.decision,
                  requestState.getPending()?.attachmentSnapshot ??
                    requestState.composer.attachments,
                  "upload-enabled",
                )}
                error={router.error}
                onChoose={(candidate) => void chooseRouteCandidate(candidate)}
                onDismiss={router.reset}
                translate={t}
              />
            ) : null}
            {!target &&
            router.status === "failed" &&
            !router.decision &&
            router.error ? (
              <p
                role="alert"
                className="rounded-md border border-destructive/40 bg-destructive/10 p-3 text-sm text-destructive"
              >
                {router.error}
              </p>
            ) : null}
          </>
        }
        input={
          <ConversationCenterInput
            input={input}
            inputRef={inputRef}
            attachments={attachments}
            paletteOpen={paletteOpen}
            paletteId={paletteId}
            activeOptionIndex={activeOptionIndex}
            activeOptionId={activeOptionId}
            commandOptions={commandOptions}
            targetOptions={targetOptions}
            disabled={composerLocked}
            busy={busy}
            canAttach={
              capabilities.attachments ||
              (!target && (chatAccess || agentAccess))
            }
            onAttachClick={() => fileInputRef.current?.click()}
            onChange={(value) => {
              setInput(value);
              activeOption.current = 0;
              setActiveOptionIndex(0);
            }}
            onKeyDown={handleKeyDown}
            onCompositionStart={() => {
              composingRef.current = true;
              setComposing(true);
            }}
            onCompositionEnd={() => {
              composingRef.current = false;
              setComposing(false);
              activeOption.current = 0;
            }}
            onRemoveAttachment={(id) => {
              setPartialAttachmentPrompt(null);
              setAttachments((previous) =>
                previous.filter((file) => file.id !== id),
              );
            }}
            onRunCommand={runCommand}
            onChooseTarget={(target) => void chooseValidatedTarget(target)}
            onCancel={() => cancelActive()}
            onSubmit={() => void submit()}
          />
        }
        onRate={kind === "chat" ? onRate : undefined}
        onCreateKnowledgeTask={
          kind === "chat" || kind === "agent"
            ? (turnId) => void createKnowledgeTask(turnId)
            : undefined
        }
        onRegenerate={retryMessage}
        onOpenCitation={(citation) => {
          setOpenCitation(citation);
          if (citation)
            trackEvent("citation_clicked", {
              conversationKey: draftKey,
              target: target ?? undefined,
              attributes: { kind, citationName: citation.name },
            });
        }}
        onOpenContextSource={
          contextSourceAccess ? openContextSource : undefined
        }
      />
      <ConversationCitationViewer
        citation={openCitation}
        onCitationChange={setOpenCitation}
        documentEnabled={chatRead}
      />
      <ContextSourceDialog
        requestId={contextSourceRequest || undefined}
        open={contextSourceRequest !== ""}
        onOpenChange={(open) => {
          if (!open) setContextSourceRequest("");
        }}
      />
    </div>
  );
}
