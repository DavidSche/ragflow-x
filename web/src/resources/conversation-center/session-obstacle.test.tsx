/**
 * doc/393 — the four leftovers doc/391 named, each as one case.
 *
 * doc/391 left the operator able to *reach* the handler, but four things about
 * the way a target refuses a conversation were still wrong:
 *
 *   1. a data-pipeline canvas reached the screen as a raw engine error with an
 *      English sentence, because the streaming transport threw away the business
 *      code in the envelope and kept only the HTTP status;
 *   2. "still checking your permissions" and "you may not" were toasts — one
 *      sentence that disappears, with no way to ask again;
 *   3. the probes had no manual refresh, so a permission granted in another tab
 *      required a page reload;
 *   4. the unanswered-create banner was cleared on target switch but nothing
 *      asserted it.
 *
 * These cases drive the rendered surface, not the handler: `fireEvent` reaches a
 * disabled textarea, so a case that only proves "createSession was not called"
 * would pass on a screen a person cannot use (doc/391 §2).
 */
import type { ReactElement } from "react";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ConversationCenter } from "./ConversationCenter";
import type { ConversationEvent } from "./types";

const api = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }));

vi.mock("../../lib/api", () => ({
  api,
  ApiError: class ApiError extends Error {
    displayMessage: string;
    constructor(
      public status: number,
      public code: number,
      message: string,
    ) {
      super(message);
      this.displayMessage = message;
    }
  },
}));

const notify = vi.fn();
const translate = vi.fn((key: string) => key);

const agentTarget = {
  id: "agent-1",
  kind: "agent" as const,
  name: "Pipeline Canvas",
  canvasCategory: "agent_canvas",
};
const chatTarget = { id: "chat-1", kind: "chat" as const, name: "Contract Assistant" };
const agentSession = {
  id: "session-1",
  targetId: "agent-1",
  kind: "agent" as const,
  type: "session" as const,
  title: "处理采购审批",
};
const freshSession = {
  id: "session-fresh",
  targetId: "agent-1",
  kind: "agent" as const,
  type: "session" as const,
  title: "新会话",
};

const adapter = {
  kind: "agent" as const,
  capabilities: () => ({ attachments: true }),
  getTarget: vi.fn(),
  searchTargets: vi.fn(),
  listContexts: vi.fn(),
  loadContext: vi.fn(),
  loadMoreMessages: vi.fn(),
  createSession: vi.fn(),
  start: vi.fn(),
};

const identity = { id: "user-1", tenant_id: "tenant-1" };

/** `pendingKeys` freezes only the named probe; `denied` withholds one answer. */
const accessState = vi.hoisted(() => ({
  pendingKeys: new Set<string>(),
  denied: new Set<string>(),
}));

