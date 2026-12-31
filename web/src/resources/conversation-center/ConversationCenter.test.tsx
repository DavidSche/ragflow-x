import type { ReactElement } from "react";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";
import { ConversationCenter, sessionEnsureMessageKey } from "./ConversationCenter";
import { ApiError } from "../../lib/api";
import type { ConversationEvent } from "./types";

const api = vi.hoisted(() => ({
  post: vi.fn(),
  get: vi.fn(),
}));

vi.mock("../../lib/api", () => ({
  api,
  ApiError: class ApiError extends Error {
    displayMessage: string;
    constructor(public status: number, public code: number, message: string) {
      super(message);
      this.displayMessage = message;
    }
  },
  unwrap: async (promise: Promise<{ data: { data: unknown } }>) =>
    (await promise).data.data,
}));

const notify = vi.fn();
const translate = vi.fn((key: string) => key);

/**
 * doc/393: "still checking your permissions" and "you may not" are questions, so
 * they moved from a toast (which leaves after four seconds) to a banner (which
 * stays next to the click that can change the answer). These helpers read the
 * banner, because the sentence is only useful where a person can act on it.
 */
const expectBanner = (key: string) =>
  waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(key));
const expectNoBanner = (key: string) =>
  expect(
    screen.queryAllByRole("alert").map((node) => node.textContent ?? "").join(" "),
  ).not.toContain(key);
const target = { id: "chat-1", kind: "chat" as const, name: "Contract Assistant" };
const unifiedAgentTarget = { id: "agent-1", kind: "agent" as const, name: "Approval Workflow", canvasCategory: "agent_canvas" };
const context = { id: "session-1", targetId: "chat-1", kind: "chat" as const, type: "session" as const, title: "合同到期如何续签" };
const adapter = {
  kind: "chat" as const,
  capabilities: () => ({ attachments: true }),
  getTarget: vi.fn().mockResolvedValue(target),
  searchTargets: vi.fn().mockResolvedValue({ items: [target], total: 1 }),
  listContexts: vi.fn().mockResolvedValue({ items: [context], total: 1 }),
  loadContext: vi.fn().mockResolvedValue({
    context,
    messages: [{ id: "m1", role: "assistant", content: "restored answer", kind: "chat", citations: [], status: "completed", createdAt: new Date().toISOString() }],
    nextCursor: undefined,
  }),
  loadMoreMessages: vi.fn().mockResolvedValue({ items: [] }),
  createSession: vi.fn(),
  start: vi.fn(),
};
const identity = { id: "user-1", tenant_id: "tenant-1" };
let assistantDirectoryTargets = [
  { id: "chat-1", kind: "chat", name: "Contract Assistant" },
  { id: "agent-1", kind: "agent", name: "Approval Workflow" },
];

// Permission checks resolve asynchronously; `pending` lets a test freeze the
// checks in their "unknown" state (canAccess undefined, isPending true), and
// `denied` lets one test withhold a single resource:action pair.
const accessState = vi.hoisted(() => ({
  pending: false,
  // pendingKeys holds the probes that are still in flight, for the cases where
  // only one permission must be undecided (doc/304 §4 E176).
  pendingKeys: new Set<string>(),
  denied: new Set<string>(),
}));

vi.mock("ra-core", () => ({
  useCanAccess: (params?: { resource?: string; action?: string }) => {
    const key = `${params?.resource ?? ""}:${params?.action ?? ""}`;
    if (accessState.pending || accessState.pendingKeys.has(key))
      return { canAccess: undefined, isPending: true };
    return { canAccess: !accessState.denied.has(key), isPending: false };
  },
  useGetIdentity: () => ({ data: identity, isLoading: false }),
  useNotify: () => notify,
  useTranslate: () => translate,
}));

vi.mock("./adapters", () => ({
  createAgentAdapter: () => adapter,
  createChatAdapter: () => adapter,
  createSearchAdapter: () => adapter,
  createReportAdapter: () => adapter,
}));

// The report workspace has its own suite (report/ReportWorkspace.test.tsx); here it
// stands in for that surface so what the assertions read is the handoff itself — the
// scope the deep link carries in, and what closing it leaves in the URL.
vi.mock("./report/ReportWorkspace", () => ({
  ReportWorkspace: ({
    onClose,
    initialDatasetIds,
  }: {
    onClose: () => void;
    initialDatasetIds?: string[];
  }) => (
    <div
      data-testid="report-workspace"
      data-datasets={(initialDatasetIds ?? []).join(",")}
    >
      <button type="button" onClick={onClose}>
        close-report
      </button>
    </div>
  ),
}));

vi.mock("./use-assistant-directory", () => ({
  useAssistantDirectory: () => ({
    targetQuery: "",
    setTargetQuery: vi.fn(),
    targets: assistantDirectoryTargets,
    targetTotal: 2,
    targetsLoading: false,
    targetStatus: "READY",
    reset: vi.fn(),
    refresh: vi.fn(),
  }),
}));

vi.mock("../workbench/ConversationShell", () => ({
  ConversationShell: ({ messages, input, sidebar, toolbar, afterMessages, onRegenerate, onRate }: { messages: Array<{ id: string; content: string; error?: string }>; input: ReactElement; sidebar: ReactElement; toolbar?: ReactElement; afterMessages?: ReactElement; onRegenerate?: (turnId: string) => void; onRate?: (turnId: string, rating: "positive" | "negative", comment?: string, attribution?: string) => void }) => (
    <div>
      {sidebar}
      {messages.map((message) => <p key={message.id}>{message.content}</p>)}
          {onRegenerate && [...messages].reverse().find((message) => message.error) ? (
            <button type="button" onClick={() => onRegenerate([...messages].reverse().find((message) => message.error)!.id!)}>conversationCenter.retry</button>
      ) : null}
      {onRate ? (
        <button
          type="button"
          onClick={() => onRate("assistant-req-1", "negative", "wrong answer", "knowledge")}
        >
          test-rate-negative
        </button>
      ) : null}
      {input}
      {toolbar}
      {afterMessages}
    </div>
  ),
}));

