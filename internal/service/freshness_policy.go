package service

import (
	"context"
	"errors"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// Freshness policy storage and its two resolutions (doc/306 §11.5, G4 in doc/412).
//
// Before this file the freshness surface had a `policy` block that could only ever
// say "unconfigured": there was no table, so `sync_sla_due_at` was a permanent
// null and `failed`/`pending` were state counts nobody could compare to a promise.
// There are now two scopes and one rule:
//
//	the dataset override wins field by field; whatever it leaves blank comes from
//	the workspace default; a field blank on both levels means "not compared".
//
// Three things this file refuses to do, each of which would make the surface lie:
//
//   - invent a default. No threshold is ever filled in from `created_at`, a
//     connector's schedule, or a "sensible 60 minutes". Blank is blank.
//   - merge the verdicts. `within` / `overdue` / `unmeasured` attach to one
//     dimension at a time; there is no overall SLA state and no score, for the same
//     reason doc/306 §9.2 forbids one freshness state.
//   - call "no promise" a kept promise. A dimension with no threshold, no anchor
//     time, or an `unknown` state reads `unmeasured`, never `within`.

// FreshnessPolicyInput is the write shape: four nullable thresholds. A null field
// on a dataset override means "inherit", and a null field on the workspace default
// means "not compared" — the meaning of null depends on the scope it is written
// at, which is why the two scopes have separate endpoints.
type FreshnessPolicyInput struct {
	SyncSLAMinutes       *int `json:"sync_sla_minutes"`
	PublishSLAMinutes    *int `json:"publish_sla_minutes"`
	CheckIntervalMinutes *int `json:"check_interval_minutes"`
	ContentReviewDays    *int `json:"content_review_days"`
}

// IsEmpty reports that the caller cleared every threshold. The write path stores
// that as "no row" rather than as a row of four nils, because a saved policy that
// compares nothing would surface as `configured: true` with nothing configured.
func (in FreshnessPolicyInput) IsEmpty() bool {
	return in.SyncSLAMinutes == nil && in.PublishSLAMinutes == nil &&
		in.CheckIntervalMinutes == nil && in.ContentReviewDays == nil
}

const (
	// freshnesPolicySourceDataset is the narrower scope: something in this dataset
	// row answered at least one field.
	freshnessPolicySourceDataset = model.FreshnessScopeDataset
	// freshnessPolicySourceTenant means only the workspace default applies.
	freshnessPolicySourceTenant = model.FreshnessScopeTenant
	// freshnessPolicySourceUnconfigured means neither level has a threshold.
	freshnessPolicySourceUnconfigured = "unconfigured"
)

const freshnessPolicyUnconfiguredBasis = "no freshness policy is saved for this workspace, " +
	"so no threshold is compared: each dimension's state is its own answer and every SLA reading is unmeasured"

const freshnessPolicyTenantBasis = "thresholds come from the workspace default; " +
	"a field left blank is not compared (a blank field is not a zero-minute promise)"

const freshnessPolicyDatasetBasis = "this dataset's override is applied first; " +
	"each field it leaves blank falls back to the workspace default, and a field blank on both levels is not compared"

// freshnessPolicyResolver holds one tenant's rows so the overview can answer
// "which policy governs this dataset" without a query per dataset.
type freshnessPolicyResolver struct {
	tenant    *model.FreshnessPolicy
	byDataset map[string]*model.FreshnessPolicy
}

func (s *Service) freshnessPolicyResolverFor(ctx context.Context, tenantID string) (*freshnessPolicyResolver, error) {
	rows, err := s.Store.ListFreshnessPolicies(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	resolver := &freshnessPolicyResolver{byDataset: map[string]*model.FreshnessPolicy{}}
	for index := range rows {
		switch rows[index].ScopeType {
		case model.FreshnessScopeTenant:
			resolver.tenant = &rows[index]
		case model.FreshnessScopeDataset:
			resolver.byDataset[rows[index].ScopeID] = &rows[index]
		}
	}
	return resolver, nil
}

// viewFor resolves one dataset's effective policy. A nil resolver, a nil tenant row
// and an absent override all have the same honest answer: unconfigured.
func (r *freshnessPolicyResolver) viewFor(datasetID string) FreshnessPolicyView {
	if r == nil {
		return FreshnessPolicyView{Source: freshnessPolicySourceUnconfigured, Basis: freshnessPolicyUnconfiguredBasis}
	}
	return resolveFreshnessPolicyView(r.tenant, r.byDataset[datasetID])
}

// resolveFreshnessPolicyView is the one place precedence is written down.
func resolveFreshnessPolicyView(tenant, dataset *model.FreshnessPolicy) FreshnessPolicyView {
	view := FreshnessPolicyView{
		Source: freshnessPolicySourceUnconfigured,
		Basis:  freshnessPolicyUnconfiguredBasis,
	}
	pick := func(datasetValue, tenantValue *int) *int {
		if datasetValue != nil {
			return datasetValue
		}
		return tenantValue
	}
	if dataset != nil {
		view.SyncSLAMinutes = pick(dataset.SyncSLAMinutes, tenantValueOf(tenant, "sync"))
		view.PublishSLAMinutes = pick(dataset.PublishSLAMinutes, tenantValueOf(tenant, "publish"))
		view.CheckIntervalMinutes = pick(dataset.CheckIntervalMinutes, tenantValueOf(tenant, "check"))
		view.ContentReviewDays = pick(dataset.ContentReviewDays, tenantValueOf(tenant, "review"))
	} else if tenant != nil {
		view.SyncSLAMinutes = tenant.SyncSLAMinutes
		view.PublishSLAMinutes = tenant.PublishSLAMinutes
		view.CheckIntervalMinutes = tenant.CheckIntervalMinutes
		view.ContentReviewDays = tenant.ContentReviewDays
	}
	view.Configured = view.SyncSLAMinutes != nil || view.PublishSLAMinutes != nil ||
		view.CheckIntervalMinutes != nil || view.ContentReviewDays != nil
	if !view.Configured {
		return view
	}
	// The source names the scope that answered at least one field, which is the
	// question "why is this row judged against a threshold I did not set here".
	if dataset != nil && (dataset.SyncSLAMinutes != nil || dataset.PublishSLAMinutes != nil ||
		dataset.CheckIntervalMinutes != nil || dataset.ContentReviewDays != nil) {
		view.Source = freshnessPolicySourceDataset
		view.Basis = freshnessPolicyDatasetBasis
		view.UpdatedAt = &dataset.UpdatedAt
		view.UpdatedBy = dataset.UpdatedBy
		return view
	}
	view.Source = freshnessPolicySourceTenant
	view.Basis = freshnessPolicyTenantBasis
	if tenant != nil {
		view.UpdatedAt = &tenant.UpdatedAt
		view.UpdatedBy = tenant.UpdatedBy
	}
	return view
}

// tenantValueOf reads one threshold off the tenant row, tolerating a nil row.
func tenantValueOf(tenant *model.FreshnessPolicy, field string) *int {
	if tenant == nil {
		return nil
	}
	switch field {
	case "sync":
		return tenant.SyncSLAMinutes
	case "publish":
		return tenant.PublishSLAMinutes
	case "check":
		return tenant.CheckIntervalMinutes
	case "review":
		return tenant.ContentReviewDays
	}
	return nil
}

// freshnessPolicyForDataset is the two-scope read used by the dataset endpoints.
func (s *Service) freshnessPolicyForDataset(ctx context.Context, tenantID, datasetID string) (FreshnessPolicyView, error) {
	resolver, err := s.freshnessPolicyResolverFor(ctx, tenantID)
	if err != nil {
		return FreshnessPolicyView{}, err
	}
	return resolver.viewFor(datasetID), nil
}

// GetDatasetFreshnessPolicy answers "what is this dataset judged against" without
// building the projection behind it.
func (s *Service) GetDatasetFreshnessPolicy(ctx context.Context, tenantID, datasetID string, actorIDs ...string) (FreshnessPolicyView, error) {
	if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, knowledgeOpsActorID(actorIDs), datasetID); err != nil {
		return FreshnessPolicyView{}, err
	}
	if err := s.datasetForFreshnessPolicy(ctx, tenantID, datasetID); err != nil {
		return FreshnessPolicyView{}, err
	}
	return s.freshnessPolicyForDataset(ctx, tenantID, datasetID)
}

// datasetForFreshnessPolicy refuses a policy write for a dataset the caller cannot
// see: a 404, same as every other dataset route, rather than a saved row pointing
// at an id that was never theirs.
func (s *Service) datasetForFreshnessPolicy(ctx context.Context, tenantID, datasetID string) error {
	link, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	if link == nil {
		return httperr.NotFound("dataset not found")
	}
	return nil
}

// --- SLA readings ----------------------------------------------------------

// slaReading answers one dimension. Three inputs, and each of them alone can force
// `unmeasured`:
//
//	dueAt == nil    there is no threshold (blank), or no anchor to measure from
//	measured false  the dimension's own state is unknown, so a clock proves nothing
//	satisfied true  the promise was kept even though the deadline passed
//
// The last row matters for publication: a revision published three days late is
// published. Calling it `overdue` forever would be a permanent red light on work
// that is done, so `satisfied` wins over the clock.
func slaReading(dueAt *time.Time, now time.Time, measured, satisfied bool) *FreshnessSLAVerdict {
	if dueAt == nil || !measured {
		return &FreshnessSLAVerdict{State: model.SLAUnmeasured}
	}
	if satisfied || !now.After(*dueAt) {
		return &FreshnessSLAVerdict{State: model.SLAWithin}
	}
	minutes := int(now.Sub(*dueAt).Minutes())
	if minutes < 1 {
		minutes = 1
	}
	return &FreshnessSLAVerdict{State: model.SLAOverdue, OverdueMinutes: &minutes}
}

// dueAtFromMinutes is `anchor + threshold`, and nil when either side is missing.
// A zero-valued anchor is treated as missing: a row written before timestamps were
// recorded must not read as "due in 1970".
func dueAtFromMinutes(anchor *time.Time, minutes *int) *time.Time {
	if anchor == nil || minutes == nil || anchor.IsZero() {
		return nil
	}
	due := anchor.Add(time.Duration(*minutes) * time.Minute)
	return &due
}

// dueAtFromDays is the review clock: it starts when the revision reached a reader,
// not when the source changed, because "review this content every N days" is about
// the copy people can use.
func dueAtFromDays(anchor *time.Time, days *int) *time.Time {
	if anchor == nil || days == nil || anchor.IsZero() {
		return nil
	}
	due := anchor.AddDate(0, 0, *days)
	return &due
}

// applyFreshnessSLA fills one source row's due times and its three verdicts, and
// counts them. It never writes a dimension's state: `sla` sits beside `state` (see
// `internal/model/document_freshness.go`).
func applyFreshnessSLA(item *FreshnessSourceItem, view FreshnessPolicyView, now time.Time) {
	observed := item.Timeline.ObservedAt
	reviewAnchor := item.Timeline.PublishedAt
	if reviewAnchor == nil {
		reviewAnchor = observed
	}
	item.SyncSLADueAt = dueAtFromMinutes(observed, view.SyncSLAMinutes)
	item.PublishSLADueAt = dueAtFromMinutes(observed, view.PublishSLAMinutes)
	item.SyncHealth.DueAt = item.SyncSLADueAt
	item.PublicationState.DueAt = item.PublishSLADueAt
	item.Validity.DueAt = dueAtFromDays(reviewAnchor, view.ContentReviewDays)

	item.SyncHealth.SLA = slaReading(
		item.SyncSLADueAt, now,
		item.SyncHealth.State != model.SyncHealthUnknown,
		false,
	)
	item.PublicationState.SLA = slaReading(
		item.PublishSLADueAt, now,
		item.PublicationState.State != model.PublicationFreshnessUnknown,
		item.PublicationState.State == model.PublicationFreshnessUpToDate,
	)
	item.Validity.SLA = slaReading(
		item.Validity.DueAt, now,
		item.Validity.State != model.ContentValidityUnknown,
		item.Validity.State == model.ContentValidityValid,
	)
}

func countSLA(counts *FreshnessSLASummary, item FreshnessSourceItem) {
	countSLADimension := func(target *FreshnessSLACounts, verdict *FreshnessSLAVerdict) {
		if verdict == nil {
			return
		}
		switch verdict.State {
		case model.SLAWithin:
			target.Within++
			target.Measured++
		case model.SLAOverdue:
			target.Overdue++
			target.Measured++
		default:
			target.Unmeasured++
		}
	}
	countSLADimension(&counts.SyncHealth, item.SyncHealth.SLA)
	countSLADimension(&counts.Publication, item.PublicationState.SLA)
	countSLADimension(&counts.Validity, item.Validity.SLA)
}

// --- read / write surfaces -------------------------------------------------

// FreshnessDatasetOverride is one dataset row of the policy settings payload.
type FreshnessDatasetOverride struct {
	DatasetID string `json:"dataset_id"`
	Name      string `json:"name"`
	// Policy is the effective view: what this dataset is judged against right now.
	Policy FreshnessPolicyView `json:"policy"`
	// Own is the row as saved — the fields this dataset pins, and nothing else.
	// Without it an editor cannot tell "inherits 120" from "pins 120", and the
	// first save would turn every inherited threshold into a pin.
	Own FreshnessPolicyInput `json:"own"`
}

// FreshnessPolicySettings is `GET /api/v1/knowledge-freshness/policy`: the
// workspace default plus every dataset that overrides it. The default is resolved
// without any dataset, so "what will a new dataset inherit" is answerable.
type FreshnessPolicySettings struct {
	Tenant    FreshnessPolicyView        `json:"tenant"`
	Overrides []FreshnessDatasetOverride `json:"overrides"`
}

// GetFreshnessPolicySettings reads the tenant default and the overrides.
func (s *Service) GetFreshnessPolicySettings(ctx context.Context, tenantID string) (*FreshnessPolicySettings, error) {
	resolver, err := s.freshnessPolicyResolverFor(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	settings := &FreshnessPolicySettings{
		Tenant:    resolveFreshnessPolicyView(resolver.tenant, nil),
		Overrides: []FreshnessDatasetOverride{},
	}
	if len(resolver.byDataset) == 0 {
		return settings, nil
	}
	datasetIDs := make([]string, 0, len(resolver.byDataset))
	for datasetID := range resolver.byDataset {
		datasetIDs = append(datasetIDs, datasetID)
	}
	links, err := s.Store.ListDatasetLinksByIDs(ctx, tenantID, datasetIDs)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, link := range links {
		names[link.ID] = link.Name
	}
	for _, datasetID := range datasetIDs {
		if _, ok := names[datasetID]; !ok {
			// The dataset is gone but its override row outlived it. Reporting it under
			// its id is honest: hiding it would make the row invisible while it still
			// decides a judgment if the id is ever reused.
			names[datasetID] = ""
		}
		row := resolver.byDataset[datasetID]
		settings.Overrides = append(settings.Overrides, FreshnessDatasetOverride{
			DatasetID: datasetID,
			Name:      names[datasetID],
			Policy:    resolveFreshnessPolicyView(resolver.tenant, row),
			Own: FreshnessPolicyInput{
				SyncSLAMinutes:       row.SyncSLAMinutes,
				PublishSLAMinutes:    row.PublishSLAMinutes,
				CheckIntervalMinutes: row.CheckIntervalMinutes,
				ContentReviewDays:    row.ContentReviewDays,
			},
		})
	}
	sortFreshnessOverrides(settings.Overrides)
	return settings, nil
}

// SaveTenantFreshnessPolicy writes (or clears) the workspace default.
func (s *Service) SaveTenantFreshnessPolicy(ctx context.Context, tenantID string, in FreshnessPolicyInput, actor string) (*FreshnessPolicySettings, error) {
	if err := model.ValidateFreshnessThresholds(in.SyncSLAMinutes, in.PublishSLAMinutes, in.CheckIntervalMinutes, in.ContentReviewDays); err != nil {
		return nil, freshnessPolicyRefusal(err)
	}
	if in.IsEmpty() {
		if _, err := s.Store.DeleteFreshnessPolicy(ctx, tenantID, model.FreshnessScopeTenant, ""); err != nil {
			return nil, err
		}
		return s.GetFreshnessPolicySettings(ctx, tenantID)
	}
	now := time.Now().UTC()
	row := &model.FreshnessPolicy{
		ID:                   id.New(),
		TenantID:             tenantID,
		ScopeType:            model.FreshnessScopeTenant,
		ScopeID:              "",
		SyncSLAMinutes:       in.SyncSLAMinutes,
		PublishSLAMinutes:    in.PublishSLAMinutes,
		CheckIntervalMinutes: in.CheckIntervalMinutes,
		ContentReviewDays:    in.ContentReviewDays,
		UpdatedBy:            actor,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if err := s.Store.UpsertFreshnessPolicy(ctx, row); err != nil {
		return nil, err
	}
	return s.GetFreshnessPolicySettings(ctx, tenantID)
}

// ClearTenantFreshnessPolicy removes the workspace default. Dataset overrides stay:
// a tenant admin deleting the default is not the same act as deleting every
// dataset's own promise, and doing both silently would need a second confirmation
// the caller cannot give here.
func (s *Service) ClearTenantFreshnessPolicy(ctx context.Context, tenantID string) (*FreshnessPolicySettings, error) {
	if _, err := s.Store.DeleteFreshnessPolicy(ctx, tenantID, model.FreshnessScopeTenant, ""); err != nil {
		return nil, err
	}
	return s.GetFreshnessPolicySettings(ctx, tenantID)
}

// SaveDatasetFreshnessPolicy writes (or clears) one dataset's override and returns
// the resolved view, so the caller sees what the dataset will actually be judged
// against instead of just its own row.
func (s *Service) SaveDatasetFreshnessPolicy(ctx context.Context, tenantID, datasetID string, in FreshnessPolicyInput, actor string) (FreshnessPolicyView, error) {
	if err := model.ValidateFreshnessThresholds(in.SyncSLAMinutes, in.PublishSLAMinutes, in.CheckIntervalMinutes, in.ContentReviewDays); err != nil {
		return FreshnessPolicyView{}, freshnessPolicyRefusal(err)
	}
	if err := s.datasetForFreshnessPolicy(ctx, tenantID, datasetID); err != nil {
		return FreshnessPolicyView{}, err
	}
	if in.IsEmpty() {
		if _, err := s.Store.DeleteFreshnessPolicy(ctx, tenantID, model.FreshnessScopeDataset, datasetID); err != nil {
			return FreshnessPolicyView{}, err
		}
		return s.freshnessPolicyForDataset(ctx, tenantID, datasetID)
	}
	now := time.Now().UTC()
	row := &model.FreshnessPolicy{
		ID:                   id.New(),
		TenantID:             tenantID,
		ScopeType:            model.FreshnessScopeDataset,
		ScopeID:              datasetID,
		SyncSLAMinutes:       in.SyncSLAMinutes,
		PublishSLAMinutes:    in.PublishSLAMinutes,
		CheckIntervalMinutes: in.CheckIntervalMinutes,
		ContentReviewDays:    in.ContentReviewDays,
		UpdatedBy:            actor,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if err := s.Store.UpsertFreshnessPolicy(ctx, row); err != nil {
		return FreshnessPolicyView{}, err
	}
	return s.freshnessPolicyForDataset(ctx, tenantID, datasetID)
}

// ClearDatasetFreshnessPolicy removes one dataset's override; the dataset falls
// back to the workspace default, which may itself be unconfigured.
func (s *Service) ClearDatasetFreshnessPolicy(ctx context.Context, tenantID, datasetID string) (FreshnessPolicyView, error) {
	if err := s.datasetForFreshnessPolicy(ctx, tenantID, datasetID); err != nil {
		return FreshnessPolicyView{}, err
	}
	if _, err := s.Store.DeleteFreshnessPolicy(ctx, tenantID, model.FreshnessScopeDataset, datasetID); err != nil {
		return FreshnessPolicyView{}, err
	}
	return s.freshnessPolicyForDataset(ctx, tenantID, datasetID)
}

// freshnessPolicyRefusal turns a field error into the 400 that names the field.
func freshnessPolicyRefusal(err error) error {
	var fieldErr *model.FreshnessPolicyFieldError
	if errors.As(err, &fieldErr) {
		return httperr.BadRequest(httperr.CodeFreshnessPolicyInvalid, fieldErr.Field+": "+fieldErr.Reason)
	}
	return httperr.BadRequest(httperr.CodeFreshnessPolicyInvalid, err.Error())
}

// sortFreshnessOverrides orders by dataset name then id, so the settings payload is
// stable across reads (a list that reorders itself reads as "something changed").
func sortFreshnessOverrides(rows []FreshnessDatasetOverride) {
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0; j-- {
			left, right := rows[j-1], rows[j]
			if left.Name < right.Name || (left.Name == right.Name && left.DatasetID <= right.DatasetID) {
				break
			}
			rows[j-1], rows[j] = right, left
		}
	}
}
