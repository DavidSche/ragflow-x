package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// agentUpstreamError maps a provider failure onto the platform error space.
//
// An upstream "not found" means the resource behind this call is gone (deleted
// session, deleted version), not that the gateway failed. Flattening it into
// 502/5028x made a user-deleted session look like an engine outage: the UI showed
// a gateway error and kept the row on screen instead of removing it.
//
// The engine signals a missing resource in the envelope, often with HTTP 200:
// `GET /v1/agents/{id}/sessions/{gone}` answers `200 {"code":404,"message":
// "agent session not found"}`. Checking only the HTTP status missed exactly the
// case this helper exists for.
//
// It also recognizes the answer that names the *canvas* rather than the child in
// the path: envelope code 103, which every agent-scoped read answers (`Make sure you
// have permission to access the agent` on versions/sessions, `agent not found or no
// permission` on the session routes). That is a stale shadow row, and the whole
// platform should say so with one sentence (agentCanvasGoneMessage) instead of
// reporting a gateway failure from each route's own 502 code.
// agentUpstreamGone answers the two "this row is a leftover" cases as 404 and
// returns nil for anything else, so each caller can keep its own 502 on the next
// line.
//
// The 502 deliberately stays at the call site. `cmd/apicontract` reads a route's
// documented codes from `httperr.New(502, <literal>, …)` at a return point it can
// reach, and a code handed in as a helper parameter is invisible to it: the whole
// agent surface (50282/50283/50284/50290/50292…) silently fell out of the
// published contract the day this was a four-argument helper, which is a lie a
// client branches on — the codes are still returned.
func agentUpstreamGone(err error, notFoundMsg string) error {
	if engineSaysTheCanvasItselfIsGone(err) {
		return httperr.NotFound(agentCanvasGoneMessage)
	}
	var re *ragflow.Error
	if errors.As(err, &re) && (re.HTTPStatus == http.StatusNotFound || re.Code == http.StatusNotFound) {
		return httperr.NotFound(notFoundMsg)
	}
	return nil
}

// agentCanvasGoneMessage is the one sentence every agent-scoped call answers when the
// engine says the canvas is not in this tenant. One sentence because the operator action
// is one action, whichever route they came through: the row is a leftover, drop it.
const agentCanvasGoneMessage = "agent canvas is gone from the engine: this row is a local leftover"

// engineSaysTheCanvasItselfIsGone reports whether the engine's answer names the agent
// itself, as opposed to something inside it.
//
// Code 103 is the engine's IDOR wording for "no such canvas in your tenant" (it answers
// the same for an id that never existed), delivered as HTTP 200 on every agent-scoped
// route except the openai-compatible chat one. A plain 404 on those routes names the
// session or version in the path, so it is deliberately not this predicate's business —
// that one keeps the call site's own message.
func engineSaysTheCanvasItselfIsGone(err error) bool {
	var re *ragflow.Error
	if !errors.As(err, &re) || re.Type != ragflow.ErrorTypeBusiness {
		return false
	}
	return re.Code == 103
}

// rejectPipelineCanvasChat refuses chat traffic aimed at a data-pipeline canvas.
//
// A dataflow_canvas has no conversation: it parses documents (File -> Parser ->
// Chunker -> Tokenizer) and its run surface is a dataset parse, not a chat turn.
// Without this guard the engine answers 200 plus a node-level failure frame
// (`component "File" invoke: File: file: inputs missing doc_id or file[0].name`),
// which the UI renders inside the answer bubble as if the assistant said it.
// Refuse with a translatable 4xx instead, and never let the guard block a
// legitimate chat when the upstream read itself fails.
func (s *Service) rejectPipelineCanvasChat(ctx context.Context, agentID string) (*ragflow.Agent, error) {
	live, err := s.RAGFlow.GetAgent(ctx, agentID)
	if err != nil || live == nil {
		return nil, nil
	}
	if !agentIsDataPipeline(live) {
		return live, nil
	}
	return nil, httperr.BadRequest(40162,
		"this canvas is a data pipeline, not a conversational agent: bind it to a dataset parse instead of sending chat messages")
}

// verifyAgentAttachmentPromptBoundary refuses to forward attachments to a
// canvas whose prompt would let upstream place attachment text outside the
// untrusted-context envelope. The read is fail-closed: if the live canvas cannot
// be inspected, the request is rejected rather than assuming it is safe.
func verifyAgentAttachmentPromptBoundary(live *ragflow.Agent) error {
	if live == nil || len(live.Dsl) == 0 {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable,
			"agent canvas prompt cannot be verified for attachment safety")
	}
	if issues := agentAttachmentPromptIssues(live.Dsl); len(issues) > 0 {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable,
			"agent canvas prompt is not attachment-safe: "+issues[0].Message)
	}
	return nil
}

// agentIsDataPipeline decides from the live canvas, not from one column.
//
// canvas_category is caller supplied: POST /agents takes it from the request
// body and defaults to agent_canvas, and a canvas imported from a DSL file
// carries whatever the file said (often nothing). Reading only the column let
// exactly those canvases through the guard — a live 151 probe on 2026-12-06
// created the lab data-pipeline DSL without the category and got HTTP 200 with
// the engine's node-level failure inside the answer frame, the shape doc/393
// set out to remove. The engine's own IsIngestionCanvas already falls back to
// the component set for this reason; the platform guard had no fallback.
func agentIsDataPipeline(live *ragflow.Agent) bool {
	if live == nil {
		return false
	}
	if live.CanvasCategory == model.AgentCanvasCategoryDataflow {
		return true
	}
	return agentDslIsDataPipeline(live.Dsl)
}

// agentPipelineComponents are the parse stages of a data pipeline. A File node is
// conclusive on its own; the chunkers are listed so a pipeline whose File node was
// renamed still classifies.
var agentPipelineComponents = map[string]bool{
	"file": true, "parser": true, "tokenizer": true, "extractor": true, "compiler": true,
	"chunker": true, "tokenchunker": true, "generalchunker": true, "titlechunker": true,
	"grouptitlechunker": true, "hierarchytitlechunker": true, "manualchunker": true,
	"onechunker": true, "pagechunker": true, "qachunker": true, "tablechunker": true,
}

