// Command demo-tenant provisions a clean, repeatable demo workspace for E4
// acceptance (doc/432 E4-T3). It is safe to re-run: the workspace is looked up
// by name, the demo admin by username, and both priority scenario packs are
// instantiated under deterministic Idempotency-Key values so a second run
// replays the same apps/datasets instead of creating duplicates.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/provider"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func main() {
	var (
		configPath = flag.String("config", "", "path to config yaml (defaults to config/config.yaml when present)")
		dsn        = flag.String("dsn", "", "override database with a sqlite DSN (local drills)")
		mockEngine = flag.Bool("mock-engine", false, "use the in-process mock RAGFlow provider (local drills)")
		migrate    = flag.Bool("migrate", true, "apply pending schema migrations before seeding")
		tenantName = flag.String("tenant", "制度质量演示租户", "demo workspace name")
		project    = flag.String("project", "制度与质量示范项目", "demo project name")
		username   = flag.String("username", "demo-admin", "demo workspace administrator")
		password   = flag.String("password", "Demo@12345", "password for a newly created demo administrator")
		email      = flag.String("email", "demo-admin@example.local", "email for a newly created demo administrator")
	)
	flag.Parse()

	cfgPath := *configPath
	if cfgPath == "" {
		if _, err := os.Stat("config/config.yaml"); err == nil {
			cfgPath = "config/config.yaml"
		}
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fatalf("load config: %v", err)
	}
	if *dsn != "" {
		cfg.Database.Driver = "sqlite"
		cfg.Database.DSN = *dsn
	}
	if *mockEngine {
		cfg.RAGFlow.Provider = "mock"
	}

	gdb, err := db.Open(cfg.Database)
	if err != nil {
		fatalf("open database: %v", err)
	}
	if *migrate {
		if err := db.Migrate(gdb); err != nil {
			fatalf("migrate database: %v", err)
		}
	}
	rg, err := provider.NewRAGFlow(cfg.RAGFlow)
	if err != nil {
		fatalf("init ragflow provider: %v", err)
	}
	store := repository.NewStore(gdb)
	jm := jwt.NewManager("e4-demo-tenant-local-secret", 24)
	svc := service.New(store, rg, jm, "e4-demo-tenant-local-key")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// Ensure the platform baseline contains the two E4 priority packs.
	if _, err := svc.EnsureBuiltinScenarioTemplates(ctx, model.PlatformTenantID); err != nil {
		fatalf("ensure builtin scenario templates: %v", err)
	}

	createdTenant := false
	tenant, err := store.GetTenantByName(ctx, *tenantName)
	if err != nil {
		fatalf("lookup workspace: %v", err)
	}
	if tenant == nil {
		t, err := svc.CreateTenant(ctx, *tenantName)
		if err != nil {
			fatalf("create workspace: %v", err)
		}
		tenant = &t
		createdTenant = true
	}

	createdUser := false
	user, err := store.GetUserByUsername(ctx, *username)
	if err != nil {
		fatalf("lookup demo user: %v", err)
	}
	if user == nil {
		u, err := svc.CreateUser(ctx, tenant.ID, model.RolePlatformAdmin, service.CreateUserRequest{
			Username: *username,
			Password: *password,
			Email:    *email,
			Role:     model.RoleTenantAdmin,
		})
		if err != nil {
			fatalf("create demo user: %v", err)
		}
		user = u
		createdUser = true
	} else if user.TenantID != tenant.ID {
		fatalf("username %q already belongs to another workspace (%s)", *username, user.TenantID)
	}

	createdProject := false
	projectRow, err := store.GetProjectByName(ctx, tenant.ID, *project, "")
	if err != nil {
		fatalf("lookup demo project: %v", err)
	}
	if projectRow == nil {
		p, err := svc.CreateProject(ctx, tenant.ID, user.ID, *project, "E4 clean demo workspace")
		if err != nil {
			fatalf("create demo project: %v", err)
		}
		projectRow = p
		createdProject = true
	}

	// Seed one tenant default for sensitivity + validity only. Business domain
	// and review interval stay unset so each pack's own suggestions remain visible.
	defaults, err := store.GetTenantGovernanceDefault(ctx, tenant.ID)
	if err != nil {
		fatalf("lookup governance defaults: %v", err)
	}
	if defaults == nil {
		zero := int64(0)
		sens := model.SensitivityInternal
		mode := "expires"
		days := 365
		reason := "E4 clean demo workspace baseline"
		if _, err := svc.PutGovernanceDefaults(ctx, tenant.ID, user.ID, service.GovernanceDefaultsPutInput{
			ExpectedPolicyVersion: &zero,
			DefaultSensitivity:    &sens,
			DefaultValidityMode:   &mode,
			DefaultValidityDays:   &days,
			Reason:                &reason,
		}); err != nil {
			fatalf("seed governance defaults: %v", err)
		}
	}

	type packSeed struct {
		key        string
		dataset    string
		docName    string
		sourceKey  string
		docContent string
	}
	seeds := []packSeed{
		{
			key: "policy-compliance", dataset: "制度文件",
			docName: "员工考勤与休假管理制度.md", sourceKey: "e4-demo-policy-attendance-v1",
			docContent: "# 员工考勤与休假管理制度\n\n## 第 3 条 适用范围\n本制度适用于公司全体正式员工。\n\n## 第 12 条 审批权限\n连续休假超过 3 个工作日的，须由部门负责人审批；超过 5 个工作日的，须由人力资源负责人复核。\n",
		},
		{
			key: "quality-system", dataset: "质量手册",
			docName: "文件控制程序.md", sourceKey: "e4-demo-quality-document-control-v1",
			docContent: "# 文件控制程序 QP-DC-01\n\n## 4.2 首件检验\n首件检验须记录产品编号、检验项目、实测值、检验员与日期。\n\n## 4.6 批量不合格\n出现批量不合格时，按 QP-NC-02《不合格品控制程序》执行隔离、评审与纠正措施。\n",
		},
	}

	type packResult struct {
		Key          string
		AppID        string
		Replayed     bool
		Datasets     []string
		Uploaded     int
		Domain       string
		ReviewDays   int
		ConfirmedCnt int
	}
	results := make([]packResult, 0, len(seeds))
	for _, seed := range seeds {
		baseline, err := store.GetPlatformScenarioTemplateByKey(ctx, seed.key)
		if err != nil || baseline == nil {
			fatalf("platform template %q missing: %v", seed.key, err)
		}
		var templatePayload struct {
			Governance *service.ScenarioPackGovernance `json:"governance"`
		}
		if err := json.Unmarshal([]byte(baseline.PayloadJSON), &templatePayload); err != nil {
			fatalf("parse template payload %q: %v", seed.key, err)
		}
		// Prepare the primary dataset and wait for its sample document to parse
		// before creating the chat. A real RAGFlow engine refuses to bind any
		// dataset with no parsed chunk (the mock accepts empty datasets, so the
		// old create-missing-datasets path only worked locally).
		existingLink, err := store.GetDatasetLinkByName(ctx, tenant.ID, seed.dataset, "")
		if err != nil {
			fatalf("lookup dataset %q for pack %q: %v", seed.dataset, seed.key, err)
		}
		primaryID := ""
		if existingLink == nil {
			ds, err := svc.CreateDatasetWithActor(ctx, tenant.ID, user.ID, seed.dataset, templatePayload.Governance)
			if err != nil {
				fatalf("create dataset %q for pack %q: %v", seed.dataset, seed.key, err)
			}
			primaryID = ds.ID
		} else {
			primaryID = existingLink.ID
		}
		if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, primaryID, user.ID,
			seed.docName, seed.sourceKey, []byte(seed.docContent)); err != nil {
			// A re-run while the document is already parsing or awaiting review is
			// already seeded; anything else is a real failure.
			var httpErr *httperr.Error
			if !errors.As(err, &httpErr) || httpErr.Code != 40298 {
				fatalf("seed sample document for %q: %v", seed.key, err)
			}
		}
		if rg.Name() != "mock" {
			link, err := store.GetDatasetLink(ctx, tenant.ID, primaryID)
			if err != nil || link == nil {
				fatalf("lookup dataset link %q for parse wait: %v", primaryID, err)
			}
			if err := waitForParsedDocument(ctx, rg, link.RAGFlowDatasetID); err != nil {
				fatalf("wait for sample document parse for %q: %v", seed.key, err)
			}
		}
		out, err := svc.InstantiateScenarioTemplate(ctx, tenant.ID, user.ID, baseline.ID,
			"e4-demo-v1-"+seed.key, service.UnifiedInstantiateInput{
				AppType: "chat", ProjectID: projectRow.ID, Name: baseline.Name,
				DatasetIDs: []string{primaryID},
			})
		if err != nil {
			fatalf("instantiate %q: %v", seed.key, err)
		}
		appID := ""
		if out.Chat != nil {
			appID = out.Chat.ID
		}
		res := packResult{Key: seed.key, AppID: appID, Replayed: out.Replayed}
		res.Datasets = append(res.Datasets, primaryID)
		res.Uploaded = 1
		link, err := store.GetDatasetLink(ctx, tenant.ID, primaryID)
		if err != nil || link == nil {
			fatalf("lookup dataset link %q: %v", primaryID, err)
		}
		res.Domain = link.BusinessDomain
		if link.ReviewIntervalDays != nil {
			res.ReviewDays = *link.ReviewIntervalDays
		}
		origins, err := store.ListAssetGovernanceOrigins(ctx, tenant.ID, model.GovernanceAssetTypeDataset, primaryID)
		if err != nil {
			fatalf("lookup governance origins %q: %v", primaryID, err)
		}
		for _, origin := range origins {
			if origin.ConfirmationState == model.GovernanceStateConfirmed {
				res.ConfirmedCnt++
			}
		}
		results = append(results, res)
	}

	fmt.Printf("tenant_id=%s tenant=%q created_tenant=%v\n", tenant.ID, tenant.Name, createdTenant)
	fmt.Printf("user_id=%s username=%s created_user=%v\n", user.ID, user.Username, createdUser)
	fmt.Printf("project_id=%s project=%q created_project=%v\n", projectRow.ID, projectRow.Name, createdProject)
	for _, res := range results {
		fmt.Printf("pack=%s app_id=%s replayed=%v dataset_id=%s samples=%d governance_domain=%q review_interval_days=%d confirmed_origins=%d\n",
			res.Key, res.AppID, res.Replayed, strings.Join(res.Datasets, ","), res.Uploaded,
			res.Domain, res.ReviewDays, res.ConfirmedCnt)
	}
	fmt.Println("demo_tenant_ready=true")
}

func waitForParsedDocument(ctx context.Context, rg ragflow.Client, datasetID string) error {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		docs, err := rg.ListDocuments(ctx, datasetID)
		if err != nil {
			return fmt.Errorf("list documents: %w", err)
		}
		for _, doc := range docs {
			if doc.ChunkCount > 0 {
				return nil
			}
			if strings.TrimSpace(doc.Status) == "4" {
				return fmt.Errorf("document %q parse failed: %s", doc.Name, strings.TrimSpace(doc.ProgressMsg))
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for a parsed document in dataset %s", datasetID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
