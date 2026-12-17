package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// The producer for `rgx_document_version` (doc/419 row 26, doc/418 §6.6).
//
// The table, the service and the three decision endpoints (`supersede`, `restore`,
// `rollback`) have existed since P1a, and nothing in the product wrote a revision:
// `CreateDocumentVersion`'s only callers were tests, and the HTTP surface for
// `/logical-documents/{id}/versions` is GET. The consequence is not cosmetic. A
// deployment ends up with 1281 logical documents and a single document that has a
// revision, because that row was seeded by hand for a drill — so the timeline is
// empty for everything a user can actually open, and a rollback has nothing to
// address. It also means the M1 governance plane's read side (status, citation
// impact, freshness) is exercised only on data no product path can produce.
//
// **Where it registers, and why there.** The ingestion tail, not the scan. `uploadDocumentWithDatasetConfig`
// is the only code in this tree that creates an engine document, and therefore the
// only place where the bytes, their sha256 and the engine document id exist together.
// A scan-side producer would have to re-read the engine document and trust a hash it
// recomputed from parsed text rather than from the bytes that were uploaded; the
// upload side is a `stat` on facts the write itself just established.
//
// **What it does not write.**
//
//   - `processing_stage`: no worker advances it in this build (doc/419 row 8), and a
//     `parsing` stage that never moves would make the publish gate refuse the very
//     revision this registration exists to make publishable.
//   - `supersedes_version`: nothing has been replaced until a publish decision is made.
//     The link is a statement about the *decision*, not about the upload, so the
//     publish path keeps sole ownership of it.
//   - `source_updated_at`: the upload knows when we received bytes, not when the source
//     last changed. Observed and staged are the two timestamps this path can prove.
//
// The provenance columns doc/419 row 8 asks for are written here, because this is where
// the facts are: `embedding_model_version`, `model_config_snapshot_json` and
// `mapping_version` are what the engine configuration and the mapping tag said at the
// moment the bytes were handed over, and `indexed_at` is written by the activation half
// (ingested_revision_activation.go) at the moment the engine reports the parse done.
//
// The revision starts as `draft` for the same reason: ingestion puts bytes in the
// engine, and only a publish decision puts a revision online.

// ingestedRevision is one ingestion outcome, stated as the facts the registration
// needs. It is a struct rather than eight parameters because `DatasetID` and
// `SourceKey` and `EngineDocumentID` and `ContentHash` are all strings that would be
// swapped silently at a call site.
type ingestedRevision struct {
	TenantID         string
	DatasetID        string
	SourceKey        string
	Name             string
	EngineDocumentID string
	ContentHash      string
	UploaderID       string
	Revision         int64
	// EngineConfig is the dataset configuration the engine parsed this document under,
	// as the upload read it. Nil is a caller that had none — the provenance columns then
	// stay empty, which is the sentence "nobody recorded this", not a guess.
	EngineConfig *ragflow.DatasetConfig
	// MappingTag is the tag the upload carried (`map=<n>;model=<n>;rnd=…;canon=…`). The
	// mapping and renderer version columns are parsed out of it rather than threaded
	// alongside it, so the three can never disagree about which mapping produced the bytes.
	MappingTag string
	// ParserPolicyHash is the parse-policy hash the upload decided "is this the same
	// revision" with. It is stored on the revision as well, because the ledger answers
	// that question about the *source* and the revision answers it about the *bytes*: after
	// a dataset's parse policy changes, "which policy produced this revision" is only
	// answerable from the row that was written under it.
	ParserPolicyHash string
}

// modelConfigSnapshot is the JSON recorded in `model_config_snapshot_json`.
//
// It is what makes a revision reproducible after the dataset has moved on: the embedding
// model, the parse method and the parser config are the three inputs that decide what the
// engine's chunks are. Rendered from a fixed struct (never a map), so the column is stable
// byte-for-byte for the same configuration — a map would reorder keys and make two
// identical configurations look different.
type modelConfigSnapshot struct {
	EmbeddingModel string                 `json:"embedding_model,omitempty"`
	ParseMethod    string                 `json:"parse_method,omitempty"`
	ParserConfig   map[string]interface{} `json:"parser_config,omitempty"`
}

func ingestedModelConfigSnapshot(config *ragflow.DatasetConfig) string {
	if config == nil {
		return ""
	}
	snapshot := modelConfigSnapshot{
		EmbeddingModel: strings.TrimSpace(config.EmbeddingModel),
		ParseMethod:    config.ParseMethod(),
		ParserConfig:   config.ParserConfig,
	}
	if snapshot.EmbeddingModel == "" && snapshot.ParseMethod == "" && len(snapshot.ParserConfig) == 0 {
		return ""
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		// A parser config that cannot be marshalled is a configuration the engine sent in
		// a shape we do not understand. Recording nothing reads as "not recorded";
		// recording a half-object would read as a complete answer.
		return ""
	}
	return string(encoded)
}

