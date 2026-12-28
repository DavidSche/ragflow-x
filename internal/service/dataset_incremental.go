package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const (
	incrementalBatchLimit = 100
	// defaultDocumentUploadBytes is the floor used when the deployment has
	// configured no upload ceiling. The real limit is a setting
	// (security.max_upload_bytes, doc/350 §3): a hard-coded 25 MiB both refused
	// files the engine handles and disagreed with the body limit in front of it.
	defaultDocumentUploadBytes = 25 << 20
	// multipartOverheadBytes is the framing allowance added to the upload ceiling
	// when computing the request-body limit: boundary lines, part headers and the
	// small form fields are not part of the file, but they are part of the body.
	multipartOverheadBytes = 8 << 20
)

// documentUpload is a document's bytes as the upload path receives them. It has
// two shapes because the two callers are genuinely different: a connector
// snapshot item is already in memory, and an HTTP upload is a 100 MiB file that
// must be hashed and forwarded without ever being copied into the heap whole.
type documentUpload struct {
	content []byte
	path    string
	size    int64
}

func uploadFromBytes(content []byte) documentUpload {
	return documentUpload{content: content, size: int64(len(content))}
}

func uploadFromFile(path string, size int64) documentUpload {
	return documentUpload{path: path, size: size}
}

// sha256Hex is the revision identity, so it must be computed over exactly the
// bytes that will be sent. For the file form that means reading the file once,
// not trusting the size the client claimed.
func (u documentUpload) sha256Hex() (string, error) {
	if u.path == "" {
		return incrementalSHA256Hex(u.content), nil
	}
	file, err := os.Open(u.path)
	if err != nil {
		return "", httperr.Internal("read uploaded document failed")
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", httperr.Internal("read uploaded document failed")
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// enginePayload hands the provider a reader plus an exact size, and returns the
// closer the caller must release. The bytes form keeps the old in-memory path.
//
// Both forms name the creation status: this function is only reached by the
// staging write path, and a staged revision has no business being *described* as
// served before a release names it (doc/306 §8.2). The flag is document-level: this
// engine's retrieval filters chunk availability (`available_int`), which a parse
// writes as available and a status switch flips — so the born-disabled document is
// not what hides the staged chunks (that is the active-version filter plus the
// disable publish performs on the superseded document). What it does buy is that the
// document API stops reporting a revision as enabled while nobody has released it,
// and that publish has to actually switch it on before the ledger may say `active`.
func (u documentUpload) enginePayload(name string) (*ragflow.DocumentUpload, func(), error) {
	if u.path == "" {
		return &ragflow.DocumentUpload{
			Name: name, Content: u.content, Size: int64(len(u.content)),
			Status: ragflow.DocumentStatusDisabled,
		}, func() {}, nil
	}
	file, err := os.Open(u.path)
	if err != nil {
		return nil, nil, httperr.Internal("read uploaded document failed")
	}
	return &ragflow.DocumentUpload{
		Name: name, Reader: file, Size: u.size,
		Status: ragflow.DocumentStatusDisabled,
	}, func() { _ = file.Close() }, nil
}

// enableStagedDocument turns a verified staged revision on. It is the engine half
// of `启用新 → CAS active` (doc/306 §8.5 step 3) for the incremental path, and it
// runs *before* the ledger claims the revision is active: the order is the whole
// point, because the ledger row is what retrieval filtering and the operator queue
// read. Code 50331 is the same code publication_engine.go uses for the same
// failure ("enabling the target document failed"); one sentence per code, two
// callers that both mean "the engine would not turn it on".
func (s *Service) enableStagedDocument(ctx context.Context, dataset *model.DatasetLink, documentID string) error {
	if err := s.RAGFlow.SetDocumentsStatus(ctx, dataset.RAGFlowDatasetID, []string{documentID}, true); err != nil {
		return httperr.New(502, 50331, "enabling the staged document failed")
	}
	return nil
}

// IncrementalSourceEvent is a normalized connector batch item. An empty
// batch is a valid snapshot and therefore marks all active rows removed.
type IncrementalSourceEvent struct {
	// Operation is one of upsert (aliases added/changed), removed, move, acl_update.
	Operation string `json:"operation"`
	// SourceKey is this event's identity for the document it is about: the new key for
	// upsert and for a move's destination side.
	SourceKey string `json:"source_key"`
	// PreviousSourceKey is the key the document had before a `move`. A move without it
	// cannot be applied: our ledger identity *is* the source key, so "it moved" is only
	// meaningful with both ends named (doc/306 §5.2: delete(old)+upsert(new) is the
	// default, and the only semantics available when identity is the key).
	PreviousSourceKey string `json:"previous_source_key,omitempty"`
	// ACL is the normalized principal snapshot an `acl_update` carries. It is not a
	// document: an ACL change never creates a content revision (doc/306 §5.2, and
	// model.ChangeStreamOf keeps the two streams apart).
	ACL     []string `json:"acl,omitempty"`
	Name    string   `json:"name"`
	Content []byte   `json:"content"`
}

// IncrementalSourceBatch reports connector scan outcomes without second-guessing
// RAGFlow's parser. Removals never delete immediately: they enter the ledger's
// observation period and require the existing document approval path.
type IncrementalSourceBatch struct {
	Added     int `json:"added"`
	Unchanged int `json:"unchanged"`
	Changed   int `json:"changed"`
	// Moved counts applied moves. A move is one observed change even though it is
	// applied as two ledger transitions (delete(old)+upsert(new)), so it is counted
	// here and *not* as one Removed plus one Added: the operator's question is "how many
	// objects moved", and double-counting would answer 2 for one object.
	Moved   int `json:"moved"`
	Removed int `json:"removed"`
	// ACLUpdated counts permission observations that were projected onto the
	// engine documents serving the source key. It is separate from `Changed` on
	// purpose: an ACL update never creates a content revision, so counting it as a
	// change would tell the caller knowledge was re-parsed when nothing was.
	ACLUpdated       int                       `json:"acl_updated"`
	ReadyForApproval int                       `json:"ready_for_approval"`
	Failures         []IncrementalBatchFailure `json:"failures"`
}

type IncrementalBatchFailure struct {
	SourceKey string `json:"source_key"`
	Error     string `json:"error"`
}

// uploadDocumentPrelude resolves the dataset and its parse policy. It is
// deliberately *not* a helper function: the OpenAPI contract generator collects
// the error codes a handler can produce by following calls two levels down, and
// a service entry point → helper → upload is three. That third level is where
// 40298/40299/50201/50211/50212/50297/50298 live, so hiding the prelude inside a
// helper silently removed them from the published contract for
// POST /api/v1/datasets/{id}/documents (observed: the 11 declared codes fell to
// 5). Two short callers are cheaper than a document that stops describing its
// own endpoint.
//
// UploadDocumentWithSourceKey applies the incremental identity first, then uses
// the normal preflight/parse path. An explicit source_key is preferred for
// connectors; uploads without one retain a workspace/uploader/name identity.
func (s *Service) UploadDocumentWithSourceKey(ctx context.Context, tenantID, datasetID, uploaderID, name, sourceKey string, content []byte) (*DocumentSummary, error) {
	return s.UploadDocumentWithMappedSourceKey(ctx, tenantID, datasetID, uploaderID, name, sourceKey, "", content)
}

// UploadDocumentWithMappedSourceKey is the same identity with the mapping tag the
// content was rendered for (doc/409 T09).
//
// It is a separate entry point rather than a parameter on every caller because only
// a structured connector has a mapping: a hand upload or an event replay renders
// nothing, and threading an empty string through eight call sites would invite one
// of them to pass the wrong value. The tag joins the revision identity inside
// `incrementalRevisionMatches`, which is the single place that answers "is this the
// same revision" — so a mapping edit and a policy edit cannot disagree about it.
func (s *Service) UploadDocumentWithMappedSourceKey(ctx context.Context, tenantID, datasetID, uploaderID, name, sourceKey, mappingTag string, content []byte) (*DocumentSummary, error) {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if err := s.prepareDatasetParseReadiness(ctx, d); err != nil {
		return nil, err
	}
	config, err := s.RAGFlow.GetDatasetConfig(ctx, d.RAGFlowDatasetID)
	if err != nil {
		return nil, httperr.New(502, 50296, "read dataset parse policy failed")
	}
	return s.uploadDocumentWithDatasetConfig(ctx, tenantID, uploaderID, name, sourceKey, mappingTag, uploadFromBytes(content), d, config)
}

// UploadDocumentFromFile is the same incremental identity applied to a document
// that is already on disk, which is how the HTTP endpoint sends a large file
// without materialising it. The ledger, the parse task and the rollback rules
// live in uploadDocumentWithDatasetConfig, so the two entry points cannot drift —
// only the prelude is repeated, and for the reason stated above.
func (s *Service) UploadDocumentFromFile(ctx context.Context, tenantID, datasetID, uploaderID, name, sourceKey, path string, size int64) (*DocumentSummary, error) {
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if err := s.prepareDatasetParseReadiness(ctx, d); err != nil {
		return nil, err
	}
	config, err := s.RAGFlow.GetDatasetConfig(ctx, d.RAGFlowDatasetID)
	if err != nil {
		return nil, httperr.New(502, 50296, "read dataset parse policy failed")
	}
	return s.uploadDocumentWithDatasetConfig(ctx, tenantID, uploaderID, name, sourceKey, "", uploadFromFile(path, size), d, config)
}

func (s *Service) uploadDocumentWithDatasetConfig(
	ctx context.Context, tenantID, uploaderID, name, sourceKey, mappingTag string, upload documentUpload,
	d *model.DatasetLink, config *ragflow.DatasetConfig,
) (*DocumentSummary, error) {
	if err := s.validateDocumentUpload(name, upload.size); err != nil {
		return nil, err
	}
	contentHash, err := upload.sha256Hex()
	if err != nil {
		return nil, err
	}
	// doc/376: keep the bytes before anything decides whether this upload is a new
	// revision. Content-addressed and idempotent, so re-uploading an unchanged document
	// repairs a copy that a purge or a lost volume removed — the writer answers "do I
	// have these bytes", not "did the revision change". A failure is logged and does not
	// refuse the upload: the snapshot is evidence for a later investigation, and a full
	// disk must not stop ingestion. The read side reports `not_recorded` for the revision,
	// which is the honest sentence for both this case and a pre-release row.
	if _, snapshotErr := s.saveDocumentSnapshot(tenantID, contentHash, upload); snapshotErr != nil {
		logger.Warn("failed to keep a content snapshot for an uploaded document",
			"dataset_id", d.ID, "source_key", sourceKey, "content_hash", contentHash, "error", snapshotErr)
	}
	// doc/381: for a tabular source, the row plane is read here for the same reason —
	// this is the only moment the bytes exist (the revision row is created later by the
	// engine's parse). A failure is logged, not fatal: the gate then reports
	// `structured_integrity` as skipped with the reason, instead of the whole upload
	// failing because a CSV had a quoting error or the disk was full.
	if rowErr := s.saveDocumentRowSnapshot(ctx, tenantID, name, contentHash, upload); rowErr != nil {
		logger.Warn("failed to keep a row snapshot for an uploaded document",
			"dataset_id", d.ID, "source_key", sourceKey, "content_hash", contentHash, "error", rowErr)
	}
	policyHash := parsePolicyHash(config)
	sourceKey, err = normalizeIncrementalSourceKey(sourceKey, uploaderID, name)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	ledger, err := s.Store.GetIncrementalLedger(ctx, tenantID, d.ID, sourceKey)
	if err != nil {
		return nil, err
	}
	if ledger != nil && ledger.State == model.IncrementalStateParsing {
		return nil, httperr.New(409, 40298, "incremental source already has an active parse")
	}
	if ledger != nil && ledger.State == model.IncrementalStateNeedsReview &&
		incrementalRevisionMatches(ledger, name, contentHash, policyHash, config.EmbeddingModel, mappingTag) {
		return nil, httperr.New(409, 40298, "incremental source requires review before retry")
	}
	if ledger != nil && isUnchangedRevision(ledger, name, contentHash, policyHash, config.EmbeddingModel, mappingTag) {
		docs, err := s.RAGFlow.ListDocuments(ctx, d.RAGFlowDatasetID)
		if err != nil {
			return nil, httperr.New(502, 50202, "ragflow list documents failed")
		}
		for _, doc := range docs {
			if doc.ID != ledger.RAGFlowDocumentID {
				continue
			}
			ledger.LastSeenAt = &now
			if err := s.Store.UpdateIncrementalLedger(ctx, ledger); err != nil {
				return nil, err
			}
			s.recordIncrementalAudit(ctx, tenantID, uploaderID, "dataset.document.incremental.unchanged", d.ID, sourceKey, ledger.Revision)
			summary := summaryFromRAGDoc(doc)
			summary.ParseTaskID = ledger.ParseTaskID
			return &summary, nil
		}
	}
	revision := int64(1)
	previousDocumentID := ""
	if ledger != nil {
		revision = ledger.Revision + 1
		if revision < 1 {
			// The newest row of this source is a pre-ledger one (`legacy`, negative
			// revisions — incremental_legacy.go). Counting up from it would write
			// revision 0, or a revision an archived adoption already holds; the source's
			// own revisions start at 1, and if none is left the first one is free again.
			revision = 1
		}
		previousDocumentID = ledger.RAGFlowDocumentID
	}
	payload, release, err := upload.enginePayload(name)
	if err != nil {
		return nil, err
	}
	doc, err := s.RAGFlow.CreateDocument(ctx, d.RAGFlowDatasetID, payload)
	release()
	if err != nil {
		return nil, httperr.New(502, 50201, "ragflow upload document failed")
	}
	ownership := &model.DocumentOwnershipLink{
		ID: id.New(), TenantID: tenantID, DatasetID: d.ID,
		DocumentID: doc.ID, UploaderID: uploaderID,
	}
	if err := s.Store.CreateDocumentOwnership(ctx, ownership); err != nil {
		s.rollbackExternalDocument(ctx, d.RAGFlowDatasetID, doc.ID, "ownership persistence failure")
		return nil, err
	}

	ledger = &model.IncrementalLedger{
		ID: id.New(), TenantID: tenantID, DatasetID: d.ID, SourceKey: sourceKey,
		Revision: revision, Name: name, ContentSHA256: contentHash,
		ParserPolicyHash: policyHash, EmbeddingRef: config.EmbeddingModel,
		MappingTag:        mappingTag,
		RAGFlowDocumentID: doc.ID, PreviousDocumentID: previousDocumentID,
		State: model.IncrementalStateParsing, LastSeenAt: &now,
	}
	if err := s.Store.CreateIncrementalLedger(ctx, ledger); err != nil {
		s.rollbackExternalDocument(ctx, d.RAGFlowDatasetID, doc.ID, "ledger persistence failure")
		if deleteErr := s.Store.DeleteDocumentOwnership(ctx, tenantID, d.ID, []string{doc.ID}); deleteErr != nil {
			logger.Warn("failed to roll back document ownership after ledger persistence failure",
				"dataset_id", d.ID, "document_id", doc.ID, "error", deleteErr)
		}
		return nil, err
	}
	task := &model.Task{
		ID: id.New(), TenantID: tenantID, DatasetID: d.ID, DocID: doc.ID, DocName: doc.Name,
		TaskType: model.TaskTypeParse, Status: model.TaskStatusQueued,
	}
	if err := s.CreateTask(ctx, task); err != nil {
		ledger.State = model.IncrementalStateFailed
		ledger.FailureReason = "parse task projection unavailable"
		if updateErr := s.Store.UpdateIncrementalLedger(ctx, ledger); updateErr != nil {
			logger.Warn("failed to persist parse projection failure", "source_key", sourceKey, "error", updateErr)
		}
		s.rollbackExternalDocument(ctx, d.RAGFlowDatasetID, doc.ID, "parse task projection failure")
		if deleteErr := s.Store.DeleteDocumentOwnership(ctx, tenantID, d.ID, []string{doc.ID}); deleteErr != nil {
			logger.Warn("failed to roll back document ownership after parse projection failure",
				"dataset_id", d.ID, "document_id", doc.ID, "error", deleteErr)
		}
		return nil, httperr.New(502, 50212, "parse task projection failed")
	}
	ledger.ParseTaskID = task.ID
	if err := s.Store.UpdateIncrementalLedger(ctx, ledger); err != nil {
		logger.Warn("failed to link incremental parse task", "source_key", sourceKey, "error", err)
	}
	if err := s.RAGFlow.ParseDocuments(ctx, d.RAGFlowDatasetID, []string{doc.ID}); err != nil {
		ledger.State = model.IncrementalStateFailed
		ledger.FailureReason = err.Error()
		if updateErr := s.Store.UpdateIncrementalLedger(ctx, ledger); updateErr != nil {
			logger.Warn("failed to persist incremental parse failure", "source_key", sourceKey, "error", updateErr)
		}
		task.Status = model.TaskStatusFailed
		task.Detail = err.Error()
		if updateErr := s.Store.UpdateTask(ctx, task); updateErr != nil {
			logger.Warn("failed to persist parse acceptance failure", "task_id", task.ID, "error", updateErr)
		}
		s.rollbackExternalDocument(ctx, d.RAGFlowDatasetID, doc.ID, "auto-parse failure")
		if deleteErr := s.Store.DeleteDocumentOwnership(ctx, tenantID, d.ID, []string{doc.ID}); deleteErr != nil {
			logger.Warn("failed to roll back document ownership after auto-parse failure",
				"dataset_id", d.ID, "document_id", doc.ID, "error", deleteErr)
		}
		return nil, httperr.New(502, 50211, "ragflow auto-parse document failed")
	}
	if err := s.CreateTask(ctx, &model.Task{
		TenantID: tenantID, DatasetID: d.ID, DocID: doc.ID, DocName: doc.Name,
		TaskType: model.TaskTypeUpload, Status: model.TaskStatusDone,
	}); err != nil {
		logger.Warn("failed to create upload task projection", "document_id", doc.ID, "error", err)
	}
	// doc/419 row 26: the revision the ledger just recorded also becomes a governance
	// revision, so the timeline, `supersede`/`restore` and `rollback` have something to
	// address. A failure is logged rather than returned: the ledger is what the ingestion
	// *is*, and it is already durable at this point, while the revision row is its
	// governance projection — refusing the upload would turn one missing history row into
	// a lost document. The next revision still registers, and `CreateDocumentVersion`
	// dedupes by (logical document, content hash), so a retry cannot double-write.
	// doc/419 row 8: the configuration and the mapping tag are handed over with the bytes
	// because this is the only frame where they are the facts of *this* revision — a
	// re-read at registration time could see a dataset somebody edited in between.
	if err := s.registerIngestedDocumentVersion(ctx, ingestedRevision{
		TenantID: tenantID, DatasetID: d.ID, SourceKey: sourceKey, Name: name,
		EngineDocumentID: doc.ID, ContentHash: contentHash,
		UploaderID: uploaderID, Revision: revision,
		EngineConfig: config, MappingTag: mappingTag, ParserPolicyHash: policyHash,
	}); err != nil {
		logger.Warn("failed to register a governance revision for an ingested document",
			"dataset_id", d.ID, "source_key", sourceKey, "ragflow_document_id", doc.ID, "error", err)
	}
	s.recordIncrementalAudit(ctx, tenantID, uploaderID, "dataset.document.incremental.changed", d.ID, sourceKey, revision)
	s.invalidateDatasets()
	summary := summaryFromRAGDoc(*doc)
	summary.ParseTaskID = task.ID
	return &summary, nil
}

// IncrementalBatchOptions carries the two facts a batch states about itself.
//
// `Snapshot` claims the event list is the whole source, which is what lets absence
// mean removal. `MassRemovalApproved` claims a human has looked at a removal large
// enough to be suspicious. They are separate fields because the claims are
// independent: a complete snapshot can still be the wrong listing (an empty or
// half-permissioned directory), and that case is the one the guard exists for —
// doc/306 §8.6's "扫描中断、权限不足、分页截断一律零删除".
//
// It is a struct rather than two more booleans on the signature so a caller cannot
// answer the second question by accident while thinking about the first.
type IncrementalBatchOptions struct {
	Snapshot bool `json:"snapshot"`
	// MassRemovalApproved is the second confirmation for a batch that would retire
	// more than the guard allows. Without it the batch is refused before anything is
	// written, so "refused" and "no deletions" mean the same thing.
	MassRemovalApproved bool `json:"mass_removal_approved"`
}

// The bulk-removal guard (doc/306 §8.6): a single observation that would retire
// more than 20% of the live sources, or more than 100 of them, needs an explicit
// second confirmation. Both halves are needed — 20% of a ten-document dataset is
// two documents, which is a big deal there and noise in a dataset of ten thousand,
// while 100 removals out of ten thousand is routine but out of 120 is not.
const (
	incrementalMassRemovalPercent = 20
	incrementalMassRemovalFloor   = 100
)

// guardIncrementalMassRemoval is the whole rule, as a pure function of two counts,
// so the batch endpoint and the connector scan cannot drift into two thresholds.
// The caller counts what it is about to retire and how many sources are live *now*,
// before it writes anything.
func guardIncrementalMassRemoval(candidates, live int, approved bool) error {
	if approved || candidates <= 0 {
		return nil
	}
	threshold := live * incrementalMassRemovalPercent / 100
	if threshold < 1 {
		// A dataset with one or four live sources would otherwise refuse any removal at
		// all (`0` threshold), turning the guard into a ban on the ordinary case of a
		// small dataset losing its only document.
		threshold = 1
	}
	if candidates <= threshold && candidates <= incrementalMassRemovalFloor {
		return nil
	}
	return httperr.New(409, httperr.CodeIncrementalMassRemovalApproval, fmt.Sprintf(
		"refusing to remove %d of %d live sources without confirmation; repeat the batch with mass_removal_approved",
		candidates, live))
}

// guardIncrementalBatchRemoval counts what *this* batch would retire and hands the
// two numbers to the rule above. Counting happens from the raw events rather than
// from the loop's progress on purpose: the guard has to refuse **before** the first
// upload is written, otherwise "refused" would leave a half-applied batch behind
// and the operator could not tell what is true.
//
// Only keys that are live in the ledger today count. A removal event for a key that
// was never uploaded retires nothing, and counting it would make a connector that
// replays its whole history look like a mass deletion.
func (s *Service) guardIncrementalBatchRemoval(
	ctx context.Context, tenantID, datasetID string, events []IncrementalSourceEvent, opts IncrementalBatchOptions,
) error {
	rows, err := s.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	live := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if row.State == model.IncrementalStateActive || row.State == model.IncrementalStateNeedsReview {
			live[row.SourceKey] = struct{}{}
		}
	}
	claimed := make(map[string]struct{}, len(events))
	removal := make(map[string]struct{}, len(events))
	for _, event := range events {
		operation := strings.ToLower(strings.TrimSpace(event.Operation))
		if operation == "" {
			operation = "upsert"
		}
		sourceKey := strings.TrimSpace(event.SourceKey)
		if sourceKey != "" {
			claimed[sourceKey] = struct{}{}
		}
		switch operation {
		case "move":
			previousKey := strings.TrimSpace(event.PreviousSourceKey)
			if previousKey != "" {
				claimed[previousKey] = struct{}{}
				removal[previousKey] = struct{}{}
			}
		case "removed":
			if sourceKey != "" {
				removal[sourceKey] = struct{}{}
			}
		}
	}
	if opts.Snapshot {
		for sourceKey := range live {
			if _, stated := claimed[sourceKey]; !stated {
				removal[sourceKey] = struct{}{}
			}
		}
	}
	candidates := 0
	for sourceKey := range removal {
		if _, stillLive := live[sourceKey]; stillLive {
			candidates++
		}
	}
	return guardIncrementalMassRemoval(candidates, len(live), opts.MassRemovalApproved)
}

// ApplyIncrementalSourceBatch applies a bounded connector batch. Absence
// tombstones are destructive enough to require an explicit full snapshot, and a
// snapshot that would retire a large part of the dataset needs a second
// confirmation. Existing approvals remain the only path that deletes a RAGFlow
// document.
func (s *Service) ApplyIncrementalSourceBatch(
	ctx context.Context, tenantID, datasetID, userID string, events []IncrementalSourceEvent, opts IncrementalBatchOptions,
) (*IncrementalSourceBatch, error) {
	if len(events) > incrementalBatchLimit {
		return nil, httperr.BadRequest(40297, fmt.Sprintf("incremental batch exceeds %d events", incrementalBatchLimit))
	}
	result := &IncrementalSourceBatch{Failures: []IncrementalBatchFailure{}}
	seen := make(map[string]struct{}, len(events))
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if err := s.guardIncrementalBatchRemoval(ctx, tenantID, datasetID, events, opts); err != nil {
		return nil, err
	}
	if err := s.prepareDatasetParseReadiness(ctx, d); err != nil {
		return nil, err
	}
	config, err := s.RAGFlow.GetDatasetConfig(ctx, d.RAGFlowDatasetID)
	if err != nil {
		return nil, httperr.New(502, 50296, "read dataset parse policy failed")
	}
	for _, event := range events {
		operation := strings.ToLower(strings.TrimSpace(event.Operation))
		if operation == "" {
			operation = "upsert"
		}
		sourceKey := strings.TrimSpace(event.SourceKey)
		switch operation {
		case "upsert", "added", "changed":
			seen[sourceKey] = struct{}{}
			if sourceKey == "" || strings.TrimSpace(event.Name) == "" {
				result.Failures = append(result.Failures, IncrementalBatchFailure{
					SourceKey: sourceKey, Error: "source_key and name are required",
				})
				continue
			}
			action, err := s.classifyIncrementalEventWithConfig(ctx, tenantID, datasetID, sourceKey, event.Name, "", event.Content, config)
			if err != nil {
				result.Failures = append(result.Failures, IncrementalBatchFailure{SourceKey: sourceKey, Error: err.Error()})
				continue
			}
			if action == "changed" {
				// doc/306 §0.5's revert rule, applied here as well as in the connector
				// scan: when the newest ledger row is a failed attempt, the newest
				// *active* revision is still what readers get, so an observation equal to
				// it changes nothing. Without this the batch API would re-upload A and
				// report `changed` for A, which is how a failed B keeps costing uploads
				// long after the source went back to A.
				active, aerr := s.Store.FindActiveIncrementalLedger(ctx, tenantID, datasetID, sourceKey)
				if aerr != nil {
					result.Failures = append(result.Failures, IncrementalBatchFailure{SourceKey: sourceKey, Error: aerr.Error()})
					continue
				}
				if observationMatchesActiveRevision(active, event.Name, event.Content, config, "") {
					result.Unchanged++
					continue
				}
			}
			if _, err := s.uploadDocumentWithDatasetConfig(ctx, tenantID, userID, event.Name, sourceKey, "", uploadFromBytes(event.Content), d, config); err != nil {
				result.Failures = append(result.Failures, IncrementalBatchFailure{SourceKey: sourceKey, Error: err.Error()})
				continue
			}
			switch action {
			case "added":
				result.Added++
			case "unchanged":
				result.Unchanged++
			default:
				result.Changed++
			}
		case "move":
			// doc/306 §5.2: a move is delete(old)+upsert(new). Both keys count as seen
			// so a snapshot pass does not tombstone the destination it just received
			// (and does not tombstone the source twice).
			previousKey := strings.TrimSpace(event.PreviousSourceKey)
			seen[sourceKey] = struct{}{}
			if previousKey != "" {
				seen[previousKey] = struct{}{}
			}
			switch {
			case sourceKey == "" || previousKey == "" || strings.TrimSpace(event.Name) == "":
				result.Failures = append(result.Failures, IncrementalBatchFailure{
					SourceKey: sourceKey, Error: "move requires source_key (new), previous_source_key (old) and name",
				})
				continue
			case previousKey == sourceKey:
				// The source said "moved" but named one key twice. That is a payload bug,
				// not an upsert: refusing it keeps the caller from believing a rename
				// happened while the ledger holds a single key.
				result.Failures = append(result.Failures, IncrementalBatchFailure{
					SourceKey: sourceKey, Error: "move needs two different source keys",
				})
				continue
			}
			if _, err := s.TombstoneIncrementalSource(ctx, tenantID, datasetID, previousKey, "connector move event to "+sourceKey); err != nil {
				result.Failures = append(result.Failures, IncrementalBatchFailure{SourceKey: previousKey, Error: err.Error()})
				continue
			}
			if _, err := s.uploadDocumentWithDatasetConfig(ctx, tenantID, userID, event.Name, sourceKey, "", uploadFromBytes(event.Content), d, config); err != nil {
				// The old key is already tombstoned; reporting the destination failure is
				// the truth an operator needs, and re-sending the same move is safe
				// (tombstoning a tombstone is a no-op).
				result.Failures = append(result.Failures, IncrementalBatchFailure{SourceKey: sourceKey, Error: err.Error()})
				continue
			}
			result.Moved++
		case "acl_update":
			// doc/306 §11.8 (P1b): the fast channel is live. The projection is written
			// first, so a retrieval that starts while this call is returning is already
			// narrowed; the change event is recorded afterwards so the delivery is
			// tracked by the same queue as every other observation. No content revision
			// is created — an ACL change is not new knowledge (doc/306 §5.2).
			seen[sourceKey] = struct{}{}
			if sourceKey == "" || len(event.ACL) == 0 {
				result.Failures = append(result.Failures, IncrementalBatchFailure{
					SourceKey: sourceKey, Error: "acl_update requires source_key and acl principals",
				})
				continue
			}
			if _, err := s.ApplySourceACLUpdate(ctx, tenantID, userID, datasetID, sourceKey, event.ACL); err != nil {
				result.Failures = append(result.Failures, IncrementalBatchFailure{SourceKey: sourceKey, Error: err.Error()})
				continue
			}
			result.ACLUpdated++
		case "removed":
			seen[sourceKey] = struct{}{}
			if sourceKey == "" {
				result.Failures = append(result.Failures, IncrementalBatchFailure{Error: "source_key is required"})
				continue
			}
			if _, err := s.TombstoneIncrementalSource(ctx, tenantID, datasetID, sourceKey, "connector removed event"); err != nil {
				result.Failures = append(result.Failures, IncrementalBatchFailure{SourceKey: sourceKey, Error: err.Error()})
				continue
			}
			result.Removed++
		default:
			result.Failures = append(result.Failures, IncrementalBatchFailure{
				SourceKey: sourceKey, Error: fmt.Sprintf("unsupported operation %q", operation),
			})
		}
	}

	now := time.Now().UTC()
	if opts.Snapshot {
		rows, err := s.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if _, exists := seen[row.SourceKey]; exists {
				continue
			}
			if row.State != model.IncrementalStateActive && row.State != model.IncrementalStateNeedsReview {
				continue
			}
			if _, err := s.TombstoneIncrementalSource(ctx, tenantID, datasetID, row.SourceKey, "source absent from scan snapshot"); err != nil {
				result.Failures = append(result.Failures, IncrementalBatchFailure{SourceKey: row.SourceKey, Error: err.Error()})
				continue
			}
			result.Removed++
		}
	}
	rows, err := s.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.State == model.IncrementalStateTombstone && row.PurgeAfterAt != nil && !row.PurgeAfterAt.After(now) {
			result.ReadyForApproval++
		}
	}
	s.recordIncrementalAudit(ctx, tenantID, userID, "dataset.incremental.scan", datasetID, "", 0)
	return result, nil
}

