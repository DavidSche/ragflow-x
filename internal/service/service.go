// Package service holds the application business logic. Services depend only
// on repository and provider interfaces, keeping them unit-testable.
package service

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/pkg/ratelimit"
	"github.com/ragflow-x/ragflow-x/internal/pkg/routestate"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// ErrForbidden is returned when the caller lacks the required permission.
var ErrForbidden = httperr.Forbidden("insufficient permission")

// Service bundles the dependencies shared by the business services.
type Service struct {
	Store          repository.Store
	RAGFlow        ragflow.Client
	RouteState     routestate.Store
	JWT            *jwt.Manager
	SecretResolver DBConnectionSecretResolver
	EncryptKey     []byte
	HMACKey        []byte
	RegisterLLM    bool
	DataDir        string
	// meteringUnwritten remembers, for the lifetime of this process only, the
	// request ids whose metering intent row could not be written (doc/304 §4
	// E148). It exists so the completion path can tell "nothing was owed" from
	// "the record of what is owed could not be created": both look like `none` in
	// the intent table, and only the first one may complete. It is deliberately not
	// the recovery record — that is the intent row. If this process dies before the
	// completion, the idempotency row stays IN_PROGRESS and the caller's retry is
	// the recovery, which is why an in-memory window is enough.
	meteringUnwrittenMu sync.Mutex
	meteringUnwritten   map[string]time.Time
	// allowPrivateProviderBaseURL is an explicit deployment exception for
	// internal LLM gateways. Production internet-facing deployments keep it off.
	allowPrivateProviderBaseURL bool
	// scenarioPackMu guards the optional export signing key (doc/276 §8.7).
	// An unset secret means "exports are unsigned", which is the default.
	scenarioPackMu     sync.RWMutex
	scenarioPackKeyID  string
	scenarioPackSecret string
	// httpClient/streamClient handle outbound provider requests. They use
	// separate timeouts so long-lived SSE streams aren't cut short.
	httpClient   *http.Client
	streamClient *http.Client
	// LoginLimiter is the pluggable sliding-window limiter (memory by default,
	// Redis when configured for distributed deployments).
	LoginLimiter          ratelimit.Limiter
	EstimatedCostPer1K    float64
	EstimatedCostCurrency string
	oidcMu                sync.RWMutex
	oidcConfig            config.OIDC
	oidcClient            OIDCClient
	// quotaReapMu/quotaLastReap throttle stale-reservation sweeps per key/period.
	quotaReapMu   sync.Mutex
	quotaLastReap map[string]time.Time
	// bucketEnsureMu/bucketLastEnsure throttle the tenant-dimension bucket
	// convergence from the `gateway.monthly_*` settings (doc/301 §6.5).
	bucketEnsureMu   sync.Mutex
	bucketLastEnsure map[string]time.Time
	// embeddingMu guards the memoized engine default embedding model used when
	// creating datasets (RAGFlow v1.0.0 requires an explicit embedding_model).
	embeddingMu         sync.Mutex
	embeddingModel      string
	embeddingResolvedAt time.Time
	// defaultCapabilities holds per-build default-model type capability knowledge
	// (doc/269 §4.5, v9 BuildIdentity tiers) scoped to the connected RAGFlow.
	defaultCapabilities *defaultModelCapabilityRegistry
	// modelDefaultProcessMu is the in-process mutex fallback used when the store
	// does not back advisory locks (sqlite / fake stores), doc/269 §4.2. Value
	// type on purpose: the zero value is usable, so no lazy init (and no init
	// race) is possible. Service is always used through *Service.
	modelDefaultProcessMu sync.Mutex
	// ragflowVersionCache memoises the RAGFlow version probe for capability
	// resolution.
	ragflowVersionCache ragflowVersionCache
	// Runner is the in-process async worker (doc/33 A2); nil until SetupWorker.
	Runner       *Runner
	RoutePolicy  config.ConversationRouting
	capabilities *capabilityRegistry
	// retentionMu guards retentionPolicy (A5 data retention, doc/33 Sprint P1-2).
	retentionMu                      sync.Mutex
	retentionPolicy                  config.Retention
	auditAnchorMu                    sync.Mutex
	auditAnchorPolicy                config.AuditAnchor
	dataScopePolicyMu                sync.RWMutex
	dataScopePolicy                  config.DataScope
	dataScopeNow                     func() time.Time
	securityMu                       sync.RWMutex
	securityConfig                   config.Security
	factGuardMu                      sync.RWMutex
	factGuardConfig                  config.FactGuard
	knowledgeOpsMu                   sync.RWMutex
	knowledgeOpsConfig               config.KnowledgeOps
	observabilityMu                  sync.RWMutex
	observabilityConfig              config.Observability
	alertingMu                       sync.RWMutex
	alertingConfig                   config.Alerting
	dsCacheMu                        sync.Mutex
	dsCache                          map[string]dsCacheEntry
	catalogReconcileMu               sync.Mutex
	catalogReconcileLast             map[string]time.Time
	approvalMu                       sync.RWMutex
	approvalConfig                   config.Approval
	approvalCacheRevision            string
	approvalPolicyCache              map[string]approvalPolicyCacheEntry
	approvalSharedCache              ApprovalPolicySharedCache
	approvalSubmitLimiter            ratelimit.Limiter
	approvalDecisionLimiter          ratelimit.Limiter
	approvalExecutorRegistryOverride *ApprovalExecutorRegistry
	// chatCitationAuditSweepMu/-At throttle QA-2's weekly sweep (doc/301 T19).
	// Value-typed so the zero value is usable without lazy init; one stamp per
	// Service, never a package variable, so two instances cannot share a cadence.
	chatCitationAuditSweepMu sync.Mutex
	chatCitationAuditSweptAt time.Time
	// convergeFullSweepMu/-At throttle the converge pass's full sweep (doc/409
	// T25). A pass normally walks only the tenant's unsettled datasets; this
	// stamp is what brings the skipped ones back, because work that only a full
	// pass can see — a superseded revision left to settle after its edit was
	// published — leaves all three "unsettled" signals quiet. Bounded staleness,
	// not lost work. One stamp per Service, never a package variable, so two
	// Service instances in one process cannot share a cadence.
	//
	// Keyed by tenant, not one stamp for the process: the sweep is a per-tenant
	// promise ("every dataset of yours is revisited within the window"), and a
	// single shared stamp turns it into a prize that one tenant wins per window
	// while every other tenant waits a window per tenant on the instance — 44
	// datasets on the test bench went 12 hours without being walked because one
	// zero-link tenant kept claiming the slot. The map holds one time.Time per
	// tenant the worker serves; that is the size of the tenant table, not of the
	// data.
	convergeFullSweepMu     sync.Mutex
	convergeFullSweptAt     map[string]time.Time
	convergeFullSweepWindow time.Duration
	// convergeNameAuditMu guards the name audit's cadence (incremental_name_audit.go,
	// doc/develop/419 row 21): when each tenant's engine names were last re-read. Same
	// reasoning as the full sweep's map — a window belongs to a tenant, never to the
	// process — and there is deliberately no budget on top of it: "every dataset once per
	// window" is a bound an operator can state, while a budget's datasets/budget windows
	// is the prize arithmetic the full sweep already had to be cured of.
	convergeNameAuditMu     sync.Mutex
	convergeNameAuditedAt   map[string]time.Time
	convergeNameAuditWindow time.Duration
	// connectorRegistry holds the built-in data-source providers (doc/225 §8).
	connectorRegistry *connectorpkg.Registry
	// connectorMu guards connectorConfig/connectorSem; the semaphore enforces the
	// process-wide concurrent-run budget (doc/225 §6.2).
	connectorMu     sync.Mutex
	connectorConfig config.Connector
	connectorSem    chan struct{}
	runtimeMu       sync.RWMutex
	runtimeConfig   config.Runtime
	// localRuntime is what this process last asserted about itself, so the periodic
	// heartbeat can refresh last_seen_at without inventing an apply status.
	localRuntimeMu         sync.Mutex
	localRuntime           *localRuntimeState
	wecomMu                sync.Mutex
	wecomConfig            config.WeCom
	feishuConfig           config.Feishu
	dingTalkConfig         config.DingTalk
	wecomSeen              map[string]time.Time
	wecomToken             string
	wecomTokenExpiresAt    time.Time
	feishuToken            string
	feishuTokenExpiresAt   time.Time
	dingTalkToken          string
	dingTalkTokenExpiresAt time.Time
}

