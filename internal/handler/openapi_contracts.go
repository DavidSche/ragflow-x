package handler

import (
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// The request/response types in this file exist so that an OpenAPI annotation can
// name the type the handler actually binds or emits (doc/310 §8.2, T310-01/T310-02).
//
// Why the handlers use them and not an inline anonymous struct: an annotation that
// points at a mirror type documents what someone believed the controller accepts.
// The only annotation that cannot drift is one whose `{object}` is the very type
// passed to `ShouldBindJSON` / `response.OK`. So the types live here, exported, and
// the handlers below reference them (`var req = LoginRequest{}`).
//
// Naming: exported, no `Request`/`Response` ambiguity with `internal/service` — swag
// emits `definitions` keyed by the bare type name, so two packages with the same
// type name would collide in the document.

// LoginRequest is the credential body of POST /api/v1/auth/login.
type LoginRequest struct {
	Username string `json:"username" binding:"required" example:"admin"`
	Password string `json:"password" binding:"required" example:"changeme"`
}

// RefreshRequest is the body of POST /api/v1/auth/refresh and the optional body of
// POST /api/v1/auth/logout. An empty `refresh_token` means "use the rgx_refresh
// cookie", which is how the browser client refreshes a session.
type RefreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// LogoutResponse is the body of POST /api/v1/auth/logout.
type LogoutResponse struct {
	OK bool `json:"ok"`
}

// MeResponse is the profile body of GET /api/v1/auth/me. It is not `model.User`:
// the login screen needs the resolved permission set and the workspace display
// name, and it must not be able to read a password hash even by accident.
type MeResponse struct {
	ID              string             `json:"id"`
	Username        string             `json:"username"`
	Email           string             `json:"email"`
	TenantID        string             `json:"tenant_id"`
	TenantName      string             `json:"tenant_name"`
	Role            string             `json:"role"`
	Permissions     []model.Permission `json:"permissions"`
	Platform        bool               `json:"platform"`
	ApprovalEnabled bool               `json:"approval_enabled"`
}

// OIDCStatusResponse is the body of GET /api/v1/auth/oidc/status.
type OIDCStatusResponse struct {
	Enabled   bool   `json:"enabled"`
	Issuer    string `json:"issuer"`
	LoginPath string `json:"login_path"`
}

// CreateUserRequest is the body of POST /api/v1/users. `tenant_id` is only honoured
// for a caller holding governance.manage on tenant.
type CreateUserRequest struct {
	Username string `json:"username" binding:"required"`
	Password string `json:"password" binding:"required"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	TenantID string `json:"tenant_id"`
}

// UpdateUserRequest is the body of PUT /api/v1/users/{id}. Every field is optional;
// an empty `role` means "leave the role alone" (use PUT /users/{id}/role to change it,
// which is audited separately).
type UpdateUserRequest struct {
	Username string `json:"username"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	Password string `json:"password"`
}

// AssignRoleRequest is the body of PUT /api/v1/users/{id}/role.
type AssignRoleRequest struct {
	Role string `json:"role" binding:"required"`
}

// AssignRoleResponse is what PUT /api/v1/users/{id}/role echoes back.
type AssignRoleResponse struct {
	ID   string `json:"id"`
	Role string `json:"role"`
}

// UserStatusRequest is the body of PUT /api/v1/users/{id}/status.
type UserStatusRequest struct {
	Status string `json:"status" binding:"required"`
}

// UserStatusResponse is what PUT /api/v1/users/{id}/status echoes back.
type UserStatusResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// IDResponse is the minimal "I changed this object" acknowledgement returned by the
// delete/update endpoints that have nothing else to say.
type IDResponse struct {
	ID string `json:"id"`
}

// SetClearanceRequest is the body of PUT /api/v1/users/{id}/clearance.
type SetClearanceRequest struct {
	Level string `json:"level" binding:"required"`
}

// UserClearanceResponse is the body of GET /api/v1/users/{id}/clearance. `recorded`
// distinguishes "no explicit level, the default applies" from "someone set this".
type UserClearanceResponse struct {
	UserID   string `json:"user_id"`
	Level    string `json:"level"`
	Recorded bool   `json:"recorded"`
}

// CreateRoleRequest is the body of POST /api/v1/roles.
type CreateRoleRequest struct {
	Name        string `json:"name" binding:"required"`
	Scope       string `json:"scope" binding:"required"`
	Description string `json:"description"`
	ParentID    string `json:"parent_id"`
}

// UpdateRoleRequest is the body of PUT /api/v1/roles/{id}.
type UpdateRoleRequest struct {
	Name        string `json:"name"`
	Scope       string `json:"scope"`
	Description string `json:"description"`
	ParentID    string `json:"parent_id"`
	// Status is platform-only. `active` re-authorises a role the migration had
	// to quarantine; `quarantined` parks it again. Omitted means "unchanged".
	Status *string `json:"status" example:"active" enums:"active,quarantined"`
}

// PermissionGrant is one policy rule inside SetRolePermissionsRequest. `effect` is
// `allow` or `deny`; a `deny` rule wins over an `allow` rule on the same pair.
type PermissionGrant struct {
	Action   string `json:"action" example:"read"`
	Resource string `json:"resource" example:"chat"`
	Effect   string `json:"effect" example:"allow"`
}

// SetRolePermissionsRequest is the body of PUT /api/v1/roles/{id}/permissions. It
// replaces the whole rule set — it is not a patch.
type SetRolePermissionsRequest struct {
	Permissions []PermissionGrant `json:"permissions"`
}

// RolePermissionsResponse is what PUT /api/v1/roles/{id}/permissions echoes back.
type RolePermissionsResponse struct {
	ID          string `json:"id"`
	Permissions int    `json:"permissions"`
}

// CreateTenantRequest is the body of POST /api/v1/tenants.
type CreateTenantRequest struct {
	Name      string `json:"name" binding:"required"`
	Status    string `json:"status"`
	BrandName string `json:"brand_name"`
	BrandLogo string `json:"brand_logo"`
}

// UpdateTenantRequest is the body of PUT /api/v1/tenants/{id}. Pointers are absent
// when the field was not supplied: an omitted branding field keeps its value, while
// an explicit empty string clears it.
type UpdateTenantRequest struct {
	Name                   string  `json:"name"`
	Status                 string  `json:"status"`
	BrandName              *string `json:"brand_name"`
	BrandLogo              *string `json:"brand_logo"`
	CompilationTokenBudget *int64  `json:"compilation_token_budget"`
}

// BatchTenantStatusRequest is the body of PUT /api/v1/tenants/status.
type BatchTenantStatusRequest struct {
	IDs    []string `json:"ids"`
	Status string   `json:"status"`
}

// BatchTenantStatusResponse is what PUT /api/v1/tenants/status echoes back.
type BatchTenantStatusResponse struct {
	Updated int `json:"updated"`
}

// EnvelopeMeta is the non-payload half of the standard success envelope: code /
// message / trace_id, defined once. A per-endpoint envelope below embeds it and names
// only its `data` type, so the document has one definition of the envelope and one
// definition per payload — not 20 copies of the envelope.
//
// Why not `docs.Envelope{data=X}` in the annotation: swag's field override on a $ref
// parent mutates the shared `docs.Envelope` definition instead of creating a new one
// (doc/310 §22.2 P-310-12). The compiler cannot see that; a test in
// openapi_contracts_test.go pins the meta fields against `response.Body`.
type EnvelopeMeta struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	TraceID string `json:"trace_id,omitempty"`
}