// TombstoneIncrementalSource never removes knowledge immediately. It disables
// the engine document so removed knowledge stops participating in retrieval,
// records the observation deadline, and leaves physical deletion to approval.
//
// It also retires the revision that engine document belongs to. Without that the
// three readers of "is this document online" give three answers: the ledger says
// the source is gone, the engine document is disabled, and `rgx_document_version`
// still says `active` — so the status projection says *published* about a document
// whose chunks retrieval will never return, and the only restore path (`superseded
// → active`) cannot be reached because the revision is not superseded. Retiring it
// is what makes "removed" one fact instead of a disagreement.
//
// A revision that is not `active` needs no retirement and is left alone: a draft
// that was never published, or a `failed` one, is already offline, and rewriting it
// would claim a transition that never happened.
//
// It returns the row it tombstoned (nil when there was nothing to do) because the
// caller that queues a `delete` change event needs the revision that row keeps: the
// event must be able to name the revision whose retirement it announces, or its
// publication can only be checked against "this source key is tombstoned somehow"
// (model.ChangeEvent.LedgerRevision).
func (s *Service) TombstoneIncrementalSource(ctx context.Context, tenantID, datasetID, sourceKey, reason string) (*model.IncrementalLedger, error) {
	ledger, err := s.Store.GetIncrementalLedger(ctx, tenantID, datasetID, sourceKey)
	if err != nil {
		return nil, err
	}
	if ledger == nil || ledger.State == model.IncrementalStateTombstone {
		return nil, nil
	}
	if s.RAGFlow.Name() != "mock" {
		dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
		if err != nil {
			return nil, err
		}
		if err := s.RAGFlow.SetDocumentsStatus(ctx, dataset.RAGFlowDatasetID, []string{ledger.RAGFlowDocumentID}, false); err != nil {
			return nil, httperr.New(502, 50206, "disable removed document failed")
		}
	}
	now := time.Now().UTC()
	retired := s.retireRevisionForEngineDocument(ctx, tenantID, ledger.RAGFlowDocumentID, now)
	purgeAfter := now.Add(model.IncrementalTombstoneObservation)
	ledger.State = model.IncrementalStateTombstone
	ledger.TombstonedAt = &now
	ledger.PurgeAfterAt = &purgeAfter
	ledger.FailureReason = reason
	if err := s.Store.UpdateIncrementalLedger(ctx, ledger); err != nil {
		return nil, err
	}
	s.recordIncrementalAuditWithDetail(ctx, tenantID, "system", "dataset.document.incremental.removed", datasetID, sourceKey, ledger.Revision,
		map[string]interface{}{"revision_retired": retired})
	return ledger, nil
}

