package model

// doc/419 row 8: every column of DocumentVersion, and who fills it.
//
// The task's rule is that a column may not be filled just to make it non-empty —
// "不许为了补列而写常量", a constant is a fabricated reading. So the honest answer to
// "which columns work" is not a number somebody counted once; it is this table, checked
// against the code by `TestDocumentVersionColumnWritersMatchTheCode`. A column that gains
// a writer without being declared here fails the gate, and a column declared here whose
// writer disappears fails it too.

// DocumentVersionColumnOrigin is how one column gets its value in this build.
type DocumentVersionColumnOrigin string

const (
	// DocumentVersionColumnWritten: a real upstream writer sets it from a fact it holds.
	DocumentVersionColumnWritten DocumentVersionColumnOrigin = "written"
	// DocumentVersionColumnDeferred: nothing writes it yet. The row exists so the reason
	// is recorded next to the column, and so a future writer has to come through here.
	DocumentVersionColumnDeferred DocumentVersionColumnOrigin = "deferred"
	// DocumentVersionColumnComputed: `gorm:"-"`. It has no column at all — it is computed
	// per read, and storing it would be a second answer that goes stale.
	DocumentVersionColumnComputed DocumentVersionColumnOrigin = "computed"
)

// DocumentVersionColumnWriter declares one column of DocumentVersion.
type DocumentVersionColumnWriter struct {
	// Column is the Go field name (not the SQL column): the gate reads fields.
	Column string
	Origin DocumentVersionColumnOrigin
	// Sites are the files that assign it, for a written column. The gate asserts each one
	// exists and contains an assignment or a composite-literal key for the column, so a
	// refactor that moves the writer has to move this line with it.
	Sites []string
	// Reason is why a deferred column has no writer. Written columns leave it empty.
	Reason string
}