// UserPage is the paginated `data` of GET /api/v1/users: response.Page with a typed item list. It embeds the real
// pagination envelope instead of restating total/page/page_size.
type UserPage struct {
	response.Page
	Items []model.User `json:"items"`
}

// TenantPage is the paginated `data` of GET /api/v1/tenants: response.Page with a typed item list. It embeds the real
// pagination envelope instead of restating total/page/page_size.
type TenantPage struct {
	response.Page
	Items []model.Tenant `json:"items"`
}

// DocumentStatusEnvelope is the success envelope carrying doc/306 P0a's read-only
// freshness projection (GET /api/v1/logical-documents/{id}/status). The payload keeps the
// three freshness dimensions as separate objects; it deliberately has no single
// `freshness_state` field, because one enum cannot answer all three questions (§5.4).
type DocumentStatusEnvelope struct {
	EnvelopeMeta
	Data service.DocumentStatus `json:"data"`
}

// CitationImpactEnvelope is the success envelope carrying the citation half of doc/306
// §8.7's impact analysis (GET /api/v1/logical-documents/{id}/citation-impact, doc/374).
// The payload keeps "how many" (`totals`), "of which no longer online" (`offline`) and
// "who" (`chats`, bounded) as three separate objects: a single `impact_score` would let a
// caller print a number without ever answering which revision is still being quoted.
// `status`/`reason` are what make an un-surveyed document distinguishable from one nothing
// cited.
type CitationImpactEnvelope struct {
	EnvelopeMeta
	Data model.CitationImpact `json:"data"`
}

// DocumentDiffEnvelope is the success envelope carrying a comparison of two revisions
// (GET /api/v1/logical-documents/{id}/versions/{fromId}/diff/{toId}, M1 / N-01).
//
// The payload is the same `model.DocumentDiffSummary` the approval queue reads, because
// the two surfaces must not be able to disagree about what "+1 ~0 -0" means. What
// differs is only where it came from: the queue prints the summary stored with the
// revision at publish time, this endpoint computes one for the pair the caller named and
// stores nothing.
//
// `status` is the closed three-word answer. `unavailable` is a 200 with a `reason`: the
// comparison could not be made, which is a different sentence from "0 changed" and the
// one place this payload has to stay honest.
type DocumentDiffEnvelope struct {
	EnvelopeMeta
	Data model.DocumentDiffSummary `json:"data"`
}

// DatasetFreshnessEnvelope is the success envelope carrying doc/306 P0a's
// dataset-level freshness summary (GET /api/v1/datasets/{id}/freshness). The three
// dimensions are three sibling objects with their own coverage; there is no
// aggregate score field and no single `freshness_state`.
type DatasetFreshnessEnvelope struct {
	EnvelopeMeta
	Data service.DatasetFreshness `json:"data"`
}

// FreshnessSourcePage carries one page of sources with the three dimensions kept
// apart per row.
type FreshnessSourcePage struct {
	response.Page
	Items []service.FreshnessSourceItem `json:"items"`
}

// FreshnessSourcePageEnvelope is the success envelope for
// GET /api/v1/datasets/{id}/freshness/sources.
type FreshnessSourcePageEnvelope struct {
	EnvelopeMeta
	Data FreshnessSourcePage `json:"data"`
}

// KnowledgeFreshnessOverviewEnvelope is the success envelope for
// GET /api/v1/knowledge-freshness/overview: one row per dataset plus totals, both
// computed from the same per-dimension counts.
type KnowledgeFreshnessOverviewEnvelope struct {
	EnvelopeMeta
	Data service.KnowledgeFreshnessOverview `json:"data"`
}

// FreshnessPolicySettingsEnvelope is the success envelope for
// GET/PUT/DELETE /api/v1/knowledge-freshness/policy: the workspace default plus
// every dataset that overrides it. The default is resolved without any dataset, so
// "what will a new dataset inherit" is answerable from this payload alone.
type FreshnessPolicySettingsEnvelope struct {
	EnvelopeMeta
	Data service.FreshnessPolicySettings `json:"data"`
}

// FreshnessPolicyEnvelope is the success envelope for the per-dataset policy
// endpoints and carries the *effective* view: the dataset's own fields plus the
// ones it inherits, with `source` naming the scope that answered.
type FreshnessPolicyEnvelope struct {
	EnvelopeMeta
	Data service.FreshnessPolicyView `json:"data"`
}

// ChangeEventListingEnvelope is the success envelope for
// GET /api/v1/datasets/{id}/change-events. It wraps a newest-first window rather than a
// `response.Page`, because the queue has no stable ordering to page through: rows enter
// and leave it while the reader looks, so `truncated` says "there is more" without a total
// that would be false by the time it rendered.
type ChangeEventListingEnvelope struct {
	EnvelopeMeta
	Data service.ChangeEventListing `json:"data"`
}

// ChangeEventEnvelope is the success envelope for both verdicts on one event —
// POST /api/v1/datasets/{id}/change-events/{event_id}/requeue and …/dismiss: the event as it
// stands after the transition, because the useful information after a verdict is what the
// row says now, not a 204 the client has to follow with a read.
//
// The two shapes are the same object on purpose: a requeue answers `status: pending`,
// `attempts: 0`, and a dismissal answers `status: ignored`, `ignored_reason: dismissed`,
// with both `can_requeue` and `can_dismiss` false in either case — one row type, two
// verdicts, and the console replaces the row it already has with this payload.
type ChangeEventEnvelope struct {
	EnvelopeMeta
	Data service.ChangeEventSummary `json:"data"`
}

