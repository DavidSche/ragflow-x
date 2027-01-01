// Package router wires middleware and HTTP routes into a Gin engine.
package router

import (
	"path/filepath"
	"time"

	"github.com/gin-gonic/gin"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/docs"
	"github.com/ragflow-x/ragflow-x/internal/handler"
	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/obs"
	"github.com/ragflow-x/ragflow-x/internal/pkg/ratelimit"
	"github.com/ragflow-x/ragflow-x/internal/webfs"
)

// New builds the Gin engine with all routes and middleware applied.
func New(cfg config.Config, h *handler.Handler, limiter ratelimit.Limiter) *gin.Engine {
	gin.SetMode(ginMode(cfg.Server.Mode))

	r := gin.New()
	r.Use(
		middleware.DynamicSecurityHeaders(h.Service.CurrentSecurityConfig),
		middleware.DynamicCORS(h.Service.CurrentSecurityConfig),
		obs.Get().Middleware(),
		middleware.Recovery(),
		middleware.RequestID(cfg.App.RequestIDHeader),
		middleware.RequestLogger(),
		// One body limit cannot serve both: a JSON endpoint is cheap to reject and
		// an upload is not. doc/350 §3: a 30 MiB file used to hit the 25 MiB JSON
		// cap and surface as "file is required". The service owns the arithmetic so
		// the transport limit and the validation limit cannot drift apart.
		middleware.DynamicBodyLimit(func() int64 { return h.Service.EffectiveBodyLimit() }),
	)
	// Only expose the logos subdirectory publicly; the rest of DataDir stays private.
	r.Static("/api/v1/static/logos", filepath.Join(cfg.App.DataDir, "logos"))

	if cfg.Docs.Enabled {
		// doc/310 §13.1: the three resources are security resources, and production
		// requires a platform administrator. Gating lives here, in one place, rather
		// than being inferred from the server mode.
		docsGroup := r.Group("/")
		if cfg.Docs.RequireAdmin {
			docsGroup.Use(middleware.Auth(h.Service.JWT, h.Service), middleware.PlatformAdminOnly())
		}
		docsGroup.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))
		docsGroup.GET("/docs/openapi.json", func(c *gin.Context) {
			c.Data(200, "application/json; charset=utf-8", docs.OpenAPISpecJSON)
		})
		docsGroup.GET("/docs/openapi.yaml", func(c *gin.Context) {
			c.Data(200, "application/yaml; charset=utf-8", docs.OpenAPISpecYAML)
		})
	}
	if cfg.Observability.MetricsEnabled {
		r.GET(cfg.Observability.MetricsPath, middleware.DynamicMetricsAuth(func() (string, []string) {
			observability := h.Service.CurrentObservabilityConfig()
			return observability.MetricsToken, observability.MetricsAllowCIDRs
		}), obs.Get().MetricsHandler())
	}
	if limiter == nil {
		limiter = ratelimit.NewMemory()
	}

	api := r.Group("/api/v1")

	api.GET("/health", h.Health)
	api.GET("/healthz", h.Health)
	api.GET("/readyz", h.Ready)
	// Stays public (the login page loads it before any session exists), but
	// resolves identity when a token is present so a signed-in shell gets its own
	// workspace brand instead of the platform one (doc/414 §5.4).
	api.GET("/branding/public", middleware.OptionalAuth(h.Service.JWT), h.PublicBranding)

	auth := api.Group("/auth")
	auth.POST("/login", h.Login)
	auth.POST("/refresh", h.Refresh)
	auth.POST("/logout", h.Logout)
	auth.GET("/oidc/status", h.OIDCStatus)
	auth.GET("/oidc/start", middleware.RateLimit(limiter, middleware.ClientIPKey, 30, time.Minute), h.OIDCStart)
	auth.GET("/oidc/callback", middleware.RateLimit(limiter, middleware.ClientIPKey, 30, time.Minute), h.OIDCCallback)

	setup := api.Group("/system/setup")
	setup.GET("/status", h.SetupStatus)
	setup.POST("/admin", middleware.RateLimit(limiter, middleware.ClientIPKey, int64(cfg.Setup.RateLimitPerMin), time.Minute), h.SetupAdmin)
	setup.POST("/preflight", middleware.RateLimit(limiter, middleware.ClientIPKey, int64(cfg.Setup.RateLimitPerMin), time.Minute), h.Preflight)
	setup.GET("/public-key", h.SetupPublicKey)
	setup.POST("/apply", middleware.RateLimit(limiter, middleware.ClientIPKey, int64(cfg.Setup.RateLimitPerMin), time.Minute), h.SetupApply)

	api.POST("/system/settings/runtime/report",
		middleware.RateLimit(limiter, middleware.ClientIPKey, int64(cfg.Setup.RateLimitPerMin), time.Minute),
		middleware.RuntimeReportAuth(h.Service.CurrentRuntimeReportToken),
		h.ReportRuntimeSettingState,
	)

	wecom := api.Group("/im/wecom")
	wecom.GET("/callback", middleware.RateLimit(limiter, middleware.ClientIPKey, 120, time.Minute), h.WeComCallback)
	wecom.POST("/callback", middleware.RateLimit(limiter, middleware.ClientIPKey, 120, time.Minute), h.WeComCallback)

	feishu := api.Group("/im/feishu")
	feishu.POST("/callback", middleware.RateLimit(limiter, middleware.ClientIPKey, 120, time.Minute), h.FeishuCallback)

	dingtalk := api.Group("/im/dingtalk")
	dingtalk.POST("/callback", middleware.RateLimit(limiter, middleware.ClientIPKey, 120, time.Minute), h.DingTalkCallback)

	// Agent webhook trigger: every method, no ragflow-x auth.
	//
	// Deliberately outside the authenticated group. The engine authenticates a
	// production webhook with the per-user capability in `?credential=` and puts
	// the route outside its own auth middleware for exactly that reason; a
	// session check here would answer 401 before the engine's credential was
	// ever consulted, and no external system holds a ragflow-x session.
	//
	// Six verbs, matching the engine's `registerAnyMethod`; the canvas's own
	// `methods` list is what decides which ones it accepts.
	agentWebhook := api.Group("/agents")
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"} {
		agentWebhook.Handle(method, "/:id/webhook", h.AgentWebhookTrigger)
	}

	// One-click digest unsubscribe (doc/develop/419 row 6, G13): the link in a
	// digest email has to work from a mail client that has never logged in, so it
	// sits outside the authenticated group like the IM callbacks above. The
	// capability is the token itself — there is no session to check.
	api.GET("/notifications/unsubscribe/:token",
		middleware.RateLimit(limiter, middleware.ClientIPKey, 30, time.Minute),
		h.UnsubscribeNotifications,
	)

	protected := api.Group("/")
	protected.Use(middleware.DynamicCookieCSRF(func() []string {
		return h.Service.CurrentSecurityConfig().AllowedOrigins
	}))
	protected.Use(middleware.Auth(h.Service.JWT, h.Service))
	protected.Use(middleware.RBAC(h.Service, accessRules(h.Service)))
	{
		protected.GET("/conversation/assistants", h.ListConversationAssistants)
		protected.GET("/conversation/welcome", h.ConversationWelcome)
		protected.PUT("/conversation/assistants/:kind/:targetId", h.UpdateConversationAssistant)
		protected.PUT("/conversation/assistants/:kind/:targetId/governance", h.UpdateConversationAssistantGovernance)
		handler.RegisterReleaseGovernanceRoutes(protected, h)
		handler.RegisterAssistantReleaseRoutes(protected, h)
		handler.RegisterTemplateInstanceRoutes(protected, h)
		handler.RegisterParserPolicyRoutes(protected, h)
		handler.RegisterToolRoutingRoutes(protected)
		handler.RegisterQueryTemplateRoutes(protected)
		handler.RegisterKnowledgeStrategyRoutes(protected)
		handler.RegisterKnowledgeCompilationRoutes(protected)
		handler.RegisterMemoryPolicyRoutes(protected)
		handler.RegisterConversationContextRoutes(protected)
		handler.RegisterEvidenceSnapshotRoutes(protected)
		handler.RegisterOutboxEventRoutes(protected)
		handler.RegisterEvalCaseEvidenceRoutes(protected)
		handler.RegisterKnowledgeQualityRoutes(protected)
		handler.RegisterLogicalDocumentRoutes(protected)
		handler.RegisterPublishIntentRoutes(protected)
		handler.RegisterPublishAttemptRoutes(protected)
		handler.RegisterFreshnessRoutes(protected)
		handler.RegisterChangeEventRoutes(protected)
		handler.RegisterSourceIdentityRoutes(protected)
		handler.RegisterDBConnectionRoutes(protected)
		handler.RegisterReportRoutes(protected)
		protected.POST("/conversation/route", h.RouteConversation)
		protected.POST("/conversation/route/:routeId/select", h.SelectRouteCandidate)
		protected.POST("/conversation/route-selections/:routeSelectionId/bootstrap", h.BootstrapRouteSelection)
		protected.POST("/conversation/routing/evaluations", h.RunRouteEvaluation)
		protected.GET("/conversation/routing/evaluations", h.ListRouteEvaluationRuns)
		protected.GET("/conversation/routing/evaluations/:runId", h.GetRouteEvaluationRun)
		protected.GET("/conversation/routing/policy", h.GetTenantRoutePolicy)
		protected.PUT("/conversation/routing/policy", h.SetTenantRoutePolicy)
		protected.GET("/auth/me", h.Me)
		protected.GET("/branding", h.GetBranding)
		protected.PUT("/branding", h.SetBranding)
		protected.POST("/branding/logo", h.UploadBrandingLogo)
		protected.GET("/tenants", h.ListTenants)
		protected.GET("/tenants/export", h.ExportTenants)
		protected.POST("/tenants", h.CreateTenant)
		protected.PUT("/tenants/status", h.BatchUpdateTenantStatus)
		protected.PUT("/tenants/:id", h.UpdateTenant)
		protected.DELETE("/tenants/:id", h.DeleteTenant)
		protected.GET("/teams", h.ListTeams)
		protected.GET("/teams/:id", h.GetTeam)
		protected.POST("/teams", h.CreateTeam)
		protected.PUT("/teams/:id", h.UpdateTeam)
		protected.DELETE("/teams/:id", h.DeleteTeam)
		protected.GET("/teams/:id/users", h.ListTeamUsers)
		protected.POST("/teams/:id/users", h.AddTeamUser)
		protected.DELETE("/teams/:id/users/:userId", h.RemoveTeamUser)
		protected.GET("/projects", h.ListProjects)
		protected.GET("/teams/:id/projects", h.ListTeamProjects)
		protected.PUT("/teams/:id/projects", h.BindTeamProjects)
		protected.POST("/projects", h.CreateProject)
		protected.GET("/projects/:id", h.GetProject)
		protected.PUT("/projects/:id", h.UpdateProject)
		protected.DELETE("/projects/:id", h.DeleteProject)
		protected.GET("/projects/:id/users", h.ListProjectUsers)
		protected.POST("/projects/:id/users", h.AddProjectUser)
		protected.DELETE("/projects/:id/users/:userId", h.RemoveProjectUser)
		protected.GET("/projects/:id/datasets", h.GetProjectDatasets)
		protected.PUT("/projects/:id/datasets", h.BindProjectDatasets)
		protected.GET("/projects/:id/teams", h.GetProjectTeams)
		protected.PUT("/projects/:id/teams", h.BindProjectTeams)
		protected.GET("/datasets", h.ListAllDatasets)
		protected.GET("/datasets/model-options", h.GetDatasetModelOptions)
		protected.GET("/datasets/:id", h.GetDataset)
		protected.POST("/datasets/:id/retrieval-test", h.TestDatasetRetrieval)
		protected.GET("/datasets/:id/graph", h.GetDatasetGraph)
		protected.DELETE("/datasets/:id", h.DeleteDataset)
		protected.PUT("/datasets/:id", h.UpdateDataset)
		protected.GET("/datasets/export", h.ExportDatasets)
		protected.DELETE("/datasets", h.DeleteDatasets)
		protected.PUT("/datasets/:id/project", h.BindDatasetProject)
		protected.GET("/datasets/:id/config", h.GetDatasetConfig)
		protected.PUT("/datasets/:id/config", h.UpdateDatasetConfig)
		// The parse profile is the single repair channel for scenario capability
		// checks (doc/276 §7.4): the read side exists because the repair panel must
		// show the current profile and the shared-usage pre-check before writing.
		protected.GET("/datasets/:id/parse-profile", h.GetDatasetParseProfile)
		protected.POST("/datasets/:id/parse-profile", h.ApplyDatasetParseProfile)
		protected.POST("/datasets", h.CreateDataset)
		protected.GET("/datasets/:id/documents", h.ListDocuments)
		protected.POST("/datasets/:id/documents", h.UploadDocument)
		protected.GET("/datasets/:id/incremental", h.ListIncrementalLedger)
		protected.GET("/datasets/:id/incremental/removed", h.ListRemovedIncrementalSources)
		protected.POST("/datasets/:id/incremental/scan", h.ApplyIncrementalSourceBatch)
		// doc/306 §8.6: the tombstone's counterpart. Same execute/document permission as
		// the scan that produced the tombstone — restoring is re-observing the source,
		// not governing deletion.
		protected.POST("/datasets/:id/incremental/restore", h.RestoreIncrementalSource)
		protected.POST("/datasets/:id/parse", h.ParseDocuments)
		protected.POST("/datasets/:id/documents/stop", h.StopDocuments)
		protected.DELETE("/datasets/:id/documents", h.DeleteDocuments)
		protected.POST("/datasets/:id/documents/status", h.SetDocumentsStatus)
		protected.POST("/datasets/:id/tombstones/purge", h.PurgeDatasetTombstones)
		protected.GET("/knowledge-tags", h.ListKnowledgeTags)
		protected.POST("/knowledge-tags", h.CreateKnowledgeTag)
		protected.PUT("/knowledge-tags/:id", h.UpdateKnowledgeTag)
		protected.DELETE("/knowledge-tags/:id", h.DeleteKnowledgeTag)
		protected.GET("/knowledge-tags/:id/datasets", h.ListKnowledgeTagDatasets)
		protected.GET("/datasets/:id/tags", h.GetDatasetTags)
		protected.PUT("/datasets/:id/tags", h.SetDatasetTags)
		protected.GET("/datasets/:id/documents/:docId/tags", h.GetDocumentTags)
		protected.PUT("/datasets/:id/documents/:docId/tags", h.SetDocumentTags)
		protected.PUT("/datasets/:id/documents/:docId/metadata", h.UpdateDocumentMetadata)
		protected.GET("/datasets/:id/documents/:docId/governance", h.GetDocumentGovernance)
		protected.PUT("/datasets/:id/documents/:docId/governance", h.SetDocumentGovernance)
		protected.POST("/datasets/:id/documents/:docId/governance/:decision", h.ApproveDocumentGovernance)
		protected.DELETE("/datasets/:id/documents/:docId/governance", h.DeleteDocumentGovernance)
		protected.GET("/documents/governance", h.ListDocumentGovernance)
		protected.GET("/users/:id/clearance", h.GetUserClearance)
		protected.PUT("/users/:id/clearance", h.SetUserClearance)
		// T1 governance dictionary + schema registry (doc/224 §2.2).
		protected.GET("/governance/dictionary", h.ListGovernanceDictionary)
		protected.POST("/governance/dictionary", h.CreateGovernanceDictionaryEntry)
		protected.POST("/governance/dictionary/:id/:decision", h.DecideGovernanceDictionaryEntry)
		protected.DELETE("/governance/dictionary/:id", h.DeleteGovernanceDictionaryEntry)
		protected.GET("/governance/schemas", h.ListGovernanceSchemas)
		protected.GET("/governance/schemas/:id", h.GetGovernanceSchema)
		protected.POST("/governance/schemas", h.CreateGovernanceSchema)
		protected.PUT("/governance/schemas/:id", h.UpdateGovernanceSchema)
		protected.DELETE("/governance/schemas/:id", h.DeleteGovernanceSchema)
		protected.POST("/datasets/:id/governance/auto-project", h.AutoProjectGovernance)
		protected.GET("/datasets/:id/documents/:docId/chunks", h.ListDocumentChunks)
		protected.POST("/datasets/:id/documents/:docId/chunks", h.AddDocumentChunk)
		protected.PUT("/datasets/:id/documents/:docId/chunks/:chunkId", h.UpdateDocumentChunk)
		protected.GET("/datasets/:id/documents/:docId/preview", h.PreviewDocument)
		protected.DELETE("/datasets/:id/documents/:docId/chunks", h.DeleteDocumentChunks)
		protected.PATCH("/datasets/:id/documents/:docId/chunks", h.SetDocumentChunksAvailable)
		protected.GET("/dashboard", h.Dashboard)
		// DataScope (doc/450 §3.2): every write route submits a shared approval and
		// the DataScope approval executor applies the matching service entry. The
		// handlers bind and authorize only; no policy rule is duplicated here.
		protected.POST("/data-scope/activation-requests", h.RequestDataScopeActivation)
		protected.POST("/data-scope/grant-requests", h.RequestDataScopeGrant)
		protected.POST("/data-scope/grants/:id/revoke-requests", h.RequestDataScopeRevoke)
		protected.POST("/data-scope/capability-requests", h.RequestDataScopeCapability)
		protected.POST("/data-scope/passthrough-exception-requests", h.RequestDataScopePassthroughException)
		protected.POST("/data-scope/emergency-exception-requests", h.RequestDataScopeEmergencyException)
		protected.POST("/data-scope/policy-input-changes", h.NotifyDataScopePolicyInputChanged)
		protected.POST("/data-scope/purge-expired", h.PurgeExpiredDataScopeFacts)
		protected.GET("/data-scope/decisions/:requestId/explanation", h.ExplainDataScopeDecision)
		protected.PUT("/data-scope/mode", h.ChangeDataScopeMode)
		protected.GET("/data-scope/diagnostics", h.GetDataScopeDiagnostics)
		protected.GET("/data-scope/unresolved-assistants", h.ListDataScopeUnresolvedAssistants)
		protected.GET("/conversation-ops/summary", h.ConversationOpsSummary)
		protected.GET("/conversation-ops/sessions", h.ConversationOpsSessions)
		protected.GET("/conversation-ops/sessions/export", h.ConversationOpsExport)
		protected.GET("/conversation-ops/sessions/:sessionId", h.ConversationOpsSessionDetail)
		protected.GET("/knowledge-ops", h.KnowledgeOpsSummary)
		protected.GET("/knowledge-ops/top-queries", h.KnowledgeOpsTopQueries)
		protected.GET("/knowledge-ops/answer-quality", h.KnowledgeOpsAnswerQuality)
		protected.POST("/knowledge-ops/citation-audit", h.TriggerChatCitationAudit)
		protected.GET("/knowledge-ops/citation-audit/runs", h.ChatCitationAuditRuns)
		protected.GET("/knowledge-ops/citation-audit/runs/:runId/findings", h.ChatCitationAuditFindings)
		protected.POST("/knowledge-ops/samples/run", h.RunQualitySamples)
		protected.GET("/knowledge-ops/samples/batches", h.ListQualitySampleBatches)
		protected.GET("/knowledge-ops/samples/batches/:batchId/items", h.ListQualitySampleItems)
		protected.POST("/knowledge-ops/samples/items/:itemId/review", h.ReviewQualitySampleItem)
		protected.POST("/knowledge-ops/samples/items/:itemId/assign", h.AssignQualitySampleItem)
		protected.POST("/knowledge-ops/samples/items/:itemId/convert", h.ConvertQualitySampleToEvalCase)
		protected.GET("/knowledge-ops/weekly-reports", h.ListWeeklyQualityReports)
		protected.POST("/knowledge-ops/weekly-reports/generate", h.GenerateWeeklyQualityReport)
		protected.GET("/knowledge-ops/weekly-reports/:reportId", h.GetWeeklyQualityReport)
		protected.GET("/knowledge-ops/events", h.KnowledgeOpsEvents)
		protected.GET("/knowledge-ops/events/:id/localization", h.KnowledgeOpsFeedbackLocalization)
		protected.PATCH("/knowledge-ops/events/:id/review", h.ReviewKnowledgeOpsEvent)
		protected.POST("/knowledge-ops/trace-runs", h.CreateTraceRun)
		protected.GET("/knowledge-ops/trace-runs", h.ListTraceRuns)
		protected.GET("/knowledge-ops/trace-runs/:id", h.GetTraceRun)
		protected.GET("/knowledge-ops/metrics-contract", h.MetricsContract)
		protected.GET("/knowledge-ops/compilation/recovery", h.ListCompilationRecovery)
		protected.POST("/knowledge-ops/compilation/runs/:runId/recovery-probe", h.ProbeCompilationRecoveryRun)
		protected.POST("/knowledge-ops/compilation/runs/:runId/recovery-approval", h.RequestCompilationRecoveryApproval)
		protected.GET("/knowledge-tasks", h.ListKnowledgeTasks)
		protected.POST("/knowledge-tasks", h.CreateKnowledgeTask)
		protected.GET("/knowledge-tasks/summary", h.KnowledgeTaskSummary)
		protected.GET("/knowledge-tasks/:id", h.GetKnowledgeTask)
		protected.PATCH("/knowledge-tasks/:id", h.UpdateKnowledgeTask)
		protected.POST("/knowledge-tasks/:id/retrieval-test", h.RunKnowledgeTaskRetrievalTest)
		protected.GET("/workbench/recent-sessions", h.RecentCrossAppSessions)
		protected.GET("/tasks/jobs", h.ListJobs)
		protected.GET("/tasks", h.ListTasks)
		protected.DELETE("/tasks", h.DeleteTasks)
		protected.POST("/tasks/sync", h.SyncTasks)
		protected.GET("/usage", h.Usage)
		protected.GET("/usage/filter-options", h.UsageFilterOptions)
		protected.GET("/usage/details", h.UsageDetail)
		protected.GET("/usage/attribution", h.OperationalAttribution)
		protected.GET("/usage/export", h.ExportUsageReport)
		// GW-3 / T21: the daily four-ledger billing check. The tenant-facing read
		// surface is under `/usage` (it is a usage question), while the on-demand run
		// is under `/system` because it walks every tenant's ledgers.
		// E147: the metering gap itself — served requests whose books never landed —
		// next to the usage reads it invalidates.
		protected.GET("/usage/metering", h.GatewayMeteringHealth)
		protected.GET("/usage/reconcile", h.GatewayBillingReconcileRuns)
		protected.GET("/usage/reconcile/:runId/findings", h.GatewayBillingReconcileFindings)
		protected.GET("/audit", h.ListAudits)
		protected.GET("/audit/export", h.ExportAudits)
		protected.GET("/audit/anchors", h.ListAuditAnchors)
		protected.GET("/audit/verify", h.VerifyAuditChain)
		protected.POST("/audit/repair", h.RepairAuditChain)
		protected.GET("/system/health", h.SystemHealth)
		protected.GET("/alerts", h.ListAlerts)
		protected.GET("/alerts/deliveries", h.ListAlertDeliveries)
		protected.POST("/alerts/:id/deliveries/:channel/retry", h.RetryAlertDelivery)
		protected.POST("/alerts/:id/read", h.MarkAlertRead)
		protected.POST("/alerts/:id/claim", h.ClaimAlert)
		// Grading-driven routing policies (doc/develop/419 row 11, G8 in doc/412).
		// The egress-class route lives beside them because it is the other half
		// of the same chain ("may this request leave the deployment at all?").
		protected.GET("/sensitivity-routing/policies", h.ListSensitivityRoutingPolicies)
		protected.POST("/sensitivity-routing/policies", h.SaveSensitivityRoutingPolicy)
		protected.DELETE("/sensitivity-routing/policies/:sensitivity", h.DeleteSensitivityRoutingPolicy)
		protected.PUT("/model-providers/:id/egress-class", h.SetModelProviderEgressClass)
		// User-level notification centre (doc/develop/419 row 6, G13 in doc/412).
		// Every route is scoped to the calling user; the inbox has no tenant-wide
		// "read everyone's" endpoint by design.
		protected.GET("/notifications", h.ListNotifications)
		protected.GET("/notifications/unread-count", h.UnreadNotificationCount)
		protected.POST("/notifications/:id/read", h.MarkNotificationRead)
		protected.POST("/notifications/read-all", h.MarkAllNotificationsRead)
		protected.GET("/notifications/subscriptions", h.GetNotificationSubscriptions)
		protected.PUT("/notifications/subscriptions", h.SaveNotificationSubscriptions)
		protected.GET("/system/capabilities", h.ListSystemCapabilities)
		protected.POST("/system/capabilities/verify", h.VerifySystemCapabilities)
		protected.GET("/system/config", h.SystemConfigView)
		protected.GET("/system/config/public-key", h.SystemConfigPublicKey)
		protected.POST("/system/config/preflight", h.SystemConfigPreflight)
		protected.POST("/system/config/apply", h.SystemConfigApply)
		protected.GET("/system/ragflow/sync/settings", h.ResourceSyncSettingView)
		protected.PATCH("/system/ragflow/sync/settings", h.ResourceSyncSettingUpdate)
		protected.GET("/system/ragflow/sync/mappings", h.ListResourceSyncTenantMappings)
		protected.POST("/system/ragflow/sync/mappings", h.UpsertResourceSyncTenantMapping)
		protected.DELETE("/system/ragflow/sync/mappings/:externalTenantId", h.DeleteResourceSyncTenantMapping)
		protected.POST("/system/ragflow/sync/scan", h.ScanResourceSync)
		protected.GET("/system/ragflow/sync/runs", h.ListResourceSyncRuns)
		protected.GET("/system/ragflow/sync/runs/:id", h.GetResourceSyncRun)
		protected.GET("/system/ragflow/sync/runs/:id/items", h.ListResourceSyncRunItems)
		protected.POST("/system/ragflow/sync/runs/:id/import", h.ImportResourceSync)
		protected.POST("/system/ragflow/sync/runs/:id/assign", h.AssignResourceSyncItems)
		protected.POST("/system/ragflow/sync/reconcile", h.ReconcileResourceSync)
		protected.POST("/system/usage/reconcile", h.ReconcileGatewayBilling)
		protected.GET("/system/ragflow/sync/resources", h.ListResourceSyncResources)
		protected.GET("/system/ragflow/sync/relink/tenant-options", h.ListResourceSyncRelinkTenantOptions)
		protected.GET("/system/ragflow/sync/relink/resource-options", h.ListResourceSyncRelinkResourceOptions)
		protected.GET("/system/ragflow/sync/resources/:type/:externalTenantId/:id/versions", h.ListResourceBindingVersions)
		protected.GET("/system/ragflow/sync/artifacts/:id", h.GetResourceSyncArtifact)
		protected.POST("/system/ragflow/sync/resources/:type/:externalTenantId/:id/relink", h.RelinkResourceSync)
		protected.POST("/system/ragflow/sync/resources/:type/:externalTenantId/:id/conflicts/resolve", h.ResolveResourceSyncConflict)
		protected.GET("/system/settings", h.SystemSettingsView)
		protected.PATCH("/system/settings", h.SystemSettingsUpdate)
		protected.GET("/system/settings/revisions", h.ListSystemSettingRevisions)
		protected.GET("/system/settings/revisions/:id", h.GetSystemSettingRevision)
		protected.POST("/system/settings/revisions/:id/rollback", h.RollbackSystemSettingRevision)
		protected.POST("/system/settings/secrets/:key", h.UpdateSystemSettingSecret)
		protected.GET("/users", h.ListUsers)
		protected.POST("/users", h.CreateUser)
		protected.PUT("/users/:id/status", h.SetUserStatus)
		protected.PUT("/users/:id", h.UpdateUserProfile)
		protected.PUT("/users/:id/role", h.AssignRole)
		protected.DELETE("/users/:id", h.DeleteUser)
		protected.GET("/roles", h.ListRoles)
		protected.GET("/roles/permission-catalog", h.GetPermissionCatalog)
		protected.POST("/roles", h.CreateRole)
		protected.PUT("/roles/:id", h.UpdateRole)
		protected.DELETE("/roles/:id", h.DeleteRole)
		protected.GET("/roles/:id/permissions", h.GetRolePermissions)
		protected.POST("/chat/completions", h.UserChatCompletion)
		protected.POST("/chat/upload", h.UploadChatFile)
		protected.GET("/chat/reference", h.ChatChunk)
		protected.GET("/chat/document/chunks", h.ChatDocChunks)
		protected.GET("/chat/document/preview", h.ChatDocPreview)
		protected.GET("/chat/image", h.ChatImage)
		protected.POST("/chat/feedback", h.ChatFeedback)
		protected.GET("/chat/:id/references", h.ChatReferences)
		protected.GET("/chats", h.ListChats)
		protected.GET("/chats/model-options", h.GetChatModelOptions)
		protected.POST("/chats/batch-status", h.BatchUpdateChatStatus)
		protected.POST("/chats", h.CreateChat)
		protected.DELETE("/chats", h.BatchDeleteChats)
		protected.GET("/chats/:id", h.GetChat)
		protected.GET("/chats/:id/usage", h.ChatUsage)
		protected.GET("/chats/:id/config", h.GetChatConfig)
		protected.PUT("/chats/:id", h.UpdateChat)
		protected.DELETE("/chats/:id", h.DeleteChat)
		protected.GET("/chats/:id/sessions", h.ListChatSessions)
		protected.POST("/chats/:id/sessions", h.CreateChatSession)
		protected.GET("/chats/:id/sessions/:sessionId", h.GetChatSession)
		protected.GET("/chats/:id/sessions/:sessionId/messages", h.ListChatSessionMessages)
		protected.PATCH("/chats/:id/sessions/:sessionId", h.UpdateChatSession)
		protected.DELETE("/chats/:id/sessions/:sessionId", h.DeleteChatSession)
		protected.DELETE("/chats/:id/sessions", h.DeleteChatSessions)
		protected.GET("/search-apps", h.ListSearchApps)
		protected.GET("/search-apps/dataset-options", h.SearchAppDatasetOptions)
		protected.POST("/search-apps", h.CreateSearchApp)
		protected.GET("/search-apps/model-options", h.SearchAppModelOptions)
		protected.GET("/search-apps/:id", h.GetSearchApp)
		protected.PUT("/search-apps/:id", h.UpdateSearchApp)
		protected.GET("/search-apps/:id/config", h.GetSearchAppConfig)
		protected.DELETE("/search-apps/:id", h.DeleteSearchApp)
		protected.POST("/search-apps/:id/completion", h.SearchAppCompletion)
		protected.POST("/search-apps/:id/completion/stream", h.StreamSearchAppCompletion)
		protected.GET("/memories", h.ListMemories)
		protected.GET("/memories/model-options", h.MemoryModelOptions)
		protected.POST("/memories", h.CreateMemory)
		protected.GET("/memories/:id", h.GetMemory)
		protected.GET("/memories/:id/config", h.GetMemoryConfig)
		protected.PUT("/memories/:id", h.UpdateMemory)
		protected.DELETE("/memories/:id", h.DeleteMemory)
		protected.GET("/memories/:id/messages", h.ListMemoryMessages)
		protected.POST("/memories/:id/messages", h.AddMemoryMessage)
		protected.GET("/memories/:id/messages/search", h.SearchMemoryMessages)
		protected.POST("/memories/:id/governed-search", h.SearchGovernedMemory)
		protected.GET("/memories/:id/messages/:messageId/content", h.GetMemoryMessageContent)
		protected.PUT("/memories/:id/messages/:messageId", h.UpdateMemoryMessageStatus)
		protected.DELETE("/memories/:id/messages/:messageId", h.DeleteMemoryMessage)
		protected.POST("/memories/:id/messages/:messageId/compliance-delete", h.ComplianceDeleteMemoryMessage)
		protected.GET("/agents", h.ListAgents)
		protected.POST("/agents", h.CreateAgent)
		protected.GET("/agents/authoring-options", h.AgentAuthoringOptions)
		protected.POST("/agents/validate", h.ValidateAgentDSL)
		protected.GET("/agents/:id", h.GetAgent)
		protected.GET("/agents/:id/detail", h.GetAgentDetail)
		protected.GET("/agents/:id/validation", h.AgentValidation)
		protected.PUT("/agents/:id", h.UpdateAgent)
		protected.POST("/agents/:id/publish", h.PublishAgent)
		protected.DELETE("/agents/:id", h.DeleteAgent)
		protected.GET("/agents/:id/versions", h.ListAgentVersions)
		protected.GET("/agents/:id/versions/:versionId", h.GetAgentVersion)
		protected.POST("/agents/:id/versions/:versionId/rollback", h.RollbackAgentVersion)
		protected.GET("/agents/:id/sessions", h.ListAgentSessions)
		protected.POST("/agents/:id/sessions", h.CreateAgentSession)
		protected.GET("/agents/:id/sessions/:sessionId", h.GetAgentSession)
		protected.GET("/agents/:id/sessions/:sessionId/messages", h.ListAgentSessionMessages)
		protected.DELETE("/agents/:id/sessions/:sessionId", h.DeleteAgentSession)
		protected.POST("/agents/:id/upload", h.UploadAgentFile)
		protected.POST("/agents/:id/chat/completions", h.AgentChatCompletion)
		protected.POST("/agents/:id/chat/completions/stream", h.StreamAgentChatCompletion)
		// Webhook surfaces that stay behind login: the test trigger spends the
		// workspace's tokens and returns a trace, and issuing or revoking a
		// credential is an administrative act on the canvas.
		protected.GET("/agents/:id/webhook/logs", h.AgentWebhookLogs)
		protected.POST("/agents/:id/webhook/credentials", h.CreateAgentWebhookCredential)
		protected.DELETE("/agents/:id/webhook/credentials", h.RevokeAgentWebhookCredential)
		for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"} {
			protected.Handle(method, "/agents/:id/webhook/test", h.AgentWebhookTestTrigger)
		}
		protected.PUT("/roles/:id/permissions", h.SetRolePermissions)
		protected.GET("/answer-snapshots/:snapshotId", h.GetAnswerSnapshot)
		protected.GET("/answer-snapshots/by-request/:requestId", h.GetAnswerSnapshotByRequest)
		protected.POST("/answer-snapshots/:snapshotId/export", h.CreateAnswerExport)
		protected.GET("/answer-snapshots/:snapshotId/audit-export", h.GetAnswerSnapshotAuditExport)
		protected.GET("/answer-snapshots/export-jobs/:jobId", h.GetAnswerExportJob)
		protected.POST("/answer-snapshots/export-jobs/:jobId/retry", h.RetryAnswerExportJob)
		protected.GET("/answer-snapshots/artifacts/:artifactId/download", h.DownloadAnswerExport)
		handler.RegisterGovernanceRoutes(protected, h)
		protected.POST("/knowledge-impact-reports", h.CreateKnowledgeImpactReport)
		protected.GET("/knowledge-impact-reports", h.ListKnowledgeImpactReports)
		protected.POST("/knowledge-duplicate-candidates", h.CreateDuplicateCandidate)
		protected.GET("/knowledge-duplicate-candidates", h.ListDuplicateCandidates)
		protected.POST("/knowledge-duplicate-candidates/:id/decision", h.DecideDuplicateCandidate)

		if cfg.Approval.Enabled {
			protected.GET("/approvals", h.ListApprovals)
			protected.POST("/approvals", h.CreateApproval)
			protected.GET("/approvals/export", h.ExportApprovals)
			protected.POST("/approvals/batch-approve", h.BatchApproveApprovals)
			protected.POST("/approvals/batch-reject", h.BatchRejectApprovals)
			protected.GET("/approvals/:id", h.GetApproval)
			protected.POST("/approvals/:id/approve", h.ApproveApproval)
			protected.POST("/approvals/:id/reject", h.RejectApproval)
			protected.POST("/approvals/:id/cancel", h.CancelApproval)
			protected.POST("/approvals/:id/retry", h.RetryApproval)
			protected.GET("/approval-delegations", h.ListApprovalDelegations)
			protected.POST("/approval-delegations", h.CreateApprovalDelegation)
			protected.DELETE("/approval-delegations/:id", h.DeleteApprovalDelegation)
			protected.GET("/approval-policies", h.ListApprovalPolicies)
			protected.POST("/approval-policies", h.SaveApprovalPolicy)
			protected.PUT("/approval-policies/:id", h.SaveApprovalPolicy)
		}
		protected.GET("/model-providers", h.ListModelProviders)
		protected.POST("/model-providers", h.CreateModelProvider)
		protected.DELETE("/model-providers/:id", h.DeleteModelProvider)
		protected.GET("/model-providers/:id", h.GetModelProvider)
		protected.GET("/model-providers/catalog", h.ListAvailableProviders)
		protected.GET("/model-providers/defaults", h.GetModelDefaults)
		protected.GET("/model-providers/defaults/options", h.GetModelDefaultOptions)
		protected.PATCH("/model-providers/defaults", h.SetModelDefault)
		protected.GET("/model-providers/:id/instances", h.ListProviderInstances)
		protected.POST("/model-providers/:id/instances", h.CreateProviderInstance)
		protected.PUT("/model-providers/:id/instances/:instanceId", h.UpdateProviderInstance)
		protected.DELETE("/model-providers/:id/instances", h.DeleteProviderInstances)
		protected.POST("/model-providers/:id/verify", h.VerifyProviderConnection)
		protected.GET("/model-providers/:id/instances/:instanceId/models", h.ListProviderInstanceModels)
		protected.POST("/model-providers/:id/instances/:instanceId/models", h.AddProviderModel)
		protected.PATCH("/model-providers/:id/instances/:instanceId/models/:modelId", h.UpdateProviderModel)
		protected.DELETE("/model-providers/:id/instances/:instanceId/models", h.DeleteProviderModels)
		protected.POST("/model-providers/:id/instances/:instanceId/models/:modelId/test", h.TestProviderModel)
		protected.GET("/enterprise-connections", h.ListEnterpriseConnections)
		protected.POST("/enterprise-connections", h.CreateEnterpriseConnection)
		protected.GET("/enterprise-connections/:id", h.GetEnterpriseConnection)
		protected.PUT("/enterprise-connections/:id", h.UpdateEnterpriseConnection)
		protected.GET("/enterprise-connections/:id/versions", h.ListEnterpriseConnectionVersions)
		protected.POST("/enterprise-connections/:id/rotate-credential", h.RotateEnterpriseConnectionCredential)
		protected.POST("/enterprise-connections/:id/deprecate", h.DeprecateEnterpriseConnection)
		protected.POST("/enterprise-connections/:id/retire", h.RetireEnterpriseConnection)
		protected.POST("/enterprise-connections/:id/test", h.TestEnterpriseConnection)
		protected.GET("/enterprise-connections/:id/health", h.GetEnterpriseConnectionHealth)

		// Data-source connectors (doc/225 §8).
		protected.GET("/connectors", h.ListConnectors)
		protected.GET("/connectors/providers/meta", h.ListConnectorProvidersMeta)
		protected.POST("/connectors", h.CreateConnector)
		protected.POST("/connectors/test", h.TestConnector)
		protected.POST("/connectors/tables/suggest", h.SuggestConnectorTables)
		protected.POST("/connectors/tables/validate", h.ValidateConnectorTables)
		protected.GET("/connectors/:id", h.GetConnector)
		protected.PUT("/connectors/:id", h.UpdateConnector)
		protected.DELETE("/connectors/:id", h.DeleteConnector)
		protected.POST("/connectors/:id/enable", h.SetConnectorEnabled)
		protected.POST("/connectors/:id/disable", h.SetConnectorEnabled)
		protected.POST("/connectors/:id/test", h.TestConnectorByID)
		protected.POST("/connectors/:id/sync", h.SyncConnectorNow)
		protected.GET("/connectors/:id/rekey", h.PreviewConnectorRekey)
		protected.POST("/connectors/:id/rekey", h.ConfirmConnectorRekey)
		protected.PUT("/connectors/:id/schedule", h.SetConnectorSchedule)
		protected.GET("/connectors/:id/runs", h.ListConnectorRuns)
		protected.GET("/connectors/:id/runs/:runID", h.GetConnectorRun)
		protected.POST("/connectors/:id/preview", h.PreviewConnector)
		protected.POST("/connectors/:id/sample", h.SampleConnector)
		protected.GET("/connectors/:id/tables", h.ListConnectorTables)
		protected.GET("/connectors/:id/tables/suggest", h.SuggestConnectorTableFor)
		protected.POST("/connectors/:id/tables", h.AdoptConnectorTable)
		protected.GET("/connectors/:id/tables/retire", h.PreviewConnectorTableRetire)
		protected.POST("/connectors/:id/tables/retire", h.RetireConnectorTables)
		protected.GET("/connectors/:id/mappings", h.ListConnectorMappings)
		protected.PUT("/connectors/:id/mappings", h.SaveConnectorMapping)
		protected.GET("/enterprise-connections/:id/availability", h.GetEnterpriseConnectionAvailability)
		protected.GET("/enterprise-connections/:id/bindings", h.ListEnterpriseBindings)
		protected.GET("/enterprise-connections/:id/bindings/:bindingId", h.GetEnterpriseBinding)
		protected.POST("/enterprise-connections/:id/bindings", h.CreateEnterpriseBinding)
		protected.PUT("/enterprise-connections/:id/bindings/:bindingId", h.UpdateEnterpriseBinding)
		protected.POST("/enterprise-connections/:id/bindings/:bindingId/revoke", h.RevokeEnterpriseBinding)
		protected.GET("/enterprise-connections/:id/bindings/:bindingId/versions", h.ListEnterpriseBindingVersions)
		protected.GET("/model-routes", h.ListModelRoutes)
		protected.POST("/model-routes", h.CreateModelRoute)
		protected.PUT("/model-routes/:id", h.UpdateModelRoute)
		protected.DELETE("/model-routes/:id", h.DeleteModelRoute)
		protected.POST("/model-routes/:id/enterprise-pin", h.PinEnterpriseModelRoute)
		protected.GET("/model-routes/:id/enterprise-pins", h.ListEnterpriseModelRoutePins)
		protected.GET("/keys", h.ListAPIKeys)
		protected.POST("/keys", h.CreateAPIKey)
		protected.POST("/keys/:id/revoke", h.RevokeAPIKey)
		protected.POST("/keys/:id/rotate", h.RotateAPIKey)
	}
	// Frontend: serve the embedded UI build (webfs embeds web/dist at compile
	// time) as the no-route fallback, so a single binary provides API + UI.
	// Registered last: /api, /metrics and all explicit routes above win. SPA
	// deep links (e.g. /datasets/123) fall back to index.html inside webfs.
	r.NoRoute(webfs.Handler())

	// Rate limit per API key (hashed bearer token), not per IP, so tenants
	// behind a shared egress IP get independent buckets.
	for _, route := range gatewayRouteSpecs(h) {
		r.Handle(route.Method, route.Path,
			middleware.RateLimitStrict(limiter, middleware.BearerKey, int64(cfg.Gateway.RateLimitPerMin), time.Minute),
			route.Handler)
	}

	return r
}

// gatewayRouteSpec is one API-key gateway route.
type gatewayRouteSpec struct {
	Method  string
	Path    string
	Handler gin.HandlerFunc
}

// gatewayRouteSpecs is the single source of truth for the customer-facing
// gateway surface (/v1/*, API-key authenticated). Doc/227 WS3 C3.1 requires a
// stability label for every managed route, so
// TestGatewayRoutesAreCoveredByContract walks this list and fails when a route
// is added without a contract entry (internal/gateway/contract).
func gatewayRouteSpecs(h *handler.Handler) []gatewayRouteSpec {
	return []gatewayRouteSpec{
		{Method: "POST", Path: "/v1/chat/completions", Handler: h.GatewayChat},
		{Method: "POST", Path: "/v1/search-apps/:id/completions", Handler: h.GatewaySearchApp},
		{Method: "POST", Path: "/v1/agents/:id/completions", Handler: h.GatewayAgent},
	}
}

func ginMode(mode string) string {
	switch mode {
	case "release", "test":
		return mode
	default:
		return gin.DebugMode
	}
}