// SetRouteStateStore installs the production short-TTL route store. Tests and
// single-node deployments may leave it nil to use the transactional DB store.
func (s *Service) SetRouteStateStore(store routestate.Store) {
	s.RouteState = store
}

// New builds a Service.
func New(store repository.Store, ragClient ragflow.Client, jm *jwt.Manager, encryptSecret string) *Service {
	encryptSecret = effectiveEncryptSecret(encryptSecret)
	sum := sha256.Sum256([]byte(encryptSecret))
	svc := &Service{Store: store, RAGFlow: ragClient, JWT: jm, EncryptKey: sum[:], HMACKey: hmacKey(sum[:]), DataDir: "./data"}
	svc.SetGatewayClients(DefaultGatewayConfig())
	svc.LoginLimiter = ratelimit.NewMemory()
	svc.EstimatedCostPer1K = 0.0002
	svc.EstimatedCostCurrency = "CNY"
	svc.dsCache = map[string]dsCacheEntry{}
	svc.catalogReconcileLast = map[string]time.Time{}
	svc.approvalPolicyCache = map[string]approvalPolicyCacheEntry{}
	svc.approvalSubmitLimiter = ratelimit.NewMemory()
	svc.approvalDecisionLimiter = ratelimit.NewMemory()
	svc.wecomSeen = map[string]time.Time{}
	svc.SetRuntimeConfig(config.Runtime{HeartbeatTimeoutSec: 60})
	svc.capabilities = newCapabilityRegistry()
	svc.connectorRegistry = connectorpkg.NewRegistry()
	svc.defaultCapabilities = newDefaultModelCapabilityRegistry()
	svc.convergeFullSweepWindow = convergeFullSweepDefaultWindow
	svc.convergeNameAuditWindow = convergeNameAuditDefaultWindow
	return svc
}