// retireRevisionForEngineDocument moves the revision behind one engine document from
// `active` to `superseded`, stamping when it left service. The CAS is what keeps it
// honest: `false` means the row was not active (someone else already moved it, or it
// never was), so there is nothing to record and no earlier write to undo. The ledger
// tombstone does not depend on this outcome — it states that the *source* is gone,
// which is a fact about a different object.
//
// Shared by the tombstone path and the purge path so "this document is no longer
// online" is written once, in one direction.
func (s *Service) retireRevisionForEngineDocument(ctx context.Context, tenantID, ragflowDocumentID string, at time.Time) bool {
	version, err := s.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenantID, ragflowDocumentID)
	if err != nil {
		logger.Warn("failed to look up the revision behind a removed document",
			"ragflow_document_id", ragflowDocumentID, "error", err)
		return false
	}
	if version == nil {
		return false
	}
	// One name for the target status: the CAS writes it and the timestamp write repeats it,
	// and if the two ever disagreed the second write would silently win — which is how a
	// test that mutates either one would still pass while the product moved revisions to
	// the wrong state.
	const retired = model.DocumentVersionSuperseded
	changed, err := s.Store.UpdateDocumentVersionStatus(ctx, tenantID, version.ID, model.DocumentVersionActive, retired)
	if err != nil {
		logger.Warn("failed to retire the revision behind a removed document",
			"document_version_id", version.ID, "error", err)
		return false
	}
	if !changed {
		// The row was not active: someone else already moved it, or it never was. There is
		// nothing to record and no earlier write to undo.
		return false
	}
	version.Status = retired
	version.SupersededAt = &at
	version.UpdatedAt = at
	if err := s.Store.UpdateDocumentVersion(ctx, version); err != nil {
		// The status is already written, so the only thing missing is the timestamp. A
		// missing `superseded_at` produces 163's "source_status missing" path, which
		// fails loudly instead of guessing; retrying the tombstone would be a no-op
		// because the row already is one.
		logger.Warn("failed to stamp superseded_at on a retired revision",
			"document_version_id", version.ID, "error", err)
		return true
	}
	return true
}

