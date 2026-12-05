package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// doc/374: the citation-order survey behind doc/306 §8.7's first question.
//
// The fixture writes rows directly because the question is about what a reader can conclude
// from rows that already exist — how they got there (the recordCitationReferences path) is
// covered by its own tests.

type citationImpactFixture struct {
	svc       *Service
	ctx       context.Context
	tenant    *model.Tenant
	dataset   *DatasetSummary
	logical   *model.LogicalDocument
	revisions []*model.DocumentVersion
}

func (f *citationImpactFixture) cite(t *testing.T, revision *model.DocumentVersion, chatID, sessionID string, at time.Time, revisionColumn int64) {
	t.Helper()
	reference := &model.CitationReference{
		ID: id.New(), TenantID: f.tenant.ID, ChatID: chatID, SessionID: sessionID,
		RequestID: id.New(), DatasetID: f.dataset.ID, DocumentID: revision.RAGFlowDocumentID,
		ChunkID: id.New(), Revision: revisionColumn, RetrievedAt: at, CreatedAt: at,
	}
	if err := f.svc.Store.CreateCitationReference(f.ctx, reference); err != nil {
		t.Fatalf("create citation: %v", err)
	}
}

// newCitationImpactFixture builds one logical document with three revisions: v1 archived,
// v2 superseded, v3 active (the publish pointer). The statuses are written directly — the
// survey reads them, it does not create them.
func newCitationImpactFixture(t *testing.T, name string) *citationImpactFixture {
	t.Helper()
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	logical := &model.LogicalDocument{
		ID: id.New(), TenantID: tenant.ID, DatasetID: dataset.ID,
		Name: name, CreatedBy: "admin", CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateLogicalDocument(ctx, logical); err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	fixture := &citationImpactFixture{svc: svc, ctx: ctx, tenant: tenant, dataset: dataset, logical: logical}
	for index, status := range []string{
		model.DocumentVersionArchived, model.DocumentVersionSuperseded, model.DocumentVersionActive,
	} {
		revision := &model.DocumentVersion{
			ID: id.New(), TenantID: tenant.ID, LogicalDocumentID: logical.ID,
			RAGFlowDocumentID: fmt.Sprintf("engine-doc-%d", index+1),
			Version:           int64(index + 1),
			Status:            status,
			ContentHash:       fmt.Sprintf("hash-%d", index+1),
			CreatedBy:         "admin", CreatedAt: now, UpdatedAt: now,
		}
		if err := svc.Store.CreateDocumentVersion(ctx, revision); err != nil {
			t.Fatalf("create revision %d: %v", index+1, err)
		}
		fixture.revisions = append(fixture.revisions, revision)
	}
	return fixture
}

func revisionLine(t *testing.T, impact *model.CitationImpact, version int64) model.RevisionCitationImpact {
	t.Helper()
	for _, line := range impact.Revisions {
		if line.Version == version {
			return line
		}
	}
	t.Fatalf("revision %d is missing from the survey: %+v", version, impact.Revisions)
	return model.RevisionCitationImpact{}
}

func TestCitationImpactSplitsCitationsIntoOnlineAndOfflineRevisions(t *testing.T) {
	fixture := newCitationImpactFixture(t, "policy.md")
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	// v1 (archived): one citation, from a chat that is gone.
	fixture.cite(t, fixture.revisions[0], "chat-retired", "session-a", base, 1)
	// v2 (superseded): two citations, one session, 10 minutes later.
	fixture.cite(t, fixture.revisions[1], "chat-live", "session-b", base.Add(10*time.Minute), 2)
	fixture.cite(t, fixture.revisions[1], "chat-live", "session-b", base.Add(11*time.Minute), 2)
	// v3 (active): one citation.
	fixture.cite(t, fixture.revisions[2], "chat-live", "session-c", base.Add(20*time.Minute), 3)

	impact, err := fixture.svc.InspectLogicalDocumentCitationImpact(fixture.ctx, fixture.tenant.ID, fixture.logical.ID)
	if err != nil {
		t.Fatalf("inspect citation impact: %v", err)
	}
	if impact.Status != model.CitationImpactComputed {
		t.Fatalf("status = %q, want %q (reason %q)", impact.Status, model.CitationImpactComputed, impact.Reason)
	}
	// Totals: four citation rows, two chats, three sessions. The sum of the revision lines
	// has to equal the citation total — that is the line the panel prints.
	if impact.Totals.Citations != 4 || impact.Totals.Chats != 2 || impact.Totals.Sessions != 3 {
		t.Fatalf("totals = %+v, want 4 citations / 2 chats / 3 sessions", impact.Totals)
	}
	var summed int64
	for _, line := range impact.Revisions {
		summed += line.Citations
	}
	if summed != impact.Totals.Citations {
		t.Fatalf("revision lines sum to %d, totals say %d", summed, impact.Totals.Citations)
	}
	// The finding: three of the four citations quote a revision that is not online now.
	if impact.Offline.Citations != 3 || impact.Offline.Revisions != 2 {
		t.Fatalf("offline = %+v, want 3 citations across 2 revisions", impact.Offline)
	}
	// Exactly one revision is marked online, and it is the pointer's, not the newest by number.
	online := 0
	for _, line := range impact.Revisions {
		if line.IsActive {
			online++
			if line.Version != 3 {
				t.Fatalf("active revision = %d, want 3", line.Version)
			}
		}
	}
	if online != 1 {
		t.Fatalf("%d revisions marked active, want exactly 1", online)
	}
	// Per-revision detail keeps citations and sessions apart: two citations in one session.
	if line := revisionLine(t, impact, 2); line.Citations != 2 || line.Sessions != 1 || line.Chats != 1 {
		t.Fatalf("revision 2 = %+v, want 2 citations / 1 chat / 1 session", line)
	}
	if line := revisionLine(t, impact, 3); line.LastCitedAt == nil || !line.LastCitedAt.Equal(base.Add(20*time.Minute)) {
		t.Fatalf("revision 3 last cited at = %v, want %v", line.LastCitedAt, base.Add(20*time.Minute))
	}
	// "Who": newest citation count first, and the missing shadow prints as an id, not a name.
	if len(impact.Chats) != 2 {
		t.Fatalf("chats = %+v, want 2 rows", impact.Chats)
	}
	if impact.Chats[0].ChatID != "chat-live" || impact.Chats[0].Citations != 3 {
		t.Fatalf("first chat = %+v, want chat-live with 3 citations", impact.Chats[0])
	}
	if impact.ChatsTruncated {
		t.Fatalf("two chats must not report truncation")
	}
}

// The `revision` column of a citation is written by a different reader and is 0 whenever
// the ledger row was missing. Grouping by it would file a real citation under "revision 0";
// the survey must align on the engine document id the citation carried.
func TestCitationImpactAlignsOnTheEngineDocumentNotTheRevisionColumn(t *testing.T) {
	fixture := newCitationImpactFixture(t, "policy.md")
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	// The citation says "revision 99" and points at v2's engine document.
	fixture.cite(t, fixture.revisions[1], "chat-live", "session-a", at, 99)

	impact, err := fixture.svc.InspectLogicalDocumentCitationImpact(fixture.ctx, fixture.tenant.ID, fixture.logical.ID)
	if err != nil {
		t.Fatalf("inspect citation impact: %v", err)
	}
	if line := revisionLine(t, impact, 2); line.Citations != 1 {
		t.Fatalf("revision 2 = %+v, want the citation that claims revision 99", line)
	}
	for _, line := range impact.Revisions {
		if line.Version != 2 && line.Citations != 0 {
			t.Fatalf("revision %d got %d citations, want 0", line.Version, line.Citations)
		}
	}
	if impact.Totals.Citations != 1 {
		t.Fatalf("totals = %+v, want 1 citation", impact.Totals)
	}
}

// A citation recorded outside a session has an empty session id. Counting that empty string
// as a session invents a session that does not exist.
func TestCitationImpactDoesNotCountAnEmptySessionAsASession(t *testing.T) {
	fixture := newCitationImpactFixture(t, "policy.md")
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	fixture.cite(t, fixture.revisions[2], "chat-live", "", at, 3)
	fixture.cite(t, fixture.revisions[2], "chat-live", "", at.Add(time.Minute), 3)

	impact, err := fixture.svc.InspectLogicalDocumentCitationImpact(fixture.ctx, fixture.tenant.ID, fixture.logical.ID)
	if err != nil {
		t.Fatalf("inspect citation impact: %v", err)
	}
	if impact.Totals.Sessions != 0 {
		t.Fatalf("sessions = %d, want 0: two session-less citations are not one session", impact.Totals.Sessions)
	}
	if impact.Totals.Citations != 2 || impact.Totals.Chats != 1 {
		t.Fatalf("totals = %+v, want 2 citations / 1 chat", impact.Totals)
	}
}

// "We asked and nothing cited it" and "we could not survey it" must not look the same: the
// first is `computed` with zeros, the second is `unavailable` with a reason.
func TestCitationImpactSaysZeroWhenNothingCitedTheDocument(t *testing.T) {
	fixture := newCitationImpactFixture(t, "policy.md")

	impact, err := fixture.svc.InspectLogicalDocumentCitationImpact(fixture.ctx, fixture.tenant.ID, fixture.logical.ID)
	if err != nil {
		t.Fatalf("inspect citation impact: %v", err)
	}
	if impact.Status != model.CitationImpactComputed || impact.Reason != "" {
		t.Fatalf("status = %q / %q, want computed without a reason", impact.Status, impact.Reason)
	}
	if impact.Totals.Citations != 0 || impact.Offline.Citations != 0 || impact.Offline.Revisions != 0 {
		t.Fatalf("impact = %+v, want zeros", impact)
	}
	// Every revision is still listed: "this revision was surveyed and nothing cited it" is
	// not the same fact as "this revision is missing from the answer".
	if len(impact.Revisions) != 3 {
		t.Fatalf("%d revisions listed, want 3", len(impact.Revisions))
	}
}

// A survey that cannot cover the whole revision history must refuse instead of reporting
// half of it as the whole: the numbers would look like answers and be unauditable.
func TestCitationImpactRefusesToSurveyHalfTheHistory(t *testing.T) {
	fixture := newCitationImpactFixture(t, "policy.md")
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	for index := 0; index < citationImpactRevisionPage; index++ {
		revision := &model.DocumentVersion{
			ID: id.New(), TenantID: fixture.tenant.ID, LogicalDocumentID: fixture.logical.ID,
			RAGFlowDocumentID: fmt.Sprintf("extra-doc-%d", index),
			Version:           int64(10 + index),
			Status:            model.DocumentVersionArchived,
			ContentHash:       fmt.Sprintf("extra-hash-%d", index),
			CreatedBy:         "admin", CreatedAt: now, UpdatedAt: now,
		}
		if err := fixture.svc.Store.CreateDocumentVersion(fixture.ctx, revision); err != nil {
			t.Fatalf("create extra revision %d: %v", index, err)
		}
	}

	impact, err := fixture.svc.InspectLogicalDocumentCitationImpact(fixture.ctx, fixture.tenant.ID, fixture.logical.ID)
	if err != nil {
		t.Fatalf("inspect citation impact: %v", err)
	}
	if impact.Status != model.CitationImpactUnavailable {
		t.Fatalf("status = %q, want %q", impact.Status, model.CitationImpactUnavailable)
	}
	if impact.Reason != model.CitationImpactReasonRevisionHistoryTooLong {
		t.Fatalf("reason = %q, want %q", impact.Reason, model.CitationImpactReasonRevisionHistoryTooLong)
	}
	if impact.Totals.Citations != 0 || len(impact.Revisions) != 0 || len(impact.Chats) != 0 {
		t.Fatalf("a refused survey must carry no numbers: %+v", impact)
	}
}

// Evidence is tenant-scoped. A logical document in tenant A must not count citations that
// tenant B recorded against a same-named engine document.
func TestCitationImpactDoesNotCountAnotherTenantsCitations(t *testing.T) {
	fixture := newCitationImpactFixture(t, "policy.md")
	other, err := fixture.svc.CreateTenant(fixture.ctx, "other-tenant")
	if err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	foreign := &model.CitationReference{
		ID: id.New(), TenantID: other.ID, ChatID: "chat-other", SessionID: "session-other",
		RequestID: id.New(), DatasetID: fixture.dataset.ID,
		DocumentID: fixture.revisions[2].RAGFlowDocumentID, ChunkID: id.New(),
		RetrievedAt: at, CreatedAt: at,
	}
	if err := fixture.svc.Store.CreateCitationReference(fixture.ctx, foreign); err != nil {
		t.Fatalf("create foreign citation: %v", err)
	}

	impact, err := fixture.svc.InspectLogicalDocumentCitationImpact(fixture.ctx, fixture.tenant.ID, fixture.logical.ID)
	if err != nil {
		t.Fatalf("inspect citation impact: %v", err)
	}
	if impact.Totals.Citations != 0 {
		t.Fatalf("totals = %+v, want 0: another tenant's citation is not evidence here", impact.Totals)
	}
	if len(impact.Chats) != 0 {
		t.Fatalf("chats = %+v, want none", impact.Chats)
	}
}

// The chat list is bounded, and the bound must be visible: a full page of 20 is not
// evidence of "exactly 20", so the answer asks for one row more than it shows.
func TestCitationImpactSaysWhenTheChatListIsTruncated(t *testing.T) {
	fixture := newCitationImpactFixture(t, "policy.md")
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	for index := 0; index < citationImpactChatLimit+1; index++ {
		chatID := fmt.Sprintf("chat-%02d", index)
		shadow := &model.ChatShadow{
			ID: chatID, TenantID: fixture.tenant.ID, Name: chatID,
			Status: "active", CreatedAt: at, UpdatedAt: at,
		}
		if err := fixture.svc.Store.UpsertChatShadow(fixture.ctx, shadow); err != nil {
			t.Fatalf("create chat shadow %s: %v", chatID, err)
		}
		fixture.cite(t, fixture.revisions[2], chatID, "session-"+chatID, at.Add(time.Duration(index)*time.Minute), 3)
	}

	impact, err := fixture.svc.InspectLogicalDocumentCitationImpact(fixture.ctx, fixture.tenant.ID, fixture.logical.ID)
	if err != nil {
		t.Fatalf("inspect citation impact: %v", err)
	}
	if !impact.ChatsTruncated {
		t.Fatalf("chats_truncated = false with %d chats, want true", citationImpactChatLimit+1)
	}
	if len(impact.Chats) != citationImpactChatLimit {
		t.Fatalf("%d chat rows, want %d", len(impact.Chats), citationImpactChatLimit)
	}
	// The totals are complete even though the list is not: a truncated list must never make
	// a count wrong.
	if impact.Totals.Citations != int64(citationImpactChatLimit+1) || impact.Totals.Chats != int64(citationImpactChatLimit+1) {
		t.Fatalf("totals = %+v, want %d citations and chats", impact.Totals, citationImpactChatLimit+1)
	}
	// Names come from the shadow: the list is readable, not a column of opaque ids.
	if impact.Chats[0].Name == "" {
		t.Fatalf("chat %+v has no name although its shadow exists", impact.Chats[0])
	}
}

func TestCitationImpactRejectsAnUnknownLogicalDocument(t *testing.T) {
	fixture := newCitationImpactFixture(t, "policy.md")
	if _, err := fixture.svc.InspectLogicalDocumentCitationImpact(fixture.ctx, fixture.tenant.ID, "does-not-exist"); err == nil {
		t.Fatalf("an unknown logical document must not be answered with an empty survey")
	}
}