describe("ConversationCenter URL restore", () => {
  it("restores an authorized target and session without exposing prompt content in the URL", async () => {
    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1&contextId=session-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() => expect(adapter.getTarget).toHaveBeenCalledWith("chat-1", expect.anything()));
    const restoreSignal = adapter.getTarget.mock.calls[0]?.[1]?.signal;
    expect(restoreSignal?.aborted).toBe(false);
    await waitFor(() => expect(adapter.loadContext).toHaveBeenCalledWith(expect.objectContaining({
      id: "session-1",
      targetId: "chat-1",
      kind: "chat",
      type: "session",
    })));
    await waitFor(() => expect(screen.getByText("restored answer")).toBeInTheDocument());
    expect(screen.getByRole("region", { name: "workbench.cross_app_sessions" })).toBeInTheDocument();
    expect(window.location.search).not.toContain("restored%20answer");
  });

  it("focuses the input after switching to a new conversation", async () => {
    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1&contextId=session-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() => expect(screen.getByText("合同到期如何续签")).toBeInTheDocument());
    const input = container.querySelector("textarea")!;
    fireEvent.click(screen.getByRole("button", { name: "conversationCenter.new_context" }));

    expect(input).toHaveFocus();
  });

  it("forwards negative feedback attribution and comment to the backend contract", async () => {
    api.post.mockClear();
    render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1&contextId=session-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() => expect(screen.getByText("restored answer")).toBeInTheDocument());
    fireEvent.click(screen.getByRole("button", { name: "test-rate-negative" }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith("/chat/feedback", {
      chat_id: "chat-1",
      session_id: "session-1",
      message_id: "assistant-req-1",
      request_id: "req-1",
      rating: "negative",
      comment: "wrong answer",
      attribution: "knowledge",
    }));
  });
});

describe("ConversationCenter deep-link retention", () => {
  function LocationProbe() {
    const location = useLocation();
    return <output data-testid="location">{location.search}</output>;
  }

  it("keeps targetId while permission checks are still pending", async () => {
    accessState.pending = true;
    adapter.getTarget.mockClear();
    try {
      render(
        <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1"]}>
          <Routes>
            <Route
              path="/conversation-center"
              element={
                <>
                  <ConversationCenter />
                  <LocationProbe />
                </>
              }
            />
          </Routes>
        </MemoryRouter>,
      );

      const location = await screen.findByTestId("location");
      await waitFor(() => expect(adapter.getTarget).not.toHaveBeenCalled());
      expect(location.textContent).toContain("targetId=chat-1");
      expect(location.textContent).toContain("kind=chat");
    } finally {
      accessState.pending = false;
    }
  });
});

describe("ConversationCenter palette accessibility", () => {
  it("exposes a listbox, selectable options and keyboard state", async () => {
    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );
    await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "/" } });
    const listbox = screen.getByRole("listbox");

    expect(input).toHaveAttribute("aria-expanded", "true");
    expect(input).toHaveAttribute("aria-controls", listbox.id);
    expect(input).toHaveAttribute("aria-activedescendant", `${listbox.id}-option-0`);
    expect(screen.getAllByRole("option")[0]).toHaveAttribute("aria-selected", "true");

    fireEvent.keyDown(input, { key: "ArrowDown" });
    expect(screen.getAllByRole("option")[1]).toHaveAttribute("aria-selected", "true");
  });
});

describe("ConversationCenter unified assistant palette", () => {
  it("lists Chat and Agent targets from the unified catalog and selects an Agent", async () => {
    adapter.getTarget.mockResolvedValueOnce(unifiedAgentTarget);
    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );
    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "@" } });

    await waitFor(() => expect(screen.getByRole("option", { name: /Approval Workflow/ })).toBeInTheDocument());
    fireEvent.click(screen.getByRole("option", { name: /Approval Workflow/ }));

    await waitFor(() => expect(adapter.getTarget).toHaveBeenCalledWith("agent-1"));
    await waitFor(() => expect(screen.getAllByText("Approval Workflow").length).toBeGreaterThan(1));
  });
});

describe("ConversationCenter chat session creation", () => {
  // doc/304 §4 E155: a role may hold chat session:create without manage. The
  // screen must read the same action the route does; if it still asked for
  // manage it would refuse the one thing such a role was granted.
  it("warns instead of calling the API when chat session creation is denied", async () => {
    notify.mockClear();
    adapter.createSession.mockClear();
    adapter.start.mockClear();
    adapter.getTarget.mockResolvedValueOnce(target);
    adapter.searchTargets.mockResolvedValueOnce({ items: [target], total: 1 });
    accessState.denied.add("chats:session:create");

    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );
    try {
      const input = container.querySelector("textarea")!;
      fireEvent.change(input, { target: { value: "帮我总结 @" } });
      await waitFor(() =>
        expect(screen.getByRole("option", { name: /Contract Assistant/ })).toBeInTheDocument(),
      );
      fireEvent.click(screen.getByRole("option", { name: /Contract Assistant/ }));

      await expectBanner("conversationCenter.chat_new_denied");
      expect(notify).not.toHaveBeenCalled();
      expect(adapter.createSession).not.toHaveBeenCalled();
      expect(adapter.start).not.toHaveBeenCalled();
    } finally {
      accessState.denied.delete("chats:session:create");
    }
  });
});