// RestoreIncrementalSourceResult reports what a restore switched back on. The two
// halves are separate because they can differ: a retry after a failed re-enable
// publishes nothing (`revision_restored=false`, `published_version=0`) and only
// completes the switch that the previous attempt left half done.
type RestoreIncrementalSourceResult struct {
	Ledger *model.IncrementalLedger `json:"ledger"`
	// RevisionRestored is true only when this call re-published the revision.
	RevisionRestored bool `json:"revision_restored"`
	// PublishedVersion is the revision number this call put back online, or 0 when it
	// only repaired the switch.
	PublishedVersion int64 `json:"published_version"`
}

// RestoreIncrementalSource puts a tombstoned source back online inside its
// observation window, without re-parsing it (doc/306 §8.6).
//
// This is the counterpart of the tombstone, and it needs the same three writes in
// reverse: the revision goes back through the ordinary publish path (so the
// publication gate runs again — a restore is a publication decision, not an
// exception to one), the engine document is re-enabled, and only then does the
// ledger row stop claiming the source is gone.
//
// Why the ledger is written last: it is the projection. Every earlier failure leaves
// a state in which content is live while one projection still says removed, and the
// retry this endpoint accepts repairs exactly that (both revision states are
// handled). The opposite order would leave a row claiming `active` for a revision
// nothing can serve, which is the lie the tombstone refused to write in the first
// place.
func (s *Service) RestoreIncrementalSource(
	ctx context.Context, tenantID, datasetID, userID, sourceKey, reason string,
) (*RestoreIncrementalSourceResult, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 512 {
		return nil, httperr.BadRequest(40090, "reason must contain 1 to 512 characters")
	}
	sourceKey = strings.TrimSpace(sourceKey)
	if sourceKey == "" {
		return nil, httperr.BadRequest(40295, "source_key is required")
	}
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	ledger, err := s.Store.GetIncrementalLedger(ctx, tenantID, d.ID, sourceKey)
	if err != nil {
		return nil, err
	}
	if ledger == nil {
		return nil, httperr.NotFound("incremental source not found")
	}
	now := time.Now().UTC()
	version, err := s.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenantID, ledger.RAGFlowDocumentID)
	if err != nil {
		return nil, err
	}
	// One derivation, two readers: the list endpoint decides whether to offer a button from
	// this same plan (doc/371 §2), so a refused restore and an unoffered button can never
	// disagree about the reason.
	plan := planIncrementalRestore(ledger, version, now)
	if !plan.canRestore() {
		return nil, restoreRefusalError(plan)
	}
	result := &RestoreIncrementalSourceResult{}
	switch plan.action {
	case RestoreActionRepublish:
		published, err := s.RestoreDocumentVersion(ctx, tenantID, userID, plan.version.LogicalDocumentID, SupersedeDocumentVersionInput{
			VersionID: plan.version.ID, Reason: reason,
		})
		if err != nil {
			return nil, err
		}
		result.RevisionRestored = true
		result.PublishedVersion = published.PublishedVersion
	case RestoreActionReenable:
		// A previous attempt published and then failed before switching the engine
		// document or this row back on. The revision is already the live one, so the only
		// question left is whether retrieval can see it.
		if err := s.reEnableEngineDocument(ctx, tenantID, d.ID, ledger.RAGFlowDocumentID); err != nil {
			return nil, err
		}
	}
	ledger.State = model.IncrementalStateActive
	ledger.TombstonedAt = nil
	ledger.PurgeAfterAt = nil
	ledger.FailureReason = ""
	ledger.LastSeenAt = &now
	if err := s.Store.UpdateIncrementalLedger(ctx, ledger); err != nil {
		return nil, err
	}
	s.recordIncrementalAuditWithDetail(ctx, tenantID, userID, "dataset.document.incremental.restored", d.ID, sourceKey, ledger.Revision,
		map[string]interface{}{"reason": reason, "published_version": result.PublishedVersion})
	s.invalidateDatasets()
	result.Ledger = ledger
	return result, nil
}

