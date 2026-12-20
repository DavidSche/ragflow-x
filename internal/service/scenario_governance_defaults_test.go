package service

import (
	"context"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// TestScenarioPackInstantiationGovernanceStaysUnconfirmed pins E4-T1: the two
// priority scenario packs ship governance defaults, and datasets materialized
// from them keep those fields as unconfirmed suggestions (never a fake
// confirmed), with values readable on the dataset itself.
func TestScenarioPackInstantiationGovernanceStaysUnconfirmed(t *testing.T) {
	svc := newScenarioSeedService(t)
	ctx := context.Background()
	seedPlatformBaseline(t, svc)
	tenant, err := svc.CreateTenant(ctx, "Scenario Governance Tenant")
	if err != nil {
		t.Fatal(err)
	}
	project, err := svc.CreateProject(ctx, tenant.ID, actorID(t, svc), "governance project", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key               string
		domain            string
		reviewIntervalDay int
	}{
		{key: "policy-compliance", domain: "制度合规", reviewIntervalDay: 180},
		{key: "quality-system", domain: "质量体系", reviewIntervalDay: 90},
	} {
		t.Run(tc.key, func(t *testing.T) {
			baseline, err := svc.Store.GetPlatformScenarioTemplateByKey(ctx, tc.key)
			if err != nil || baseline == nil {
				t.Fatalf("baseline %s missing: %v", tc.key, err)
			}
			out, err := svc.InstantiateScenarioTemplate(ctx, tenant.ID, actorID(t, svc), baseline.ID,
				"gov-"+tc.key, UnifiedInstantiateInput{
					AppType: "chat", ProjectID: project.ID, Name: tc.key,
					CreateMissingDatasets: true,
				})
			if err != nil {
				t.Fatal(err)
			}
			if len(out.CreatedDatasetIDs) == 0 {
				t.Fatal("scenario suggestions were not materialized")
			}
			for _, datasetID := range out.CreatedDatasetIDs {
				link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, datasetID)
				if err != nil || link == nil {
					t.Fatalf("dataset link %s: %v", datasetID, err)
				}
				if link.BusinessDomain != tc.domain {
					t.Fatalf("dataset %s business domain = %q, want %q", datasetID, link.BusinessDomain, tc.domain)
				}
				if link.ValidityMode != model.ValidityModeExpires || link.ExpiresAt == nil {
					t.Fatalf("dataset %s validity = %q expires=%v, want suggested expiry", datasetID, link.ValidityMode, link.ExpiresAt)
				}
				origins, err := svc.Store.ListAssetGovernanceOrigins(ctx, tenant.ID, model.GovernanceAssetTypeDataset, datasetID)
				if err != nil {
					t.Fatal(err)
				}
				if len(origins) != 5 {
					t.Fatalf("dataset %s origins = %d, want 5", datasetID, len(origins))
				}
				byField := map[string]model.AssetGovernanceOrigin{}
				for _, origin := range origins {
					if origin.ConfirmationState == model.GovernanceStateConfirmed {
						t.Fatalf("dataset %s field %s must not be confirmed at instantiation", datasetID, origin.Field)
					}
					byField[origin.Field] = origin
					if origin.Field == model.GovernanceFieldOwner {
						continue
					}
					if origin.ConfirmationState != model.GovernanceStateSuggested {
						t.Fatalf("dataset %s field %s state = %q, want suggested", datasetID, origin.Field, origin.ConfirmationState)
					}
					if origin.Source == nil || *origin.Source != model.OriginGovernanceSourceCreator {
						t.Fatalf("dataset %s field %s source = %v, want creator suggestion", datasetID, origin.Field, origin.Source)
					}
					if origin.PolicyVersion != nil {
						t.Fatalf("dataset %s field %s carries policy version without tenant default", datasetID, origin.Field)
					}
				}
				review, ok := byField[model.GovernanceFieldReview]
				if !ok || review.ConfirmationState != model.GovernanceStateSuggested {
					t.Fatalf("dataset %s review origin missing or not suggested", datasetID)
				}
				if link.ReviewIntervalDays == nil || *link.ReviewIntervalDays != tc.reviewIntervalDay {
					t.Fatalf("dataset %s review interval = %v, want %d", datasetID, link.ReviewIntervalDays, tc.reviewIntervalDay)
				}
			}
		})
	}
}
