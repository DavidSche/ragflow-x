package service

// ScenarioID: SC-306-P1A
//
// doc/306 P1a / S45: "旧 revision 占满 Top-K 时仍应补足". These cases pin the two
// halves of that sentence separately, because a filter that drops too little and a
// filter that drops the right rows but forgets recall both look green under a single
// "no old chunk came back" assertion.
//
// Control experiment (run by hand, recorded in doc/355):
//   change `keeps` to `return true`            → TestDefaultRetrievalKeepsOnlyActiveRevision fails
//   drop the over-fetch retry (return after 1)  → the same test fails on "3 active chunks"
//   treat ungoverned as superseded              → TestActiveFilterKeepsUngovernedContent fails

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// activeVersionProvider answers with the chunks that fit the page size it was asked
// for, so the over-fetch cascade is observable as a real second request instead of a
// mocked shortcut. Page 1 (small) is deliberately all old revision.
type activeVersionProvider struct {
	*ragflow.Mock
	mu   sync.Mutex
	reqs []ragflow.RetrieveDatasetsRequest
	page func(req ragflow.RetrieveDatasetsRequest) []map[string]interface{}
}

func (p *activeVersionProvider) RetrieveDatasets(
	_ context.Context, req ragflow.RetrieveDatasetsRequest,
) (*ragflow.RetrieveDatasetsResult, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	chunks := p.page(req)
	return &ragflow.RetrieveDatasetsResult{Chunks: chunks, Total: int64(len(chunks))}, nil
}

func (p *activeVersionProvider) requests() []ragflow.RetrieveDatasetsRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]ragflow.RetrieveDatasetsRequest(nil), p.reqs...)
}

func chunkOf(ragflowDocumentID, content string) map[string]interface{} {
	return map[string]interface{}{
		"id": id.New(), "document_id": ragflowDocumentID, "content": content, "similarity": 0.9,
	}
}

func TestKnowledgeActiveVersionScopeKeepsActiveAndUngoverned(t *testing.T) {
	scope := newKnowledgeActiveVersionScope([]model.DocumentVersion{
		{RAGFlowDocumentID: "rf-active", Status: model.DocumentVersionActive},
		{RAGFlowDocumentID: "rf-superseded", Status: model.DocumentVersionSuperseded},
		{RAGFlowDocumentID: "rf-publishing", Status: model.DocumentVersionPublishing},
		{RAGFlowDocumentID: "rf-draft", Status: model.DocumentVersionDraft},
		{RAGFlowDocumentID: "", Status: model.DocumentVersionDraft},
	})

	cases := []struct {
		documentID string
		want       bool
		why        string
	}{
		{"rf-active", true, "the current revision is the only version allowed to answer"},
		{"rf-superseded", false, "a superseded revision is still an engine document and still ranks"},
		{"rf-publishing", false, "a revision mid-publish must not leak into a default answer"},
		{"rf-draft", false, "a draft that already has an engine id is governed, not legacy"},
		{"rf-legacy", true, "content ingested before version tracking has no row; dropping it empties the answer"},
		{"", true, "a chunk without a document_id cannot be judged and is passed through"},
	}
	for _, tc := range cases {
		if got := scope.keeps(tc.documentID); got != tc.want {
			t.Errorf("keeps(%q) = %v, want %v (%s)", tc.documentID, got, tc.want, tc.why)
		}
	}

	// A nil scope is the history/exception path: nothing is dropped, and the returned
	// slice must not be a filtered copy (callers treat it as the engine's own page).
	chunks := []map[string]interface{}{chunkOf("rf-superseded", "old")}
	verdict := (*knowledgeActiveVersionScope)(nil).apply(chunks)
	if len(verdict.Kept) != 1 || verdict.ActiveDropped != 0 || verdict.ACLDropped != 0 {
		t.Fatalf("nil scope filtered: kept=%d active=%d acl=%d",
			len(verdict.Kept), verdict.ActiveDropped, verdict.ACLDropped)
	}
}