// TenantChangeEventFeedEnvelope is the success envelope for GET /api/v1/change-events:
// the workspace queue. It carries exact per-status and per-dataset counts *and* one page of
// rows, because the two can truncate independently — `truncated` is about `items`,
// `datasets_truncated` is about `datasets`.
type TenantChangeEventFeedEnvelope struct {
	EnvelopeMeta
	Data service.TenantChangeEventFeed `json:"data"`
}

// TenantChangeEventOrphanListingEnvelope is the success envelope for
// GET /api/v1/change-events/orphans: the reconciler's findings as a read (doc/develop/345).
// It carries the denominator (`checked`) next to the two per-kind counts, because "0
// findings" over an empty sweep is not health, and the two per-class truncation flags,
// because a paged sweep can only report a floor for the class that ran out.
type TenantChangeEventOrphanListingEnvelope struct {
	EnvelopeMeta
	Data service.TenantChangeEventOrphanListing `json:"data"`
}

// LoginEnvelope is the success envelope carrying the token pair returned by POST /api/v1/auth/login.
type LoginEnvelope struct {
	EnvelopeMeta
	Data service.TokenResult `json:"data"`
}

// RefreshEnvelope is the success envelope carrying the rotated token pair returned by POST /api/v1/auth/refresh.
type RefreshEnvelope struct {
	EnvelopeMeta
	Data service.TokenResult `json:"data"`
}

// LogoutEnvelope is the success envelope carrying the acknowledgement returned by POST /api/v1/auth/logout.
type LogoutEnvelope struct {
	EnvelopeMeta
	Data LogoutResponse `json:"data"`
}

// MeEnvelope is the success envelope carrying the profile returned by GET /api/v1/auth/me.
type MeEnvelope struct {
	EnvelopeMeta
	Data MeResponse `json:"data"`
}

// OIDCStatusEnvelope is the success envelope carrying the SSO availability answer from GET /api/v1/auth/oidc/status.
type OIDCStatusEnvelope struct {
	EnvelopeMeta
	Data OIDCStatusResponse `json:"data"`
}

// UserPageEnvelope is the success envelope carrying a page of users (GET /api/v1/users).
type UserPageEnvelope struct {
	EnvelopeMeta
	Data UserPage `json:"data"`
}

// UserEnvelope is the success envelope carrying one user (POST /api/v1/users).
type UserEnvelope struct {
	EnvelopeMeta
	Data model.User `json:"data"`
}

// UserClearanceEnvelope is the success envelope carrying one user's document clearance (GET /api/v1/users/{id}/clearance).
type UserClearanceEnvelope struct {
	EnvelopeMeta
	Data UserClearanceResponse `json:"data"`
}

// ClearanceEnvelope is the success envelope carrying the clearance record written by PUT /api/v1/users/{id}/clearance.
type ClearanceEnvelope struct {
	EnvelopeMeta
	Data model.UserClearance `json:"data"`
}

// IDEnvelope is the success envelope carrying the `{id}` acknowledgement of a user/role/tenant mutation.
type IDEnvelope struct {
	EnvelopeMeta
	Data IDResponse `json:"data"`
}

// UserStatusEnvelope is the success envelope carrying the status echo of PUT /api/v1/users/{id}/status.
type UserStatusEnvelope struct {
	EnvelopeMeta
	Data UserStatusResponse `json:"data"`
}

// AssignRoleEnvelope is the success envelope carrying the role echo of PUT /api/v1/users/{id}/role.
type AssignRoleEnvelope struct {
	EnvelopeMeta
	Data AssignRoleResponse `json:"data"`
}

// RoleListEnvelope is the success envelope carrying the bare role array of GET /api/v1/roles.
type RoleListEnvelope struct {
	EnvelopeMeta
	Data []model.Role `json:"data"`
}

// PermissionCatalogEnvelope is the success envelope carrying the grantable (resource, actions) matrix of GET /api/v1/roles/permission-catalog.
type PermissionCatalogEnvelope struct {
	EnvelopeMeta
	Data []db.ResourceActions `json:"data"`
}

// PermissionListEnvelope is the success envelope carrying the rule array of GET /api/v1/roles/{id}/permissions.
type PermissionListEnvelope struct {
	EnvelopeMeta
	Data []model.Permission `json:"data"`
}

// RoleEnvelope is the success envelope carrying one role (POST/PUT /api/v1/roles…).
type RoleEnvelope struct {
	EnvelopeMeta
	Data model.Role `json:"data"`
}

// RolePermissionsEnvelope is the success envelope carrying the rule-count echo of PUT /api/v1/roles/{id}/permissions.
type RolePermissionsEnvelope struct {
	EnvelopeMeta
	Data RolePermissionsResponse `json:"data"`
}

// TenantPageEnvelope is the success envelope carrying a page of tenants (GET /api/v1/tenants).
type TenantPageEnvelope struct {
	EnvelopeMeta
	Data TenantPage `json:"data"`
}

// TenantEnvelope is the success envelope carrying one tenant (POST/PUT /api/v1/tenants…).
type TenantEnvelope struct {
	EnvelopeMeta
	Data model.Tenant `json:"data"`
}

// BatchTenantStatusEnvelope is the success envelope carrying the updated-count echo of PUT /api/v1/tenants/status.
type BatchTenantStatusEnvelope struct {
	EnvelopeMeta
	Data BatchTenantStatusResponse `json:"data"`
}

// --- source identity and ACL projections (doc/306 §11.7/§11.8, P1a) --------

// SourceIdentityRegistrationEnvelope is the success envelope of
// POST /api/v1/datasets/{id}/source-identities. `created` is the field that makes a
// retrying scanner honest: the same key registered twice answers `created=false` with
// the existing row instead of pretending to have written something.
type SourceIdentityRegistrationEnvelope struct {
	EnvelopeMeta
	Data SourceIdentityRegistration `json:"data"`
}

// SourceIdentityLookupEnvelope is the success envelope of the resolve read.
type SourceIdentityLookupEnvelope struct {
	EnvelopeMeta
	Data SourceIdentityLookup `json:"data"`
}

// SourceIdentityEnvelope is the success envelope of the confirm/disable writes.
type SourceIdentityEnvelope struct {
	EnvelopeMeta
	Data *model.SourceIdentityMap `json:"data"`
}

// SourceIdentityPage carries one page of mappings. The key itself is included only as
// troubleshooting text; every lookup is by hash, so a rendered page cannot be used to
// "fix" identity by editing a string.
type SourceIdentityPage struct {
	response.Page
	Items []model.SourceIdentityMap `json:"items"`
}

// SourceIdentityPageEnvelope is the success envelope of
// GET /api/v1/datasets/{id}/source-identities.
type SourceIdentityPageEnvelope struct {
	EnvelopeMeta
	Data SourceIdentityPage `json:"data"`
}