// DocumentVersionColumnWriters is the classification of all 43 columns plus the three
// computed fields. Ordered as the struct declares them, so a diff stays readable.
var DocumentVersionColumnWriters = []DocumentVersionColumnWriter{
	{Column: "ID", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "TenantID", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "LogicalDocumentID", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "RAGFlowDocumentID", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "Version", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "Status", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "EffectiveFrom", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "EffectiveTo", Origin: DocumentVersionColumnWritten, Sites: []string{
		"internal/service/document_version.go",
		"internal/service/document_version_reconciler.go",
		"internal/service/ingested_revision_activation.go",
	}},
	{Column: "ContentHash", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "ChangeSummary", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "SupersedesVersion", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "CreatedBy", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "CreatedAt", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "UpdatedAt", Origin: DocumentVersionColumnWritten, Sites: []string{
		"internal/service/document_version.go",
		"internal/service/document_diff.go",
		"internal/service/ingested_revision_activation.go",
	}},
	{Column: "SourceEventID", Origin: DocumentVersionColumnDeferred,
		Reason: "the change event that carried these bytes records its own id (rgx_change_event.source_event_id) and the ledger names the engine document; a copy on the revision would be a second answer to \"which event produced this\", and the release rule already reads the event row (doc/371 §1 B-1). Belongs to the pipeline that owns the event, P1b."},
	{Column: "LastSourceEventID", Origin: DocumentVersionColumnDeferred,
		Reason: "same fact as SourceEventID, for the \"last event that touched this revision\" reading. The ledger carries the source's event head (rgx_source_event_head); P1b."},
	{Column: "SourceFingerprint", Origin: DocumentVersionColumnDeferred,
		Reason: "the connector's `revision` fingerprint is computed where the scan reads the source and is recorded on the change event; the upload path never sees it, and the revision's content hash already answers \"are these the same bytes\". P1b."},
	{Column: "SourceUpdatedAt", Origin: DocumentVersionColumnDeferred,
		Reason: "the upload knows when we received bytes, not when the source last changed. ObservedAt/StagedAt are the two timestamps this path can prove (see ingested_revision.go). P1b."},
	{Column: "ObservedAt", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "StagedAt", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "IndexedAt", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/ingested_revision_activation.go"}},
	{Column: "VerifiedAt", Origin: DocumentVersionColumnDeferred,
		Reason: "the verification the incremental chain performs (chunk sample, enabled, non-empty) is recorded on the ledger row it verified; a revision-level verification verdict is the P1b gate's to record, and stamping it from the scan would report a check nobody ran against the revision."},
	{Column: "PublishedAt", Origin: DocumentVersionColumnWritten, Sites: []string{
		"internal/service/document_version.go",
		"internal/service/document_version_reconciler.go",
		"internal/service/ingested_revision_activation.go",
	}},
	{Column: "SupersededAt", Origin: DocumentVersionColumnWritten, Sites: []string{
		"internal/service/document_version.go",
		"internal/service/document_version_reconciler.go",
		"internal/service/ingested_revision_activation.go",
	}},
	{Column: "ValidFrom", Origin: DocumentVersionColumnDeferred,
		Reason: "a validity window is a statement about the content's real-world validity, which only a policy or a person can make; deriving it from effective_from would invent one. P1b (retention/validity policy)."},
	{Column: "ValidUntil", Origin: DocumentVersionColumnDeferred,
		Reason: "the other end of the same window; see ValidFrom."},
	{Column: "ReviewDueAt", Origin: DocumentVersionColumnDeferred,
		Reason: "the review clock is computed per read from the freshness policy (freshness_overview.go's dueAtFromDays) rather than stored, so that changing the policy moves every deadline at once. Storing it needs the reviewer workflow that can act on it — P1b."},
	{Column: "ReviewedAt", Origin: DocumentVersionColumnDeferred,
		Reason: "no review entry point writes a revision today; the review record lives on the report finding (rgx_report_review_finding). P1b."},
	{Column: "ReviewedBy", Origin: DocumentVersionColumnDeferred,
		Reason: "same entry point as ReviewedAt."},
	{Column: "SourceSchemaVersion", Origin: DocumentVersionColumnDeferred,
		Reason: "the mapping records the source schema as a fingerprint (rgx_source_mapping.schema_fingerprint), not as a version number; the schema-version concept arrives with the schema-drift work, P1b."},
	{Column: "KnowledgeModelVersion", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "MappingVersion", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "RendererVersion", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "ParserPolicyHash", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "EmbeddingModelVersion", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "ModelConfigSnapshotJSON", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "ContentSnapshotPath", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_version.go"}},
	{Column: "DiffSummaryJSON", Origin: DocumentVersionColumnWritten, Sites: []string{"internal/service/document_diff.go"}},
	{Column: "EvalRunID", Origin: DocumentVersionColumnDeferred,
		Reason: "the evaluation that judges a revision is not wired to it yet; the answer-quality plane reads eval runs by case, not by revision. P1b."},
	{Column: "ApprovalID", Origin: DocumentVersionColumnDeferred,
		Reason: "an approval row exists for provider credentials today; publishing a revision does not go through the approval queue, and writing an id nothing asked for would invent a decision. P1b."},
	{Column: "ProcessingStage", Origin: DocumentVersionColumnDeferred,
		Reason: "no worker advances a stage in this build, and a `parsing` stage that never moves would make the publish gate refuse every ingested revision (see ingested_revision.go). P1b's pipeline is what gives it meaning."},
	{Column: "RetentionClass", Origin: DocumentVersionColumnDeferred,
		Reason: "a retention class is a policy decision with a consequence (deletion), and the retention job that would honour it does not exist yet. P1b."},
	{Column: "RetainUntil", Origin: DocumentVersionColumnDeferred,
		Reason: "the deadline RetentionClass would imply; nothing computes or enforces it for a revision. P1b."},
	{Column: "ContentSnapshotStatus", Origin: DocumentVersionColumnComputed},
	{Column: "ProductStatus", Origin: DocumentVersionColumnComputed},
	{Column: "ProductBlockedReason", Origin: DocumentVersionColumnComputed},
}
