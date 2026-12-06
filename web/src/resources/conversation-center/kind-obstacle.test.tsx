/**
 * doc/397 — the refusal that names no target.
 *
 * doc/393 gave every *target* refusal a sentence that stays on screen with one
 * click that can change it. The other refusal was still silent: when the account
 * may not `execute` a whole kind of app (`chat` / `agent` / `search-app`), the
 * composer accepted a sentence, the screen rendered it as sent, and the refusal
 * arrived afterwards - from the middleware, as a 403 no permission probe on this
 * screen had asked about.
 *
 * These cases pin the shape, not the handler:
 *
 *   1. denied kind -> one sentence on screen *and* a composer a person cannot type
 *      into (a banner over a live textarea would advertise the very request that
 *      gets refused);
 *   2. the same click as doc/393 - ask the probe again, no reload - and the
 *      sentence leaves when the answer changes;
 *   3. a probe still in flight is not a refusal (doc/304 §4 E176);
 *   4. the control: an allowed kind shows no banner at all, otherwise a
 *      permanently-visible banner would pass every case above;
 *   5. one word for both kinds - `agent` denied reads the same sentence as `chat`.
 */
import type { ReactElement } from "react";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ConversationCenter } from "./ConversationCenter";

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

const chatTarget = {
  id: "chat-1",
  kind: "chat" as const,
  name: "Contract Assistant",
};
const chatSession = {
  id: "session-chat",
  targetId: "chat-1",
  kind: "chat" as const,
  type: "session" as const,
  title: "合同条款",
};
const agentTarget = {
  id: "agent-1",
  kind: "agent" as const,
  name: "Claim Agent",
  canvasCategory: "agent_canvas",
};
const agentSession = {
  id: "session-agent",
  targetId: "agent-1",
  kind: "agent" as const,
  type: "session" as const,
  title: "理赔受理",
};

const adapter = {
  kind: "chat" as const,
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
  listeners: new Set<() => void>(),
}));

vi.mock("ra-core", async () => {
  const React = await import("react");
  return {
    useCanAccess: (params?: { resource?: string; action?: string }) => {
      const key = `${params?.resource ?? ""}:${params?.action ?? ""}`;
      // A real probe is a react-query subscription: `refetch()` writes the cache
      // and re-renders every reader. The mock subscribes too, because the
      // implementation derives the sentence from the probe instead of copying the
      // answer into state - a mock that answered but never re-rendered would let a
      // "click does nothing" implementation pass.
      const [, force] = React.useReducer((n: number) => n + 1, 0);
      React.useEffect(() => {
        accessState.listeners.add(force);
        return () => {
          accessState.listeners.delete(force);
        };
      }, [force]);
      const pending = accessState.pendingKeys.has(key);
      return {
        canAccess: pending ? undefined : !accessState.denied.has(key),
        isPending: pending,
        refetch: async () => {
          const data = accessState.pendingKeys.has(key)
            ? undefined
            : !accessState.denied.has(key);
          accessState.listeners.forEach((listener) => listener());
          return { data };
        },
      };
    },
    useGetIdentity: () => ({ data: identity, isLoading: false }),
    useNotify: () => notify,
    useTranslate: () => translate,
  };
});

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
    targets: [chatTarget, agentTarget],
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
    messages: Array<{ id: string; error?: string }>;
    input: ReactElement;
    afterMessages?: ReactElement;
  }) => (
    <div>
      {messages.map((message) => (
        <p key={message.id} data-testid="turn">
          {message.error ?? ""}
        </p>
      ))}
      {afterMessages}
      {input}
    </div>
  ),
}));

const renderCenter = (kind: "chat" | "agent", targetId: string) =>
  render(
    <MemoryRouter
      initialEntries={[`/conversation-center?kind=${kind}&targetId=${targetId}`]}
    >
      <Routes>
        <Route path="/conversation-center" element={<ConversationCenter />} />
      </Routes>
    </MemoryRouter>,
  );

/**
 * The textarea, once the target and its session have been restored. jsdom hands
 * `fireEvent` to a disabled field anyway, which is exactly why every case below
 * asserts the *disabled attribute* as well as the handler.
 */
const composer = async (container: HTMLElement) => {
  await waitFor(() => expect(container.querySelector("textarea")).not.toBeNull());
  return container.querySelector("textarea") as HTMLTextAreaElement;
};

beforeEach(() => {
  accessState.pendingKeys.clear();
  accessState.denied.clear();
  notify.mockClear();
  adapter.getTarget.mockReset();
  adapter.listContexts.mockReset();
  adapter.loadContext.mockReset();
  adapter.createSession.mockReset();
  adapter.start.mockReset();
  adapter.getTarget.mockImplementation((id: string) =>
    Promise.resolve(id === "agent-1" ? agentTarget : chatTarget),
  );
  adapter.listContexts.mockResolvedValue({ items: [chatSession], total: 1 });
  adapter.loadContext.mockResolvedValue({
    context: chatSession,
    messages: [],
    nextCursor: undefined,
  });
  adapter.createSession.mockResolvedValue(chatSession);
});