type approvalPolicyCacheEntry struct {
	policies []model.ApprovalPolicy
	expireAt time.Time
}

// ApprovalPolicySharedCache keeps policy reads consistent across replicas.
// A nil implementation means single-node mode and leaves the local cache in use.
type ApprovalPolicySharedCache interface {
	LoadPolicies(ctx context.Context, key string) ([]model.ApprovalPolicy, bool, error)
	SavePolicies(ctx context.Context, key string, policies []model.ApprovalPolicy, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	Close() error
}

// SetApprovalPolicySharedCache installs a Redis-backed shared cache.
func (s *Service) SetApprovalPolicySharedCache(cache ApprovalPolicySharedCache) {
	s.approvalMu.Lock()
	s.approvalSharedCache = cache
	s.approvalMu.Unlock()
}

const defaultAllZeroKey = "00000000000000000000000000000000"

// effectiveEncryptSecret refuses empty or all-zero placeholder values. When
// no usable key is supplied it derives an ephemeral random key, ensuring
// stored API keys are never encrypted under a known default. Persist the key
// via RGX_ENCRYPTION_KEY or the first-run wizard so keys survive restarts.
func effectiveEncryptSecret(secret string) string {
	if secret != "" && secret != defaultAllZeroKey {
		return secret
	}
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	return "rgx-" + hex.EncodeToString(buf)
}

func hmacKey(master []byte) []byte {
	mac := hmac.New(sha256.New, []byte("ragflow-x:hmac-key-v1"))
	_, _ = mac.Write(master)
	return mac.Sum(nil)
}

// GatewayConfig controls outbound provider HTTP timeouts.
type GatewayConfig struct {
	NonStreamTimeout    time.Duration
	StreamHeaderTimeout time.Duration
	StreamTimeout       time.Duration
	MaxConns            int
}

// DefaultGatewayConfig returns safe defaults: a bounded request timeout for
// non-streaming and no overall timeout for SSE (headers are still bounded).
func DefaultGatewayConfig() GatewayConfig {
	return GatewayConfig{
		NonStreamTimeout:    120 * time.Second,
		StreamHeaderTimeout: 30 * time.Second,
		StreamTimeout:       0,
		MaxConns:            20,
	}
}

// SetGatewayClients rebuilds the non-streaming and streaming provider HTTP
// clients from configuration. Streaming responses can be long-lived, so the
// stream client has no overall timeout while still bounding response headers.
func (s *Service) SetGatewayClients(cfg GatewayConfig) {
	maxConns := cfg.MaxConns
	if maxConns <= 0 {
		maxConns = 20
	}
	tr := &http.Transport{
		DialContext:           s.enterpriseProbeDialContext,
		MaxConnsPerHost:       maxConns,
		ResponseHeaderTimeout: cfg.StreamHeaderTimeout,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	s.httpClient = &http.Client{Transport: tr, Timeout: cfg.NonStreamTimeout, CheckRedirect: s.providerRedirectPolicy}
	s.streamClient = &http.Client{Transport: tr, Timeout: cfg.StreamTimeout, CheckRedirect: s.providerRedirectPolicy}
}

// bookkeepingWriteTimeout bounds one post-stream bookkeeping write.
const bookkeepingWriteTimeout = 15 * time.Second

// streamBookkeepingContext detaches bookkeeping from the client connection
// without removing every bound.
//
// A stream ends in exactly two ways, and both kill the inbound context: the
// client closed the tab, or the provider cut the answer. The writes that follow
// - quota release, knowledge-ops event, failed-answer snapshot, audit - describe
// work that happened and must not inherit that death. Storage review of
// 2026-11-27 lost all of them for six truncated streams: each one produced three
// "context canceled" WARN lines and no record, which is the worst combination -
// loud about the wrong thing and silent about the right one. The timeout is kept
// so a wedged database cannot hold the handler open forever.
func StreamBookkeepingContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), bookkeepingWriteTimeout)
}