describe("ConversationCenter permission probe window", () => {
  // doc/304 §4 E176: `canAccess` is undefined while the probe is in flight, and
  // reading that as a refusal told a chat-only user "you have no permission" for
  // the one permission they hold. These three cases are the same click with the
  // probe pending, granted and refused; only the middle one may send.
  const renderChat = () =>
    render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );

  const sendFirstMessage = async (container: HTMLElement) => {
    await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "帮我总结一下合同" } });
    fireEvent.keyDown(input, { key: "Enter" });
  };

  it("reports the wait, not a denial, while session:create is still resolving", async () => {
    notify.mockClear();
    adapter.start.mockClear();
    accessState.pendingKeys.add("chats:session:create");
    try {
      const { container } = renderChat();
      await sendFirstMessage(container);

      // doc/391: "still asking" is news, not a warning about a refusal.
      // doc/393: and it stays on screen, with the re-check beside it.
      await expectBanner("conversationCenter.session_permission_pending");
      expectNoBanner("conversationCenter.chat_new_denied");
      expect(adapter.start).not.toHaveBeenCalled();
    } finally {
      accessState.pendingKeys.delete("chats:session:create");
    }
  });

  it("sends once the probe resolves in favour of the caller", async () => {
    notify.mockClear();
    adapter.start.mockClear();
    adapter.start.mockImplementationOnce((input: { requestId: string; text: string; conversationKey: string }) => ({
      requestId: input.requestId,
      streamId: `stream-${input.requestId}`,
      abort: vi.fn(),
      events: (async function* (): AsyncGenerator<ConversationEvent> {
        yield {
          type: "stream.completed",
          eventId: "granted-completed",
          sequence: 1,
          timestamp: new Date().toISOString(),
          schemaVersion: 1,
          requestId: input.requestId,
          streamId: `stream-${input.requestId}`,
          conversationKey: input.conversationKey,
          target: { id: "chat-1", kind: "chat" },
          context,
          finalStatus: "completed" as const,
        };
      })(),
    }));

    const { container } = renderChat();
    await sendFirstMessage(container);

    await waitFor(() => expect(adapter.start).toHaveBeenCalled());
    expectNoBanner("conversationCenter.session_permission_pending");
    expectNoBanner("conversationCenter.chat_new_denied");
  });

  it("refuses to start a new conversation the caller may not create", async () => {
    notify.mockClear();
    adapter.start.mockClear();
    accessState.denied.add("chats:session:create");
    try {
      const { container } = renderChat();
      await sendFirstMessage(container);

      await expectBanner("conversationCenter.chat_new_denied");
      expect(notify).not.toHaveBeenCalled();
      expect(adapter.start).not.toHaveBeenCalled();
    } finally {
      accessState.denied.delete("chats:session:create");
    }
  });
});

describe("ConversationCenter Agent session creation", () => {
  it("creates a new Agent session when permitted", async () => {
    const restoredTarget = { id: "agent-1", kind: "agent" as const, name: "Approval Workflow", canvasCategory: "agent_canvas" };
    const restoredContext = { id: "session-old", targetId: "agent-1", kind: "agent" as const, type: "session" as const };
    const createdContext = { id: "session-new", targetId: "agent-1", kind: "agent" as const, type: "session" as const };
    adapter.getTarget.mockResolvedValueOnce(restoredTarget);
    adapter.listContexts.mockResolvedValueOnce({ items: [restoredContext], total: 1 });
    adapter.loadContext.mockResolvedValueOnce({ context: restoredContext, messages: [], nextCursor: undefined });
    adapter.createSession.mockResolvedValueOnce(createdContext);

    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=agent&targetId=agent-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );
    await waitFor(() => expect(screen.getByRole("button", { name: "conversationCenter.new_context" })).toBeInTheDocument());
    fireEvent.click(screen.getByRole("button", { name: "conversationCenter.new_context" }));

    await waitFor(() => expect(adapter.createSession).toHaveBeenCalledWith("agent-1"));
    await waitFor(() => expect(adapter.loadContext).toHaveBeenCalledWith(createdContext));
    expect(container.querySelector("textarea")).toHaveFocus();
  });
});

describe("ConversationCenter attachment upload contract", () => {
  it("uploads a staged attachment and sends its ticket with an idempotency key", async () => {
    adapter.start.mockClear();
    api.post.mockClear();
    adapter.start.mockImplementationOnce((input: { requestId: string; text: string; conversationKey: string }) => ({
      requestId: input.requestId,
      streamId: `stream-${input.requestId}`,
      abort: vi.fn(),
      events: (async function* (): AsyncGenerator<ConversationEvent> {
        yield {
          type: "stream.completed",
          eventId: "plain-text-completed",
          sequence: 1,
          timestamp: new Date().toISOString(),
          schemaVersion: 1,
          requestId: input.requestId,
          streamId: `stream-${input.requestId}`,
          conversationKey: input.conversationKey,
          target: { id: "chat-1", kind: "chat" },
          context,
          finalStatus: "completed" as const,
        };
      })(),
    }));

    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1&contextId=session-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() => expect(adapter.getTarget).toHaveBeenCalledWith("chat-1", expect.anything()));
    await waitFor(() => expect(screen.getAllByText("Contract Assistant").length).toBeGreaterThan(0));
    await waitFor(() => expect(container.querySelector('input[type="file"]')).not.toBeNull());
    const fileInput = container.querySelector('input[type="file"]')!;
    api.post.mockResolvedValueOnce({
      data: {
        code: 0,
        data: {
          id: "file-1",
          name: "contract.txt",
          size: 8,
          extension: "txt",
          mime_type: "text/plain",
          created_at: "2026-12-23T00:00:00Z",
          created_by: "user-1",
          upload_ticket: "ticket-1",
          extraction_state: "complete",
          extraction_digest: "digest-1",
          extraction_version: "v1",
        },
      },
    });
    const file = new File(["contract"], "contract.txt", { type: "text/plain" });
    fireEvent.change(fileInput, { target: { files: [file] } });
    await waitFor(() => expect(screen.getByText("contract.txt")).toBeInTheDocument());

    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "review contract" } });
    fireEvent.click(screen.getByRole("button", { name: "conversationCenter.send" }));
    await waitFor(() => expect(adapter.start).toHaveBeenCalledTimes(1));
    expect(api.post).toHaveBeenCalledWith(
      "/chat/upload?chat_id=chat-1&session_id=session-1",
      expect.any(FormData),
      expect.objectContaining({
        headers: expect.objectContaining({
          "Idempotency-Key": expect.any(String),
        }),
      }),
    );
    expect(adapter.start.mock.calls[0]?.[0]).toMatchObject({
      text: "review contract",
      idempotencyKey: expect.any(String),
      attachments: [
        expect.objectContaining({
          status: "ready",
          meta: expect.objectContaining({
            upload_ticket: "ticket-1",
            extraction_state: "complete",
          }),
        }),
      ],
    });
    expect(adapter.start.mock.calls[0]?.[0]?.agentRunId).toBeUndefined();
  });

  it("requires explicit confirmation for a partial extraction before sending", async () => {
    adapter.start.mockClear();
    api.post.mockClear();
    api.post.mockResolvedValueOnce({
      data: {
        code: 0,
        data: {
          id: "file-1",
          name: "contract.txt",
          size: 8,
          extension: "txt",
          mime_type: "text/plain",
          upload_ticket: "ticket-1",
          extraction_state: "partial",
          extraction_digest: "digest-1",
          extraction_version: "v1",
        },
      },
    });
    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1&contextId=session-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() => expect(adapter.getTarget).toHaveBeenCalledWith("chat-1", expect.anything()));
    await waitFor(() => expect(container.querySelector('input[type="file"]')).not.toBeNull());
    fireEvent.change(container.querySelector('input[type="file"]')!, {
      target: { files: [new File(["contract"], "contract.txt", { type: "text/plain" })] },
    });
    await waitFor(() => expect(screen.getByText("contract.txt")).toBeInTheDocument());
    fireEvent.change(container.querySelector("textarea")!, {
      target: { value: "review contract" },
    });
    fireEvent.click(screen.getByRole("button", { name: "conversationCenter.send" }));

    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent(
        "conversationCenter.attachment_partial_confirm",
      ),
    );
    expect(adapter.start).not.toHaveBeenCalled();

    fireEvent.click(
      screen.getByRole("button", {
        name: "conversationCenter.attachment_partial_confirm_action",
      }),
    );
    await waitFor(() => expect(adapter.start).toHaveBeenCalledTimes(1));
    expect(adapter.start.mock.calls[0]?.[0]).toMatchObject({
      text: "review contract",
      idempotencyKey: expect.any(String),
      attachments: [
        expect.objectContaining({
          meta: expect.objectContaining({
            upload_ticket: "ticket-1",
            extraction_state: "partial",
            extraction_digest: "digest-1",
            extraction_confirmed: true,
          }),
        }),
      ],
    });
    expect(adapter.start.mock.calls[0]?.[0]?.agentRunId).toBeUndefined();
  });

  it("keeps the attachment staged and does not send when upload fails", async () => {
    adapter.start.mockClear();
    api.post.mockClear();
    notify.mockClear();
    api.post.mockRejectedValueOnce(new ApiError(400, 41403, "too_large: file too large (max 20MB)"));
    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1&contextId=session-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() => expect(adapter.getTarget).toHaveBeenCalledWith("chat-1", expect.anything()));
    await waitFor(() => expect(container.querySelector('input[type="file"]')).not.toBeNull());
    fireEvent.change(container.querySelector('input[type="file"]')!, {
      target: { files: [new File(["contract"], "contract.txt", { type: "text/plain" })] },
    });
    await waitFor(() => expect(screen.getByText("contract.txt")).toBeInTheDocument());
    fireEvent.change(container.querySelector("textarea")!, {
      target: { value: "review contract" },
    });
    fireEvent.click(screen.getByRole("button", { name: "conversationCenter.send" }));

    await waitFor(() =>
      expect(notify).toHaveBeenCalledWith(
        "too_large: file too large (max 20MB)",
        { type: "error" },
      ),
    );
    expect(adapter.start).not.toHaveBeenCalled();
    expect(screen.getByText("contract.txt")).toBeInTheDocument();
  });
});

