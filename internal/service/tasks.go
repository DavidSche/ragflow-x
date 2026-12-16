package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// CreateTask persists a queue entry with id/status defaults.
func (s *Service) CreateTask(ctx context.Context, task *model.Task) error {
	if task.ID == "" {
		task.ID = id.New()
	}
	if task.Status == "" {
		task.Status = model.TaskStatusQueued
	}
	return s.Store.CreateTask(ctx, task)
}

// ListTasks returns a page of the tenant's operator queue.
func (s *Service) ListTasks(ctx context.Context, tenantID string, page, pageSize int) ([]model.Task, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	return s.Store.ListTasks(ctx, tenantID, page, pageSize)
}

// DeleteTasks removes terminal task projections for an operator-facing
// history cleanup. Running and queued tasks remain visible until they reach a
// terminal state because RAGFlow is still the source of truth for progress.
func (s *Service) DeleteTasks(ctx context.Context, tenantID string, ids []string) (int64, error) {
	if len(ids) == 0 || len(ids) > 100 {
		return 0, httperr.BadRequest(40089, "task ids must be between 1 and 100")
	}
	requested := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			return 0, httperr.BadRequest(40089, "task ids must be unique and non-empty")
		}
		if _, exists := requested[id]; exists {
			return 0, httperr.BadRequest(40089, "task ids must be unique and non-empty")
		}
		requested[id] = struct{}{}
	}

	tasks, err := s.Store.ListTasksByIDs(ctx, tenantID, ids)
	if err != nil {
		return 0, err
	}
	for _, task := range tasks {
		if _, exists := requested[task.ID]; !exists {
			continue
		}
		if task.Status != model.TaskStatusDone && task.Status != model.TaskStatusFailed && task.Status != model.TaskStatusStopped {
			return 0, httperr.BadRequest(40089, "only terminal tasks can be deleted")
		}
		delete(requested, task.ID)
	}
	if len(requested) != 0 {
		return 0, httperr.NotFound("task not found")
	}

	deleted, err := s.Store.DeleteTerminalTasks(ctx, tenantID, ids)
	if err != nil {
		return 0, err
	}
	if deleted != int64(len(ids)) {
		return deleted, httperr.New(409, 40910, "task status changed during deletion")
	}
	return deleted, nil
}