// providerRedirectPolicy applies the same network policy to redirect targets
// as the initially configured provider URL.
func (s *Service) providerRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return http.ErrUseLastResponse
	}
	if err := validateProviderHost(req.URL.Hostname(), s.allowPrivateProviderBaseURL); err != nil {
		return err
	}
	return nil
}

// SetProviderURLPolicy controls whether provider BaseURL may resolve to a
// private, loopback, link-local, or carrier NAT address.
func (s *Service) SetProviderURLPolicy(allowPrivateNetwork bool) {
	s.allowPrivateProviderBaseURL = allowPrivateNetwork
}

func (s *Service) SetSecurityConfig(cfg config.Security) {
	s.securityMu.Lock()
	s.securityConfig = cfg
	s.securityMu.Unlock()
	s.SetProviderURLPolicy(cfg.AllowPrivateProviderBaseURL)
}

func (s *Service) CurrentSecurityConfig() config.Security {
	s.securityMu.RLock()
	defer s.securityMu.RUnlock()
	return s.securityConfig
}

func (s *Service) SetObservabilityConfig(cfg config.Observability) {
	s.observabilityMu.Lock()
	s.observabilityConfig = cfg
	s.observabilityMu.Unlock()
}

func (s *Service) CurrentObservabilityConfig() config.Observability {
	s.observabilityMu.RLock()
	defer s.observabilityMu.RUnlock()
	return s.observabilityConfig
}

// SetKnowledgeOpsConfig replaces the honesty-discipline tuning (report §13.2
// P0-B). A zero-value config keeps answerability evaluation off so callers that
// never configure it do not silently change behaviour.
func (s *Service) SetKnowledgeOpsConfig(cfg config.KnowledgeOps) {
	s.knowledgeOpsMu.Lock()
	s.knowledgeOpsConfig = cfg
	s.knowledgeOpsMu.Unlock()
}

func (s *Service) currentKnowledgeOpsConfig() config.KnowledgeOps {
	s.knowledgeOpsMu.RLock()
	defer s.knowledgeOpsMu.RUnlock()
	return s.knowledgeOpsConfig
}