// agentDslIsDataPipeline classifies a canvas DSL on its component set alone. The
// creation path uses it to pick a canvas_category before the canvas exists
// upstream: defaulting every template canvas to dataflow_canvas made each agent
// instantiated from a scenario template answer 400/40162 on its first question.
func agentDslIsDataPipeline(dsl map[string]interface{}) bool {
	graph := agentGraphOf(ragflow.PrepareAgentDslForEngine(dsl))
	for _, id := range graph.order {
		if agentPipelineComponents[graph.nodes[id].component] {
			return true
		}
	}
	return false
}

// ListAgents returns the tenant's agents (or all tenants for scopeAll).
func (s *Service) ListAgents(ctx context.Context, tenantID string, scopeAll bool, filter repository.AgentFilter, page, pageSize int) ([]model.AgentShadow, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	items, total, err := s.Store.ListAgentShadows(ctx, tenantID, scopeAll, filter, page, pageSize)
	if err != nil || len(items) == 0 {
		return items, total, err
	}
	names := s.tenantNameMap(ctx)
	for index := range items {
		items[index].TenantName = names[items[index].TenantID]
	}

	categoryByID := map[string]string{}
	for pageNumber := 1; len(categoryByID) < int(total) || pageNumber == 1; pageNumber++ {
		liveAgents, liveTotal, liveErr := s.RAGFlow.ListAgents(ctx, ragflow.ListAgentsFilter{Page: pageNumber, PageSize: 100})
		if liveErr != nil {
			return items, total, nil
		}
		for _, live := range liveAgents {
			category := live.CanvasCategory
			if category == "" && live.CanvasType == "Agent" {
				category = model.AgentCanvasCategoryWorkflow
			}
			categoryByID[live.ID] = category
		}
		if len(liveAgents) < 100 || (liveTotal > 0 && len(categoryByID) >= int(liveTotal)) {
			break
		}
	}
	for index := range items {
		items[index].CanvasCategory = categoryByID[items[index].ID]
	}
	return items, total, nil
}

// ListAgentsForScope is the Resolver-backed read path. Cross-tenant listing is
// a governance view and never turns this scope into a write authorization.
func (s *Service) ListAgentsForScope(ctx context.Context, scope TenantScope, filter repository.AgentFilter, page, pageSize int, actorIDs ...string) ([]model.AgentShadow, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	filter, candidateTotal, err := s.restrictAgentScopeFilterForActor(ctx, scope, knowledgeOpsActorID(actorIDs), filter)
	if err != nil {
		return nil, 0, err
	}
	items, total, err := s.Store.ListAgentShadowsForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), filter, page, pageSize)
	if err != nil || len(items) == 0 {
		return items, total, err
	}
	enrichTotal := total
	if candidateTotal > 0 {
		enrichTotal = candidateTotal
	}
	s.enrichAgentCanvasCategories(ctx, items, enrichTotal)
	return items, total, nil
}

// enrichAgentCanvasCategories adds the engine-side canvas category for the
// returned page. A live engine outage keeps the page and leaves categories
// empty, preserving the previous read behavior.
func (s *Service) enrichAgentCanvasCategories(ctx context.Context, items []model.AgentShadow, total int64) {
	categoryByID := map[string]string{}
	for pageNumber := 1; len(categoryByID) < int(total) || pageNumber == 1; pageNumber++ {
		liveAgents, liveTotal, liveErr := s.RAGFlow.ListAgents(ctx, ragflow.ListAgentsFilter{Page: pageNumber, PageSize: 100})
		if liveErr != nil {
			return
		}
		for _, live := range liveAgents {
			category := live.CanvasCategory
			if category == "" && live.CanvasType == "Agent" {
				category = model.AgentCanvasCategoryWorkflow
			}
			categoryByID[live.ID] = category
		}
		if len(liveAgents) < 100 || (liveTotal > 0 && len(categoryByID) >= int(liveTotal)) {
			break
		}
	}
	for index := range items {
		items[index].CanvasCategory = categoryByID[items[index].ID]
	}
}

// GetAgent returns an agent shadow the caller may access.
func (s *Service) GetAgent(ctx context.Context, tenantID, agentID string, scopeAll bool) (*model.AgentShadow, error) {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, httperr.NotFound("agent not found")
	}
	return a, nil
}

func (s *Service) GetAgentForScope(ctx context.Context, scope TenantScope, agentID string, actorIDs ...string) (*model.AgentShadow, error) {
	agent, err := s.Store.GetAgentShadowForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), agentID)
	if err != nil {
		return nil, err
	}
	if agent == nil {
		return nil, httperr.NotFound("agent not found")
	}
	if err := s.enforceCurrentScopeTargetDataScope(ctx, scope, knowledgeOpsActorID(actorIDs), "agent", agent.ID); err != nil {
		return nil, err
	}
	return agent, nil
}

// GetAgentDetail returns the live RAGFlow-side agent canvas for the config UI.
func (s *Service) GetAgentDetail(ctx context.Context, tenantID, agentID string, scopeAll bool) (*ragflow.Agent, error) {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, httperr.NotFound("agent not found")
	}
	live, err := s.RAGFlow.GetAgent(ctx, agentID)
	if err != nil {
		return nil, agentDetailUpstreamError(err)
	}
	if live == nil {
		return nil, httperr.NotFound("agent not found")
	}
	return live, nil
}