// reEnableEngineDocument switches one engine document back on. It is skipped for the
// in-memory engine for the same reason the tombstone skips the disable: there is no
// status flag to flip there, and a mock that recorded an enable would let a test
// assert a call that production does not make.
func (s *Service) reEnableEngineDocument(ctx context.Context, tenantID, datasetID, ragflowDocumentID string) error {
	if s.RAGFlow.Name() == "mock" {
		return nil
	}
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	if err := s.RAGFlow.SetDocumentsStatus(ctx, d.RAGFlowDatasetID, []string{ragflowDocumentID}, true); err != nil {
		return httperr.New(502, 50330, "re-enable restored document failed")
	}
	return nil
}

// archiveRevisionForEngineDocument is the retention edge of the deletion closed loop:
// once the engine document is physically gone, the revision row is kept (it is the
// audit record of what used to be online) and moved to `archived`. A revision that is
// still `active` is retired first, because `active → archived` is not an edge the
// revision state machine has: the document did go offline, and the sequence says so.
//
// A revision that is still `draft` goes straight to `archived`: it was never online, so
// there is no retirement to record, and `draft → archived` is an edge the state machine
// does have. Leaving it as a candidate would say a document can still be published after
// the engine lost it — and it is one of the two states that keep a content snapshot alive
// (`purgeDocumentSnapshotIfUnreferenced`), so the file would stay on disk with nobody left
// who may ever read it. `publishing` is deliberately not handled: a publish in flight owns
// that row until it commits or rolls back, and writing it here would race the publisher.
func (s *Service) archiveRevisionForEngineDocument(ctx context.Context, tenantID, ragflowDocumentID string) bool {
	now := time.Now().UTC()
	s.retireRevisionForEngineDocument(ctx, tenantID, ragflowDocumentID, now)
	version, err := s.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenantID, ragflowDocumentID)
	if err != nil {
		logger.Warn("failed to look up the revision of a purged document",
			"ragflow_document_id", ragflowDocumentID, "error", err)
		return false
	}
	if version == nil {
		return false
	}
	if version.Status == model.DocumentVersionDraft {
		changed, err := s.Store.UpdateDocumentVersionStatus(ctx, tenantID, version.ID,
			model.DocumentVersionDraft, model.DocumentVersionArchived)
		if err != nil {
			logger.Warn("failed to archive the candidate of a purged document",
				"document_version_id", version.ID, "error", err)
			return false
		}
		if !changed {
			return false
		}
		version.Status = model.DocumentVersionArchived
		version.UpdatedAt = now
		if err := s.Store.UpdateDocumentVersion(ctx, version); err != nil {
			logger.Warn("failed to stamp the archived candidate",
				"document_version_id", version.ID, "error", err)
		}
		return true
	}
	if version.Status != model.DocumentVersionSuperseded {
		return false
	}
	changed, err := s.Store.UpdateDocumentVersionStatus(ctx, tenantID, version.ID, model.DocumentVersionSuperseded, model.DocumentVersionArchived)
	if err != nil {
		logger.Warn("failed to archive the revision of a purged document",
			"document_version_id", version.ID, "error", err)
		return false
	}
	if !changed {
		return false
	}
	version.Status = model.DocumentVersionArchived
	version.UpdatedAt = now
	if err := s.Store.UpdateDocumentVersion(ctx, version); err != nil {
		logger.Warn("failed to stamp the archived revision",
			"document_version_id", version.ID, "error", err)
	}
	return true
}