// SyncTaskProgress polls RAGFlow's real document parsing state for a tenant
// (empty tenantID syncs every tenant) and pushes the derived status/progress
// back onto the operator queue. It runs as the async worker's first consumer.
//
// The order of the three passes below is the whole design (doc/369 §3):
//
//	(1) evidence  — the engine's listing, plus the quality gate's verdict folded
//	                into it, because a quarantined document must not be described
//	                as a finished one;
//	(2) verdict   — the ledger convergence, which decides what that evidence means
//	                for each governed source;
//	(3) projection— the queue rows, derived once from (1)+(2) and written once.
//
// Writing (3) before (2) is what let the engine's "done" outlive the ledger's
// "needs_review"; writing (3) inside (2) is what left unlinked and ungoverned rows
// behind. Neither is possible while the passes stay separate and ordered.
func (s *Service) SyncTaskProgress(ctx context.Context, tenantID string) error {
	links, err := s.Store.ListAllDatasetLinks(ctx, repository.DatasetFilter{TenantID: tenantID})
	if err != nil {
		return err
	}
	var failures []error
	// The "this row's dataset link is gone" sweep is a tenant question, not a
	// dataset one: it used to run once per link and re-read the whole queue page by
	// page for every one of them, then swallow its own read errors. It now runs
	// once per tenant with the set of links this scan is walking, which is the same
	// answer for the cost of one pass and one way to fail.
	linksByTenant := make(map[string]map[string]struct{}, len(links))
	linksOfTenant := make(map[string][]model.DatasetLink, len(links))
	for _, link := range links {
		if linksByTenant[link.TenantID] == nil {
			linksByTenant[link.TenantID] = make(map[string]struct{})
		}
		linksByTenant[link.TenantID][link.ID] = struct{}{}
		linksOfTenant[link.TenantID] = append(linksOfTenant[link.TenantID], link)
	}
	for tenant, linked := range linksByTenant {
		if err := s.markTasksWithoutDatasetLink(ctx, tenant, linked); err != nil {
			logger.Warn("task link sweep failed", "tenant_id", tenant, "error", err)
			failures = append(failures, err)
		}
	}
	walked := s.convergeScope(ctx, tenantID, links)
	walkedIDs := make(map[string]struct{}, len(walked))
	for _, link := range walked {
		walkedIDs[link.ID] = struct{}{}
	}
	for _, link := range walked {
		documents, err := s.RAGFlow.ListDocuments(ctx, link.RAGFlowDatasetID)
		if err != nil {
			err = fmt.Errorf("list documents for dataset %s: %w", link.RAGFlowDatasetID, err)
			logger.Warn("incremental task sync failed", "dataset_id", link.ID, "error", err)
			failures = append(failures, err)
			continue
		}
		for index := range documents {
			document := &documents[index]
			if status, _, _ := mapRAGFlowDocument(*document); status == model.TaskStatusDone {
				report, err := s.recordParseQualityForDocument(ctx, link.TenantID, &link, *document, "system", document.ID)
				if err != nil {
					logger.Warn("parse quality gate evaluation failed", "dataset_id", link.ID, "document_id", document.ID, "error", err)
					failures = append(failures, err)
					continue
				}
				if report != nil && (report.GateAction == model.GateActionRetry || report.GateAction == model.GateActionQuarantine) {
					document.Status = "failed"
					document.ProgressMsg = "quality gate " + strings.ToLower(report.GateAction)
				}
			}
		}
		rows, err := s.syncIncrementalLedgerForDataset(ctx, link.TenantID, &link, documents)
		if err != nil {
			logger.Warn("incremental ledger sync failed", "dataset_id", link.ID, "error", err)
			failures = append(failures, err)
		}
		// The projection runs even when the ledger convergence reported failures: the
		// rows it returned are the ones already written, and a queue that hides them
		// because a *different* source of the same dataset failed would repeat the
		// "one failure costs the batch" defect the ledger loop already refuses.
		if err := s.projectParseTasks(ctx, &link, documents, rows); err != nil {
			logger.Warn("parse task projection failed", "dataset_id", link.ID, "error", err)
			failures = append(failures, err)
		}
	}
	// The name audit runs after the walk, per tenant, over the datasets this pass did
	// *not* scan: their names were not looked at by anything above, and a name changed
	// in the engine's own UI leaves no row state behind to notice (419 row 21). It is
	// cheap by construction — one listing per dataset per tenant window — and its
	// findings are reported like the scan's rename debt: logged, not failed.
	for tenant, tenantLinks := range linksOfTenant {
		if _, err := s.auditIncrementalRevisionNames(ctx, tenant, tenantLinks, walkedIDs); err != nil {
			logger.Warn("converge name audit failed", "tenant_id", tenant, "error", err)
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// convergeFullSweepDefaultWindow is how old a full pass may get before the next
// pass walks every dataset again (doc/409 T25).
//
// This window is the only thing that bounds how long work visible to *no*
// unsettled signal may wait: when an edit is published, its change event closes
// and the dataset leaves the narrowed scope, while the superseded revision it
// left behind is still enabled in the engine until some pass settles it. Fifteen
// minutes is far below the "old revision still retrievable" harm being measured
// here, and far above one narrowed pass (seconds), so it never turns the whole
// feature back into a full pass every minute.
const convergeFullSweepDefaultWindow = 15 * time.Minute

// convergeScope returns the links this pass should walk: everything when a full
// sweep is due (or when the caller asked for every tenant), otherwise only the
// datasets that still have work the pass can move.
//
// A broken scope read falls back to *everything*. The filter exists to save work,
// not to decide whether there is work: answering "nothing to do" because a
// query failed would strand every parsing source on the tenant until the next
// full sweep, which is the exact silence this pass exists to end.
func (s *Service) convergeScope(ctx context.Context, tenantID string, links []model.DatasetLink) []model.DatasetLink {
	now := time.Now().UTC()
	linked := len(links)
	fullSweep := tenantID == "" || s.convergeFullSweepDue(now, tenantID)
	walked := links
	if !fullSweep {
		unsettled, err := s.Store.ListUnsettledDatasetIDs(ctx, tenantID)
		if err != nil {
			logger.Warn("converge scope read failed; running the full pass", "tenant_id", tenantID, "error", err)
			fullSweep = true
		} else {
			walked = datasetLinksInScope(links, unsettled)
		}
	}
	if fullSweep {
		// A full pass walks every dataset and reconciles every settled source's names, so
		// it is also the audit's evidence: it restarts the tenants' audit windows, which
		// keeps the audit from listing a dataset that was scanned seconds ago
		// (incremental_name_audit.go). An all-tenant pass has to say so for every tenant
		// it walked, because the window is theirs, not the pass's.
		if tenantID == "" {
			for _, tenant := range datasetLinkTenants(links) {
				s.claimConvergeNameAudit(now, tenant)
			}
		} else {
			s.claimConvergeNameAudit(now, tenantID)
		}
	}
	// One line per pass, so "the converge pass felt slow/fast" always has an
	// answer in the logs: how many datasets the tenant has, and how many this
	// pass actually walked.
	logger.Debug("converge pass scope", "tenant_id", tenantID, "full_sweep", fullSweep,
		"linked_datasets", linked, "walked_datasets", len(walked))
	return walked
}

// datasetLinkTenants lists the tenants a link set spans, once each, in the order they
// first appear. It answers "whose windows does this all-tenant pass restart".
func datasetLinkTenants(links []model.DatasetLink) []string {
	seen := make(map[string]struct{}, len(links))
	tenants := make([]string, 0, len(links))
	for _, link := range links {
		if _, ok := seen[link.TenantID]; ok {
			continue
		}
		seen[link.TenantID] = struct{}{}
		tenants = append(tenants, link.TenantID)
	}
	return tenants
}

// convergeFullSweepDue reports whether this tenant's pass must walk every
// dataset, and claims that tenant's slot when it does. Two passes for the same
// tenant racing the window both read "not due" or one of them wins the claim:
// extra narrowed passes only cost work the filter already decided was
// unnecessary, and a duplicated full sweep is idempotent, so no locking is
// needed beyond this one stamp.
//
// The slot belongs to the tenant. One stamp for the whole process makes the
// window a prize instead of a cadence: with N tenants polling, a given tenant
// waits N windows, so the documented "bounded staleness" becomes N times the
// window — on the test bench a tenant with 44 datasets was walked once in
// twelve hours while a zero-link tenant kept winning the slot.
func (s *Service) convergeFullSweepDue(now time.Time, tenantID string) bool {
	window := s.convergeFullSweepWindow
	if window <= 0 {
		window = convergeFullSweepDefaultWindow
	}
	s.convergeFullSweepMu.Lock()
	defer s.convergeFullSweepMu.Unlock()
	if s.convergeFullSweptAt == nil {
		s.convergeFullSweptAt = make(map[string]time.Time)
	}
	if last, ok := s.convergeFullSweptAt[tenantID]; ok && now.Sub(last) < window {
		return false
	}
	s.convergeFullSweptAt[tenantID] = now
	return true
}

// datasetLinksInScope keeps only the links whose dataset still has unsettled
// work, preserving the order the caller listed them in.
func datasetLinksInScope(links []model.DatasetLink, unsettled []string) []model.DatasetLink {
	if len(unsettled) == 0 {
		return nil
	}
	wanted := make(map[string]struct{}, len(unsettled))
	for _, id := range unsettled {
		wanted[id] = struct{}{}
	}
	out := make([]model.DatasetLink, 0, len(unsettled))
	for _, link := range links {
		if _, ok := wanted[link.ID]; ok {
			out = append(out, link)
		}
	}
	return out
}

func mapRAGFlowDocument(document ragflow.Document) (status string, progress int, detail string) {
	run := strings.ToLower(strings.TrimSpace(document.Status))
	raw := int(math.Round(document.Progress * 100))
	if raw < 0 {
		raw = 0
	}
	if raw > 100 {
		raw = 100
	}
	detail = strings.TrimSpace(document.ProgressMsg)
	switch {
	case run == "3" || strings.HasPrefix(run, "done") || run == "parsed":
		return model.TaskStatusDone, 100, detail
	case run == "4" || strings.HasPrefix(run, "fail"):
		return model.TaskStatusFailed, raw, detail
	case run == "2" || strings.HasPrefix(run, "cancel"):
		return model.TaskStatusStopped, raw, detail
	case run == "0" || strings.HasPrefix(run, "unstart") || run == "" || strings.HasPrefix(run, "pending"):
		return model.TaskStatusQueued, raw, detail
	default:
		return model.TaskStatusRunning, raw, detail
	}
}

// markTasksWithoutDatasetLink stops open parse rows whose dataset link no longer
// exists. `linked` is the set of dataset ids this scan is walking, so the sweep
// answers the same question without a database read per task.
//
// It is one of the two writers of a queue row that is *not* a projection of engine
// facts (the other is the upload path recording its own failure), and
// parse_task_projection_gate_test.go pins that list. Its verdict is deliberately a
// stop rather than a failure: nothing went wrong with the parse, the workspace the
// row belongs to is gone.
func (s *Service) markTasksWithoutDatasetLink(ctx context.Context, tenantID string, linked map[string]struct{}) error {
	const pageSize = 200
	var failures []error
	for page := 1; page <= 100; page++ {
		tasks, _, err := s.Store.ListTasks(ctx, tenantID, page, pageSize)
		if err != nil {
			return err
		}
		for _, task := range tasks {
			if task.TaskType != model.TaskTypeParse || !model.IsOpenTaskStatus(task.Status) {
				continue
			}
			if _, exists := linked[task.DatasetID]; exists {
				continue
			}
			task.Status = model.TaskStatusStopped
			task.Progress = 0
			task.Detail = parseTaskDetailDatasetLinkRemoved
			if err := s.Store.UpdateTask(ctx, &task); err != nil {
				failures = append(failures, fmt.Errorf("stop orphaned parse task %s: %w", task.ID, err))
			}
		}
		if len(tasks) < pageSize {
			break
		}
	}
	return errors.Join(failures...)
}
