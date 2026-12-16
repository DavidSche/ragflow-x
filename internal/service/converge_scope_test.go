package service

// doc/409 T25: the converge pass walks only the tenant's unsettled datasets, and
// a full sweep comes back on a clock. Four claims, one per test:
//
//  1. a pass with nothing unsettled lists no engine documents at all — this is
//     the whole point: one listing per dataset per minute is what made the pass
//     minutes long;
//  2. a dataset with new work is walked even though the pass is narrowed, and
//     only that one;
//  3. the full sweep comes back when the window elapses, so work no unsettled
//     signal can see (a superseded revision settling after its edit published)
//     waits at most one window;
//  4. a scope read that fails falls back to the full pass — the filter saves
//     work, it does not decide whether there is work.
//
// The observation is the engine's own listing calls, because that is the cost
// the change is about; asserting on internal counters would pass even if the
// listing still happened.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// convergeListingClient records which datasets the pass asked the engine about,
// then answers exactly like the mock engine. It records the *engine's* dataset id:
// that is the id the listing is keyed by, and mapping the fixture's local dataset
// id onto it once (below) keeps the assertions about which source was walked.
type convergeListingClient struct {
	ragflow.Client

	mu     sync.Mutex
	listed []string
}

func (c *convergeListingClient) ListDocuments(ctx context.Context, datasetID string) ([]ragflow.Document, error) {
	c.mu.Lock()
	c.listed = append(c.listed, datasetID)
	c.mu.Unlock()
	return c.Client.ListDocuments(ctx, datasetID)
}

func (c *convergeListingClient) takeListed() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.listed
	c.listed = nil
	return out
}

// failingScopeStore makes only the scope read fail, so the fallback can be
// observed without breaking the rest of the pass.
type failingScopeStore struct {
	repository.Store
}

func (s failingScopeStore) ListUnsettledDatasetIDs(context.Context, string) ([]string, error) {
	return nil, errors.New("scope read exploded")
}

// convergeFixture is one tenant with two datasets, both settled by a first pass,
// plus the recording engine.
type convergeFixture struct {
	svc      *Service
	ctx      context.Context
	tenantID string
	datasetA string
	datasetB string
	// engineA/engineB are the ids the engine lists each dataset under.
	engineA string
	engineB string
	engine  *convergeListingClient
}

// forceFullConverge makes the next pass walk every dataset. Two kinds of work are
// visible to no unsettled signal — a superseded revision whose disable the engine
// refused, and a live document someone disabled behind the scanner's back — so their
// only path is the periodic full sweep (doc/409 T25 §7). A test that asserts that
// behaviour asks for the sweep instead of waiting fifteen minutes.
func forceFullConverge(svc *Service) {
	svc.convergeFullSweepMu.Lock()
	svc.convergeFullSweptAt = nil
	svc.convergeFullSweepMu.Unlock()
}

func newConvergeFixture(t *testing.T) *convergeFixture {
	t.Helper()
	svc, ctx, tenant, datasetA := createIncrementalFixture(t)
	datasetB, err := svc.CreateDataset(ctx, tenant.ID, "Converge Second")
	if err != nil {
		t.Fatal(err)
	}
	f := &convergeFixture{
		svc: svc, ctx: ctx, tenantID: tenant.ID, datasetA: datasetA.ID, datasetB: datasetB.ID,
		engine: &convergeListingClient{Client: svc.RAGFlow},
	}
	svc.RAGFlow = f.engine
	links, err := svc.Store.ListAllDatasetLinks(ctx, repository.DatasetFilter{TenantID: tenant.ID})
	if err != nil {
		t.Fatalf("list dataset links: %v", err)
	}
	for _, link := range links {
		switch link.ID {
		case f.datasetA:
			f.engineA = link.RAGFlowDatasetID
		case f.datasetB:
			f.engineB = link.RAGFlowDatasetID
		}
	}
	if f.engineA == "" || f.engineB == "" {
		t.Fatalf("dataset links not resolvable: A=%q B=%q", f.engineA, f.engineB)
	}
	// Both datasets carry a source, so both have something the pass would walk.
	for _, dataset := range []string{f.datasetA, f.datasetB} {
		if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset, "admin", "doc.md",
			"connector:converge:"+dataset, []byte("body "+dataset)); err != nil {
			t.Fatalf("upload into %s: %v", dataset, err)
		}
	}
	// The first pass is a full sweep (no sweep has happened yet) and settles
	// both sources; from here every pass is narrowed until the window elapses.
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("settling pass: %v", err)
	}
	f.engine.takeListed()
	return f
}

