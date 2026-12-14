package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// noPolicy is the view a workspace with nothing saved resolves to.
func (f *freshnessFixture) noPolicy() FreshnessPolicyView {
	return FreshnessPolicyView{Source: freshnessPolicySourceUnconfigured, Basis: freshnessPolicyUnconfiguredBasis}
}

func (f *freshnessFixture) savePolicy(t *testing.T, in FreshnessPolicyInput) FreshnessPolicyView {
	t.Helper()
	view, err := f.svc.SaveDatasetFreshnessPolicy(f.ctx, f.tenant.ID, f.dataset.ID, in, "admin")
	if err != nil {
		t.Fatalf("save dataset policy: %v", err)
	}
	return view
}

// The precedence rule has to be field-by-field: a dataset that only tightens the
// publish deadline must not silently drop the workspace's sync promise.
func TestFreshnessPolicyResolvesTheOverrideOverTheDefaultFieldByField(t *testing.T) {
	tenant := &model.FreshnessPolicy{
		ScopeType: model.FreshnessScopeTenant, TenantID: "t",
		SyncSLAMinutes: intPtr(60), CheckIntervalMinutes: intPtr(15),
		UpdatedBy: "tenant-admin", UpdatedAt: time.Unix(1000, 0).UTC(),
	}
	dataset := &model.FreshnessPolicy{
		ScopeType: model.FreshnessScopeDataset, TenantID: "t", ScopeID: "ds",
		PublishSLAMinutes: intPtr(240),
		UpdatedBy:         "dataset-owner", UpdatedAt: time.Unix(2000, 0).UTC(),
	}
	view := resolveFreshnessPolicyView(tenant, dataset)
	if !view.Configured || view.Source != model.FreshnessScopeDataset {
		t.Fatalf("view = %+v, want configured from the dataset scope", view)
	}
	if freshnessIntValue(view.SyncSLAMinutes) != 60 || freshnessIntValue(view.CheckIntervalMinutes) != 15 {
		t.Fatalf("blank override fields must inherit the default: %+v", view)
	}
	if freshnessIntValue(view.PublishSLAMinutes) != 240 {
		t.Fatalf("the override's own field must win: %+v", view)
	}
	if view.UpdatedBy != "dataset-owner" {
		t.Fatalf("the view must name the scope that answered, got %q", view.UpdatedBy)
	}

	// Control: with no override, the same defaults report as the tenant's.
	inherited := resolveFreshnessPolicyView(tenant, nil)
	if inherited.Source != model.FreshnessScopeTenant || freshnessIntValue(inherited.SyncSLAMinutes) != 60 {
		t.Fatalf("inherited view = %+v, want the tenant default", inherited)
	}

	// Control: nothing anywhere is `unconfigured`, not `configured` with four nils.
	empty := resolveFreshnessPolicyView(nil, nil)
	if empty.Configured || empty.Source != freshnessPolicySourceUnconfigured {
		t.Fatalf("empty view = %+v, want unconfigured", empty)
	}
	if empty.SyncSLAMinutes != nil || empty.PublishSLAMinutes != nil ||
		empty.CheckIntervalMinutes != nil || empty.ContentReviewDays != nil {
		t.Fatalf("an unconfigured view must not carry a threshold: %+v", empty)
	}
}