func (s *Service) SetAlertingConfig(cfg config.Alerting) {
	if cfg.ThrottleSec <= 0 {
		cfg.ThrottleSec = 60
	}
	if cfg.CompensationIntervalSec <= 0 {
		cfg.CompensationIntervalSec = 60
	}
	if cfg.CompensationMaxAttempts <= 0 {
		cfg.CompensationMaxAttempts = 12
	}
	if cfg.CompensationInitialDelaySec < 0 {
		cfg.CompensationInitialDelaySec = 30
	}
	if cfg.CompensationMaxDelaySec < cfg.CompensationInitialDelaySec {
		cfg.CompensationMaxDelaySec = cfg.CompensationInitialDelaySec
	}
	if cfg.CompensationLeaseSec <= 0 {
		cfg.CompensationLeaseSec = 300
	}
	if cfg.CompensationJitterPercent < 0 {
		cfg.CompensationJitterPercent = 20
	}
	if cfg.CompensationJitterPercent > 100 {
		cfg.CompensationJitterPercent = 100
	}
	s.alertingMu.Lock()
	s.alertingConfig = cfg
	s.alertingMu.Unlock()
}

func (s *Service) CurrentAlertingConfig() config.Alerting {
	s.alertingMu.RLock()
	defer s.alertingMu.RUnlock()
	return s.alertingConfig
}

// SetLoginLimiter swaps the sliding-window limiter, e.g. from the process-local
// memory backend to a distributed Redis backend.
func (s *Service) SetLoginLimiter(l ratelimit.Limiter) {
	if l != nil {
		s.LoginLimiter = l
	}
}

// SetEstimatedCost configures the estimated token-cost rate and currency used by
// usage reports.
func (s *Service) SetEstimatedCost(costPer1K float64, currency string) {
	if costPer1K >= 0 {
		s.EstimatedCostPer1K = costPer1K
	}
	if currency != "" {
		s.EstimatedCostCurrency = currency
	}
}

// CurrentUser loads a user from the store by id.
func (s *Service) CurrentUser(ctx context.Context, userID string) (*model.User, error) {
	u, err := s.Store.GetUser(ctx, userID)
	if err != nil || u == nil {
		return nil, err
	}
	return u, nil
}

// TenantDisplayName resolves the workspace name the UI shows next to a user
// ("工作区 最佳实践演示工作区-BP"). A missing row is not an error: the caller
// falls back to the raw id rather than failing the whole identity call. The
// report workspace footer used to print `tenant_id` — a 32-character hex string
// that says nothing to a reader (live, 2026-11-18).
func (s *Service) TenantDisplayName(ctx context.Context, tenantID string) string {
	if strings.TrimSpace(tenantID) == "" {
		return ""
	}
	tenant, err := s.Store.GetTenant(ctx, tenantID)
	if err != nil || tenant == nil {
		return ""
	}
	return tenant.Name
}

// authzContext carries the resolved user and effective permissions for one
// authorization decision.
type authzContext struct {
	user     *model.User
	platform bool
	allow    []model.Permission
	deny     []model.Permission
}

// Authorize decides whether a user may perform an action on a resource using
// RBAC. It resolves all of a user's roles (plus inherited parents), evaluates
// deny rules before allow rules, and grants platform-scope roles the wildcard.
func (s *Service) Authorize(ctx context.Context, userID, action, resource string) error {
	ac, err := s.authz(ctx, userID)
	if err != nil {
		return err
	}
	return ac.evaluate(action, resource)
}

// PermissionRef is one acceptable (action, resource) pair for a gate that has
// more than one way in, such as a fine-grained platform capability or its
// broader legacy permission. It is deliberately not PermissionSpec: that type
// describes a stored grant rule and carries an Effect (doc/248).
type PermissionRef struct {
	Action   string
	Resource string
}

// String renders the ref the way audit entries record it ("action:resource").
func (p PermissionRef) String() string { return p.Action + ":" + p.Resource }

