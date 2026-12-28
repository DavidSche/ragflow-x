package httperr

// The temporary attachment ticket block (41400-41499), opened by doc/develop/448 §3.2.
//
// G2 temporary attachments are not knowledge assets: uploads are transient, a
// one-time signed ticket authorizes a bounded model call, retries replay under
// an explicit Idempotency-Key, and orphan blobs are compensated out of band.
// Those refusals are neither DataScope authorization (413xx) nor generic request
// preconditions (411xx): each one tells the caller which half of the transient
// lifecycle to repair (re-upload, new ticket, fresh request key, wait, confirm
// extraction). They therefore live in a band of their own instead of borrowing
// codes from the Role or request-precondition ranges.
//
// Adding a code here:
//  1. prove it has a call site outside this package (codes_producer_test.go scans
//     this registry too);
//  2. add the Chinese sentence to web/src/lib/errors.ts and pin it in errors.test.ts;
//  3. keep the number inside the documented grouping:
//     41400-41409  upload validation and extraction outcomes
//     41410-41419  ticket / reference / request-shape validation
//     41420-41429  idempotency, replay and consume-lease conflicts
//     41430-41439  compensation-channel and ticket-persistence failures
const (
	AttachmentBlockMin = 41400
	AttachmentBlockMax = 41499

	// Upload validation and extraction outcomes (41400-41409).
	CodeAttachmentFilenameRequired  = 41401
	CodeAttachmentFileEmpty         = 41402
	CodeAttachmentTooLarge          = 41403
	CodeAttachmentUnsupportedType   = 41404
	CodeAttachmentExtractionFailed  = 41405
	CodeAttachmentNoUsableText      = 41406
	CodeAttachmentChatRequired      = 41407
	CodeAttachmentAgentRequired     = 41408
	CodeAttachmentSensitivityDenied = 41409

	// Ticket / reference / request-shape validation (41410-41419).
	CodeAttachmentReferenceInvalid    = 41410
	CodeAttachmentPurposeInvalid      = 41411
	CodeAttachmentAgentRunConflict    = 41412
	CodeAttachmentIdempotencyRequired = 41413
	CodeAttachmentIdempotencyInvalid  = 41414
	CodeAttachmentPartialRequired     = 41415
	CodeAttachmentExtractionMismatch  = 41416
	CodeAttachmentTicketRequired      = 41417

	// Idempotency, replay and consume-lease conflicts (41420-41429).
	CodeAttachmentKeyConflict          = 41421
	CodeAttachmentSnapshotExpired      = 41422
	CodeAttachmentSnapshotUnreplayable = 41423
	CodeAttachmentReferenceConsumed    = 41424
	CodeAttachmentInProgress           = 41425
	CodeAttachmentLeaseLost            = 41426
	CodeAttachmentPreviouslyFailed     = 41427

	// Compensation-channel and ticket-persistence failures (41430-41439).
	CodeAttachmentCompensationUnavailable = 41430
	CodeAttachmentTicketSigningFailed     = 41431
	CodeAttachmentTicketPersistenceFailed = 41432
)

// AttachmentDeclared is the attachment block's closed registry.
var AttachmentDeclared = []Declaration{
	{CodeAttachmentFilenameRequired, "attachment_filename_required", "上传的临时附件缺少文件名"},
	{CodeAttachmentFileEmpty, "attachment_file_empty", "临时附件内容为空，无法上传"},
	{CodeAttachmentTooLarge, "attachment_too_large", "临时附件超过 20MB 上限，不支持更大文件；请拆分或改用知识库导入"},
	{CodeAttachmentUnsupportedType, "attachment_unsupported_type", "该文件类型不支持作为临时附件，仅支持 txt、md、csv、json、log、html、htm、docx"},
	{CodeAttachmentExtractionFailed, "attachment_extraction_failed", "临时附件无法提取文本，请检查文件是否损坏或换用纯文本格式"},
	{CodeAttachmentNoUsableText, "attachment_no_usable_text", "临时附件中没有可提取的文本内容"},
	{CodeAttachmentChatRequired, "attachment_chat_required", "上传对话附件必须指定 chat_id"},
	{CodeAttachmentAgentRequired, "attachment_agent_required", "上传智能体附件必须指定 agent_id"},
	{CodeAttachmentSensitivityDenied, "attachment_sensitivity_denied", "当前上下文包含受限或机密知识库，暂不允许使用临时附件"},
	{CodeAttachmentTicketRequired, "attachment_ticket_required", "请求中的附件缺少上传票据 upload_ticket，请重新上传后再发送"},
	{CodeAttachmentReferenceInvalid, "attachment_reference_invalid", "附件票据无效、重复或已不可用于本次发送，请重新上传"},
	{CodeAttachmentPurposeInvalid, "attachment_purpose_invalid", "附件用途无效，只能是 chat_attachment 或 agent_attachment"},
	{CodeAttachmentAgentRunConflict, "attachment_agent_run_conflict", "请求头与请求体的智能体运行标识不一致，请使用同一次运行的标识"},
	{CodeAttachmentIdempotencyRequired, "attachment_idempotency_required", "携带附件的发送请求必须提供 Idempotency-Key 幂等键"},
	{CodeAttachmentIdempotencyInvalid, "attachment_idempotency_invalid", "Idempotency-Key 必须是不超过 128 个字符的可打印 ASCII 字符串"},
	{CodeAttachmentPartialRequired, "attachment_partial_confirmation_required", "附件只完成部分提取，必须显式确认提取范围并回传票据中的 extraction_digest"},
	{CodeAttachmentExtractionMismatch, "attachment_extraction_mismatch", "回传的 extraction_digest 与已上传文件的权威提取摘要不一致"},
	{CodeAttachmentKeyConflict, "attachment_key_conflict", "该 Idempotency-Key 已被不同请求使用；幂等键只能重放原始请求"},
	{CodeAttachmentSnapshotExpired, "attachment_snapshot_expired", "该附件请求的结果快照已过期，不能重放；请重新上传并发送"},
	{CodeAttachmentSnapshotUnreplayable, "attachment_snapshot_unreplayable", "附件结果快照与原始请求不一致或已损坏，拒绝重放"},
	{CodeAttachmentReferenceConsumed, "attachment_reference_consumed", "该附件票据已被其他请求消费，不能再次使用；请重新上传"},
	{CodeAttachmentInProgress, "attachment_request_in_progress", "同一附件请求正在处理中，请等待当前请求完成后再重试"},
	{CodeAttachmentLeaseLost, "attachment_lease_lost", "当前请求已失去附件消费租约，结果未写入；请重新发送"},
	{CodeAttachmentPreviouslyFailed, "attachment_previously_failed", "该附件请求此前已失败，不能重放；请重新上传生成新票据并使用新的请求键"},
	{CodeAttachmentCompensationUnavailable, "attachment_compensation_unavailable", "附件孤儿补偿通道不可用，已拒绝上传以避免产生无法清理的临时文件"},
	{CodeAttachmentTicketSigningFailed, "attachment_ticket_signing_failed", "附件票据签名失败，未返回可用票据；请稍后重试"},
	{CodeAttachmentTicketPersistenceFailed, "attachment_ticket_persistence_failed", "附件票据写入失败，已进入孤儿补偿流程；请稍后重新上传"},
}
