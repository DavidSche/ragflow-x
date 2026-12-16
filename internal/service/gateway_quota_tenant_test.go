package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// clearBucketEnsureThrottle drops the per-tenant convergence slot so a test can
// move the settings and observe the next convergence instead of waiting out the
// production throttle window.
func clearBucketEnsureThrottle(svc *Service) {
	svc.bucketEnsureMu.Lock()
	svc.bucketLastEnsure = nil
	svc.bucketEnsureMu.Unlock()
}

// ScenarioID: SC-GW-006-4 (doc/301 §6.5). A bucket's request limit used to be
// enforced only when the API key itself carried a request quota: the gate copied
// `key.RequestQuota > 0` into `reserveRequest`, so an unlimited key (the common
// case, and every chat main-path key by default) never incremented
// `pending_requests` and `request_limit` could not bite. Two keys of one tenant
// share the allowance, which is the whole point of a tenant dimension.
func TestTenantRequestLimitBitesForUnlimitedKeys(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	tenantID := "tenant-req-limit"
	seedTenantBucket(t, svc, tenantID, 0, 2)

	first := bucketKey("key-a", tenantID)
	second := bucketKey("key-b", tenantID)
	if first.RequestQuota != 0 || second.RequestQuota != 0 {
		t.Fatal("this test is about keys with no request quota of their own")
	}
	if _, err := svc.PreauthorizeTenantBucketQuota(ctx, first, "req-a1", 10, false, false); err != nil {
		t.Fatalf("first request within the allowance must pass: %v", err)
	}
	res, err := svc.PreauthorizeTenantBucketQuota(ctx, second, "req-b1", 10, false, false)
	if err != nil {
		t.Fatalf("second request (other key, same tenant) must pass: %v", err)
	}
	if res.RemainingRequests != 0 {
		t.Fatalf("remaining requests = %d, want 0 after two of two", res.RemainingRequests)
	}
	_, err = svc.PreauthorizeTenantBucketQuota(ctx, first, "req-a2", 10, false, false)
	he, ok := err.(*httperr.Error)
	if !ok || he.Status != 430 || he.Code != 42931 {
		t.Fatalf("third request must be refused with 430/42931, got err=%v", err)
	}
}

// ScenarioID: SC-GW-006-5 (doc/301 §6.5). `gateway.monthly_tokens` is what makes
// the tenant-dimension bucket reachable at all: before it, the gate read a row
// only an out-of-band insert could create, so every tenant was unlimited and the
// feature was dead code wearing a test.
func TestTenantAllowanceFromSettingsSeedsAndGatesTheBucket(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	current, err := svc.Store.GetCurrentSettingRevision(ctx)
	if err != nil || current == nil {
		t.Fatalf("current revision: %+v err=%v", current, err)
	}
	if _, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
		ExpectedRevision: current.Revision,
		Changes:          map[string]interface{}{"gateway.monthly_tokens": 1000},
		Confirmed:        true,
		Note:             "seed the tenant allowance for the gate test",
	}); err != nil {
		t.Fatalf("update settings: %v", err)
	}
	tenantID := "tenant-allowance"
	key := bucketKey("key-allowance", tenantID)
	raw := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	res, err := svc.PreauthorizeGatewayQuotaWithBucket(ctx, key, raw, "req-allowance-1")
	if err != nil {
		t.Fatalf("preauthorize: %v", err)
	}
	if !res.Enabled {
		t.Fatal("a tenant allowance must enable the bucket gate")
	}
	bucket, err := svc.Store.GetQuotaBucket(ctx, tenantID, model.QuotaBucketDimensionTenant, tenantID, quotaPeriodStart())
	if err != nil {
		t.Fatal(err)
	}
	if bucket == nil || bucket.TokenLimit != 1000 {
		t.Fatalf("tenant bucket = %+v, want token_limit 1000 converged from settings", bucket)
	}
	if res.Remaining < 0 || res.Remaining >= 1000 {
		t.Fatalf("remaining = %d, want the allowance minus the estimate", res.Remaining)
	}
}

