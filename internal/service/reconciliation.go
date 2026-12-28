package service

import (
	"context"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// ReconcileExternalResources removes local shadow rows for resources that no
// longer exist in RAGFlow. External list failures abort the run so a transient
// engine outage can never cause mass deletion.
func (s *Service) ReconcileExternalResources(ctx context.Context, tenantID string) error {
	liveDatasets, err := s.RAGFlow.ListDatasets(ctx)
	if err != nil {
		return httperr.New(502, 50208, "ragflow list datasets failed")
	}
	liveDatasetIDs := make(map[string]struct{}, len(liveDatasets))
	for _, dataset := range liveDatasets {
		liveDatasetIDs[dataset.ID] = struct{}{}
	}

	links, err := s.Store.ListByTenant(ctx, tenantID, repository.DatasetFilter{})
	if err != nil {
		return err
	}
	for _, link := range links {
		if _, found := liveDatasetIDs[link.RAGFlowDatasetID]; found {
			continue
		}
		// The same cascade DeleteDataset runs, in the same order: this is the second path
		// that removes a link, and change_event_dataset_lifecycle.go's rule — fixing one
		// path is how the second copy survives — applies to documents as much as to events.
		// A dataset that left the engine out-of-band leaves logical documents whose reads
		// all resolve this link, so they go with it (doc/419 row 17).
		// The local cascade, the DataScope generation bump and the event dismissal
		// commit together: a reconciler must not leave DataScope authorization facts
		// pointing at a dataset it just removed. Fresh metrics are independent of
		// the link delete and do not affect that authorization decision.
		if err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
			if _, _, _, err := tx.DeleteLogicalDocumentsByDataset(ctx, tenantID, link.ID); err != nil {
				return err
			}
			// The ingestion plane goes with the link for the same reason (doc/419 row 17's
			// second lesson). Not in the block above but right next to it: the two halves of
			// one cascade must not live in two different places a future edit can miss.
			if _, err := tx.DeleteIngestionRowsByDataset(ctx, tenantID, link.ID); err != nil {
				return err
			}
			if err := tx.DeleteDatasetLinkByTenant(ctx, tenantID, link.ID); err != nil {
				return err
			}
			if err := s.invalidateDatasetDeletionTx(ctx, tx, tenantID, link.ID, link.RAGFlowDatasetID, "system",
				"dataset disappeared upstream; local shadow removed by reconciliation; cached projections and assistant relations invalidated"); err != nil {
				return err
			}
			// Same rule as DeleteDataset: a link that is gone takes its unfinished events with
			// it (change_event_dataset_lifecycle.go). The engine dataset was removed out-of-band
			// — repointed deployment, operator action — and nobody can publish into it anymore.
			return s.dismissDatasetChangeEventsWithStore(ctx, tx, tenantID, link.ID)
		}); err != nil {
			return err
		}
	}
	// The loop above only sees datasets this tenant still shadows. A link dropped in an
	// earlier round leaves its open events behind, and those rows are the ones the queue
	// hands out and then 404s on. The reconciler is the only run that may say "this
	// dataset has left", so the sweep lives here, right after the deletions it mirrors.
	if err := s.dismissChangeEventsOfDatasetsWithoutLinks(ctx, tenantID); err != nil {
		return err
	}

	liveChats, err := s.RAGFlow.ListChats(ctx)
	if err != nil {
		return httperr.New(502, 50245, "ragflow list chats failed")
	}
	liveChatIDs := make(map[string]struct{}, len(liveChats))
	for _, chat := range liveChats {
		liveChatIDs[chat.ID] = struct{}{}
	}

	for page := 1; ; page++ {
		chats, total, err := s.Store.ListChatShadows(ctx, tenantID, false, repository.ChatFilter{}, page, 100)
		if err != nil {
			return err
		}
		for _, chat := range chats {
			if _, found := liveChatIDs[chat.ID]; found {
				continue
			}
			if err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
				if err := tx.DeleteChatShadow(ctx, chat.ID); err != nil {
					return err
				}
				// A chat shadow removed because the assistant disappeared upstream is
				// the same lifecycle fact as an explicit delete: the relation and all
				// cached projections must be invalidated in the same transaction.
				return s.invalidateAssistantLifecycleTx(ctx, tx, tenantID, chat.ID, "system", "chat",
					chat.Status, "deleted",
					"assistant chat disappeared upstream; relation and cached projections invalidated")
			}); err != nil {
				return err
			}
		}
		if int64(len(chats)) >= total || len(chats) == 0 {
			break
		}
	}
	return nil
}

// EnqueueResourceReconciliation schedules an idempotent tenant-scoped check.
func (s *Service) EnqueueResourceReconciliation(ctx context.Context, tenantID string) (bool, error) {
	return s.enqueueResourceReconciliationAt(ctx, tenantID, time.Now().UTC())
}

// enqueueResourceReconciliationAt is EnqueueResourceReconciliation with the clock handed
// in, which is what makes "a second round is actually a second job" testable.
//
// The key carries a minute bucket for the same reason document_sync's does: `rgx_job.key`
// is unique across the table, so a constant key means the reconciler runs **at most once
// per tenant, ever**. It did — the platform tenant's single run was 2026-11-10, and the
// 2026-12-08 engine repoint left 33 dataset links and their change events unrepaired with
// nothing ever coming back to look. `CountActiveJobs` above is the real concurrency guard;
// the bucket only stops two ticks of the same minute from queueing twice.
func (s *Service) enqueueResourceReconciliationAt(ctx context.Context, tenantID string, now time.Time) (bool, error) {
	if s.Runner == nil {
		return false, httperr.Internal("async worker not initialized")
	}
	active, err := s.Store.CountActiveJobs(ctx, model.JobKindResourceReconciliation, tenantID)
	if err != nil {
		return false, err
	}
	if active > 0 {
		return false, nil
	}
	key := "resource-reconciliation:" + tenantID + ":" + now.UTC().Format("2006-01-02T15:04")
	return s.Runner.Enqueue(ctx, model.JobKindResourceReconciliation, key, tenantID, "", time.Time{}, 3)
}