// A workspace with no policy must measure nothing. The failure this guards against
// is the friendly one: showing `within` because zero rows are overdue.
func TestUnconfiguredPolicyMeasuresNothing(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-policy-none")
	f.addSource(t, "a-one", model.IncrementalStateActive, "fp", true)

	freshness, err := f.svc.GetDatasetFreshness(f.ctx, f.tenant.ID, f.dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if freshness.Policy.Configured {
		t.Fatalf("policy = %+v, want unconfigured", freshness.Policy)
	}
	if freshness.Summary.SLA.SyncHealth.Measured != 0 || freshness.Summary.SLA.Publication.Measured != 0 ||
		freshness.Summary.SLA.Validity.Measured != 0 {
		t.Fatalf("measured = %+v, want zero on every dimension", freshness.Summary.SLA)
	}
	for _, item := range freshness.NeedsAttention {
		if item.SyncSLADueAt != nil || item.PublishSLADueAt != nil {
			t.Fatalf("an unconfigured policy must not produce a due time: %+v", item)
		}
	}
	items, _, err := f.svc.ListDatasetFreshnessSources(f.ctx, f.tenant.ID, f.dataset.ID, FreshnessSourceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	if items[0].SyncHealth.SLA == nil || items[0].SyncHealth.SLA.State != model.SLAUnmeasured {
		t.Fatalf("sync sla = %+v, want unmeasured", items[0].SyncHealth.SLA)
	}
	if items[0].Validity.SLA == nil || items[0].Validity.SLA.State != model.SLAUnmeasured {
		t.Fatalf("validity sla = %+v, want unmeasured (no review date is saved)", items[0].Validity.SLA)
	}
}

// addSourcePublishedAt writes one healthy source whose revision reached a reader at
// `published` — the anchor the review clock is measured from.
func (f *freshnessFixture) addSourcePublishedAt(t *testing.T, key string, published time.Time) {
	t.Helper()
	document, err := f.svc.CreateLogicalDocument(f.ctx, f.tenant.ID, "admin", LogicalDocumentInput{
		DatasetID: f.dataset.ID, Name: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	observed := f.now.Add(-2 * time.Hour)
	if err := f.svc.Store.CreateDocumentVersion(f.ctx, &model.DocumentVersion{
		ID: "ver-" + key, TenantID: f.tenant.ID, LogicalDocumentID: document.ID,
		RAGFlowDocumentID: "ragflow-" + key, Version: 1, Status: model.DocumentVersionActive,
		EffectiveFrom: published, ContentHash: "fp",
		CreatedBy: "admin", CreatedAt: published, UpdatedAt: published,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Store.CreateIncrementalLedger(f.ctx, &model.IncrementalLedger{
		ID: "ledger-" + key, TenantID: f.tenant.ID, DatasetID: f.dataset.ID, SourceKey: key,
		Revision: 1, Name: key, ContentSHA256: "fp", ParserPolicyHash: "policy",
		EmbeddingRef: "embedding", RAGFlowDocumentID: "ragflow-" + key,
		State: model.IncrementalStateActive, LastSeenAt: &observed,
		CreatedAt: f.now.Add(-3 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
}

// The deadline is measured from the observation, and only the clock past it turns
// the reading red.
func TestSyncSLACountsOverdueOnlyPastTheDeadline(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-policy-sync")
	f.addSource(t, "a-one", model.IncrementalStateActive, "fp", true)
	// Sync Health is a dataset-level verdict built from its connectors, so a
	// promise about it is only measurable once one is healthy.
	lastRun := f.now.Add(-10 * time.Minute)
	if err := f.svc.Store.CreateConnector(f.ctx, &model.Connector{
		ID: "connector-sync-sla", TenantID: f.tenant.ID, Name: "kb", Provider: "local_folder",
		AdapterKind: "native", TargetDatasetID: f.dataset.ID, SourceOwnershipKey: "own-sync-sla",
		SpecJSON: "{}", ScheduleKind: "interval", ScheduleValue: 60, Enabled: true,
		Status: "active", LastRunAt: &lastRun, LastRunStatus: "succeeded",
	}); err != nil {
		t.Fatal(err)
	}

	// The fixture's last observation is two hours old; a 60-minute promise is broken.
	view := f.savePolicy(t, FreshnessPolicyInput{SyncSLAMinutes: intPtr(60)})
	if view.Source != model.FreshnessScopeDataset || freshnessIntValue(view.SyncSLAMinutes) != 60 {
		t.Fatalf("view = %+v, want the dataset's own 60-minute promise", view)
	}
	freshness, err := f.svc.GetDatasetFreshness(f.ctx, f.tenant.ID, f.dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if freshness.Summary.SLA.SyncHealth.Overdue != 1 || freshness.Summary.SLA.SyncHealth.Measured != 1 {
		t.Fatalf("sync sla = %+v, want 1 of 1 overdue", freshness.Summary.SLA.SyncHealth)
	}
	items, _, err := f.svc.ListDatasetFreshnessSources(f.ctx, f.tenant.ID, f.dataset.ID, FreshnessSourceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	verdict := items[0].SyncHealth.SLA
	if verdict == nil || verdict.State != model.SLAOverdue {
		t.Fatalf("sync sla = %+v, want overdue", verdict)
	}
	if verdict.OverdueMinutes == nil || *verdict.OverdueMinutes < 59 {
		t.Fatalf("overdue_minutes = %v, want about 60", verdict.OverdueMinutes)
	}
	if items[0].SyncSLADueAt == nil || items[0].SyncHealth.DueAt == nil || !items[0].SyncSLADueAt.Equal(*items[0].SyncHealth.DueAt) {
		t.Fatalf("the row's due time and the dimension's due time must agree: %+v", items[0])
	}

	// Control: a promise longer than the observation age reads `within`…
	long := f.savePolicy(t, FreshnessPolicyInput{SyncSLAMinutes: intPtr(6 * 60)})
	if long.Source != model.FreshnessScopeDataset || freshnessIntValue(long.SyncSLAMinutes) != 360 {
		t.Fatalf("view = %+v, want the second save to replace the first", long)
	}
	freshness, err = f.svc.GetDatasetFreshness(f.ctx, f.tenant.ID, f.dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if freshness.Summary.SLA.SyncHealth.Within != 1 || freshness.Summary.SLA.SyncHealth.Overdue != 0 {
		t.Fatalf("sync sla = %+v, want 1 within", freshness.Summary.SLA.SyncHealth)
	}
	// …and clearing the policy returns to measuring nothing, not to "all good".
	cleared, err := f.svc.ClearDatasetFreshnessPolicy(f.ctx, f.tenant.ID, f.dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Configured || cleared.Source != freshnessPolicySourceUnconfigured {
		t.Fatalf("cleared view = %+v, want unconfigured", cleared)
	}
}

// A revision published late is still published: the publication reading is
// `within` once the copy is up to date, even though the deadline is long past.
func TestPublishedRevisionIsWithinEvenPastItsDeadline(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-policy-publish")
	// The fixture's revision is already active with the observed fingerprint, so the
	// publication dimension is up to date and `published_at` is the revision's
	// UpdatedAt (48 hours old).
	f.addSource(t, "a-one", model.IncrementalStateActive, "fp", true)
	f.savePolicy(t, FreshnessPolicyInput{PublishSLAMinutes: intPtr(30)})
	items, _, err := f.svc.ListDatasetFreshnessSources(f.ctx, f.tenant.ID, f.dataset.ID, FreshnessSourceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if items[0].PublicationState.State != model.PublicationFreshnessUpToDate {
		t.Fatalf("publication state = %q, want up_to_date; the fixture no longer sets up this test", items[0].PublicationState.State)
	}
	verdict := items[0].PublicationState.SLA
	if verdict == nil || verdict.State != model.SLAWithin {
		t.Fatalf("publication sla = %+v, want within (a late publish is published)", verdict)
	}
	if verdict.OverdueMinutes != nil {
		t.Fatalf("a kept promise must not carry overdue_minutes: %+v", verdict)
	}
}

// The review clock is the one validity input a policy supplies, and it starts when
// the copy reached a reader.
func TestReviewClockTurnsValidityReviewDue(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-policy-review")
	// The copy reached a reader 40 days ago; the review clock starts there. It is
	// written that way rather than updated later: the store saves a revision through
	// GORM, which stamps `updated_at` with now — and that column is the publish time.
	f.addSourcePublishedAt(t, "a-one", f.now.Add(-40*24*time.Hour))

	f.savePolicy(t, FreshnessPolicyInput{ContentReviewDays: intPtr(30)})
	items, _, err := f.svc.ListDatasetFreshnessSources(f.ctx, f.tenant.ID, f.dataset.ID, FreshnessSourceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if items[0].Validity.State != model.ContentValidityReviewDue {
		t.Fatalf("validity state = %q (%s), want review_due 40 days after the copy was published",
			items[0].Validity.State, items[0].Validity.Reason)
	}
	if items[0].Validity.SLA == nil || items[0].Validity.SLA.State != model.SLAOverdue {
		t.Fatalf("validity sla = %+v, want overdue", items[0].Validity.SLA)
	}

	// Control: a review window that has not elapsed keeps the dimension valid and
	// within, and the reason must not claim a validity window nobody set.
	f.savePolicy(t, FreshnessPolicyInput{ContentReviewDays: intPtr(365)})
	items, _, err = f.svc.ListDatasetFreshnessSources(f.ctx, f.tenant.ID, f.dataset.ID, FreshnessSourceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if items[0].Validity.State != model.ContentValidityValid {
		t.Fatalf("validity state = %q (%s), want valid", items[0].Validity.State, items[0].Validity.Reason)
	}
	if items[0].Validity.SLA == nil || items[0].Validity.SLA.State != model.SLAWithin {
		t.Fatalf("validity sla = %+v, want within", items[0].Validity.SLA)
	}
}

// A threshold that compares nothing is refused at the edge with the field name,
// because `0` would read as "continuously observed".
func TestSavingAFreshnessPolicyRefusesZeroAndNamesTheField(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-policy-invalid")
	_, err := f.svc.SaveDatasetFreshnessPolicy(f.ctx, f.tenant.ID, f.dataset.ID,
		FreshnessPolicyInput{SyncSLAMinutes: intPtr(0)}, "admin")
	if err == nil {
		t.Fatal("a zero-minute sync SLA must be refused")
	}
	var httpErr *httperr.Error
	if !errors.As(err, &httpErr) {
		t.Fatalf("error = %v, want a typed HTTP error", err)
	}
	if httpErr.Code != httperr.CodeFreshnessPolicyInvalid || httpErr.Status != 400 {
		t.Fatalf("error = %+v, want 400/%d", httpErr, httperr.CodeFreshnessPolicyInvalid)
	}
	if !strings.Contains(httpErr.Message, "sync_sla_minutes") {
		t.Fatalf("message = %q, want it to name sync_sla_minutes", httpErr.Message)
	}

	// Control: an empty input is a clear, not an error, and it leaves nothing saved.
	view, err := f.svc.SaveDatasetFreshnessPolicy(f.ctx, f.tenant.ID, f.dataset.ID, FreshnessPolicyInput{}, "admin")
	if err != nil {
		t.Fatalf("clearing an absent policy must be a no-op: %v", err)
	}
	if view.Configured {
		t.Fatalf("view = %+v, want unconfigured after a clear", view)
	}

	// A dataset that does not exist is a 404, not a saved override.
	_, err = f.svc.SaveDatasetFreshnessPolicy(f.ctx, f.tenant.ID, "ds-missing",
		FreshnessPolicyInput{SyncSLAMinutes: intPtr(60)}, "admin")
	if err == nil {
		t.Fatal("saving a policy for a missing dataset must fail")
	}
}

// The settings payload is what an operator reads before deciding to override, so it
// must state the default and every override, and re-reading it must not reorder.
func TestFreshnessPolicySettingsListTheDefaultAndTheOverrides(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-policy-settings")
	second, err := f.svc.CreateDataset(f.ctx, f.tenant.ID, "second dataset")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SaveTenantFreshnessPolicy(f.ctx, f.tenant.ID,
		FreshnessPolicyInput{SyncSLAMinutes: intPtr(120)}, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, datasetID := range []string{second.ID, f.dataset.ID} {
		if _, err := f.svc.SaveDatasetFreshnessPolicy(f.ctx, f.tenant.ID, datasetID,
			FreshnessPolicyInput{PublishSLAMinutes: intPtr(90)}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	settings, err := f.svc.GetFreshnessPolicySettings(f.ctx, f.tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.Tenant.Configured || settings.Tenant.Source != model.FreshnessScopeTenant {
		t.Fatalf("tenant default = %+v, want configured at tenant scope", settings.Tenant)
	}
	if len(settings.Overrides) != 2 {
		t.Fatalf("overrides = %d, want 2", len(settings.Overrides))
	}
	for _, override := range settings.Overrides {
		if override.Name == "" {
			t.Fatalf("override %q has no dataset name: the payload must be readable without a second lookup", override.DatasetID)
		}
		// Each override still inherits the default's sync promise.
		if freshnessIntValue(override.Policy.SyncSLAMinutes) != 120 {
			t.Fatalf("override %q did not inherit the tenant sync SLA: %+v", override.Name, override.Policy)
		}
	}
	again, err := f.svc.GetFreshnessPolicySettings(f.ctx, f.tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.Overrides[0].DatasetID != settings.Overrides[0].DatasetID {
		t.Fatalf("override order changed between reads: %q then %q", settings.Overrides[0].DatasetID, again.Overrides[0].DatasetID)
	}

	// Clearing the default keeps the overrides: deleting the workspace promise is
	// not the same act as deleting each dataset's own.
	cleared, err := f.svc.ClearTenantFreshnessPolicy(f.ctx, f.tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Tenant.Configured {
		t.Fatalf("tenant default after clear = %+v, want unconfigured", cleared.Tenant)
	}
	if len(cleared.Overrides) != 2 {
		t.Fatalf("overrides after clearing the default = %d, want 2", len(cleared.Overrides))
	}
	if freshnessIntValue(cleared.Overrides[0].Policy.SyncSLAMinutes) != 0 {
		t.Fatalf("an override must stop inheriting a deleted default: %+v", cleared.Overrides[0].Policy)
	}
}

func freshnessIntValue(pointer *int) int {
	if pointer == nil {
		return 0
	}
	return *pointer
}