// agentDetailUpstreamError maps a failed canvas read onto an answer the caller can act on.
//
// The engine reports "this canvas is not in your tenant" as envelope code 103
// (`Make sure you have permission to access the agent`) — deliberately the same answer it
// gives for an id that never existed, so the two cannot be told apart and do not need to be.
// Reading that as a gateway failure was wrong twice over: the operator was shown 50280
// (`ragflow get agent failed`, i.e. "the engine is broken") although the engine had answered
// normally, and the page had no way to say what was actually true. A shadow row whose canvas
// is gone is exactly what a repointed deployment leaves behind — 151 moved from the v1.0.0
// engine to the v1.1.0 one on 2026-12-08 and the 43 agent canvases did not come along (doc/409
// T20 migrated datasets and models only) — so the read reports it as not-found and the page
// can offer to drop the local row. A real outage still answers 502/50280: only an *answer*
// from the engine proves the canvas is gone (see engineSaysTheCanvasIsGone).
func agentDetailUpstreamError(err error) error {
	if engineSaysTheCanvasIsGone(err) {
		return httperr.NotFound(agentCanvasGoneMessage)
	}
	return httperr.New(502, 50280, "ragflow get agent failed")
}

func (s *Service) GetAgentDetailForScope(ctx context.Context, scope TenantScope, agentID string, actorIDs ...string) (*ragflow.Agent, error) {
	agent, err := s.Store.GetAgentShadowForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), agentID)
	if err != nil {
		return nil, err
	}
	if agent == nil {
		return nil, httperr.NotFound("agent not found")
	}
	if err := s.enforceCurrentScopeTargetDataScope(ctx, scope, knowledgeOpsActorID(actorIDs), "agent", agent.ID); err != nil {
		return nil, err
	}
	live, err := s.RAGFlow.GetAgent(ctx, agentID)
	if err != nil {
		return nil, agentDetailUpstreamError(err)
	}
	if live == nil {
		return nil, httperr.NotFound("agent not found")
	}
	return live, nil
}

// CreateAgent creates an agent in RAGFlow and records its ownership.
func (s *Service) CreateAgent(ctx context.Context, tenantID, title string, dsl map[string]interface{}, release bool, canvasCategory string) (*model.AgentShadow, error) {
	title, err := normalizeDisplayName(title, "agent title is required", 40087)
	if err != nil {
		return nil, err
	}
	existing, err := s.Store.GetAgentShadowByTitle(ctx, tenantID, title, "")
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, displayNameConflict("agent")
	}
	if len(dsl) == 0 {
		return nil, httperr.BadRequest(40088, "agent dsl is required")
	}
	normalizedCategory := strings.TrimSpace(canvasCategory)
	if normalizedCategory == "" {
		normalizedCategory = model.AgentCanvasCategoryWorkflow
	}
	if release {
		// Never let a canvas that cannot run reach users: the engine reports it as
		// "Internal storage error" on the first chat, hours after the author left.
		if err := s.EnforceAgentDSL(ctx, agentScope(tenantID), dsl, normalizedCategory); err != nil {
			return nil, err
		}
	}
	created, err := s.RAGFlow.CreateAgent(ctx, ragflow.CreateAgentRequest{Title: title, Dsl: dsl, Release: release, CanvasCategory: normalizedCategory})
	if err != nil {
		return nil, httperr.New(502, 50281, "ragflow create agent failed")
	}
	now := time.Now().UTC()
	a := &model.AgentShadow{
		ID: created.ID, TenantID: tenantID, Title: title, Status: "active", Release: release,
		CanvasCategory: normalizedCategory, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Store.UpsertAgentShadow(ctx, a); err != nil {
		if deleteErr := s.RAGFlow.DeleteAgent(ctx, created.ID); deleteErr != nil {
			logger.Warn("failed to roll back external agent after local persistence failure",
				"agent_id", created.ID, "error", deleteErr)
		}
		return nil, err
	}
	if err := s.bindBusinessTargetRelation(ctx, tenantID, "", "agent", a.ID); err != nil {
		if deleteErr := s.RAGFlow.DeleteAgent(ctx, created.ID); deleteErr != nil {
			logger.Warn("failed to roll back external agent after DataScope relation failure",
				"agent_id", created.ID, "error", deleteErr)
		}
		_ = s.Store.DeleteAgentShadow(ctx, created.ID)
		return nil, err
	}
	return a, nil
}

// UpdateAgent edits an agent (title/dsl) and optionally publishes/unpublishes.
func (s *Service) UpdateAgent(ctx context.Context, tenantID, agentID, title string, dsl map[string]interface{}, release *bool, scopeAll bool) (*model.AgentShadow, error) {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, httperr.NotFound("agent not found")
	}
	req := ragflow.UpdateAgentRequest{}
	if title != "" {
		title, err = normalizeDisplayName(title, "agent title is required", 40087)
		if err != nil {
			return nil, err
		}
		existing, err := s.Store.GetAgentShadowByTitle(ctx, tenantID, title, agentID)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return nil, displayNameConflict("agent")
		}
		req.Title = title
	}
	if dsl != nil {
		req.Dsl = dsl
	}
	if release != nil {
		req.Release = release
	}
	if release != nil && *release {
		// Validate what will actually be live: the submitted DSL, or the stored one
		// when this call only flips the flag.
		candidate := dsl
		category := a.CanvasCategory
		if candidate == nil {
			live, liveErr := s.RAGFlow.GetAgent(ctx, agentID)
			if liveErr == nil && live != nil {
				candidate = live.Dsl
				if live.CanvasCategory != "" {
					category = live.CanvasCategory
				}
			}
		}
		if candidate != nil {
			if err := s.EnforceAgentDSL(ctx, agentScope(tenantID), candidate, category); err != nil {
				return nil, err
			}
		}
	}
	if err := s.RAGFlow.UpdateAgent(ctx, agentID, req); err != nil {
		if gone := agentUpstreamGone(err, "agent not found"); gone != nil {
			return nil, gone
		}
		return nil, httperr.New(502, 50282, "ragflow update agent failed")
	}
	if title != "" {
		a.Title = title
	}
	if release != nil {
		a.Release = *release
	}
	a.UpdatedAt = time.Now().UTC()
	if err := s.Store.UpsertAgentShadow(ctx, a); err != nil {
		return nil, err
	}
	if err := s.bindBusinessTargetRelation(ctx, tenantID, "", "agent", a.ID); err != nil {
		return nil, err
	}
	return a, nil
}