describe("ConversationCenter unknown execution safety", () => {
  it("does not retry an unknown stream failure", async () => {
    const requestId = "req-1";
    adapter.start.mockClear();
    adapter.start.mockImplementationOnce(() => ({
      requestId,
      streamId: `stream-${requestId}`,
      abort: vi.fn(),
      events: (async function* (): AsyncGenerator<ConversationEvent> {
        yield {
          type: "error.occurred",
          eventId: "unknown-error",
          sequence: 1,
          timestamp: new Date().toISOString(),
          schemaVersion: 1,
          requestId,
          streamId: `stream-${requestId}`,
          conversationKey: "tenant-1:user-1:chat:chat-1:session-1",
          target: { id: "chat-1", kind: "chat" },
          context,
          error: {
            errorCode: "execution_unknown",
            displayMessage: "unknown execution",
            failureKind: "unknown",
            retryAuthorization: "none",
          },
        };
        yield {
          type: "stream.completed",
          eventId: "unknown-completed",
          sequence: 2,
          timestamp: new Date().toISOString(),
          schemaVersion: 1,
          requestId,
          streamId: `stream-${requestId}`,
          conversationKey: "tenant-1:user-1:chat:chat-1:session-1",
          target: { id: "chat-1", kind: "chat" },
          context,
          finalStatus: "failed" as const,
        };
      })(),
    }));

    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1&contextId=session-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "first question" } });
    fireEvent.keyDown(input, { key: "Enter" });

    await waitFor(() => expect(screen.getByRole("button", { name: "conversationCenter.retry" })).toBeInTheDocument());
    fireEvent.click(screen.getByRole("button", { name: "conversationCenter.retry" }));
    expect(adapter.start).toHaveBeenCalledTimes(1);
  });
});

