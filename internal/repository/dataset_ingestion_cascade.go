package repository

// The second lesson of doc/419 row 17.
//
// Row 17 taught that a dataset delete is a cascade, not a one-table write, and it
// was applied to the governance plane: logical documents, their revisions and their
// publish attempts. Everything the ingestion plane added since is keyed by the same
// dataset and was never added to either removal path — so 151 (2026-12-17) holds
// 1 450 ledger rows, 890 source identities, 666 event heads and 381 source snapshots
// whose dataset link has been gone for days, over 182 vanished datasets.
//
// They are not harmless: a ledger row is read as "this source still has work" by the
// converge scope query, a source snapshot pins bytes nobody can ever prune, and a
// source identity row is the only thing standing between a re-upload and a
// `rgx_logical_document` row that row 17 already deleted. Every one of them is
// unreadable without resolving the dataset — the same sentence row 17 used.

import (
	"context"
	"fmt"
	"sort"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// DatasetIngestionCascade is how many ingestion-plane rows went with a dataset, in
// the shape the delete audit records them.
type DatasetIngestionCascade struct {
	Ledger     int64
	Snapshots  int64
	Identities int64
	EventHeads int64
}

// Any reports whether the dataset had any ingestion history at all. A dataset that
// was created and immediately deleted has none, and the audit detail should then say
// nothing rather than record four zeros.
func (c DatasetIngestionCascade) Any() bool {
	return c.Ledger > 0 || c.Snapshots > 0 || c.Identities > 0 || c.EventHeads > 0
}

// DeleteIngestionRowsByDataset removes the dataset's ledger, source snapshots, source
// identities and source event heads in one transaction, for the same reason
// `DeleteLogicalDocumentsByDataset` does: a half-applied cascade is the orphan shape
// these methods exist to prevent.
//
// It deletes **ledger rows**, not "revisions the ledger still owns": once the dataset
// link is gone nothing can resolve these rows, so a superseded or tombstoned row has
// exactly as much meaning as an active one — none. Change events are deliberately not
// here: `dismissDatasetChangeEvents` closes them instead of deleting, because a closed
// event is the record that a source change was received and never published.
func (s *store) DeleteIngestionRowsByDataset(ctx context.Context, tenantID, datasetID string) (DatasetIngestionCascade, error) {
	var out DatasetIngestionCascade
	if tenantID == "" || datasetID == "" {
		return out, nil
	}
	err := s.WithinTransaction(ctx, func(tx Store) error {
		txStore, ok := tx.(*store)
		if !ok {
			return fmt.Errorf("repository: unexpected transaction store %T", tx)
		}
		// Ledger first: it is the row that makes the other three look alive. The rest
		// follow in sweep order (identity → event head → snapshot).
		ledger := txStore.WithContext(ctx).
			Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).
			Delete(&model.IncrementalLedger{})
		if ledger.Error != nil {
			return ledger.Error
		}
		out.Ledger = ledger.RowsAffected
		identities := txStore.WithContext(ctx).
			Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).
			Delete(&model.SourceIdentityMap{})
		if identities.Error != nil {
			return identities.Error
		}
		out.Identities = identities.RowsAffected
		heads := txStore.WithContext(ctx).
			Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).
			Delete(&model.SourceEventHead{})
		if heads.Error != nil {
			return heads.Error
		}
		out.EventHeads = heads.RowsAffected
		snapshots := txStore.WithContext(ctx).
			Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).
			Delete(&model.SourceSnapshot{})
		if snapshots.Error != nil {
			return snapshots.Error
		}
		out.Snapshots = snapshots.RowsAffected
		return nil
	})
	return out, err
}

// The source identities are also deleted inside `DeleteLogicalDocumentWithVersions`,
// by `logical_document_id` rather than by dataset: a single-document delete on a live
// dataset would otherwise leave the identity row behind, and `ensureIncrementalSource
// Identity` answers "which document is this source key" from it — the next scan would
// hand new revisions to a document that no longer exists (five such rows on 151,
// 2026-12-17, all created by that one path).

// The report and the one-time cleanup the cascade cannot do for existing rows.
//
// The cascade above stops new orphans; it cannot touch the ones already on disk, and
// it deliberately does not touch the two tables the product keeps on purpose. So the
// existing rows need a report first (nobody deletes by pattern) and a separate word
// before anything goes (`cmd/orphan-ingestion`).
//
// Which tables are in scope is the product decision of 2026-12-17: everything the
// ingestion and compilation planes wrote *for the dataset* goes; `rgx_citation_
// reference` (what an answer cited) and `rgx_task` (what this machine was asked to do)
// stay, because they answer questions about work that happened, not about a dataset
// that exists.