func TestDefaultRetrievalKeepsOnlyActiveRevisionAndRefillsThePage(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	tenant, user, project := id.New(), id.New(), id.New()
	datasetID := createKnowledgeStrategyDataset(t, svc, tenant, project)

	dataset, err := svc.Store.GetDatasetLink(ctx, tenant, datasetID)
	if err != nil || dataset == nil {
		t.Fatalf("load dataset link: %v %v", dataset, err)
	}
	const oldDoc, newDoc = "rf-doc-v1", "rf-doc-v2"
	logical := &model.LogicalDocument{
		ID: id.New(), TenantID: tenant, DatasetID: datasetID, Name: "handbook.md",
		CreatedBy: user, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateLogicalDocument(ctx, logical); err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	for _, version := range []*model.DocumentVersion{
		{
			ID: id.New(), TenantID: tenant, LogicalDocumentID: logical.ID,
			RAGFlowDocumentID: oldDoc, Version: 1, Status: model.DocumentVersionSuperseded,
			EffectiveFrom: time.Now().UTC().Add(-time.Hour), ContentHash: "hash-v1", CreatedBy: user,
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		},
		{
			ID: id.New(), TenantID: tenant, LogicalDocumentID: logical.ID,
			RAGFlowDocumentID: newDoc, Version: 2, Status: model.DocumentVersionActive,
			EffectiveFrom: time.Now().UTC(), ContentHash: "hash-v2", CreatedBy: user,
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		},
	} {
		if err := svc.Store.CreateDocumentVersion(ctx, version); err != nil {
			t.Fatalf("create document version %d: %v", version.Version, err)
		}
	}

	strategy, err := svc.CreateKnowledgeStrategy(ctx, tenant, user, knowledgeStrategyInput(datasetID, model.KnowledgeStrategySemantic))
	if err != nil {
		t.Fatalf("create knowledge strategy: %v", err)
	}

	provider := &activeVersionProvider{
		Mock: ragflow.NewMock(),
		page: func(req ragflow.RetrieveDatasetsRequest) []map[string]interface{} {
			// The small page is the failing shape from doc/306: the old revision occupies
			// every slot the engine was asked for. Asking for more is the only way to keep
			// recall, because the engine has already cut its own Top-K.
			if req.PageSize <= 3 {
				return []map[string]interface{}{
					chunkOf(oldDoc, "old 1"), chunkOf(oldDoc, "old 2"), chunkOf(oldDoc, "old 3"),
				}
			}
			return []map[string]interface{}{
				chunkOf(oldDoc, "old 1"), chunkOf(oldDoc, "old 2"), chunkOf(oldDoc, "old 3"),
				chunkOf(newDoc, "new 1"), chunkOf(newDoc, "new 2"), chunkOf(newDoc, "new 3"),
			}
		},
	}
	svc.RAGFlow = provider

	pageSize := 3
	execution, err := svc.ExecuteKnowledgeStrategy(ctx, tenant, user, strategy.ID, KnowledgeStrategyRetrieveInput{
		Question: "what is the retention window", PageSize: &pageSize,
	})
	if err != nil {
		t.Fatalf("execute knowledge strategy: %v", err)
	}

	if execution.ActiveVersion == nil || !execution.ActiveVersion.Applied {
		t.Fatalf("active filter did not run: %+v", execution.ActiveVersion)
	}
	if execution.ActiveVersion.Degraded {
		t.Fatalf("active filter reported degraded: %+v", execution.ActiveVersion)
	}
	if !execution.ActiveVersion.OverFetched || execution.ActiveVersion.Rounds != 2 {
		t.Fatalf("expected one over-fetch round, got %+v", execution.ActiveVersion)
	}
	if execution.ActiveVersion.Dropped != 3 {
		t.Fatalf("dropped = %d, want 3 (the three superseded chunks)", execution.ActiveVersion.Dropped)
	}
	if len(execution.Chunks) != 3 {
		t.Fatalf("page was not refilled: %d chunk(s), want 3", len(execution.Chunks))
	}
	for _, chunk := range execution.Chunks {
		if got := valueString(chunk["document_id"]); got != newDoc {
			t.Fatalf("a superseded revision reached the prompt: document_id=%q", got)
		}
	}

	requests := provider.requests()
	if len(requests) != 2 {
		t.Fatalf("retrieval calls = %d, want 2 (initial page + over-fetch)", len(requests))
	}
	if requests[0].PageSize != 3 || requests[1].PageSize != 6 {
		t.Fatalf("page sizes = %d then %d, want 3 then 6", requests[0].PageSize, requests[1].PageSize)
	}
	if requests[1].Question != requests[0].Question || requests[1].Page != requests[0].Page {
		t.Fatalf("over-fetch changed the question: %+v vs %+v", requests[0], requests[1])
	}
}

func TestActiveFilterDoesNotOverFetchWhenTheEngineIsExhausted(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	tenant, user, project := id.New(), id.New(), id.New()
	datasetID := createKnowledgeStrategyDataset(t, svc, tenant, project)
	dataset, err := svc.Store.GetDatasetLink(ctx, tenant, datasetID)
	if err != nil || dataset == nil {
		t.Fatalf("load dataset link: %v %v", dataset, err)
	}
	const oldDoc = "rf-only-old"
	logical := &model.LogicalDocument{
		ID: id.New(), TenantID: tenant, DatasetID: datasetID, Name: "only-old.md",
		CreatedBy: user, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateLogicalDocument(ctx, logical); err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	if err := svc.Store.CreateDocumentVersion(ctx, &model.DocumentVersion{
		ID: id.New(), TenantID: tenant, LogicalDocumentID: logical.ID,
		RAGFlowDocumentID: oldDoc, Version: 1, Status: model.DocumentVersionSuperseded,
		EffectiveFrom: time.Now().UTC().Add(-time.Hour), ContentHash: "hash-old", CreatedBy: user,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("create document version: %v", err)
	}
	strategy, err := svc.CreateKnowledgeStrategy(ctx, tenant, user, knowledgeStrategyInput(datasetID, model.KnowledgeStrategySemantic))
	if err != nil {
		t.Fatalf("create knowledge strategy: %v", err)
	}

	provider := &activeVersionProvider{
		Mock: ragflow.NewMock(),
		page: func(req ragflow.RetrieveDatasetsRequest) []map[string]interface{} {
			// Two rows for a page of three: the engine has nothing else. Asking again
			// would repeat the same page and inflate `rounds` without adding recall.
			return []map[string]interface{}{chunkOf(oldDoc, "old 1"), chunkOf(oldDoc, "old 2")}
		},
	}
	svc.RAGFlow = provider

	pageSize := 3
	execution, err := svc.ExecuteKnowledgeStrategy(ctx, tenant, user, strategy.ID, KnowledgeStrategyRetrieveInput{
		Question: "anything", PageSize: &pageSize,
	})
	if err != nil {
		t.Fatalf("execute knowledge strategy: %v", err)
	}
	if len(execution.Chunks) != 0 {
		t.Fatalf("superseded-only dataset returned %d chunk(s)", len(execution.Chunks))
	}
	if execution.ActiveVersion.OverFetched || execution.ActiveVersion.Rounds != 1 {
		t.Fatalf("over-fetched an exhausted engine: %+v", execution.ActiveVersion)
	}
	if got := len(provider.requests()); got != 1 {
		t.Fatalf("retrieval calls = %d, want 1", got)
	}
}

// TestMergeKnowledgeActiveFiltersAccountsForEveryRetrieval: a trial run and a report
// slice retrieve many times and publish one account. Dropped adds up (each entry is a
// different page); rounds takes the largest (the deepest refill answers "could the
// engine still have given us more"). Merging nil must be a no-op rather than a panic,
// because the report path starts with no filter at all.
func TestMergeKnowledgeActiveFiltersAccountsForEveryRetrieval(t *testing.T) {
	merged := mergeKnowledgeActiveFilters(nil, &KnowledgeActiveFilter{Applied: true, Dropped: 2, Rounds: 1})
	if merged == nil || !merged.Applied || merged.Dropped != 2 {
		t.Fatalf("first merge lost its input: %+v", merged)
	}
	merged = mergeKnowledgeActiveFilters(merged, &KnowledgeActiveFilter{
		Applied: true, Dropped: 3, Rounds: 3, OverFetched: true, Degraded: true,
	})
	if merged.Dropped != 5 || merged.Rounds != 3 || !merged.OverFetched || !merged.Degraded {
		t.Fatalf("merged filter = %+v, want dropped=5 rounds=3 over_fetched degraded", merged)
	}
	if left := mergeKnowledgeActiveFilters(merged, nil); left != merged {
		t.Fatalf("merging nil changed the account: %+v", left)
	}
}

// TestLoadActiveVersionScopeForDatasetsMergesEveryBinding: the report and the trial
// run bind many datasets, and a rule applied to half of them is not a rule. The merged
// scope must know every binding's rows, and a dataset listed twice must not double-count
// its own.
func TestLoadActiveVersionScopeForDatasetsMergesEveryBinding(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	tenant, user, project := id.New(), id.New(), id.New()
	first := createKnowledgeStrategyDatasetNamed(t, svc, tenant, project, "Handbook A")
	second := createKnowledgeStrategyDatasetNamed(t, svc, tenant, project, "Handbook B")

	const oldDoc, newDoc, otherOld, otherNew = "rf-a-v1", "rf-a-v2", "rf-b-v1", "rf-b-v2"
	for datasetID, pair := range map[string][3]string{
		first:  {oldDoc, newDoc, "handbook-a.md"},
		second: {otherOld, otherNew, "handbook-b.md"},
	} {
		logical := &model.LogicalDocument{
			ID: id.New(), TenantID: tenant, DatasetID: datasetID, Name: pair[2],
			CreatedBy: user, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		}
		if err := svc.Store.CreateLogicalDocument(ctx, logical); err != nil {
			t.Fatalf("create logical document: %v", err)
		}
		for index, version := range []struct {
			documentID string
			status     string
			version    int
		}{{pair[0], model.DocumentVersionSuperseded, 1}, {pair[1], model.DocumentVersionActive, 2}} {
			if err := svc.Store.CreateDocumentVersion(ctx, &model.DocumentVersion{
				ID: id.New(), TenantID: tenant, LogicalDocumentID: logical.ID,
				RAGFlowDocumentID: version.documentID, Version: int64(version.version), Status: version.status,
				EffectiveFrom: time.Now().UTC().Add(time.Duration(index-1) * time.Hour),
				ContentHash:   version.documentID, CreatedBy: user,
				CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
			}); err != nil {
				t.Fatalf("create document version: %v", err)
			}
		}
	}

	scope, err := svc.loadKnowledgeActiveVersionScopeForDatasets(ctx, tenant, []string{first, second, first, ""}, "")
	if err != nil {
		t.Fatalf("load scope: %v", err)
	}
	for _, documentID := range []string{newDoc, otherNew} {
		if !scope.keeps(documentID) {
			t.Fatalf("active revision %q was dropped from the merged scope", documentID)
		}
	}
	for _, documentID := range []string{oldDoc, otherOld} {
		if scope.keeps(documentID) {
			t.Fatalf("superseded revision %q survived the merged scope", documentID)
		}
	}
	if verdict := scope.apply([]map[string]interface{}{
		chunkOf(oldDoc, "a old"), chunkOf(newDoc, "a new"),
		chunkOf(otherOld, "b old"), chunkOf(otherNew, "b new"),
	}); len(verdict.Kept) != 2 || verdict.ActiveDropped != 2 {
		t.Fatalf("merged scope filtered %d chunk(s), kept %d, want 2 dropped",
			verdict.ActiveDropped, len(verdict.Kept))
	}
}

// TestActiveFilterFiltersTheSinglePageWhenNoWidthWasAsked: the report path inherits
// the template's `top_k`, which may be zero ("let the engine choose"). Over-fetching
// against an unknown width would invent a request the caller never built, so that
// path filters one page and stops — and says so with rounds=1, over_fetched=false.
func TestActiveFilterFiltersTheSinglePageWhenNoWidthWasAsked(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	scope := newKnowledgeActiveVersionScope([]model.DocumentVersion{
		{RAGFlowDocumentID: "rf-old", Status: model.DocumentVersionSuperseded},
		{RAGFlowDocumentID: "rf-new", Status: model.DocumentVersionActive},
	})
	provider := &activeVersionProvider{
		Mock: ragflow.NewMock(),
		page: func(ragflow.RetrieveDatasetsRequest) []map[string]interface{} {
			return []map[string]interface{}{chunkOf("rf-old", "old"), chunkOf("rf-new", "new")}
		},
	}
	svc.RAGFlow = provider

	result, filter, err := svc.retrieveWithActiveVersions(ctx, scope, 0, func(size int) ragflow.RetrieveDatasetsRequest {
		return ragflow.RetrieveDatasetsRequest{DatasetIDs: []string{"ds"}, Question: "q", PageSize: size}
	})
	if err != nil {
		t.Fatalf("retrieve: %v", err)
	}
	if len(provider.requests()) != 1 {
		t.Fatalf("retrieval calls = %d, want exactly 1 (no width to refill against)", len(provider.requests()))
	}
	if filter.Rounds != 1 || filter.OverFetched || filter.Dropped != 1 {
		t.Fatalf("filter = %+v, want rounds=1 over_fetched=false dropped=1", filter)
	}
	if len(result.Chunks) != 1 || valueString(result.Chunks[0]["document_id"]) != "rf-new" {
		t.Fatalf("single page not filtered to the active revision: %+v", result.Chunks)
	}
	if result.Total != 1 {
		t.Fatalf("total = %d, want 1 (the answer's own width, not the engine's)", result.Total)
	}
}

// TestTrialCaseAnswersFromTheActiveRevisionAndReportsTheCost: the trial run is a
// diagnostic record, so its rows must be produced from the same revision a user gets
// and its summary must say how many superseded rows that cost. A case that silently
// kept the old revision would make a "worst-case" score a lie about the product.
func TestTrialCaseAnswersFromTheActiveRevisionAndReportsTheCost(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	const oldDoc, newDoc = "rf-trial-v1", "rf-trial-v2"
	provider := &activeVersionProvider{
		Mock: ragflow.NewMock(),
		page: func(req ragflow.RetrieveDatasetsRequest) []map[string]interface{} {
			if req.PageSize <= 2 {
				return []map[string]interface{}{chunkOf(oldDoc, "old 1"), chunkOf(oldDoc, "old 2")}
			}
			return []map[string]interface{}{
				chunkOf(oldDoc, "old 1"), chunkOf(oldDoc, "old 2"),
				chunkOf(newDoc, "new 1"), chunkOf(newDoc, "new 2"),
			}
		},
	}
	svc.RAGFlow = provider
	scope := newKnowledgeActiveVersionScope([]model.DocumentVersion{
		{RAGFlowDocumentID: oldDoc, Status: model.DocumentVersionSuperseded},
		{RAGFlowDocumentID: newDoc, Status: model.DocumentVersionActive},
	})
	run := &model.TrialRun{ID: id.New(), TenantID: id.New()}
	item := model.EvalCase{ID: id.New(), Question: "what changed", ExpectedCitationDocIDs: newDoc}
	snapshot := TrialAuthoringSnapshot{DatasetIDs: []string{"ds-trial"}, SimilarityThreshold: 0.2}

	row, filter := svc.executeTrialCase(ctx, run, snapshot, "", item,
		map[string]*knowledgeActiveVersionScope{"ds-trial": scope})
	if row.ErrorCode != "" {
		t.Fatalf("trial case failed: %+v", row)
	}
	if filter == nil || !filter.Applied || filter.Dropped != 2 || !filter.OverFetched {
		t.Fatalf("filter = %+v, want applied dropped=2 over_fetched", filter)
	}
	if row.HitAtK == nil || *row.HitAtK != 1 {
		t.Fatalf("expected the active revision to be hit: %+v", row)
	}
	for _, req := range provider.requests() {
		if len(req.DatasetIDs) != 1 || req.DatasetIDs[0] != "ds-trial" {
			t.Fatalf("trial case queried the wrong dataset: %+v", req)
		}
	}
}

// TestActiveFilterSaysPartialOnlyWhenItNarrowedTheAnswer pins doc/306 S45's
// "不足时 partial=true" to both halves of the sentence. A page that was refilled is
// not partial; a small corpus is not partial; only "we removed rows and still came
// back short of the width the caller asked for" is.
func TestActiveFilterSaysPartialOnlyWhenItNarrowedTheAnswer(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	scope := newKnowledgeActiveVersionScope([]model.DocumentVersion{
		{RAGFlowDocumentID: "rf-old", Status: model.DocumentVersionSuperseded},
		{RAGFlowDocumentID: "rf-new", Status: model.DocumentVersionActive},
	})

	build := func(size int) ragflow.RetrieveDatasetsRequest {
		return ragflow.RetrieveDatasetsRequest{DatasetIDs: []string{"ds"}, Question: "q", PageSize: size}
	}

	// Narrowed: the engine keeps returning the same four rows however wide the page is,
	// so the active revision alone can never fill a page of four.
	narrowed := &activeVersionProvider{
		Mock: ragflow.NewMock(),
		page: func(ragflow.RetrieveDatasetsRequest) []map[string]interface{} {
			return []map[string]interface{}{
				chunkOf("rf-old", "old 1"), chunkOf("rf-old", "old 2"), chunkOf("rf-old", "old 3"),
				chunkOf("rf-new", "new 1"),
			}
		},
	}
	svc.RAGFlow = narrowed
	result, filter, err := svc.retrieveWithActiveVersions(ctx, scope, 4, build)
	if err != nil {
		t.Fatalf("retrieve: %v", err)
	}
	if !filter.Partial {
		t.Fatalf("filter = %+v, want partial: three of four rows were superseded and the page never refilled", filter)
	}
	if result.Total != 1 || len(result.Chunks) != 1 {
		t.Fatalf("total = %d, chunks = %d, want 1", result.Total, len(result.Chunks))
	}

	// Refilled: the second request finds enough, so the answer is not partial even
	// though rows were dropped on the way.
	refilled := &activeVersionProvider{
		Mock: ragflow.NewMock(),
		page: func(req ragflow.RetrieveDatasetsRequest) []map[string]interface{} {
			if req.PageSize <= 2 {
				return []map[string]interface{}{chunkOf("rf-old", "old 1"), chunkOf("rf-old", "old 2")}
			}
			return []map[string]interface{}{
				chunkOf("rf-old", "old 1"), chunkOf("rf-old", "old 2"),
				chunkOf("rf-new", "new 1"), chunkOf("rf-new", "new 2"),
			}
		},
	}
	svc.RAGFlow = refilled
	if _, filter, err = svc.retrieveWithActiveVersions(ctx, scope, 2, build); err != nil {
		t.Fatalf("retrieve: %v", err)
	}
	if filter.Partial {
		t.Fatalf("filter = %+v, want partial=false: the over-fetch refilled the page", filter)
	}

	// Small corpus, nothing dropped: three active chunks for a page of four is the
	// engine's ceiling, not a filtering failure.
	small := &activeVersionProvider{
		Mock: ragflow.NewMock(),
		page: func(ragflow.RetrieveDatasetsRequest) []map[string]interface{} {
			return []map[string]interface{}{
				chunkOf("rf-new", "new 1"), chunkOf("rf-new", "new 2"), chunkOf("rf-new", "new 3"),
			}
		},
	}
	svc.RAGFlow = small
	if _, filter, err = svc.retrieveWithActiveVersions(ctx, scope, 4, build); err != nil {
		t.Fatalf("retrieve: %v", err)
	}
	if filter.Partial {
		t.Fatalf("filter = %+v, want partial=false: nothing was dropped, the corpus is just small", filter)
	}
}

// TestActiveScopeFollowsASwitchOfTheActivePointer is S45's fourth clause: "CAS 切换
// 前后并发检索符合 DB active 事实". There is no cache in this path by construction, and
// this case is the reader that would notice if one appeared: the second read must
// answer from the rows as they are now, without any invalidation step.
func TestActiveScopeFollowsASwitchOfTheActivePointer(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	tenant, user, project := id.New(), id.New(), id.New()
	datasetID := createKnowledgeStrategyDataset(t, svc, tenant, project)
	now := time.Now().UTC()
	logical := &model.LogicalDocument{
		ID: id.New(), TenantID: tenant, DatasetID: datasetID, Name: "handbook.md",
		CreatedBy: user, CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateLogicalDocument(ctx, logical); err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	versions := []*model.DocumentVersion{
		{
			ID: id.New(), TenantID: tenant, LogicalDocumentID: logical.ID,
			RAGFlowDocumentID: "rf-prev", Version: 1, Status: model.DocumentVersionActive,
			EffectiveFrom: now.Add(-time.Hour), ContentHash: "hash-1", CreatedBy: user,
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: id.New(), TenantID: tenant, LogicalDocumentID: logical.ID,
			RAGFlowDocumentID: "rf-next", Version: 2, Status: model.DocumentVersionPublishing,
			EffectiveFrom: now, ContentHash: "hash-2", CreatedBy: user,
			CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, version := range versions {
		if err := svc.Store.CreateDocumentVersion(ctx, version); err != nil {
			t.Fatalf("create document version %d: %v", version.Version, err)
		}
	}

	before, err := svc.loadKnowledgeActiveVersionScope(ctx, tenant, datasetID, "")
	if err != nil {
		t.Fatalf("load scope: %v", err)
	}
	if !before.keeps("rf-prev") || before.keeps("rf-next") {
		t.Fatalf("before the switch: prev kept=%v next kept=%v, want true/false",
			before.keeps("rf-prev"), before.keeps("rf-next"))
	}

	// The publish path's CAS, in the two steps it really happens in.
	if ok, err := svc.Store.UpdateDocumentVersionStatus(ctx, tenant, versions[0].ID, model.DocumentVersionActive, model.DocumentVersionSuperseded); err != nil || !ok {
		t.Fatalf("supersede previous: ok=%v err=%v", ok, err)
	}
	if ok, err := svc.Store.UpdateDocumentVersionStatus(ctx, tenant, versions[1].ID, model.DocumentVersionPublishing, model.DocumentVersionActive); err != nil || !ok {
		t.Fatalf("activate next: ok=%v err=%v", ok, err)
	}

	after, err := svc.loadKnowledgeActiveVersionScope(ctx, tenant, datasetID, "")
	if err != nil {
		t.Fatalf("reload scope: %v", err)
	}
	if after.keeps("rf-prev") || !after.keeps("rf-next") {
		t.Fatalf("after the switch: prev kept=%v next kept=%v, want false/true — the guard read a stale fact",
			after.keeps("rf-prev"), after.keeps("rf-next"))
	}
}
