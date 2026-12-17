package service

// doc/419 row 8, the columns that have a real upstream.
//
// Row 8's rule is that a column may only be filled by the writer that actually knows the
// fact, and each filled column needs one case that writes it and reads it back. These are
// the four: what the revision was embedded and parsed under (recorded by the upload, which
// is the only frame that read the dataset configuration), which mapping produced it (parsed
// out of the mapping tag the upload carried), and when the engine finished indexing it
// (stamped by the activation half, from the parse it just read as done).

import (
	"encoding/json"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// TestAnIngestedRevisionRecordsWhatItWasEmbeddedAndParsedUnder is the write-and-read-back
// case for `embedding_model_version`, `model_config_snapshot_json` and `mapping_version`.
func TestAnIngestedRevisionRecordsWhatItWasEmbeddedAndParsedUnder(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	mock, ok := svc.RAGFlow.(*ragflow.Mock)
	if !ok {
		t.Fatalf("the fixture is expected to run on the in-memory engine")
	}
	mock.SeedDatasetConfig(dataset.RAGFlowDatasetID, ragflow.DatasetConfig{
		ChunkMethod:    "naive",
		EmbeddingModel: "bge-m3@v2",
		ParserConfig:   map[string]interface{}{"chunk_token_num": float64(256)},
	})
	tag := "map=7;model=2;rnd=v1;canon=v1"

	document, err := svc.UploadDocumentWithMappedSourceKey(ctx, tenant.ID, dataset.ID, "admin",
		"policy.md", "connector:policy:provenance", tag, []byte("bytes with a configuration"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	version := registeredRevision(t, svc, ctx, tenant.ID, document.ID)
	if version.EmbeddingModelVersion != "bge-m3@v2" {
		t.Fatalf("the revision must name the model its bytes were embedded with: %q", version.EmbeddingModelVersion)
	}
	if version.MappingVersion != 7 {
		t.Fatalf("the mapping version comes from the tag the upload carried: %d (tag %q)", version.MappingVersion, tag)
	}
	// The snapshot is the configuration itself, so it has to survive a round trip: a
	// reader asking "what would reproduce these chunks" reads a JSON object, not a hash.
	var snapshot modelConfigSnapshot
	if err := json.Unmarshal([]byte(version.ModelConfigSnapshotJSON), &snapshot); err != nil {
		t.Fatalf("the model config snapshot must be readable JSON (%q): %v", version.ModelConfigSnapshotJSON, err)
	}
	if snapshot.EmbeddingModel != "bge-m3@v2" || snapshot.ParseMethod != "naive" {
		t.Fatalf("the snapshot must carry the embedding model and parse method: %+v", snapshot)
	}
	if tokens, ok := snapshot.ParserConfig["chunk_token_num"].(float64); !ok || tokens != 256 {
		t.Fatalf("the snapshot must carry the parser config the engine parsed with: %+v", snapshot.ParserConfig)
	}

	// The same bytes under the same tag are the same revision — so the columns must also
	// survive the unchanged path, where no second row is written.
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if _, err := svc.UploadDocumentWithMappedSourceKey(ctx, tenant.ID, dataset.ID, "admin",
		"policy.md", "connector:policy:provenance", tag, []byte("bytes with a configuration")); err != nil {
		t.Fatalf("re-upload: %v", err)
	}
	logicalID := logicalDocumentForSource(t, svc, ctx, tenant.ID, dataset.ID, "connector:policy:provenance")
	if got := countVersions(t, svc, ctx, tenant.ID, logicalID); got != 1 {
		t.Fatalf("an unchanged re-upload is not a new revision, got %d rows", got)
	}
}

// TestAnUploadWithoutAConfigurationDoesNotClaimOne keeps the columns honest in the other
// direction: a dataset whose engine states nothing gets empty provenance, which reads as
// "not recorded" — never as a fabricated default.
func TestAnUploadWithoutAConfigurationDoesNotClaimOne(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin",
		"policy.md", "connector:policy:no-config", []byte("plain bytes"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	version := registeredRevision(t, svc, ctx, tenant.ID, document.ID)
	if version.EmbeddingModelVersion != "" || version.MappingVersion != 0 {
		t.Fatalf("nothing recorded a model or a mapping, so the revision claims none: %+v", version)
	}
	// The parse method is the one fact this engine states for every dataset, so the
	// snapshot is present and names it — and names nothing else, because nothing else was
	// recorded.
	if version.ModelConfigSnapshotJSON != `{"parse_method":"naive"}` {
		t.Fatalf("the snapshot must carry exactly the facts the engine stated: %q", version.ModelConfigSnapshotJSON)
	}
}

// TestTheScanStampsIndexedAtWhenTheEngineFinishes is the write-and-read-back case for
// `indexed_at`: it stays empty until somebody observes the parse finishing, and then it
// carries that moment.
func TestTheScanStampsIndexedAtWhenTheEngineFinishes(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin",
		"policy.md", "connector:policy:indexed", []byte("indexed bytes"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	before := registeredRevision(t, svc, ctx, tenant.ID, document.ID)
	if before.IndexedAt != nil {
		t.Fatalf("nobody has seen the parse yet, so indexing has no date: %+v", before)
	}

	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("scan: %v", err)
	}
	after := registeredRevision(t, svc, ctx, tenant.ID, document.ID)
	if after.IndexedAt == nil {
		t.Fatalf("the scan read the parse as done, so the revision is indexed: %+v", after)
	}
	if after.PublishedAt == nil || !after.IndexedAt.Equal(*after.PublishedAt) {
		t.Fatalf("on this path indexing and activation are the same observation: indexed=%v published=%v",
			after.IndexedAt, after.PublishedAt)
	}
	if after.StagedAt == nil || after.IndexedAt.Before(*after.StagedAt) {
		t.Fatalf("indexing cannot precede staging: staged=%v indexed=%v", after.StagedAt, after.IndexedAt)
	}
}