// ConnectorMappingList is the (unpaged) mapping set of one binding: a binding maps
// a handful of objects, and paging them would hide the one an operator is editing.
type ConnectorMappingList struct {
	Items []model.SourceMapping `json:"items"`
}

// ConnectorMappingListEnvelope is the success envelope of
// GET /api/v1/connectors/{id}/mappings.
type ConnectorMappingListEnvelope struct {
	EnvelopeMeta
	Data ConnectorMappingList `json:"data"`
}

// SaveConnectorMappingResponse reports the stored mapping and whether this write
// changed what the source renders to. `republished` is the answer to "did I just
// schedule a re-render of the whole dataset", which a version number alone does not
// tell a client.
type SaveConnectorMappingResponse struct {
	Mapping     model.SourceMapping `json:"mapping"`
	Republished bool                `json:"republished"`
}

// SaveConnectorMappingEnvelope is the success envelope of
// PUT /api/v1/connectors/{id}/mappings.
type SaveConnectorMappingEnvelope struct {
	EnvelopeMeta
	Data SaveConnectorMappingResponse `json:"data"`
}

// ConnectorTablesList is the (unpaged) table and view set of one binding's source
// with the binding's own side folded in (doc/410 §8.4). It is unpaged on purpose:
// discovery refuses more than dbMaxDiscoveredTables rather than truncating, because a
// truncated list reads as "this schema is small" and the detail page would then offer
// a subset of the source as if it were the whole source.
//
// `items` keeps its name from the pre-multi-table endpoint: the new fields are
// additive, so a reader that only walks `items[].name`/`columns` keeps working. The
// two lists beside it are the same facts grouped for the detail page — configured
// tables the source no longer has, and source tables the binding does not publish
// from. Neither one is an action: a gone table freezes and a new one waits for an
// explicit edit (doc/410 §3.4).
type ConnectorTablesList struct {
	Items      []service.ConnectorTableEntry `json:"items"`
	Missing    []service.ConnectorTableGone  `json:"missing"`
	PendingNew []string                      `json:"pending_new"`
}

// ConnectorTablesEnvelope is the success envelope of
// GET /api/v1/connectors/{id}/tables (doc/409 T06).
type ConnectorTablesEnvelope struct {
	EnvelopeMeta
	Data ConnectorTablesList `json:"data"`
}

// SuggestConnectorTablesRequest is the body of POST /api/v1/connectors/tables/suggest.
// The spec and credential travel in the body instead of referring to a saved connector:
// the wizard asks for a suggestion before any binding exists, and requiring a save first
// would put a half-configured connector in the operator's list.
type SuggestConnectorTablesRequest struct {
	Provider   string         `json:"provider" example:"postgresql"`
	Spec       map[string]any `json:"spec"`
	Credential map[string]any `json:"credential"`
	// Tables narrows the answer to the named tables; empty means the whole schema.
	Tables []string `json:"tables"`
	// Limit bounds the number of answers (default 100, cap 500).
	Limit int `json:"limit" example:"100"`
}

// SuggestConnectorTablesEnvelope is the success envelope of
// POST /api/v1/connectors/tables/suggest (doc/410 §8.2). The payload type is the
// service's own result, so the document cannot describe a shape the handler does not
// emit.
type SuggestConnectorTablesEnvelope struct {
	EnvelopeMeta
	Data *service.ConnectorSuggestResult `json:"data"`
}

// ValidateConnectorTablesRequest is the body of POST /api/v1/connectors/tables/validate
// (doc/410 §8.3). The spec and credential travel in the body for the same reason as
// suggest: validation runs before any binding exists.
type ValidateConnectorTablesRequest struct {
	Provider   string         `json:"provider" example:"postgresql"`
	Spec       map[string]any `json:"spec"`
	Credential map[string]any `json:"credential"`
	// Tables carries the mappings under test — the same `mapping` shape suggest
	// returned, so the wizard posts back what it showed.
	Tables []service.ConnectorValidateMapping `json:"tables"`
	// Probe=false stops after the static rules: the fast feedback the wizard uses
	// while the operator is still editing.
	Probe bool `json:"probe" example:"true"`
}

// ValidateConnectorTablesEnvelope is the success envelope of
// POST /api/v1/connectors/tables/validate. A refused mapping answers 400 with the
// same payload in the error's `data`, so the client renders one shape either way.
type ValidateConnectorTablesEnvelope struct {
	EnvelopeMeta
	Data *service.ConnectorValidateResult `json:"data"`
}

// AdoptConnectorTableRequest is the body of POST /api/v1/connectors/{id}/tables
// (doc/410 §8.4). One table and its mapping: the connection half is already stored,
// and an adoption that could rewrite it would be the whole-spec update this endpoint
// exists to avoid.
type AdoptConnectorTableRequest struct {
	Table string `json:"table" example:"orders"`
	// Mapping is the same shape `POST /connectors/tables/suggest` hands back, so the
	// dialog posts back what the operator reviewed instead of transcribing it.
	Mapping connectorpkg.TableMapping `json:"mapping"`
	// Probe runs the data-dependent checks before saving; nil means true.
	Probe *bool `json:"probe" example:"true"`
}

// AdoptConnectorTableEnvelope is the success envelope of POST
// /api/v1/connectors/{id}/tables. It echoes the validate verdict it ran, because
// "adopted" without the measurements behind it is a claim, not evidence.
type AdoptConnectorTableEnvelope struct {
	EnvelopeMeta
	Data *service.ConnectorTableAdoptResult `json:"data"`
}

// ConnectorTableSuggestEnvelope is the success envelope of GET
// /api/v1/connectors/{id}/tables/suggest, for one table of an existing binding.
type ConnectorTableSuggestEnvelope struct {
	EnvelopeMeta
	Data *service.ConnectorSuggestResult `json:"data"`
}

// RetireConnectorTablesRequest is the body of POST
// /api/v1/connectors/{id}/tables/retire (doc/410 §3.4). `mass_removal_approved` is
// a separate field from the table list on purpose: it is a second question, and the
// answer to "which tables" must not answer "and discard most of the dataset" too.
type RetireConnectorTablesRequest struct {
	Tables []string `json:"tables" example:"orders,order_items"`
	// MassRemovalApproved is required only above the mass-removal threshold; the
	// preview says whether this request will need it.
	MassRemovalApproved bool `json:"mass_removal_approved" example:"false"`
}

// ConnectorSampleRequest is the body of POST /api/v1/connectors/{id}/sample. `limit`
// defaults to 3 and is capped at 5: every entry is a full object download, and the
// endpoint answers "is this the right source, with the right shape" rather than
// dumping a bucket through the API.
type ConnectorSampleRequest struct {
	Limit int `json:"limit" example:"3"`
}