// OrphanIngestionGroup is one dataset whose link is gone, with everything it still
// holds. Every count is a real number, not a boolean: a cleanup report whose rows say
// ">0" cannot tell an operator whether the purge is worth running.
type OrphanIngestionGroup struct {
	TenantID  string
	DatasetID string
	Ledger    int64
	Snapshots int64
	// Identities are source-key mappings, EventHeads the per-source sequence heads.
	Identities int64
	EventHeads int64
	// ClosedChangeEvents are the settled ones (`published`/`ignored`); the open count
	// is reported separately because an open event for a vanished dataset means the
	// queue still holds work for a container nobody can see — and the purge refuses
	// that rather than hiding it.
	ClosedChangeEvents  int64
	OpenChangeEvents    int64
	ArtifactProjections int64
	KnowledgeProfiles   int64
}

// Rows is what a purge of this dataset would actually remove.
func (g OrphanIngestionGroup) Rows() int64 {
	return g.Ledger + g.Snapshots + g.Identities + g.EventHeads +
		g.ClosedChangeEvents + g.ArtifactProjections + g.KnowledgeProfiles
}

// OrphanIngestionRemainders is what PurgeOrphanIngestionRemainders removed.
type OrphanIngestionRemainders struct {
	ClosedChangeEvents  int64
	ArtifactProjections int64
	KnowledgeProfiles   int64
}

// orphanIngestionCounts runs one grouped count over a table of dataset-scoped rows
// whose dataset link no longer exists. `statusFilter` narrows the change-event table
// (it is built from the model's closed set, never from input); every other table
// passes it empty.
func (s *store) orphanIngestionCounts(ctx context.Context, table, tenantID, statusFilter string) (map[[2]string]int64, error) {
	query := fmt.Sprintf(`
		SELECT x.tenant_id, x.dataset_id, COUNT(*) AS n
		FROM %s x
		WHERE NOT EXISTS (
			SELECT 1 FROM rgx_dataset_link l
			WHERE l.id = x.dataset_id AND l.tenant_id = x.tenant_id
		)
		AND (? = '' OR x.tenant_id = ?)
		%s
		GROUP BY x.tenant_id, x.dataset_id`, table, statusFilter)
	var rows []struct {
		TenantID  string
		DatasetID string
		N         int64
	}
	if err := s.WithContext(ctx).Raw(query, tenantID, tenantID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[[2]string]int64, len(rows))
	for _, row := range rows {
		out[[2]string{row.TenantID, row.DatasetID}] = row.N
	}
	return out, nil
}

// ListOrphanIngestionGroups reports, per vanished dataset, every row class the cleanup
// can remove. Datasets with nothing left are dropped from the answer.
func (s *store) ListOrphanIngestionGroups(ctx context.Context, tenantID string) ([]OrphanIngestionGroup, error) {
	closedFilter := fmt.Sprintf("AND x.status IN ('%s','%s')", model.ChangeEventPublished, model.ChangeEventIgnored)
	openFilter := fmt.Sprintf("AND x.status NOT IN ('%s','%s')", model.ChangeEventPublished, model.ChangeEventIgnored)
	sources := []struct {
		table  string
		filter string
		apply  func(*OrphanIngestionGroup, int64)
	}{
		{"rgx_incremental_ledger", "", func(g *OrphanIngestionGroup, n int64) { g.Ledger = n }},
		{"rgx_source_snapshot", "", func(g *OrphanIngestionGroup, n int64) { g.Snapshots = n }},
		{"rgx_source_identity_map", "", func(g *OrphanIngestionGroup, n int64) { g.Identities = n }},
		{"rgx_source_event_head", "", func(g *OrphanIngestionGroup, n int64) { g.EventHeads = n }},
		{"rgx_change_event", closedFilter, func(g *OrphanIngestionGroup, n int64) { g.ClosedChangeEvents = n }},
		{"rgx_change_event", openFilter, func(g *OrphanIngestionGroup, n int64) { g.OpenChangeEvents = n }},
		{"rgx_artifact_projection", "", func(g *OrphanIngestionGroup, n int64) { g.ArtifactProjections = n }},
		{"rgx_knowledge_profile", "", func(g *OrphanIngestionGroup, n int64) { g.KnowledgeProfiles = n }},
	}
	groups := make(map[[2]string]*OrphanIngestionGroup)
	for _, source := range sources {
		counts, err := s.orphanIngestionCounts(ctx, source.table, tenantID, source.filter)
		if err != nil {
			return nil, fmt.Errorf("count %s: %w", source.table, err)
		}
		for key, n := range counts {
			group, ok := groups[key]
			if !ok {
				group = &OrphanIngestionGroup{TenantID: key[0], DatasetID: key[1]}
				groups[key] = group
			}
			source.apply(group, n)
		}
	}
	out := make([]OrphanIngestionGroup, 0, len(groups))
	for _, group := range groups {
		if group.Rows() == 0 && group.OpenChangeEvents == 0 {
			continue
		}
		out = append(out, *group)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rows() != out[j].Rows() {
			return out[i].Rows() > out[j].Rows()
		}
		return out[i].DatasetID < out[j].DatasetID
	})
	return out, nil
}

