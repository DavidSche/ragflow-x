import { api, unwrap } from "../../lib/api";
import type { UploadedFileMeta } from "../workbench/workbench-types";

/**
 * Upload one temporary chat attachment.
 *
 * G2 binds the ticket to chat_id and (when present) session_id; the caller must
 * resolve the target and session before uploading. The response descriptor
 * carries `upload_ticket` and extraction metadata used by the send contract.
 */
export async function uploadChatAttachment(input: {
  chatId: string;
  sessionId?: string;
  file: File;
  idempotencyKey?: string;
  agentRunId?: string;
}): Promise<UploadedFileMeta> {
  const form = new FormData();
  form.append("file", input.file);
  const params = new URLSearchParams();
  params.set("chat_id", input.chatId);
  if (input.sessionId) params.set("session_id", input.sessionId);
  const headers: Record<string, string> = {};
  if (input.idempotencyKey) headers["Idempotency-Key"] = input.idempotencyKey;
  if (input.agentRunId) headers["X-Agent-Run-ID"] = input.agentRunId;
  return unwrap<UploadedFileMeta>(
    api.post(`/chat/upload?${params.toString()}`, form, { headers }),
  );
}

/**
 * Upload one temporary Agent attachment.
 *
 * Agent tickets are bound to the agent app id and consumed once per run.
 */
export async function uploadAgentAttachment(input: {
  agentId: string;
  file: File;
  idempotencyKey?: string;
  agentRunId?: string;
}): Promise<UploadedFileMeta> {
  const form = new FormData();
  form.append("file", input.file);
  const headers: Record<string, string> = {};
  if (input.idempotencyKey) headers["Idempotency-Key"] = input.idempotencyKey;
  if (input.agentRunId) headers["X-Agent-Run-ID"] = input.agentRunId;
  return unwrap<UploadedFileMeta>(
    api.post(`/agents/${encodeURIComponent(input.agentId)}/upload`, form, { headers }),
  );
}

/** True when the backend reports a partial extraction that needs confirmation. */
export function attachmentNeedsPartialConfirmation(
  meta: UploadedFileMeta | undefined,
): boolean {
  return meta?.extraction_state === "partial";
}

/**
 * Build the send-time file reference for the current contract.
 *
 * The uploaded descriptor travels as a reference, not as a copy of the file
 * bytes; partial extractions carry the explicit confirmation and the digest
 * issued by the server.
 */
export function attachmentSendReference(
  meta: UploadedFileMeta,
  partialConfirmed = false,
): Record<string, unknown> {
  const reference: Record<string, unknown> = { ...meta };
  if (meta.extraction_state === "partial") {
    reference.extraction_confirmed = partialConfirmed;
    if (meta.extraction_digest) {
      reference.extraction_digest = meta.extraction_digest;
    }
  }
  return reference;
}