// syncIncrementalLedgerForDataset converges the ledger of one dataset and returns
// the rows it just wrote. The rows are the return value because the projection of
// the operator queue reads them (doc/369 §3): a second read would answer with the
// previous scan's verdict whenever a scan writes in between, and the whole point
// of the convergence was to read one verdict once.
func (s *Service) syncIncrementalLedgerForDataset(ctx context.Context, tenantID string, dataset *model.DatasetLink, documents []ragflow.Document) ([]model.IncrementalLedger, error) {
	rows, err := s.Store.ListIncrementalLedger(ctx, tenantID, dataset.ID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	isMock := s.RAGFlow.Name() == "mock"
	var config *ragflow.DatasetConfig
	if !isMock {
		if err := s.prepareDatasetParseReadiness(ctx, dataset); err != nil {
			return nil, err
		}
		config, err = s.RAGFlow.GetDatasetConfig(ctx, dataset.RAGFlowDatasetID)
		if err != nil {
			return nil, httperr.New(502, 50296, "read dataset parse policy failed")
		}
	}
	docByID := make(map[string]ragflow.Document, len(documents))
	for _, document := range documents {
		docByID[document.ID] = document
	}
	// Identity first, projection second: everything below reads the ledger, and a
	// document whose source key has no mapping cannot be described by the status page
	// or routed by a restore. This is the producer doc/358 §187 recorded as missing.
	s.registerIncrementalIdentities(ctx, tenantID, dataset, rows)
	// One group per source key, built once: the settle of a source is a question about
	// its *siblings*, and a per-row scan of the whole ledger would make the sweep
	// quadratic in the number of revisions a dataset has accumulated.
	bySourceKey := make(map[string][]*model.IncrementalLedger, len(rows))
	// ledgerRowPointers is the same rows as one slice: the name reconcile needs the whole
	// dataset, not one source, because the canonical name is decided dataset-wide
	// (incremental_names.go#datasetNameSpace).
	ledgerRowPointers := make([]*model.IncrementalLedger, 0, len(rows))
	for index := range rows {
		row := &rows[index]
		ledgerRowPointers = append(ledgerRowPointers, row)
		bySourceKey[row.SourceKey] = append(bySourceKey[row.SourceKey], row)
	}
	// D2-a: the debt sweep asks the release table which engine documents are retired
	// (incremental_governed.go). One read for the scan; an unreadable table makes the
	// sweep stop rather than settle blind, but it must not cost the dataset its
	// projection — so the error is reported and the rest of the scan continues.
	governed, governedErr := s.loadGovernedReleases(ctx, tenantID, rows)
	var failures []error
	var nameReconciles []*model.IncrementalLedger
	if governedErr != nil {
		failures = append(failures, fmt.Errorf("read governed revisions for the settle: %w", governedErr))
	}
	for index := range rows {
		row := &rows[index]
		if row.State == model.IncrementalStateReplaced || row.State == model.IncrementalStateTombstone {
			continue
		}
		document, exists := docByID[row.RAGFlowDocumentID]
		status, _, detail := mapRAGFlowDocument(document)
		if !exists {
			row.State = model.IncrementalStateFailed
			row.FailureReason = "engine document no longer exists"
		} else if status == model.TaskStatusDone {
			if isMock || (document.ChunkCount > 0 && document.TokenCount > 0) {
				if !isMock {
					if row.EmbeddingRef != config.EmbeddingModel {
						row.State = model.IncrementalStateNeedsReview
						row.FailureReason = "embedding reference changed after parse"
					} else if document.Enabled != "1" {
						// doc/306 §8.2: a staged revision is *created* disabled, so a disabled
						// document is the expected state here, not a defect. The enable is the
						// first half of §8.5's step 3 (启用新 → CAS active): it only runs for a
						// row still in `parsing`, i.e. the scan that is about to publish it.
						//
						// A row that is already `active` and is disabled is a different fact
						// with the same symptom: someone turned it off (quarantine, parser
						// quality, an empty parse). Re-enabling it here would let the scanner
						// undo a human decision, so that case keeps its review.
						if row.State == model.IncrementalStateParsing {
							if enableErr := s.enableStagedDocument(ctx, dataset, document.ID); enableErr != nil {
								// The row stays in `parsing` (the CAS below is guarded by
								// `document.Enabled`), so the next scan asks again instead of
								// publishing a revision the engine will not serve.
								row.FailureReason = enableErr.Error()
								failures = append(failures, enableErr)
							} else {
								document.Enabled = "1"
							}
						} else {
							row.State = model.IncrementalStateNeedsReview
							row.FailureReason = "verified document is disabled"
						}
					} else if err := s.verifyIncrementalChunkSample(ctx, dataset, &document); err != nil {
						row.State = model.IncrementalStateNeedsReview
						row.FailureReason = err.Error()
					}
				}
				if (row.State == model.IncrementalStateParsing || row.State == model.IncrementalStateNeedsReview) &&
					(isMock || document.Enabled == "1") {
					// A needs_review row can be caused by a transient provider
					// verification failure (for example a version-specific
					// chunk envelope). Once every objective check passes again,
					// converge it instead of leaving the source permanently
					// blocked. Embedding/disabled/empty-chunk reviews fail the
					// checks above and therefore stay in needs_review.
					now := time.Now().UTC()
					row.State = model.IncrementalStateActive
					row.VerifiedAt = &now
					row.FailureReason = ""
				}
			} else {
				row.State = model.IncrementalStateNeedsReview
				row.FailureReason = "run=done but chunk_count/token_count is zero"
				if !isMock {
					if err := s.RAGFlow.SetDocumentsStatus(ctx, dataset.RAGFlowDatasetID, []string{document.ID}, false); err != nil {
						logger.Warn("failed to disable empty parsed document", "document_id", document.ID, "error", err)
					}
				}
			}
		} else if status == model.TaskStatusFailed || status == model.TaskStatusStopped {
			row.State = model.IncrementalStateFailed
			row.FailureReason = strings.TrimSpace(detail)
			if row.FailureReason == "" {
				row.FailureReason = "engine parse did not complete"
			}
		} else {
			row.State = model.IncrementalStateParsing
		}
		if err := s.Store.UpdateIncrementalLedger(ctx, row); err != nil {
			return nil, err
		}
		if row.State == model.IncrementalStateActive && status == model.TaskStatusDone {
			// Readers' half of the same fact (doc/419 row 26): the engine document is
			// enabled, verified and served, so the revision registered at ingestion becomes
			// the live one — before the settle below, which must see the revision it
			// replaces as retired before it may disable that engine document.
			if err := s.activateIngestedRevision(ctx, tenantID, bySourceKey[row.SourceKey], row, time.Now().UTC(), &governed); err != nil {
				failures = append(failures, fmt.Errorf("activate the ingested revision of %s: %w", row.SourceKey, err))
			}
			// Taking the older revisions offline is the *debt* of the write above, not
			// part of it (doc/364 §3): this row is the commit, and the engine call that
			// follows can fail without making the commit wrong. It therefore runs for
			// every active source on every scan — see the function for why a one-shot
			// call made the debt permanent.
			if err := s.settleIncrementalSupersededRevisions(ctx, dataset, bySourceKey[row.SourceKey], row, docByID, governed); err != nil {
				failures = append(failures, err)
			}
			// The names are the settle's twin debt (doc/411 T13), reconciled after the
			// whole dataset has settled so a scan that activates two same-named sources
			// cannot decide the name space from whichever row it happened to process
			// first. Logged, not failed: see incremental_names.go for why a cosmetic
			// rename may not redden a scan.
			nameReconciles = append(nameReconciles, row)
			s.recordIncrementalEvaluationImpact(ctx, tenantID, dataset, row.SourceKey, row.Revision)
		}
		// The queue row of this source is *not* written here: the projection reads
		// the rows this function returns and derives the engine half itself
		// (doc/369 §3). Writing it twice is what produced the three lies in the
		// header of parse_task_projection.go.
	}
	// Reconcile the dataset's names after every row has settled, and move qualified
	// (losing) claimants before the bare-name winner: the loser's rename frees the bare
	// name the winner may need in the same pass, and updating docByID after each
	// successful rename keeps the holder check honest for the rest of the pass.
	nameSpace := newDatasetNameSpace(ledgerRowPointers)
	sort.SliceStable(nameReconciles, func(i, j int) bool {
		iSuffixed := nameSpace.suffixed(nameReconciles[i].SourceKey, nameReconciles[i].Name)
		jSuffixed := nameSpace.suffixed(nameReconciles[j].SourceKey, nameReconciles[j].Name)
		if iSuffixed != jSuffixed {
			return iSuffixed
		}
		if nameReconciles[i].SourceKey != nameReconciles[j].SourceKey {
			return nameReconciles[i].SourceKey < nameReconciles[j].SourceKey
		}
		return nameReconciles[i].Revision < nameReconciles[j].Revision
	})
	for _, current := range nameReconciles {
		if _, nameErr := s.reconcileIncrementalRevisionNames(ctx, dataset, ledgerRowPointers, current, docByID); nameErr != nil {
			logger.Warn("failed to reconcile source revision names",
				"dataset_id", dataset.ID, "source_key", current.SourceKey, "error", nameErr)
		}
	}
	// One failing source must not cost the rest of the dataset its scan: the loop
	// already wrote everything it observed, so the remaining rows are still owed the
	// same projection. The failures are joined and reported together, which is also
	// what keeps a disable failure visible in the scheduler's task record.
	return rows, errors.Join(failures...)
}

func (s *Service) verifyIncrementalChunkSample(ctx context.Context, dataset *model.DatasetLink, document *ragflow.Document) error {
	chunks, total, err := s.RAGFlow.ListDocumentChunks(ctx, dataset.RAGFlowDatasetID, document.ID, 1, 1)
	if err != nil {
		return fmt.Errorf("sample chunk lookup failed: %w", err)
	}
	if total <= 0 || len(chunks) == 0 {
		return fmt.Errorf("chunk_count is %d but sample lookup returned no chunks", document.ChunkCount)
	}
	chunk := chunks[0]
	if chunk.DocumentID != document.ID || !chunk.Available {
		return fmt.Errorf("sample chunk is unavailable for document %s", document.ID)
	}
	return nil
}

// markIncrementalLedgerDeleted records one write per document the engine no longer has:
// the ledger row becomes a tombstone with no purge deadline (`deleted` means "a human said
// so"), the revision takes the retention edge, and the copy of the bytes goes once nothing
// else points at them. It returns how many revisions it archived, because the purge path
// reports that number and asking twice would count the same row as zero.
func (s *Service) markIncrementalLedgerDeleted(ctx context.Context, tenantID, datasetID string, documentIDs []string) int {
	archived := 0
	deleted := make(map[string]struct{}, len(documentIDs))
	for _, documentID := range documentIDs {
		deleted[documentID] = struct{}{}
	}
	rows, err := s.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		logger.Warn("failed to inspect incremental ledger after deletion", "dataset_id", datasetID, "error", err)
		return archived
	}
	now := time.Now().UTC()
	for _, row := range rows {
		if _, exists := deleted[row.RAGFlowDocumentID]; !exists {
			continue
		}
		// `deleted` means "this document is gone because a human said so". It carries
		// no purge deadline, so the tombstone gate below cannot read it as a source
		// that is still waiting for governance, and a retried delete is idempotent.
		row.State = model.IncrementalStateDeleted
		row.TombstonedAt = &now
		row.PurgeAfterAt = nil
		row.FailureReason = "document deletion completed"
		if err := s.Store.UpdateIncrementalLedger(ctx, &row); err != nil {
			logger.Warn("failed to mark incremental ledger deleted", "source_key", row.SourceKey, "error", err)
			continue
		}
		// The engine document these rows name is gone, so the revision behind it takes the same
		// retention edge the purge path writes: an `active` revision says "readers can see this
		// document", and the release table must not say that about a document the engine no
		// longer has. It also has to happen before the byte check below, which only keeps a
		// copy for revisions that could still ask for it.
		if s.archiveRevisionForEngineDocument(ctx, tenantID, row.RAGFlowDocumentID) {
			archived++
		}
		// doc/376: the tombstone is a record of what was here; the copy of what was here
		// goes with the source, unless a revision row or another live source still points
		// at the same bytes (snapshots are shared by hash).
		s.purgeDocumentSnapshotIfUnreferenced(ctx, tenantID, row.ContentSHA256)
	}
	return archived
}

// DueTombstoneError reports the documents a plain delete may not remove: their
// source left the connector feed more than an observation window ago, and the
// only entry point allowed to delete those is the governance approval executor.
//
// It is a typed error rather than a bare 409 because the handler has a second
// move available: submit the approval on the caller's behalf, exactly as it
// already does for cross-tenant writes. When the tenant has no delete policy at
// all, `ApprovalGate` reports "no hold" and the handler allows the deletion and
// audits it — a document with no approver to ask must not be undeletable.
type DueTombstoneError struct {
	DatasetID   string   `json:"dataset_id"`
	DocumentIDs []string `json:"document_ids"`
}

func (e *DueTombstoneError) Error() string {
	return "expired tombstones require governance approval"
}

// incrementalDeleteGate splits the requested documents into the ones still
// inside their observation window (never deletable outside the approval
// executor) and the ones whose window has passed (deletable by the executor, and
// by a plain caller only after an approval was recorded).
type incrementalDeleteGate struct {
	ObservationBlocked []string
	DueBlocked         []string
}

func (s *Service) incrementalDeleteGate(ctx context.Context, tenantID, datasetID string, documentIDs []string) incrementalDeleteGate {
	gate := incrementalDeleteGate{}
	if len(documentIDs) == 0 {
		return gate
	}
	rows, err := s.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		// A ledger we cannot read is not a ledger that permits the delete.
		gate.ObservationBlocked = append(gate.ObservationBlocked, documentIDs...)
		return gate
	}
	requested := make(map[string]struct{}, len(documentIDs))
	for _, documentID := range documentIDs {
		requested[documentID] = struct{}{}
	}
	now := time.Now().UTC()
	for _, row := range rows {
		if row.State != model.IncrementalStateTombstone {
			continue
		}
		if _, exists := requested[row.RAGFlowDocumentID]; !exists {
			continue
		}
		if row.PurgeAfterAt == nil || row.PurgeAfterAt.After(now) {
			gate.ObservationBlocked = append(gate.ObservationBlocked, row.RAGFlowDocumentID)
			continue
		}
		gate.DueBlocked = append(gate.DueBlocked, row.RAGFlowDocumentID)
	}
	return gate
}