// rendererVersionFromTag reads `rnd=<v>` out of a mapping tag: which renderer turned the
// source's records into these bytes. Empty tag, empty answer — no renderer produced a hand
// upload.
func rendererVersionFromTag(tag string) string {
	for _, part := range strings.Split(tag, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || key != "rnd" {
			continue
		}
		version := strings.TrimSpace(value)
		if len(version) > 32 {
			// The column is `size:32`; a longer tag is a caller that built it by hand.
			return ""
		}
		return version
	}
	return ""
}

// modelVersionFromTag reads `model=<n>`: the knowledge-model version the mapping
// rendered against. It is the tag's other version on purpose — the knowledge model decides
// what the bytes *mean*, so a model bump has to invalidate a revision the same way a
// mapping bump does.
func modelVersionFromTag(tag string) int {
	for _, part := range strings.Split(tag, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || key != "model" {
			continue
		}
		version, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || version < 0 {
			return 0
		}
		return version
	}
	return 0
}

// mappingVersionFromTag reads `map=<n>` out of a mapping tag. An absent or malformed tag
// answers 0, which is "no mapping produced these bytes" — the same value the column's zero
// has for a hand upload.
func mappingVersionFromTag(tag string) int {
	for _, part := range strings.Split(tag, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || key != "map" {
			continue
		}
		version, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || version < 0 {
			return 0
		}
		return version
	}
	return 0
}

// registerIngestedDocumentVersion turns one ingested revision into a governance
// revision: the source identity (and, on its first sighting, the logical document)
// first, then the revision row under it.
//
// It returns an error so the caller can decide what an inability to record history
// means for an upload it has already made durable — see the caller's comment.
func (s *Service) registerIngestedDocumentVersion(ctx context.Context, ingest ingestedRevision) error {
	if strings.TrimSpace(ingest.SourceKey) == "" ||
		strings.TrimSpace(ingest.EngineDocumentID) == "" ||
		strings.TrimSpace(ingest.ContentHash) == "" {
		// Nothing to attach a revision to. A source key is the only key this
		// registration can address a logical document by, and `normalizeIncrementalSourceKey`
		// guarantees one for every upload that reaches here, so this is a guard against a
		// future caller, not a case today.
		return nil
	}
	// The origin is how the mapping came to exist, and the only fact that tells the two
	// ingesters apart is who uploaded: the connector path has its own uploader identity.
	origin := model.SourceIdentityOriginManual
	if ingest.UploaderID == connectorUploader {
		origin = model.SourceIdentityOriginConnector
	}
	identity, err := s.ensureIncrementalSourceIdentity(
		ctx, ingest.TenantID, ingest.DatasetID, ingest.SourceKey, ingest.Name, origin,
	)
	if err != nil {
		return err
	}
	if identity == nil {
		return nil
	}
	now := time.Now().UTC()
	// Read once so the provenance fields below need no second guard: an upload path that
	// had no configuration records nothing.
	engineConfig := ingest.EngineConfig
	if engineConfig == nil {
		engineConfig = &ragflow.DatasetConfig{}
	}
	_, _, err = s.CreateDocumentVersion(ctx, ingest.TenantID, identity.LogicalDocumentID, ingest.UploaderID, DocumentVersionInput{
		RAGFlowDocumentID: ingest.EngineDocumentID,
		ContentHash:       ingest.ContentHash,
		EffectiveFrom:     now,
		// The summary is what the timeline shows next to a revision nobody has published
		// yet, so it says how the row came to exist rather than pretending to describe a
		// change ("updated title"): the previous bytes are not something this path read.
		ChangeSummary: fmt.Sprintf("%s %s 第 %d 次修订", ingestedRevisionSummaryPrefix, ingest.SourceKey, ingest.Revision),
		ObservedAt:    &now,
		StagedAt:      &now,
		// doc/419 row 8: what the bytes were embedded and parsed under, recorded by the
		// one path that read the configuration as it handed them over.
		EmbeddingModelVersion:   strings.TrimSpace(engineConfig.EmbeddingModel),
		ModelConfigSnapshotJSON: ingestedModelConfigSnapshot(ingest.EngineConfig),
		MappingVersion:          mappingVersionFromTag(ingest.MappingTag),
		RendererVersion:         rendererVersionFromTag(ingest.MappingTag),
		KnowledgeModelVersion:   modelVersionFromTag(ingest.MappingTag),
		ParserPolicyHash:        strings.TrimSpace(ingest.ParserPolicyHash),
	})
	return err
}

// ingestedRevisionSummaryPrefix keeps the sentence stable for the timeline and for
// the tests that assert a registered revision is recognizable as an ingested one.
const ingestedRevisionSummaryPrefix = "摄取登记：源"
