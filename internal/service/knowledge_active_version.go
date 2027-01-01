package service

// ScenarioID: SC-306-P1A
//
// doc/306 P1a: the default retrieval path had no notion of which revision is
// *current*. `filterKnowledgeChunksForVersion` only ran when the caller asked for
// a specific document version, so a dataset that had ever been re-ingested could
// answer today's question out of last week's text — the old revision was still an
// engine document, still matched, and still ranked. The seven retrieval chains
// named in doc/306 §5 (plain, agent, hybrid+Rerank, streaming, citation, cache,
// history) all have to agree on "active or not" before the chunk reaches a prompt.
//
// The order is fixed by the spec: 召回 → Active → ACL → Rerank → 上下文 → LLM.
// Filtering *after* the engine has already cut the Top-K is therefore not allowed
// to lose recall: if the old revisions filled the page, we ask for more instead of
// returning a short list. That is the whole reason `retrieveWithActiveVersions`
// exists next to the plain filter — the filter alone would silently degrade
// answers, which is a worse failure than not filtering at all.
//
// Two deliberate boundaries:
//   - A chunk whose `document_id` has no `rgx_document_version` row is *kept*.
//     Datasets ingested before version tracking have exactly that shape, and
//     dropping them would empty every default answer. "Not governed" is not
//     "superseded".
//   - This slice does not filter by ACL or staging state (that is P1a's second
//     half) and does not touch the cache key. A caller that resolves an explicit
//     version/as_of still bypasses this: that is the documented history exception.