// DanglingSourceIdentity is a mapping that still names a logical document which is
// gone. Distinct from the per-dataset report: the dataset can be alive and the mapping
// still dead, which is what the single-document delete used to leave behind (five rows
// on 151, 2026-12-17).
type DanglingSourceIdentity struct {
	ID                string
	TenantID          string
	DatasetID         string
	SourceKey         string
	LogicalDocumentID string
}

// ListDanglingSourceIdentities reports source-key mappings whose document is gone.
func (s *store) ListDanglingSourceIdentities(ctx context.Context, tenantID string) ([]DanglingSourceIdentity, error) {
	query := `
		SELECT x.id, x.tenant_id, x.dataset_id, x.source_key, x.logical_document_id
		FROM rgx_source_identity_map x
		WHERE NOT EXISTS (
			SELECT 1 FROM rgx_logical_document d
			WHERE d.id = x.logical_document_id AND d.tenant_id = x.tenant_id
		)
		AND (? = '' OR x.tenant_id = ?)
		ORDER BY x.dataset_id, x.source_key`
	var rows []struct {
		ID                string
		TenantID          string
		DatasetID         string
		SourceKey         string
		LogicalDocumentID string
	}
	if err := s.WithContext(ctx).Raw(query, tenantID, tenantID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]DanglingSourceIdentity, 0, len(rows))
	for _, row := range rows {
		out = append(out, DanglingSourceIdentity{
			ID: row.ID, TenantID: row.TenantID, DatasetID: row.DatasetID,
			SourceKey: row.SourceKey, LogicalDocumentID: row.LogicalDocumentID,
		})
	}
	return out, nil
}

// DeleteSourceIdentities removes the named mappings. The ids come from
// ListDanglingSourceIdentities, so a caller cannot address a live mapping by typo.
func (s *store) DeleteSourceIdentities(ctx context.Context, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	result := s.WithContext(ctx).Where("id IN ?", ids).Delete(&model.SourceIdentityMap{})
	return result.RowsAffected, result.Error
}

// PurgeOrphanIngestionRemainders removes the three row classes the *product* keeps on
// purpose, for a dataset that is already gone: closed change events (nothing can
// resolve their source again), artifact projections (compilation output for a dataset
// that no longer exists) and knowledge profiles.
//
// It refuses a dataset that still holds an open change event: an open event means the
// queue is holding work for a container nobody can see, and deleting the record of it
// would hide that instead of fixing it — reconcile the dataset, then purge.
func (s *store) PurgeOrphanIngestionRemainders(ctx context.Context, tenantID, datasetID string) (OrphanIngestionRemainders, error) {
	var out OrphanIngestionRemainders
	if tenantID == "" || datasetID == "" {
		return out, nil
	}
	err := s.WithinTransaction(ctx, func(tx Store) error {
		txStore, ok := tx.(*store)
		if !ok {
			return fmt.Errorf("repository: unexpected transaction store %T", tx)
		}
		var open int64
		if err := txStore.WithContext(ctx).Model(&model.ChangeEvent{}).
			Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).
			Where("status NOT IN ?", []string{model.ChangeEventPublished, model.ChangeEventIgnored}).
			Count(&open).Error; err != nil {
			return err
		}
		if open > 0 {
			return fmt.Errorf("dataset %s still has %d open change events; reconcile it instead of purging", datasetID, open)
		}
		events := txStore.WithContext(ctx).
			Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).
			Delete(&model.ChangeEvent{})
		if events.Error != nil {
			return events.Error
		}
		out.ClosedChangeEvents = events.RowsAffected
		projections := txStore.WithContext(ctx).
			Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).
			Delete(&model.ArtifactProjection{})
		if projections.Error != nil {
			return projections.Error
		}
		out.ArtifactProjections = projections.RowsAffected
		profiles := txStore.WithContext(ctx).
			Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).
			Delete(&model.KnowledgeProfile{})
		if profiles.Error != nil {
			return profiles.Error
		}
		out.KnowledgeProfiles = profiles.RowsAffected
		return nil
	})
	return out, err
}
