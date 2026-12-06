import { useEffect, useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from "react";
import { useTranslate } from "ra-core";
import { useIsMobile } from "@/hooks/use-mobile";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/ui/sheet";
import { ArrowDown, PanelLeft } from "lucide-react";
import { featureFlags } from "../../lib/featureFlags";
import { ConversationMessageList } from "./ConversationMessageList";
import { useConversationScrollPinning } from "./use-conversation-scroll-pinning";
import { useTopScrollFade } from "./use-top-scroll-fade";
import type { Citation, Message, Rating } from "./workbench-types";

export interface ConversationScrollPinningApi {
  scrollToLatest: () => void;
  beginLoadEarlier: (batchCount: number) => void;
}

interface ConversationShellProps {
  messages: Message[];
  busy?: boolean;
  emptyText?: string;
  sidebar?: ReactNode;
  toolbar?: ReactNode;
  input?: ReactNode;
  beforeMessages?: ReactNode;
  afterMessages?: ReactNode;
  className?: string;
  sidebarClassName?: string;
  /**
   * The sidebar is a *panel*, not a column, on phones.
   *
   * doc/398: it used to be `max-md:h-[30dvh]` — a permanently visible block that
   * took a third of the screen before a single message was drawn, so on a 390×844
   * phone the conversation itself got the smaller half. Below `md` the same tree
   * now lives behind a drawer, which is what every chat client does; the desktop
   * layout is unchanged.
   */
  sidebarLabel?: string;
  /**
   * Increment this when the user has *chosen* something in the sidebar, and the
   * drawer gets out of the way. `0`/absent means "nothing chosen yet".
   *
   * This is a token and not the selection itself, because the centre also selects a
   * target on its own — the first accessible app, a restored recent target, a
   * bootstrapped session. Those are not choices: a drawer that snaps shut while the
   * user is reading it is exactly the bug this prop exists to avoid (doc/398).
   */
  sidebarCloseToken?: number;
  messageListClassName?: string;
  scrollClassName?: string;
  scrollRef?: RefObject<HTMLDivElement | null>;
  legacyScrollBehavior?: "force-bottom" | "none";
  scrollSessionKey?: string;
  scrollPinningRef?: RefObject<ConversationScrollPinningApi | null>;
  messagesAriaLabel?: string;
  commentTurn?: string;
  commentText?: string;
  onCommentTextChange?: (value: string) => void;
  onRate?: (turnId: string, rating: Rating, comment?: string) => void;
  onOpenComment?: (turnId: string) => void;
  onCancelComment?: () => void;
  onCopy?: (content: string) => void;
  onRegenerate?: (turnId: string) => void;
  onOpenCitation?: (citation: Citation) => void;
  onOpenDocument?: (citation: Citation) => void;
  onCreateKnowledgeTask?: (turnId: string) => void;
  onOpenContextSource?: (turnId: string) => void;
}

export function ConversationShell({
  messages,
  busy = false,
  emptyText,
  sidebar,
  toolbar,
  input,
  beforeMessages,
  afterMessages,
  className = "",
  sidebarClassName,
  sidebarLabel,
  sidebarCloseToken,
  messageListClassName = "space-y-3",
  scrollClassName,
  scrollRef,
  legacyScrollBehavior = "none",
  scrollSessionKey = "",
  scrollPinningRef,
  messagesAriaLabel,
  commentTurn,
  commentText,
  onCommentTextChange,
  onRate,
  onOpenComment,
  onCancelComment,
  onCopy,
  onRegenerate,
  onOpenCitation,
  onOpenDocument,
  onCreateKnowledgeTask,
  onOpenContextSource,
}: ConversationShellProps) {
  const t = useTranslate();
  const [drawerOpen, setDrawerOpen] = useState(false);
  // 面板只挂一次：断点决定它挂在桌面列还是手机抽屉里（doc/398）。两份都挂的话，
  // 同一个面板会取两遍数据、渲染两棵树，测试里的 `.first()` 还会指到看不见的那份。
  const isMobile = useIsMobile();
  // 回调每次渲染都是新的：把它放进 ref，否则上面那个 effect 会在每一帧重跑，
  // 抽屉既关不掉也开不回来。
  // 只在令牌真的动了的那一刻收抽屉。挂载时它可能已经是 1（上一次选择留下的），
  // 那时收抽屉等于把用户刚点开的抽屉又抢走。
  const lastCloseToken = useRef(sidebarCloseToken);
  useEffect(() => {
    if (sidebarCloseToken === lastCloseToken.current) return;
    lastCloseToken.current = sidebarCloseToken;
    setDrawerOpen(false);
  }, [sidebarCloseToken]);
  const scrollPinningEnabled = featureFlags.scrollPinning;
  const scrollFadeEnabled = featureFlags.scrollFade;
  const scrollPinning = useConversationScrollPinning({
    enabled: scrollPinningEnabled,
    messagesVersion: messages,
    sessionKey: scrollSessionKey,
    scrollRef,
  });
  const showTopScrollFade = useTopScrollFade({
    enabled: scrollFadeEnabled,
    containerRef: scrollRef,
  });

  useLayoutEffect(() => {
    if (
      !scrollPinningEnabled &&
      legacyScrollBehavior === "force-bottom" &&
      scrollRef?.current
    ) {
      scrollRef.current.scrollTop = scrollRef.current.scrollHeight;
    }
  }, [legacyScrollBehavior, messages, scrollPinningEnabled, scrollRef]);

  useEffect(() => {
    if (!scrollPinningRef) return;
    scrollPinningRef.current = {
      scrollToLatest: scrollPinning.scrollToLatest,
      beginLoadEarlier: scrollPinning.beginLoadEarlier,
    };
  }, [
    scrollPinning.beginLoadEarlier,
    scrollPinning.scrollToLatest,
    scrollPinningRef,
  ]);

  return (
    <div className={`flex min-h-0 min-w-0 ${className}`}>
      {/* One panel, one mount. The breakpoint decides *which* container holds it,
          and the container decides the CSS breakpoint on its own — a phone never
          mounts the desktop column and a desktop never mounts the drawer, so the
          panel's own data fetches and state run once (doc/398). */}
      {sidebar && !isMobile ? (
        <div className={`hidden md:block ${sidebarClassName ?? ""}`}>{sidebar}</div>
      ) : null}
      <div className="flex min-h-0 min-w-0 flex-1 flex-col gap-3">
        {sidebar && isMobile ? (
          <div className="shrink-0 md:hidden">
            <Sheet open={drawerOpen} onOpenChange={setDrawerOpen}>
              <SheetTrigger asChild>
                <Button
                  type="button"
                  variant="outline"
                  className="min-h-11 w-full justify-start gap-2"
                  data-testid="conversation-sidebar-trigger"
                >
                  <PanelLeft className="size-4" aria-hidden="true" />
                  <span className="truncate">
                    {sidebarLabel ?? t("conversationCenter.sidebar_toggle")}
                  </span>
                </Button>
              </SheetTrigger>
              <SheetContent
                side="left"
                className="w-[86vw] max-w-sm gap-2 p-0"
                data-testid="conversation-sidebar-drawer"
              >
                <SheetHeader className="border-b p-4 pr-12">
                  <SheetTitle className="text-base">
                    {sidebarLabel ?? t("conversationCenter.sidebar_toggle")}
                  </SheetTitle>
                </SheetHeader>
                {/* The panel itself scrolls, never the page: a drawer whose body
                    grows past the viewport would scroll the sheet chrome away and
                    put the close button out of reach. */}
                <div className="min-h-0 flex-1 overflow-y-auto p-4 pt-0">
                  {sidebar}
                </div>
              </SheetContent>
            </Sheet>
          </div>
        ) : null}
        {toolbar ? (
          <div className="flex shrink-0 flex-wrap items-center gap-2">
            {toolbar}
          </div>
        ) : null}
        {beforeMessages}
        <div
          className={`relative grid min-h-0 flex-1 grid-rows-[minmax(0,1fr)]`}
        >
          <div
            ref={scrollRef}
            className={`flex h-full min-h-0 flex-col overflow-y-auto rounded border p-3 ${
              scrollPinningEnabled ? "[overflow-anchor:none]" : ""
            } ${scrollClassName ?? ""}`}
          >
            <div aria-label={messagesAriaLabel}>
              <ConversationMessageList
                className={messageListClassName}
                messages={messages}
                busy={busy}
                emptyText={emptyText}
                commentTurn={commentTurn}
                commentText={commentText}
                onCommentTextChange={onCommentTextChange}
                onRate={onRate}
                onOpenComment={onOpenComment}
                onCancelComment={onCancelComment}
                onCopy={onCopy}
                onRegenerate={onRegenerate}
                onOpenCitation={onOpenCitation}
                onOpenDocument={onOpenDocument}
                onCreateKnowledgeTask={onCreateKnowledgeTask}
                onOpenContextSource={onOpenContextSource}
              />
            </div>
          </div>
          {scrollFadeEnabled && showTopScrollFade ? (
            <div
              aria-hidden="true"
              data-testid="conversation-top-scroll-fade"
              className="pointer-events-none absolute inset-x-0 top-0 z-10 h-6 bg-background"
              style={{
                maskImage: "linear-gradient(to bottom, transparent, black)",
                WebkitMaskImage:
                  "linear-gradient(to bottom, transparent, black)",
              }}
            />
          ) : null}
          {scrollPinningEnabled && busy && !scrollPinning.pinned ? (
            <Button
              type="button"
              size="sm"
              variant="secondary"
              className="absolute bottom-3 right-3 shadow-sm"
              onClick={scrollPinning.scrollToLatest}
            >
              <ArrowDown className="size-4" aria-hidden="true" />
              {t("conversationCenter.scroll_to_latest")}
            </Button>
          ) : null}
        </div>
        {afterMessages}
        {input ? (
          // doc/314 第四节末：手机上输入区不能被消息列表顶出去。壳的高度已经跟着
          // visualViewport 走，这一层是第二道保险——消息区自己滚动时，输入区仍然
          // 贴在可视区的底部。
          <div className="shrink-0 max-md:sticky max-md:bottom-0 max-md:z-10 max-md:bg-background">
            {input}
          </div>
        ) : null}
      </div>
    </div>
  );
}
