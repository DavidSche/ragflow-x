package service

import (
	"context"
	"errors"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// C-08 content-permission separation (doc/develop/448 §2.4, 463 §2.3):
// aggregate knowledge-ops metrics are open to knowledge-ops:read, while the
// complete question / answer / feedback text requires a dedicated content
// permission (or governance.read on the tenant). Callers without it only get a
// redacted summary, and single-event localization/review is refused.
const (
	knowledgeOpsContentAction   = "read-content"
	knowledgeOpsContentResource = "knowledge-ops"

	knowledgeOpsSummaryQuestionRunes = 24
	knowledgeOpsSummaryAnswerRunes   = 80
	knowledgeOpsSummaryNoteRunes     = 60
)

func knowledgeOpsContentRefs() []PermissionRef {
	return []PermissionRef{
		{Action: knowledgeOpsContentAction, Resource: knowledgeOpsContentResource},
		{Action: "governance.read", Resource: "tenant"},
	}
}

// KnowledgeOpsContentAccess reports whether actorID may read full knowledge-ops
// content. An empty actor is an internal job and never uses this gate.
func (s *Service) KnowledgeOpsContentAccess(ctx context.Context, actorID string) bool {
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return false
	}
	return s.CanAny(ctx, actorID, knowledgeOpsContentRefs()...)
}

// RequireKnowledgeOpsContentAccess fails closed for callers that ask for the
// full body (feedback localization, single-event review, sampled-item review).
func (s *Service) RequireKnowledgeOpsContentAccess(ctx context.Context, actorID string) error {
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return httperr.Forbidden("knowledge ops content permission required")
	}
	_, err := s.AuthorizeAny(ctx, actorID, knowledgeOpsContentRefs()...)
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrForbidden) {
		return httperr.Forbidden("knowledge ops content permission required")
	}
	return err
}

func knowledgeOpsRedactedSummary(value string, limit int) string {
	redacted, _ := RedactFeedbackText(strings.TrimSpace(value))
	return truncateKnowledgeText(redacted, limit)
}

func redactKnowledgeOpsEventForSummary(event *model.KnowledgeOpsEvent) {
	if event == nil {
		return
	}
	event.Question = knowledgeOpsRedactedSummary(event.Question, knowledgeOpsSummaryQuestionRunes)
	event.AnswerExcerpt = knowledgeOpsRedactedSummary(event.AnswerExcerpt, knowledgeOpsSummaryAnswerRunes)
	event.FeedbackComment = knowledgeOpsRedactedSummary(event.FeedbackComment, knowledgeOpsSummaryNoteRunes)
	event.ReviewNote = knowledgeOpsRedactedSummary(event.ReviewNote, knowledgeOpsSummaryNoteRunes)
	event.ContentRedacted = true
}

func redactKnowledgeOpsQueryRow(row *model.KnowledgeOpsQueryRow) {
	if row == nil {
		return
	}
	row.Question = knowledgeOpsRedactedSummary(row.Question, knowledgeOpsSummaryQuestionRunes)
	row.ContentRedacted = true
}

func redactQualitySampleItemForSummary(item *model.QualitySampleItem) {
	if item == nil {
		return
	}
	item.Question = knowledgeOpsRedactedSummary(item.Question, knowledgeOpsSummaryQuestionRunes)
	item.AnswerExcerpt = knowledgeOpsRedactedSummary(item.AnswerExcerpt, knowledgeOpsSummaryAnswerRunes)
	item.ReviewNote = knowledgeOpsRedactedSummary(item.ReviewNote, knowledgeOpsSummaryNoteRunes)
	item.ContentRedacted = true
}

func (s *Service) auditKnowledgeOpsContentRead(ctx context.Context, tenantID, actorID, action, resourceID string, detail map[string]interface{}) {
	if strings.TrimSpace(actorID) == "" {
		return
	}
	// Content reads are best-effort audited; the authorization decision itself
	// is already enforced above and must not be undone by an audit write miss.
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: action,
		Resource: knowledgeOpsContentResource, ResourceID: resourceID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(detail),
	})
}