func TestConvergePassListsNothingWhenNothingIsUnsettled(t *testing.T) {
	f := newConvergeFixture(t)
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("narrowed pass: %v", err)
	}
	if listed := f.engine.takeListed(); len(listed) != 0 {
		t.Fatalf("a pass with nothing to move still listed %v", listed)
	}
}

// TestConvergePassWalksADatasetWhoseNamesWereNeverReconciled pins doc/develop/419 row
// 20 on the live shape: a *settled* dataset whose engine names no pass has ever
// reconciled. Name debt produces no row state — the source is settled, the release
// table has decided, the change event is closed — so before `name_checked_at` existed
// the only thing that could reach it was the periodic full sweep, and on 151 one such
// dataset waited twelve hours for that window. A cleared stamp is exactly that state
// (it is what a row written before migration 215 carries), so the test clears it and
// asks the narrowed pass to be the thing that fixes it.
func TestConvergePassWalksADatasetWhoseNamesWereNeverReconciled(t *testing.T) {
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "name-debt.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	svc := New(repository.NewStore(gdb), ragflow.NewMock(), jwt.NewManager("secret", 24), "key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	if err := svc.BootstrapAdmin(ctx, "admin", "admin123"); err != nil {
		t.Fatal(err)
	}
	tenant, err := svc.CreateTenant(ctx, t.Name())
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "Name Debt")
	if err != nil {
		t.Fatal(err)
	}
	engine := &convergeListingClient{Client: svc.RAGFlow}
	svc.RAGFlow = engine
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "doc.md",
		"connector:name-debt:1", []byte("body")); err != nil {
		t.Fatalf("upload: %v", err)
	}
	// The first pass is a full sweep: it settles the source and reconciles its names,
	// which stamps the row.
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("settling pass: %v", err)
	}
	engine.takeListed()

	links, err := svc.Store.ListAllDatasetLinks(ctx, repository.DatasetFilter{TenantID: tenant.ID})
	if err != nil || len(links) != 1 {
		t.Fatalf("dataset links: %v %d", err, len(links))
	}
	engineDatasetID := links[0].RAGFlowDatasetID

	if err := gdb.WithContext(ctx).Exec(
		"UPDATE rgx_incremental_ledger SET name_checked_at = NULL WHERE dataset_id = ?", dataset.ID).Error; err != nil {
		t.Fatalf("clear the name stamp: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("narrowed pass carrying name debt: %v", err)
	}
	if listed := engine.takeListed(); len(listed) != 1 || listed[0] != engineDatasetID {
		t.Fatalf("narrowed pass listed %v, want only %s", listed, engineDatasetID)
	}

	// One pass, not every pass: walking the dataset runs the reconciliation, which
	// stamps the row, which takes the dataset back out of the scope. A rule that listed
	// it forever would be the full sweep wearing the narrowed one's name.
	var row model.IncrementalLedger
	if err := gdb.WithContext(ctx).
		Where("dataset_id = ? AND state = ?", dataset.ID, model.IncrementalStateActive).
		First(&row).Error; err != nil {
		t.Fatalf("read the settled row: %v", err)
	}
	if row.NameCheckedAt == nil {
		t.Fatal("the pass reconciled the names and did not stamp them, so the dataset stays in every pass")
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("pass after the stamp: %v", err)
	}
	if listed := engine.takeListed(); len(listed) != 0 {
		t.Fatalf("a stamped dataset was listed again: %v", listed)
	}
}