describe("ConversationCenter automatic route", () => {
  it("selects the auto target and sends the original question as the first message", { timeout: 10_000 }, async () => {
    const originalDirectoryTargets = assistantDirectoryTargets;
    assistantDirectoryTargets = [];
    try {
      await assertAutomaticRouteSendsFirstQuestion();
    } finally {
      assistantDirectoryTargets = originalDirectoryTargets;
    }
  });

  async function assertAutomaticRouteSendsFirstQuestion() {
    adapter.start.mockClear();
    api.post.mockClear();
    const autoCandidate = {
      kind: "chat",
      id: "chat-1",
      target_id: "chat-1",
      name: "Contract Assistant",
      normalized_score: 0.94,
      normalized_margin: 0.3,
      confidence: 0.94,
      confidence_status: "calibrated",
      confidence_margin: 0.3,
      candidate_count: 2,
      has_competitor: true,
      routing_readiness: 1,
      routing_readiness_type: "METADATA_COMPLETENESS",
      agent_flow_readiness: 1,
      pre_execution_risk: "low",
      auto_select_enabled: true,
      catalog_freshness_sec: 0,
      reasons: ["contract"],
    };
    const autoDecision = {
      route_id: "route-auto",
      score_status: "calibrated",
      candidate_count: 2,
      requested_mode: "suggest",
      effective_mode: "auto_low_risk",
      selected: autoCandidate,
      candidates: [autoCandidate],
      expires_at: new Date(Date.now() + 60_000).toISOString(),
      router_version: "v1-m3",
      policy_mode: "auto_low_risk",
      policy_version: "route-policy-v2:test",
      rerank_status: "not_applicable",
      route_budget_ms: 1500,
      budget_exceeded: false,
      latency_ms: 10,
    };
    const createdContext = { id: "session-auto", targetId: "chat-1", kind: "chat" as const, type: "session" as const };
    api.post.mockResolvedValueOnce({ status: 200, data: { code: 0, data: autoDecision } });
    api.post.mockResolvedValueOnce({ status: 200, data: { code: 0, data: { route_selection_id: "rs-auto", state: "NEW" } } });
    api.post.mockResolvedValueOnce({
      status: 200,
      data: {
        code: 0,
        data: {
          route_selection_id: "rs-auto",
          bootstrap_operation_id: "boot-auto",
          bootstrap_type: "CREATE_SESSION",
          bootstrap_state: "SUCCEEDED",
          session_id: "session-auto",
          kind: "chat",
          target_id: "chat-1",
        },
      },
    });
    adapter.getTarget.mockResolvedValueOnce(target);
    adapter.listContexts.mockResolvedValueOnce({ items: [], total: 0 });
    adapter.loadContext.mockResolvedValueOnce({ context: createdContext, messages: [], nextCursor: undefined });
    adapter.start.mockImplementationOnce((input: { requestId: string; text: string; conversationKey: string }) => ({
      requestId: input.requestId,
      streamId: `stream-${input.requestId}`,
      abort: vi.fn(),
      events: (async function* (): AsyncGenerator<ConversationEvent> {
        yield {
          type: "stream.completed",
          eventId: "completed",
          sequence: 1,
          timestamp: new Date().toISOString(),
          schemaVersion: 1,
          requestId: input.requestId,
          streamId: `stream-${input.requestId}`,
          conversationKey: input.conversationKey,
          target: { id: "chat-1", kind: "chat" },
          context: createdContext,
          finalStatus: "completed" as const,
        };
      })(),
    }));

    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );
    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "合同到期如何续签" } });
    fireEvent.keyDown(input, { key: "Enter" });

    await waitFor(() => expect(api.post).toHaveBeenCalled());
    await waitFor(() => expect(adapter.start).toHaveBeenCalled(), { timeout: 8000 });
    expect(adapter.start.mock.calls[0]?.[0]).toMatchObject({
      target: { id: "chat-1", kind: "chat" },
      context: { id: "session-auto", type: "session" },
      text: "合同到期如何续签",
    });
    await waitFor(() => expect(container.querySelector("textarea")).toHaveValue(""));
  }
});

describe("ConversationCenter telemetry", () => {
  it("emits submission and run lifecycle events without prompt content", async () => {
    const telemetry = vi.fn();
    const context = { id: "session-1", targetId: "chat-1", kind: "chat" as const, type: "session" as const };
    adapter.start.mockImplementation((input: { requestId: string; conversationKey: string }) => ({
      requestId: input.requestId,
      streamId: `stream-${input.requestId}`,
      abort: vi.fn(),
      events: (async function* (): AsyncGenerator<ConversationEvent> {
        yield {
          type: "message.delta",
          eventId: "e1",
          sequence: 1,
          timestamp: new Date().toISOString(),
          schemaVersion: 1,
          requestId: input.requestId,
          streamId: `stream-${input.requestId}`,
          conversationKey: input.conversationKey,
          target: { id: "chat-1", kind: "chat" },
          context,
          messageId: "assistant-1",
          delta: "ok",
        };
        yield {
          type: "stream.completed",
          eventId: "e2",
          sequence: 2,
          timestamp: new Date().toISOString(),
          schemaVersion: 1,
          requestId: input.requestId,
          streamId: `stream-${input.requestId}`,
          conversationKey: input.conversationKey,
          target: { id: "chat-1", kind: "chat" },
          context,
          finalStatus: "completed" as const,
        };
      })(),
    }));

    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter telemetry={telemetry} />} />
        </Routes>
      </MemoryRouter>,
    );
    await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "secret prompt" } });
    fireEvent.keyDown(input, { key: "Enter" });

    await waitFor(() => expect(telemetry.mock.calls.some(([event]) => event.name === "run_completed")).toBe(true));
    const names = telemetry.mock.calls.map(([event]) => event.name);
    expect(names).toContain("message_submitted");
    expect(names).toContain("run_started");
    expect(names).toContain("run_completed");
    expect(JSON.stringify(telemetry.mock.calls)).not.toContain("secret prompt");
  });
});

