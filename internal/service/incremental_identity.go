package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// The producer for `rgx_source_identity_map` (doc/306 §11.7, doc/358 §187, B1).
//
// The table, the service and the routes have existed since P1a, and nothing wrote to
// them: every row came from an API call, and the sync — the process that actually
// observes sources — never registered one. The consequence is not cosmetic. A source
// the sync has been updating for months has no answer to "which logical document is
// this", so the status page cannot describe it, a restore cannot be routed to it, and
// the impact list of a change has nothing to start from. §11.9's `legacy` origin is
// exactly this case: a source that predates identity and is backfilled 1:1.
//
// The registration is deliberately one-directional:
//
//   - **A key is registered once and never re-pointed.** `logical_document_id` is the
//     identity: rewriting it would silently merge two documents' histories, which is
//     the failure §11.7 exists to prevent (two files with the same name are two
//     documents). A source that must move to another logical document is a human
//     decision (confirm/disable), not a scan's.
//   - **It never overrides a human row.** An existing row wins, whatever its status:
//     `pending`, `conflict` and `disabled` are all answers, and a scan that "fixed"
//     them by creating a second mapping would undo the review that produced them.
//   - **`exact`, not `derived`.** The document was created *for* this key in the same
//     write, so there is nothing inferred here; `derived` is for "may this key be the
//     same document as that existing one", which is the question a matcher asks.
const incrementalIdentityUser = "system"

// ensureIncrementalSourceIdentity returns the identity row for a source key,
// registering one (with a fresh logical document) the first time the sync sees it.
//
// `name` becomes the logical document's display name; `origin` records how the
// mapping came to exist. The returned row is the one the database holds, not the one
// this call would have written, because a concurrent registration must not produce a
// second logical document.
func (s *Service) ensureIncrementalSourceIdentity(
	ctx context.Context, tenantID, datasetID, sourceKey, name, origin string,
) (*model.SourceIdentityMap, error) {
	sourceKey = strings.TrimSpace(sourceKey)
	if sourceKey == "" {
		return nil, nil
	}
	if len(sourceKey) > 255 {
		// The ledger column and the identity column are the same width; a key that
		// does not fit cannot be looked up by hash reliably either.
		return nil, fmt.Errorf("source key is longer than 255 characters")
	}
	keyHash := SourceKeyHash(sourceKey)
	existing, err := s.Store.GetSourceIdentityMapByKey(ctx, tenantID, datasetID, keyHash)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return existing, nil
	}
	now := time.Now().UTC()
	document, err := s.CreateLogicalDocument(ctx, tenantID, incrementalIdentityUser, LogicalDocumentInput{
		DatasetID: datasetID, Name: name, SourceURI: sourceKey,
	})
	if err != nil {
		return nil, err
	}
	row := &model.SourceIdentityMap{
		ID: id.New(), TenantID: tenantID, DatasetID: datasetID,
		SourceKey: sourceKey, SourceKeyHash: keyHash,
		LogicalDocumentID: document.ID,
		MappingOrigin:     origin, Confidence: model.SourceIdentityConfidenceExact,
		Status: model.SourceIdentityActive,
		// The reason is what a reviewer reads when asking "why does this source key
		// belong to this document", so it names the write that created both.
		Reason:    "registered by the incremental sync: the logical document was created for this source key",
		CreatedBy: incrementalIdentityUser, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Store.CreateSourceIdentityMap(ctx, row); err != nil {
		// The unique key is the arbiter, not the read above: two scans (or a scan and
		// an API call) can reach this point together, and the loser must adopt the
		// winner's row rather than fail or create a second document.
		if again, readErr := s.Store.GetSourceIdentityMapByKey(ctx, tenantID, datasetID, keyHash); readErr == nil && again != nil {
			return again, nil
		}
		return nil, err
	}
	if err := s.recordDocumentVersionAudit(ctx, tenantID, incrementalIdentityUser, "source_identity.create", "source-identity", row.ID, map[string]interface{}{
		"dataset_id": datasetID, "source_key": row.SourceKey,
		"logical_document_id": row.LogicalDocumentID, "confidence": row.Confidence,
		"status": row.Status, "mapping_origin": row.MappingOrigin,
	}); err != nil {
		return nil, err
	}
	return row, nil
}

// identityForLogicalDocument is the reverse read the status page needs: a document
// with no revision has no engine id to look a ledger row up by, and the identity map
// is the only key→document link that exists for it.
//
// `nil, nil` means "no mapping", which the caller reports as an unavailable stage —
// it is not an error, and it is not an empty answer either.
func (s *Service) identityForLogicalDocument(
	ctx context.Context, tenantID, datasetID, logicalDocumentID string,
) (*model.SourceIdentityMap, error) {
	rows, _, err := s.Store.ListSourceIdentityMaps(ctx, tenantID, datasetID,
		repository.SourceIdentityFilter{LogicalDocumentID: logicalDocumentID}, 1, 1)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &rows[0], nil
}

// registerIncrementalIdentities backfills one identity row per source the ledger
// still tracks. It is the scan-side producer described above, and it is called before
// the per-row projection so the status page has a mapping by the time a human opens
// the document.
//
// A failure is logged and skipped, not returned: the identity map is a *projection of
// the observation*, and a scan that already published a revision must not be reported
// as failed because the map row could not be written. The next scan retries it, which
// is the same rule the superseded-revision sweep follows.
func (s *Service) registerIncrementalIdentities(
	ctx context.Context, tenantID string, dataset *model.DatasetLink, rows []model.IncrementalLedger,
) {
	seen := make(map[string]bool, len(rows))
	for index := range rows {
		row := &rows[index]
		if row.SourceKey == "" || seen[row.SourceKey] {
			continue
		}
		seen[row.SourceKey] = true
		name := strings.TrimSpace(row.Name)
		if name == "" {
			name = row.SourceKey
		}
		if _, err := s.ensureIncrementalSourceIdentity(ctx, tenantID, dataset.ID, row.SourceKey, name, model.SourceIdentityOriginLegacy); err != nil {
			logger.Warn("failed to register a source identity for an observed source",
				"dataset_id", dataset.ID, "source_key", row.SourceKey, "error", err)
		}
	}
}