// ScenarioID: SC-GW-006-6 (doc/301 §6.5). Convergence is limit-only: raising the
// allowance must not erase the month's consumption, or an admin raising the cap
// would silently hand out a fresh budget.
func TestTenantAllowanceConvergenceKeepsSpentBudget(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	setMonthlyTokens := func(value int) {
		t.Helper()
		current, err := svc.Store.GetCurrentSettingRevision(ctx)
		if err != nil || current == nil {
			t.Fatalf("current revision: %+v err=%v", current, err)
		}
		if _, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
			ExpectedRevision: current.Revision,
			Changes:          map[string]interface{}{"gateway.monthly_tokens": value},
			Confirmed:        true,
			Note:             "converge the tenant allowance",
		}); err != nil {
			t.Fatalf("update settings: %v", err)
		}
		clearBucketEnsureThrottle(svc)
	}
	setMonthlyTokens(1000)
	tenantID := "tenant-converge"
	key := bucketKey("key-converge", tenantID)
	raw := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	if _, err := svc.PreauthorizeGatewayQuotaWithBucket(ctx, key, raw, "req-converge-1"); err != nil {
		t.Fatalf("preauthorize: %v", err)
	}
	svc.FinalizeGatewayQuotaWithBucket(ctx, key, "req-converge-1", 400)

	setMonthlyTokens(5000)
	if _, err := svc.PreauthorizeGatewayQuotaWithBucket(ctx, key, raw, "req-converge-2"); err != nil {
		t.Fatalf("preauthorize after raise: %v", err)
	}
	bucket, err := svc.Store.GetQuotaBucket(ctx, tenantID, model.QuotaBucketDimensionTenant, tenantID, quotaPeriodStart())
	if err != nil {
		t.Fatal(err)
	}
	if bucket == nil {
		t.Fatal("bucket disappeared")
	}
	if bucket.TokenLimit != 5000 {
		t.Fatalf("token_limit = %d, want the raised 5000", bucket.TokenLimit)
	}
	if bucket.TokensUsed != 400 {
		t.Fatalf("tokens_used = %d, want the previously committed 400", bucket.TokensUsed)
	}
}

// The compiled defaults must keep every tenant on the legacy per-key behavior:
// an unconfigured allowance is unlimited, not zero-token.
func TestGatewayTenantAllowanceDefaultsUnlimited(t *testing.T) {
	limits := gatewayTenantQuotaLimitsFromSnapshot(defaultSystemSettingsSnapshot())
	if !limits.Unlimited() {
		t.Fatalf("defaults = %+v, want unlimited", limits)
	}
	limits = gatewayTenantQuotaLimitsFromSnapshot(map[string]interface{}{
		"groups": map[string]interface{}{
			"gateway": map[string]interface{}{"monthly_tokens": 1234, "monthly_requests": 7},
		},
	})
	if limits.Tokens != 1234 || limits.Requests != 7 {
		t.Fatalf("limits = %+v, want 1234 tokens / 7 requests", limits)
	}
}

// ScenarioID: SC-GW-006-7 (doc/301 §6.5). Lowering the allowance back to 0 has to
// release the bucket it created, or "unlimited" becomes a one-way door: the row
// kept its old limit and the tenant stayed capped every month until somebody
// deleted the row by hand (2026-12-16, 151). The reset direction must not invent
// rows either, and must leave the month's consumption readable.
func TestTenantAllowanceClearedFromSettingsReleasesTheBucket(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	setMonthlyRequests := func(value int) {
		t.Helper()
		current, err := svc.Store.GetCurrentSettingRevision(ctx)
		if err != nil || current == nil {
			t.Fatalf("current revision: %+v err=%v", current, err)
		}
		if _, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
			ExpectedRevision: current.Revision,
			Changes:          map[string]interface{}{"gateway.monthly_requests": value},
			Confirmed:        true,
			Note:             "lower the tenant allowance back to unlimited",
		}); err != nil {
			t.Fatalf("update settings: %v", err)
		}
		clearBucketEnsureThrottle(svc)
	}
	tenantID := "tenant-release"
	key := bucketKey("key-release", tenantID)
	raw := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)

	setMonthlyRequests(1)
	if _, err := svc.PreauthorizeGatewayQuotaWithBucket(ctx, key, raw, "req-release-1"); err != nil {
		t.Fatalf("first request within the allowance must pass: %v", err)
	}
	svc.FinalizeGatewayQuotaWithBucket(ctx, key, "req-release-1", 100)
	if _, err := svc.PreauthorizeGatewayQuotaWithBucket(ctx, key, raw, "req-release-2"); err == nil {
		t.Fatal("second request must be refused while the allowance is 1")
	} else if he, ok := err.(*httperr.Error); !ok || he.Code != 42931 {
		t.Fatalf("second request: got %v, want 430/42931", err)
	}

	setMonthlyRequests(0)
	res, err := svc.PreauthorizeGatewayQuotaWithBucket(ctx, key, raw, "req-release-3")
	if err != nil {
		t.Fatalf("clearing the allowance must release the bucket, got %v", err)
	}
	if res.Enabled {
		t.Fatalf("a released bucket must report no quota dimension, got %+v", res)
	}
	bucket, err := svc.Store.GetQuotaBucket(ctx, tenantID, model.QuotaBucketDimensionTenant, tenantID, quotaPeriodStart())
	if err != nil {
		t.Fatal(err)
	}
	if bucket == nil {
		t.Fatal("releasing limits must update the row, not delete the month's history")
	}
	if bucket.TokenLimit != 0 || bucket.RequestLimit != 0 {
		t.Fatalf("bucket limits = %d/%d, want 0/0 (unlimited)", bucket.TokenLimit, bucket.RequestLimit)
	}
	if bucket.RequestsUsed != 1 {
		t.Fatalf("requests_used = %d, want the committed 1 kept as history", bucket.RequestsUsed)
	}

	// A tenant that never had an allowance must not gain a row from the release
	// write: convergence is not allowed to create buckets it did not configure.
	untouched := bucketKey("key-untouched", "tenant-untouched")
	if _, err := svc.PreauthorizeGatewayQuotaWithBucket(ctx, untouched, raw, "req-untouched-1"); err != nil {
		t.Fatalf("unconfigured tenant must stay unlimited: %v", err)
	}
	empty, err := svc.Store.GetQuotaBucket(ctx, "tenant-untouched", model.QuotaBucketDimensionTenant, "tenant-untouched", quotaPeriodStart())
	if err != nil {
		t.Fatal(err)
	}
	if empty != nil {
		t.Fatalf("unconfigured tenant must not gain a bucket row, got %+v", empty)
	}
}