describe("ConversationCenter agent entry points (doc/387-389)", () => {
  const restoredAgent = {
    id: "agent-1",
    kind: "agent" as const,
    name: "Approval Workflow",
    canvasCategory: "agent_canvas",
  };
  const freshAgentContext = {
    id: "session-fresh",
    targetId: "agent-1",
    kind: "agent" as const,
    type: "session" as const,
    title: "新会话",
  };

  const renderAgent = () =>
    render(
      <MemoryRouter initialEntries={["/conversation-center?kind=agent&targetId=agent-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );

  // An agent target with nothing opened yet, and a working "create" behind it.
  const primeAgentWithNoSession = () => {
    adapter.getTarget.mockReset();
    adapter.listContexts.mockReset();
    adapter.loadContext.mockReset();
    adapter.createSession.mockReset();
    adapter.start.mockReset();
    notify.mockClear();
    adapter.getTarget.mockResolvedValue(restoredAgent);
    adapter.listContexts.mockResolvedValue({ items: [], total: 0 });
    adapter.loadContext.mockResolvedValue({
      context: freshAgentContext,
      messages: [],
      nextCursor: undefined,
    });
    adapter.createSession.mockResolvedValue(freshAgentContext);
  };

  // One completed answer frame, so `start` can be awaited to the end.
  const primeCompletedStart = () => {
    adapter.start.mockImplementationOnce(
      (input: { requestId: string; text: string; conversationKey: string }) => ({
        requestId: input.requestId,
        streamId: `stream-${input.requestId}`,
        abort: vi.fn(),
        events: (async function* (): AsyncGenerator<ConversationEvent> {
          yield {
            type: "stream.completed",
            eventId: "agent-completed",
            sequence: 1,
            timestamp: new Date().toISOString(),
            schemaVersion: 1,
            requestId: input.requestId,
            streamId: `stream-${input.requestId}`,
            conversationKey: input.conversationKey,
            target: { id: "agent-1", kind: "agent" },
            context: freshAgentContext,
            finalStatus: "completed" as const,
          };
        })(),
      }),
    );
  };

  const sendFirstMessage = async (container: HTMLElement, text: string) => {
    await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: text } });
    fireEvent.keyDown(input, { key: "Enter" });
  };

  // doc/387: the chat probe and the agent probe answer two different questions.
  // While the *chat* one was still in flight, the merged "either pending ->
  // unknown" reading disabled this button and warned about permissions on an
  // agent the server had already said yes to.
  it("does not let a chat probe still in flight block an agent answer", async () => {
    primeAgentWithNoSession();
    accessState.pendingKeys.add("chats:session:create");
    try {
      const { container } = renderAgent();
      const button = await screen.findByRole("button", {
        name: "conversationCenter.new_context",
      });
      expect(button).not.toBeDisabled();
      fireEvent.click(button);

      await waitFor(() => expect(adapter.createSession).toHaveBeenCalledWith("agent-1"));
      expect(notify).not.toHaveBeenCalledWith(
        "conversationCenter.session_permission_pending",
        expect.anything(),
      );
      expect(container.querySelector("textarea")).not.toBeNull();
    } finally {
      accessState.pendingKeys.delete("chats:session:create");
    }
  });

  // doc/388: an agent has no conversation until one is opened, and "open one" is
  // something this screen can do. Asking the operator to go click an existing
  // thread in the sidebar was the defect: with @, the question was already typed.
  it("opens the agent session the first message needs, then sends it", async () => {
    primeAgentWithNoSession();
    primeCompletedStart();

    const { container } = renderAgent();
    await sendFirstMessage(container, "帮我看看这份合同还能不能续");

    await waitFor(() => expect(adapter.createSession).toHaveBeenCalledWith("agent-1"));
    await waitFor(() => expect(adapter.start).toHaveBeenCalled());
    const createdOrder = adapter.createSession.mock.invocationCallOrder[0];
    const startedOrder = adapter.start.mock.invocationCallOrder[0];
    expect(createdOrder).toBeLessThan(startedOrder);
    expect(notify).not.toHaveBeenCalledWith(
      "conversationCenter.agent_requires_context",
      expect.anything(),
    );
    expect(adapter.loadContext).toHaveBeenCalledWith(freshAgentContext);
  });

  // doc/388: the @ path used to repeat create-then-load on its own. It now goes
  // through the same helper, so the mention reaches an agent with no thread too.
  it("mentions an agent that has no session by opening one first", async () => {
    primeAgentWithNoSession();
    primeCompletedStart();

    const { container } = renderAgent();
    await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "帮我总结 @" } });
    await waitFor(() =>
      expect(screen.getByRole("option", { name: /Approval Workflow/ })).toBeInTheDocument(),
    );
    fireEvent.click(screen.getByRole("option", { name: /Approval Workflow/ }));

    await waitFor(() => expect(adapter.createSession).toHaveBeenCalledWith("agent-1"));
    await waitFor(() => expect(adapter.start).toHaveBeenCalled());
    expect(notify).not.toHaveBeenCalledWith(
      "conversationCenter.agent_requires_context",
      expect.anything(),
    );
  });

  // doc/389: refused is refused — and the question stays in the composer, because
  // "you may not open a thread" is not a reason to throw away what was typed.
  it("keeps the question when the account may not open an agent session", async () => {
    primeAgentWithNoSession();
    accessState.denied.add("agents:session:create");
    try {
      const { container } = renderAgent();
      await sendFirstMessage(container, "帮我看看这份合同");

      await expectBanner("conversationCenter.agent_new_denied");
      expect(notify).not.toHaveBeenCalled();
      expect(adapter.createSession).not.toHaveBeenCalled();
      expect(adapter.start).not.toHaveBeenCalled();
      expect((container.querySelector("textarea") as HTMLTextAreaElement).value).toBe(
        "帮我看看这份合同",
      );
    } finally {
      accessState.denied.delete("agents:session:create");
    }
  });

  // doc/389: still asking is not a refusal either. The screen says which one it is.
  it("waits instead of denying while the agent probe is still in flight", async () => {
    primeAgentWithNoSession();
    accessState.pendingKeys.add("agents:session:create");
    try {
      const { container } = renderAgent();
      await sendFirstMessage(container, "帮我看看这份合同");

      await expectBanner("conversationCenter.session_permission_pending");
      expectNoBanner("conversationCenter.agent_new_denied");
      expect(adapter.createSession).not.toHaveBeenCalled();
      expect(adapter.start).not.toHaveBeenCalled();
    } finally {
      accessState.pendingKeys.delete("agents:session:create");
    }
  });
});