vi.mock("ra-core", () => ({
  useCanAccess: (params?: { resource?: string; action?: string }) => {
    const key = `${params?.resource ?? ""}:${params?.action ?? ""}`;
    const pending = accessState.pendingKeys.has(key);
    return {
      canAccess: pending ? undefined : !accessState.denied.has(key),
      isPending: pending,
      // doc/393: the manual re-check reads this answer, and it has to be able to
      // change its mind between two clicks - a real probe reads the live query at
      // refetch time, so the mock reads `accessState` at call time too.
      refetch: async () =>
        accessState.pendingKeys.has(key)
          ? { data: undefined }
          : { data: !accessState.denied.has(key) },
    };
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

vi.mock("./use-assistant-directory", () => ({
  useAssistantDirectory: () => ({
    targetQuery: "",
    setTargetQuery: vi.fn(),
    targets: [
      { id: "agent-1", kind: "agent", name: "Pipeline Canvas" },
      { id: "chat-1", kind: "chat", name: "Contract Assistant" },
    ],
    targetTotal: 2,
    targetsLoading: false,
    targetStatus: "READY",
    reset: vi.fn(),
    refresh: vi.fn(),
  }),
}));

vi.mock("../workbench/ConversationShell", () => ({
  ConversationShell: ({
    messages,
    input,
    afterMessages,
  }: {
    messages: Array<{ id: string; error?: string; errorCode?: string }>;
    input: ReactElement;
    afterMessages?: ReactElement;
  }) => (
    <div>
      {messages.map((message) =>
        message.errorCode ? (
          <p key={message.id} data-testid="turn-error-code">
            {message.errorCode}
          </p>
        ) : null,
      )}
      {input}
      {afterMessages}
    </div>
  ),
}));

const renderAgent = () =>
  render(
    <MemoryRouter initialEntries={["/conversation-center?kind=agent&targetId=agent-1"]}>
      <Routes>
        <Route path="/conversation-center" element={<ConversationCenter />} />
      </Routes>
    </MemoryRouter>,
  );

/** Agent target with an existing session: a send goes straight to `start`. */
const primeAgentWithSession = () => {
  adapter.getTarget.mockReset();
  adapter.listContexts.mockReset();
  adapter.loadContext.mockReset();
  adapter.createSession.mockReset();
  adapter.start.mockReset();
  notify.mockClear();
  adapter.getTarget.mockImplementation((id: string) =>
    Promise.resolve(id === "chat-1" ? chatTarget : agentTarget),
  );
  adapter.listContexts.mockResolvedValue({ items: [agentSession], total: 1 });
  adapter.loadContext.mockResolvedValue({
    context: agentSession,
    messages: [],
    nextCursor: undefined,
  });
  adapter.createSession.mockResolvedValue(freshSession);
};

const send = async (container: HTMLElement, text: string) => {
  await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
  const input = container.querySelector("textarea")!;
  fireEvent.change(input, { target: { value: text } });
  fireEvent.keyDown(input, { key: "Enter" });
};

/** One failed turn, as the streaming transport reports it. */
const failedTurn = (
  input: { requestId: string; conversationKey: string },
  error: Record<string, unknown>,
) =>
  (async function* (): AsyncGenerator<ConversationEvent> {
    yield {
      type: "error.occurred",
      eventId: "e1",
      sequence: 1,
      timestamp: new Date().toISOString(),
      schemaVersion: 1,
      requestId: input.requestId,
      streamId: `stream-${input.requestId}`,
      conversationKey: input.conversationKey,
      target: { id: "agent-1", kind: "agent" },
      context: agentSession,
      error: error as never,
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
      target: { id: "agent-1", kind: "agent" },
      context: agentSession,
      finalStatus: "failed" as const,
    };
  })();

describe("a canvas that cannot be talked to (doc/393 §1)", () => {
  beforeEach(() => primeAgentWithSession());

  // The envelope carries `code: 40162`; the transport used to replace it with the
  // HTTP status and keep the raw JSON as the message, so the screen could only
  // call it a model failure. One sentence already exists for this - the same one
  // a dataflow canvas gets when it is refused before any request is made.
  it("prints the one sentence for a data pipeline, not the engine's raw error", async () => {
    adapter.start.mockImplementation((input: { requestId: string; conversationKey: string }) => ({
      requestId: input.requestId,
      streamId: `stream-${input.requestId}`,
      abort: vi.fn(),
      events: failedTurn(input, {
        errorCode: "model_failure",
        displayMessage: 'this canvas is a data pipeline, not a conversational agent',
        businessCode: 40162,
        httpStatus: 400,
        failureKind: "deterministic",
        retryAuthorization: "none",
      }),
    }));

    const { container } = renderAgent();
    await send(container, "帮我看看这份合同");

    await waitFor(() =>
      expect(
        screen.getByText("conversationCenter.agent_type_denied"),
      ).toBeInTheDocument(),
    );
    // The turn is a refusal, not an assistant that failed to think.
    expect(screen.getByTestId("turn-error-code")).toHaveTextContent(
      "unsupported_target",
    );
    // The banner is the whole message: a toast for the same sentence would be the
    // second voice doc/393 was about, and it would outlive the banner by four
    // seconds while saying less.
    expect(notify).not.toHaveBeenCalled();
  });

  // A refusal that cannot be re-asked is a dead end: this one has no action.
  it("offers no retry for a canvas, because the next click would say the same", async () => {
    adapter.start.mockImplementation((input: { requestId: string; conversationKey: string }) => ({
      requestId: input.requestId,
      streamId: `stream-${input.requestId}`,
      abort: vi.fn(),
      events: failedTurn(input, {
        errorCode: "model_failure",
        displayMessage: "data pipeline",
        businessCode: 40162,
        httpStatus: 400,
        failureKind: "deterministic",
        retryAuthorization: "none",
      }),
    }));

    const { container } = renderAgent();
    await send(container, "帮我看看这份合同");

    await waitFor(() => expect(screen.getByRole("alert")).toBeInTheDocument());
    expect(
      screen.queryByRole("button", { name: "conversationCenter.retry" }),
    ).toBeNull();
    expect(
      screen.queryByRole("button", { name: "conversationCenter.recheck_permission" }),
    ).toBeNull();
  });
});

describe("a probe that has not answered is a banner that can ask again (doc/393 §2–§3)", () => {
  beforeEach(() => primeAgentWithSession());

  it("keeps 'still checking' on screen and re-asks when the operator clicks", async () => {
    accessState.pendingKeys.add("agents:session:create");
    try {
      const { container } = renderAgent();
      await send(container, "帮我看看这份合同");

      await waitFor(() =>
        expect(
          screen.getByText("conversationCenter.session_permission_pending"),
        ).toBeInTheDocument(),
      );
      expect(adapter.createSession).not.toHaveBeenCalled();

      // Still in flight: the click asks again and the answer is still "unknown".
      fireEvent.click(
        screen.getByRole("button", { name: "conversationCenter.recheck_permission" }),
      );
      await waitFor(() =>
        expect(
          screen.getByText("conversationCenter.session_permission_pending"),
        ).toBeInTheDocument(),
      );
      expect(adapter.createSession).not.toHaveBeenCalled();

      // The probe settles in favour of the caller: one click is enough, no reload.
      accessState.pendingKeys.delete("agents:session:create");
      fireEvent.click(
        screen.getByRole("button", { name: "conversationCenter.recheck_permission" }),
      );
      await waitFor(() => expect(adapter.createSession).toHaveBeenCalledWith("agent-1"));
      await waitFor(() =>
        expect(screen.queryByRole("alert")).not.toBeInTheDocument(),
      );
    } finally {
      accessState.pendingKeys.delete("agents:session:create");
    }
  });

  it("turns a settled 'no' into a 'no' the operator can re-ask", async () => {
    accessState.denied.add("agents:session:create");
    try {
      const { container } = renderAgent();
      await send(container, "帮我看看这份合同");

      await waitFor(() =>
        expect(
          screen.getByText("conversationCenter.agent_new_denied"),
        ).toBeInTheDocument(),
      );
      expect((container.querySelector("textarea") as HTMLTextAreaElement).value).toBe(
        "帮我看看这份合同",
      );

      // Nothing changed on the server: the banner says the same word again
      // rather than pretending the click did something.
      fireEvent.click(
        screen.getByRole("button", { name: "conversationCenter.recheck_permission" }),
      );
      await waitFor(() =>
        expect(
          screen.getByText("conversationCenter.agent_new_denied"),
        ).toBeInTheDocument(),
      );
      expect(adapter.createSession).not.toHaveBeenCalled();

      // An administrator grants it elsewhere; the re-check finishes the job.
      accessState.denied.delete("agents:session:create");
      fireEvent.click(
        screen.getByRole("button", { name: "conversationCenter.recheck_permission" }),
      );
      await waitFor(() => expect(adapter.createSession).toHaveBeenCalledWith("agent-1"));
    } finally {
      accessState.denied.delete("agents:session:create");
    }
  });

  // doc/391 disabled the composer when the account may not open a session, which
  // is right - but a grey box with no sentence is the same defect one layer down.
  it("says why a grey composer is grey, and offers the same re-check", async () => {
    accessState.denied.add("agents:session:create");
    adapter.listContexts.mockResolvedValue({ items: [], total: 0 });
    try {
      const { container } = renderAgent();
      await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
      await waitFor(() =>
        expect(container.querySelector("textarea")).toBeDisabled(),
      );
      expect(
        screen.getByText("conversationCenter.agent_new_denied"),
      ).toBeInTheDocument();
      expect(
        screen.getByRole("button", { name: "conversationCenter.recheck_permission" }),
      ).toBeInTheDocument();
    } finally {
      accessState.denied.delete("agents:session:create");
    }
  });
});

describe("the banner belongs to one target (doc/393 §4)", () => {
  beforeEach(() => {
    primeAgentWithSession();
    adapter.listContexts.mockResolvedValue({ items: [], total: 0 });
  });

  it("drops the unanswered-create banner when the operator switches target", async () => {
    const { ApiError } = await import("../../lib/api");
    adapter.createSession.mockRejectedValueOnce(new ApiError(0, 0, "network down"));
    const { container } = renderAgent();
    await send(container, "帮我看看这份合同");
    await waitFor(() =>
      expect(
        screen.getByText("conversationCenter.agent_session_unknown"),
      ).toBeInTheDocument(),
    );

    // `@` another target: the old banner would offer a retry for a conversation
    // the operator is no longer looking at.
    const input = container.querySelector("textarea")!;
    fireEvent.change(input, { target: { value: "转给 @" } });
    await waitFor(() =>
      expect(
        screen.getByRole("option", { name: /Contract Assistant/ }),
      ).toBeInTheDocument(),
    );
    fireEvent.click(screen.getByRole("option", { name: /Contract Assistant/ }));

    await waitFor(() =>
      expect(
        screen.queryByText("conversationCenter.agent_session_unknown"),
      ).not.toBeInTheDocument(),
    );
  });
});