describe("a kind the account cannot execute (doc/397)", () => {
  it("says so on screen and leaves nothing to type into", async () => {
    accessState.denied.add("workbench:execute");
    try {
      const { container } = renderCenter("chat", "chat-1");

      await waitFor(() =>
        expect(
          screen.getByText("conversationCenter.kind_execute_denied"),
        ).toBeInTheDocument(),
      );
      expect(screen.getByRole("alert")).toHaveTextContent(
        "conversationCenter.kind_execute_denied",
      );
      // The banner is not decoration: the field it explains is closed.
      await waitFor(() => expect(container.querySelector("textarea")).toBeDisabled());
      expect(adapter.start).not.toHaveBeenCalled();
    } finally {
      accessState.denied.delete("workbench:execute");
    }
  });

  // The window a lock cannot cover: the target was loaded and the field was live,
  // a sentence was in the buffer, and *then* the answer changed (an administrator
  // revoked it, or the tab refetched on focus). The lock only stops the next
  // keystroke; the buffered one, a mention hand-off, or a retry all reach
  // `submit()` without touching the field. jsdom delivers `fireEvent` to a disabled
  // textarea, which is exactly the instrument needed: a handler that still sent
  // would be proven by the event a browser would swallow.
  it("refuses a keystroke buffered before the permission was revoked, and keeps the question", async () => {
    const { container } = renderCenter("chat", "chat-1");
    await waitFor(() => expect(adapter.getTarget).toHaveBeenCalledWith("chat-1", expect.anything()));
    const input = await composer(container);
    await waitFor(() => expect(input).not.toBeDisabled());
    fireEvent.change(input, { target: { value: "这份合同的违约条款怎么算？" } });

    // Revoked elsewhere: the sentence and the lock arrive together, the way a
    // refetched probe brings them.
    accessState.denied.add("workbench:execute");
    act(() => accessState.listeners.forEach((listener) => listener()));
    await waitFor(() => expect(container.querySelector("textarea")).toBeDisabled());
    expect(
      screen.getByText("conversationCenter.kind_execute_denied"),
    ).toBeInTheDocument();

    fireEvent.keyDown(container.querySelector("textarea")!, { key: "Enter" });
    expect(adapter.start).not.toHaveBeenCalled();
    // No turn was appended on either side: nothing was "sent" for the refusal to
    // land on.
    expect(screen.queryAllByTestId("turn")).toHaveLength(0);
    // And the question was not thrown away by the refusal.
    expect((container.querySelector("textarea") as HTMLTextAreaElement).value).toBe(
      "这份合同的违约条款怎么算？",
    );
    accessState.denied.delete("workbench:execute");
  });

  it("re-asks the probe with one click and drops the sentence when the answer changes", async () => {
    accessState.denied.add("workbench:execute");
    try {
      const { container } = renderCenter("chat", "chat-1");
      await waitFor(() =>
        expect(
          screen.getByText("conversationCenter.kind_execute_denied"),
        ).toBeInTheDocument(),
      );

      // Nothing changed on the server: the sentence stays rather than pretending
      // the click did something.
      fireEvent.click(
        screen.getByRole("button", {
          name: "conversationCenter.recheck_permission",
        }),
      );
      await waitFor(() =>
        expect(
          screen.getByText("conversationCenter.kind_execute_denied"),
        ).toBeInTheDocument(),
      );
      expect(container.querySelector("textarea")).toBeDisabled();

      // An administrator grants it elsewhere; the same click finishes the job.
      accessState.denied.delete("workbench:execute");
      fireEvent.click(
        screen.getByRole("button", {
          name: "conversationCenter.recheck_permission",
        }),
      );
      await waitFor(() =>
        expect(
          screen.queryByText("conversationCenter.kind_execute_denied"),
        ).not.toBeInTheDocument(),
      );
      await waitFor(() =>
        expect(container.querySelector("textarea")).not.toBeDisabled(),
      );
    } finally {
      accessState.denied.delete("workbench:execute");
    }
  });

  it("shows nothing when the kind is allowed, so the banner can go away", async () => {
    const { container } = renderCenter("chat", "chat-1");
    const input = await composer(container);
    expect(input).not.toBeDisabled();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(
      screen.queryByText("conversationCenter.kind_execute_denied"),
    ).toBeNull();
  });

  it("does not read a probe in flight as a refusal (doc/304 §4 E176)", async () => {
    accessState.pendingKeys.add("workbench:execute");
    try {
      const { container } = renderCenter("chat", "chat-1");
      const input = await composer(container);
      expect(input).not.toBeDisabled();
      expect(screen.queryByRole("alert")).toBeNull();
    } finally {
      accessState.pendingKeys.delete("workbench:execute");
    }
  });
});

describe("one word, one sentence, both kinds (doc/397)", () => {
  it("prints the same sentence for an agent the account cannot execute", async () => {
    // `agents:session:create` is granted and a session already exists, so the
    // session path has nothing to complain about: the only refusal left is the
    // kind itself, and it must not be read as a session problem.
    accessState.denied.add("agents:execute");
    adapter.listContexts.mockResolvedValue({ items: [agentSession], total: 1 });
    adapter.loadContext.mockResolvedValue({
      context: agentSession,
      messages: [],
      nextCursor: undefined,
    });
    try {
      const { container } = renderCenter("agent", "agent-1");

      await waitFor(() =>
        expect(
          screen.getByText("conversationCenter.kind_execute_denied"),
        ).toBeInTheDocument(),
      );
      // Not the two target sentences doc/393 uses for the same target.
      expect(
        screen.queryByText("conversationCenter.agent_new_denied"),
      ).toBeNull();
      expect(
        screen.queryByText("conversationCenter.agent_session_unknown"),
      ).toBeNull();
      await waitFor(() => expect(container.querySelector("textarea")).toBeDisabled());
      expect(adapter.start).not.toHaveBeenCalled();
      expect(adapter.createSession).not.toHaveBeenCalled();
    } finally {
      accessState.denied.delete("agents:execute");
    }
  });
});