// ConnectorSampleEnvelope is the success envelope of POST
// /api/v1/connectors/{id}/sample. Each item carries the bytes a run would upload
// (`text`, capped at 2,000 runes) or says why there is no excerpt
// (`omitted`: binary / large / empty) or why it could not be read (`error`). An
// empty block would read as "this document is empty", which is a different and
// wrong claim, so the three states never collapse.
type ConnectorSampleEnvelope struct {
	EnvelopeMeta
	Data *service.ConnectorSample `json:"data"`
}

// ConnectorTableRetirePreviewEnvelope is the success envelope of GET
// /api/v1/connectors/{id}/tables/retire.
type ConnectorTableRetirePreviewEnvelope struct {
	EnvelopeMeta
	Data *service.ConnectorTableRetirePreview `json:"data"`
}

// ConnectorTableRetireEnvelope is the success envelope of POST
// /api/v1/connectors/{id}/tables/retire.
type ConnectorTableRetireEnvelope struct {
	EnvelopeMeta
	Data *service.ConnectorTableRetireResult `json:"data"`
}

// ConfirmConnectorRekeyRequest is the body of POST /api/v1/connectors/{id}/rekey
// (doc/410 §4.3). `confirm` has no default: the whole point of the endpoint is that a
// caller says yes to a number it read from the preview, so a missing field is a 409
// rather than an implicit yes.
type ConfirmConnectorRekeyRequest struct {
	Confirm bool `json:"confirm" example:"true"`
}

// ConnectorRekeyEnvelope is the success envelope of both re-key routes. The preview
// and the confirmation answer the same payload on purpose: after approval the numbers
// are still the numbers, and a client that showed them before is showing the same
// thing it approved.
type ConnectorRekeyEnvelope struct {
	EnvelopeMeta
	Data *service.ConnectorRekeyPreview `json:"data"`
}

// ConnectorACLPolicyEnvelope is the success envelope of
// GET|PUT /api/v1/connectors/{id}/acl-policy. A binding with no stored row answers the
// effective default (`restricted`, version 0) rather than 404: "never promised an ACL"
// and "restricted" are the same permission state, and a 404 would invite the UI to
// render it as an error.
type ConnectorACLPolicyEnvelope struct {
	EnvelopeMeta
	Data *model.ConnectorACLPolicy `json:"data"`
}

// SourceACLProjectionEnvelope is the success envelope of the projection writes.
type SourceACLProjectionEnvelope struct {
	EnvelopeMeta
	Data *model.SourceACLProjection `json:"data"`
}

// SourceACLProjectionList is the (unpaged) dataset projection set: one row per engine
// document, which is bounded by the dataset, and paging it would hide exactly the rows
// an operator is looking for.
type SourceACLProjectionList struct {
	Items []model.SourceACLProjection `json:"items"`
}

// SourceACLProjectionListEnvelope is the success envelope of
// GET /api/v1/datasets/{id}/acl-projections.
type SourceACLProjectionListEnvelope struct {
	EnvelopeMeta
	Data SourceACLProjectionList `json:"data"`
}

// SupersedeLogicalDocumentVersionEnvelope is the 200 payload of POST
// /api/v1/logical-documents/{id}/supersede: the revision that is now online. The
// 202 payload of the same route is `PublishIntentEnvelope` (P1b) — one route, two
// honest answers, and the status code is what tells them apart.
type SupersedeLogicalDocumentVersionEnvelope struct {
	EnvelopeMeta
	Data *service.VersionPublishResult `json:"data"`
}

// PublishQueueEnvelope is the success envelope of
// GET /api/v1/datasets/{id}/publish-queue. `items` is a page, `totals` is the whole
// queue: the two are different denominators and are drawn as two numbers, never one.
type PublishQueueEnvelope struct {
	EnvelopeMeta
	Data service.PublishQueue `json:"data"`
}

// RollbackLogicalDocumentVersionEnvelope is the 200 payload of POST
// /api/v1/logical-documents/{id}/rollback: the revision that is online again. The 202
// payload of the same route is `PublishIntentEnvelope`, exactly like `supersede` — one
// route, two honest answers, and the status code is what tells them apart.
type RollbackLogicalDocumentVersionEnvelope struct {
	EnvelopeMeta
	Data *service.VersionPublishResult `json:"data"`
}

// PublishIntentEnvelope is the 202 payload of POST
// /api/v1/logical-documents/{id}/supersede: the intent the gate recorded. It is a
// different answer than the 200 body on purpose — one says "online now", the other
// says "waiting, here is why".
type PublishIntentEnvelope struct {
	EnvelopeMeta
	Data model.VersionPublishAttempt `json:"data"`
}

// PublishIntentDecisionEnvelope is the success envelope of
// POST /api/v1/logical-documents/{id}/publish-intents/{intentId}/decision: the
// closed intent, plus the publish result when approving released it.
type PublishIntentDecisionEnvelope struct {
	EnvelopeMeta
	Data service.PublishIntentDecision `json:"data"`
}

// PublishAttemptListEnvelope is the success envelope of
// GET /api/v1/datasets/{id}/publish-attempts. `items` is a page and `totals` counts the
// whole dataset, exactly like the publish queue: three disjoint buckets
// (`resolvable`/`blocked`/`reconciling`) that add up to `open`, so a panel can show
// "two of five are waiting for you" without a second request.
type PublishAttemptListEnvelope struct {
	EnvelopeMeta
	Data service.PublishAttemptList `json:"data"`
}

// RemovedSourceListEnvelope is the success envelope of
// GET /api/v1/datasets/{id}/incremental/removed. `items` carries the server's restore
// verdict per row (`can_restore` / `restore_refusal` / `restore_action`) and `totals`
// counts the whole dataset before any client-side filtering (doc/371 §2).
type RemovedSourceListEnvelope struct {
	EnvelopeMeta
	Data service.RemovedSourceList `json:"data"`
}

// PublishAttemptResolutionEnvelope is the success envelope of
// POST /api/v1/logical-documents/{id}/publish-attempts/{attemptId}/resolution: what the
// release actually wrote, including the engine phase it verified and the revision status
// it restored (empty when the row never recorded one).
type PublishAttemptResolutionEnvelope struct {
	EnvelopeMeta
	Data service.PublishAttemptResolution `json:"data"`
}

// SensitivityRoutingPolicyListEnvelope is the success envelope of
// GET /api/v1/sensitivity-routing/policies: every rule of the tenant ordered
// public → confidential (doc/develop/419 row 11).
type SensitivityRoutingPolicyListEnvelope struct {
	EnvelopeMeta
	Data []model.SensitivityRoutingPolicy `json:"data"`
}