func (s *Service) recordIncrementalEvaluationImpact(ctx context.Context, tenantID string, dataset *model.DatasetLink, sourceKey string, revision int64) {
	affected := make([]string, 0, 16)
	chatIDs := s.affectedChatIDs(ctx, tenantID, dataset)
	searchAppIDs := s.affectedSearchAppIDs(ctx, tenantID, dataset)
	affected = append(affected, chatIDs...)
	affected = append(affected, searchAppIDs...)
	if len(affected) == 0 {
		return
	}
	fields := map[string]string{
		"dataset_id": dataset.ID,
		"source_key": sourceKey,
		"revision":   fmt.Sprintf("%d", revision),
		"targets":    strings.Join(affected, ","),
	}
	if err := s.RecordAlert(ctx, notify.Event{
		Title: "Knowledge revision requires evaluation review", Severity: "warn",
		Type: "knowledge.incremental.impact", TenantID: tenantID,
		Resource: "dataset", ResourceID: dataset.ID,
		Detail: "A verified revision changed affected assistant datasets; run evaluations before release, but do not publish automatically.",
		Fields: fields,
	}); err != nil {
		logger.Warn("failed to record incremental evaluation impact", "dataset_id", dataset.ID, "error", err)
	}
}

func (s *Service) affectedChatIDs(ctx context.Context, tenantID string, dataset *model.DatasetLink) []string {
	const pageSize = 200
	chats := make([]model.ChatShadow, 0)
	for page := 1; page <= 100; page++ {
		rows, total, err := s.Store.ListChatShadows(ctx, tenantID, false, repository.ChatFilter{Status: model.TenantStatusActive}, page, pageSize)
		if err != nil {
			logger.Warn("failed to list chats for incremental impact", "dataset_id", dataset.ID, "page", page, "error", err)
			return chatDatasetBoundIDs(chats, dataset)
		}
		chats = append(chats, rows...)
		if int64(len(rows)) < pageSize || int64(len(chats)) >= total {
			break
		}
	}
	return chatDatasetBoundIDs(chats, dataset)
}

func (s *Service) affectedSearchAppIDs(ctx context.Context, tenantID string, dataset *model.DatasetLink) []string {
	const pageSize = 200
	apps := make([]model.SearchAppShadow, 0)
	for page := 1; page <= 100; page++ {
		rows, total, err := s.Store.ListSearchAppShadows(ctx, tenantID, false, repository.SearchAppFilter{Status: model.TenantStatusActive}, page, pageSize)
		if err != nil {
			logger.Warn("failed to list search apps for incremental impact", "dataset_id", dataset.ID, "page", page, "error", err)
			return searchAppDatasetBoundIDs(apps, dataset)
		}
		apps = append(apps, rows...)
		if int64(len(rows)) < pageSize || int64(len(apps)) >= total {
			break
		}
	}
	return searchAppDatasetBoundIDs(apps, dataset)
}

// settleIncrementalSupersededRevisions takes the older engine documents of one source
// offline and then marks their ledger rows `replaced`.
//
// It used to be called once, on the transition that made a new revision active
// (`!wasActive`). That made the debt permanent: the transition happens once, so a
// disable that failed was never retried, and the source stayed represented by two
// enabled engine documents for the rest of the dataset's life — the older one still
// retrievable, still cited, still counted by every reader that asks the engine. There
// is no record of it either, because the row was left as it was.
//
// Three rules make the sweep safe to run on every scan:
//
//  1. **Evidence before the word.** The row becomes `replaced` only after the engine
//     either accepted the disable or already reports the document as disabled. A
//     failed call leaves the row untouched and is retried by the next scan.
//  2. **A missing listing entry is not a disabled document.** If the engine no longer
//     lists the id, we have no evidence of anything (the listing could be short), so
//     the row is left alone and a warning names it. Nothing here is irreversible.
//  3. **Only older revisions.** A row with a revision >= the one that just went active
//     belongs to a later publish in flight and owns its own settle.
//  4. **The release table decides what is retired** (doc/366, D2-a). An engine document
//     whose revision is still `active`/`publishing`/`draft`/`failed` is left exactly as
//     it is: "older than this source's newest ledger row" is not the same question as
//     "no longer published", and the background job may not answer the second one with
//     the first. See incremental_governed.go for why the ledger keeps its own word.
func (s *Service) settleIncrementalSupersededRevisions(
	ctx context.Context, dataset *model.DatasetLink,
	siblings []*model.IncrementalLedger, current *model.IncrementalLedger,
	docByID map[string]ragflow.Document,
	governed governedReleases,
) error {
	isMock := s.RAGFlow.Name() == "mock"
	var failures []error
	for _, previous := range siblings {
		if previous.ID == current.ID || previous.Revision >= current.Revision {
			continue
		}
		switch previous.State {
		case model.IncrementalStateReplaced, model.IncrementalStateDeleted, model.IncrementalStateTombstone:
			continue
		}
		// D2-a's fourth rule: the release table has the final word on whether this
		// engine document may be taken offline and labeled replaced.
		if allowed, reason := governed.allowsSettle(previous.RAGFlowDocumentID); !allowed {
			logger.Warn("not settling a source revision: "+reason,
				"source_key", previous.SourceKey, "ragflow_document_id", previous.RAGFlowDocumentID,
				"revision", previous.Revision)
			continue
		}
		document, known := docByID[previous.RAGFlowDocumentID]
		if !known {
			logger.Warn("superseded revision is missing from the engine listing; leaving its ledger row as it is",
				"source_key", previous.SourceKey, "ragflow_document_id", previous.RAGFlowDocumentID)
			continue
		}
		if engineDocumentEnabled(document) && !isMock {
			if err := s.RAGFlow.SetDocumentsStatus(ctx, dataset.RAGFlowDatasetID, []string{previous.RAGFlowDocumentID}, false); err != nil {
				failures = append(failures, httperr.New(502, 50206, "disable replaced document failed"))
				continue
			}
		}
		previous.State = model.IncrementalStateReplaced
		previous.FailureReason = "superseded by revision " + fmt.Sprintf("%d", current.Revision)
		if err := s.Store.UpdateIncrementalLedger(ctx, previous); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// engineDocumentEnabled reads the flag the engine already handed us. It exists so the
// settle does not re-list the dataset once per sibling: the sweep was given the same
// listing the rest of the scan uses, and a second read could disagree with it.
func engineDocumentEnabled(document ragflow.Document) bool {
	return document.Enabled == "1"
}

func (s *Service) classifyIncrementalEventWithConfig(
	ctx context.Context, tenantID, datasetID, sourceKey, name, mappingTag string,
	content []byte, config *ragflow.DatasetConfig,
) (string, error) {
	ledger, err := s.Store.GetIncrementalLedger(ctx, tenantID, datasetID, sourceKey)
	if err != nil {
		return "", err
	}
	if ledger == nil {
		return "added", nil
	}
	if isUnchangedRevision(ledger, name, incrementalSHA256Hex(content), parsePolicyHash(config), config.EmbeddingModel, mappingTag) {
		return "unchanged", nil
	}
	return "changed", nil
}

func isUnchangedRevision(ledger *model.IncrementalLedger, name, contentHash, policyHash, embeddingRef, mappingTag string) bool {
	return ledger != nil && ledger.State == model.IncrementalStateActive && ledger.VerifiedAt != nil &&
		incrementalRevisionMatches(ledger, name, contentHash, policyHash, embeddingRef, mappingTag)
}

// incrementalRevisionMatches is the one answer to "are these the same revision".
//
// Every input here is something a human can change without touching the source bytes:
// the parser policy, the embedding model, and (doc/409 T09) the mapping the row was
// rendered through. Comparing bytes alone would answer "unchanged" for a document
// whose meaning changed, so an edited mapping would be a cursor revision that never
// publishes anything.
func incrementalRevisionMatches(ledger *model.IncrementalLedger, name, contentHash, policyHash, embeddingRef, mappingTag string) bool {
	return ledger != nil &&
		ledger.Name == name &&
		ledger.ContentSHA256 == contentHash &&
		ledger.ParserPolicyHash == policyHash &&
		ledger.MappingTag == mappingTag &&
		ledger.EmbeddingRef == embeddingRef
}

func normalizeIncrementalSourceKey(sourceKey, uploaderID, name string) (string, error) {
	sourceKey = strings.TrimSpace(sourceKey)
	if sourceKey == "" {
		sourceKey = "upload:" + strings.TrimSpace(uploaderID) + ":" + strings.TrimSpace(name)
	}
	if !utf8.ValidString(sourceKey) {
		return "", httperr.BadRequest(40296, "incremental source key must be UTF-8")
	}
	if len(sourceKey) > 255 {
		return "", httperr.BadRequest(40296, "incremental source key must be at most 255 characters")
	}
	return sourceKey, nil
}

// EffectiveBodyLimit is the largest request body this deployment will read. It
// is the larger of the JSON cap and the upload ceiling plus multipart framing,
// so one limit can serve both without making every JSON route accept 100 MiB.
func (s *Service) EffectiveBodyLimit() int64 {
	security := s.CurrentSecurityConfig()
	limit := security.MaxRequestBytes
	if upload := s.DocumentUploadLimit() + multipartOverheadBytes; upload > limit {
		limit = upload
	}
	return limit
}

// DocumentUploadLimit is the configured ceiling, with a floor for deployments
// whose config predates the setting. The HTTP layer needs it too: it spools the
// body under the same number the service validates, so the two cannot disagree.
func (s *Service) DocumentUploadLimit() int64 {
	security := s.CurrentSecurityConfig()
	if security.MaxUploadBytes > 0 {
		return security.MaxUploadBytes
	}
	return defaultDocumentUploadBytes
}

func (s *Service) validateDocumentUpload(name string, size int64) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return httperr.BadRequest(40000, "document name is required")
	}
	if size == 0 {
		return httperr.BadRequest(40000, "document content is required")
	}
	if limit := s.DocumentUploadLimit(); size > limit {
		return httperr.New(413, 41300, fmt.Sprintf("document exceeds the %d MiB upload limit", limit>>20))
	}
	if !supportedDocumentExtension(name) {
		return httperr.BadRequest(40000,
			"document format must be txt, md, pdf, docx, csv, xls or xlsx")
	}
	return nil
}

