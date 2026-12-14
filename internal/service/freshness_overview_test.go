package service

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// doc/306 P0a second slice. Three properties are asserted here, because they are
// the three ways a dataset-level freshness page goes wrong:
//
//  1. It averages the dimensions into one number (the plan forbids it, §9.2).
//  2. It reports a healthy default for data it never saw (the 151 defect).
//  3. It disagrees with the per-document projection about the same source.
type freshnessFixture struct {
	svc     *Service
	ctx     context.Context
	tenant  *model.Tenant
	dataset *DatasetSummary
	now     time.Time
}

func newFreshnessFixture(t *testing.T, name string) *freshnessFixture {
	t.Helper()
	svc := newAuthzSvc(t)
	ctx := context.Background()
	tenant, err := svc.CreateTenant(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, name+" dataset")
	if err != nil {
		t.Fatal(err)
	}
	return &freshnessFixture{svc: svc, ctx: ctx, tenant: &tenant, dataset: dataset, now: time.Now().UTC()}
}

// addSource writes one ledger row and, when asked, the revision it belongs to.
// A ledger row without a version is not a corner case: it is the shape the failed
// pilot rows on 151 actually have, so the projection must handle it as the normal
// "we saw this source but never got a revision out of it" case.
func (f *freshnessFixture) addSource(t *testing.T, key, state, fingerprint string, withVersion bool) (*model.LogicalDocument, *model.DocumentVersion) {
	t.Helper()
	ragflowID := "ragflow-" + key
	if withVersion {
		document, err := f.svc.CreateLogicalDocument(f.ctx, f.tenant.ID, "admin", LogicalDocumentInput{
			DatasetID: f.dataset.ID, Name: key,
		})
		if err != nil {
			t.Fatal(err)
		}
		version := &model.DocumentVersion{
			ID: "ver-" + key, TenantID: f.tenant.ID, LogicalDocumentID: document.ID,
			RAGFlowDocumentID: ragflowID, Version: 1, Status: model.DocumentVersionActive,
			EffectiveFrom: f.now.Add(-72 * time.Hour), ContentHash: fingerprint,
			CreatedBy: "admin", CreatedAt: f.now.Add(-72 * time.Hour), UpdatedAt: f.now.Add(-48 * time.Hour),
		}
		if err := f.svc.Store.CreateDocumentVersion(f.ctx, version); err != nil {
			t.Fatal(err)
		}
		observed := f.now.Add(-2 * time.Hour)
		verified := f.now.Add(-90 * time.Minute)
		if err := f.svc.Store.CreateIncrementalLedger(f.ctx, &model.IncrementalLedger{
			ID: "ledger-" + key, TenantID: f.tenant.ID, DatasetID: f.dataset.ID, SourceKey: key,
			Revision: 1, Name: key, ContentSHA256: fingerprint, ParserPolicyHash: "policy",
			EmbeddingRef: "embedding", RAGFlowDocumentID: ragflowID, State: state,
			LastSeenAt: &observed, VerifiedAt: &verified, CreatedAt: f.now.Add(-3 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		return document, version
	}
	if err := f.svc.Store.CreateIncrementalLedger(f.ctx, &model.IncrementalLedger{
		ID: "ledger-" + key, TenantID: f.tenant.ID, DatasetID: f.dataset.ID, SourceKey: key,
		Revision: 1, Name: key, ContentSHA256: fingerprint, ParserPolicyHash: "policy",
		EmbeddingRef: "embedding", RAGFlowDocumentID: ragflowID, State: state,
		FailureReason: "engine returned chunk_count=0", CreatedAt: f.now.Add(-4 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	return nil, nil
}

func TestDatasetFreshnessKeepsTheThreeDimensionsApart(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-dims")
	f.addSource(t, "a-stale", model.IncrementalStateFailed, strings.Repeat("a", 64), false)
	f.addSource(t, "b-current", model.IncrementalStateActive, strings.Repeat("b", 64), true)

	freshness, err := f.svc.GetDatasetFreshness(f.ctx, f.tenant.ID, f.dataset.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Publication: one source failed to publish, one is exactly up to date.
	if freshness.Summary.Publication.Failed != 1 || freshness.Summary.Publication.UpToDate != 1 {
		t.Fatalf("publication counts = %+v, want failed=1 up_to_date=1", freshness.Summary.Publication)
	}
	// Validity: nothing in P0a has a validity window, so it is unknown for every
	// source and coverage is 0. A `valid` default here would be the same lie the
	// per-document projection refuses to tell.
	if freshness.Summary.Validity.Unknown != 2 || freshness.Summary.Validity.CoveragePct != 0 {
		t.Fatalf("validity counts = %+v, want unknown=2 coverage=0", freshness.Summary.Validity)
	}
	// Sync Health: no connector feeds this dataset, so nothing is measured. It is
	// `unknown`, not `healthy`, even though both documents look fine otherwise.
	if freshness.Summary.SyncHealth.Unknown != 2 || freshness.Summary.SyncHealth.Observed != 0 {
		t.Fatalf("sync counts = %+v, want unknown=2 observed=0", freshness.Summary.SyncHealth)
	}

	// The three "worst" answers are per dimension: the worst publication state and
	// the sync state are not the same word, and neither stands in for the other.
	if freshness.Worst.Publication != model.PublicationFreshnessFailed {
		t.Fatalf("worst publication = %q, want failed", freshness.Worst.Publication)
	}
	if freshness.Worst.Validity != model.ContentValidityUnknown {
		t.Fatalf("worst validity = %q, want unknown", freshness.Worst.Validity)
	}

	// The silent-expiry list names the failed source and nothing else.
	if len(freshness.NeedsAttention) != 1 || freshness.NeedsAttention[0].SourceKey != "a-stale" {
		t.Fatalf("needs_attention = %+v, want exactly a-stale", freshness.NeedsAttention)
	}
	attention := freshness.NeedsAttention[0]
	if attention.LedgerFailureReason != "engine returned chunk_count=0" {
		t.Fatalf("failure reason = %q, want it surfaced", attention.LedgerFailureReason)
	}
	if attention.PublicationState.Reason == "" || attention.SyncHealth.Reason == "" || attention.Validity.Reason == "" {
		t.Fatalf("every dimension needs its own reason: %+v", attention)
	}
	if len(freshness.Unavailable) == 0 {
		t.Fatal("the dataset projection must name the stages it cannot answer")
	}
}

func TestDatasetFreshnessAgreesWithDocumentStatus(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-agreement")
	document, version := f.addSource(t, "a-doc", model.IncrementalStateActive, strings.Repeat("c", 64), true)
	// A failed publish attempt is the case where a ledger-only summary would say
	// `up_to_date` while the document projection says `failed`. The two surfaces
	// must return the same word for the same source, so the attempt is part of the
	// dataset read as well.
	if err := f.svc.Store.CreateVersionPublishAttempt(f.ctx, &model.VersionPublishAttempt{
		ID: "attempt-1", TenantID: f.tenant.ID, LogicalDocumentID: document.ID,
		NewVersionID: version.ID, State: model.VersionPublishFailed,
		LastError: "engine rejected metadata", CreatedAt: f.now.Add(-30 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	freshness, err := f.svc.GetDatasetFreshness(f.ctx, f.tenant.ID, f.dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if freshness.Summary.Publication.UpToDate != 0 || freshness.Summary.Publication.Failed != 1 {
		t.Fatalf("publication counts = %+v, want failed=1", freshness.Summary.Publication)
	}
	sources, total, err := f.svc.ListDatasetFreshnessSources(f.ctx, f.tenant.ID, f.dataset.ID, FreshnessSourceFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(sources) != 1 {
		t.Fatalf("sources = %d/%d, want 1/1", len(sources), total)
	}
	status, err := f.svc.GetDocumentStatus(f.ctx, f.tenant.ID, document.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sources[0].SyncHealth.State != status.SyncHealth.State {
		t.Fatalf("sync_health: dataset=%q document=%q", sources[0].SyncHealth.State, status.SyncHealth.State)
	}
	if sources[0].PublicationState.State != status.PublicationState.State {
		t.Fatalf("publication: dataset=%q document=%q", sources[0].PublicationState.State, status.PublicationState.State)
	}
	if sources[0].Validity.State != status.Validity.State {
		t.Fatalf("validity: dataset=%q document=%q", sources[0].Validity.State, status.Validity.State)
	}
}

// TestFreshnessCoverageIsPerDimensionNotPerRow is the dataset-level version of
// "zero measurement is not a pass": the same two rows yield 100 % coverage for
// publication and 0 % for validity and sync, because those three dimensions are
// answered from three different inputs. One averaged number would have to pick a
// side and would be wrong about the other two.
func TestFreshnessCoverageIsPerDimensionNotPerRow(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-coverage")
	f.addSource(t, "a-current", model.IncrementalStateActive, strings.Repeat("d", 64), true)
	f.addSource(t, "b-failed", model.IncrementalStateFailed, strings.Repeat("7", 64), false)

	freshness, err := f.svc.GetDatasetFreshness(f.ctx, f.tenant.ID, f.dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if freshness.Summary.Publication.CoveragePct != 100 || freshness.Summary.Publication.Observed != 2 {
		t.Fatalf("publication coverage = %+v, want 100/2 (ledger + revision are both local)", freshness.Summary.Publication)
	}
	// Validity has no window in P0a for any revision, so it measures nothing. A
	// 100 % here would claim we know content is valid when nobody ever said so.
	if freshness.Summary.Validity.CoveragePct != 0 || freshness.Summary.Validity.Unknown != 2 {
		t.Fatalf("validity coverage = %+v, want 0/2", freshness.Summary.Validity)
	}
	// Sync Health needs a connector. Without one it is unmeasured, not healthy,
	// even though every source's publication state is known.
	if freshness.Summary.SyncHealth.CoveragePct != 0 || freshness.Summary.SyncHealth.Healthy != 0 {
		t.Fatalf("sync coverage = %+v, want 0 with no connector", freshness.Summary.SyncHealth)
	}

	// Control: give the dataset a connector that ran when due, and only the sync
	// coverage moves. This is what proves the three numbers are not one number.
	lastRun := f.now.Add(-10 * time.Minute)
	if err := f.svc.Store.CreateConnector(f.ctx, &model.Connector{
		ID: "connector-coverage", TenantID: f.tenant.ID, Name: "kb", Provider: "local_folder",
		AdapterKind: "native", TargetDatasetID: f.dataset.ID, SourceOwnershipKey: "own-coverage",
		SpecJSON: "{}", ScheduleKind: "interval", ScheduleValue: 60, Enabled: true,
		Status: "active", LastRunAt: &lastRun, LastRunStatus: "succeeded",
	}); err != nil {
		t.Fatal(err)
	}
	withConnector, err := f.svc.GetDatasetFreshness(f.ctx, f.tenant.ID, f.dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if withConnector.Summary.SyncHealth.CoveragePct != 100 || withConnector.Summary.SyncHealth.Healthy != 2 {
		t.Fatalf("sync coverage with a healthy connector = %+v, want 100/2 healthy", withConnector.Summary.SyncHealth)
	}
	if withConnector.Summary.Validity.CoveragePct != 0 {
		t.Fatalf("validity coverage moved with the connector: %+v", withConnector.Summary.Validity)
	}
}

// TestEmptyDatasetCoversNothing pins the degenerate case: a dataset with no
// sources has zero of everything, and 0 % coverage. "No rows" must not become
// "100 % covered" by a division guard, because that is how an empty dashboard
// reports perfect health.
func TestEmptyDatasetCoversNothing(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-empty")
	freshness, err := f.svc.GetDatasetFreshness(f.ctx, f.tenant.ID, f.dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if freshness.Summary.TotalSources != 0 || freshness.Summary.Scanned != 0 {
		t.Fatalf("empty dataset counted sources: %+v", freshness.Summary)
	}
	for name, got := range map[string]float64{
		"sync_health": freshness.Summary.SyncHealth.CoveragePct,
		"publication": freshness.Summary.Publication.CoveragePct,
		"validity":    freshness.Summary.Validity.CoveragePct,
	} {
		if got != 0 {
			t.Fatalf("%s coverage on an empty dataset = %v, want 0", name, got)
		}
	}
	// The dataset still has a sync verdict even with nothing to sync: no connector
	// means unmeasured, not healthy.
	if freshness.Worst.SyncHealth != model.SyncHealthUnknown {
		t.Fatalf("worst sync on an empty dataset = %q, want unknown", freshness.Worst.SyncHealth)
	}
}

func TestFreshnessSourceFilterNarrowsOnlyTheDimensionItNames(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-filter")
	f.addSource(t, "a-failed", model.IncrementalStateFailed, strings.Repeat("e", 64), false)
	f.addSource(t, "b-current", model.IncrementalStateActive, strings.Repeat("f", 64), true)

	filtered := func(t *testing.T, filter FreshnessSourceFilter) []string {
		t.Helper()
		filter.Page, filter.PageSize = 1, 50
		items, _, err := f.svc.ListDatasetFreshnessSources(f.ctx, f.tenant.ID, f.dataset.ID, filter)
		if err != nil {
			t.Fatal(err)
		}
		keys := make([]string, 0, len(items))
		for _, item := range items {
			keys = append(keys, item.SourceKey)
		}
		return keys
	}

	if keys := filtered(t, FreshnessSourceFilter{Publication: model.PublicationFreshnessUpToDate}); len(keys) != 1 || keys[0] != "b-current" {
		t.Fatalf("publication=up_to_date matched %v, want [b-current]", keys)
	}
	// Control: the same failure is *not* a sync failure, because Sync Health is a
	// different question answered by a different input (the connectors).
	if keys := filtered(t, FreshnessSourceFilter{SyncHealth: model.SyncHealthFailed}); len(keys) != 0 {
		t.Fatalf("sync_health=failed matched %v, want none: publication failure is not a sync failure", keys)
	}
	// Control: validity is a third dimension; both sources are `unknown` there.
	if keys := filtered(t, FreshnessSourceFilter{Validity: model.ContentValidityUnknown}); len(keys) != 2 {
		t.Fatalf("validity=unknown matched %v, want both sources", keys)
	}
}

func TestDatasetFreshnessTruncatesAndSaysSo(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-truncate")
	f.addSource(t, "a-one", model.IncrementalStateActive, strings.Repeat("1", 64), true)
	f.addSource(t, "b-two", model.IncrementalStateActive, strings.Repeat("2", 64), true)

	limited, err := f.svc.buildFreshnessIndex(f.ctx, f.tenant.ID, f.dataset.ID, 1, f.noPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if limited.total != 2 || len(limited.sources) != 1 || !limited.truncated {
		t.Fatalf("limited index = total:%d sources:%d truncated:%t, want 2/1/true", limited.total, len(limited.sources), limited.truncated)
	}
	if limited.sources[0].SourceKey != "a-one" {
		t.Fatalf("truncation must be deterministic, got %q", limited.sources[0].SourceKey)
	}
	// Control: with a sufficient limit nothing is dropped and `truncated` is false.
	full, err := f.svc.buildFreshnessIndex(f.ctx, f.tenant.ID, f.dataset.ID, 10, f.noPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if full.total != 2 || len(full.sources) != 2 || full.truncated {
		t.Fatalf("full index = total:%d sources:%d truncated:%t, want 2/2/false", full.total, len(full.sources), full.truncated)
	}
}

func TestFreshnessSourceItemAdvertisesOnlyBuiltActions(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-actions")
	f.addSource(t, "a-failed", model.IncrementalStateFailed, strings.Repeat("3", 64), false)
	f.addSource(t, "b-current", model.IncrementalStateActive, strings.Repeat("4", 64), true)

	items, _, err := f.svc.ListDatasetFreshnessSources(f.ctx, f.tenant.ID, f.dataset.ID, FreshnessSourceFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	allowed := FreshnessActionRoutes()
	byKey := map[string]FreshnessSourceItem{}
	for _, item := range items {
		byKey[item.SourceKey] = item
		for _, action := range item.Actions {
			if _, ok := allowed[action]; !ok {
				// doc/306 §9.2 lists resync/pause/view_diff/review; none of those
				// routes exist yet, and an action that resolves to nothing is the
				// API-shaped version of a dead link. The route table itself is
				// checked against the router in internal/router.
				t.Fatalf("source %q advertises unbuilt action %q", item.SourceKey, action)
			}
		}
	}
	if !containsAction(byKey["b-current"].Actions, FreshnessActionViewStatus) {
		t.Fatalf("a mapped document must point at its status route: %+v", byKey["b-current"].Actions)
	}
	if containsAction(byKey["b-current"].Actions, "view_ledger") {
		t.Fatal("view_ledger is not served by any route; it must not be advertised")
	}
	// A failed source offers no action today: the reason is already in the row, and the
	// retry that would be the action has no route until P0b (N-04).
	if len(byKey["a-failed"].Actions) != 0 {
		t.Fatalf("a failed source must not advertise an action without a route: %+v", byKey["a-failed"].Actions)
	}
	// N-04: this action was advertised for a whole release without a route behind it, so the
	// absence is asserted by name rather than left to the whitelist above (a whitelist that
	// still contains it would keep the bug invisible).
	if containsAction(byKey["a-failed"].Actions, "rescan_dataset") {
		t.Fatal("rescan_dataset has no route (doc/339 §4 N-04); per-source resync is P0b")
	}
}

func TestKnowledgeFreshnessOverviewTotalsAreTheSumOfItsRows(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-overview")
	f.addSource(t, "a-one", model.IncrementalStateFailed, strings.Repeat("5", 64), false)

	second, err := f.svc.CreateDataset(f.ctx, f.tenant.ID, "second dataset")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Store.CreateIncrementalLedger(f.ctx, &model.IncrementalLedger{
		ID: "ledger-second", TenantID: f.tenant.ID, DatasetID: second.ID, SourceKey: "b-two",
		Revision: 1, Name: "b-two", ContentSHA256: strings.Repeat("6", 64), ParserPolicyHash: "policy",
		EmbeddingRef: "embedding", RAGFlowDocumentID: "ragflow-b-two",
		State: model.IncrementalStateActive, CreatedAt: f.now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	overview, err := f.svc.GetKnowledgeFreshnessOverview(f.ctx, f.tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(overview.Datasets) != 2 {
		t.Fatalf("datasets = %d, want 2", len(overview.Datasets))
	}
	var sources, failed, pending int
	for _, row := range overview.Datasets {
		sources += row.TotalSources
		failed += row.Summary.Publication.Failed
		pending += row.Summary.Publication.Pending
	}
	if overview.Totals.TotalSources != sources || overview.Totals.Datasets != 2 {
		t.Fatalf("totals = %+v, want total_sources=%d datasets=2", overview.Totals, sources)
	}
	if overview.Totals.Publication.Failed != failed || overview.Totals.Publication.Pending != pending {
		t.Fatalf("totals publication = %+v, want failed=%d pending=%d", overview.Totals.Publication, failed, pending)
	}
	if overview.Totals.Publication.Total != sources {
		t.Fatalf("totals publication total = %d, want %d", overview.Totals.Publication.Total, sources)
	}
	// The second dataset is what makes this a sum and not a single row echoed.
	// One failed row and one unpublished row: the second dataset's source has no
	// revision, so its publication state is `pending`, not `up_to_date`.
	if failed != 1 || pending != 1 {
		t.Fatalf("per-row counts failed=%d pending=%d, want 1/1", failed, pending)
	}
}

// TestDatasetFreshnessHasNoCollapsedField is the dataset-level twin of
// TestDocumentStatusHasNoCollapsedFreshnessField: the same rule, at the level
// where a "score" would be most tempting to add.
func TestDatasetFreshnessHasNoCollapsedField(t *testing.T) {
	forbidden := []string{"freshness_state", "freshness", "score", "is_fresh", "stale", "coverage", "health"}
	for _, target := range []any{DatasetFreshness{}, DatasetFreshnessSummary{}, DatasetFreshnessRow{}, KnowledgeFreshnessOverview{}} {
		payload, err := json.Marshal(target)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatal(err)
		}
		for _, name := range forbidden {
			if _, present := fields[name]; present {
				t.Fatalf("%T exposes a collapsed field %q", target, name)
			}
		}
		// The three dimensions must all be present, so "one of them is missing" is
		// a test change rather than a quiet API change.
		if summary, ok := fields["summary"]; ok {
			var inner map[string]json.RawMessage
			if err := json.Unmarshal(summary, &inner); err != nil {
				t.Fatal(err)
			}
			for _, dimension := range []string{"sync_health", "publication", "validity"} {
				if _, present := inner[dimension]; !present {
					t.Fatalf("summary lost the %q dimension", dimension)
				}
			}
		}
		if _, isItem := target.(DatasetFreshness); isItem {
			if _, present := fields["needs_attention"]; !present {
				t.Fatal("DatasetFreshness must carry the silent-expiry list")
			}
		}
	}
	if reflect.TypeOf(FreshnessSourceItem{}).NumField() == 0 {
		t.Fatal("unreachable")
	}
}

func containsAction(actions []string, want string) bool {
	for _, action := range actions {
		if action == want {
			return true
		}
	}
	return false
}

// TestConnectorKeyTableReadsTheTableOutOfTheKey is doc/410 §8.5: a freshness row
// says which table its document came from, read from the key, and says nothing when
// the key has no table to name.
func TestConnectorKeyTableReadsTheTableOutOfTheKey(t *testing.T) {
	for name, tc := range map[string]struct {
		key  string
		want string
	}{
		"postgres v2": {"connector:conn-1:postgresql:rgx_src:public.kb_sop_articles:kb_sop_articles__id=SOP-0001.md", "kb_sop_articles"},
		"mysql v2":    {"connector:conn-1:mysql:crm:orders:orders__id=42.md", "orders"},
		"postgres v1": {"connector:conn-1:postgresql:rgx_src:id=SOP-0001.md", ""},
		// A REST key has segments too, but none of them is a table: the leaf is a
		// record id, and the `__` marker is what keeps this from inventing one.
		"rest":      {"connector:conn-1:rest:orders:1712.json", ""},
		"no binder": {"manual:upload:doc-1.md", ""},
		"empty":     {"", ""},
	} {
		if got := connectorKeyTable(tc.key); got != tc.want {
			t.Fatalf("%s: connectorKeyTable(%q) = %q, want %q", name, tc.key, got, tc.want)
		}
	}
}

// TestFreshnessSourceItemCarriesItsTable: the wiring, not just the parser — a v2 key
// surfaces the table in the freshness row and a v1 key surfaces an empty one.
func TestFreshnessSourceItemCarriesItsTable(t *testing.T) {
	f := newFreshnessFixture(t, "freshness-table")
	v2 := "connector:conn-1:postgresql:rgx_src:public.orders:orders__id=1.md"
	v1 := "connector:conn-1:postgresql:rgx_src:id=2.md"
	f.addSource(t, v2, model.IncrementalStateActive, strings.Repeat("5", 64), true)
	f.addSource(t, v1, model.IncrementalStateActive, strings.Repeat("6", 64), true)

	items, _, err := f.svc.ListDatasetFreshnessSources(f.ctx, f.tenant.ID, f.dataset.ID, FreshnessSourceFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]FreshnessSourceItem{}
	for _, item := range items {
		byKey[item.SourceKey] = item
	}
	if got := byKey[v2].Table; got != "orders" {
		t.Fatalf("v2 table = %q, want orders", got)
	}
	if got := byKey[v1].Table; got != "" {
		t.Fatalf("v1 table = %q, want empty", got)
	}
}
