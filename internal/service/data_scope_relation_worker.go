package service

import (
	"context"
	"sort"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

const dataScopeRelationReconcileKeyPrefix = "data-scope-relation-"

// DataScopeRelationReconcileSummary is the observable outcome of one DS-32
// reconciliation pass. Verified means the live RAGFlow relation matched and was
// recorded with a fresh verification timestamp; Unverifiable means the relation
// could not be proven (upstream unreadable, canvas unparsable, unregistered
// dataset, or a missing shadow) and was degraded to fail closed.
type DataScopeRelationReconcileSummary struct {
	Enabled      bool  `json:"enabled"`
	Tenants      int64 `json:"tenants"`
	Assistants   int64 `json:"assistants"`
	Verified     int64 `json:"verified"`
	Unverifiable int64 `json:"unverifiable"`
	Skipped      int64 `json:"skipped"`
}

// SetupDataScopeRelation stores the DS-32 policy and registers the periodic
// worker. Callers should schedule the first run once the runner is ready.
func (s *Service) SetupDataScopeRelation(cfg config.DataScope) {
	s.SetDataScopePolicy(cfg)
	if s.Runner != nil {
		s.Runner.Register(&dataScopeRelationReconcileWorker{svc: s})
	}
}

// ScheduleDataScopeRelation arms the recurring verification job. It is
// platform-wide, single-flight via the durable job table, and self-reschedules
// so a crash resumes the cadence.
func (s *Service) ScheduleDataScopeRelation(ctx context.Context, excludeID string) (bool, error) {
	cfg := s.dataScopePolicySnapshot()
	if !cfg.RelationReconcileEnabled {
		return false, nil
	}
	if s.Runner == nil {
		return false, httperr.Internal("async worker not initialized")
	}
	active, err := s.Store.CountActiveJobsExcept(ctx, model.JobKindDataScopeRelationReconcile, SystemTenantID, excludeID)
	if err != nil {
		return false, err
	}
	if active > 0 {
		return false, nil
	}
	key := dataScopeRelationReconcileKeyPrefix + time.Now().UTC().Format("20060102T150405Z")
	runAfter := time.Now().UTC().Add(s.dataScopeRelationReconcileInterval())
	return s.Runner.Enqueue(ctx, model.JobKindDataScopeRelationReconcile, key, SystemTenantID, "", runAfter, 0)
}

type dataScopeRelationReconcileWorker struct {
	svc *Service
}

func (w *dataScopeRelationReconcileWorker) Kind() string {
	return model.JobKindDataScopeRelationReconcile
}

func (w *dataScopeRelationReconcileWorker) Run(ctx context.Context, job *model.Job) error {
	summary, err := w.svc.ReconcileDataScopeRelations(ctx)
	if err != nil {
		logger.Warn("data-scope relation reconcile failed", "job_id", job.ID, "error", err)
		return err
	}
	if summary.Enabled {
		if _, err := w.svc.ScheduleDataScopeRelation(ctx, job.ID); err != nil {
			logger.Warn("data-scope relation reconcile reschedule failed", "job_id", job.ID, "error", err)
			return err
		}
	}
	logger.Info("data-scope relation reconcile complete",
		"tenants", summary.Tenants, "assistants", summary.Assistants,
		"verified", summary.Verified, "unverifiable", summary.Unverifiable,
		"skipped", summary.Skipped)
	return nil
}

type dataScopeReconcileTarget struct {
	kind string
	id   string
}

// ReconcileDataScopeRelations re-verifies every assistant relation of every
// tenant with an active DataScope state against live RAGFlow. It never invents
// a verified relation from local shadow data: the only source of truth for the
// dataset set is the live upstream read, and every failure degrades the stored
// relation to unverifiable so Evaluate and projections fail closed.
func (s *Service) ReconcileDataScopeRelations(ctx context.Context) (*DataScopeRelationReconcileSummary, error) {
	cfg := s.dataScopePolicySnapshot()
	summary := &DataScopeRelationReconcileSummary{Enabled: cfg.RelationReconcileEnabled}
	if !cfg.RelationReconcileEnabled {
		return summary, nil
	}
	tenants, err := s.Store.ListAllTenants(ctx)
	if err != nil {
		return nil, err
	}
	summary.Tenants = int64(len(tenants))
	for _, tenant := range tenants {
		if err := ctx.Err(); err != nil {
			return summary, err
		}
		state, err := s.Store.GetDataScopeState(ctx, tenant.ID)
		if err != nil {
			return summary, err
		}
		if state == nil {
			summary.Skipped++
			continue
		}
		targets := make(map[string]dataScopeReconcileTarget)
		chats, err := s.Store.ListChatShadowsByTenant(ctx, tenant.ID)
		if err != nil {
			return summary, err
		}
		for _, row := range chats {
			targets[row.ID] = dataScopeReconcileTarget{kind: "chat", id: row.ID}
		}
		searches, err := s.Store.ListSearchAppShadowsByTenant(ctx, tenant.ID)
		if err != nil {
			return summary, err
		}
		for _, row := range searches {
			targets[row.ID] = dataScopeReconcileTarget{kind: "search", id: row.ID}
		}
		agents, err := s.Store.ListAgentShadowsByTenant(ctx, tenant.ID)
		if err != nil {
			return summary, err
		}
		for _, row := range agents {
			targets[row.ID] = dataScopeReconcileTarget{kind: "agent", id: row.ID}
		}
		ordered := make([]string, 0, len(targets))
		for assistantID := range targets {
			ordered = append(ordered, assistantID)
		}
		sort.Strings(ordered)
		for _, assistantID := range ordered {
			if err := ctx.Err(); err != nil {
				return summary, err
			}
			target := targets[assistantID]
			summary.Assistants++
			verified, err := s.verifyBusinessTargetRelation(ctx, tenant.ID, target.kind, target.id)
			if err != nil {
				return summary, err
			}
			if verified {
				summary.Verified++
			} else {
				summary.Unverifiable++
			}
		}
		relations, err := s.Store.ListDataScopeAssistantRelations(ctx, tenant.ID)
		if err != nil {
			return summary, err
		}
		for _, relation := range relations {
			if _, exists := targets[relation.AssistantID]; exists {
				continue
			}
			summary.Assistants++
			if _, err := s.DataScope().MarkAssistantRelationUnverifiable(ctx, tenant.ID, relation.AssistantID,
				"system", "assistant shadow is missing for stored relation"); err != nil {
				return summary, err
			}
			summary.Unverifiable++
		}
	}
	return summary, nil
}

// verifyBusinessTargetRelation resolves the live relation and either records it
// as verified (with the live upstream revision) or degrades any stored relation
// to unverifiable. A relation is only ever created after a successful live
// read; failures never fabricate a verified row from shadow data.
func (s *Service) verifyBusinessTargetRelation(ctx context.Context, tenantID, kind, targetID string) (bool, error) {
	target, err := s.loadDataScopeBusinessTarget(ctx, tenantID, kind, targetID)
	if err != nil {
		if dataScopeRefusalError(err) {
			if _, markErr := s.DataScope().MarkAssistantRelationUnverifiable(ctx, tenantID, targetID,
				"system", "live upstream relation is unreadable or unparsable"); markErr != nil {
				return false, markErr
			}
			return false, nil
		}
		return false, err
	}
	_, engineIDs, err := s.resolveDataScopeTargetDatasets(ctx, tenantID, target)
	if err != nil {
		if dataScopeRefusalError(err) {
			if _, markErr := s.DataScope().MarkAssistantRelationUnverifiable(ctx, tenantID, targetID,
				"system", "dataset reference is not registered in the tenant"); markErr != nil {
				return false, markErr
			}
			return false, nil
		}
		return false, err
	}
	if err := s.refreshBusinessTargetRelation(ctx, tenantID, "system", targetID, engineIDs, target.UpstreamRevision, true, true); err != nil {
		if dataScopeRefusalError(err) {
			if _, markErr := s.DataScope().MarkAssistantRelationUnverifiable(ctx, tenantID, targetID,
				"system", "live relation cannot be persisted as verified"); markErr != nil {
				return false, markErr
			}
			return false, nil
		}
		return false, err
	}
	return true, nil
}
