import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api } from "../../lib/api";
import {
  createAgentAdapter,
  createChatAdapter,
  createReportAdapter,
  createSearchAdapter,
} from "./adapters";
import { contextTitle } from "./logic";

vi.mock("../../lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/api")>()),
  api: {
    get: vi.fn(),
    post: vi.fn(),
  },
}));

function envelope<T>(data: T) {
  return Promise.resolve({ data: { code: 0, message: "", data } });
}

describe("conversation adapters", () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
    vi.mocked(api.post).mockReset();
  });

  it("maps session names, live chat knowledge scope and readable context titles", async () => {
    vi.mocked(api.get).mockImplementation((url) => {
      if (url === "/chats/chat-1/config") {
        return envelope({
          id: "chat-1",
          name: "Contract Assistant",
          kb_names: ["产品资料", "技术文档", "FAQ"],
          llm_id: "deepseek-v4-flash",
        });
      }
      if (url === "/chats/chat-1/sessions?page=1&page_size=20") {
        return envelope({ items: [{ id: "chat-session-1", name: "合同到期如何续签" }], total: 1 });
      }
      if (url === "/agents/agent-1/sessions?page=1&page_size=20") {
        return envelope({ items: [{ id: "agent-session-1", name: "处理采购审批" }], total: 1 });
      }
      return Promise.reject(new Error(`unexpected request: ${url}`));
    });

    const [chatContext] = (await createChatAdapter().listContexts("chat-1", { limit: 20 })).items;
    const [agentContext] = (await createAgentAdapter().listContexts("agent-1", { limit: 20 })).items;
    const chatTarget = await createChatAdapter().getTarget("chat-1");

    expect(chatTarget.knowledgeScope).toEqual(["产品资料", "技术文档", "FAQ"]);
    expect(chatTarget.model).toBe("deepseek-v4-flash");
    expect(contextTitle(chatContext)).toBe("合同到期如何续签");
    expect(contextTitle(agentContext)).toBe("处理采购审批");
  });

  it("only exposes workflow agents as conversation targets", async () => {
    vi.mocked(api.get).mockImplementation((url) => {
      if (url === "/agents?page=1&page_size=20&title=") {
        return envelope({
          items: [
            { id: "workflow-agent", title: "Workflow", canvas_category: "agent_canvas" },
            { id: "dataflow-agent", title: "Pipeline", canvas_category: "dataflow_canvas" },
          ],
          total: 2,
        });
      }
      if (url === "/agents/dataflow-agent/detail") {
        return envelope({ id: "dataflow-agent", title: "Pipeline", canvas_category: "dataflow_canvas" });
      }
      return Promise.reject(new Error(`unexpected request: ${url}`));
    });

    const targets = (await createAgentAdapter().searchTargets("", { limit: 20 })).items;
    expect(targets.map((target) => target.id)).toEqual(["workflow-agent"]);
  });

  it("maps session timestamps for sidebar time grouping", async () => {
    vi.mocked(api.get).mockImplementation((url) => {
      if (url === "/chats/chat-1/sessions?page=1&page_size=20") {
        return envelope({ items: [{ id: "chat-session-1", name: "合同到期如何续签", create_time: 1756800000000 }], total: 1 });
      }
      if (url === "/agents/agent-1/sessions?page=1&page_size=20") {
        return envelope({ items: [{ id: "agent-session-1", name: "处理采购审批", update_time: 1756800000000 }], total: 1 });
      }
      return Promise.reject(new Error(`unexpected request: ${url}`));
    });

    const [chatContext] = (await createChatAdapter().listContexts("chat-1", { limit: 20 })).items;
    const [agentContext] = (await createAgentAdapter().listContexts("agent-1", { limit: 20 })).items;
    expect(chatContext.updatedAt).toBe(1756800000000);
    expect(agentContext.updatedAt).toBe(1756800000000);
  });

  it("normalizes RAGFlow session citations for historical chat messages", async () => {
    vi.mocked(api.get).mockResolvedValueOnce(envelope({
      items: [{
        role: "assistant",
        content: "answer [ID:0]",
        citations: [{
          id: "chunk-1",
          content: "source text",
          dataset_id: "dataset-1",
          document_id: "doc-1",
          document_name: "policy.md",
        }],
      }],
      next_cursor: undefined,
    }));

    const result = await createChatAdapter().loadContext({
      id: "session-1", targetId: "chat-1", kind: "chat", type: "session",
    });
    expect(result.messages[0].citations).toEqual([expect.objectContaining({
      id: "chunk-1",
      name: "policy.md",
      content: "source text",
      datasetId: "dataset-1",
      docId: "doc-1",
      chunkId: "chunk-1",
    })]);
  });

  it("restores server snapshot messages with traceable request turns", async () => {
    vi.mocked(api.get).mockResolvedValueOnce(envelope({
      items: [
        { role: "assistant", content: "first answer", request_id: "run-1" },
        { role: "assistant", content: "unmatched answer" },
      ],
    }));

    const result = await createChatAdapter().loadContext({
      id: "session-1", targetId: "chat-1", kind: "chat", type: "session",
    });
    expect(result.messages[0]).toEqual(expect.objectContaining({
      id: "assistant-run-1",
      turnId: "assistant-run-1",
    }));
    expect(result.messages[1].turnId).toBeUndefined();
  });

  it("emits citations that arrive after the streaming message has started", async () => {
    const frames = [
      { code: 0, data: { answer: "answer", session_id: "session-1", reference: { chunks: [] } } },
      {
        code: 0,
        data: {
          answer: " [ID:0]",
          final: true,
          reference: { chunks: [{ id: "chunk-1", content: "source text", dataset_id: "dataset-1", document_id: "doc-1", document_name: "policy.md" }] },
        },
      },
      { code: 0, data: true },
    ];
    const encoder = new TextEncoder();
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        for (const frame of frames) controller.enqueue(encoder.encode(`data:${JSON.stringify(frame)}\n\n`));
        controller.close();
      },
    });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(body, { status: 200, headers: { "content-type": "text/event-stream" } })));

    const stream = createChatAdapter().start({
      target: { id: "chat-1", kind: "chat" },
      text: "question",
      requestId: "run-1",
      conversationKey: "conversation-key",
    });
    const events = [];
    for await (const event of stream.events) events.push(event);

    expect(events).toContainEqual(expect.objectContaining({
      type: "citation.added",
      messageId: "assistant-run-1",
      citation: expect.objectContaining({ name: "policy.md", content: "source text", datasetId: "dataset-1", docId: "doc-1", chunkId: "chunk-1" }),
    }));
  });

  it("suppresses RAGFlow thinking deltas before the visible answer", async () => {
    const frames = [
      { code: 0, data: { answer: "", session_id: "session-1", start_to_think: true } },
      { code: 0, data: { answer: "English reasoning", final: false } },
      { code: 0, data: { answer: "", end_to_think: true, final: false } },
      { code: 0, data: { answer: "最终答案", final: false } },
      { code: 0, data: true },
    ];
    const encoder = new TextEncoder();
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        for (const frame of frames) controller.enqueue(encoder.encode(`data:${JSON.stringify(frame)}\n\n`));
        controller.close();
      },
    });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(body, { status: 200, headers: { "content-type": "text/event-stream" } })));

    const stream = createChatAdapter().start({
      target: { id: "chat-1", kind: "chat" },
      text: "question",
      requestId: "run-1",
      conversationKey: "conversation-key",
    });
    const events = [];
    for await (const event of stream.events) events.push(event);

    expect(events.filter((event) => event.type === "message.delta")).toEqual([
      expect.objectContaining({ type: "message.delta", delta: "最终答案" }),
    ]);
  });

  it("does not repeat the answer RAGFlow resends on its final frame", async () => {
    const answer = "结论 [ID:0]";
    const frames = [
      { code: 0, data: { answer: "结论", session_id: "session-1", final: false } },
      { code: 0, data: { answer: " [ID:0]", final: false } },
      { code: 0, data: { answer, final: true, reference: { chunks: [] } } },
      { code: 0, data: true },
    ];
    const encoder = new TextEncoder();
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        for (const frame of frames) controller.enqueue(encoder.encode(`data:${JSON.stringify(frame)}\n\n`));
        controller.close();
      },
    });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(body, { status: 200, headers: { "content-type": "text/event-stream" } })));

    const stream = createChatAdapter().start({
      target: { id: "chat-1", kind: "chat" },
      text: "question",
      requestId: "run-1",
      conversationKey: "conversation-key",
    });
    const answerText = async () => {
      let text = "";
      for await (const event of stream.events) {
        if (event.type === "message.delta") text += event.delta;
      }
      return text;
    };
    expect(await answerText()).toBe(answer);
  });

  it("declares attachments for Chat and Agent", () => {
    expect(createChatAdapter().capabilities().attachments).toBe(true);
    expect(createSearchAdapter().capabilities().attachments).toBe(false);
    expect(createAgentAdapter().capabilities().attachments).toBe(true);
  });

  it("sends attachment tickets with idempotency and agent-run headers", async () => {
    const fetchMock = vi.fn().mockRejectedValue(new Error("no network"));
    vi.stubGlobal("fetch", fetchMock);
    try {
      const attachment = {
        id: "draft-1",
        name: "contract.txt",
        size: 8,
        mime: "text/plain",
        status: "ready" as const,
        progress: 100,
        meta: {
          id: "file-1",
          name: "contract.txt",
          size: 8,
          upload_ticket: "ticket-1",
          extraction_state: "partial",
          extraction_digest: "digest-1",
          extraction_confirmed: true,
        },
      };
      const chat = createChatAdapter().start({
        target: { id: "chat-1", kind: "chat" },
        context: { id: "session-1", targetId: "chat-1", kind: "chat", type: "session" },
        text: "review",
        attachments: [attachment],
        requestId: "req-att-chat",
        conversationKey: "k",
        idempotencyKey: "idem-chat",
      });
      for await (const _event of chat.events) {
        // The fetch failure is irrelevant; only the outbound contract matters.
      }
      const chatCall = fetchMock.mock.calls[0];
      expect(chatCall[1].headers["Idempotency-Key"]).toBe("idem-chat");
      expect(chatCall[1].headers["X-Agent-Run-ID"]).toBeUndefined();
      const chatBody = JSON.parse(String(chatCall[1].body));
      expect(chatBody.messages[0].files).toEqual([
        expect.objectContaining({
          upload_ticket: "ticket-1",
          extraction_state: "partial",
          extraction_digest: "digest-1",
          extraction_confirmed: true,
        }),
      ]);

      fetchMock.mockClear();
      const agent = createAgentAdapter().start({
        target: { id: "agent-1", kind: "agent" },
        context: { id: "session-1", targetId: "agent-1", kind: "agent", type: "session" },
        text: "review",
        attachments: [attachment],
        requestId: "req-att-agent",
        conversationKey: "k",
        idempotencyKey: "idem-agent",
        agentRunId: "run-agent-1",
      });
      for await (const _event of agent.events) {
        // ditto
      }
      const agentCall = fetchMock.mock.calls[0];
      expect(agentCall[1].headers["Idempotency-Key"]).toBe("idem-agent");
      expect(agentCall[1].headers["X-Agent-Run-ID"]).toBe("run-agent-1");
      const agentBody = JSON.parse(String(agentCall[1].body));
      expect(agentBody.files).toEqual([
        expect.objectContaining({
          upload_ticket: "ticket-1",
          extraction_confirmed: true,
        }),
      ]);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("asks for the bindable datasets inside this workspace, not the platform catalogue", async () => {
    // A report is created in the caller's workspace and `freezeReportDatasets`
    // resolves each id there. The governance catalogue (`useGetList("datasets")`)
    // sends `scope=all` for a user with governance.read, which offered other
    // workspaces' datasets and ended in 404 `dataset not found` after the click
    // (live 4.151, 2026-11-18).
    vi.mocked(api.get).mockReturnValueOnce(
      envelope({ items: [{ id: "ds-1", name: "安全生产制度" }, { id: "", name: "broken" }] }),
    );
    const rows = await createReportAdapter().listReportDatasets();
    expect(api.get).toHaveBeenCalledWith("/datasets?scope=current&page=1&page_size=200", {
      signal: undefined,
    });
    // A row without an id cannot be bound, so it is dropped instead of rendered as
    // a chip whose click creates a 400.
    expect(rows).toEqual([{ id: "ds-1", name: "安全生产制度" }]);
  });

  it("sends a report follow-up as three keys, never as report text", async () => {
    // A14: the browser may only say *which* report/revision/section. If it could send
    // the body, the prompt would rest on an unverifiable second source of truth.
    const fetchMock = vi.fn().mockRejectedValue(new Error("no network"));
    vi.stubGlobal("fetch", fetchMock);
    try {
      const adapter = createChatAdapter();
      const stream = adapter.start({
        target: { id: "chat-1", kind: "chat" },
        text: "第 2 节的结论站得住吗？",
        requestId: "req-1",
        conversationKey: "k",
        reportContext: { report_id: "rep1", revision: 3, section_key: "compliance" },
      });
      for await (const _event of stream.events) {
        // The transport failure is irrelevant here; the payload was already sent.
      }
      const body = JSON.parse(String(fetchMock.mock.calls[0][1].body));
      expect(body.report_context).toEqual({ report_id: "rep1", revision: 3, section_key: "compliance" });
      expect(Object.keys(body.report_context)).toEqual(["report_id", "revision", "section_key"]);
      expect(body.messages).toEqual([{ role: "user", content: "第 2 节的结论站得住吗？" }]);

      fetchMock.mockClear();
      const plain = adapter.start({
        target: { id: "chat-1", kind: "chat" },
        text: "hi",
        requestId: "req-2",
        conversationKey: "k",
      });
      for await (const _event of plain.events) {
        // ditto
      }
      const plainBody = JSON.parse(String(fetchMock.mock.calls[0][1].body));
      // A turn without an attachment must not send an empty object: the server would
      // have to distinguish "absent" from "present but blank".
      expect("report_context" in plainBody).toBe(false);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("reads follow-up chips for a revision and keeps the scope in the query", async () => {
    vi.mocked(api.get).mockReturnValueOnce(
      envelope({
        report_id: "rep1",
        revision: 3,
        completeness: "partial",
        items: [{ text: "第 2 节的两个来源冲突吗？", kind: "evidence_conflict", section_key: "compliance", section_ord: 2 }],
      }),
    );
    const view = await createReportAdapter().loadFollowUps("rep1", { revision: 3, sectionKey: "compliance" });
    expect(api.get).toHaveBeenCalledWith("/reports/rep1/follow-ups?revision=3&section_key=compliance", {
      signal: undefined,
    });
    expect(view.items).toHaveLength(1);
    expect(view.completeness).toBe("partial");
  });

  // doc/393: the envelope's `code` is the refusal; the HTTP status is only how it
  // travelled. The transport used to throw `new ApiError(status, status, rawBody)`,
  // which turned 40162 (a data pipeline) into "the model failed" with a JSON blob
  // for a message - the screen could not tell the two apart.
  it("keeps the business code from the envelope when a stream cannot start", async () => {
    const envelopeBody = JSON.stringify({
      code: 40162,
      message: "this canvas is a data pipeline, not a conversational agent",
      trace_id: "trace-40162",
    });
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(envelopeBody, { status: 400, headers: { "content-type": "application/json" } })),
    );

    const stream = createAgentAdapter().start({
      target: { id: "agent-1", kind: "agent" },
      context: { id: "session-1", targetId: "agent-1", kind: "agent", type: "session" },
      text: "question",
      requestId: "run-40162",
      conversationKey: "conversation-key",
    });
    const events = [];
    for await (const event of stream.events) events.push(event);

    const failure = events.find((event) => event.type === "error.occurred");
    expect(failure).toBeDefined();
    if (failure?.type !== "error.occurred") throw new Error("expected a failure event");
    expect(failure.error.businessCode).toBe(40162);
    expect(failure.error.httpStatus).toBe(400);
    expect(failure.error.displayMessage).toBe(
      "this canvas is a data pipeline, not a conversational agent",
    );
  });

  // A body that is not JSON at all (a proxy's 502 page) still has to produce one
  // readable sentence and the status, not a status doubling as a business code.
  it("falls back to the status when a failure body is not an envelope", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response("<html>bad gateway</html>", { status: 502 })),
    );

    const stream = createChatAdapter().start({
      target: { id: "chat-1", kind: "chat" },
      text: "question",
      requestId: "run-502",
      conversationKey: "conversation-key",
    });
    const events = [];
    for await (const event of stream.events) events.push(event);

    const failure = events.find((event) => event.type === "error.occurred");
    if (failure?.type !== "error.occurred") throw new Error("expected a failure event");
    expect(failure.error.businessCode).toBe(502);
    expect(failure.error.displayMessage).toContain("bad gateway");
  });

  it("creates chat sessions through the chat session endpoint", async () => {
    vi.mocked(api.post!).mockReturnValueOnce(envelope({ id: "chat-session-new" }));
    const adapter = createChatAdapter();
    if (!adapter.createSession) throw new Error("chat adapter must support session creation");
    const context = await adapter.createSession("chat-1");
    expect(api.post).toHaveBeenCalledWith("/chats/chat-1/sessions", {});
    expect(context).toEqual({ id: "chat-session-new", targetId: "chat-1", kind: "chat", type: "session" });
  });
});