func TestConvergePassWalksOnlyTheDatasetWithNewWork(t *testing.T) {
	f := newConvergeFixture(t)
	if _, err := f.svc.UploadDocumentWithSourceKey(f.ctx, f.tenantID, f.datasetB, "admin", "doc.md",
		"connector:converge:"+f.datasetB, []byte("changed body")); err != nil {
		t.Fatalf("second upload: %v", err)
	}
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("narrowed pass: %v", err)
	}
	listed := f.engine.takeListed()
	if len(listed) != 1 || listed[0] != f.engineB {
		t.Fatalf("narrowed pass listed %v, want only dataset B (%s)", listed, f.engineB)
	}
}

func TestConvergeFullSweepReturnsWhenTheWindowElapses(t *testing.T) {
	f := newConvergeFixture(t)
	// Pretend the last full sweep was an hour ago. Nothing is unsettled, so
	// without the window this pass would list nothing.
	f.svc.convergeFullSweepMu.Lock()
	f.svc.convergeFullSweptAt = map[string]time.Time{f.tenantID: time.Now().UTC().Add(-time.Hour)}
	f.svc.convergeFullSweepMu.Unlock()

	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("full pass: %v", err)
	}
	listed := f.engine.takeListed()
	if len(listed) != 2 {
		t.Fatalf("full sweep listed %v, want both datasets", listed)
	}
	// And the window restarts: the very next pass is narrowed again.
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("narrowed pass after the sweep: %v", err)
	}
	if listed := f.engine.takeListed(); len(listed) != 0 {
		t.Fatalf("the pass after a full sweep listed %v, want nothing", listed)
	}
}

func TestConvergeFallsBackToTheFullSweepWhenTheScopeReadFails(t *testing.T) {
	f := newConvergeFixture(t)
	f.svc.Store = failingScopeStore{Store: f.svc.Store}
	if err := f.svc.SyncTaskProgress(f.ctx, f.tenantID); err != nil {
		t.Fatalf("fallback pass: %v", err)
	}
	listed := f.engine.takeListed()
	if len(listed) != 2 {
		t.Fatalf("a failed scope read walked %v, want the full pass over both datasets", listed)
	}
}

// TestConvergeFullSweepWindowIsPerTenant pins what the window promises: every
// tenant's datasets are revisited within it. One stamp shared by the process
// makes the window a prize one tenant wins per window, and every other tenant
// waits a window per tenant — on the test bench a tenant with 44 datasets went
// twelve hours between full sweeps while a zero-link tenant kept taking the
// slot, so a settled dataset never saw the pass that settles name debt.
func TestConvergeFullSweepWindowIsPerTenant(t *testing.T) {
	f := newConvergeFixture(t)
	now := time.Now().UTC()
	if !f.svc.convergeFullSweepDue(now, "tenant-a") {
		t.Fatal("the first pass for a tenant must be its full sweep")
	}
	if f.svc.convergeFullSweepDue(now.Add(time.Minute), "tenant-a") {
		t.Fatal("a second pass inside the window must be narrowed")
	}
	if !f.svc.convergeFullSweepDue(now.Add(time.Minute), "tenant-b") {
		t.Fatal("tenant-b was starved by tenant-a's claim: the window is not per tenant")
	}
	if !f.svc.convergeFullSweepDue(now.Add(convergeFullSweepDefaultWindow+time.Minute), "tenant-a") {
		t.Fatal("the window never elapsed for tenant-a")
	}
}

// TestConvergeForEveryTenantAlwaysTakesTheFullSweep pins the repair path: an
// empty tenant id means "sweep everyone", and it must not be narrowed by one
// tenant's dirty set (nor consume the window of the tenants it walks).
func TestConvergeForEveryTenantAlwaysTakesTheFullSweep(t *testing.T) {
	f := newConvergeFixture(t)
	if err := f.svc.SyncTaskProgress(f.ctx, ""); err != nil {
		t.Fatalf("all-tenants pass: %v", err)
	}
	listed := f.engine.takeListed()
	if len(listed) != 2 {
		t.Fatalf("all-tenants pass walked %v, want both datasets", listed)
	}
}
