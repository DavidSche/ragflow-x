import { beforeEach, describe, expect, it, vi } from "vitest";
import { api } from "../../lib/api";
import {
  attachmentNeedsPartialConfirmation,
  attachmentSendReference,
  uploadAgentAttachment,
  uploadChatAttachment,
} from "./attachments";

vi.mock("../../lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/api")>()),
  api: {
    post: vi.fn(),
  },
}));

const meta = {
  id: "file-1",
  name: "contract.txt",
  size: 8,
  mime_type: "text/plain",
  upload_ticket: "ticket-1",
  extraction_state: "partial",
  extraction_digest: "digest-1",
  extraction_confirmed: false,
};

describe("conversation attachments", () => {
  beforeEach(() => {
    vi.mocked(api.post).mockReset();
    vi.mocked(api.post).mockResolvedValue({
      status: 200,
      data: { code: 0, message: "", data: meta },
    });
  });

  it("uploads a chat attachment bound to chat and session with request identity", async () => {
    const file = new File(["contract"], "contract.txt", { type: "text/plain" });
    await uploadChatAttachment({
      chatId: "chat-1",
      sessionId: "session-1",
      file,
      idempotencyKey: "idem-1",
      agentRunId: "run-1",
    });
    const [url, form, config] = vi.mocked(api.post).mock.calls[0];
    expect(url).toBe("/chat/upload?chat_id=chat-1&session_id=session-1");
    expect(form).toBeInstanceOf(FormData);
    expect(config).toEqual({
      headers: { "Idempotency-Key": "idem-1", "X-Agent-Run-ID": "run-1" },
    });
  });

  it("uploads an agent attachment with idempotency and agent-run headers", async () => {
    const file = new File(["contract"], "contract.txt", { type: "text/plain" });
    await uploadAgentAttachment({
      agentId: "agent-1",
      file,
      idempotencyKey: "idem-agent",
      agentRunId: "run-agent",
    });
    const [url, , config] = vi.mocked(api.post).mock.calls[0];
    expect(url).toBe("/agents/agent-1/upload");
    expect(config).toEqual({
      headers: { "Idempotency-Key": "idem-agent", "X-Agent-Run-ID": "run-agent" },
    });
  });

  it("recognises partial extraction and returns confirmation plus server digest", () => {
    expect(attachmentNeedsPartialConfirmation(meta)).toBe(true);
    expect(attachmentNeedsPartialConfirmation({ ...meta, extraction_state: "ready" })).toBe(false);
    const reference = attachmentSendReference(meta, true);
    expect(reference.upload_ticket).toBe("ticket-1");
    expect(reference.extraction_confirmed).toBe(true);
    expect(reference.extraction_digest).toBe("digest-1");
    const { extraction_confirmed: _confirmed, ...readyMeta } = meta;
    expect(attachmentSendReference({ ...readyMeta, extraction_state: "ready" })).not.toHaveProperty("extraction_confirmed");
  });
});