// AuthorizeAny grants the request if any ref is allowed and returns the ref that
// matched, so callers can record the permission that actually justified the
// access instead of hardcoding a label. Deny rules keep their literal precedence
// inside each ref, and the first matching ref wins.
func (s *Service) AuthorizeAny(ctx context.Context, userID string, refs ...PermissionRef) (PermissionRef, error) {
	ac, err := s.authz(ctx, userID)
	if err != nil {
		return PermissionRef{}, err
	}
	ref, ok := ac.matchAny(refs)
	if !ok {
		return PermissionRef{}, ErrForbidden
	}
	return ref, nil
}

// CanAny is the boolean form of AuthorizeAny for call sites that only need a
// yes/no answer and record no attribution.
func (s *Service) CanAny(ctx context.Context, userID string, refs ...PermissionRef) bool {
	_, err := s.AuthorizeAny(ctx, userID, refs...)
	return err == nil
}

// AuthorizeObject extends RBAC with ABAC: the principal must hold the RBAC
// permission AND the object must belong to the caller's tenant, be owned by the
// caller, or the principal must be a platform role scoped to manage it.
func (s *Service) AuthorizeObject(ctx context.Context, userID, action, resource string, objectTenantID, ownerID string) error {
	if err := s.Authorize(ctx, userID, action, resource); err != nil {
		return err
	}
	ac, err := s.authz(ctx, userID)
	if err != nil {
		return err
	}
	// Empty objectTenantID is treated as out of scope (fail closed): callers
	// resolve and pass the owning tenant explicitly, so a missing tenant can
	// never be mistaken for a match.
	inTenant := ac.user.TenantID == objectTenantID
	isOwner := ownerID != "" && ownerID == userID
	if inTenant || isOwner {
		return nil
	}
	if s.canAccessAcrossTenant(ac, action) {
		return nil
	}
	return ErrForbidden
}

// authz loads the user and resolves effective RBAC permissions across all of
// the user's roles (including any inherited parents).
func (s *Service) authz(ctx context.Context, userID string) (*authzContext, error) {
	u, err := s.Store.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if u == nil || u.Status != model.UserStatusActive {
		return nil, httperr.Unauthorized("user is disabled or missing")
	}
	if err := s.EnsureTenantActive(ctx, u.TenantID); err != nil {
		return nil, err
	}
	roles, err := s.Store.ListRolesByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(roles) == 0 {
		// rgx_user_role is the authoritative source. User.Role is a derived
		// marker; we only fall back to it for legacy rows that predate the RBAC
		// association, and only when it resolves to an actual role.
		r, rerr := s.Store.GetRole(ctx, u.Role)
		if rerr != nil {
			return nil, rerr
		}
		if r != nil {
			roles = append(roles, *r)
		}
	}
	// A platform identity is a property of the roles the user *holds*, not of the
	// roles it can reach by inheritance. Letting an ancestor decide this is what
	// made `parent_id = platform_admin` a platform takeover (doc/304 §4 E175).
	platformHeld := false
	for _, r := range roles {
		if r.Scope == model.RoleScopePlatform {
			platformHeld = true
		}
	}
	if !platformHeld {
		for _, r := range roles {
			if r.TenantID != "" && r.TenantID != u.TenantID {
				// Only reachable through data written before role ownership existed.
				// Fail closed and say which row, because silently ignoring it would
				// leave a cross-tenant grant the user cannot see or report.
				return nil, httperr.New(403, 40305, "a role assigned to this account belongs to another tenant")
			}
		}
	}
	roleIDs, err := s.expandRoles(ctx, roles)
	if err != nil {
		return nil, err
	}
	ac := &authzContext{user: u, platform: false, allow: nil, deny: nil}
	seen := map[string]bool{}
	for _, rid := range roleIDs {
		perms, perr := s.Store.GetPermissions(ctx, rid)
		if perr != nil {
			return nil, perr
		}
		for _, p := range perms {
			key := p.RoleID + "|" + p.Action + "|" + p.Resource + "|" + p.Effect
			if seen[key] {
				continue
			}
			seen[key] = true
			if p.Effect == model.PermissionEffectDeny {
				ac.deny = append(ac.deny, p)
			} else {
				ac.allow = append(ac.allow, p)
			}
		}
	}
	ac.platform = platformHeld && ac.evaluate("governance.manage", "tenant") == nil
	return ac, nil
}

