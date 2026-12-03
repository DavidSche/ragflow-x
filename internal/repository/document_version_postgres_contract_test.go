package repository

// PostgreSQL contract for the query the default retrieval filter is built on
// (doc/306 P1a, doc/355). SQLite already exercises the same JOIN through the service
// tests; this contract exists because the two things that can go wrong here are
// database facts, not service facts:
//
//  1. the JOIN's tenant predicate is what keeps one workspace's active revision from
//     filtering another workspace's answer — a `WHERE tenant_id` that only applies to
//     `v` would still join `d` across tenants;
//  2. *every* status must come back. A draft that already holds an engine document id
//     is governed (the filter must drop it), and a query that only returned `active`
//     rows would classify that draft as legacy content and pass it through.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func TestPostgresListDocumentVersionsByDatasetScopesEveryStatusAndTenant(t *testing.T) {
	store := newPostgresContractStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	const (
		tenantA = "tenant-a-document-versions"
		tenantB = "tenant-b-document-versions"
		dataset = "dataset-shared-name"
		other   = "dataset-other"
	)
	createLogical := func(tenantID, logicalID, datasetID, name string) {
		t.Helper()
		if err := store.CreateLogicalDocument(ctx, &model.LogicalDocument{
			ID: logicalID, TenantID: tenantID, DatasetID: datasetID, Name: name,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("create logical document %s: %v", logicalID, err)
		}
	}
	createVersion := func(tenantID, logicalID, engineID, status, hash string, version int64) {
		t.Helper()
		if err := store.CreateDocumentVersion(ctx, &model.DocumentVersion{
			ID: id.New(), TenantID: tenantID, LogicalDocumentID: logicalID,
			RAGFlowDocumentID: engineID, Version: version, Status: status,
			EffectiveFrom: now.Add(-time.Duration(version) * time.Hour),
			ContentHash:   hash, CreatedBy: "contract", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("create document version %s/%d: %v", logicalID, version, err)
		}
	}

	// Tenant A, `dataset`: one document with a superseded + active pair, and one whose
	// only revision is a draft that already reached the engine.
	createLogical(tenantA, "logical-a-1", dataset, "policy-v1.md")
	createVersion(tenantA, "logical-a-1", "engine-a-1-v1", model.DocumentVersionSuperseded, "hash-a-1-v1", 1)
	createVersion(tenantA, "logical-a-1", "engine-a-1-v2", model.DocumentVersionActive, "hash-a-1-v2", 2)
	createLogical(tenantA, "logical-a-2", dataset, "draft.md")
	createVersion(tenantA, "logical-a-2", "engine-a-2-v1", model.DocumentVersionDraft, "hash-a-2-v1", 1)
	// Tenant A, a different dataset: must not leak into the query above.
	createLogical(tenantA, "logical-a-3", other, "other.md")
	createVersion(tenantA, "logical-a-3", "engine-a-3-v1", model.DocumentVersionActive, "hash-a-3-v1", 1)
	// Tenant B reuses the same `dataset_id` string. `rgx_logical_document.dataset_id`
	// carries no cross-table constraint, so this shape is reachable and is exactly the
	// one a tenant-only or dataset-only predicate would get wrong.
	createLogical(tenantB, "logical-b-1", dataset, "tenant-b.md")
	createVersion(tenantB, "logical-b-1", "engine-b-1-v1", model.DocumentVersionActive, "hash-b-1-v1", 1)
	// An orphan version whose logical document does not exist: the INNER JOIN must drop
	// it rather than return a row whose dataset nobody can name.
	createVersion(tenantA, "logical-missing", "engine-orphan-v1", model.DocumentVersionActive, "hash-orphan", 1)

	rows, err := store.ListDocumentVersionsByDataset(ctx, tenantA, dataset)
	if err != nil {
		t.Fatalf("list document versions by dataset: %v", err)
	}
	want := []struct {
		logicalID string
		version   int64
		status    string
	}{
		{"logical-a-1", 1, model.DocumentVersionSuperseded},
		{"logical-a-1", 2, model.DocumentVersionActive},
		{"logical-a-2", 1, model.DocumentVersionDraft},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %d, want %d (all statuses of one tenant/dataset): %+v", len(rows), len(want), rows)
	}
	for index, expected := range want {
		row := rows[index]
		if row.LogicalDocumentID != expected.logicalID || row.Version != expected.version ||
			row.Status != expected.status || row.TenantID != tenantA {
			t.Fatalf("row %d = %s/v%d/%s/%s, want %s/v%d/%s/%s", index,
				row.LogicalDocumentID, row.Version, row.Status, row.TenantID,
				expected.logicalID, expected.version, expected.status, tenantA)
		}
	}

	// The same dataset id, asked for by its other owner, answers with that owner's row
	// only. This is the assertion that would fail if the JOIN dropped its tenant half.
	otherRows, err := store.ListDocumentVersionsByDataset(ctx, tenantB, dataset)
	if err != nil {
		t.Fatalf("list tenant B versions: %v", err)
	}
	if len(otherRows) != 1 || otherRows[0].LogicalDocumentID != "logical-b-1" {
		t.Fatalf("tenant B rows = %+v, want only logical-b-1", otherRows)
	}

	// A dataset with no governed document is an empty answer, not an error: the filter
	// treats "no rows" as "nothing is governed here" (doc/355 §未受治理).
	empty, err := store.ListDocumentVersionsByDataset(ctx, tenantA, "dataset-without-versions")
	if err != nil {
		t.Fatalf("list empty dataset: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("ungoverned dataset returned %d row(s): %+v", len(empty), empty)
	}
}