// PublishAgent is the dedicated publish/unpublish toggle (release).
//
// Publishing goes through RAGFlow's POST /agents/{id}/publish because that is
// the only call that writes an immutable version row; an update with
// release=true flips the flag but leaves the version history empty. Unpublish
// has no dedicated endpoint, so it stays a release=false update.
func (s *Service) PublishAgent(ctx context.Context, tenantID, agentID string, release bool, scopeAll bool) (*model.AgentShadow, error) {
	if !release {
		return s.UpdateAgent(ctx, tenantID, agentID, "", nil, &release, scopeAll)
	}
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, httperr.NotFound("agent not found")
	}
	live, err := s.RAGFlow.GetAgent(ctx, agentID)
	if err != nil {
		// The publish toggle reads the canvas through the same door as the detail
		// page, so a stale row has to answer the same way here (see
		// agentDetailUpstreamError); reporting 50280 for a canvas the engine
		// answered normally about hid the row from the operator.
		return nil, agentDetailUpstreamError(err)
	}
	if live == nil {
		return nil, httperr.NotFound("agent not found")
	}
	category := live.CanvasCategory
	if category == "" {
		category = a.CanvasCategory
	}
	if err := s.EnforceAgentDSL(ctx, agentScope(tenantID), live.Dsl, category); err != nil {
		return nil, err
	}
	if _, err := s.RAGFlow.PublishAgentVersion(ctx, agentID); err != nil {
		if gone := agentUpstreamGone(err, "agent not found"); gone != nil {
			return nil, gone
		}
		return nil, httperr.New(502, 50290, "ragflow publish agent version failed")
	}
	a.Release = true
	a.UpdatedAt = time.Now().UTC()
	if err := s.Store.UpsertAgentShadow(ctx, a); err != nil {
		return nil, err
	}
	return a, nil
}

// AgentDeleteOutcome records how the engine answered the delete, so the caller
// can put it in the audit trail.
//
// A row removed while the engine had already lost the canvas is a drift
// between the two systems: the row said "this tenant owns that canvas" and the
// engine said "not mine". Deleting is still right — the row is a dangling
// pointer that answered every later call with 50283 — but silent is not.
type AgentDeleteOutcome struct {
	// EngineRefused is true when the engine answered "not yours / not there"
	// and the local rows were removed without it.
	EngineRefused bool
	// EngineMessage is the engine's own sentence, kept verbatim for the audit.
	EngineMessage string
}

// engineSaysTheCanvasIsGone reports whether the engine answered the delete in a
// way that means the canvas is no longer ours to delete.
//
// Only an answer counts, never a failure to ask: a transport/timeout/cancelled
// error says nothing about whether the canvas exists, and removing the
// ownership row on one of those would hand the row's ownership away over a
// network blip. RAGFlow answers `code 103` ("Only the owner of the agent is
// authorized for this operation.") for a canvas that is missing as well as for
// one owned by someone else — doc/develop/370 §5 records that conflation as an
// engine defect. Since the local row already proves this tenant owns the id,
// both meanings end the same way here: the platform's pointer is stale.
func engineSaysTheCanvasIsGone(err error) bool {
	var re *ragflow.Error
	if !errors.As(err, &re) {
		return false
	}
	// Only a business answer is an answer. The provider classifies 401/403/408/
	// 429/5xx as transport failures and a delivered envelope with a non-zero
	// code as business; a 500 whose body happens to quote `code: 404` is a
	// server failure that mentioned 404, not a server saying the canvas is
	// gone. Deleting the row on that reading would drop ownership of a canvas
	// that still exists.
	if re.Type != ragflow.ErrorTypeBusiness {
		return false
	}
	return re.HTTPStatus == http.StatusNotFound || re.Code == http.StatusNotFound || re.Code == 103
}

// DeleteAgent deletes an agent the caller owns.
//
// The local rows are removed even when the engine says the canvas is gone
// (see engineSaysTheCanvasIsGone). Before this, the row outlived its canvas
// forever: a canvas deleted directly in RAGFlow's own UI, or a delete whose
// engine leg succeeded and whose local leg failed, left an agent that list
// still showed, whose every action answered 50283, and which the UI could not
// remove — the one shape a "delete" must not have.
func (s *Service) DeleteAgent(ctx context.Context, tenantID, agentID string, scopeAll bool, actorID ...string) (AgentDeleteOutcome, error) {
	var outcome AgentDeleteOutcome
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return outcome, err
	}
	if a == nil {
		return outcome, httperr.NotFound("agent not found")
	}
	if err := s.RAGFlow.DeleteAgent(ctx, agentID); err != nil {
		if !engineSaysTheCanvasIsGone(err) {
			if gone := agentUpstreamGone(err, "agent not found"); gone != nil {
				return outcome, gone
			}
			return outcome, httperr.New(502, 50283, "ragflow delete agent failed")
		}
		outcome.EngineRefused = true
		outcome.EngineMessage = err.Error()
		logger.Warn("agent canvas was already gone on the engine; removing the local ownership row",
			"agent_id", agentID, "tenant_id", a.TenantID, "error", err)
	}
	actor := dataScopeLifecycleActor(actorID)
	err = s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if err := tx.DeleteAssistantCatalog(ctx, a.TenantID, model.AssistantKindAgent, agentID); err != nil {
			return err
		}
		if err := tx.DeleteAgentShadow(ctx, agentID); err != nil {
			return err
		}
		return s.invalidateAssistantLifecycleTx(ctx, tx, a.TenantID, agentID, actor, "agent", a.Status, "deleted",
			"assistant agent deleted; relation and cached projections invalidated")
	})
	return outcome, err
}

// ListAgentVersions lists the versions of an owned agent.
func (s *Service) ListAgentVersions(ctx context.Context, tenantID, agentID string, scopeAll bool) ([]ragflow.AgentVersion, error) {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, httperr.NotFound("agent not found")
	}
	versions, err := s.RAGFlow.ListAgentVersions(ctx, agentID)
	if err != nil {
		if gone := agentUpstreamGone(err, "agent not found"); gone != nil {
			return nil, gone
		}
		return nil, httperr.New(502, 50284, "ragflow list agent versions failed")
	}
	return versions, nil
}