// expandRoles returns the closure of a principal's roles including their
// ancestors.
//
// An edge is honoured only when the parent is no wider than the child: same
// scope, and either the same owner or a platform-owned (shared) row. A pair that
// violates this is refused rather than skipped — a silently dropped edge is an
// escalation nobody can see, and refusing keeps a row written before E175 from
// continuing to grant what the write path now rejects.
//
// A role's `status` is deliberately not consulted here. Quarantine (doc/304 §4
// E178) gates *authoring*: a tenant cannot list, read, edit or newly assign a
// parked role, and no new child may hang off one. It must not silently change
// what somebody can already do — an upgrade that revokes a working grant is a
// worse failure than one that leaves it until a platform admin reviews the row.
// Re-authorising or re-parenting the role is the platform's decision, not the
// resolver's.
func (s *Service) expandRoles(ctx context.Context, roles []model.Role) ([]string, error) {
	collected := map[string]bool{}
	queue := make([]string, 0, len(roles))
	for _, r := range roles {
		if r.ID != "" && !collected[r.ID] {
			collected[r.ID] = true
			queue = append(queue, r.ID)
		}
	}
	result := make([]string, 0, len(collected))
	known := map[string]bool{}

	for i := 0; i < len(queue); i++ {
		rid := queue[i]
		result = append(result, rid)
		if known[rid] {
			continue
		}
		known[rid] = true
		r, err := s.Store.GetRole(ctx, rid)
		if err != nil {
			return nil, err
		}
		if r == nil {
			continue
		}
		if r.ParentID == "" || collected[r.ParentID] {
			continue
		}
		parent, err := s.Store.GetRole(ctx, r.ParentID)
		if err != nil {
			return nil, err
		}
		if parent == nil {
			continue
		}
		if parent.Scope != r.Scope || !roleVisibleToTenant(parent, r.TenantID) {
			return nil, httperr.New(403, 40304, "a role inherits from a role outside its scope or tenant")
		}
		collected[parent.ID] = true
		queue = append(queue, parent.ID)
	}
	return result, nil
}

// matchAny returns the first ref the principal is allowed to use, preserving the
// caller's preference order (doc/248: broad permission first for audit
// attribution stability).
func (c *authzContext) matchAny(refs []PermissionRef) (PermissionRef, bool) {
	for _, ref := range refs {
		if c.evaluate(ref.Action, ref.Resource) == nil {
			return ref, true
		}
	}
	return PermissionRef{}, false
}

func (c *authzContext) evaluate(action, resource string) error {
	for _, p := range c.deny {
		if matches(p.Action, action) && matches(p.Resource, resource) {
			return ErrForbidden
		}
	}
	for _, p := range c.allow {
		if matches(p.Action, action) && matches(p.Resource, resource) {
			return nil
		}
		// Write verbs imply read on the same resource (doc/247). The builtin
		// matrix already satisfies this via TestActionImplicationRequiresRead,
		// but custom roles are user-authored: without the implication a role
		// could be saved with manage but no read and then fail on the very
		// list/detail page it needs to use that permission. Deny rules stay
		// literal on purpose: "deny execute" must not silently remove read.
		if action == "read" && db.ReadImpliedByAction(p.Action) && matches(p.Resource, resource) {
			return nil
		}
	}
	return ErrForbidden
}

func matches(rule, value string) bool {
	return rule == "*" || rule == value
}

// MePermissions returns the authenticated user's effective RBAC grants so the
// client can render permission-aware navigation. Platform-scoped users carry a
// wildcard allow plus the platform flag.
type MePermissions struct {
	Platform    bool               `json:"platform"`
	Permissions []model.Permission `json:"permissions"`
}

func (s *Service) MePermissions(ctx context.Context, userID string) (*MePermissions, error) {
	ac, err := s.authz(ctx, userID)
	if err != nil {
		return nil, err
	}
	perms := make([]model.Permission, 0, len(ac.allow)+len(ac.deny)+1)
	perms = append(perms, ac.allow...)
	perms = append(perms, ac.deny...)
	return &MePermissions{Platform: ac.platform, Permissions: perms}, nil
}
