package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	ragflow "github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Turn evidence modes and attribution completeness values are a closed set.
const (
	TurnEvidenceModePassthrough  = "passthrough"
	TurnEvidenceModeNativeSearch = "native_retrieval"

	TurnEvidenceComplete = "complete"
	TurnEvidencePartial  = "partial"
	TurnEvidenceUnknown  = "unknown"

	TurnEvidenceSourceRetrieval  = "retrieval"
	TurnEvidenceSourceMemory     = "memory"
	TurnEvidenceSourceAttachment = "attachment"
	TurnEvidenceSourceReport     = "report"
)

// DataScopeTurnEvidenceSource describes one evidence item that actually entered
// model context (not only the pieces finally cited in the answer).
type DataScopeTurnEvidenceSource struct {
	Kind             string     `json:"kind"`
	DatasetID        string     `json:"dataset_id,omitempty"`
	DocumentID       string     `json:"document_id,omitempty"`
	ChunkID          string     `json:"chunk_id,omitempty"`
	MemoryID         string     `json:"memory_id,omitempty"`
	MessageID        int64      `json:"message_id,omitempty"`
	PolicyID         string     `json:"policy_id,omitempty"`
	PolicyGeneration int64      `json:"policy_generation,omitempty"`
	ConsentVersion   int64      `json:"consent_version,omitempty"`
	ForgetAt         string     `json:"forget_at,omitempty"`
	FileID           string     `json:"file_id,omitempty"`
	Filename         string     `json:"filename,omitempty"`
	TicketDigest     string     `json:"ticket_digest,omitempty"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	CreatedBy        string     `json:"created_by,omitempty"`
	AssistantID      string     `json:"assistant_id,omitempty"`
	SessionID        string     `json:"session_id,omitempty"`
	ReportID         string     `json:"report_id,omitempty"`
	Revision         int64      `json:"revision,omitempty"`
	SectionKey       string     `json:"section_key,omitempty"`
	Status           string     `json:"status,omitempty"`
}

// TurnEvidenceExtras is the source-chain payload recorded with a turn.
type TurnEvidenceExtras struct {
	AssistantID             string
	TargetKind              string
	Mode                    string
	AttributionCompleteness string
	Sources                 []DataScopeTurnEvidenceSource
	RelationValidUntil      *time.Time
}

type turnACLPolicySummary struct {
	Mode                  string `json:"mode"`
	MaxStaleSeconds       int    `json:"max_stale_seconds"`
	PolicyVersion         int    `json:"policy_version"`
	PublicEvidencePresent bool   `json:"public_evidence_present"`
}

type turnACLProjectionSummary struct {
	DocumentID            string `json:"document_id"`
	DatasetID             string `json:"dataset_id"`
	Mode                  string `json:"mode"`
	ACLHash               string `json:"acl_hash"`
	ACLStatus             string `json:"acl_status"`
	PolicyVersion         int    `json:"policy_version"`
	PublicEvidencePresent bool   `json:"public_evidence_present"`
	AllowPrincipalsDigest string `json:"allow_principals_digest"`
	DenyPrincipalsDigest  string `json:"deny_principals_digest"`
}

type turnACLDatasetSummary struct {
	DatasetID   string                     `json:"dataset_id"`
	Policies    []turnACLPolicySummary     `json:"policies"`
	Projections []turnACLProjectionSummary `json:"projections"`
}

type turnACLSummary struct {
	Datasets []turnACLDatasetSummary `json:"datasets"`
}

func canonicalTurnEvidenceSources(sources []DataScopeTurnEvidenceSource) ([]DataScopeTurnEvidenceSource, error) {
	allowed := map[string]bool{
		TurnEvidenceSourceRetrieval: true, TurnEvidenceSourceMemory: true,
		TurnEvidenceSourceAttachment: true, TurnEvidenceSourceReport: true,
	}
	clean := make([]DataScopeTurnEvidenceSource, 0, len(sources))
	for _, src := range sources {
		src.Kind = strings.TrimSpace(src.Kind)
		if !allowed[src.Kind] {
			return nil, httperr.BadRequest(40000, "turn evidence source kind is invalid")
		}
		src.DatasetID = strings.TrimSpace(src.DatasetID)
		src.DocumentID = strings.TrimSpace(src.DocumentID)
		src.ChunkID = strings.TrimSpace(src.ChunkID)
		src.MemoryID = strings.TrimSpace(src.MemoryID)
		src.PolicyID = strings.TrimSpace(src.PolicyID)
		src.FileID = strings.TrimSpace(src.FileID)
		src.Filename = strings.TrimSpace(src.Filename)
		src.TicketDigest = strings.TrimSpace(src.TicketDigest)
		src.CreatedBy = strings.TrimSpace(src.CreatedBy)
		src.AssistantID = strings.TrimSpace(src.AssistantID)
		src.SessionID = strings.TrimSpace(src.SessionID)
		src.ReportID = strings.TrimSpace(src.ReportID)
		src.SectionKey = strings.TrimSpace(src.SectionKey)
		src.Status = strings.TrimSpace(src.Status)
		clean = append(clean, src)
	}
	sort.Slice(clean, func(i, j int) bool {
		return turnEvidenceCanonicalLess(clean[i], clean[j])
	})
	return clean, nil
}

func canonicalTurnACLSummary(summary turnACLSummary) turnACLSummary {
	out := turnACLSummary{Datasets: make([]turnACLDatasetSummary, 0, len(summary.Datasets))}
	for _, ds := range summary.Datasets {
		item := turnACLDatasetSummary{DatasetID: ds.DatasetID, Policies: append([]turnACLPolicySummary(nil), ds.Policies...), Projections: append([]turnACLProjectionSummary(nil), ds.Projections...)}
		sort.Slice(item.Policies, func(i, j int) bool {
			left, _ := json.Marshal(item.Policies[i])
			right, _ := json.Marshal(item.Policies[j])
			return string(left) < string(right)
		})
		sort.Slice(item.Projections, func(i, j int) bool {
			return item.Projections[i].DocumentID < item.Projections[j].DocumentID
		})
		out.Datasets = append(out.Datasets, item)
	}
	sort.Slice(out.Datasets, func(i, j int) bool { return out.Datasets[i].DatasetID < out.Datasets[j].DatasetID })
	return out
}

// buildTurnEvidenceACLSummary reads the current source ACL bindings and the
// document projections referenced by the evidence sources. Errors are returned
// so callers fail closed: an unreadable ACL cannot prove that a historical turn
// remains safe.
func (s *Service) buildTurnEvidenceACLSummary(ctx context.Context, tenantID string, datasetEngineIDs []string, sources []DataScopeTurnEvidenceSource) (turnACLSummary, error) {
	summary := turnACLSummary{Datasets: []turnACLDatasetSummary{}}
	links, err := s.Store.ListAllDatasetLinks(ctx, repository.DatasetFilter{TenantID: tenantID})
	if err != nil {
		return summary, err
	}
	byEngine := make(map[string]string, len(links))
	for _, link := range links {
		if strings.TrimSpace(link.RAGFlowDatasetID) != "" {
			byEngine[link.RAGFlowDatasetID] = link.ID
		}
	}
	engineIDs := make([]string, 0, len(datasetEngineIDs))
	seenEngine := map[string]bool{}
	for _, id := range datasetEngineIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seenEngine[id] {
			seenEngine[id] = true
			engineIDs = append(engineIDs, id)
		}
	}
	sort.Strings(engineIDs)
	documentsByDataset := map[string][]string{}
	for _, src := range sources {
		if src.Kind == TurnEvidenceSourceRetrieval && src.DatasetID != "" && src.DocumentID != "" {
			documentsByDataset[src.DatasetID] = append(documentsByDataset[src.DatasetID], src.DocumentID)
		}
	}
	for _, engineID := range engineIDs {
		linkID := byEngine[engineID]
		if linkID == "" {
			return summary, httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "evidence dataset is not registered in the tenant")
		}
		ds := turnACLDatasetSummary{DatasetID: engineID, Policies: []turnACLPolicySummary{}, Projections: []turnACLProjectionSummary{}}
		policies, err := s.Store.ListConnectorACLPolicyByDataset(ctx, tenantID, []string{linkID})
		if err != nil {
			return summary, err
		}
		for _, policy := range policies {
			maxStale := policy.MaxStaleSeconds
			if maxStale <= 0 {
				maxStale = aclDefaultMaxStaleSeconds
			}
			ds.Policies = append(ds.Policies, turnACLPolicySummary{
				Mode: policy.EffectiveMode(), MaxStaleSeconds: maxStale, PolicyVersion: policy.PolicyVersion,
				PublicEvidencePresent: strings.TrimSpace(policy.PublicEvidence) != "",
			})
		}
		rows, err := s.Store.ListSourceACLProjections(ctx, tenantID, linkID)
		if err != nil {
			return summary, err
		}
		docs := map[string]bool{}
		for _, doc := range documentsByDataset[engineID] {
			docs[doc] = true
		}
		for _, row := range rows {
			if len(docs) > 0 && !docs[row.RAGFlowDocumentID] {
				continue
			}
			decoded := decodeACLPrincipals(row)
			allowHash := turnEvidenceHashHex(strings.Join(model.NormalizeACLPrincipals(decoded.AllowPrincipals), "\x00"))
			denyHash := turnEvidenceHashHex(strings.Join(model.NormalizeACLPrincipals(decoded.DenyPrincipals), "\x00"))
			ds.Projections = append(ds.Projections, turnACLProjectionSummary{
				DocumentID: row.RAGFlowDocumentID, DatasetID: engineID, Mode: row.Mode,
				ACLHash: row.ACLHash, ACLStatus: row.ACLStatus, PolicyVersion: row.PolicyVersion,
				PublicEvidencePresent: strings.TrimSpace(row.PublicEvidence) != "",
				AllowPrincipalsDigest: allowHash, DenyPrincipalsDigest: denyHash,
			})
		}
		summary.Datasets = append(summary.Datasets, ds)
	}
	return canonicalTurnACLSummary(summary), nil
}

func turnEvidenceHashHex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func turnEvidenceDigest(tenantID, conversationID, turnID, actorID string, ev *model.DataScopeTurnEvidence) string {
	payload := struct {
		TenantID               string `json:"tenant_id"`
		ConversationID         string `json:"conversation_id"`
		TurnID                 string `json:"turn_id"`
		ActorID                string `json:"actor_id"`
		AssistantID            string `json:"assistant_id"`
		TargetKind             string `json:"target_kind"`
		Mode                   string `json:"mode"`
		Completeness           string `json:"completeness"`
		DatasetIDsJSON         string `json:"dataset_ids_json"`
		SourcesJSON            string `json:"sources_json"`
		ACLSummaryJSON         string `json:"acl_summary_json"`
		InputHash              string `json:"input_hash"`
		RelationValidUntilUnix int64  `json:"relation_valid_until_unix"`
		PolicyVersion          int64  `json:"policy_version"`
		PolicySchemaVersion    string `json:"policy_schema_version"`
		ValidUntilUnix         int64  `json:"valid_until_unix"`
	}{
		TenantID: tenantID, ConversationID: conversationID, TurnID: turnID, ActorID: actorID,
		AssistantID: ev.AssistantID, TargetKind: ev.TargetKind, Mode: ev.EvidenceMode,
		Completeness: ev.AttributionCompleteness, DatasetIDsJSON: ev.DatasetIDsJSON,
		SourcesJSON: ev.SourcesJSON, ACLSummaryJSON: ev.ACLSummaryJSON, InputHash: ev.InputHash,
		PolicyVersion: ev.PolicyVersion, PolicySchemaVersion: ev.PolicySchemaVersion,
		ValidUntilUnix: ev.ValidUntil.UTC().Unix(),
	}
	if ev.RelationValidUntil != nil {
		payload.RelationValidUntilUnix = ev.RelationValidUntil.UTC().Unix()
	}
	raw, _ := json.Marshal(payload)
	return turnEvidenceHashHex(string(raw))
}

// verifyTurnEvidenceChain re-checks every historical evidence source and the
// ACL summary/digest. Any unreadable, expired, unavailable or unknown source
// fails closed with 41314.
func (s *Service) verifyTurnEvidenceChain(ctx context.Context, tenantID, actorID, kind, targetID string, ev *model.DataScopeTurnEvidence) error {
	if ev == nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence is missing")
	}
	legacy := ev.AssistantID == "" && ev.TargetKind == "" && (ev.ACLSummaryJSON == "" || ev.ACLSummaryJSON == "{}") &&
		(ev.SourcesJSON == "" || ev.SourcesJSON == "[]") && (ev.EvidenceMode == "" || ev.EvidenceMode == TurnEvidenceModePassthrough)
	if ev.EvidenceDigest == "" {
		if !legacy {
			return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence has no verifiable source chain")
		}
	} else if ev.EvidenceDigest != turnEvidenceDigest(tenantID, ev.ConversationID, ev.TurnID, ev.ActorID, ev) {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence digest does not match its content")
	}
	mode := ev.EvidenceMode
	if mode == "" {
		mode = TurnEvidenceModePassthrough
	}
	if mode != TurnEvidenceModePassthrough && mode != TurnEvidenceModeNativeSearch {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence mode is unknown")
	}
	completeness := ev.AttributionCompleteness
	if completeness == "" {
		completeness = TurnEvidenceUnknown
	}
	if completeness != TurnEvidenceComplete && completeness != TurnEvidencePartial && completeness != TurnEvidenceUnknown {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence attribution completeness is unknown")
	}
	if ev.TargetKind != "" && ev.TargetKind != kind {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence target kind changed")
	}
	if ev.AssistantID != "" && ev.AssistantID != targetID {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence assistant changed")
	}
	if ev.RelationValidUntil != nil && !ev.RelationValidUntil.After(time.Now().UTC()) {
		return httperr.New(409, httperr.CodeDataScopeGrantExpired, "assistant relation evidence expired")
	}
	if legacy {
		return nil
	}
	if mode == TurnEvidenceModePassthrough && ev.AssistantID == "" {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "passthrough evidence lacks assistant attribution")
	}
	var datasetIDs []string
	if err := json.Unmarshal([]byte(ev.DatasetIDsJSON), &datasetIDs); err != nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence snapshot is unreadable")
	}
	datasetSet := make(map[string]bool, len(datasetIDs))
	for _, datasetID := range datasetIDs {
		datasetSet[datasetID] = true
	}
	var sources []DataScopeTurnEvidenceSource
	if strings.TrimSpace(ev.SourcesJSON) != "" {
		if err := json.Unmarshal([]byte(ev.SourcesJSON), &sources); err != nil {
			return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence sources are unreadable")
		}
	}
	if mode == TurnEvidenceModeNativeSearch {
		if completeness != TurnEvidenceComplete {
			return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "native retrieval evidence attribution is not complete")
		}
		for _, src := range sources {
			if src.Kind == TurnEvidenceSourceRetrieval && (src.DatasetID == "" || src.DocumentID == "" || src.ChunkID == "") {
				return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "native retrieval source lacks document-level attribution")
			}
		}
	}
	// Re-read ACL policy and projections now. This is an independent proof from
	// retrieval's fail-open/degraded path: errors here deny.
	currentACL, err := s.buildTurnEvidenceACLSummary(ctx, tenantID, datasetIDs, sources)
	if err != nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence ACL summary cannot be re-read")
	}
	rawCurrentACL, _ := json.Marshal(currentACL)
	var recordedACL turnACLSummary
	if err := json.Unmarshal([]byte(ev.ACLSummaryJSON), &recordedACL); err != nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence ACL summary is unreadable")
	}
	rawRecordedACL, _ := json.Marshal(canonicalTurnACLSummary(recordedACL))
	if string(rawCurrentACL) != string(rawRecordedACL) {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence ACL summary changed since the recorded turn")
	}
	// DS-30 passthrough: per-document attribution inside the engine is
	// unobservable, so the complete dataset snapshot and current eligibility are
	// re-proven instead of trusting an unknown attribution as complete.
	if mode == TurnEvidenceModePassthrough && ev.AssistantID != "" {
		links, linkErr := s.Store.ListAllDatasetLinks(ctx, repository.DatasetFilter{TenantID: tenantID})
		if linkErr != nil {
			return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "passthrough dataset relation cannot be re-read")
		}
		byEngine := map[string]string{}
		for _, link := range links {
			byEngine[link.RAGFlowDatasetID] = link.ID
		}
		for _, datasetID := range datasetIDs {
			linkID := byEngine[datasetID]
			if linkID == "" {
				return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "passthrough dataset is not registered in the tenant")
			}
			if _, err := s.DataScope().RequirePassthroughEligible(ctx, tenantID, linkID, ev.AssistantID); err != nil {
				return err
			}
		}
	}
	// Re-verify every evidence source against current state.
	for _, src := range sources {
		switch src.Kind {
		case TurnEvidenceSourceRetrieval:
			if src.DatasetID != "" && !datasetSet[src.DatasetID] {
				return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "retrieval evidence dataset is not part of the recorded assistant relation")
			}
			if err := s.verifyTurnRetrievalSource(ctx, tenantID, actorID, src); err != nil {
				return err
			}
		case TurnEvidenceSourceMemory:
			if err := s.verifyTurnMemorySource(ctx, tenantID, actorID, kind, targetID, src); err != nil {
				return err
			}
		case TurnEvidenceSourceAttachment:
			if err := s.verifyTurnAttachmentSource(ctx, tenantID, actorID, kind, targetID, ev.ConversationID, src); err != nil {
				return err
			}
		case TurnEvidenceSourceReport:
			if err := s.verifyTurnReportSource(ctx, tenantID, actorID, src); err != nil {
				return err
			}
		default:
			return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence source kind is unknown")
		}
	}
	return nil
}

func (s *Service) verifyTurnRetrievalSource(ctx context.Context, tenantID, actorID string, src DataScopeTurnEvidenceSource) error {
	if src.DatasetID == "" || src.DocumentID == "" {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "retrieval evidence source lacks dataset or document attribution")
	}
	links, err := s.Store.ListAllDatasetLinks(ctx, repository.DatasetFilter{TenantID: tenantID})
	if err != nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "retrieval evidence dataset relation cannot be re-read")
	}
	linkID := ""
	for _, link := range links {
		if link.RAGFlowDatasetID == src.DatasetID {
			linkID = link.ID
			break
		}
	}
	if linkID == "" {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "evidence dataset is not registered in the tenant")
	}
	if err := s.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{linkID}); err != nil {
		return err
	}
	allowedLinks, err := s.FilterBlockedRetrievalDatasets(ctx, tenantID, []string{linkID})
	if err != nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "retrieval evidence lifecycle state cannot be read")
	}
	if len(allowedLinks) == 0 {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "retrieval evidence dataset is blocked by a lifecycle control")
	}
	activeScope, err := s.loadKnowledgeActiveVersionScope(ctx, tenantID, linkID, actorID)
	if err != nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "retrieval evidence active version state cannot be read")
	}
	if activeScope == nil || !activeScope.keeps(src.DocumentID) {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "retrieval evidence document is no longer active")
	}
	scope := activeScope.acl
	if scope == nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "retrieval evidence ACL scope is missing")
	}
	decision := scope.allows(src.DocumentID)
	if !decision.Allow {
		reason := decision.Reason
		if reason == "" {
			reason = "acl_denied"
		}
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "retrieval evidence is no longer readable: "+reason)
	}
	return nil
}

func (s *Service) verifyTurnMemorySource(ctx context.Context, tenantID, actorID, kind, targetID string, src DataScopeTurnEvidenceSource) error {
	if src.MemoryID == "" || src.PolicyID == "" {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "memory evidence source lacks policy or memory attribution")
	}
	policy, err := s.Store.GetMemoryPolicy(ctx, tenantID, src.PolicyID)
	if err != nil {
		return err
	}
	if policy == nil || policy.State != model.MemoryPolicyActive || policy.RagflowMemoryID != src.MemoryID ||
		policy.ConsentVersion <= 0 || policy.ConsentVersion != src.ConsentVersion {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "memory evidence policy is no longer active or changed")
	}
	if src.PolicyGeneration > 0 && policy.PolicyGeneration != src.PolicyGeneration {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "memory evidence policy generation changed")
	}
	if src.AssistantID != "" && src.AssistantID != targetID {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "memory evidence assistant changed")
	}
	if src.ForgetAt != "" {
		if parsed, ok := parseMemoryForgetAt(src.ForgetAt); ok && !parsed.After(time.Now().UTC()) {
			return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "memory evidence is forgotten or expired")
		}
	}
	active, mismatch := s.conversationPolicyForPreModel(ctx, tenantID, actorID, targetID, src.MemoryID)
	if mismatch != "" || active == nil || active.ID != policy.ID || active.PolicyGeneration != policy.PolicyGeneration {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "memory evidence is no longer permitted by the current pre-model policy")
	}
	_ = kind
	return nil
}

func parseMemoryForgetAt(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC(), true
		}
	}
	if parsed, err := time.Parse(time.RFC3339, value+"Z"); err == nil {
		return parsed.UTC(), true
	}
	return time.Time{}, false
}

func (s *Service) verifyTurnAttachmentSource(ctx context.Context, tenantID, actorID, kind, targetID, sessionID string, src DataScopeTurnEvidenceSource) error {
	deny := func(message string) error {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, message)
	}
	sessionID = strings.TrimSpace(sessionID)
	if src.FileID == "" || src.TicketDigest == "" {
		return deny("attachment evidence source lacks verified ticket attribution")
	}
	if src.CreatedBy != "" && src.CreatedBy != actorID {
		return deny("attachment evidence owner changed")
	}
	if src.AssistantID != "" && src.AssistantID != targetID {
		return deny("attachment evidence assistant changed")
	}
	if sessionID == "" || (strings.TrimSpace(src.SessionID) != "" && strings.TrimSpace(src.SessionID) != sessionID) {
		return deny("attachment evidence session changed")
	}
	if src.ExpiresAt == nil {
		return deny("attachment evidence ticket is expired")
	}
	if src.Status != "" && src.Status != "consumed" && src.Status != "attached" {
		return deny("attachment evidence is not in a usable state")
	}
	purpose := ""
	switch kind {
	case "chat":
		purpose = model.AttachmentPurposeChat
	case "agent":
		purpose = model.AttachmentPurposeAgent
	default:
		return deny("attachment evidence target cannot be verified")
	}
	if err := s.enforceAttachmentSensitivityCeiling(ctx, tenantID, purpose, targetID); err != nil {
		return err
	}
	now := time.Now().UTC()
	ticket, err := s.Store.GetAttachmentTicketByFile(ctx, tenantID, purpose, src.FileID)
	if err != nil || ticket == nil {
		return deny("attachment evidence ticket cannot be re-read")
	}
	if ticket.TenantID != tenantID || ticket.ActorID != actorID || ticket.AppID != targetID || ticket.Purpose != purpose {
		return deny("attachment evidence ticket binding changed")
	}
	if ticket.State != model.AttachmentTicketStateConsumed {
		return deny("attachment evidence ticket was not consumed")
	}
	if ticket.CleanupState == model.AttachmentCleanupDone {
		return deny("attachment evidence ticket has been cleaned up")
	}
	if !ticket.ExpiresAt.After(now) || ticket.ExpiresAt.Unix() != src.ExpiresAt.UTC().Unix() {
		return deny("attachment evidence ticket is expired")
	}
	var fileMeta map[string]interface{}
	_ = json.Unmarshal([]byte(ticket.FileMetaJSON), &fileMeta)
	if metaSession, _ := fileMeta["session_id"].(string); strings.TrimSpace(metaSession) != "" && strings.TrimSpace(metaSession) != sessionID {
		return deny("attachment evidence session changed")
	}
	if ticket.ConsumeRequestID == "" {
		return deny("attachment evidence has no consume request attribution")
	}
	consume, err := s.Store.GetAttachmentConsumeRequest(ctx, ticket.ConsumeRequestID)
	if err != nil || consume == nil {
		return deny("attachment evidence consume request cannot be re-read")
	}
	if consume.TenantID != tenantID || consume.ActorID != actorID || consume.Purpose != purpose ||
		consume.AppID != targetID || strings.TrimSpace(consume.RequestedSessionID) != sessionID {
		return deny("attachment evidence consume request binding changed")
	}
	if consume.State != model.AttachmentConsumeStateSucceeded {
		return deny("attachment evidence consume request is not succeeded")
	}
	if consume.ResultExpiresAt == nil || !consume.ResultExpiresAt.After(now) {
		return deny("attachment evidence retention has expired")
	}
	if consume.ResultRef == "" {
		return deny("attachment evidence result snapshot is missing")
	}
	snapshot, err := s.Store.GetAttachmentResultSnapshot(ctx, consume.ResultRef)
	if err != nil || snapshot == nil {
		return deny("attachment evidence result snapshot cannot be re-read")
	}
	if snapshot.TenantID != tenantID || snapshot.ActorID != actorID || snapshot.Purpose != purpose ||
		snapshot.AppID != targetID || strings.TrimSpace(snapshot.SessionID) != sessionID || snapshot.ConsumeID != consume.ConsumeID {
		return deny("attachment evidence result snapshot binding changed")
	}
	if !snapshot.ExpiresAt.After(now) {
		return deny("attachment evidence retention has expired")
	}
	var snapshotSources []DataScopeTurnEvidenceSource
	if err := json.Unmarshal([]byte(snapshot.EvidenceSourcesJS), &snapshotSources); err != nil {
		return deny("attachment evidence result snapshot is unreadable")
	}
	digestMatched := false
	for _, recorded := range snapshotSources {
		if recorded.Kind == TurnEvidenceSourceAttachment && recorded.FileID == src.FileID && recorded.TicketDigest == src.TicketDigest {
			digestMatched = true
			break
		}
	}
	if !digestMatched {
		return deny("attachment evidence ticket digest is not bound to the consumed result")
	}
	return nil
}

func (s *Service) verifyTurnReportSource(ctx context.Context, tenantID, actorID string, src DataScopeTurnEvidenceSource) error {
	if src.ReportID == "" {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "report evidence source lacks report attribution")
	}
	_, err := s.BuildReportFollowUpContext(ctx, actorID, tenantID, ReportFollowUpRef{
		ReportID: src.ReportID, Revision: src.Revision, SectionKey: src.SectionKey,
	})
	if err != nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "report evidence is no longer readable")
	}
	return nil
}

// buildPreModelMemorySources turns returned memory messages into evidence
// sources tied to the active policy snapshot.
func (s *Service) buildPreModelMemorySources(ctx context.Context, tenantID, actorID, assistantID string, decision *model.ContextDecision, messages []ragflow.MemoryMessage) ([]DataScopeTurnEvidenceSource, error) {
	if decision == nil || len(messages) == 0 {
		return nil, nil
	}
	policy, err := s.Store.GetMemoryPolicy(ctx, tenantID, decision.MemoryPolicyID)
	if err != nil {
		return nil, httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "pre-model memory evidence policy cannot be read")
	}
	if policy == nil {
		return nil, httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "pre-model memory evidence policy is missing")
	}
	sources := make([]DataScopeTurnEvidenceSource, 0, len(messages))
	for _, message := range messages {
		if strings.TrimSpace(message.MemoryID) == "" {
			return nil, httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "pre-model memory evidence lacks memory attribution")
		}
		sources = append(sources, DataScopeTurnEvidenceSource{
			Kind: TurnEvidenceSourceMemory, MemoryID: message.MemoryID, MessageID: message.MessageID,
			PolicyID: policy.ID, PolicyGeneration: policy.PolicyGeneration, ConsentVersion: policy.ConsentVersion,
			ForgetAt: message.ForgetAt, AssistantID: assistantID, SessionID: decision.SessionID,
			Status: "attached",
		})
	}
	_ = actorID
	return sources, nil
}

func (s *Service) reportFollowUpEvidenceSource(followUp *reportFollowUpContext) *DataScopeTurnEvidenceSource {
	if followUp == nil {
		return nil
	}
	return &DataScopeTurnEvidenceSource{
		Kind: TurnEvidenceSourceReport, ReportID: followUp.Ref.ReportID,
		Revision: followUp.Revision, SectionKey: followUp.Ref.SectionKey, Status: "attached",
	}
}

func deriveAttributionCompleteness(mode string, sources []DataScopeTurnEvidenceSource) string {
	if mode == TurnEvidenceModePassthrough {
		// Engine-internal retrieval cannot expose per-document attribution. Never
		// default this to complete.
		return TurnEvidenceUnknown
	}
	if len(sources) == 0 {
		return TurnEvidenceComplete
	}
	for _, src := range sources {
		if src.Kind == TurnEvidenceSourceRetrieval {
			if src.DatasetID == "" || src.DocumentID == "" || src.ChunkID == "" {
				return TurnEvidencePartial
			}
		}
	}
	return TurnEvidenceComplete
}

func turnEvidenceCanonicalLess(left, right DataScopeTurnEvidenceSource) bool {
	l, _ := json.Marshal(left)
	r, _ := json.Marshal(right)
	return string(l) < string(r)
}