// doc/391: the surface itself was locked. Every case above drove the handler
// with fireEvent, which jsdom happily delivers to a disabled textarea — so the
// suite proved the create-then-send path while a real person could not type the
// first character. "No session yet" is not "cannot speak": the screen opens one.
describe("ConversationCenter agent composer reachability (doc/391)", () => {
  const restoredAgent = {
    id: "agent-1",
    kind: "agent" as const,
    name: "Approval Workflow",
    canvasCategory: "agent_canvas",
  };
  const freshAgentContext = {
    id: "session-fresh",
    targetId: "agent-1",
    kind: "agent" as const,
    type: "session" as const,
    title: "新会话",
  };

  const primeNoSession = () => {
    adapter.getTarget.mockReset();
    adapter.listContexts.mockReset();
    adapter.loadContext.mockReset();
    adapter.createSession.mockReset();
    adapter.start.mockReset();
    notify.mockClear();
    adapter.getTarget.mockResolvedValue(restoredAgent);
    adapter.listContexts.mockResolvedValue({ items: [], total: 0 });
    adapter.loadContext.mockResolvedValue({
      context: freshAgentContext,
      messages: [],
      nextCursor: undefined,
    });
    adapter.createSession.mockResolvedValue(freshAgentContext);
  };

  const renderAgent = () =>
    render(
      <MemoryRouter initialEntries={["/conversation-center?kind=agent&targetId=agent-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );

  it("lets the operator type the first question before any session exists", async () => {
    primeNoSession();
    const { container } = renderAgent();
    await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
    const textarea = container.querySelector("textarea")!;
    expect(textarea).not.toBeDisabled();
    fireEvent.change(textarea, { target: { value: "帮我看看这份合同" } });
    expect(textarea).toHaveValue("帮我看看这份合同");
    expect(
      screen.getByRole("button", { name: "conversationCenter.send" }),
    ).not.toBeDisabled();
  });

  it("locks the composer only when the account may not open a session", async () => {
    primeNoSession();
    accessState.denied.add("agents:session:create");
    try {
      const { container } = renderAgent();
      await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
      await waitFor(() =>
        expect(container.querySelector("textarea")).toBeDisabled(),
      );
    } finally {
      accessState.denied.delete("agents:session:create");
    }
  });

  // doc/391: two entries into the same empty target must not open two sessions.
  it("opens one session when two entry points fire at once", async () => {
    primeNoSession();
    let resolveCreate: (value: typeof freshAgentContext) => void = () => {};
    adapter.createSession.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveCreate = resolve;
        }),
    );
    const { container } = renderAgent();
    const button = await screen.findByRole("button", {
      name: "conversationCenter.new_context",
    });
    await waitFor(() => expect(button).not.toBeDisabled());
    fireEvent.click(button);
    fireEvent.click(button);
    await waitFor(() => expect(adapter.createSession).toHaveBeenCalledTimes(1));
    resolveCreate(freshAgentContext);
    await waitFor(() => expect(adapter.loadContext).toHaveBeenCalledTimes(1));
    expect(container.querySelector("textarea")).not.toBeNull();
  });

  // doc/391: the share is keyed by target. Lending one target's promise to
  // another would open a conversation for an app the operator is not looking at.
  it("does not lend one target's in-flight create to another target", async () => {
    primeNoSession();
    const secondAgent = {
      id: "agent-2",
      kind: "agent" as const,
      name: "Second Workflow",
      canvasCategory: "agent_canvas",
    };
    adapter.getTarget.mockImplementation((id: string) =>
      Promise.resolve(id === "agent-2" ? secondAgent : restoredAgent),
    );
    let resolveFirst: (value: typeof freshAgentContext) => void = () => {};
    adapter.createSession.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveFirst = resolve;
        }),
    );
    assistantDirectoryTargets = [
      ...assistantDirectoryTargets,
      { id: "agent-2", kind: "agent", name: "Second Workflow" },
    ];
    const { container } = renderAgent();
    const button = await screen.findByRole("button", {
      name: "conversationCenter.new_context",
    });
    await waitFor(() => expect(button).not.toBeDisabled());
    fireEvent.click(button);
    await waitFor(() => expect(adapter.createSession).toHaveBeenCalledTimes(1));

    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "总结 @" } });
    await waitFor(() =>
      expect(
        screen.getByRole("option", { name: /Second Workflow/ }),
      ).toBeInTheDocument(),
    );
    fireEvent.click(screen.getByRole("option", { name: /Second Workflow/ }));

    await waitFor(() =>
      expect(adapter.createSession).toHaveBeenCalledWith("agent-2"),
    );
    resolveFirst(freshAgentContext);
  });

  // doc/391: the third weight. "Still asking" is info, "may not" is a warning,
  // and a call that threw is an error - three kinds of news, three levels, each
  // asserted, or the claim in the doc is just a comment.
  it("reports a thrown create as an error, not as a warning", async () => {
    const { ApiError } = await import("../../lib/api");
    primeNoSession();
    adapter.createSession.mockRejectedValueOnce(new ApiError(500, 50000, "boom"));
    const { container } = renderAgent();
    const button = await screen.findByRole("button", {
      name: "conversationCenter.new_context",
    });
    await waitFor(() => expect(button).not.toBeDisabled());
    fireEvent.click(button);
    await waitFor(() =>
      expect(notify).toHaveBeenCalledWith("conversationCenter.agent_new_failed", {
        type: "error",
      }),
    );
    expect(container.querySelector("textarea")).not.toBeNull();
  });

  // doc/391: an unanswered create leaves a banner with a way to ask again.
  it("keeps a retry next to an unanswered create, and the retry opens the session", async () => {
    const { ApiError } = await import("../../lib/api");
    primeNoSession();
    adapter.createSession.mockRejectedValueOnce(new ApiError(0, 0, "network down"));
    const { container } = renderAgent();
    await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "帮我看看这份合同" } });
    fireEvent.keyDown(input, { key: "Enter" });
    await waitFor(() => expect(screen.getByRole("alert")).toBeInTheDocument());
    expect(
      container.querySelector("textarea") as HTMLTextAreaElement,
    ).toHaveValue("帮我看看这份合同");

    fireEvent.click(
      screen.getByRole("button", { name: "conversationCenter.retry" }),
    );
    await waitFor(() => expect(adapter.createSession).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(adapter.loadContext).toHaveBeenCalledWith(freshAgentContext);
  });
});

// doc/389: one word -> one sentence, for both kinds. The table is asserted shape
// by shape because the failure mode is a branch that silently falls through to a
// sentence about the wrong thing ("no permission" for "still asking").
describe("sessionEnsureMessageKey", () => {
  const matrix: Array<[Parameters<typeof sessionEnsureMessageKey>[0], string, string]> = [
    ["permission-pending", "conversationCenter.session_permission_pending", "conversationCenter.session_permission_pending"],
    ["permission-denied", "conversationCenter.agent_new_denied", "conversationCenter.chat_new_denied"],
    ["unsupported", "conversationCenter.agent_requires_context", "conversationCenter.chat_new_failed"],
    // doc/393: a data pipeline is not a conversation - one fact, one sentence,
    // whichever way it was discovered (the list said so, or the server said 40162).
    ["not-conversational", "conversationCenter.agent_type_denied", "conversationCenter.chat_new_failed"],
    ["unknown", "conversationCenter.agent_session_unknown", "conversationCenter.chat_new_failed"],
    ["failed", "conversationCenter.agent_new_failed", "conversationCenter.chat_new_failed"],
  ];

  it.each(matrix)("maps %s to one sentence per kind", (refusal, agentKey, chatKey) => {
    expect(sessionEnsureMessageKey(refusal, "agent")).toBe(agentKey);
    expect(sessionEnsureMessageKey(refusal, "chat")).toBe(chatKey);
  });

  it("never answers two different words with the same sentence about the same kind", () => {
    const agentKeys = matrix.map(([refusal]) => sessionEnsureMessageKey(refusal, "agent"));
    expect(new Set(agentKeys).size).toBe(matrix.length);
  });
});