// 2026-12-07: a long answer was cut at exactly 30 s with "请求超时". The transport
// budget was armed *before* `fetch` and never re-armed, so it was a wall clock over
// the whole turn rather than an idle budget over the stream. RAGFlow legitimately
// takes tens of seconds for retrieval + first token, so every healthy long answer
// tripped it. These tests pin both halves of the contract: chunks keep the stream
// alive past 30 s in total, and a genuinely silent stream is still abandoned.
describe("conversation stream timeout budgets", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  function sseBody() {
    const encoder = new TextEncoder();
    let controller!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        controller = c;
      },
    });
    return {
      body,
      push(frame: unknown) {
        controller.enqueue(encoder.encode(`data:${JSON.stringify(frame)}\n\n`));
      },
      close() {
        try {
          controller.close();
        } catch {
          // Already errored by an abort: the assertion, not this call, says so.
        }
      },
      fail(reason: unknown) {
        controller.error(reason);
      },
    };
  }

  function startChatStream() {
    return createChatAdapter().start({
      target: { id: "chat-1", kind: "chat" },
      text: "一个需要长答案的问题",
      requestId: "run-long",
      conversationKey: "conversation-key",
    });
  }

  function collect(events: Array<{ type: string; delta?: string; finalStatus?: string }>, stream: ReturnType<typeof startChatStream>) {
    return (async () => {
      for await (const event of stream.events) events.push(event);
    })();
  }

  it("keeps a stream alive past 30 s in total while chunks keep arriving", async () => {
    vi.useFakeTimers();
    const sse = sseBody();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (_url: string, init?: RequestInit) => {
        // Make an abort actually reach `reader.read()`, as it would on a real
        // socket. Without this the old absolute timer would fire unnoticed and
        // this test would pass on the code it is meant to catch.
        init?.signal?.addEventListener("abort", () => sse.fail(init.signal?.reason));
        return new Response(sse.body, { status: 200, headers: { "content-type": "text/event-stream" } });
      }),
    );

    const events: Array<{ type: string; delta?: string; finalStatus?: string }> = [];
    const drained = collect(events, startChatStream());

    // Let `fetch` resolve and the generator arm the transport budget on the headers.
    await vi.advanceTimersByTimeAsync(0);
    sse.push({ code: 0, data: { answer: "第一段", session_id: "session-1" } });
    await vi.advanceTimersByTimeAsync(0);

    // 20 s with no chunk, then a chunk: the idle budget is re-armed here.
    await vi.advanceTimersByTimeAsync(20_000);
    sse.push({ code: 0, data: { answer: "第二段" } });
    await vi.advanceTimersByTimeAsync(0);

    // t = 40 s since the request started. The old absolute timer fired at t = 30 s
    // and this answer ended as "请求超时" instead of completing.
    await vi.advanceTimersByTimeAsync(20_000);
    sse.close();
    await drained;

    const answer = events.filter((event) => event.type === "message.delta").map((event) => event.delta).join("");
    expect(answer).toBe("第一段第二段");
    expect(events.some((event) => event.type === "error.occurred")).toBe(false);
    expect(events.at(-1)).toEqual(expect.objectContaining({ type: "stream.completed", finalStatus: "completed" }));
  });

  it("still abandons a stream that goes silent for 30 s", async () => {
    vi.useFakeTimers();
    const sse = sseBody();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (_url: string, init?: RequestInit) => {
        // The mock has no socket, so the abort has to reach the body explicitly for
        // `reader.read()` to reject the way a real aborted fetch does.
        init?.signal?.addEventListener("abort", () => sse.fail(init.signal?.reason));
        return new Response(sse.body, { status: 200, headers: { "content-type": "text/event-stream" } });
      }),
    );

    const events: Array<{ type: string; delta?: string; finalStatus?: string }> = [];
    const drained = collect(events, startChatStream());

    await vi.advanceTimersByTimeAsync(0);
    sse.push({ code: 0, data: { answer: "开头", session_id: "session-1" } });
    await vi.advanceTimersByTimeAsync(0);

    await vi.advanceTimersByTimeAsync(30_001);
    await drained;

    expect(events.some((event) => event.type === "error.occurred")).toBe(true);
    expect(events.at(-1)).toEqual(expect.objectContaining({ type: "stream.completed", finalStatus: "failed" }));
  });
});