// GetAgentVersion returns a single version of an owned agent.
func (s *Service) GetAgentVersion(ctx context.Context, tenantID, agentID, versionID string, scopeAll bool) (*ragflow.AgentVersion, error) {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, httperr.NotFound("agent not found")
	}
	ver, err := s.RAGFlow.GetAgentVersion(ctx, agentID, versionID)
	if err != nil {
		if gone := agentUpstreamGone(err, "agent version not found"); gone != nil {
			return nil, gone
		}
		return nil, httperr.New(502, 50284, "ragflow get agent version failed")
	}
	return ver, nil
}

// RollbackAgentVersion restores an agent's DSL from a saved version.
func (s *Service) RollbackAgentVersion(ctx context.Context, tenantID, agentID, versionID string, scopeAll bool) error {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return err
	}
	if a == nil {
		return httperr.NotFound("agent not found")
	}
	if err := s.RAGFlow.RollbackAgentVersion(ctx, agentID, versionID); err != nil {
		if gone := agentUpstreamGone(err, "agent version not found"); gone != nil {
			return gone
		}
		return httperr.New(502, 50282, "ragflow rollback agent version failed")
	}
	a.UpdatedAt = time.Now().UTC()
	return s.Store.UpsertAgentShadow(ctx, a)
}

// ListAgentSessions lists an owned agent's sessions.
func (s *Service) ListAgentSessions(ctx context.Context, tenantID, agentID string, scopeAll bool, opts ragflow.SessionListOptions, actorIDs ...string) ([]ragflow.AgentSession, int64, error) {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return nil, 0, err
	}
	if a == nil {
		return nil, 0, httperr.NotFound("agent not found")
	}
	if err := s.enforceOwnedTargetActor(ctx, tenantID, "agent", agentID, actorIDs...); err != nil {
		return nil, 0, err
	}
	sessions, total, err := s.RAGFlow.ListAgentSessions(ctx, agentID, opts)
	if err != nil {
		if gone := agentUpstreamGone(err, "agent not found"); gone != nil {
			return nil, 0, gone
		}
		return nil, 0, httperr.New(502, 50285, "ragflow list agent sessions failed")
	}
	return sessions, total, nil
}

// CreateAgentSession starts a session on an owned agent.
func (s *Service) CreateAgentSession(ctx context.Context, tenantID, agentID, name string, scopeAll bool, actorIDs ...string) (*ragflow.AgentSession, error) {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, httperr.NotFound("agent not found")
	}
	if err := s.enforceOwnedTargetActor(ctx, tenantID, "agent", agentID, actorIDs...); err != nil {
		return nil, err
	}
	sess, err := s.RAGFlow.CreateAgentSession(ctx, agentID, name)
	if err != nil {
		if gone := agentUpstreamGone(err, "agent not found"); gone != nil {
			return nil, gone
		}
		return nil, httperr.New(502, 50286, "ragflow create agent session failed: "+err.Error())
	}
	return sess, nil
}

// GetAgentSession returns an owned agent session.
func (s *Service) GetAgentSession(ctx context.Context, tenantID, agentID, sessionID string, scopeAll bool, actorIDs ...string) (*ragflow.AgentSession, error) {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, httperr.NotFound("agent not found")
	}
	if err := s.enforceOwnedTargetActor(ctx, tenantID, "agent", agentID, actorIDs...); err != nil {
		return nil, err
	}
	sess, err := s.RAGFlow.GetAgentSession(ctx, agentID, sessionID)
	if err != nil {
		if gone := agentUpstreamGone(err, "agent session not found"); gone != nil {
			return nil, gone
		}
		return nil, httperr.New(502, 50287, "ragflow get agent session failed")
	}
	if sess != nil {
		sess.Messages = stripUntrustedAttachmentContextMessages(sess.Messages)
	}
	return sess, nil
}

// ListAgentSessionMessages returns an owned agent session as bounded pages.
func (s *Service) ListAgentSessionMessages(ctx context.Context, tenantID, agentID, sessionID string, scopeAll bool, opts ragflow.SessionMessagePageOptions, actorIDs ...string) ([]SessionMessage, string, error) {
	if _, err := s.GetAgentSession(ctx, tenantID, agentID, sessionID, scopeAll, actorIDs...); err != nil {
		return nil, "", err
	}
	items, next, err := s.RAGFlow.ListAgentSessionMessages(ctx, agentID, sessionID, opts)
	if err != nil {
		if gone := agentUpstreamGone(err, "agent session not found"); gone != nil {
			return nil, "", gone
		}
		return nil, "", httperr.New(502, 50291, "ragflow list agent session messages failed")
	}
	return s.traceSessionMessages(ctx, tenantID, agentID, sessionID, items), next, nil
}

// DeleteAgentSession deletes an owned agent session.
func (s *Service) DeleteAgentSession(ctx context.Context, tenantID, agentID, sessionID string, scopeAll bool, actorIDs ...string) error {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, scopeAll)
	if err != nil {
		return err
	}
	if a == nil {
		return httperr.NotFound("agent not found")
	}
	if err := s.enforceOwnedTargetActor(ctx, tenantID, "agent", agentID, actorIDs...); err != nil {
		return err
	}
	if err := s.RAGFlow.DeleteAgentSession(ctx, agentID, sessionID); err != nil {
		if gone := agentUpstreamGone(err, "agent session not found"); gone != nil {
			return gone
		}
		return httperr.New(502, 50288, "ragflow delete agent session failed")
	}
	return nil
}