// doc/389: a probe that said yes and a request that never got an answer is
// neither a refusal nor a success, and it must not be printed as either.
describe("ConversationCenter agent session unknown", () => {
  const restoredAgent = {
    id: "agent-1",
    kind: "agent" as const,
    name: "Approval Workflow",
    canvasCategory: "agent_canvas",
  };

  it("reports an unanswered create, not a denied one", async () => {
    const { ApiError } = await import("../../lib/api");
    adapter.getTarget.mockReset();
    adapter.listContexts.mockReset();
    adapter.loadContext.mockReset();
    adapter.createSession.mockReset();
    adapter.start.mockReset();
    notify.mockClear();
    adapter.getTarget.mockResolvedValue(restoredAgent);
    adapter.listContexts.mockResolvedValue({ items: [], total: 0 });
    adapter.createSession.mockRejectedValueOnce(new ApiError(0, 0, "network down"));

    const { container } = render(
      <MemoryRouter initialEntries={["/conversation-center?kind=agent&targetId=agent-1"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );
    await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "帮我看看这份合同" } });
    fireEvent.keyDown(input, { key: "Enter" });

    await expectBanner("conversationCenter.agent_session_unknown");
    expectNoBanner("conversationCenter.agent_new_denied");
    expect(notify).not.toHaveBeenCalled();
    expect(adapter.start).not.toHaveBeenCalled();
  });
});

// doc/403 §4. The list is paged at 20 and "加载更多" appends — but the first page's cursor
// was never stored, so `loadMore` returned on `!contextCursor` for ever and the button was
// never rendered. A reader on the 151 environment with 400 sessions could reach the 20 most
// recent and nothing else, with no sentence saying anything was missing. This test reds if
// that cursor is dropped again: it is the only thing that makes the 21st session reachable.
describe("ConversationCenter context pagination", () => {
  it("remembers the first page's cursor and appends the next page", async () => {
    const firstPage = Array.from({ length: 20 }, (_, index) => ({
      id: `session-a-${index}`,
      targetId: "chat-1",
      kind: "chat" as const,
      type: "session" as const,
      title: `第一页 ${index}`,
    }));
    const secondPage = Array.from({ length: 5 }, (_, index) => ({
      id: `session-b-${index}`,
      targetId: "chat-1",
      kind: "chat" as const,
      type: "session" as const,
      title: `第二页 ${index}`,
    }));
    // The case above leaves `getTarget` resolved to an *agent* target, and a chat list
    // rendered against an agent target loads nothing — the first version of this test only
    // passed when it ran alone (`--tier static` caught it, which is what the full-file run
    // is for). Reset it to the chat target this URL names.
    adapter.getTarget.mockReset();
    adapter.getTarget.mockResolvedValue(target);
    adapter.listContexts.mockReset();
    adapter.listContexts.mockResolvedValueOnce({ items: firstPage, nextCursor: "2", total: 25 });
    adapter.listContexts.mockResolvedValueOnce({ items: secondPage, nextCursor: undefined, total: 25 });

    try {
      render(
        <MemoryRouter initialEntries={["/conversation-center?kind=chat&targetId=chat-1"]}>
          <Routes>
            <Route path="/conversation-center" element={<ConversationCenter />} />
          </Routes>
        </MemoryRouter>,
      );
      await waitFor(() => expect(screen.getByText("第一页 0")).toBeInTheDocument());
      expect(screen.queryByText("第二页 0")).not.toBeInTheDocument();

      const more = await screen.findByRole("button", { name: "conversationCenter.load_more" });
      fireEvent.click(more);

      await waitFor(() => expect(adapter.listContexts).toHaveBeenCalledTimes(2));
      expect(adapter.listContexts).toHaveBeenLastCalledWith("chat-1", expect.objectContaining({ cursor: "2" }));
      await waitFor(() => expect(screen.getByText("第二页 0")).toBeInTheDocument());
      // the first page is still there: "加载更多" appends, it does not replace
      expect(screen.getByText("第一页 0")).toBeInTheDocument();
      // …and with no cursor left the button is gone, so the list cannot ask for a third page
      await waitFor(() => expect(screen.queryByRole("button", { name: "conversationCenter.load_more" })).not.toBeInTheDocument());
    } finally {
      adapter.getTarget.mockResolvedValue(target);
      adapter.listContexts.mockResolvedValue({ items: [context], total: 1 });
    }
  });
});

describe("ConversationCenter report deep link", () => {
  // `?kind=report` is what the scenario-template wizard's report card links to
  // (doc/276 §6.4): the datasets it already picked ride along, so the reader does
  // not re-pick a scope they just chose two steps earlier.
  function LocationProbe() {
    const location = useLocation();
    return <output data-testid="report-location">{location.search}</output>;
  }

  it("opens the report workspace on mount and carries its datasets", async () => {
    render(
      <MemoryRouter initialEntries={["/conversation-center?kind=report&datasets=d1,d2"]}>
        <Routes>
          <Route path="/conversation-center" element={<ConversationCenter />} />
        </Routes>
      </MemoryRouter>,
    );

    const workspace = await screen.findByTestId("report-workspace");
    expect(workspace.dataset.datasets).toBe("d1,d2");
  });

  it("closes back to the chat tab instead of leaving kind=report behind", async () => {
    render(
      <MemoryRouter initialEntries={["/conversation-center?kind=report&datasets=d1"]}>
        <Routes>
          <Route
            path="/conversation-center"
            element={
              <>
                <ConversationCenter />
                <LocationProbe />
              </>
            }
          />
        </Routes>
      </MemoryRouter>,
    );

    fireEvent.click(await screen.findByRole("button", { name: "close-report" }));

    await waitFor(() =>
      expect(screen.getByTestId("report-location")).toHaveTextContent("kind=chat"),
    );
    // `kind=report` is not one of the centre's tabs, so a stale scope would make the
    // URL claim a surface the page is not on.
    expect(screen.getByTestId("report-location")).not.toHaveTextContent("datasets=");
    expect(screen.queryByTestId("report-workspace")).toBeNull();
  });
});