// ScenarioID: SC-GW-006-8 (doc/301 §6.5). Every refusal that has a renewal
// instant says so, and the two ledgers bill the same monthly window, so the
// instant is the same whichever dimension refused.
func TestQuotaResultCarriesTheMonthlyResetInstant(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	seedTenantBucket(t, svc, "tenant-reset", 0, 1)
	key := bucketKey("key-reset", "tenant-reset")
	if _, err := svc.PreauthorizeTenantBucketQuota(ctx, key, "req-reset-1", 10, false, false); err != nil {
		t.Fatalf("first request must pass: %v", err)
	}
	res, err := svc.PreauthorizeTenantBucketQuota(ctx, key, "req-reset-2", 10, false, false)
	if err == nil {
		t.Fatal("second request must be refused")
	}
	if !IsGatewayQuotaExhausted(err) {
		t.Fatalf("a bucket refusal is a monthly-budget refusal, got %v", err)
	}
	wantReset := quotaResetAt()
	if !res.ResetAt.Equal(wantReset) {
		t.Fatalf("ResetAt = %v, want the next UTC month boundary %v", res.ResetAt, wantReset)
	}
	if !wantReset.After(time.Now().UTC()) || wantReset.Sub(time.Now().UTC()) > 32*24*time.Hour {
		t.Fatalf("reset instant %v is not within the next month", wantReset)
	}
	// The ledger being unavailable is not a budget refusal: it has no reset.
	if IsGatewayQuotaExhausted(httperr.New(502, 50239, "quota ledger unavailable")) {
		t.Fatal("a ledger outage must not be reported as an exhausted budget")
	}
}

// ScenarioID: SC-GW-006-9 (doc/301 §6.5). "Unlimited" has two meanings and the
// convergence may only act on one of them: *settings say 0* is the settings
// authority releasing what it imposed, while *no settings revision at all* means
// nobody has spoken — a bucket row in that store was written by another writer
// (a drill, a seed, a future quota API) and is not the convergence's to erase.
func TestTenantBucketWithoutSettingsAuthorityIsNotReleased(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	// No InitializeSystemSettingsFromConfig: this store has no settings revision.
	seedTenantBucket(t, svc, "tenant-seeded", 5000, 3)
	if _, err := svc.PreauthorizeGatewayQuotaWithBucket(ctx, bucketKey("key-seeded", "tenant-seeded"),
		[]byte(`{"messages":[{"role":"user","content":"hello"}]}`), "req-seeded-1"); err != nil {
		t.Fatalf("a seeded allowance must still gate the tenant: %v", err)
	}
	bucket, err := svc.Store.GetQuotaBucket(ctx, "tenant-seeded", model.QuotaBucketDimensionTenant, "tenant-seeded", quotaPeriodStart())
	if err != nil {
		t.Fatal(err)
	}
	if bucket == nil {
		t.Fatal("bucket disappeared")
	}
	if bucket.TokenLimit != 5000 || bucket.RequestLimit != 3 {
		t.Fatalf("bucket limits = %d/%d, want the seeded 5000/3 untouched", bucket.TokenLimit, bucket.RequestLimit)
	}
}