// SensitivityRoutingPolicyEnvelope is the success envelope of
// POST /api/v1/sensitivity-routing/policies (upsert by sensitivity).
type SensitivityRoutingPolicyEnvelope struct {
	EnvelopeMeta
	Data model.SensitivityRoutingPolicy `json:"data"`
}

// DataScopeActivationRequest is the body of POST /api/v1/data-scope/activation-requests.
type DataScopeActivationRequest struct {
	Reason string `json:"reason"`
}

// DataScopePolicyInputChangeRequest is the body of POST /api/v1/data-scope/policy-input-changes.
type DataScopePolicyInputChangeRequest struct {
	Reason string `json:"reason"`
}

// DataScopeApprovalAcceptedEnvelope is the 202 envelope of the six DataScope request routes.
type DataScopeApprovalAcceptedEnvelope struct {
	EnvelopeMeta
	Data ApprovalAcceptedResponse `json:"data"`
}

// DataScopePolicyVersionResponse is the payload of POST /api/v1/data-scope/policy-input-changes.
type DataScopePolicyVersionResponse struct {
	PolicyVersion int64 `json:"policy_version"`
}

// DataScopePolicyVersionEnvelope is the success envelope of POST /api/v1/data-scope/policy-input-changes.
type DataScopePolicyVersionEnvelope struct {
	EnvelopeMeta
	Data DataScopePolicyVersionResponse `json:"data"`
}

// DataScopePurgeResponse is the payload of POST /api/v1/data-scope/purge-expired.
type DataScopePurgeResponse struct {
	Purged int `json:"purged"`
}

// DataScopePurgeEnvelope is the success envelope of POST /api/v1/data-scope/purge-expired.
type DataScopePurgeEnvelope struct {
	EnvelopeMeta
	Data DataScopePurgeResponse `json:"data"`
}

// DataScopeDecisionEnvelope is the success envelope of GET /api/v1/data-scope/decisions/{requestId}/explanation.
type DataScopeDecisionEnvelope struct {
	EnvelopeMeta
	Data *model.DataScopeDecision `json:"data"`
}

// DataScopeModeEnvelope is the success envelope of PUT /api/v1/data-scope/mode.
type DataScopeModeEnvelope struct {
	EnvelopeMeta
	Data DataScopeModeResponse `json:"data"`
}

// DataScopeDiagnosticsEnvelope is the success envelope of GET /api/v1/data-scope/diagnostics.
type DataScopeDiagnosticsEnvelope struct {
	EnvelopeMeta
	Data service.DataScopeDiagnostics `json:"data"`
}

// DataScopeUnresolvedAssistantsEnvelope is the success envelope of
// GET /api/v1/data-scope/unresolved-assistants.
type DataScopeUnresolvedAssistantsEnvelope struct {
	EnvelopeMeta
	Data service.DataScopeUnresolvedAssistantList `json:"data"`
}

// NotificationListEnvelope is the success envelope of GET /api/v1/notifications:
// one page of the caller's own inbox (doc/develop/419 row 6).
type NotificationListEnvelope struct {
	EnvelopeMeta
	Data response.Page `json:"data"`
}

// NotificationSubscriptionEnvelope is the success envelope of
// GET/PUT /api/v1/notifications/subscriptions: the eight switches with defaults
// applied.
type NotificationSubscriptionEnvelope struct {
	EnvelopeMeta
	Data service.NotificationSubscriptionView `json:"data"`
}

// GovernanceDefaultsPutRequest is the full-replacement body of
// PUT /api/v1/knowledge-lifecycle/governance-defaults (doc/develop/435 §3.3).
// All six default keys are required and may be explicitly null; reason is required.
type GovernanceDefaultsPutRequest struct {
	ExpectedPolicyVersion     int64   `json:"expected_policy_version" example:"0"`
	DefaultOwnerTeamID        *string `json:"default_owner_team_id"`
	DefaultSensitivity        *string `json:"default_sensitivity"`
	DefaultBusinessDomain     *string `json:"default_business_domain"`
	DefaultValidityMode       *string `json:"default_validity_mode" enums:"expires,indefinite"`
	DefaultValidityDays       *int    `json:"default_validity_days"`
	DefaultReviewIntervalDays *int    `json:"default_review_interval_days"`
	Reason                    string  `json:"reason" example:"初始化租户默认治理策略"`
}

// GovernanceConfirmOwnerField is the owner branch of a governance confirm request.
type GovernanceConfirmOwnerField struct {
	OwnerID     *string `json:"owner_id,omitempty"`
	OwnerTeamID *string `json:"owner_team_id,omitempty"`
	Reason      *string `json:"reason,omitempty"`
}

// GovernanceConfirmSensitivityField is the sensitivity branch of a governance confirm request.
type GovernanceConfirmSensitivityField struct {
	Value  string `json:"value" enums:"public,internal,restricted,confidential,top_secret"`
	Reason string `json:"reason"`
}

// GovernanceConfirmBusinessDomainField is the business-domain branch.
type GovernanceConfirmBusinessDomainField struct {
	Value  string  `json:"value"`
	Reason *string `json:"reason,omitempty"`
}

// GovernanceConfirmValidityField is the validity branch.
type GovernanceConfirmValidityField struct {
	Mode      string  `json:"mode" enums:"expires,indefinite"`
	ExpiresAt *string `json:"expires_at,omitempty"`
	Reason    string  `json:"reason"`
}

// GovernanceConfirmReviewField is the review branch.
type GovernanceConfirmReviewField struct {
	IntervalDays   *int    `json:"interval_days,omitempty"`
	InheritDefault *bool   `json:"inherit_default,omitempty"`
	Reason         *string `json:"reason,omitempty"`
}

// GovernanceConfirmFields is the partial field map of POST
// /api/v1/datasets/{id}/governance/confirm. Absent keys are left untouched.
type GovernanceConfirmFields struct {
	Owner          *GovernanceConfirmOwnerField          `json:"owner,omitempty"`
	Sensitivity    *GovernanceConfirmSensitivityField    `json:"sensitivity,omitempty"`
	BusinessDomain *GovernanceConfirmBusinessDomainField `json:"business_domain,omitempty"`
	Validity       *GovernanceConfirmValidityField       `json:"validity,omitempty"`
	Review         *GovernanceConfirmReviewField         `json:"review,omitempty"`
}