import (
	"context"
	"fmt"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

const (
	// knowledgeActiveRecallMaxRounds bounds the over-fetch cascade. Three rounds
	// (pageSize → 2x → 4x) recovers a usable page when old revisions crowd the
	// head of the ranking; an unbounded loop would let one pathological dataset
	// turn a read into a scan.
	knowledgeActiveRecallMaxRounds = 3
	// knowledgeActiveRecallMaxPageSize mirrors the engine's documented ceiling for
	// a single retrieval page. Over-fetch never asks for more than the engine can
	// return, because "asked for 400, got 100" would read as recall exhaustion.
	knowledgeActiveRecallMaxPageSize = 100
)

// KnowledgeActiveFilter is the machine-readable account of what the active-version
// step did on one execution. It is a counter, not a verdict: `applied=false` with
// `degraded=true` says "the guard could not read its facts, the answer was served
// unfiltered" so a reader never mistakes a fail-open for a clean pass.
type KnowledgeActiveFilter struct {
	Applied  bool `json:"applied"`
	Degraded bool `json:"degraded"`
	Dropped  int  `json:"dropped"`
	// Partial means the caller got a narrower page than it asked for *because*
	// superseded rows were removed — doc/306 S45's "不足时 partial=true". It needs
	// both halves: a three-chunk dataset that returns three chunks is not partial,
	// and a page that was refilled is not either. Without the `dropped > 0` half,
	// every small corpus would be flagged as a filtering failure.
	Partial     bool `json:"partial,omitempty"`
	OverFetched bool `json:"over_fetched"`
	Rounds      int  `json:"rounds"`
	// ACLDropped is the second half of the same page: rows the permission
	// projection removed. It is counted separately from Dropped because the two
	// facts need different answers — a superseded row is a versioning question, a
	// permission row is an access-incident question — and summing them would make
	// the ACL half invisible in the audit trail.
	ACLDropped int `json:"acl_dropped,omitempty"`
	// ACLPolicyVersion is the generation of the ACL policies that this answer was
	// filtered by (doc/306 §8.5). Nothing here caches retrieval results today, so it
	// travels in the audit detail instead: an incident needs to know which permission
	// revision answered the query, and "we read the table" is not that number.
	ACLPolicyVersion int `json:"acl_policy_version,omitempty"`
}

// knowledgeActiveVersionScope is one dataset's answer to "which engine documents
// may appear in a default context". It is built with a single query per execution
// and then consulted per chunk; a per-chunk query would make retrieval cost grow
// with the page size.
type knowledgeActiveVersionScope struct {
	active   map[string]struct{}
	governed map[string]struct{}
	// acl is the second stage of `召回 → Active → ACL → Rerank`. It lives on the
	// same object because both stages must run inside the *same* over-fetch loop:
	// filtering ACL after the page was refilled for version drops would return a
	// short page for a permission reason and call it recall exhaustion.
	acl *knowledgeACLScope
}

func newKnowledgeActiveVersionScope(versions []model.DocumentVersion) *knowledgeActiveVersionScope {
	scope := &knowledgeActiveVersionScope{
		active:   make(map[string]struct{}, len(versions)),
		governed: make(map[string]struct{}, len(versions)),
	}
	for _, version := range versions {
		if version.RAGFlowDocumentID == "" {
			continue
		}
		scope.governed[version.RAGFlowDocumentID] = struct{}{}
		if version.Status == model.DocumentVersionActive {
			scope.active[version.RAGFlowDocumentID] = struct{}{}
		}
	}
	return scope
}

// keeps answers "may this engine document reach the prompt". A governed document
// that is not the active revision is the exact thing this slice removes; an
// ungoverned one is pre-versioning content and is kept (see the file header).
func (scope *knowledgeActiveVersionScope) keeps(ragflowDocumentID string) bool {
	if scope == nil || ragflowDocumentID == "" {
		return true
	}
	if _, governed := scope.governed[ragflowDocumentID]; !governed {
		return true
	}
	_, active := scope.active[ragflowDocumentID]
	return active
}

// pageVerdict is the per-page account of both stages. Two counters, not one:
// `Dropped` and `ACLDropped` answer different questions, and `Partial` must be
// computed from their sum (a page shortened by a permission check is just as short).
type pageVerdict struct {
	Kept          []map[string]interface{}
	ActiveDropped int
	ACLDropped    int
}

func (scope *knowledgeActiveVersionScope) apply(chunks []map[string]interface{}) pageVerdict {
	if scope == nil {
		return pageVerdict{Kept: chunks}
	}
	kept := make([]map[string]interface{}, 0, len(chunks))
	activeDropped := 0
	for _, chunk := range chunks {
		if scope.keeps(valueString(chunk["document_id"])) {
			kept = append(kept, chunk)
			continue
		}
		activeDropped++
	}
	kept, aclDropped := scope.acl.applyACL(kept)
	return pageVerdict{Kept: kept, ActiveDropped: activeDropped, ACLDropped: aclDropped}
}

// loadKnowledgeActiveVersionScope reads the dataset's revisions once. An error is
// returned rather than swallowed so the caller decides: retrieval fails open with
// `degraded=true` (a read must not die because governance state is unreadable),
// but the fact that it failed is carried into the audit row.
func (s *Service) loadKnowledgeActiveVersionScope(
	ctx context.Context, tenantID, datasetID, principal string,
) (*knowledgeActiveVersionScope, error) {
	return s.loadKnowledgeActiveVersionScopeForDatasets(ctx, tenantID, []string{datasetID}, principal)
}

// loadKnowledgeActiveVersionScopeForDatasets answers the same question for several
// datasets at once: a report binds many, a trial run spans an eval set.
//
// All-or-nothing on purpose. Filtering only the datasets whose version rows could
// be read would make "which bindings were filtered" an invisible variable, and the
// one bit `degraded` could not describe it. Either every binding is judged by the
// same rule, or the answer is served unfiltered and says so.
func (s *Service) loadKnowledgeActiveVersionScopeForDatasets(
	ctx context.Context, tenantID string, datasetIDs []string, principal string,
) (*knowledgeActiveVersionScope, error) {
	versions := make([]model.DocumentVersion, 0, len(datasetIDs)*4)
	seen := make(map[string]struct{}, len(datasetIDs))
	for _, datasetID := range datasetIDs {
		if datasetID == "" {
			continue
		}
		if _, ok := seen[datasetID]; ok {
			continue
		}
		seen[datasetID] = struct{}{}
		found, err := s.Store.ListDocumentVersionsByDataset(ctx, tenantID, datasetID)
		if err != nil {
			return nil, fmt.Errorf("load document versions for active filter (dataset %s): %w", datasetID, err)
		}
		versions = append(versions, found...)
	}
	scope := newKnowledgeActiveVersionScope(versions)
	aclScope, aclErr := s.loadKnowledgeACLScope(ctx, tenantID, datasetIDs, principal)
	if aclErr != nil {
		return nil, aclErr
	}
	scope.acl = aclScope
	return scope, nil
}

// mergeKnowledgeActiveFilters accumulates several retrievals into one account.
// Trial runs and report slices retrieve once per case/section; the summary has to
// describe the whole run, not its last request. `Dropped` adds up here because each
// entry names a different page (unlike the rounds inside one page, where `Dropped` stays
// the last round only).
func mergeKnowledgeActiveFilters(into, add *KnowledgeActiveFilter) *KnowledgeActiveFilter {
	if add == nil {
		return into
	}
	if into == nil {
		return add
	}
	into.Applied = into.Applied || add.Applied
	into.Degraded = into.Degraded || add.Degraded
	into.Dropped += add.Dropped
	into.Partial = into.Partial || add.Partial
	into.OverFetched = into.OverFetched || add.OverFetched
	into.ACLDropped += add.ACLDropped
	if add.ACLPolicyVersion > into.ACLPolicyVersion {
		into.ACLPolicyVersion = add.ACLPolicyVersion
	}
	if add.Rounds > into.Rounds {
		into.Rounds = add.Rounds
	}
	return into
}

// retrieveWithActiveVersions runs one retrieval (or several, when over-fetching)
// and returns the page with superseded revisions removed.
//
// `build` is called with the page size to ask for, so the retry reuses the exact
// request the first call built (strategy type, pushdown condition, rerank, keyword
// — all of it). Rebuilding by hand here is how the second call would quietly ask a
// different question, which would make the extra recall meaningless.
// retrievedPage is the provider-neutral page shape shared by RetrieveDatasets
// and RetrievalTesting so active-version filtering has a single implementation.
type retrievedPage struct {
	Chunks []map[string]interface{}
	Total  int64
}

// filterRetrievedChunks runs the bounded over-fetch/filter loop against a
// caller-supplied fetch callback. Both RetrieveDatasets and RetrievalTesting use
// it so superseded revisions and ACL drops are handled identically on every
// retrieval surface (C2).
func (s *Service) filterRetrievedChunks(
	scope *knowledgeActiveVersionScope, pageSize int,
	fetch func(pageSize int) (retrievedPage, error),
) (retrievedPage, *KnowledgeActiveFilter, error) {
	filter := &KnowledgeActiveFilter{Applied: scope != nil, Rounds: 1}
	if scope != nil {
		filter.ACLPolicyVersion = scope.acl.aclPolicyVersionForCacheKey()
	}
	if scope == nil {
		page, err := fetch(pageSize)
		return page, filter, err
	}
	if pageSize < 1 {
		// The caller did not ask for a page width (the engine applies its own). There
		// is nothing to refill against: inventing a width here would change the
		// request the caller built and make "the report retrieved 10 chunks" a fact
		// about this helper rather than about the engine. Filter the single page.
		page, err := fetch(pageSize)
		if err != nil {
			return retrievedPage{}, filter, err
		}
		verdict := scope.apply(page.Chunks)
		kept := verdict.Kept
		filter.Dropped = verdict.ActiveDropped
		filter.ACLDropped = verdict.ACLDropped
		// No width was asked for, so there is no target to fall short of. `partial`
		// stays false: this page is exactly what the engine would have returned, minus
		// the superseded rows, and claiming a shortfall would invent the number this
		// branch exists to avoid inventing.
		return retrievedPage{Chunks: kept, Total: int64(len(kept))}, filter, nil
	}
	requested := pageSize
	for round := 1; ; round++ {
		filter.Rounds = round
		page, err := fetch(requested)
		if err != nil {
			return retrievedPage{}, filter, err
		}
		if page.Chunks == nil {
			page.Chunks = []map[string]interface{}{}
		}
		verdict := scope.apply(page.Chunks)
		kept := verdict.Kept
		dropped := verdict.ActiveDropped + verdict.ACLDropped
		filter.ACLDropped = verdict.ACLDropped
		// Over-fetch re-reads the page instead of merging pages, so the count that
		// describes the answer is the last round's: adding earlier rounds would
		// count the same superseded chunk once per retry and make the audit row
		// look worse the better recall recovered.
		filter.Dropped = verdict.ActiveDropped
		if len(kept) >= pageSize || round >= knowledgeActiveRecallMaxRounds {
			return finishActivePage(page, kept, dropped, pageSize, filter), filter, nil
		}
		// The engine already returned fewer rows than we asked for: there is nothing
		// left to fetch, and asking again would only repeat the same page.
		if len(page.Chunks) < requested {
			return finishActivePage(page, kept, dropped, pageSize, filter), filter, nil
		}
		next := requested * 2
		if next > knowledgeActiveRecallMaxPageSize {
			next = knowledgeActiveRecallMaxPageSize
		}
		if next <= requested {
			return finishActivePage(page, kept, dropped, pageSize, filter), filter, nil
		}
		requested = next
		filter.OverFetched = true
	}
}

// retrieveWithActiveVersions runs one retrieval (or several, when over-fetching)
// and returns the page with superseded revisions removed.
//
// `build` is called with the page size to ask for, so the retry reuses the exact
// request the first call built (strategy type, pushdown condition, rerank, keyword
// — all of it). Rebuilding by hand here is how the second call would quietly ask a
// different question, which would make the extra recall meaningless.
func (s *Service) retrieveWithActiveVersions(
	ctx context.Context, scope *knowledgeActiveVersionScope, pageSize int,
	build func(pageSize int) ragflow.RetrieveDatasetsRequest,
) (*ragflow.RetrieveDatasetsResult, *KnowledgeActiveFilter, error) {
	page, filter, err := s.filterRetrievedChunks(scope, pageSize, func(requested int) (retrievedPage, error) {
		result, err := s.RAGFlow.RetrieveDatasets(ctx, build(requested))
		if result == nil {
			return retrievedPage{}, err
		}
		return retrievedPage{Chunks: result.Chunks, Total: result.Total}, err
	})
	if err != nil {
		return nil, filter, err
	}
	return &ragflow.RetrieveDatasetsResult{Chunks: page.Chunks, Total: page.Total}, filter, nil
}

// retrieveTestingWithActiveVersions is the C2 retrieval-testing twin of
// retrieveWithActiveVersions. It shares the same active/ACL filtering loop but
// calls the dedicated RetrievalTesting provider method and recomputes normalized
// hits after filtering so a dropped revision can never look like a hit.
func (s *Service) retrieveTestingWithActiveVersions(
	ctx context.Context, scope *knowledgeActiveVersionScope, pageSize int,
	build func(pageSize int) ragflow.RetrievalTestingRequest,
) (*ragflow.RetrievalTestingResult, *KnowledgeActiveFilter, error) {
	page, filter, err := s.filterRetrievedChunks(scope, pageSize, func(requested int) (retrievedPage, error) {
		result, err := s.RAGFlow.RetrievalTesting(ctx, build(requested))
		if result == nil {
			return retrievedPage{}, err
		}
		return retrievedPage{Chunks: result.Chunks, Total: result.Total}, err
	})
	if err != nil {
		return nil, filter, err
	}
	return &ragflow.RetrievalTestingResult{
		Chunks: page.Chunks,
		Hits:   ragflow.NormalizeRetrievalHits(page.Chunks),
		Total:  page.Total,
	}, filter, nil
}

// finishActivePage stamps the answer and the account in one place, so the three exit
// paths of the over-fetch loop cannot disagree about what `partial` means.
func finishActivePage(
	page retrievedPage, kept []map[string]interface{},
	dropped, pageSize int, filter *KnowledgeActiveFilter,
) retrievedPage {
	page.Chunks = kept
	page.Total = int64(len(kept))
	filter.Partial = dropped > 0 && len(kept) < pageSize
	return page
}

// activeFilterDropped/activeFilterRounds keep the audit row total for callers on
// both sides of the guard: a nil filter means "a historical version was requested",
// and that must read as 0, not as a missing column.
func activeFilterDropped(filter *KnowledgeActiveFilter) int {
	if filter == nil {
		return 0
	}
	return filter.Dropped
}

// activeFilterACLPolicyVersion reports the ACL generation the answer was filtered by.
// `0` means no policy applied (every dataset restricted) — a real answer, not "unknown".
func activeFilterACLPolicyVersion(filter *KnowledgeActiveFilter) int {
	if filter == nil {
		return 0
	}
	return filter.ACLPolicyVersion
}

func activeFilterACLDropped(filter *KnowledgeActiveFilter) int {
	if filter == nil {
		return 0
	}
	return filter.ACLDropped
}

func activeFilterRounds(filter *KnowledgeActiveFilter) int {
	if filter == nil {
		return 0
	}
	return filter.Rounds
}