// supportedDocumentExtension is the single list of formats the parse pipeline
// will turn into a document. Two callers ask it: the upload gate above, and the
// connector run before it downloads an object from a file source — one list, so a
// folder's logo is skipped by the same rule that would have refused it as an
// upload (see connectorPublishableEntry).
func supportedDocumentExtension(name string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(name))) {
	case ".txt", ".md", ".pdf", ".docx":
		return true
	case ".csv", ".xls", ".xlsx":
		// The engine parses spreadsheets natively (v1.0.0: 117 chunks with HTML
		// tables from one 隐患台账.xlsx) and the evaluation path already scores
		// xlsx/table locators, while `chat_upload.go` has always accepted these
		// extensions. Refusing them only in the dataset path meant an operator
		// could attach a table to a chat but not put it in a knowledge base
		// (doc/251 §12.5 called this a gateway I/O gap; doc/286 §2 closes it).
		return true
	default:
		return false
	}
}

func parsePolicyHash(config *ragflow.DatasetConfig) string {
	if config == nil {
		return incrementalSHA256Hex(nil)
	}
	raw, err := json.Marshal(map[string]interface{}{
		"chunk_method":  config.ChunkMethod,
		"parser_config": config.ParserConfig,
	})
	if err != nil {
		raw = []byte(config.ChunkMethod)
	}
	return incrementalSHA256Hex(raw)
}

func incrementalSHA256Hex(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func (s *Service) rollbackExternalDocument(ctx context.Context, ragflowDatasetID, documentID, reason string) {
	if err := s.RAGFlow.DeleteDocuments(ctx, ragflowDatasetID, []string{documentID}); err != nil {
		logger.Warn("failed to roll back external document",
			"ragflow_dataset_id", ragflowDatasetID, "document_id", documentID,
			"reason", reason, "error", err)
	}
}

func (s *Service) recordIncrementalAudit(ctx context.Context, tenantID, userID, action, datasetID, sourceKey string, revision int64) {
	s.recordIncrementalAuditWithDetail(ctx, tenantID, userID, action, datasetID, sourceKey, revision, nil)
}

// recordIncrementalAuditWithDetail is the same row plus the details only one caller can
// know. It exists so that the requeue path can record *why* a person restarted a change
// without every other caller having to pass an empty map: the shared fields stay shared,
// and the extra map is written last so it can add a key but never silently replace one of
// the audit row's identity fields.
func (s *Service) recordIncrementalAuditWithDetail(ctx context.Context, tenantID, userID, action, datasetID, sourceKey string, revision int64, extra map[string]interface{}) {
	detail := map[string]interface{}{"dataset_id": datasetID}
	if sourceKey != "" {
		detail["source_key"] = sourceKey
	}
	if revision > 0 {
		detail["revision"] = revision
	}
	for key, value := range extra {
		if _, taken := detail[key]; !taken {
			detail[key] = value
		}
	}
	raw, _ := json.Marshal(detail)
	if err := s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: userID, Action: action,
		Resource: "document", ResourceID: sourceKey, DetailJSON: string(raw),
	}); err != nil {
		logger.Warn("incremental audit write failed", "action", action, "error", err)
	}
}

// TombstonePurgeFailure is one document the repair refused to touch, with the
// sentence the operator needs: "still inside its observation window" and "the
// engine still lists it" are different problems and must not collapse into one
// count.
type TombstonePurgeFailure struct {
	DocumentID string `json:"document_id"`
	Reason     string `json:"reason"`
}

// TombstonePurgeResult reports the escape hatch's outcome. `purged` and
// `upstream_deleted` overlap by design: purging the ledger row is the local
// repair, deleting the engine document is the destructive half, and an operator
// who asked for the second must be able to see which of them happened.
type TombstonePurgeResult struct {
	Purged          []string                `json:"purged"`
	UpstreamDeleted []string                `json:"upstream_deleted"`
	Failed          []TombstonePurgeFailure `json:"failed"`
	// Archived counts the revisions this purge moved to `archived`. It is reported
	// separately from `purged` because the two are different objects and only one of
	// them is gone: the ledger row stopped claiming the source, and the revision row
	// was kept as the record of what used to be online (doc/306 §8.6 keeps revision
	// rows forever; physical cleanup never deletes them).
	Archived int `json:"archived"`
}

// PurgeExpiredTombstones is the maintenance escape hatch for documents whose
// source tombstone has expired and whose delete path is stuck.
//
// It exists because the alternative to it is a DBA writing SQL: an operator who
// can see the deadlock must be able to resolve it from the product, with a
// reason recorded, instead of asking for a database console. Three rules keep it
// from becoming a second delete path:
//
//   - only expired tombstones are eligible; a source inside its observation
//     window is refused with the reason that says so, because that window is the
//     protection itself;
//   - the reason is required (doc/342's rule for requeue, applied here);
//   - nothing is claimed. When `deleteUpstream` is set the engine is asked and
//     the result verified, and a document the engine still lists is reported as
//     a failure rather than purged.
func (s *Service) PurgeExpiredTombstones(
	ctx context.Context, tenantID, datasetID, actorID string,
	documentIDs []string, deleteUpstream bool, reason string,
) (*TombstonePurgeResult, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, httperr.BadRequest(40000, "reason is required")
	}
	d, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	rows, err := s.Store.ListIncrementalLedger(ctx, tenantID, d.ID)
	if err != nil {
		return nil, httperr.Internal("incremental ledger lookup failed")
	}
	requested := make(map[string]struct{}, len(documentIDs))
	for _, documentID := range documentIDs {
		requested[documentID] = struct{}{}
	}
	now := time.Now().UTC()
	result := &TombstonePurgeResult{Purged: []string{}, UpstreamDeleted: []string{}, Failed: []TombstonePurgeFailure{}}
	matched := make(map[string]struct{}, len(documentIDs))
	for _, row := range rows {
		if len(requested) > 0 {
			if _, selected := requested[row.RAGFlowDocumentID]; !selected {
				continue
			}
			matched[row.RAGFlowDocumentID] = struct{}{}
		}
		if row.State != model.IncrementalStateTombstone {
			if len(requested) > 0 {
				result.Failed = append(result.Failed, TombstonePurgeFailure{
					DocumentID: row.RAGFlowDocumentID, Reason: "not an expired tombstone (state " + row.State + ")",
				})
			}
			continue
		}
		if row.PurgeAfterAt == nil || row.PurgeAfterAt.After(now) {
			result.Failed = append(result.Failed, TombstonePurgeFailure{
				DocumentID: row.RAGFlowDocumentID, Reason: "removed source is still in its observation period",
			})
			continue
		}
		if deleteUpstream {
			if err := s.RAGFlow.DeleteDocuments(ctx, d.RAGFlowDatasetID, []string{row.RAGFlowDocumentID}); err != nil {
				result.Failed = append(result.Failed, TombstonePurgeFailure{
					DocumentID: row.RAGFlowDocumentID, Reason: "engine delete failed",
				})
				continue
			}
			gone, still, verifyErr := s.verifyDocumentsGone(ctx, d, []string{row.RAGFlowDocumentID})
			if verifyErr != nil {
				result.Failed = append(result.Failed, TombstonePurgeFailure{
					DocumentID: row.RAGFlowDocumentID, Reason: "delete could not be verified",
				})
				continue
			}
			if len(still) > 0 || len(gone) == 0 {
				result.Failed = append(result.Failed, TombstonePurgeFailure{
					DocumentID: row.RAGFlowDocumentID, Reason: "engine still lists the document",
				})
				continue
			}
			result.UpstreamDeleted = append(result.UpstreamDeleted, row.RAGFlowDocumentID)
		}
		// One call, because the marking and the retention edge are one write: asking
		// `archiveRevisionForEngineDocument` again here would find the revision already
		// archived and report zero.
		result.Archived += s.markIncrementalLedgerDeleted(ctx, tenantID, d.ID, []string{row.RAGFlowDocumentID})
		result.Purged = append(result.Purged, row.RAGFlowDocumentID)
	}
	if len(requested) > 0 {
		for documentID := range requested {
			if _, ok := matched[documentID]; ok {
				continue
			}
			result.Failed = append(result.Failed, TombstonePurgeFailure{
				DocumentID: documentID, Reason: "no ledger row for this document",
			})
		}
	}
	s.recordIncrementalAuditWithDetail(ctx, tenantID, actorID, "dataset.document.tombstone.purge", d.ID, "",
		0, map[string]interface{}{
			"reason":           reason,
			"delete_upstream":  deleteUpstream,
			"purged":           len(result.Purged),
			"upstream_deleted": len(result.UpstreamDeleted),
			"archived":         result.Archived,
			"failed":           len(result.Failed),
		})
	s.invalidateDatasets()
	return result, nil
}