// GovernanceConfirmRequest is the strict body of POST
// /api/v1/datasets/{id}/governance/confirm.
type GovernanceConfirmRequest struct {
	ExpectedGovernanceVersion int64                   `json:"expected_governance_version" example:"3"`
	Fields                    GovernanceConfirmFields `json:"fields"`
}

// GovernanceClaimRequest is the strict body of POST
// /api/v1/datasets/{id}/governance/claim. Omitting owner_team_id keeps the
// current team, explicit null or "" clears it.
type GovernanceClaimRequest struct {
	ExpectedGovernanceVersion int64   `json:"expected_governance_version" example:"3"`
	OwnerTeamID               *string `json:"owner_team_id,omitempty"`
	Reason                    *string `json:"reason,omitempty"`
}

// GovernanceDefaultsEnvelope is the success envelope of
// GET /api/v1/knowledge-lifecycle/governance-defaults and the 409 data of its PUT.
type GovernanceDefaultsEnvelope struct {
	EnvelopeMeta
	Data service.DefaultsView `json:"data"`
}

// GovernanceDefaultsPutEnvelope is the success envelope of
// PUT /api/v1/knowledge-lifecycle/governance-defaults.
type GovernanceDefaultsPutEnvelope struct {
	EnvelopeMeta
	Data service.DefaultsPutView `json:"data"`
}

// DatasetGovernanceEnvelope is the success envelope of GET/POST dataset governance
// routes; its data is also the 409 latest snapshot of confirm/claim.
type DatasetGovernanceEnvelope struct {
	EnvelopeMeta
	Data service.DatasetGovernanceView `json:"data"`
}

// GovernanceTodoPageEnvelope is the success envelope of
// GET /api/v1/knowledge-lifecycle/governance-todos.
type GovernanceTodoPageEnvelope struct {
	EnvelopeMeta
	Data service.GovernanceTodoPage `json:"data"`
}

// Asset360Envelope is the success envelope of GET /api/v1/assets/{assetType}/{assetId}.
type Asset360Envelope struct {
	EnvelopeMeta
	Data service.Asset360View `json:"data"`
}

// KnowledgeChangeCaseEnvelope is the success envelope of change case mutations
// and single-case reads.
type KnowledgeChangeCaseEnvelope struct {
	EnvelopeMeta
	Data *model.KnowledgeChangeCase `json:"data"`
}

// KnowledgeChangeCaseDetailEnvelope is the success envelope of the change
// case expert-layer read (case, impact items, publish debt, controls, audit
// timeline).
type KnowledgeChangeCaseDetailEnvelope struct {
	EnvelopeMeta
	Data service.KnowledgeChangeCaseDetail `json:"data"`
}

// KnowledgeChangeCasePage is the paginated change case list payload.
type KnowledgeChangeCasePage struct {
	Items    []model.KnowledgeChangeCase `json:"items"`
	Total    int64                       `json:"total"`
	Page     int                         `json:"page"`
	PageSize int                         `json:"page_size"`
}

// KnowledgeChangeCaseListEnvelope is the success envelope of GET
// /api/v1/knowledge-ops/change-cases.
type KnowledgeChangeCaseListEnvelope struct {
	EnvelopeMeta
	Data KnowledgeChangeCasePage `json:"data"`
}

// KnowledgeLifecycleDependencyPage is the asset dependency list payload.
type KnowledgeLifecycleDependencyPage struct {
	Items               []model.AssetDependency `json:"items"`
	RelationIndexStatus string                  `json:"relation_index_status"`
}

// KnowledgeLifecycleDependencyEnvelope is the success envelope of GET
// /api/v1/knowledge-lifecycle/dependencies.
type KnowledgeLifecycleDependencyEnvelope struct {
	EnvelopeMeta
	Data KnowledgeLifecycleDependencyPage `json:"data"`
}

// ReportCitationImpactEnvelope is the success envelope of GET
// /api/v1/reports/citation-impact.
type ReportCitationImpactEnvelope struct {
	EnvelopeMeta
	Data *service.ReportCitationImpactView `json:"data"`
}

// KnowledgeRetrievalControlEnvelope is the success envelope of cleanup retry.
type KnowledgeRetrievalControlEnvelope struct {
	EnvelopeMeta
	Data *model.RetrievalControl `json:"data"`
}

// QualityLayersEnvelope is the success envelope of GET /api/v1/quality/layers.
type QualityLayersEnvelope struct {
	EnvelopeMeta
	Data *service.QualityLayersView `json:"data"`
}

// QualityGateEnvelope is the success envelope of GET /api/v1/datasets/{id}/quality-gates.
type QualityGateEnvelope struct {
	EnvelopeMeta
	Data *service.QualityGateView `json:"data"`
}

// AnswerJudgeProtocolEnvelope is the success envelope of protocol create/read.
type AnswerJudgeProtocolEnvelope struct {
	EnvelopeMeta
	Data *model.AnswerJudgeProtocol `json:"data"`
}

// AnswerJudgeProtocolListEnvelope is the success envelope of protocol list.
type AnswerJudgeProtocolListEnvelope struct {
	EnvelopeMeta
	Data []model.AnswerJudgeProtocol `json:"data"`
}

// AnswerJudgeCalibrationEnvelope is the success envelope of calibration create/read.
type AnswerJudgeCalibrationEnvelope struct {
	EnvelopeMeta
	Data *model.AnswerJudgeCalibration `json:"data"`
}

// AnswerJudgeCalibrationListEnvelope is the success envelope of calibration list.
type AnswerJudgeCalibrationListEnvelope struct {
	EnvelopeMeta
	Data []model.AnswerJudgeCalibration `json:"data"`
}

// TenantEvalJudgePolicyEnvelope is the success envelope of eval judge policy.
type TenantEvalJudgePolicyEnvelope struct {
	EnvelopeMeta
	Data *model.TenantEvalJudgePolicy `json:"data"`
}

// KnowledgeValidationWaitEnvelope is the 200/202 envelope of E2 validation with an eval set.
type KnowledgeValidationWaitEnvelope struct {
	EnvelopeMeta
	Data *service.KnowledgeValidationWait `json:"data"`
}

// EvalCaseEnvelope is the success envelope of eval case confirmation.
type EvalCaseEnvelope struct {
	EnvelopeMeta
	Data *model.EvalCase `json:"data"`
}

// QualitySampleBatchPage is the paginated batch list payload.
type QualitySampleBatchPage struct {
	Items    []model.QualitySampleBatch `json:"items"`
	Total    int64                      `json:"total"`
	Page     int                        `json:"page"`
	PageSize int                        `json:"page_size"`
}

