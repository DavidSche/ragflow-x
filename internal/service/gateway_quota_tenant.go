package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

// gatewayTenantBucketEnsureInterval bounds how often the tenant allowance is
// converged from settings. Reading the settings snapshot and writing the bucket
// is two queries a request cannot afford; one convergence per tenant/period per
// minute keeps a settings change effective within that minute, which is the same
// staleness the settings panel already promises for hot-reloaded values.
const gatewayTenantBucketEnsureInterval = time.Minute

// gatewayTenantQuotaLimits is the tenant-dimension monthly allowance from the
// `gateway` settings group (doc/301 §6.5). 0 means unlimited, mirroring
// `report.assurance_monthly_tokens`: it is the default and it keeps a tenant on
// the legacy per-key-only behavior.
type gatewayTenantQuotaLimits struct {
	Tokens   int64
	Requests int64
}

// Unlimited reports whether nothing is configured, i.e. no bucket should be
// converged and the tenant bucket gate stays a no-op.
func (l gatewayTenantQuotaLimits) Unlimited() bool {
	return l.Tokens <= 0 && l.Requests <= 0
}

// gatewayTenantQuotaLimitsOf reads the live settings snapshot. It mirrors
// reportAssuranceSettingsOf so the value a tenant reads in the panel and the
// value it is billed against come from the same row.
func (s *Service) gatewayTenantQuotaLimitsOf(ctx context.Context) (gatewayTenantQuotaLimits, error) {
	revision, err := s.Store.GetCurrentSettingRevision(ctx)
	if err != nil {
		return gatewayTenantQuotaLimits{}, err
	}
	var snapshot map[string]interface{}
	if revision == nil {
		snapshot = defaultSystemSettingsSnapshot()
	} else if err := json.Unmarshal([]byte(revision.SnapshotJSON), &snapshot); err != nil {
		return gatewayTenantQuotaLimits{}, httperr.Internal("invalid system settings snapshot")
	}
	return gatewayTenantQuotaLimitsFromSnapshot(withDefaultSettingGroups(snapshot)), nil
}

// gatewayTenantQuotaLimitsFromSnapshot is the pure half, so a test can state the
// mapping without a database.
func gatewayTenantQuotaLimitsFromSnapshot(snapshot map[string]interface{}) gatewayTenantQuotaLimits {
	group := settingGroup(snapshot, "gateway")
	var limits gatewayTenantQuotaLimits
	if value, ok := settingNumberOf(group, "monthly_tokens"); ok && value > 0 {
		limits.Tokens = int64(value)
	}
	if value, ok := settingNumberOf(group, "monthly_requests"); ok && value > 0 {
		limits.Requests = int64(value)
	}
	return limits
}

// ensureGatewayTenantBucket converges the tenant-dimension bucket for the
// current period from settings, so the bucket gate has something to enforce.
// Without it the gate LOOKED implemented and every tenant was unlimited: the
// preauthorization read a row that only an out-of-band insert could create.
//
// The setting is opt-in, so an unlimited tenant is left untouched rather than
// stamped with an empty bucket — an operator who configured a limit through the
// quota API keeps it. Raising the setting converges the limit without resetting
// the month's consumption (EnsureQuotaBucketLimits is limit-only), and lowering
// it takes effect at the next convergence.
func (s *Service) ensureGatewayTenantBucket(ctx context.Context, tenantID string) error {
	if tenantID == "" {
		return nil
	}
	period := quotaPeriodStart()
	throttleKey := tenantID + "|" + period
	s.bucketEnsureMu.Lock()
	if last, ok := s.bucketLastEnsure[throttleKey]; ok && time.Since(last) < gatewayTenantBucketEnsureInterval {
		s.bucketEnsureMu.Unlock()
		return nil
	}
	// Claim the slot before the queries so concurrent requests collapse into one
	// convergence instead of racing the same UPDATE.
	if s.bucketLastEnsure == nil {
		s.bucketLastEnsure = make(map[string]time.Time)
	}
	s.bucketLastEnsure[throttleKey] = time.Now()
	s.bucketEnsureMu.Unlock()

	err := s.convergeGatewayTenantBucket(ctx, tenantID, period)
	if err != nil {
		// Do not hold a failed attempt for a whole minute: the next request
		// retries, and a persistent failure is reported by the caller (the gate
		// fails closed, exactly like a failed key ledger).
		s.bucketEnsureMu.Lock()
		delete(s.bucketLastEnsure, throttleKey)
		s.bucketEnsureMu.Unlock()
	}
	return err
}

// convergeGatewayTenantBucket performs one settings read and one limit-only
// write. It drops period keys that can no longer be reached so the throttle map
// does not grow with every month.
func (s *Service) convergeGatewayTenantBucket(ctx context.Context, tenantID, period string) error {
	limits, err := s.gatewayTenantQuotaLimitsOf(ctx)
	if err != nil {
		return err
	}
	if limits.Unlimited() {
		logger.Debug("gateway tenant allowance not configured", "tenant_id", tenantID)
		return nil
	}
	if err := s.Store.EnsureQuotaBucketLimits(ctx, tenantID,
		model.QuotaBucketDimensionTenant, tenantID, period, limits.Tokens, limits.Requests); err != nil {
		return err
	}
	s.bucketEnsureMu.Lock()
	for key := range s.bucketLastEnsure {
		if !strings.HasSuffix(key, "|"+period) {
			delete(s.bucketLastEnsure, key)
		}
	}
	s.bucketEnsureMu.Unlock()
	return nil
}
