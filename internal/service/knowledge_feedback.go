package service

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// E3-T3 feedback closure (doc/develop/431 §4.2, D-E3-2).
//
// ConvertBadcaseToEvalCase now: binds provenance from the source answer
// snapshot (never current configuration), redacts recognizable sensitive
// formats before writing, keeps the case draft with empty expected fields for
// manual confirmation, and is idempotent per (eval_set_id, source event/snapshot).

var redactionPatterns = []struct {
	kind    string
	pattern *regexp.Regexp
	replace string
}{
	{"email", regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`), "[REDACTED_EMAIL]"},
	{"phone", regexp.MustCompile(`(?:\+?86[\-\s]?)?1[3-9]\d{9}`), "[REDACTED_PHONE]"},
	{"id_card", regexp.MustCompile(`\b\d{17}[\dXx]\b`), "[REDACTED_ID]"},
	{"bank_card", regexp.MustCompile(`\b\d{16,19}\b`), "[REDACTED_ACCOUNT]"},
	{"url_secret", regexp.MustCompile(`(?i)([?&](?:token|key|secret|password|sign|sig|access_token)=)[^&\s#]+`), "${1}[REDACTED]"},
}

// RedactFeedbackText applies the deterministic server-side redaction before
// anything from a feedback event enters an evaluation set or evidence snapshot.
func RedactFeedbackText(value string) (string, map[string]int64) {
	counts := map[string]int64{}
	out := value
	for _, item := range redactionPatterns {
		hits := 0
		out = item.pattern.ReplaceAllStringFunc(out, func(match string) string {
			hits++
			return item.pattern.ReplaceAllString(match, item.replace)
		})
		if hits > 0 {
			counts[item.kind] += int64(hits)
		}
	}
	return out, counts
}

func redactionSummaryJSON(counts map[string]int64) string {
	if len(counts) == 0 {
		return "{}"
	}
	encoded, err := json.Marshal(counts)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

// ConvertBadcaseToEvalCase captures a real failure as an evaluation case.
func (s *Service) ConvertBadcaseToEvalCase(ctx context.Context, tenantID string, scopeAll bool, eventID, evalSetID string, actorIDs ...string) (*model.EvalCase, error) {
	actorID := knowledgeOpsActorID(actorIDs)
	if actorID != "" {
		if err := s.RequireKnowledgeOpsContentAccess(ctx, actorID); err != nil {
			return nil, err
		}
	}
	scope, err := s.knowledgeOpsDataScopeForActor(ctx, tenantID, actorID, scopeAll)
	if err != nil {
		return nil, err
	}
	event, err := s.Store.GetKnowledgeOpsEvent(ctx, tenantID, eventID, scopeAll, knowledgeOpsScopes(scope)...)
	if err != nil {
		return nil, err
	}
	if event == nil {
		return nil, httperr.NotFound("knowledge ops event not found")
	}
	eventTenantID := tenantID
	if scopeAll {
		eventTenantID = event.TenantID
	}
	evalSet, err := s.Store.GetEvalSet(ctx, eventTenantID, evalSetID)
	if err != nil {
		return nil, err
	}
	if evalSet == nil {
		return nil, httperr.NotFound("evaluation set not found")
	}
	// Idempotency/dedup: same event in the same eval set returns the existing case.
	if existing, err := s.Store.GetEvalCaseBySource(ctx, eventTenantID, evalSet.ID, event.ID, ""); err != nil {
		return nil, err
	} else if existing != nil {
		return existing, nil
	}
	var snapshot *model.AnswerSnapshot
	if strings.TrimSpace(event.RequestID) != "" {
		snapshot, err = s.Store.GetAnswerSnapshotByRequest(ctx, eventTenantID, event.RequestID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			snapshot, err = nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if snapshot != nil {
		if existing, err := s.Store.GetEvalCaseBySource(ctx, eventTenantID, evalSet.ID, "", snapshot.ID); err != nil {
			return nil, err
		} else if existing != nil {
			return existing, nil
		}
	}

	redactedQuestion, questionCounts := RedactFeedbackText(event.Question)
	redactedComment, commentCounts := RedactFeedbackText(event.FeedbackComment)
	summary := map[string]int64{}
	for k, v := range questionCounts {
		summary[k] += v
	}
	for k, v := range commentCounts {
		summary[k] += v
	}
	bindingStatus := model.BindingStatusUnbound
	knowledgeVersion, assistantReleaseID, retrievalConfigVersion := "", "", ""
	snapshotID := ""
	if snapshot != nil {
		snapshotID = snapshot.ID
		knowledgeVersion = snapshot.KnowledgeVersion
		assistantReleaseID = snapshot.AssistantReleaseID
		retrievalConfigVersion = snapshot.RetrievalConfigVersion
		bindingStatus = snapshot.BindingStatus
		if bindingStatus == "" {
			present := 0
			for _, value := range []string{knowledgeVersion, assistantReleaseID, retrievalConfigVersion} {
				if strings.TrimSpace(value) != "" {
					present++
				}
			}
			switch {
			case present == 3:
				bindingStatus = model.BindingStatusBound
			case present > 0:
				bindingStatus = model.BindingStatusPartial
			default:
				bindingStatus = model.BindingStatusUnbound
			}
		}
	}
	now := time.Now().UTC()
	evalCase := &model.EvalCase{
		ID: id.New(), TenantID: eventTenantID, EvalSetID: evalSet.ID, Question: redactedQuestion,
		ExpectedAnswer: "", ExpectedKeywords: "", ExpectedCitationDocIDs: "",
		Source: model.EvalSourceBadcase, SourceID: event.ID,
		SourceSessionID: event.SessionID, SourceRequestID: event.RequestID,
		SourceFeedbackComment: redactedComment, Status: model.EvalStatusDraft,
		SourceAnswerSnapshotID: snapshotID, KnowledgeVersion: knowledgeVersion,
		AssistantReleaseID: assistantReleaseID, RetrievalConfigVersion: retrievalConfigVersion,
		BindingStatus: bindingStatus, RedactionSummaryJSON: redactionSummaryJSON(summary),
		CreatedBy: event.UserID, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Store.CreateEvalCases(ctx, eventTenantID, []model.EvalCase{*evalCase}); err != nil {
		return nil, err
	}
	if _, err := s.Store.LinkKnowledgeOpsEvalCase(ctx, eventTenantID, eventID, evalSet.ID, evalCase.ID); err != nil {
		return nil, err
	}
	return evalCase, nil
}

type ConfirmEvalCaseInput struct {
	ExpectedAnswer         string `json:"expected_answer"`
	ExpectedKeywords       string `json:"expected_keywords"`
	ExpectedCitationDocIDs string `json:"expected_citation_doc_ids"`
}

type EvalCaseConfirmRequest struct {
	ExpectedAnswer         string `json:"expected_answer"`
	ExpectedKeywords       string `json:"expected_keywords"`
	ExpectedCitationDocIDs string `json:"expected_citation_doc_ids"`
}

// ConfirmEvalCase moves a draft conversion into a runnable case. The human
// supplies expected answer, keywords or citation doc ids; the system never
// copies the original answer as ground truth (D-E3-2).
func (s *Service) ConfirmEvalCase(ctx context.Context, tenantID, actorID, caseID string, input ConfirmEvalCaseInput) (*model.EvalCase, error) {
	item, err := s.Store.GetEvalCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, httperr.NotFound("evaluation case not found")
	}
	if strings.TrimSpace(input.ExpectedAnswer) == "" && strings.TrimSpace(input.ExpectedKeywords) == "" && strings.TrimSpace(input.ExpectedCitationDocIDs) == "" {
		return nil, httperr.BadRequest(40090, "confirmed case requires expected answer, keywords or citation document ids")
	}
	now := time.Now().UTC()
	updated, err := s.Store.UpdateEvalCaseConfirmation(ctx, tenantID, caseID, actorID, now,
		input.ExpectedAnswer, input.ExpectedKeywords, input.ExpectedCitationDocIDs)
	if err != nil {
		return nil, err
	}
	if !updated {
		return nil, httperr.NotFound("evaluation case not found")
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "eval_case.confirm",
		Resource: "eval-set", ResourceID: caseID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{
			"eval_set_id": item.EvalSetID, "source": item.Source,
			"source_answer_snapshot_id": item.SourceAnswerSnapshotID,
			"binding_status":            item.BindingStatus,
		}),
	})
	return s.Store.GetEvalCase(ctx, tenantID, caseID)
}