// QualitySampleItemPage is the paginated sample item payload.
type QualitySampleItemPage struct {
	Items    []model.QualitySampleItem `json:"items"`
	Total    int64                     `json:"total"`
	Page     int                       `json:"page"`
	PageSize int                       `json:"page_size"`
}

// WeeklyQualityReportPage is the paginated weekly report list payload.
type WeeklyQualityReportPage struct {
	Items    []weeklyQualityReportView `json:"items"`
	Total    int64                     `json:"total"`
	Page     int                       `json:"page"`
	PageSize int                       `json:"page_size"`
}

// AnswerJudgeRunPage is the paginated judge run list payload.
type AnswerJudgeRunPage struct {
	Items    []model.AnswerJudgeRun `json:"items"`
	Total    int64                  `json:"total"`
	Page     int                    `json:"page"`
	PageSize int                    `json:"page_size"`
}

// RunQualitySamplesEnvelope is the success envelope of POST /api/v1/knowledge-ops/samples/run.
type RunQualitySamplesEnvelope struct {
	EnvelopeMeta
	Data runQualitySamplesResponse `json:"data"`
}

// QualitySampleBatchListEnvelope is the success envelope of GET /api/v1/knowledge-ops/samples/batches.
type QualitySampleBatchListEnvelope struct {
	EnvelopeMeta
	Data QualitySampleBatchPage `json:"data"`
}

// QualitySampleItemListEnvelope is the success envelope of GET /api/v1/knowledge-ops/samples/batches/{batchId}/items.
type QualitySampleItemListEnvelope struct {
	EnvelopeMeta
	Data QualitySampleItemPage `json:"data"`
}

// QualitySampleItemEnvelope is the success envelope of sample review and assignment.
type QualitySampleItemEnvelope struct {
	EnvelopeMeta
	Data *model.QualitySampleItem `json:"data"`
}

// WeeklyQualityReportEnvelope is the success envelope of weekly report reads.
type WeeklyQualityReportEnvelope struct {
	EnvelopeMeta
	Data weeklyQualityReportView `json:"data"`
}

// WeeklyQualityReportListEnvelope is the success envelope of GET /api/v1/knowledge-ops/weekly-reports.
type WeeklyQualityReportListEnvelope struct {
	EnvelopeMeta
	Data WeeklyQualityReportPage `json:"data"`
}

// GenerateWeeklyQualityReportEnvelope is the success envelope of POST /api/v1/knowledge-ops/weekly-reports/generate.
type GenerateWeeklyQualityReportEnvelope struct {
	EnvelopeMeta
	Data generateWeeklyQualityReportResponse `json:"data"`
}

// AnswerJudgeRunEnvelope is the success envelope of judge run request and read.
type AnswerJudgeRunEnvelope struct {
	EnvelopeMeta
	Data *model.AnswerJudgeRun `json:"data"`
}

// AnswerJudgeRunListEnvelope is the success envelope of GET /api/v1/eval-judge/runs.
type AnswerJudgeRunListEnvelope struct {
	EnvelopeMeta
	Data AnswerJudgeRunPage `json:"data"`
}

// FeedbackLocalizationEnvelope is the success envelope of
// GET /api/v1/knowledge-ops/events/{id}/localization. It embeds the read-only
// localization view assembled from existing evidence tables.
type FeedbackLocalizationEnvelope struct {
	EnvelopeMeta
	Data *service.FeedbackLocalizationView `json:"data"`
}

// KnowledgeTagAssignmentRequest is the full-replacement tag body of
// PUT /api/v1/datasets/{id}/tags and PUT /api/v1/datasets/{id}/documents/{docId}/tags (G3).
type KnowledgeTagAssignmentRequest struct {
	TagIDs []string `json:"tag_ids"`
}

// KnowledgeTagDeletedResponse is the acknowledgement of DELETE /api/v1/knowledge-tags/{id}.
type KnowledgeTagDeletedResponse struct {
	Deleted bool   `json:"deleted"`
	ID      string `json:"id"`
}

// KnowledgeTagListEnvelope is the success envelope of GET /api/v1/knowledge-tags.
type KnowledgeTagListEnvelope struct {
	EnvelopeMeta
	Data []service.KnowledgeTagSummary `json:"data"`
}

// KnowledgeTagEnvelope is the success envelope of tag create and update.
type KnowledgeTagEnvelope struct {
	EnvelopeMeta
	Data service.KnowledgeTagSummary `json:"data"`
}

// KnowledgeTagDeletedEnvelope is the success envelope of DELETE /api/v1/knowledge-tags/{id}.
type KnowledgeTagDeletedEnvelope struct {
	EnvelopeMeta
	Data KnowledgeTagDeletedResponse `json:"data"`
}

// KnowledgeTagDatasetsEnvelope is the success envelope of GET /api/v1/knowledge-tags/{id}/datasets.
type KnowledgeTagDatasetsEnvelope struct {
	EnvelopeMeta
	Data []service.DatasetSummary `json:"data"`
}

// KnowledgeTagAssignmentEnvelope is the success envelope of dataset/document tag reads and writes.
type KnowledgeTagAssignmentEnvelope struct {
	EnvelopeMeta
	Data []model.KnowledgeTag `json:"data"`
}

// ConversationOpsDashboardEnvelope is the success envelope of GET /api/v1/conversation-ops/summary.
type ConversationOpsDashboardEnvelope struct {
	EnvelopeMeta
	Data service.ConversationOpsDashboard `json:"data"`
}

// ConversationOpsSessionPage is the paginated metadata-only session list payload.
type ConversationOpsSessionPage struct {
	response.Page
	Items []model.ConversationOpsSession `json:"items"`
}

// ConversationOpsSessionListEnvelope is the success envelope of GET /api/v1/conversation-ops/sessions.
type ConversationOpsSessionListEnvelope struct {
	EnvelopeMeta
	Data ConversationOpsSessionPage `json:"data"`
}

// ConversationOpsSessionDetailEnvelope is the success envelope of GET /api/v1/conversation-ops/sessions/{sessionId}.
type ConversationOpsSessionDetailEnvelope struct {
	EnvelopeMeta
	Data service.ConversationOpsSessionDetail `json:"data"`
}

// ConversationWelcomeEnvelope is the success envelope of GET /api/v1/conversation/welcome.
type ConversationWelcomeEnvelope struct {
	EnvelopeMeta
	Data service.ConversationWelcome `json:"data"`
}

// KnowledgeTaskRetrievalTestEnvelope is the success envelope of
// POST /api/v1/knowledge-tasks/{id}/retrieval-test (C2).
type KnowledgeTaskRetrievalTestEnvelope struct {
	EnvelopeMeta
	Data service.KnowledgeTaskRetrievalTestResponse `json:"data"`
}