// agentChatGone maps a failed agent chat turn onto a 404 when the row is a leftover,
// and returns nil otherwise; the caller then answers its own 502 code (see
// agentUpstreamGone for why the literal has to live at the call site).
//
// Chat is the one agent-scoped call whose refusal does not travel as envelope code 103. Its
// openai-compatible route answers a canvas that is not in this tenant with HTTP 403 and
// `{"error":{"message":"Make sure you have permission to access the agent.",
// "type":"permission_error"}}` — no business code at all — which is byte-for-byte the shape a
// wrong api key or a repointed tenant produces. The error object alone therefore cannot say
// whether the canvas is gone, and the platform reported both as 502/50289 (`ragflow agent
// completion failed`), i.e. as a broken gateway.
//
// Rather than matching the engine's English sentence, this asks the engine once, and only on
// that failure path: a canvas read that answers 103/404 proves the row is a leftover (404 with
// the one sentence above); a canvas that reads back fine proves the refusal was real, and it
// stays a 502 under the site's own code. A streaming turn pays the same price once, before it
// has written anything, so a real outage still reports the streaming op's own 50278 — the
// caller it returns nil to keeps that code visible to the contract scanner.
func (s *Service) agentChatGone(ctx context.Context, agentID string, err error) error {
	if engineSaysTheCanvasItselfIsGone(err) {
		return httperr.NotFound(agentCanvasGoneMessage)
	}
	if agentCallWasRefused(err) && s.agentCanvasIsGone(ctx, agentID) {
		return httperr.NotFound(agentCanvasGoneMessage)
	}
	return agentUpstreamGone(err, "agent session not found")
}

// agentCallWasRefused reports whether the engine answered the call as an authorization
// refusal. The provider classifies 401/403 as transport (its auth branch), so this is a
// status question, not a business-code one.
func agentCallWasRefused(err error) bool {
	var re *ragflow.Error
	if !errors.As(err, &re) {
		return false
	}
	return re.HTTPStatus == http.StatusUnauthorized || re.HTTPStatus == http.StatusForbidden
}

// agentCanvasIsGone asks the engine whether the canvas still exists.
//
// Only used to disambiguate a refusal (see agentChatUpstreamError) — never on a working
// path. A read that fails to reach the engine answers "not proven gone" and the caller keeps
// its gateway failure, which is the same rule engineSaysTheCanvasIsGone states for deletes:
// only an answer counts.
func (s *Service) agentCanvasIsGone(ctx context.Context, agentID string) bool {
	live, err := s.RAGFlow.GetAgent(ctx, agentID)
	if err != nil {
		return engineSaysTheCanvasIsGone(err)
	}
	return live == nil
}

// AgentChatCompletion runs an agent completion against an owned agent and meters it.
func (s *Service) AgentChatCompletion(ctx context.Context, tenantID, agentID, userID string, messages []ragflow.Message, files []map[string]interface{}, requestID, sessionID string) (*ragflow.CompletionResponse, error) {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, false)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, httperr.NotFound("agent not found")
	}
	datasetIDs, err := s.enforceBusinessTargetByID(ctx, tenantID, userID, "agent", agentID)
	if err != nil {
		return nil, err
	}
	liveAgent, err := s.rejectPipelineCanvasChat(ctx, agentID)
	if err != nil {
		return nil, err
	}
	startedAt := time.Now()
	if requestID == "" {
		requestID = id.New()
	}
	question := lastUserQuestion(messages)
	if err := s.verifyBusinessTurnContinuation(ctx, tenantID, userID, "agent", agentID, sessionID, datasetIDs); err != nil {
		return nil, err
	}

	decision, err := s.AuthorizeConversationContext(ctx, tenantID, userID, ConversationContextAuthorizationInput{
		ActorID: userID, RequestID: requestID, RequestKind: model.ContextDecisionChat, TargetKind: "agent",
		AssistantID: agentID, SessionID: sessionID, Query: question,
	})
	if err != nil {
		return nil, err
	}
	memoryMessages, err := s.CollectPreModelMemoryContext(ctx, tenantID, userID, question, decision)
	if err != nil {
		return nil, err
	}
	messages = applyPreModelMemoryContext(messages, memoryMessages)
	if err := s.enforceAgentEgressGate(ctx, tenantID, userID, agentID, requestID); err != nil {
		return nil, err
	}
	requestedFiles, refErr := chatAttachmentReferences(messages, files)
	if refErr != nil {
		return nil, refErr
	}
	if len(requestedFiles) > 0 {
		if err := verifyAgentAttachmentPromptBoundary(liveAgent); err != nil {
			return nil, err
		}
	}
	messages = stripChatAttachmentFiles(messages)
	files = nil
	attachmentGuard, err := s.BeginAttachmentConsume(ctx, AttachmentConsumeInput{
		TenantID: tenantID, ActorID: userID, Purpose: model.AttachmentPurposeAgent,
		AppID: agentID, SessionID: sessionID, Question: question, Files: requestedFiles,
	})
	if err != nil {
		return nil, err
	}
	if attachmentGuard != nil {
		if attachmentGuard.Replayed {
			var replay ragflow.CompletionResponse
			if err := json.Unmarshal(attachmentGuard.ReplayJSON, &replay); err != nil {
				return nil, err
			}
			return &replay, nil
		}
		files = attachmentGuard.Files
	}
	messages = applyUntrustedAttachmentContext(messages, files)
	turnSources, sourceErr := s.buildPreModelMemorySources(ctx, tenantID, userID, agentID, decision, memoryMessages)
	if sourceErr != nil {
		attachmentGuard.Fail(ctx, "pre_model_memory_unverifiable")
		return nil, sourceErr
	}
	if attachmentGuard != nil {
		turnSources = append(turnSources, attachmentGuard.Sources...)
	}
	if err := s.recordBusinessTurnEvidenceChain(ctx, tenantID, userID, "agent", agentID, sessionID, requestID, datasetIDs, TurnEvidenceExtras{
		Mode: TurnEvidenceModePassthrough, Sources: turnSources,
	}); err != nil {
		attachmentGuard.Fail(ctx, "turn_evidence_unverifiable")
		return nil, err
	}
	resp, err := s.RAGFlow.AgentChatCompletion(ctx, ragflow.CompletionRequest{ChatID: agentID, SessionID: sessionID, Messages: messages, Files: files})
	if err != nil {
		attachmentGuard.Fail(ctx, "agent_completion_failed")
		failEvent := knowledgeEvent(tenantID, userID, "agent", agentID, sessionID, requestID, question, "", 0, 0, 0, time.Since(startedAt).Milliseconds())
		applyKnowledgeEventDatasetAttribution(failEvent, datasetIDs, nil, datasetIDs, nil, model.AttributionCompletenessUnknown, model.AttributionCompletenessComplete)
		s.recordKnowledgeEvent(ctx, failEvent)
		s.recordFailedAnswerDelivery(ctx, tenantID, userID, "agent", agentID, sessionID, requestID, question, "", err.Error(), model.AttributionSourceActor)
		if gone := s.agentChatGone(ctx, agentID, err); gone != nil {
			return nil, gone
		}
		return nil, httperr.New(502, 50289, "ragflow agent completion failed")
	}
	if resp != nil {
		for index := range resp.Choices {
			resp.Choices[index].Message.Content = visibleRAGFlowAnswer(resp.Choices[index].Message.Content)
		}
		resp.Answer = visibleRAGFlowAnswer(resp.Answer)
	}
	if resp == nil || len(resp.Choices) == 0 || strings.TrimSpace(resp.Choices[0].Message.Content) == "" {
		attachmentGuard.Fail(ctx, "agent_empty_response")
		return nil, httperr.New(502, 50289, "ragflow agent completion returned no content")
	}
	s.meterAgentCompletion(ctx, tenantID, userID, requestID, resp)
	answer, citations := "", int64(0)
	if resp != nil && len(resp.Choices) > 0 {
		answer = resp.Choices[0].Message.Content
	}
	tokensIn, tokensOut := int64(0), int64(0)
	if resp != nil && resp.Usage != nil {
		tokensIn, tokensOut = resp.Usage.PromptTokens, resp.Usage.CompletionTokens
	}
	citedDatasetIDs, citedCompleteness := s.recordCitationReferencesForDatasets(ctx, tenantID, agentID, sessionID, requestID, datasetIDs, resp.Reference)
	citations = citationCountFromMaps(resp.Reference)
	agentEvent := knowledgeEvent(tenantID, userID, "agent", agentID, sessionID, requestID, question, answer, citations, tokensIn, tokensOut, time.Since(startedAt).Milliseconds())
	applyKnowledgeEventDatasetAttribution(agentEvent, datasetIDs, nil, datasetIDs, citedDatasetIDs, model.AttributionCompletenessUnknown, citedCompleteness)
	// doc/301 T12: an agent turn is a turn. Without the claim the conversation
	// centre would show "not recorded" for every agent answer, which reads as a
	// measurement gap rather than as the scope boundary it would actually be.
	s.attachAnswerabilityClaim(agentEvent, answer, resp.Reference)
	s.recordKnowledgeEvent(ctx, agentEvent)
	answerCitations := citationsFromProviderReferences(resp.Reference)
	s.recordAnswerDelivery(ctx, tenantID, userID, "agent", agentID, sessionID, requestID, question, answer, answerCitations)
	attachmentGuard.BindCitationSources(answerCitations)
	if err := attachmentGuard.Complete(ctx, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// StreamAgentChatCompletion proxies an agent completion (SSE).
func (s *Service) StreamAgentChatCompletion(ctx context.Context, tenantID, agentID, userID string, messages []ragflow.Message, files []map[string]interface{}, requestID, sessionID string, w io.Writer) error {
	a, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, false)
	if err != nil {
		return err
	}
	if a == nil {
		return httperr.NotFound("agent not found")
	}
	datasetIDs, err := s.enforceBusinessTargetByID(ctx, tenantID, userID, "agent", agentID)
	if err != nil {
		return err
	}
	liveAgent, err := s.rejectPipelineCanvasChat(ctx, agentID)
	if err != nil {
		return err
	}
	startedAt := time.Now()
	question := lastUserQuestion(messages)
	if requestID == "" {
		requestID = id.New()
	}
	if err := s.verifyBusinessTurnContinuation(ctx, tenantID, userID, "agent", agentID, sessionID, datasetIDs); err != nil {
		return err
	}

	decision, err := s.AuthorizeConversationContext(ctx, tenantID, userID, ConversationContextAuthorizationInput{
		ActorID: userID, RequestID: requestID, RequestKind: model.ContextDecisionChat, TargetKind: "agent",
		AssistantID: agentID, SessionID: sessionID, Query: question,
	})
	if err != nil {
		return err
	}
	memoryMessages, err := s.CollectPreModelMemoryContext(ctx, tenantID, userID, question, decision)
	if err != nil {
		return err
	}
	messages = applyPreModelMemoryContext(messages, memoryMessages)
	if err := s.enforceAgentEgressGate(ctx, tenantID, userID, agentID, requestID); err != nil {
		return err
	}
	requestedFiles, refErr := chatAttachmentReferences(messages, files)
	if refErr != nil {
		return refErr
	}
	if len(requestedFiles) > 0 {
		if err := verifyAgentAttachmentPromptBoundary(liveAgent); err != nil {
			return err
		}
	}
	messages = stripChatAttachmentFiles(messages)
	files = nil
	attachmentGuard, err := s.BeginAttachmentConsume(ctx, AttachmentConsumeInput{
		TenantID: tenantID, ActorID: userID, Purpose: model.AttachmentPurposeAgent,
		AppID: agentID, SessionID: sessionID, Question: question, Files: requestedFiles,
	})
	if err != nil {
		return err
	}
	if attachmentGuard != nil {
		if attachmentGuard.Replayed {
			var replay attachmentStreamReplay
			if err := json.Unmarshal(attachmentGuard.ReplayJSON, &replay); err != nil {
				return err
			}
			if _, err := w.Write(replay.Body); err != nil {
				return err
			}
			return nil
		}
		files = attachmentGuard.Files
	}
	messages = applyUntrustedAttachmentContext(messages, files)
	turnSources, sourceErr := s.buildPreModelMemorySources(ctx, tenantID, userID, agentID, decision, memoryMessages)
	if sourceErr != nil {
		attachmentGuard.Fail(ctx, "pre_model_memory_unverifiable")
		return sourceErr
	}
	if attachmentGuard != nil {
		turnSources = append(turnSources, attachmentGuard.Sources...)
	}
	if err := s.recordBusinessTurnEvidenceChain(ctx, tenantID, userID, "agent", agentID, sessionID, requestID, datasetIDs, TurnEvidenceExtras{
		Mode: TurnEvidenceModePassthrough, Sources: turnSources,
	}); err != nil {
		attachmentGuard.Fail(ctx, "turn_evidence_unverifiable")
		return err
	}
	tee := newAttachmentReplayWriter(w)
	capture := &knowledgeOpsStreamCapture{w: tee}
	err = s.RAGFlow.StreamAgentChatCompletion(ctx, ragflow.CompletionRequest{ChatID: agentID, SessionID: sessionID, Messages: messages, Files: files}, capture)
	if flushErr := capture.Flush(); flushErr != nil {
		err = flushErr
	}
	// The stream is over: from here the writes describe what happened. Detach
	// them from a connection that is likely already gone (doc/316 §十).
	bookCtx, bookCancel := StreamBookkeepingContext(ctx)
	defer bookCancel()
	ctx = bookCtx
	if err != nil {
		attachmentGuard.Fail(ctx, "agent_stream_failed")
		failEvent := knowledgeEvent(tenantID, userID, "agent", agentID, sessionID, requestID, question, "", 0, 0, 0, time.Since(startedAt).Milliseconds())
		applyKnowledgeEventDatasetAttribution(failEvent, datasetIDs, nil, datasetIDs, nil, model.AttributionCompletenessUnknown, model.AttributionCompletenessComplete)
		s.recordKnowledgeEvent(ctx, failEvent)
		s.recordFailedAnswerDelivery(ctx, tenantID, userID, "agent", agentID, sessionID, requestID, question, capture.answer.String(), err.Error(), model.AttributionSourceActor)
		// A pre-stream failure is a refusal, not a broken stream: map it here so
		// the handler answers a status instead of letting a raw provider error
		// fall through to its generic 500 branch. The streaming op declares 50278
		// for an upstream it could not reach, and 404 for a canvas that is gone.
		if gone := s.agentChatGone(ctx, agentID, err); gone != nil {
			return gone
		}
		return httperr.New(502, 50278, "ragflow agent stream failed")
	}
	if capture.sawError {
		attachmentGuard.Fail(ctx, "agent_stream_upstream_error")
		failEvent := knowledgeEvent(tenantID, userID, "agent", agentID, sessionID, requestID, question, "", 0, 0, 0, time.Since(startedAt).Milliseconds())
		applyKnowledgeEventDatasetAttribution(failEvent, datasetIDs, nil, datasetIDs, nil, model.AttributionCompletenessUnknown, model.AttributionCompletenessComplete)
		s.recordKnowledgeEvent(ctx, failEvent)
		reason := errUpstreamStreamError.Error()
		if capture.streamError != "" {
			reason = capture.streamError
		}
		s.recordFailedAnswerDelivery(ctx, tenantID, userID, "agent", agentID, sessionID, requestID, question, capture.answer.String(), reason, model.AttributionSourceActor)
		// The upstream error frame is already on the wire: fail the request so the
		// audit/idempotency bookkeeping matches reality, but mark the failure as
		// already reported so the handler does not append a second frame
		// (doc/227 C3.3).
		if gone := agentUpstreamGone(err, "agent session not found"); gone != nil {
			return reportedStreamFailure(gone)
		}
		return reportedStreamFailure(httperr.New(502, 50289, "ragflow agent completion failed"))
	}
	citedDatasetIDs, citedCompleteness := s.citedDatasetAttribution(ctx, tenantID, datasetIDs, capture.reference)
	streamAgentEvent := knowledgeEvent(tenantID, userID, "agent", agentID, sessionID, requestID, question, capture.answer.String(), int64(capture.citations), capture.tokensIn, capture.tokensOut, time.Since(startedAt).Milliseconds())
	applyKnowledgeEventDatasetAttribution(streamAgentEvent, datasetIDs, nil, datasetIDs, citedDatasetIDs, model.AttributionCompletenessUnknown, citedCompleteness)
	s.attachAnswerabilityClaim(streamAgentEvent, capture.answer.String(), capture.reference)
	s.recordKnowledgeEvent(ctx, streamAgentEvent)
	answerCitations := citationsFromProviderReferences(capture.reference)
	s.recordAnswerDelivery(ctx, tenantID, userID, "agent", agentID, sessionID, requestID, question, capture.answer.String(), answerCitations)
	s.meterAgentCompletion(ctx, tenantID, userID, requestID, &ragflow.CompletionResponse{Usage: &ragflow.CompletionUsage{PromptTokens: capture.tokensIn, CompletionTokens: capture.tokensOut}})
	attachmentGuard.BindCitationSources(answerCitations)
	if err := attachmentGuard.Complete(ctx, attachmentStreamReplay{Status: 200, ContentType: "text/event-stream", Body: tee.Bytes()}); err != nil {
		return err
	}
	return nil
}

func (s *Service) meterAgentCompletion(ctx context.Context, tenantID, userID, requestID string, resp *ragflow.CompletionResponse) {
	tIn, tOut := int64(0), int64(0)
	if resp != nil && resp.Usage != nil {
		tIn, tOut = resp.Usage.PromptTokens, resp.Usage.CompletionTokens
	}
	if requestID == "" {
		requestID = id.New()
	}
	s.GatewayMetering(ctx, &model.MeteringIntent{
		TenantID: tenantID, UserID: userID, AttributionSource: model.AttributionSourceActor,
		RequestID: requestID,
		Date:      time.Now().UTC().Format("2006-01-02"), TokensIn: tIn, TokensOut: tOut, Requests: 1,
		Model: "agent", Scenario: "agent",
		EstimatedCost: (float64(tIn) + float64(tOut)) / 1000 * s.EstimatedCostPer1K,
		Estimated:     tIn+tOut == 0,
	})
}
