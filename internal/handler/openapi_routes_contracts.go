package handler

// Hand-written OpenAPI contracts for the auth / users / roles / tenants surface
// (doc/310 §22.4 T310-01, batch 1).
//
// Why these annotations do not live next to the handlers, and why they are not in
// `openapi_routes_gen.go`:
//
//   * swag resolves a qualified type (`model.Role`, `response.Page`) through the
//     **imports of the file the annotation is in**. The generated stub file imports
//     only `docs`, so a contract written there fails generation with "cannot find type
//     definition: model.Role" — the annotation is not wrong, it is just unreadable to
//     the parser.
//   * every `@Param … body` / `@Success … data=` below names the very type the handler
//     binds or emits (`internal/handler/openapi_contracts.go`). A rename breaks the
//     build, not just the document.
//
// The `var` block at the bottom is what makes that true: each type an annotation names
// is referenced here, so deleting or renaming one is a compile error in this file.
//
// Nothing regenerates this file. Adding a route means writing its contract here (or in
// the stub file if it needs no cross-package type) and running `make api`.

import (
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/docs"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// contractRequestDataScopeActivation documents POST /api/v1/data-scope/activation-requests.
//
// @Summary 提交租户 DataScope 激活审批
// @Description 需要 manage:data-scope。提交共享审批后由 DataScope 审批执行器调用 InitializeTenantPolicy；无匹配审批策略时返回 40000。
// @Tags data-scope
// @ID requestDataScopeActivation
// @Param Idempotency-Key header string true "幂等键（1-128 URL-safe 字符）"
// @Accept json
// @Produce json
// @Param body body DataScopeActivationRequest true "激活原因"
// @Success 202 {object} DataScopeApprovalAcceptedEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40000 / 40087 / 40088"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:data-scope 权限"
// @Failure 429 {object} docs.Envelope "错误码 42940"
// @Security BearerAuth
// @Router /api/v1/data-scope/activation-requests [post]
func contractRequestDataScopeActivation() {}

// contractRequestDataScopeGrant documents POST /api/v1/data-scope/grant-requests.
//
// @Summary 提交 DataScope 授权审批
// @Description 需要 manage:data-scope。object_id 由服务层按授权七元组生成，审批通过后由执行器调用 GrantDataScope。
// @Tags data-scope
// @ID requestDataScopeGrant
// @Param Idempotency-Key header string true "幂等键（1-128 URL-safe 字符）"
// @Accept json
// @Produce json
// @Param body body service.DataScopeGrantRequest true "授权请求"
// @Success 202 {object} DataScopeApprovalAcceptedEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40000 / 40087 / 40088"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:data-scope 权限"
// @Failure 429 {object} docs.Envelope "错误码 42940"
// @Security BearerAuth
// @Router /api/v1/data-scope/grant-requests [post]
func contractRequestDataScopeGrant() {}

// contractRequestDataScopeRevoke documents POST /api/v1/data-scope/grants/{id}/revoke-requests.
//
// @Summary 提交 DataScope 授权撤销审批
// @Description 需要 manage:data-scope。审批通过后由执行器调用 RevokeDataScopeGrant；撤销会写不可变审计快照。
// @Tags data-scope
// @ID requestDataScopeRevoke
// @Param Idempotency-Key header string true "幂等键（1-128 URL-safe 字符）"
// @Accept json
// @Produce json
// @Param id path string true "授权 ID"
// @Param body body service.DataScopeRevokeRequest true "撤销请求"
// @Success 202 {object} DataScopeApprovalAcceptedEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40000 / 40087 / 40088"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:data-scope 权限"
// @Failure 404 {object} docs.Envelope "授权不存在"
// @Failure 429 {object} docs.Envelope "错误码 42940"
// @Security BearerAuth
// @Router /api/v1/data-scope/grants/{id}/revoke-requests [post]
func contractRequestDataScopeRevoke() {}

// contractRequestDataScopeCapability documents POST /api/v1/data-scope/capability-requests.
//
// @Summary 提交 DataScope 能力声明审批
// @Description 需要 manage:data-scope。审批通过后由执行器调用 DeclareDataScopeCapability，证据字段必填。
// @Tags data-scope
// @ID requestDataScopeCapability
// @Param Idempotency-Key header string true "幂等键（1-128 URL-safe 字符）"
// @Accept json
// @Produce json
// @Param body body service.DataScopeCapabilityRequest true "能力声明请求"
// @Success 202 {object} DataScopeApprovalAcceptedEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40000 / 40087 / 40088"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:data-scope 权限"
// @Failure 429 {object} docs.Envelope "错误码 42940"
// @Security BearerAuth
// @Router /api/v1/data-scope/capability-requests [post]
func contractRequestDataScopeCapability() {}

// contractRequestDataScopePassthroughException documents POST /api/v1/data-scope/passthrough-exception-requests.
//
// @Summary 提交 DataScope 透传例外审批
// @Description 需要 manage:data-scope。审批通过后由执行器调用 CreatePassthroughException；默认关闭，必须附残差风险告知。
// @Tags data-scope
// @ID requestDataScopePassthroughException
// @Param Idempotency-Key header string true "幂等键（1-128 URL-safe 字符）"
// @Accept json
// @Produce json
// @Param body body service.DataScopePassthroughExceptionRequest true "透传例外请求"
// @Success 202 {object} DataScopeApprovalAcceptedEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40000 / 40087 / 40088"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:data-scope 权限"
// @Failure 429 {object} docs.Envelope "错误码 42940"
// @Security BearerAuth
// @Router /api/v1/data-scope/passthrough-exception-requests [post]
func contractRequestDataScopePassthroughException() {}

// contractRequestDataScopeEmergencyException documents POST /api/v1/data-scope/emergency-exception-requests.
//
// @Summary 提交 DataScope 紧急例外审批
// @Description 需要 manage:data-scope。审批通过后由执行器调用 CreateEmergencyException；显式拒绝不可被覆盖。
// @Tags data-scope
// @ID requestDataScopeEmergencyException
// @Param Idempotency-Key header string true "幂等键（1-128 URL-safe 字符）"
// @Accept json
// @Produce json
// @Param body body service.DataScopeEmergencyExceptionRequest true "紧急例外请求"
// @Success 202 {object} DataScopeApprovalAcceptedEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40000 / 40087 / 40088"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:data-scope 权限"
// @Failure 429 {object} docs.Envelope "错误码 42940"
// @Security BearerAuth
// @Router /api/v1/data-scope/emergency-exception-requests [post]
func contractRequestDataScopeEmergencyException() {}

// contractNotifyDataScopePolicyInputChanged documents POST /api/v1/data-scope/policy-input-changes.
//
// @Summary 通知 DataScope 策略输入发生变化
// @Description 需要 manage:data-scope。调用 NotifyPolicyInputChanged 递增租户策略版本并写入审计事件。
// @Tags data-scope
// @ID notifyDataScopePolicyInputChanged
// @Accept json
// @Produce json
// @Param body body DataScopePolicyInputChangeRequest true "变更原因"
// @Success 200 {object} DataScopePolicyVersionEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40000"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:data-scope 权限或错误码 41301 / 41302"
// @Security BearerAuth
// @Router /api/v1/data-scope/policy-input-changes [post]
func contractNotifyDataScopePolicyInputChanged() {}

// contractPurgeExpiredDataScopeFacts documents POST /api/v1/data-scope/purge-expired.
//
// @Summary 清理当前租户过期的 DataScope 事实
// @Description 需要 manage:data-scope。调用 PurgeExpiredDataScopeFacts，删除过期授权并逐条写入审计事件。
// @Tags data-scope
// @ID purgeExpiredDataScopeFacts
// @Accept json
// @Produce json
// @Param body body object false "无需请求体"
// @Success 200 {object} DataScopePurgeEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:data-scope 权限或错误码 41301 / 41302"
// @Security BearerAuth
// @Router /api/v1/data-scope/purge-expired [post]
func contractPurgeExpiredDataScopeFacts() {}

// contractExplainDataScopeDecision documents GET /api/v1/data-scope/decisions/{requestId}/explanation.
//
// @Summary 读取一条 DataScope 判定解释
// @Description 需要 read:data-scope。调用 ExplainDataScopeDecision 返回不可变判定解释；无权限时统一拒绝，不枚举请求是否存在。
// @Tags data-scope
// @ID explainDataScopeDecision
// @Produce json
// @Param requestId path string true "请求 ID"
// @Success 200 {object} DataScopeDecisionEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40000"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:data-scope 权限或错误码 41315"
// @Failure 404 {object} docs.Envelope "判定不存在"
// @Security BearerAuth
// @Router /api/v1/data-scope/decisions/{requestId}/explanation [get]
func contractExplainDataScopeDecision() {}

// contractChangeDataScopeMode documents PUT /api/v1/data-scope/mode.
//
// @Summary 切换 DataScope 运行模式（受限/恢复）
// @Description 需要 manage:data-scope。restricted 为回滚第二层（拒绝受影响业务，保留无业务内容的诊断通道）；enforcing 为恢复，必须附恢复前检查/安全回归证据。紧急例外模式不能直接写入，只能由已批准且限时的紧急例外派生；显式拒绝不可被任何例外覆盖。
// @Tags data-scope
// @ID changeDataScopeMode
// @Accept json
// @Produce json
// @Param body body DataScopeModeRequest true "模式切换请求"
// @Success 200 {object} DataScopeModeEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40000（模式非法、缺原因或缺恢复前检查证据）"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:data-scope 权限或错误码 41301"
// @Failure 409 {object} docs.Envelope "错误码 41302 策略版本过期"
// @Security BearerAuth
// @Router /api/v1/data-scope/mode [put]
func contractChangeDataScopeMode() {}

// contractGetDataScopeDiagnostics documents GET /api/v1/data-scope/diagnostics.
//
// @Summary 读取 DataScope 无业务内容的诊断元数据
// @Description 需要 read:data-scope。只返回模式、策略版本、事实计数、最近审计序号与保留期等元数据；不返回授权原因、例外原因、恢复证据、文档/片段文本或查询文本。未激活租户显式标记为 pre_activation 兼容窗口。
// @Tags data-scope
// @ID getDataScopeDiagnostics
// @Produce json
// @Success 200 {object} DataScopeDiagnosticsEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:data-scope 权限"
// @Security BearerAuth
// @Router /api/v1/data-scope/diagnostics [get]
func contractGetDataScopeDiagnostics() {}

// contractListDataScopeUnresolvedAssistants documents GET /api/v1/data-scope/unresolved-assistants.
//
// @Summary 列出 DataScope 未解析助手与数据集引用
// @Description 需要 read:data-scope。只返回助手标识、类型、固定原因码与未登记的数据集引用标识，不返回授权/例外原因、文档/片段文本或查询文本。用于 DS-23 治理视图；实时读取失败不会把关系伪造为已核实。
// @Tags data-scope
// @ID listDataScopeUnresolvedAssistants
// @Produce json
// @Success 200 {object} DataScopeUnresolvedAssistantsEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:data-scope 权限"
// @Security BearerAuth
// @Router /api/v1/data-scope/unresolved-assistants [get]
func contractListDataScopeUnresolvedAssistants() {}

// contractOidcStatus documents GET /api/v1/auth/oidc/status.
//
// @Summary 查询企业单点登录是否已配置
// @Description 登录页在渲染前调用本接口决定是否显示「企业 SSO」入口；无需认证。返回是否启用、IdP 的 issuer，以及发起登录的相对路径（前端不应硬编码该路径）。
// @Tags Auth
// @ID oidcStatus
// @Produce json
// @Success 200 {object} handler.OIDCStatusEnvelope
// @Router /api/v1/auth/oidc/status [get]
func contractOidcStatus() {}

// contractOidcStart documents GET /api/v1/auth/oidc/start.
//
// @Summary 跳转到企业 IdP 发起 OIDC 登录
// @Description 生成 state/nonce 并写入两个短时效 Cookie（rgx_oidc_state / rgx_oidc_nonce，绑定到 /api/v1/auth/oidc），随后以 302 跳转到 IdP 授权地址。跳转目标是本次唯一的响应体，所以契约是 Location 头而不是 JSON；失败（本部署未配置 OIDC、或签名材料缺失）返回 500 的标准错误信封，不会跳转。
// @Tags Auth
// @ID oidcStart
// @Produce html
// @Success 302 {string} string "浏览器跟随 Location 到 IdP"
// @Header 302 {string} Location "IdP 授权地址（含 client_id/state/nonce）"
// @Router /api/v1/auth/oidc/start [get]
func contractOidcStart() {}

// contractOidcCallback documents GET /api/v1/auth/oidc/callback.
//
// @Summary OIDC 回调：校验 state 并建立会话
// @Description IdP 在用户认证后回跳本接口。校验 state/nonce 与 ID Token 的签名、issuer、audience、有效期，把通过校验的企业身份映射到本地账号，写入 rgx_access/rgx_refresh Cookie 后 302 回前端；校验失败时清空流程 Cookie 并 302 回登录页（不返回错误码），调用方应把「回跳后仍未登录」当作失败信号。
// @Tags Auth
// @ID oidcCallback
// @Produce html
// @Param state query string true "IdP 回传的 state，必须与 rgx_oidc_state 一致"
// @Param code query string true "IdP 授权码"
// @Success 302 {string} string "浏览器跟随 Location 进入工作台或登录页"
// @Header 302 {string} Location "前端落地页"
// @Router /api/v1/auth/oidc/callback [get]
func contractOidcCallback() {}

// contractGetCurrentUser documents GET /api/v1/auth/me.
//
// @Summary 读取当前账号的资料与权限
// @Description 返回登录账号的 id/用户名/邮箱、所属工作区（含用于展示的名称）、主角色、已解析的权限规则、是否平台管理员，以及该部署是否开启审批。前端据此渲染侧边栏与按钮，无需再逐条试探接口。
// @Tags Auth
// @ID getCurrentUser
// @Produce json
// @Success 200 {object} handler.MeEnvelope
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/auth/me [get]
func contractGetCurrentUser() {}

// contractListRoles documents GET /api/v1/roles.
//
// @Summary 列出租户可分配的角色
// @Description 返回当前调用者可见的角色（含内置角色，builtin=true）。平台级角色只有平台管理员能看到；按 name/scope 过滤。角色列表是「新建用户」与「变更角色」两个页面的数据源。
// @Tags Roles
// @ID listRoles
// @Produce json
// @Param name query string false "按角色名模糊匹配"
// @Param scope query string false "按作用域过滤：platform / tenant / project"
// @Success 200 {object} handler.RoleListEnvelope
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/roles [get]
func contractListRoles() {}

// contractGetPermissionCatalog documents GET /api/v1/roles/permission-catalog.
//
// @Summary 读取可授予的权限目录
// @Description 返回全部可用的 (resource, actions) 组合，驱动角色权限编辑页的勾选项。目录由服务端内置矩阵生成：前端不应硬编码资源名，否则新增资源时界面会静默漏掉一整个权限面。
// @Tags Roles
// @ID getPermissionCatalog
// @Produce json
// @Success 200 {object} handler.PermissionCatalogEnvelope
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/roles/permission-catalog [get]
func contractGetPermissionCatalog() {}

// contractGetRolePermissions documents GET /api/v1/roles/{id}/permissions.
//
// @Summary 读取角色的权限规则
// @Description 返回该角色的全部 allow/deny 规则。这是「这个角色到底能做什么」的唯一机器可读答案，权限审计与客户侧核对都以此为准。
// @Tags Roles
// @ID getRolePermissions
// @Produce json
// @Param id path string true "角色 ID"
// @Success 200 {object} handler.PermissionListEnvelope
// @Failure 404 {object} docs.Envelope "角色不存在或不可见"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope
// @Security BearerAuth
// @Router /api/v1/roles/{id}/permissions [get]
func contractGetRolePermissions() {}

// contractGetLogicalDocumentCitationImpact documents GET /api/v1/logical-documents/{id}/citation-impact.
//
// @Summary 读取一份文档的引用影响:谁还引着它、其中多少引的是不在线的版本
// @Description doc/306 §8.7 的第一问（doc/374）：把 `rgx_citation_reference` 按引擎文档 id 归到版本上，回答三件不同的事——`totals`（引用了多少次、几个会话/对话）、`offline`（其中多少条引的是**现在不在线**的版本，以及还在被引的非在线版本有几个）、`chats`（谁引的，最多 20 行，被截断时 `chats_truncated` 为真）。归集用引擎文档 id 而不是引用行的 `revision` 列：后者由另一个写者在回答时填，账本行缺失时是 0。`is_active` 由发布指针决定而不是 `status == active`，两者短暂不一致时以引擎听从的那个为准。`status`/`reason` 把「没算」和「算了是 0」分开：版本数超过一页（200）时整份回答是 `unavailable` + `revision_history_too_long`，所有计数为 0，不截半份冒充整份。计数是引用行数而不是回答数：一次回答引同一版本的四个片段算四条引用、一个会话。
// @Tags logical-document
// @ID getLogicalDocumentCitationImpact
// @Produce json
// @Param id path string true "逻辑文档 ID"
// @Success 200 {object} CitationImpactEnvelope
// @Failure 404 {object} docs.Envelope "逻辑文档不存在或不可见"
// @Failure 500 {object} docs.Envelope "读取引用证据失败"
// @Security BearerAuth
// @Router /api/v1/logical-documents/{id}/citation-impact [get]
func contractGetLogicalDocumentCitationImpact() {}

// contractGetLogicalDocumentVersionDiff documents GET /api/v1/logical-documents/{id}/versions/{fromId}/diff/{toId}.
//
// @Summary 读取两个修订之间的差异（按需计算，不落库）
// @Description M1 / N-01：审批人要看「这次发布改了什么」，审计员要看「v2 到 v5 改了什么」；后者答不了——落库的 `diff_summary_json` 是发布时刻算的「该版 vs 当时的线上版」，另一侧不是读者选的那一版。所以这条读路径按两个修订 id 重新计算，并**不写** `diff_summary_json`（那一列是审批的证据，只归发布/决策路径写）。两侧都是既有修订，所以 `status` 只会是 `computed` 或 `unavailable`：后者是 200 + `reason`，绝不把不可读渲染成 0/0/0（空对照会被读成「没变，可以放心批准」）。两侧必须是同一份逻辑文档的修订，否则 404；两个 id 相同是 400（40350）。方向由调用方决定：`fromId`/`toId` 反过来，`added`/`removed` 跟着反过来。
// @Tags logical-document
// @ID getLogicalDocumentVersionDiff
// @Produce json
// @Param id path string true "逻辑文档 ID"
// @Param fromId path string true "起点修订 ID"
// @Param toId path string true "终点修订 ID"
// @Success 200 {object} DocumentDiffEnvelope
// @Failure 400 {object} docs.Envelope "起终点是同一个修订（40350）"
// @Failure 404 {object} docs.Envelope "逻辑文档、修订或数据集不存在，或修订不属于该文档"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope
// @Security BearerAuth
// @Router /api/v1/logical-documents/{id}/versions/{fromId}/diff/{toId} [get]
func contractGetLogicalDocumentVersionDiff() {}

// contractRollbackLogicalDocumentVersion documents POST /api/v1/logical-documents/{id}/rollback.
//
// @Summary 回滚：把读者曾经拿到的旧修订重新上线
// @Description doc/306 §8.6 / doc/411 M1 N-02：回滚与 supersede 是同一个发布门禁，只是意图不同——目标修订必须是已上过线的 `superseded`，成功后 `effective_from` 重绑到当前时刻、`superseded_at` 清空，因为回滚之后再显示「已于一周前被取代」就是两个互相矛盾的答案。两种拒绝不是错误而是另一个门：`citations_acknowledged=false` 或确认的计数（`citations`）小于当前读数时返回 41201——要下线的是**当前在线**的那个修订，它的引用数会在确认之后继续增长，所以确认是对「一个数字」的确认，不是一个永久豁免；该修订对应的源已被扫描移除时返回 41202——那种情况只能到「已移除源」面板在观察期内恢复，时间线上的按钮不得成为绕过观察期的第二个入口。`archived` 修订拒绝（引擎文档已随保留期清理）。门禁拦住时与 supersede 一样返回 202 与意图 Location，意图上带着 `kind=rollback` 与当时的引用读数，审批者据此重跑同一条检查。
// @Tags logical-document
// @ID rollbackLogicalDocumentVersion
// @Accept json
// @Produce json
// @Param id path string true "逻辑文档 ID"
// @Param body body service.RollbackDocumentVersionInput true "目标修订、原因与确认过的引用读数"
// @Success 200 {object} RollbackLogicalDocumentVersionEnvelope "旧修订已重新上线"
// @Success 202 {object} PublishIntentEnvelope "发布门禁拦住，意图已登记（Location 指向决策端点）"
// @Header 202 {string} Location "被拦住的发布意图的资源路径"
// @Failure 400 {object} docs.Envelope "错误码 40090（理由为空或超长）"
// @Failure 404 {object} docs.Envelope "逻辑文档或修订不存在，或修订不属于该文档"
// @Failure 409 {object} docs.Envelope "错误码 40995（目标修订不是可回滚的状态，或已经是当前在线修订）/ 41201（引用未确认或读数已过期）/ 41202（该源已被扫描移除）/ 40997（该文档已有未决的发布意图）"
// @Security BearerAuth
// @Router /api/v1/logical-documents/{id}/rollback [post]
func contractRollbackLogicalDocumentVersion() {}

// contractGetLogicalDocumentStatus documents GET /api/v1/logical-documents/{id}/status.
//
// @Summary 读取逻辑文档的新鲜度投影（只读）
// @Description doc/306 P0a：一次只读投影，写盘为零。返回六个时间戳、三个互相独立的维度（Sync Health / Publication Freshness / Content Validity）、账本失败原因，以及扫描侧与发布侧分开的明细。缺数据的维度回答 `unknown` 并给出原因，绝不借用健康词：把「没有记录」渲染成「正常」正是这条投影要消灭的缺陷。`unavailable_stages` 点名当前 schema 还答不出的阶段。
// @Tags logical-document
// @ID getLogicalDocumentStatus
// @Produce json
// @Param id path string true "逻辑文档 ID"
// @Success 200 {object} DocumentStatusEnvelope
// @Failure 404 {object} docs.Envelope "逻辑文档不存在或不可见"
// @Failure 500 {object} docs.Envelope "读取投影失败"
// @Security BearerAuth
// @Router /api/v1/logical-documents/{id}/status [get]
func contractGetLogicalDocumentStatus() {}

// contractGetDatasetFreshness documents GET /api/v1/datasets/{id}/freshness.
//
// @Summary 读取数据集的新鲜度汇总（只读）
// @Description doc/306 P0a：三个维度分别计数、分别给覆盖率，不合成单一分数，也不提供 `freshness_state`。`policy` 是本数据集实际被判定的那一份（数据集覆盖优先、缺的字段继承工作区默认），`source` 说明是哪一层给了阈值；一个字都没配时 `policy.configured` 为 false、四个阈值与所有 `due_at` 一律 null——编一个默认 SLA 就是把没人做过的承诺变成没人能修的告警。`needs_attention` 列出已经 failed/blocked 的来源（静默过期清单），`scanned/total/truncated` 如实报告本次读到多少来源。
// @Tags dataset
// @ID getDatasetFreshness
// @Produce json
// @Param id path string true "数据集 ID"
// @Success 200 {object} DatasetFreshnessEnvelope
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Failure 500 {object} docs.Envelope "读取投影失败"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/freshness [get]
func contractGetDatasetFreshness() {}

// contractListDatasetFreshnessSources documents GET /api/v1/datasets/{id}/freshness/sources.
//
// @Summary 分页列出数据集的来源及其三个新鲜度维度（只读）
// @Description 每个来源一行：六时间戳与派生 lag（缺任一端为 null）、三个维度各自的 state/reason/due_at、账本失败原因原样透出。`table` 是该文档来自哪张表，从来源键里读（`<provider>:<库>:<作用域>:<表>__<主键>.md`），键里没有表身份时给空串——v1 绑定的键不带表，REST 来源根本没有表（doc/410 §8.5）。筛选参数各自只作用于同名维度：`sync_health` 不会筛出「发布失败」，因为它们是两个问题。`actions` 只列出真实存在的入口（当前只有 `view_status`，打开逻辑文档三维状态页），不存在的能力不会出现在这里：按来源重扫要到 P0b 才有路由，因此现在不会出现在 `actions` 里，失败原因只以 `ledger_failure_reason` 原样透出（doc/339 §4 N-04）。
// @Tags dataset
// @ID listDatasetFreshnessSources
// @Produce json
// @Param id path string true "数据集 ID"
// @Param sync_health query string false "按同步健康过滤：healthy / delayed / failed / unknown"
// @Param publication query string false "按发布新鲜度过滤：up_to_date / pending / blocked / failed / unknown"
// @Param validity query string false "按内容有效性过滤：valid / review_due / expired / unknown"
// @Param page query int false "页码，从 1 开始（默认 1）"
// @Param page_size query int false "每页条数（默认 20，上限 200）"
// @Success 200 {object} FreshnessSourcePageEnvelope
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Failure 500 {object} docs.Envelope "读取投影失败"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/freshness/sources [get]
func contractListDatasetFreshnessSources() {}

// contractGetKnowledgeFreshnessOverview documents GET /api/v1/knowledge-freshness/overview.
//
// @Summary 读取工作区的更新中心总览（只读）
// @Description doc/306 P0a：每个数据集一行，三组覆盖率分开给，`failed/pending/review_due/expired` 是按维度统计的状态数而不是违约数。`summary.sla` 另外给出三个维度各自的 `measured/within/overdue/unmeasured`——「N 行超期」的分母是 measured，不是总行数：没有配置策略时 measured 为 0，不能读成「零行超期」。只读本地数据集与账本，不向引擎取数据集列表——引擎正是可能已经过期的那一环。
// @Tags dataset
// @ID getKnowledgeFreshnessOverview
// @Produce json
// @Success 200 {object} KnowledgeFreshnessOverviewEnvelope
// @Failure 500 {object} docs.Envelope "读取投影失败"
// @Security BearerAuth
// @Router /api/v1/knowledge-freshness/overview [get]
func contractGetKnowledgeFreshnessOverview() {}

// contractGetKnowledgeFreshnessPolicy documents GET /api/v1/knowledge-freshness/policy.
//
// @Summary 读取工作区的新鲜度策略：默认值 + 每个数据集的覆盖（只读）
// @Description doc/306 §11.5 / doc/412 G4：`tenant` 是工作区默认值（不带任何数据集解析，回答「新建数据集会继承什么」），`overrides` 是每个存了覆盖的数据集一行，`policy` 已经是解析后的生效视图（覆盖优先、缺的字段继承默认），`source` 说明是哪一层答的。两层都留空的字段含义是「不比」，不是 0 分钟：`configured` 为 false 时四个阈值全为 null。工作区默认只有租户管理员可读写；数据集的覆盖走该数据集的 `manage`。
// @Tags dataset
// @ID getKnowledgeFreshnessPolicy
// @Produce json
// @Success 200 {object} FreshnessPolicySettingsEnvelope
// @Failure 500 {object} docs.Envelope "读取策略失败"
// @Security BearerAuth
// @Router /api/v1/knowledge-freshness/policy [get]
func contractGetKnowledgeFreshnessPolicy() {}

// contractSaveKnowledgeFreshnessPolicy documents PUT /api/v1/knowledge-freshness/policy.
//
// @Summary 写入工作区的新鲜度默认值
// @Description 四个字段都可空，空的含义是「不比」。阈值必须是正整数：0 或负数会被拒（错误码 41198），因为 `sync_sla_minutes: 0` 读起来是「必须持续观测」，那不是一个能被满足的承诺；上界分别是 525600 分钟与 3650 天。四项全空等于清除这条默认值（按删除处理），否则会留下一条 `configured: true` 却一项都不比的假读数。保存后返回与 GET 相同的设置视图，调用方不需要再读一次。
// @Tags dataset
// @ID saveKnowledgeFreshnessPolicy
// @Accept json
// @Produce json
// @Param body body service.FreshnessPolicyInput true "四项可空的阈值"
// @Success 200 {object} FreshnessPolicySettingsEnvelope
// @Failure 400 {object} docs.Envelope "错误码 41198（阈值为 0、负数或超出上限）"
// @Failure 500 {object} docs.Envelope "写入策略失败"
// @Security BearerAuth
// @Router /api/v1/knowledge-freshness/policy [put]
func contractSaveKnowledgeFreshnessPolicy() {}

// contractClearKnowledgeFreshnessPolicy documents DELETE /api/v1/knowledge-freshness/policy.
//
// @Summary 清除工作区的新鲜度默认值
// @Description 只删工作区默认值，数据集的覆盖行全部保留：删掉「整个工作区的承诺」和删掉「每个数据集自己的承诺」不是同一件事，后者需要逐条确认，不该由一个请求顺手完成。清除后各数据集回到「自己不配就不比」，返回与 GET 相同的设置视图。
// @Tags dataset
// @ID clearKnowledgeFreshnessPolicy
// @Produce json
// @Success 200 {object} FreshnessPolicySettingsEnvelope
// @Failure 500 {object} docs.Envelope "清除策略失败"
// @Security BearerAuth
// @Router /api/v1/knowledge-freshness/policy [delete]
func contractClearKnowledgeFreshnessPolicy() {}

// contractGetDatasetFreshnessPolicy documents GET /api/v1/datasets/{id}/freshness/policy.
//
// @Summary 读取某个数据集生效的新鲜度策略（只读）
// @Description 与 `GET /datasets/{id}/freshness` 里的 `policy` 块是同一个解析结果：数据集覆盖优先，缺的字段继承工作区默认，`source` 说明是哪一层答的（`dataset` / `tenant` / `unconfigured`），`basis` 是一句给操作员看的口径说明。单独开这个读端点是因为策略编辑面不需要把 200 行来源一起拉下来。
// @Tags dataset
// @ID getDatasetFreshnessPolicy
// @Produce json
// @Param id path string true "数据集 ID"
// @Success 200 {object} FreshnessPolicyEnvelope
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Failure 500 {object} docs.Envelope "读取策略失败"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/freshness/policy [get]
func contractGetDatasetFreshnessPolicy() {}

// contractSaveDatasetFreshnessPolicy documents PUT /api/v1/datasets/{id}/freshness/policy.
//
// @Summary 写入某个数据集的新鲜度覆盖
// @Description 只有这里提交的字段会覆盖工作区默认值，其余字段继续继承；四项全空等于删掉这条覆盖（回到继承）。阈值校验与工作区默认相同（错误码 41198）。返回解析后的生效视图，因此调用方看到的是「这个数据集以后按什么判定」，而不只是自己刚写的这一行。
// @Tags dataset
// @ID saveDatasetFreshnessPolicy
// @Accept json
// @Produce json
// @Param id path string true "数据集 ID"
// @Param body body service.FreshnessPolicyInput true "四项可空的阈值（空 = 继承）"
// @Success 200 {object} FreshnessPolicyEnvelope
// @Failure 400 {object} docs.Envelope "错误码 41198（阈值为 0、负数或超出上限）"
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Failure 500 {object} docs.Envelope "写入策略失败"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/freshness/policy [put]
func contractSaveDatasetFreshnessPolicy() {}

// contractClearDatasetFreshnessPolicy documents DELETE /api/v1/datasets/{id}/freshness/policy.
//
// @Summary 清除某个数据集的新鲜度覆盖
// @Description 删掉这一条覆盖，数据集回到工作区默认值；如果默认值也没配，生效视图就是 `configured: false`（不比任何阈值），而不是「全部合格」。返回清除后的生效视图。
// @Tags dataset
// @ID clearDatasetFreshnessPolicy
// @Produce json
// @Param id path string true "数据集 ID"
// @Success 200 {object} FreshnessPolicyEnvelope
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Failure 500 {object} docs.Envelope "清除策略失败"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/freshness/policy [delete]
func contractClearDatasetFreshnessPolicy() {}

// contractListDatasetChangeEvents documents GET /api/v1/datasets/{id}/change-events.
//
// @Summary 列出数据集的变更事件队列（只读）
// @Description doc/306 P0b 的运维读：一个来源键一次变更一条事件，按观测时间倒序。`status` 缺省或 `open` 给出未走完的队列（pending/staged/failed——死信仍持有 open 槽，默认视图必须包含它，否则「有东西在等人」正好被藏起来），点名一个状态就是那个状态的视图。`truncated` 如实报告本次被截断，表在读者翻页时仍在增删，因此这里不给 `total`，也不承诺稳定分页。`can_requeue` 由模型唯一定义（只有 `failed` 为真），前端据此决定是否显示重投按钮，而不是自己再写一遍状态判断。
// @Tags dataset
// @ID listDatasetChangeEvents
// @Produce json
// @Param id path string true "数据集 ID"
// @Param status query string false "按状态过滤：pending / staged / published / failed / ignored；缺省或 open 表示未走完的队列（pending+staged+failed）"
// @Param limit query int false "条数（缺省 50，上限 200，超出按上限裁剪）"
// @Success 200 {object} ChangeEventListingEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40025（status 不是已知状态）"
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Failure 500 {object} docs.Envelope "读取队列失败"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/change-events [get]
func contractListDatasetChangeEvents() {}

// contractRequeueDatasetChangeEvent documents POST /api/v1/datasets/{id}/change-events/{event_id}/requeue.
//
// @Summary 把一条死信变更事件重新放回队列
// @Description doc/306 P0b 唯一的队列写操作：`failed → pending`，把重试预算清零、清掉租约与 claim 时间，但保留 `last_error`。`reason` 是必填的：Worker 自己已经重试满 5 次，所以由人下令的第 6 次必须说出人知道而 Worker 不知道的事，否则审计行里它与无人值守的重试循环无法区分——预算约束的是无人值守的重试，人看一眼正是预算在等的输入，而失败原因就是操作员读完才决定重投的那句话，此刻擦掉等于删证据。该操作不读写 source head（槽已由事件持有），也不带 Worker 的租约围栏：它不是 Worker 完成自己 claim 的工作，而是人覆盖队列裁决。返回 200 与事件的新样子，而不是 204，避免客户端必须二次读取才能显示正确状态。只有失败态可以重投，其余状态是 409 + 46002；不追加审计以外的事实，也不清 `open_dedupe_key`。
// @Tags dataset
// @ID requeueDatasetChangeEvent
// @Produce json
// @Param id path string true "数据集 ID"
// @Param event_id path string true "变更事件 ID"
// @Param body body changeEventReasonRequest true "重投原因（写进审计行）"
// @Accept json
// @Success 200 {object} ChangeEventEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40000（缺少 reason）"
// @Failure 404 {object} docs.Envelope "数据集或事件不存在（含事件属于别的工作区/数据集）"
// @Failure 409 {object} docs.Envelope "事件不是失败态，不能重投（业务码 46002）"
// @Failure 500 {object} docs.Envelope "重投失败"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/change-events/{event_id}/requeue [post]
func contractRequeueDatasetChangeEvent() {}

// contractDismissDatasetChangeEvent documents POST /api/v1/datasets/{id}/change-events/{event_id}/dismiss.
//
// @Summary 人工终止一条死信变更事件
// @Description doc/411 T28 的第二个裁决：`failed → ignored`，`ignored_reason = dismissed`。重投是「再试一次」，终止是「到此为止」，两条路对同一条行给出相反的答案，所以原因必填、且与重投同一个文本框纪律——Worker 已经重试满 5 次，由人宣布放弃的那一行必须说出为什么，否则审计行里它和一次无人问津的超时清理无法区分。只有失败态可以终止（其余状态 409 + 46003，错误码与 46002 不同：两个按钮并排，同一个码会让人以为自己按的是另一个）。终止走的是队列既有的终态写入（清 `open_dedupe_key`、释放流槽、清租约与 `next_retry_at`），没有第二条「关闭这一行」的写路径——第二条写路径正是漏掉释放流槽的那种缺陷。因此 `last_error` 会被清空：行上的 `ignored_reason=dismissed` 说明是人关的，人写的那句话记在审计行（`dataset.change_event.dismissed`，detail 带 `reason` 与 `change_event_id`）里。事件不删除：`?status=ignored` 仍读得到它，证据不随裁决消失。不可逆——重新入队只接受 `failed`。返回 200 与终止后的事件（`status: ignored`，两个 `can_*` 均为 false）。
// @Tags dataset
// @ID dismissDatasetChangeEvent
// @Produce json
// @Param id path string true "数据集 ID"
// @Param event_id path string true "变更事件 ID"
// @Param body body changeEventReasonRequest true "终止原因（写进审计行）"
// @Accept json
// @Success 200 {object} ChangeEventEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40000（缺少 reason）"
// @Failure 404 {object} docs.Envelope "数据集或事件不存在（含事件属于别的工作区/数据集）"
// @Failure 409 {object} docs.Envelope "事件不是失败态，不能终止（业务码 46003）"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/change-events/{event_id}/dismiss [post]
func contractDismissDatasetChangeEvent() {}

// contractListTenantChangeEvents documents GET /api/v1/change-events.
//
// @Summary 列出整个工作区在等的变更事件（只读）
// @Description doc/306 P0b 的工作区读，回答「该先打开哪个数据集」。`status` 缺省是 `failed`——与数据集页的默认（`open`）有意不同：在单个数据集里「未走完」是个可读完的小集合，而在工作区尺度 `pending`/`staged` 是 Worker 正在做的工作、天然短暂、谁也不能重投，把它们当默认会让屏幕在读者眼前自己变；只有 `failed` 是「缺一个人」的状态，而这就是这个界面的用途。点名 `open` 可拿到未走完的全集，点名其余状态即该状态。返回值同时包含精确计数（`totals`、`datasets`）与一页行（`items`）：页可以截断，计数不行，所以 `truncated` 只说 `items`、`datasets_truncated` 只说 `datasets`，而 `totals` 永远描述未走完的队列而不是当前过滤器。`oldest_waiting_seconds` 服务端算好（浏览器时钟不可信）。`dataset_deleted` 表示事件所属数据集已不存在（删数据集不级联删事件），此时事件无处可施。本端点只读：重投仍在数据集路由上，那里有数据集范围解析与事件归属校验。
// @Tags dataset
// @ID listTenantChangeEvents
// @Produce json
// @Param status query string false "按状态过滤：pending / staged / published / failed / ignored / open；缺省为 failed（不是 open）"
// @Param limit query int false "行数（缺省 20，上限 200，超出按上限裁剪）"
// @Success 200 {object} TenantChangeEventFeedEnvelope
// @Failure 400 {object} docs.Envelope "status 不是已知状态"
// @Failure 500 {object} docs.Envelope "读取队列失败"
// @Security BearerAuth
// @Router /api/v1/change-events [get]
func contractListTenantChangeEvents() {}

// contractListTenantChangeEventOrphans documents GET /api/v1/change-events/orphans.
//
// @Summary 列出对账发现的两类孤儿事件（只读）
// @Description doc/306 §1473 的对账规则是「只报告不自动修」，doc/340 S6 实现的扫描此前只打日志——一份没有读者的报告等于一行日志。本端点是那个读者：它**调用同一个对账推导**（不是另写一份查询），所以屏幕与日志永远不会各说各话。两类形状各自成句、**从不合并成一个数字**：`published_without_active_revision`（一条已发布的内容事件，而账本里没有任何活跃 revision 能佐证它，读者正在被端上一份队列说从未发布过的内容）与 `open_without_head`（一条持有本流唯一槽的未完成事件，而 head 已不再指向它——没有任何东西会把它收尾，且该源键无法接受下一次变更）。`checked` 是分母，必须与 `totals` 一起读：0 个孤儿扫了 0 条事件不是健康，是什么都没看；`truncated` 分两类上报（`published_truncated` / `open_truncated`），因为分页扫描对用尽的那一类只能给出**下界**，所以那类计数要读成「至少 N 条」。`kind` 过滤只筛 `items`、**不改变 `totals`**（与 `/change-events` 同口径：标题句描述整个工作区，不是描述下拉框）。`reason` 是闭集，`reason_state` / `holder_event_id` 是它的参数，界面据此本地化成句子，不解析英文 `detail`；`age_seconds` 服务端算好（浏览器时钟不可信）。`dataset_deleted` 表示该事件所属数据集已不存在。**本端点没有写、也没有 `can_...` 字段**：孤儿不等于可重投（重投只接受 `failed`），自动修需要 P1b 的 Intent，此处一个按钮都会是在承诺一件会与 Worker 抢同一批行的事。
// @Tags dataset
// @ID listTenantChangeEventOrphans
// @Produce json
// @Param kind query string false "按类型过滤：published_without_active_revision / open_without_head；缺省为两类都要"
// @Param limit query int false "每一类的页大小（缺省 200，上限 200，与对账扫描同义；不点 kind 时最多返回 2×limit 行）"
// @Success 200 {object} TenantChangeEventOrphanListingEnvelope
// @Failure 400 {object} docs.Envelope "kind 不是已知类型（业务码 40025）"
// @Failure 500 {object} docs.Envelope "对账读取失败"
// @Security BearerAuth
// @Router /api/v1/change-events/orphans [get]
func contractListTenantChangeEventOrphans() {}

// contractListTenants documents GET /api/v1/tenants.// contractListTenants documents GET /api/v1/tenants.
//
// @Summary 分页查询工作区（租户）
// @Description 平台管理员可看到全部工作区并按 name/status/创建时间过滤；租户管理员只看得到自己那一个——服务端按调用者的治理范围裁剪，不依赖前端隐藏。
// @Tags Tenants
// @ID listTenants
// @Produce json
// @Param page query int false "页码，从 1 开始（默认 1）"
// @Param page_size query int false "每页条数（默认 20）"
// @Param name query string false "按工作区名模糊匹配"
// @Param status query string false "按状态过滤：active / disabled"
// @Param created_from query string false "创建时间下界（RFC3339）"
// @Param created_to query string false "创建时间上界（RFC3339）"
// @Param scope query string false "治理范围：all / current / specific（由权限决定是否允许）"
// @Success 200 {object} handler.TenantPageEnvelope
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/tenants [get]
func contractListTenants() {}

// contractExportTenants documents GET /api/v1/tenants/export.
//
// @Summary 导出工作区清单为 CSV
// @Description 按调用者可见范围导出工作区清单（UTF-8 CSV，带表头），用于离线盘点与合规归档。响应是文件流而不是 JSON 信封，客户端应按 Content-Disposition 保存；导出动作本身写审计。缺权限时按标准错误信封返回 401/403（内容类型为 application/json，不是 CSV）。
// @Tags Tenants
// @ID exportTenants
// @Produce text/csv
// @Success 200 {string} string "CSV 文件内容（Content-Disposition: attachment; filename=\"tenants.csv\"）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/tenants/export [get]
func contractExportTenants() {}

// contractListUsers documents GET /api/v1/users.
//
// @Summary 分页查询本工作区的用户
// @Description 按 username/status/role/创建时间过滤，默认只返回当前工作区的用户。scope=all 只对持有 tenant 的 governance.read 的调用者生效，用于平台管理员跨工作区审计；其余调用者即使传 scope=all 也只会看到本工作区数据。
// @Tags Users
// @ID listUsers
// @Produce json
// @Param page query int false "页码，从 1 开始（默认 1）"
// @Param page_size query int false "每页条数（默认 20）"
// @Param tenant_id query string false "按工作区过滤（需 governance.read）"
// @Param username query string false "按用户名模糊匹配"
// @Param status query string false "按状态过滤：active / disabled"
// @Param role query string false "按角色过滤"
// @Param created_from query string false "创建时间下界（RFC3339）"
// @Param created_to query string false "创建时间上界（RFC3339）"
// @Param scope query string false "all 表示跨工作区（需要平台级 governance.read）"
// @Success 200 {object} handler.UserPageEnvelope
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/users [get]
func contractListUsers() {}

// contractGetUserClearance documents GET /api/v1/users/{id}/clearance.
//
// @Summary 读取用户的文档密级
// @Description 返回该用户当前的文档访问密级；id 传 me 时读取调用者自己。recorded=false 表示从未显式设置过，返回的是默认密级（internal）——审计时这两种情况必须能区分。
// @Tags Users
// @ID getUserClearance
// @Produce json
// @Param id path string true "用户 ID，或 me 表示当前账号"
// @Success 200 {object} handler.UserClearanceEnvelope
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope
// @Security BearerAuth
// @Router /api/v1/users/{id}/clearance [get]
func contractGetUserClearance() {}

// contractAuthLogin documents POST /api/v1/auth/login.
//
// @Summary 用用户名密码登录并开启会话
// @Description 校验凭据、按来源 IP 限制失败次数，成功后签发访问令牌与刷新令牌并写入 HttpOnly Cookie，同时记录一条登录审计。连续失败返回 429 而不是 401，客户端应提示稍后重试。
// @Tags Auth
// @ID authLogin
// @Accept json
// @Produce json
// @Param request body handler.LoginRequest true "用户名与密码"
// @Success 200 {object} handler.LoginEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求体不合法（缺少 username/password）"
// @Failure 401 {object} docs.Envelope "凭据错误或账号已停用"
// @Failure 403 {object} docs.Envelope "40301 所属工作区已停用，禁止登录"
// @Failure 429 {object} docs.Envelope "该来源的失败次数超限，请稍后重试"
// @Router /api/v1/auth/login [post]
func contractAuthLogin() {}

// contractAuthLogout documents POST /api/v1/auth/logout.
//
// @Summary 注销当前会话
// @Description 吊销请求体（或 Cookie）里的刷新令牌并清空 rgx_access/rgx_refresh，因此拿旧刷新令牌无法再续期。幂等：令牌无效或缺失同样返回成功，客户端不需要区分「本来就没登录」。
// @Tags Auth
// @ID authLogout
// @Accept json
// @Produce json
// @Param request body handler.RefreshRequest false "刷新令牌（可省略，省略时用 Cookie）"
// @Success 200 {object} handler.LogoutEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求体不是合法 JSON"
// @Router /api/v1/auth/logout [post]
func contractAuthLogout() {}

// contractAuthRefresh documents POST /api/v1/auth/refresh.
//
// @Summary 用刷新令牌换取新的访问令牌
// @Description 旋转刷新令牌：旧令牌立即失效，返回新的访问令牌与刷新令牌并重写 Cookie。请求体可以省略 refresh_token，此时从 rgx_refresh Cookie 读取——浏览器客户端正是这样静默续期的。
// @Tags Auth
// @ID authRefresh
// @Accept json
// @Produce json
// @Param request body handler.RefreshRequest true "刷新令牌（留空则用 Cookie）"
// @Success 200 {object} handler.RefreshEnvelope
// @Failure 400 {object} docs.Envelope "40000 既没有 refresh_token 也没有 rgx_refresh Cookie"
// @Failure 401 {object} docs.Envelope "刷新令牌无效、已旋转或已过期"
// @Failure 403 {object} docs.Envelope "40301 所属工作区已停用，拒绝续期"
// @Router /api/v1/auth/refresh [post]
func contractAuthRefresh() {}

// contractCreateRole documents POST /api/v1/roles.
//
// @Summary 新建角色
// @Description 作用域可为 platform/tenant/project；parent_id 用于角色继承（子角色在授权解析时叠加父角色规则）。新角色默认没有任何权限——必须再调用 PUT /roles/{id}/permissions 授权，否则用它登录后会处处 403。
// @Tags Roles
// @ID createRole
// @Accept json
// @Produce json
// @Param request body handler.CreateRoleRequest true "角色名、作用域与可选父角色"
// @Success 200 {object} handler.RoleEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求体不合法；40081 作用域非法；40085 不能把角色设成自己的父角色；40086 父角色不存在；41160 会造成继承成环；41161 父角色作用域不一致；41162 父角色属于其他工作区"
// @Failure 409 {object} docs.Envelope "40911 同作用域下角色名重复"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope
// @Security BearerAuth
// @Router /api/v1/roles [post]
func contractCreateRole() {}

// contractCreateTenant documents POST /api/v1/tenants.
//
// @Summary 新建工作区（租户）
// @Description 需要 tenant 的写权限；创建后可顺带设置状态与品牌（名称/LoGo）。品牌用于该工作区所有页面与导出文件的落款，因此 logo 必须是可长期访问的 URL。
// @Tags Tenants
// @ID createTenant
// @Accept json
// @Produce json
// @Param request body handler.CreateTenantRequest true "工作区名称与可选品牌配置"
// @Success 200 {object} handler.TenantEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求体不合法；40025 状态取值非法；40147 编译令牌预算为负数"
// @Failure 409 {object} docs.Envelope "40911 工作区名称已存在"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/tenants [post]
func contractCreateTenant() {}

// contractCreateUser documents POST /api/v1/users.
//
// @Summary 在工作区内新建用户
// @Description 需要 user 的 manage 权限。tenant_id 只有平台管理员（tenant 的 governance.manage）可以指定，普通管理员只能在本工作区建号。密码由服务端哈希存储，返回体不含任何密码字段。
// @Tags Users
// @ID createUser
// @Accept json
// @Produce json
// @Param request body handler.CreateUserRequest true "新用户的用户名、密码、邮箱与角色"
// @Success 200 {object} handler.UserEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求体不合法；40020 用户名或密码缺失；40021 角色不可授予；40022 用户名已存在；40023 邮箱不合法或过长；40024 密码少于 8 位；40026 邮箱已存在"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/users [post]
func contractCreateUser() {}

// contractUpdateRole documents PUT /api/v1/roles/{id}.
//
// @Summary 修改角色的名称与描述
// @Description 只改元数据，不改权限规则（权限走 PUT /roles/{id}/permissions）。内置角色不允许改名或改作用域，会被拒绝。字段留空表示不修改。
// @Tags Roles
// @ID updateRole
// @Accept json
// @Produce json
// @Param id path string true "角色 ID"
// @Param request body handler.UpdateRoleRequest true "要修改的字段"
// @Success 200 {object} handler.RoleEnvelope
// @Failure 400 {object} docs.Envelope "40000 状态取值非法；40081 作用域非法；40082 内置角色不可修改；40085/40086 父角色相关拒绝；41160/41161/41162 父角色相关拒绝；41163 角色下仍有子角色，不能直接改作用域"
// @Failure 409 {object} docs.Envelope "40911 同作用域下角色名重复"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope
// @Security BearerAuth
// @Router /api/v1/roles/{id} [put]
func contractUpdateRole() {}

// contractSetRolePermissions documents PUT /api/v1/roles/{id}/permissions.
//
// @Summary 整体替换角色的权限规则
// @Description 语义是「替换」而不是「追加」：请求体里没有的规则会被删除，因此前端必须先读再改再写。deny 规则优先于 allow，effect 只接受 allow/deny。对内置角色写入会被拒绝——内置矩阵只能由版本升级变更。
// @Tags Roles
// @ID setRolePermissions
// @Accept json
// @Produce json
// @Param id path string true "角色 ID"
// @Param request body handler.SetRolePermissionsRequest true "完整的规则集合"
// @Success 200 {object} handler.RolePermissionsEnvelope
// @Failure 400 {object} docs.Envelope "40000 规则不合法（未知资源或 effect 取值非法）；40082 内置角色的规则不可修改；41164 提交的权限项不在权限目录内"
// @Failure 403 {object} docs.Envelope "40302 不能授予自己没有的权限"
// @Failure 401 {object} docs.Envelope
// @Security BearerAuth
// @Router /api/v1/roles/{id}/permissions [put]
func contractSetRolePermissions() {}

// contractBatchUpdateTenantStatus documents PUT /api/v1/tenants/status.
//
// @Summary 批量启用或停用工作区
// @Description 一次调用切换多个工作区的状态，ids 为空会被拒绝（避免「什么都没做但返回成功」）。任一工作区不存在或无权操作时整体回滚，不做部分成功。
// @Tags Tenants
// @ID batchUpdateTenantStatus
// @Accept json
// @Produce json
// @Param request body handler.BatchTenantStatusRequest true "工作区 ID 列表与目标状态"
// @Success 200 {object} handler.BatchTenantStatusEnvelope
// @Failure 400 {object} docs.Envelope "40000 ids 为空；40025 状态取值非法；40147 编译令牌预算为负数；41165 平台工作区不可停用"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/tenants/status [put]
func contractBatchUpdateTenantStatus() {}

// contractUpdateTenant documents PUT /api/v1/tenants/{id}.
//
// @Summary 修改工作区设置
// @Description 可改名称、状态、品牌与编译令牌预算。字段未提供表示保持原值，显式传空字符串表示清空该字段——这是「不动」和「清空」能被区分开的唯一方式。停用工作区会立刻阻止其成员登录。
// @Tags Tenants
// @ID updateTenant
// @Accept json
// @Produce json
// @Param id path string true "工作区 ID"
// @Param request body handler.UpdateTenantRequest true "要修改的设置"
// @Success 200 {object} handler.TenantEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求体不合法；40025 状态取值非法；40147 编译令牌预算为负数"
// @Failure 409 {object} docs.Envelope "40911 工作区名称已存在"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/tenants/{id} [put]
func contractUpdateTenant() {}

// contractUpdateUser documents PUT /api/v1/users/{id}.
//
// @Summary 修改用户资料（可选重置密码）
// @Description 需要 user 的 manage 权限；字段留空表示不修改。修改自己的角色会被拒绝（40906）——避免管理员给自己提权，改角色请走 PUT /users/{id}/role 并留下独立审计。
// @Tags Users
// @ID updateUser
// @Accept json
// @Produce json
// @Param id path string true "用户 ID"
// @Param request body handler.UpdateUserRequest true "要修改的字段"
// @Success 200 {object} handler.IDEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求体不合法；40020/40022/40023/40024/40026 用户名、昵称、邮箱、密码校验失败；40021 角色不可授予"
// @Failure 409 {object} docs.Envelope "40904 目标是平台管理员；40905 会移除本工作区最后一个管理员；40906 不能修改自己的角色"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/users/{id} [put]
func contractUpdateUser() {}

// contractSetUserClearance documents PUT /api/v1/users/{id}/clearance.
//
// @Summary 设置用户的文档密级
// @Description 仅平台管理员或租户管理员可调用（服务层会二次校验，不依赖中间件）。密级决定该用户能检索到哪些文档，属于治理动作，每次变更都会写入审计。
// @Tags Users
// @ID setUserClearance
// @Accept json
// @Produce json
// @Param id path string true "用户 ID"
// @Param request body handler.SetClearanceRequest true "目标密级"
// @Success 200 {object} handler.ClearanceEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求体不合法；40122 密级取值非法"
// @Failure 403 {object} docs.Envelope "40321 需要治理角色（不是普通工作区管理员）"
// @Failure 401 {object} docs.Envelope
// @Security BearerAuth
// @Router /api/v1/users/{id}/clearance [put]
func contractSetUserClearance() {}

// contractSetUserStatus documents PUT /api/v1/users/{id}/status.
//
// @Summary 启用或停用用户
// @Description 停用后该用户的现有令牌在下次校验时失效，且无法再登录。不能停用自己（40907）。状态变更写审计，运维排查「为什么某人登不上」时以本接口的记录为准。
// @Tags Users
// @ID setUserStatus
// @Accept json
// @Produce json
// @Param id path string true "用户 ID"
// @Param request body handler.UserStatusRequest true "目标状态"
// @Success 200 {object} handler.UserStatusEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求体不合法；40025 状态取值非法"
// @Failure 409 {object} docs.Envelope "40904 目标是平台管理员；40905 会停用本工作区最后一个管理员；40907 不能修改自己的状态"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/users/{id}/status [put]
func contractSetUserStatus() {}

// contractSetUserRole documents PUT /api/v1/users/{id}/role.
//
// @Summary 变更用户的主角色
// @Description 需要 user 的 manage 权限，且不能修改自己的角色（40906）。角色必须存在且可被当前调用者授予，否则返回 409/400。变更会重建该用户的 rgx_user_role 关系并写独立审计。
// @Tags Users
// @ID setUserRole
// @Accept json
// @Produce json
// @Param id path string true "用户 ID"
// @Param request body handler.AssignRoleRequest true "目标角色名"
// @Success 200 {object} handler.AssignRoleEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求体不合法；40021 角色不可授予（不存在、不属于本工作区或需要平台管理员）"
// @Failure 409 {object} docs.Envelope "40904 目标是平台管理员；40905 会移除本工作区最后一个管理员；40906 不能修改自己的角色"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/users/{id}/role [put]
func contractSetUserRole() {}

// contractDeleteTenant documents DELETE /api/v1/tenants/{id}.
//
// @Summary 删除工作区
// @Description 默认拒绝删除仍有子资源的工作区；force=true 会连同子资源一起删除（不可恢复，需平台管理员）。删除写审计，工作区 ID 会进入墓碑记录，避免同名重建后历史审计指向错误的对象。
// @Tags Tenants
// @ID deleteTenant
// @Produce json
// @Param id path string true "工作区 ID"
// @Param force query bool false "true 表示连同子资源强制删除"
// @Success 200 {object} handler.IDEnvelope
// @Failure 400 {object} docs.Envelope "41165 平台工作区不可删除；41166 工作区仍有用户/团队/数据集且未指定 force"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/tenants/{id} [delete]
func contractDeleteTenant() {}

// contractDeleteRole documents DELETE /api/v1/roles/{id}.
//
// @Summary 删除角色
// @Description 拒绝删除的三种情形都是 400（不是 409），各带一个码：40082 内置角色、40083 仍被用户占用、40084 仍被其他角色当作父角色。占用必须先释放——把用户改到别的角色，或删除该用户（删除用户会在同一事务里清掉角色关系）；否则这个角色会被 40083 永久卡住。
// @Tags Roles
// @ID deleteRole
// @Produce json
// @Param id path string true "角色 ID"
// @Success 200 {object} handler.IDEnvelope
// @Failure 400 {object} docs.Envelope "40082 内置角色不可删除；40083 仍被用户占用；40084 仍被其他角色引用为父角色"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope
// @Security BearerAuth
// @Router /api/v1/roles/{id} [delete]
func contractDeleteRole() {}

// contractDeleteUser documents DELETE /api/v1/users/{id}.
//
// @Summary 删除用户
// @Description 需要 user 的 manage 权限。三种 409：40908 删除自己、40903 目标是平台管理员（平台永不失去它的管理员）、40905 目标是本工作区最后一个仍然启用的管理员。删除会在同一事务里清掉该用户的角色关系，因此之后可以正常删除其角色——否则角色会被 40083「仍被用户占用」永久卡住。
// @Tags Users
// @ID deleteUser
// @Produce json
// @Param id path string true "用户 ID"
// @Success 200 {object} handler.IDEnvelope
// @Failure 409 {object} docs.Envelope "40908 删除自己；40903 目标是平台管理员；40905 目标是本工作区最后一个启用中的管理员"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 账号被分配的角色属于其他工作区（角色归属需管理员修复）"
// @Security BearerAuth
// @Router /api/v1/users/{id} [delete]
func contractDeleteUser() {}

// contractListSourceIdentities documents GET /api/v1/datasets/{id}/source-identities.
//
// @Summary 列出数据集的来源身份映射（只读）
// @Description doc/306 §11.7：一条来源键最多映射到一个逻辑文档，映射键是 `(tenant_id, dataset_id, source_key_hash)`。`status` 是闭集（active/pending/conflict/disabled）：只有 `active` 会把后续扫描路由到该文档，`pending` 与 `conflict` 必须由人确认。`source_key` 只作排障展示，查询一律走 hash。
// @Tags dataset
// @ID listSourceIdentities
// @Produce json
// @Param id path string true "数据集 ID"
// @Param status query string false "按状态过滤：active / pending / conflict / disabled"
// @Param logical_document_id query string false "只看映射到该逻辑文档的行"
// @Param q query string false "按来源键子串模糊查找（排障用）"
// @Param page query int false "页码，从 1 开始（默认 1）"
// @Param page_size query int false "每页条数（默认 20，上限 200）"
// @Success 200 {object} SourceIdentityPageEnvelope
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/source-identities [get]
func contractListSourceIdentities() {}

// contractLookupSourceIdentity documents GET /api/v1/datasets/{id}/source-identities/lookup.
//
// @Summary 按来源键查询当前生效的身份映射
// @Description doc/306 §11.7：只返回 `status=active` 的映射；`pending`/`conflict`/`disabled` 与未知键一样返回 `identity: null`——「这个来源需要人来决定」是结果而不是错误，用 404 会让排障的人去查错地方。
// @Tags dataset
// @ID lookupSourceIdentity
// @Produce json
// @Param id path string true "数据集 ID"
// @Param source_key query string true "来源键（与登记时同一个字符串；服务端按 hash 查询）"
// @Success 200 {object} SourceIdentityLookupEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40090（source_key 为空）"
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/source-identities/lookup [get]
func contractLookupSourceIdentity() {}

// contractRegisterSourceIdentity documents POST /api/v1/datasets/{id}/source-identities.
//
// @Summary 登记来源身份映射
// @Description doc/306 §11.7：同一个来源键重复登记不会改变已有映射，而是返回 `created=false` 与原行——扫描器的重试因此不能把一条键改指到另一个文档。改指向必须走确认接口。`confidence=derived` 落库为 `pending`：机器猜出来的映射不允许自己开始路由。
// @Tags dataset
// @ID registerSourceIdentity
// @Accept json
// @Produce json
// @Param id path string true "数据集 ID"
// @Param body body service.SourceIdentityInput true "来源键与目标逻辑文档（必须属于同一数据集）"
// @Success 200 {object} SourceIdentityRegistrationEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40090（来源键为空或过长、confidence 不在闭集、逻辑文档不属于该数据集）"
// @Failure 404 {object} docs.Envelope "数据集或逻辑文档不存在"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/source-identities [post]
func contractRegisterSourceIdentity() {}

// contractConfirmSourceIdentity documents POST /api/v1/datasets/{id}/source-identities/{identityId}/confirm.
//
// @Summary 人工确认（或改指向）一条身份映射
// @Description doc/306 §11.7：确认把映射置为 `active`、置信度升级为 `exact`，并记录确认人。`logical_document_id` 必填——不写目标的「确认」没有做任何决定，却会让一条冲突看起来被处理过。
// @Tags dataset
// @ID confirmSourceIdentity
// @Accept json
// @Produce json
// @Param id path string true "数据集 ID"
// @Param identityId path string true "身份映射 ID"
// @Param body body service.SourceIdentityConfirmInput true "目标逻辑文档（同一数据集）与确认理由"
// @Success 200 {object} SourceIdentityEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40090（理由缺失或超长、目标不属于该数据集）"
// @Failure 404 {object} docs.Envelope "映射或逻辑文档不存在"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/source-identities/{identityId}/confirm [post]
func contractConfirmSourceIdentity() {}

// contractDisableSourceIdentity documents POST /api/v1/datasets/{id}/source-identities/{identityId}/disable.
//
// @Summary 停用一条身份映射
// @Description doc/306 §11.7：停用只停止路由，不删除行——「这条来源曾经属于那个文档」是审计需要的事实，删掉它会让下一次扫描把同一条键当成全新的映射。理由必填。
// @Tags dataset
// @ID disableSourceIdentity
// @Accept json
// @Produce json
// @Param id path string true "数据集 ID"
// @Param identityId path string true "身份映射 ID"
// @Param body body service.SourceIdentityDisableInput true "停用理由"
// @Success 200 {object} SourceIdentityEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40090（理由缺失或超长）"
// @Failure 404 {object} docs.Envelope "映射不存在"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/source-identities/{identityId}/disable [post]
func contractDisableSourceIdentity() {}

// contractListConnectorMappings documents GET /api/v1/connectors/{id}/mappings.
//
// @Summary 列出绑定的对象映射（只读）
// @Description doc/306 §11.3：一个 binding 可以映射多张表，`mapping_version` 与 `model_version` 分开递增——前者是字段映射，后者是模板。客户端必须看得见这两个版本号，否则「保存成功」与「被拒绝」无法区分。
// @Tags connector
// @ID listConnectorMappings
// @Produce json
// @Param id path string true "连接器 ID"
// @Success 200 {object} ConnectorMappingListEnvelope
// @Failure 404 {object} docs.Envelope "连接器不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/mappings [get]
func contractListConnectorMappings() {}

// contractSaveConnectorMapping documents PUT /api/v1/connectors/{id}/mappings.
//
// @Summary 写入绑定的一张对象映射
// @Description doc/306 §11.3：`knowledge_model` 是闭集，本期只接受 `row`——存一个没有渲染器的模型会看起来配置完成却按 `row` 渲染。`object_name` 必须与绑定指向的表一致。`republished=true` 表示这次写入改变了渲染结果，下一次扫描会把整表按新 revision 重发；仅改扫描参数（回溯窗口、水位列、排序键）不动版本，也不触发重发。
// @Tags connector
// @ID saveConnectorMapping
// @Accept json
// @Produce json
// @Param id path string true "连接器 ID"
// @Param body body service.SourceMappingInput true "对象名、主键、字段白名单、过滤与知识模型"
// @Success 200 {object} SaveConnectorMappingEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40328（对象名缺失或不匹配、模型未开放、过滤不是 JSON、回溯越界）"
// @Failure 404 {object} docs.Envelope "连接器不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/mappings [put]
func contractSaveConnectorMapping() {}

// contractListConnectorTables documents GET /api/v1/connectors/{id}/tables.
//
// @Summary 列出绑定来源的表与视图（只读）
// @Description doc/409 T06：向导不该让人从 psql 里抄表名。这是对来源的一次读取——列名与类型来自 `information_schema`，视图也算，`columns` 按序号排列。超过 500 张表直接拒绝而不是截断：被截断的清单会被读成「这个库就这么大」。只支持结构化来源（mysql / postgresql），文件型与 REST 来源返回 40333。
// @Description doc/410 §8.4：同一份响应对详情页多回答三件事，字段全部是新增（`items` 键不变，只按名字读表的消费方不受影响）。`items[].configured` 说明本绑定是否从这张表发布，`docs` 是它当前拥有的活文档数（取自账本每个键的最新修订，退役与墓碑不计），`drift` 取 `none` 或 `table_missing`，`last_run` 是上一轮运行里这张表那一行（含 `deferred` / `failed`）。两个顶层数组是同一批事实的另一种分组：`pending_new[]` 是来源里有、本绑定不发布的表，`missing[]` 是配置了、来源里已经没有的表（带 `docs` 与 `last_run`）。两者都不是动作：消失的表只是冻结，新表要人显式纳入。
// @Tags connector
// @ID listConnectorTables
// @Produce json
// @Param id path string true "连接器 ID"
// @Success 200 {object} ConnectorTablesEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40333（该 provider 不支持表发现）"
// @Failure 404 {object} docs.Envelope "连接器不存在或不可见"
// @Failure 502 {object} docs.Envelope "错误码 40332（来源连不上）"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/tables [get]
func contractListConnectorTables() {}

// contractSuggestConnectorTableFor documents GET /api/v1/connectors/{id}/tables/suggest.
//
// @Summary 为已保存的绑定里的一张新表给出默认映射
// @Description doc/410 §8.4：详情页的「纳入这张表」不该让人手抄一份映射。这一句读库里的 spec 与凭据，按 `tables/suggest` 同一套规则给出一张表的默认值与理由（`reasons` 说明哪条规则、多可信，`status` 区分 `ready` / `review` / `unverified` / `blocked`）。只读一次目录、不连数据、不落库；需要真实数据才能下的结论（唯一性、时间列内容）仍是 `unverified`，由 `POST /connectors/tables/validate` 去跑。表名必须是来源里真实存在的表，否则 40341。
// @Description 需要 `manage:connector` 权限，缺少时按标准错误信封返回 40305。
// @Tags connector
// @ID suggestConnectorTableFor
// @Produce json
// @Param id path string true "连接器 ID"
// @Param table query string true "表的裸名（不带 schema 前缀）"
// @Success 200 {object} ConnectorTableSuggestEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40333（该 provider 不支持表发现、spec 或凭据无效）/ 40341（表名缺失或来源里没有这张表）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 缺少 manage:connector 权限"
// @Failure 404 {object} docs.Envelope "连接器不存在或不可见"
// @Failure 502 {object} docs.Envelope "错误码 40332（来源连不上）"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/tables/suggest [get]
func contractSuggestConnectorTableFor() {}

// contractAdoptConnectorTable documents POST /api/v1/connectors/{id}/tables.
//
// @Summary 纳入一张表：单表映射经校验后写进绑定
// @Description doc/410 §3.4、§8.4：来源里新出现的表要人显式纳入——自动纳入会让一次 `GRANT` 扩权悄悄把陌生表灌进知识库。请求体只有这一张表的映射（`probe` 缺省为真），服务端按保存前的同一套判据校验：静态规则 S1–S9（表与列存在、主键非空、内容列可读、列不跨互斥位置重复、时间列类型）先跑，`probe=true` 再跑实跑探测 P1/P2/P4（身份列唯一、非空、内容列可读），三档结论 `proven` / `sampled` / `not_checked` 如实返回。全部通过后只把这一条追加进 `spec_json.tables[]`，其余表的映射一字不动（所以两个操作者同时纳入两张表不会互相覆盖），同时重算并写入 schema 指纹，避免纳入后第一轮运行就被结构闸门拒掉。审计动作 `connector.tables.adopt`。已在该绑定里的表返回 40341，v1 键形绑定要求先换键，同租户同数据集表集合与他人重叠返回 409/40346。
// @Description 需要 `manage:connector` 权限，缺少时按标准错误信封返回 40305。
// @Tags connector
// @ID adoptConnectorTable
// @Accept json
// @Produce json
// @Param id path string true "连接器 ID"
// @Param body body AdoptConnectorTableRequest true "一张表与它的映射（`probe` 缺省为真）"
// @Success 200 {object} AdoptConnectorTableEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40060（请求体不是合法 JSON）/ 40333（该 provider 不支持表发现或探测、spec 或凭据无效）/ 40341（静态规则未通过、表已在该绑定里、v1 键形绑定不接受第二张表）/ 40342（探测未通过：身份列有重复值或空值）/ 40344（表数超过单连接器上限）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 缺少 manage:connector 权限"
// @Failure 404 {object} docs.Envelope "连接器不存在或不可见"
// @Failure 409 {object} docs.Envelope "错误码 40346（同租户同数据集里，这个表集合已经属于另一个绑定）"
// @Failure 502 {object} docs.Envelope "错误码 40332（来源连不上，或探测在发现之后失去连接）"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/tables [post]
func contractAdoptConnectorTable() {}

// contractPreviewConnectorTableRetire documents GET /api/v1/connectors/{id}/tables/retire.
//
// @Summary 预演下线一张表：会退役多少篇文档
// @Description doc/410 §3.4：下线是「配置与文档一起下线」——从 `tables[]` 移除该表，并把它的活文档全部墓碑化，因为两者对读者是同一件事：这批文档不再被更新。这一句只数不决定：逐表给出 `documents`（该表当前拥有的活文档数，取自账本每个键的最新修订）、合计 `documents`、以及分母 `live_documents`（本数据集当前的活文档总数）。`mass_removal_required=true` 表示这次下线一次退役的文档达到阈值（超过 20% 或 100 篇），提交时必须带 `mass_removal_approved: true`，否则 409 且什么都不写；`refusal` 是规则自己的原话，让对话框不能承诺一次会被服务器拒绝的重试。`missing` 标记来源里已经没有的表——那种表正是该被下线的表。只读，不改任何东西。表名必须是本绑定正在发布的表，否则 40341。
// @Description 需要 `manage:connector` 权限，缺少时按标准错误信封返回 40305。
// @Tags connector
// @ID previewConnectorTableRetire
// @Produce json
// @Param id path string true "连接器 ID"
// @Param table query []string false "要下线的表（可重复；也可用 `tables=a,b`）"
// @Success 200 {object} ConnectorTableRetirePreviewEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40333（该 provider 不支持表发现、spec 无效）/ 40341（表名为空、不是本绑定发布的表、v1 键形绑定不允许下线唯一那张表）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 缺少 manage:connector 权限"
// @Failure 404 {object} docs.Envelope "连接器不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/tables/retire [get]
func contractPreviewConnectorTableRetire() {}

// contractSampleConnector documents POST /api/v1/connectors/{id}/sample.
//
// @Summary 试读几条：把来源里真正的内容读出来给人看
// @Description 预览给的是「多少条新增/变更/删除」，但读数为 0 的源到底是空源、路径写错了、还是对象都读不了，只有把内容读出来才答得了。这条只读路径按运行会走的同一份计划（v2 绑定逐表）列出第一页，取前 `limit` 条（默认 3、上限 5）走 provider 自己的 Download——展示的就是运行会写进引擎的那些字节，不是另走一条路取到的内容。每条给 `key`/`size`/`revision` 和正文摘录（最多 2,000 字，`truncated` 标明是否截断）；没有正文的三种情况分开说（`omitted`: binary / large / empty），读失败只挂在单条的 `error` 上而不是让整次回答失败——「另外两条是什么」在知道一条读不到之后仍然问得出来。不写文档、不动游标、不落账本：空源是 200 + 空 `items`，每一张表都读不到才是 502（40332），让「源是空的」和「源连不上」在响应里就不是一回事。
// @Tags connector
// @ID sampleConnector
// @Accept json
// @Produce json
// @Param id path string true "连接器 ID"
// @Param body body ConnectorSampleRequest false "请求体（ConnectorSampleRequest）"
// @Success 200 {object} ConnectorSampleEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40333 / 40337 / 40348"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 缺少 manage:connector 权限"
// @Failure 404 {object} docs.Envelope "错误码 40330（连接器不存在或不可见）"
// @Failure 500 {object} docs.Envelope "错误码 40340"
// @Failure 502 {object} docs.Envelope "错误码 40332（来源连不上，或每一张表都没读到）"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/sample [post]
func contractSampleConnector() {}

// contractRetireConnectorTables documents POST /api/v1/connectors/{id}/tables/retire.
//
// @Summary 下线一张表：移除配置并退役它的文档
// @Description doc/410 §3.4、§12 P6：把表从 `spec_json.tables[]` 移除，同时把它的活文档全部墓碑化（`TombstoneIncrementalSource`，与扫描发现行消失走同一条退役路径），并删掉这些键的游标、入队删除变更事件。退役先落账本、后写 spec：中途失败留下的是「仍然读这张表但没有游标」的绑定，下一轮会重发一遍（吵但自愈）；反过来会留下没人再更新的文档，而没有任何绑定提到它们。`mass_removal_approved` 只在预演说需要时才是必需的，未带而超阈值时返回 409 且一行未动。下线后这张表回到「待纳入」，可以再次纳入。审计动作 `connector.tables.retire`，明细里记表名、退役篇数与是否带了批量确认。禁止下线绑定的最后一张表（40341，应删除连接器本身），v1 键形绑定也不允许（它的文档键里没有表段）。
// @Description 需要 `manage:connector` 权限，缺少时按标准错误信封返回 40305。
// @Tags connector
// @ID retireConnectorTables
// @Accept json
// @Produce json
// @Param id path string true "连接器 ID"
// @Param body body RetireConnectorTablesRequest true "要下线的表与批量退役确认"
// @Success 200 {object} ConnectorTableRetireEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40060（请求体不是合法 JSON）/ 40333（spec 无效）/ 40341（表名为空、不是本绑定发布的表、拒绝下线最后一张表、v1 键形绑定）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 缺少 manage:connector 权限"
// @Failure 404 {object} docs.Envelope "连接器不存在或不可见"
// @Failure 409 {object} docs.Envelope "错误码 41173（一次退役的文档数超过阈值且未带 `mass_removal_approved: true`，一行未动）"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/tables/retire [post]
func contractRetireConnectorTables() {}

// contractSuggestConnectorTables documents POST /api/v1/connectors/tables/suggest.
//
// @Summary 为未保存的来源逐表给出默认映射建议
// @Description doc/410 §8.2：向导在连接测试通过后问这一句，让操作者「审」默认值而不是「造」spec。每个字段都带 `reasons`（哪条规则、多可信）与 `status`（`ready` / `review` / `unverified` / `blocked`）：需要真实数据才能下的结论（唯一性探测、时间列内容）一律留 `unverified`，由校验步骤去跑，本接口不连数据、只读目录且不落库。`tables` 为空表示整库；`limit` 默认 100、上限 500；点名的表不存在或 `limit` 越界返回 40341，超过 `limit` 时 `discovered.truncated=true`。
// @Tags connector
// @ID suggestConnectorTables
// @Accept json
// @Produce json
// @Param body body SuggestConnectorTablesRequest true "来源与（可选的）表清单"
// @Success 200 {object} SuggestConnectorTablesEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40060（请求体不是合法 JSON）/ 40333（该 provider 不支持表发现、spec 或凭据无效）/ 40341（点名的表不存在、limit 越界）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 缺少 manage:connector 权限"
// @Failure 502 {object} docs.Envelope "错误码 40332（来源连不上）"
// @Security BearerAuth
// @Router /api/v1/connectors/tables/suggest [post]
func contractSuggestConnectorTables() {}

// contractValidateConnectorTables documents POST /api/v1/connectors/tables/validate.
//
// @Summary 保存前校验表映射：静态规则 + 实跑探测
// @Description doc/410 §7、§8.3：向导在保存前把整批映射交上来一次校验，返回逐表结论，不落库、不入队。静态规则 S1–S9（表/列存在、主键非空、内容列可读、列不跨互斥位置重复、时间列与身份列类型、表数上限）只看目录，`probe=false` 时到此为止，用于边改边校验。`probe=true` 再跑实跑探测：P1 身份列唯一、P2 身份列非空、P4 内容列可读；结论分三档——表体量在阈值内则全表聚合 `proven`，否则有界抽样 `sampled`，超时或空表 `not_checked`（不阻止保存，由运行期兜底）。静态不过返回 400/40341，探测不过返回 400/40342，表数超上限返回 400/40344，两种失败都把完整结果放在 `data` 里（字段级 `errors[].rule` 与实测 `probes[]`），与 200 同形。
// @Tags connector
// @ID validateConnectorTables
// @Accept json
// @Produce json
// @Param body body ValidateConnectorTablesRequest true "来源、凭据与待校验的逐表映射"
// @Success 200 {object} ValidateConnectorTablesEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40060（请求体不是合法 JSON）/ 40333（该 provider 不支持发现或探测、spec 或凭据无效）/ 40341（静态规则未通过：表或列不存在、主键为空、类型不可渲染……）/ 40342（探测未通过：主键有重复值或空值）/ 40344（表数超过单连接器上限）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 缺少 manage:connector 权限"
// @Failure 502 {object} docs.Envelope "错误码 40332（来源连不上，或探测在发现之后失去连接）"
// @Security BearerAuth
// @Router /api/v1/connectors/tables/validate [post]
func contractValidateConnectorTables() {}

// contractPreviewConnectorRekey documents GET /api/v1/connectors/{id}/rekey.
//
// @Summary 预演换键：将退役的旧文档与将重发的文档有多少条
// @Description doc/410 §4.3：一个 v2 绑定把文档命名成 `<table>__<pk>.md`，键里带表；v1 既不带表也不带前缀，两种键在引擎眼里是不同的文档。因此把一个旧绑定换到新身份是单向动作，必须先看数字再批准。是否需要换键只看账本：仍处于 `active`/`parsing`/`needs_review`、且该键不被当前任何表前缀覆盖的文档存在，就需要换键——不靠迁移打标，所以「库升级」与「运维用新向导改表」两条路都适用。`required` 区分「必须」与「可以」：v2 spec 下未批准即拒绝运行，v1 spec 下数字只是「升级身份会怎样」的预演，不影响它继续按自己的键同步。返回 `will_tombstone`（要退役的老文档数）、`will_publish`（重发数，等于前者，源里已消失的行不会重发）、`estimated_unsearchable_seconds`（按本绑定上一轮成功运行的耗时估计的空窗）与最多 5 条 `from`/`to` 样例。只读，不改任何东西。
// @Tags connector
// @ID previewConnectorRekey
// @Produce json
// @Param id path string true "连接器 ID"
// @Success 200 {object} ConnectorRekeyEnvelope
// @Failure 404 {object} docs.Envelope "连接器不存在或不可见"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 缺少 manage:connector 权限"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/rekey [get]
func contractPreviewConnectorRekey() {}

// contractConfirmConnectorRekey documents POST /api/v1/connectors/{id}/rekey.
//
// @Summary 确认换键：一次批准，下一轮运行扫描前先退役旧文档
// @Description doc/410 §4.3：批准与「把 v1 spec 归一到单表 v2 形状」在同一次写入里落地（`rekey_approved_at` + `spec_json`），因为批准而不归一会让旧键继续产出新文档、归而不批准会让下一轮运行默默退役整个知识库。归一不写 `spec_version`，也不改连接参数与列映射。确认本身不动账本一行：退役发生在「确认后第一次运行、扫描之前」，这样这段空窗只有一轮运行那么长，而预演已经估过它。未确认时手动同步返回 409/40347，定时任务不入队（不产生一串“同步失败”的红行）。重复确认幂等：已批准时直接返回当前预演，不重写 spec。
// @Tags connector
// @ID confirmConnectorRekey
// @Accept json
// @Produce json
// @Param id path string true "连接器 ID"
// @Param body body ConfirmConnectorRekeyRequest true "必须显式确认（`confirm: true`）"
// @Success 200 {object} ConnectorRekeyEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40060（请求体不是合法 JSON）/ 40333（归一后的 spec 不是运行期能扫的形状）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "40305 缺少 manage:connector 权限"
// @Failure 409 {object} docs.Envelope "错误码 40347（未传 `confirm: true`，或绑定下已经没有任何老键，无需换键）"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/rekey [post]
func contractConfirmConnectorRekey() {}

// contractGetConnectorACLPolicy documents GET /api/v1/connectors/{id}/acl-policy.
//
// @Summary 读取绑定的 ACL 策略（只读）
// @Description doc/306 §11.8：未配置过的绑定返回有效默认值（`restricted`、`policy_version=0`、`max_stale_seconds=86400`），而不是 404——「从未承诺 ACL」与「仅数据集成员可见」是同一个权限状态。`policy_version` 每次有效修改自增，缓存键必须包含它。
// @Tags connector
// @ID getConnectorACLPolicy
// @Produce json
// @Param id path string true "连接器 ID"
// @Success 200 {object} ConnectorACLPolicyEnvelope
// @Failure 404 {object} docs.Envelope "连接器不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/acl-policy [get]
func contractGetConnectorACLPolicy() {}

// contractPutConnectorACLPolicy documents PUT /api/v1/connectors/{id}/acl-policy.
//
// @Summary 写入绑定的 ACL 策略
// @Description doc/306 §11.8：`public` 必须带 `public_evidence`——没有事实背书的公开授权与笔误无法区分。`inherit` 在读取失败时 fail-closed：证明不了可读就是不可读。模式改变时必须给理由，理由进审计。收紧在内容 revision 发布完成之前就生效，这是独立于发布的快通道。
// @Tags connector
// @ID putConnectorACLPolicy
// @Accept json
// @Produce json
// @Param id path string true "连接器 ID"
// @Param body body service.ACLPolicyInput true "模式、最大陈旧秒数与公开依据"
// @Success 200 {object} ConnectorACLPolicyEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40090（模式不在闭集、public 缺依据、模式变更缺理由）"
// @Failure 404 {object} docs.Envelope "连接器不存在"
// @Security BearerAuth
// @Router /api/v1/connectors/{id}/acl-policy [put]
func contractPutConnectorACLPolicy() {}

// contractListSourceACLProjections documents GET /api/v1/datasets/{id}/acl-projections.
//
// @Summary 列出数据集的 ACL 投影（只读）
// @Description doc/306 §11.8：每个引擎文档一行，含四个 ACL 时间戳（来源修改 / 观测 / 投影 / 生效）、`acl_status`、允许与拒绝主体，以及投影时拷贝的公开依据。时间戳原样存储不派生：`acl_effective_at` 是重放「当时这个 chunk 是否可读」的唯一依据。
// @Tags dataset
// @ID listSourceACLProjections
// @Produce json
// @Param id path string true "数据集 ID"
// @Success 200 {object} SourceACLProjectionListEnvelope
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/acl-projections [get]
func contractListSourceACLProjections() {}

// contractPutSourceACLProjection documents PUT /api/v1/datasets/{id}/acl-projections/{documentId}.
//
// @Summary 写入一个引擎文档的 ACL 投影
// @Description doc/306 §11.8：投影按引擎文档 id 建键，换引擎文档时旧行必须删除，否则旧行会给引擎已不再服务的文档授权。`inherit` 的空允许列表表示「没有人」而不是「所有人」；`acl_source_updated_at` 不能晚于当前时间。
// @Tags dataset
// @ID putSourceACLProjection
// @Accept json
// @Produce json
// @Param id path string true "数据集 ID"
// @Param documentId path string true "引擎文档 ID"
// @Param body body service.ACLProjectionInput true "模式、主体列表、来源时间与状态"
// @Success 200 {object} SourceACLProjectionEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40090（模式或状态不在闭集、public 缺依据、时间在未来）"
// @Failure 404 {object} docs.Envelope "数据集或逻辑文档不存在"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/acl-projections/{documentId} [put]
func contractPutSourceACLProjection() {}

// contractRefreshSourceACLProjection documents POST /api/v1/datasets/{id}/acl-projections/{documentId}/refresh.
//
// @Summary 刷新投影的观测时间（内容未变）
// @Description doc/306 §11.8：陈旧度从「最后一次成功观测」起算，因此一次读到相同 ACL 的成功检查也必须推进时钟——否则一个健康的文档会永远被判为过期。`acl_status` 缺省为 `active`。
// @Tags dataset
// @ID refreshSourceACLProjection
// @Accept json
// @Produce json
// @Param id path string true "数据集 ID"
// @Param documentId path string true "引擎文档 ID"
// @Param body body service.ACLProjectionRefreshInput false "本次观测得到的 ACL 状态（缺省 active）；不传 body 等价于传 {}"
// @Success 200 {object} SourceACLProjectionEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40090（状态不在闭集）"
// @Failure 404 {object} docs.Envelope "数据集或投影不存在"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/acl-projections/{documentId}/refresh [post]
func contractRefreshSourceACLProjection() {}

// Compile-time existence check for every type the annotations above name. swag reads
// these names as strings; this block makes the compiler read them too.
// contractSupersedeLogicalDocumentVersion documents POST /api/v1/logical-documents/{id}/supersede.
//
// @Summary 请求把某个 revision 发布上线（可选：先登记待发布意图）
// @Description doc/306 §11.4：这是唯一的发布请求入口，也是唯一会登记「被拦住的发布意图」的地方。发布门禁先看该引擎文档继承的 ACL 投影是否可证明为当前（`inherit` 且 `acl_status != active` 视为不可证明），再看 revision 的处理阶段（`needs_review` / `failed` / 其他未完成阶段都会被拦）；阶段为 `ready`（或空）以及 `needs_review` 时还会读拒绝证据里的结构评估门（§8.4：解析产生 0 个 chunk、存在空 chunk 为阻断；chunk 数量相对上一版变动超过 3× 为提示人工确认）。门禁放行时返回 200 和发布结果；门禁拒绝时返回 202、`Location` 指向可决策的意图，且在事务里写入一条 `state=blocked` 的意图行（`blocked_reason` 取闭集 `stage_not_ready`/`needs_review`/`stage_failed`/`acl_not_ready`/`parse_integrity`）——202 不是失败，是「已受理、未上线」。同一文档已有开放意图时返回 409（同一 revision 重复提交则幂等返回既有意图）。
// @Tags logical-document
// @ID supersedeLogicalDocumentVersion
// @Accept json
// @Produce json
// @Param id path string true "逻辑文档 ID"
// @Param body body service.SupersedeDocumentVersionInput true "要发布的 revision 与理由"
// @Success 200 {object} SupersedeLogicalDocumentVersionEnvelope "门禁放行，revision 已上线"
// @Success 202 {object} PublishIntentEnvelope "门禁拒绝，意图已登记（Location 指向决策端点）"
// @Header 202 {string} Location "被拦住的发布意图的资源路径"
// @Failure 400 {object} docs.Envelope "错误码 40090（理由为空或超长）"
// @Failure 404 {object} docs.Envelope "逻辑文档或 revision 不存在"
// @Failure 409 {object} docs.Envelope "错误码 40995（状态转换不允许）/ 40997（已有开放意图）"
// @Security BearerAuth
// @Router /api/v1/logical-documents/{id}/supersede [post]
func contractSupersedeLogicalDocumentVersion() {}

// contractListDocumentPublishQueue documents GET /api/v1/datasets/{id}/publish-queue.
//
// @Summary 待发布队列：这个数据集里还等着上线的 revision
// @Description doc/306 §11.4：`items` 是当前页，`totals` 是过滤之前的整个队列，两者分母不同、必须分开读：`ready + blocked == total`，而 `decisions` 是 `blocked` 的子集（原因可被人决策越过的那部分），不是第三个桶。每行的 `can_publish`/`can_decide` 由服务端算好，客户端不得从 `product_status` 反推；`decide_refusal` 说明为什么这一行不该给按钮。`blocked` 过滤参数缺省表示不过滤，`stage`/`reason`/`wait_on` 只接受闭集，未知值回 400 而不是空页；`wait_on` 在服务端过滤（doc/386），因为切页也在服务端，面板只过滤已加载的那一页会把「这一页有 3 行等人」报成「队列里只有 3 行」。每行另带 `gate_waits`，是同一份报告的 `skipped` 行按闭集顺序计数、零计数不出现。`order` 是**这一次读的顺序**（doc/377）：`oldest_first`（缺省，等得最久的在前）、`newest_first`、`document_name`；排序在**过滤之后、切页之前**完成，三种顺序都以 `id` 收尾，所以同一批行翻页不会重复也不会漏行——客户端不得对 `items` 再排序，那只会排到这一页。未知 `order` 与未知过滤参数一样回 400，静默回落到缺省等于让调用方以为自己看到的是排过序的。
// @Tags dataset
// @ID listDocumentPublishQueue
// @Produce json
// @Param id path string true "数据集 ID"
// @Param page query string false "页码（默认 1）"
// @Param page_size query string false "每页条数（默认 20，上限 200）"
// @Param blocked query string false "只看被拦住的（true）或只看可发布的（false），缺省为全部"
// @Param stage query string false "按处理阶段过滤（`model.DocumentStages()` 闭集）"
// @Param reason query string false "按阻塞原因过滤（`model.PublishBlockedReasons()` 闭集）"
// @Param wait_on query string false "按「谁能让它不再等」过滤（`model.DocumentGateWaits()` 闭集：dataset 等人补齐证据 / build 等发版 / pass 这次没读到），缺省不过滤"
// @Param order query string false "排序（`model.PublishQueueOrders()` 闭集：oldest_first/newest_first/document_name），缺省 oldest_first"
// @Success 200 {object} PublishQueueEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40090（过滤参数或排序不在闭集）"
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/publish-queue [get]
func contractListDocumentPublishQueue() {}

// contractDecidePublishIntent documents POST /api/v1/logical-documents/{id}/publish-intents/{intentId}/decision.
//
// @Summary 决定一条被拦住的发布意图（批准上线 / 拒绝）
// @Description doc/306 §11.4：只有 `blocked_reason=needs_review` 的意图能被人批准越过——其余三个原因由「工作完成」解决，给操作员一个批准按钮只会让审计记录一次没有发生的越过，所以走 41194。批准时服务端会重新跑一遍门禁（ACL 可能在排队期间变陈旧），仍然被拦则同样 41194，不会带着无法证明可读的授权上线。意图已不处于阻塞态（已执行、已失败或被更新的意图取代）返回 41195：这不是错误的重试，而是「没有可决策的东西」。
// @Tags logical-document
// @ID decidePublishIntent
// @Accept json
// @Produce json
// @Param id path string true "逻辑文档 ID"
// @Param intentId path string true "发布意图 ID"
// @Param body body service.PublishIntentDecisionInput true "approve/reject 与理由"
// @Success 200 {object} PublishIntentDecisionEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40090（decision 不在闭集，或理由为空/超长）"
// @Failure 404 {object} docs.Envelope "逻辑文档或意图不存在"
// @Failure 409 {object} docs.Envelope "错误码 41194（原因不可越过或仍未解除）/ 41195（意图不在阻塞态）/ 40995（批准后状态转换不允许）/ 40997（批准时已有别的开放意图）"
// @Security BearerAuth
// @Router /api/v1/logical-documents/{id}/publish-intents/{intentId}/decision [post]
func contractDecidePublishIntent() {}

// contractListDatasetPublishAttempts documents GET /api/v1/datasets/{id}/publish-attempts.
//
// @Summary 发布尝试：这个数据集里还有谁在等人工释放，以及这一行能证明什么
// @Description doc/366（D2）：与 `GET /logical-documents/{id}/publish-attempts` 回答的不是同一个问题——那条读「这篇文档经历过什么」，这条读「这个数据集里谁被卡住了、谁可以释放」。`items` 是当前页，`totals` 是过滤之前的整个数据集：`resolvable + blocked + reconciling == open`，三个桶互斥且覆盖全部开放行，读的人可以自己验算而不是相信合计。每行的 `can_resolve`/`resolve_refusal` 由服务端算好（`PublishAttemptResolveRefusal` 是唯一推导，释放端点用同一个判定），`provable_phase` 是这一行**自己**能证明的引擎阶段（`model.VersionPublishEnginePhase`，只看 state、不含实时引擎读），`engine_phase` 才是写入方当时的记录。被拦住的意图不在此列可释放：它的出口是决策端点。
// @Tags dataset
// @ID listDatasetPublishAttempts
// @Produce json
// @Param id path string true "数据集 ID"
// @Param page query string false "页码（默认 1）"
// @Param page_size query string false "每页条数（默认 20，上限 200）"
// @Param resolvable query string false "只看等待人工释放的（true）或只看对账器仍在处理的（false），缺省为全部开放行"
// @Param state query string false "按开放状态过滤（`model.OpenVersionPublishStates()` 闭集）"
// @Success 200 {object} PublishAttemptListEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40090（resolvable 或 state 不在闭集）"
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/publish-attempts [get]
func contractListDatasetPublishAttempts() {}

// contractResolveVersionPublishAttempt documents POST /api/v1/logical-documents/{id}/publish-attempts/{attemptId}/resolution.
//
// @Summary 人工释放一条被卡住的发布尝试（先核对引擎，再写入）
// @Description doc/366（D2）：发布尝试可能停在 `manual_review`、或预算耗尽而引擎状态无法证明——工人不再动它、请求也重试不了、revision 再也发布不出去，而它在部分唯一索引里一直占着这个文档的发布位。这条端点就是 doc/306 §11.4 要求的那个审计过的出口：操作者**声明**引擎现在是什么样（`applied` = 引擎已持有新 revision；`not_applied` = 引擎没被动过），服务端用对账器同一套证据核对（两份持久化快照的真实元数据 + 目标文档启用位），证明不了就回 41197 并且什么都不写。`applied` 走与对账器同一个提交函数（revision→active、旧版→superseded、事件、审计、旧文档停用债务），`not_applied` 走同一个补偿函数（revision 恢复 `source_status`、尝试置 `compensated`）。行不在等待人工释放的状态回 41196：被拦住的意图走决策端点，在飞的留下由对账器处理，已关闭的行没有可释放的东西。审计记录操作者本人（不是 system）、`resolution`、理由与核对到的引擎阶段，响应把审计真正署上的那个执行者回声回来（`released_by` / `resolved_at`）：控制台应当印它记下的名字，而不是自己以为的名字。
// @Tags logical-document
// @ID resolveVersionPublishAttempt
// @Accept json
// @Produce json
// @Param id path string true "逻辑文档 ID"
// @Param attemptId path string true "发布尝试 ID"
// @Param body body service.PublishAttemptResolutionInput true "resolution（applied/not_applied）与理由"
// @Success 200 {object} PublishAttemptResolutionEnvelope
// @Failure 400 {object} docs.Envelope "错误码 40090（resolution 不在闭集，或理由为空/超长）"
// @Failure 404 {object} docs.Envelope "逻辑文档、发布尝试、revision 或数据集不存在"
// @Failure 409 {object} docs.Envelope "错误码 41196（这一行不在等待人工释放）/ 41197（引擎不支持你声明的结论）/ 40995（revision 状态在核对之后被改过）"
// @Failure 502 {object} docs.Envelope "错误码 50200（读不到 RAGFlow 元数据，可以重试）"
// @Security BearerAuth
// @Router /api/v1/logical-documents/{id}/publish-attempts/{attemptId}/resolution [post]
func contractResolveVersionPublishAttempt() {}

// contractListRemovedIncrementalSources documents GET /api/v1/datasets/{id}/incremental/removed.
//
// @Summary 已删除的源：哪些还能恢复上线，哪些只剩重扫这条路
// @Description doc/371（B-2）：扫描把一个源判为 tombstone 之后，恢复入口 `POST /incremental/restore` 一直只有 curl 能到——操作者得先从引擎里翻出 `source_key`，再手写理由。这条读端点补的是那一步：`items` 是当前所有被移除的源（`tombstone` 与 `deleted`），每行的 `can_restore`/`restore_refusal`/`restore_action` 由服务端算好，和写端点用同一个判定（`planIncrementalRestore`，doc/371 §2），所以「面板给了按钮却回 409」这件事在结构上不可能发生。`restore_action` 只有两个词：`republish`（恢复会重新走一遍发布门禁，把 `superseded` 的 revision 重新上线，`restorable_version` 是它会发布的版本号）与 `reenable`（上一次已经把 revision 发布好了、只差把引擎文档重新打开，重试因此安全）。`restore_refusal` 是闭集：观察期已过（`restore_window_closed`）、已被清理（`already_purged`）、这行不是被删除的源（`not_a_tombstone`）、没有可恢复的 revision（`revision_missing`）、revision 不在可上线状态（`revision_not_restorable`）；`restore_detail` 是给操作者看的那句话。`totals` 在筛选之前统计整个数据集：`restorable` 是现在就能按的那些，`expired` 是只能重扫的那些——后一个数字是「别在这页上找了」的唯一证据。列表不分页：tombstone 被观察期和「同一 source_key 反复 tombstone 只更新同一行」双重约束，条数是「最近七天被删掉的源数」，不是数据集文档数。
// @Tags dataset
// @ID listRemovedIncrementalSources
// @Produce json
// @Param id path string true "数据集 ID"
// @Success 200 {object} RemovedSourceListEnvelope
// @Failure 403 {object} docs.Envelope "40305 缺少 document 的 read 权限（RBAC 拒绝，不是数据集不存在）"
// @Failure 404 {object} docs.Envelope "数据集不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/incremental/removed [get]
func contractListRemovedIncrementalSources() {}

// contractRestoreIncrementalSource documents POST /api/v1/datasets/{id}/incremental/restore.
//
// @Summary 把已下线的源在观察期内恢复上线（不重新解析）
// @Description doc/306 §8.6：恢复走普通发布路径，所以门禁会再跑一遍——恢复不是「绕过 tombstone」，而是同一份内容重新获得一次上线决策，`revision_restored=true` 与 `published_version` 说明这次是真的发布了。观察期已过、或引擎文档已被清理，返回 41174：这两件事都是「重扫」才能解决，恢复一个窗口已经关掉的源只会让下一轮扫描再把它删一次。源当前不是 tombstone（active/needs_review/replaced）、或它的 revision 不处于可上线的状态，返回 41176：这不是可以重试的瞬时错误。`revision_restored=false` 且 `published_version=0` 表示上一次尝试已经把 revision 发布好了、只差把引擎文档重新打开，这次调用只补完那一半——重试因此是安全的。
// @Tags dataset
// @ID restoreIncrementalSource
// @Accept json
// @Produce json
// @Param id path string true "数据集 ID"
// @Param body body incrementalRestoreRequest true "源键与原因"
// @Success 200 {object} service.RestoreIncrementalSourceResult
// @Failure 400 {object} docs.Envelope "错误码 40000 / 40090（原因为空或超长）/ 40295（缺少 source_key）"
// @Failure 403 {object} docs.Envelope "错误码 40305（当前操作者没有 `document` 的 `execute` 权限：恢复是一次发布决策，不是读）"
// @Failure 404 {object} docs.Envelope "数据集或源不存在"
// @Failure 409 {object} docs.Envelope "错误码 41174（观察期已过或已清理）/ 41176（不是 tombstone 或 revision 不可上线）/ 41194（发布门禁仍然拦住它）/ 40995（状态转换不允许）"
// @Failure 502 {object} docs.Envelope "错误码 50330（重新打开引擎文档失败，可以重试）"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/incremental/restore [post]
func contractRestoreIncrementalSource() {}

// contractAgentWebhookTriggerGet documents GET /api/v1/agents/{id}/webhook.
//
// @Summary 外部系统触发 Webhook 画布（GET）
// @Description doc/370 §7.4：本路由**不走 ragflow-x 鉴权**，因为引擎用 `?credential=` 里的每用户 Webhook 凭据认证这次调用——引擎自己的生产 Webhook 路由同样放在鉴权中间件之外。网关在这里是透明的：请求体按字节转发（不反序列化，否则 `1e3` 会变成 `1000`），查询串整体透传（`credential` 由引擎自己从 query 里删掉），状态码/Content-Type/响应体原样返回——`Immediately` 模式下这三样都由画布的 `response` 配置决定（状态码 200-399），网关改任何一个都会让画布承诺的契约失效。`Controller/enablePrologue` 等画布内配置不在这里，画布没配成 Webhook 模式时引擎返回 code=102，那是引擎的句子，网关不改写。
// @Tags agent
// @ID agentWebhookTriggerGet
// @Param id path string true "智能体 ID"
// @Param credential query string false "每用户 Webhook 凭据（由 POST …/webhook/credentials 一次性下发）；引擎据此认证，网关不校验也不记录"
// @Produce plain
// @Success 200 {string} string "引擎原样字节；媒体类型与状态码由画布 response 配置决定（Immediately 模式下状态码可为 200-399，此处以 200 代表）"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法：只接受字母数字下划线连字符，因为 id 会进入引擎路径；或请求体读不出来）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达；这是网关的 502，用来和引擎的 code=102「画布不是 Webhook 模式」区分开）"
// @Router /api/v1/agents/{id}/webhook [get]
func contractAgentWebhookTriggerGet() {}

// contractAgentWebhookTriggerPost documents POST /api/v1/agents/{id}/webhook.
//
// @Summary 外部系统触发 Webhook 画布（POST）
// @Description doc/370 §7.4：本路由**不走 ragflow-x 鉴权**，因为引擎用 `?credential=` 里的每用户 Webhook 凭据认证这次调用——引擎自己的生产 Webhook 路由同样放在鉴权中间件之外。网关在这里是透明的：请求体按字节转发（不反序列化，否则 `1e3` 会变成 `1000`），查询串整体透传（`credential` 由引擎自己从 query 里删掉），状态码/Content-Type/响应体原样返回——`Immediately` 模式下这三样都由画布的 `response` 配置决定（状态码 200-399），网关改任何一个都会让画布承诺的契约失效。`Controller/enablePrologue` 等画布内配置不在这里，画布没配成 Webhook 模式时引擎返回 code=102，那是引擎的句子，网关不改写。
// @Tags agent
// @ID agentWebhookTriggerPost
// @Param id path string true "智能体 ID"
// @Accept json
// @Param body body object true "Webhook 载荷：网关不解析，按字节转发；字段由画布 Begin 的 schema 决定（引擎会先校验它是合法 JSON）"
// @Param credential query string false "每用户 Webhook 凭据（由 POST …/webhook/credentials 一次性下发）；引擎据此认证，网关不校验也不记录"
// @Produce plain
// @Success 200 {string} string "引擎原样字节；媒体类型与状态码由画布 response 配置决定（Immediately 模式下状态码可为 200-399，此处以 200 代表）"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法：只接受字母数字下划线连字符，因为 id 会进入引擎路径；或请求体读不出来）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达；这是网关的 502，用来和引擎的 code=102「画布不是 Webhook 模式」区分开）"
// @Router /api/v1/agents/{id}/webhook [post]
func contractAgentWebhookTriggerPost() {}

// contractAgentWebhookTriggerPut documents PUT /api/v1/agents/{id}/webhook.
//
// @Summary 外部系统触发 Webhook 画布（PUT）
// @Description doc/370 §7.4：本路由**不走 ragflow-x 鉴权**，因为引擎用 `?credential=` 里的每用户 Webhook 凭据认证这次调用——引擎自己的生产 Webhook 路由同样放在鉴权中间件之外。网关在这里是透明的：请求体按字节转发（不反序列化，否则 `1e3` 会变成 `1000`），查询串整体透传（`credential` 由引擎自己从 query 里删掉），状态码/Content-Type/响应体原样返回——`Immediately` 模式下这三样都由画布的 `response` 配置决定（状态码 200-399），网关改任何一个都会让画布承诺的契约失效。`Controller/enablePrologue` 等画布内配置不在这里，画布没配成 Webhook 模式时引擎返回 code=102，那是引擎的句子，网关不改写。
// @Tags agent
// @ID agentWebhookTriggerPut
// @Param id path string true "智能体 ID"
// @Accept json
// @Param body body object true "Webhook 载荷：网关不解析，按字节转发；字段由画布 Begin 的 schema 决定（引擎会先校验它是合法 JSON）"
// @Param credential query string false "每用户 Webhook 凭据（由 POST …/webhook/credentials 一次性下发）；引擎据此认证，网关不校验也不记录"
// @Produce plain
// @Success 200 {string} string "引擎原样字节；媒体类型与状态码由画布 response 配置决定（Immediately 模式下状态码可为 200-399，此处以 200 代表）"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法：只接受字母数字下划线连字符，因为 id 会进入引擎路径；或请求体读不出来）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达；这是网关的 502，用来和引擎的 code=102「画布不是 Webhook 模式」区分开）"
// @Router /api/v1/agents/{id}/webhook [put]
func contractAgentWebhookTriggerPut() {}

// contractAgentWebhookTriggerPatch documents PATCH /api/v1/agents/{id}/webhook.
//
// @Summary 外部系统触发 Webhook 画布（PATCH）
// @Description doc/370 §7.4：本路由**不走 ragflow-x 鉴权**，因为引擎用 `?credential=` 里的每用户 Webhook 凭据认证这次调用——引擎自己的生产 Webhook 路由同样放在鉴权中间件之外。网关在这里是透明的：请求体按字节转发（不反序列化，否则 `1e3` 会变成 `1000`），查询串整体透传（`credential` 由引擎自己从 query 里删掉），状态码/Content-Type/响应体原样返回——`Immediately` 模式下这三样都由画布的 `response` 配置决定（状态码 200-399），网关改任何一个都会让画布承诺的契约失效。`Controller/enablePrologue` 等画布内配置不在这里，画布没配成 Webhook 模式时引擎返回 code=102，那是引擎的句子，网关不改写。
// @Tags agent
// @ID agentWebhookTriggerPatch
// @Param id path string true "智能体 ID"
// @Accept json
// @Param body body object true "Webhook 载荷：网关不解析，按字节转发；字段由画布 Begin 的 schema 决定（引擎会先校验它是合法 JSON）"
// @Param credential query string false "每用户 Webhook 凭据（由 POST …/webhook/credentials 一次性下发）；引擎据此认证，网关不校验也不记录"
// @Produce plain
// @Success 200 {string} string "引擎原样字节；媒体类型与状态码由画布 response 配置决定（Immediately 模式下状态码可为 200-399，此处以 200 代表）"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法：只接受字母数字下划线连字符，因为 id 会进入引擎路径；或请求体读不出来）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达；这是网关的 502，用来和引擎的 code=102「画布不是 Webhook 模式」区分开）"
// @Router /api/v1/agents/{id}/webhook [patch]
func contractAgentWebhookTriggerPatch() {}

// contractAgentWebhookTriggerDelete documents DELETE /api/v1/agents/{id}/webhook.
//
// @Summary 外部系统触发 Webhook 画布（DELETE）
// @Description doc/370 §7.4：本路由**不走 ragflow-x 鉴权**，因为引擎用 `?credential=` 里的每用户 Webhook 凭据认证这次调用——引擎自己的生产 Webhook 路由同样放在鉴权中间件之外。网关在这里是透明的：请求体按字节转发（不反序列化，否则 `1e3` 会变成 `1000`），查询串整体透传（`credential` 由引擎自己从 query 里删掉），状态码/Content-Type/响应体原样返回——`Immediately` 模式下这三样都由画布的 `response` 配置决定（状态码 200-399），网关改任何一个都会让画布承诺的契约失效。`Controller/enablePrologue` 等画布内配置不在这里，画布没配成 Webhook 模式时引擎返回 code=102，那是引擎的句子，网关不改写。
// @Tags agent
// @ID agentWebhookTriggerDelete
// @Param id path string true "智能体 ID"
// @Param credential query string false "每用户 Webhook 凭据（由 POST …/webhook/credentials 一次性下发）；引擎据此认证，网关不校验也不记录"
// @Produce plain
// @Success 200 {string} string "引擎原样字节；媒体类型与状态码由画布 response 配置决定（Immediately 模式下状态码可为 200-399，此处以 200 代表）"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法：只接受字母数字下划线连字符，因为 id 会进入引擎路径；或请求体读不出来）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达；这是网关的 502，用来和引擎的 code=102「画布不是 Webhook 模式」区分开）"
// @Router /api/v1/agents/{id}/webhook [delete]
func contractAgentWebhookTriggerDelete() {}

// contractAgentWebhookTriggerHead documents HEAD /api/v1/agents/{id}/webhook.
//
// @Summary 外部系统触发 Webhook 画布（HEAD（只要响应头））
// @Description doc/370 §7.4：本路由**不走 ragflow-x 鉴权**，因为引擎用 `?credential=` 里的每用户 Webhook 凭据认证这次调用——引擎自己的生产 Webhook 路由同样放在鉴权中间件之外。网关在这里是透明的：请求体按字节转发（不反序列化，否则 `1e3` 会变成 `1000`），查询串整体透传（`credential` 由引擎自己从 query 里删掉），状态码/Content-Type/响应体原样返回——`Immediately` 模式下这三样都由画布的 `response` 配置决定（状态码 200-399），网关改任何一个都会让画布承诺的契约失效。`Controller/enablePrologue` 等画布内配置不在这里，画布没配成 Webhook 模式时引擎返回 code=102，那是引擎的句子，网关不改写。
// @Tags agent
// @ID agentWebhookTriggerHead
// @Param id path string true "智能体 ID"
// @Param credential query string false "每用户 Webhook 凭据（由 POST …/webhook/credentials 一次性下发）；引擎据此认证，网关不校验也不记录"
// @Produce plain
// @Success 200 {string} string "引擎原样字节；媒体类型与状态码由画布 response 配置决定（Immediately 模式下状态码可为 200-399，此处以 200 代表）"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法：只接受字母数字下划线连字符，因为 id 会进入引擎路径；或请求体读不出来）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达；这是网关的 502，用来和引擎的 code=102「画布不是 Webhook 模式」区分开）"
// @Router /api/v1/agents/{id}/webhook [head]
func contractAgentWebhookTriggerHead() {}

// contractAgentWebhookTestGet documents GET /api/v1/agents/{id}/webhook/test.
//
// @Summary 在工作区里试跑一次 Webhook 画布并返回 trace（GET）
// @Description doc/370 §7.4：与生产触发同一段转发逻辑，但留在登录之后（`execute:agent`），因为这一次是调用方自己花工作区的 token 跑一遍画布并拿回 trace，不涉及凭据。六个方法都注册，与引擎的 `registerAnyMethod` 对齐——画布的 `methods` 白名单决定它实际接受哪几个。响应是引擎的 trace 信封，网关不解析：trace 的字段属于引擎，转成网关的类型就等于替引擎保证了一份它可能改的契约。
// @Tags agent
// @ID agentWebhookTestGet
// @Security BearerAuth
// @Param id path string true "智能体 ID"
// @Success 200 {object} docs.UpstreamPassthrough "引擎的 trace 信封：webhook_id / events[] / next_since_ts / finished"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法或请求体不可读）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "错误码 40305（缺少 agent 的 execute 权限）"
// @Failure 404 {object} docs.Envelope "智能体不存在，或不在调用方可见的范围内（引擎按 id 查画布，所以这一层必须替它问范围）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达）"
// @Router /api/v1/agents/{id}/webhook/test [get]
func contractAgentWebhookTestGet() {}

// contractAgentWebhookTestPost documents POST /api/v1/agents/{id}/webhook/test.
//
// @Summary 在工作区里试跑一次 Webhook 画布并返回 trace（POST）
// @Description doc/370 §7.4：与生产触发同一段转发逻辑，但留在登录之后（`execute:agent`），因为这一次是调用方自己花工作区的 token 跑一遍画布并拿回 trace，不涉及凭据。六个方法都注册，与引擎的 `registerAnyMethod` 对齐——画布的 `methods` 白名单决定它实际接受哪几个。响应是引擎的 trace 信封，网关不解析：trace 的字段属于引擎，转成网关的类型就等于替引擎保证了一份它可能改的契约。
// @Tags agent
// @ID agentWebhookTestPost
// @Security BearerAuth
// @Param id path string true "智能体 ID"
// @Accept json
// @Param body body object true "试跑载荷：与生产触发同一份转发路径，字段由画布 schema 决定"
// @Success 200 {object} docs.UpstreamPassthrough "引擎的 trace 信封：webhook_id / events[] / next_since_ts / finished"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法或请求体不可读）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "错误码 40305（缺少 agent 的 execute 权限）"
// @Failure 404 {object} docs.Envelope "智能体不存在，或不在调用方可见的范围内（引擎按 id 查画布，所以这一层必须替它问范围）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达）"
// @Router /api/v1/agents/{id}/webhook/test [post]
func contractAgentWebhookTestPost() {}

// contractAgentWebhookTestPut documents PUT /api/v1/agents/{id}/webhook/test.
//
// @Summary 在工作区里试跑一次 Webhook 画布并返回 trace（PUT）
// @Description doc/370 §7.4：与生产触发同一段转发逻辑，但留在登录之后（`execute:agent`），因为这一次是调用方自己花工作区的 token 跑一遍画布并拿回 trace，不涉及凭据。六个方法都注册，与引擎的 `registerAnyMethod` 对齐——画布的 `methods` 白名单决定它实际接受哪几个。响应是引擎的 trace 信封，网关不解析：trace 的字段属于引擎，转成网关的类型就等于替引擎保证了一份它可能改的契约。
// @Tags agent
// @ID agentWebhookTestPut
// @Security BearerAuth
// @Param id path string true "智能体 ID"
// @Accept json
// @Param body body object true "试跑载荷：与生产触发同一份转发路径，字段由画布 schema 决定"
// @Success 200 {object} docs.UpstreamPassthrough "引擎的 trace 信封：webhook_id / events[] / next_since_ts / finished"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法或请求体不可读）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "错误码 40305（缺少 agent 的 execute 权限）"
// @Failure 404 {object} docs.Envelope "智能体不存在，或不在调用方可见的范围内（引擎按 id 查画布，所以这一层必须替它问范围）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达）"
// @Router /api/v1/agents/{id}/webhook/test [put]
func contractAgentWebhookTestPut() {}

// contractAgentWebhookTestPatch documents PATCH /api/v1/agents/{id}/webhook/test.
//
// @Summary 在工作区里试跑一次 Webhook 画布并返回 trace（PATCH）
// @Description doc/370 §7.4：与生产触发同一段转发逻辑，但留在登录之后（`execute:agent`），因为这一次是调用方自己花工作区的 token 跑一遍画布并拿回 trace，不涉及凭据。六个方法都注册，与引擎的 `registerAnyMethod` 对齐——画布的 `methods` 白名单决定它实际接受哪几个。响应是引擎的 trace 信封，网关不解析：trace 的字段属于引擎，转成网关的类型就等于替引擎保证了一份它可能改的契约。
// @Tags agent
// @ID agentWebhookTestPatch
// @Security BearerAuth
// @Param id path string true "智能体 ID"
// @Accept json
// @Param body body object true "试跑载荷：与生产触发同一份转发路径，字段由画布 schema 决定"
// @Success 200 {object} docs.UpstreamPassthrough "引擎的 trace 信封：webhook_id / events[] / next_since_ts / finished"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法或请求体不可读）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "错误码 40305（缺少 agent 的 execute 权限）"
// @Failure 404 {object} docs.Envelope "智能体不存在，或不在调用方可见的范围内（引擎按 id 查画布，所以这一层必须替它问范围）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达）"
// @Router /api/v1/agents/{id}/webhook/test [patch]
func contractAgentWebhookTestPatch() {}

// contractAgentWebhookTestDelete documents DELETE /api/v1/agents/{id}/webhook/test.
//
// @Summary 在工作区里试跑一次 Webhook 画布并返回 trace（DELETE）
// @Description doc/370 §7.4：与生产触发同一段转发逻辑，但留在登录之后（`execute:agent`），因为这一次是调用方自己花工作区的 token 跑一遍画布并拿回 trace，不涉及凭据。六个方法都注册，与引擎的 `registerAnyMethod` 对齐——画布的 `methods` 白名单决定它实际接受哪几个。响应是引擎的 trace 信封，网关不解析：trace 的字段属于引擎，转成网关的类型就等于替引擎保证了一份它可能改的契约。
// @Tags agent
// @ID agentWebhookTestDelete
// @Security BearerAuth
// @Param id path string true "智能体 ID"
// @Success 200 {object} docs.UpstreamPassthrough "引擎的 trace 信封：webhook_id / events[] / next_since_ts / finished"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法或请求体不可读）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "错误码 40305（缺少 agent 的 execute 权限）"
// @Failure 404 {object} docs.Envelope "智能体不存在，或不在调用方可见的范围内（引擎按 id 查画布，所以这一层必须替它问范围）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达）"
// @Router /api/v1/agents/{id}/webhook/test [delete]
func contractAgentWebhookTestDelete() {}

// contractAgentWebhookTestHead documents HEAD /api/v1/agents/{id}/webhook/test.
//
// @Summary 在工作区里试跑一次 Webhook 画布并返回 trace（HEAD（只要响应头））
// @Description doc/370 §7.4：与生产触发同一段转发逻辑，但留在登录之后（`execute:agent`），因为这一次是调用方自己花工作区的 token 跑一遍画布并拿回 trace，不涉及凭据。六个方法都注册，与引擎的 `registerAnyMethod` 对齐——画布的 `methods` 白名单决定它实际接受哪几个。响应是引擎的 trace 信封，网关不解析：trace 的字段属于引擎，转成网关的类型就等于替引擎保证了一份它可能改的契约。
// @Tags agent
// @ID agentWebhookTestHead
// @Security BearerAuth
// @Param id path string true "智能体 ID"
// @Success 200 {object} docs.UpstreamPassthrough "引擎的 trace 信封：webhook_id / events[] / next_since_ts / finished"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法或请求体不可读）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "错误码 40305（缺少 agent 的 execute 权限）"
// @Failure 404 {object} docs.Envelope "智能体不存在，或不在调用方可见的范围内（引擎按 id 查画布，所以这一层必须替它问范围）"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达）"
// @Router /api/v1/agents/{id}/webhook/test [head]
func contractAgentWebhookTestHead() {}

// contractAgentWebhookLogs documents GET /api/v1/agents/{id}/webhook/logs.
//
// @Summary 轮询一次 Webhook 触发的事件游标
// @Description doc/370 §7.4：读一次触发的事件游标。`since_ts` 省略时引擎返回空游标（不读 Redis），带上上次的 `next_since_ts` 就能增量拉；`webhook_id` 用来只看某一次触发。游标与 `finished` 都由引擎算，网关只转发——轮询的终止条件是引擎说完成，不是网关猜测。
// @Tags agent
// @ID agentWebhookLogs
// @Security BearerAuth
// @Param id path string true "智能体 ID"
// @Param since_ts query number false "只返回这个时间戳之后的事件；省略时引擎不读存储，直接回一个空游标"
// @Param webhook_id query string false "只看某一次触发；省略时把最近一次触发的事件按时间合并"
// @Success 200 {object} docs.UpstreamPassthrough "webhook_id / events[] / next_since_ts / finished"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "错误码 40305（缺少 agent 的 read 权限）"
// @Failure 404 {object} docs.Envelope "智能体不存在或不在可见范围内"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达）"
// @Router /api/v1/agents/{id}/webhook/logs [get]
func contractAgentWebhookLogs() {}

// contractCreateAgentWebhookCredential documents POST /api/v1/agents/{id}/webhook/credentials.
//
// @Summary 签发（或轮换）当前用户的 Webhook 凭据：明文只返回一次
// @Description doc/370 §7.4：每用户凭据**只出现这一次**，ragflow-x 不留副本（留了就有第二个真相，而吊销发生在引擎，撤销后的凭据会在平台侧继续显得有效）。引擎把 `webhook_url` 写成它自己的路径，这里改写成调用方实际能访问的网关地址，路径与 query（也就是凭据本身）不动。引擎以 200 + 非零 code 拒绝时，这里返回 41140 的错误信封而不是 200：凭据只有一次机会，「拿到了」不能用成功状态配一个空的 data 来表示。
// @Tags agent
// @ID createAgentWebhookCredential
// @Security BearerAuth
// @Param id path string true "智能体 ID"
// @Accept json
// @Param body body object false "本接口不接受请求体（引擎忽略它）"
// @Produce json
// @Success 200 {object} docs.FreeFormObject "data 至少含 credential（明文，只此一次）与 webhook_url（已改写为网关地址）；引擎多返回的字段原样带出"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法）/ 41140（引擎以 200 + 非零 code 拒绝）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "缺少 agent 的 manage 权限：handler 里的 Authorize 自己拒；RBAC 中间件更早拒绝时用的是它自己的权限码"
// @Failure 404 {object} docs.Envelope "智能体不存在或不在可见范围内"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达，或引擎返回了没有 credential 的「成功」）"
// @Router /api/v1/agents/{id}/webhook/credentials [post]
func contractCreateAgentWebhookCredential() {}

// contractRevokeAgentWebhookCredential documents DELETE /api/v1/agents/{id}/webhook/credentials.
//
// @Summary 吊销当前用户的 Webhook 凭据
// @Description doc/370 §7.4：吊销调用方自己的凭据。吊销语义在引擎里，网关不缓存任何凭据，所以这里只是转发 + 审计；已经吊销过的凭据再吊销一次，返回的是引擎自己的回答（可重试）。
// @Tags agent
// @ID revokeAgentWebhookCredential
// @Security BearerAuth
// @Param id path string true "智能体 ID"
// @Produce json
// @Success 200 {object} docs.FreeFormObject "data 为 true；引擎的回答原样返回"
// @Failure 400 {object} docs.Envelope "错误码 40000（agent id 不合法）"
// @Failure 401 {object} docs.Envelope
// @Failure 403 {object} docs.Envelope "缺少 agent 的 manage 权限：handler 里的 Authorize 自己拒；RBAC 中间件更早拒绝时用的是它自己的权限码"
// @Failure 404 {object} docs.Envelope "智能体不存在或不在可见范围内"
// @Failure 502 {object} docs.Envelope "错误码 50266（引擎不可达）"
// @Router /api/v1/agents/{id}/webhook/credentials [delete]
func contractRevokeAgentWebhookCredential() {}

// --- Grading-driven routing (doc/develop/419 row 11) ------------------------

// contractListSensitivityRoutingPolicies documents GET /api/v1/sensitivity-routing/policies.
//
// @Summary 读取工作区的数据分级路由规则（只读）
// @Description doc/develop/419 row 11（G8）：一条规则 = 某密级 → 允许的模型别名 + 检索深度上限。按 public → confidential 排序返回（未知密级按 confidential 处理）。没有规则就是「不路由」，不是「走默认」——回答里的路由证据会带 no_policy_for_sensitivity 这个原因。
// @Tags sensitivity-routing
// @ID listSensitivityRoutingPolicies
// @Produce json
// @Success 200 {object} SensitivityRoutingPolicyListEnvelope
// @Failure 401 {object} docs.Envelope "错误码 401"
// @Failure 403 {object} docs.Envelope "错误码 403"
// @Security BearerAuth
// @Router /api/v1/sensitivity-routing/policies [get]
func contractListSensitivityRoutingPolicies() {}

// contractSaveSensitivityRoutingPolicy documents POST /api/v1/sensitivity-routing/policies.
//
// @Summary 写入一条数据分级路由规则（按密级 upsert）
// @Description 同一租户同一密级只有一条规则。`model_alias` 为空表示不改模型；`max_top_k`/`max_top_n` 为 0 表示不收紧该项；`min_similarity_threshold` 必须落在 0 到 1 之间。深度上限只收紧不放宽：请求原来比上限小就不动它。restricted 及以上密级 + 目标模型 provider 不是 local 的，请求会被 403 拒绝（出域控制）。非法入参返回 41199。
// @Tags sensitivity-routing
// @ID saveSensitivityRoutingPolicy
// @Accept json
// @Produce json
// @Param body body service.SensitivityRoutingPolicyInput true "规则字段"
// @Success 200 {object} SensitivityRoutingPolicyEnvelope
// @Failure 400 {object} docs.Envelope "错误码 41199（密级不在闭集、深度上限为负、相似度阈值越界）"
// @Failure 401 {object} docs.Envelope "错误码 401"
// @Failure 403 {object} docs.Envelope "错误码 403"
// @Security BearerAuth
// @Router /api/v1/sensitivity-routing/policies [post]
func contractSaveSensitivityRoutingPolicy() {}

// contractDeleteSensitivityRoutingPolicy documents DELETE /api/v1/sensitivity-routing/policies/{sensitivity}.
//
// @Summary 删除一条数据分级路由规则
// @Description 按密级删掉该租户的唯一一条规则；规则不存在返回 404。删除后该密级回到「无规则 = 不路由」的状态。
// @Tags sensitivity-routing
// @ID deleteSensitivityRoutingPolicy
// @Produce json
// @Param sensitivity path string true "密级（public / internal / restricted / confidential）"
// @Success 200 {object} map[string]bool
// @Failure 401 {object} docs.Envelope "错误码 401"
// @Failure 403 {object} docs.Envelope "错误码 403"
// @Failure 404 {object} docs.Envelope "规则不存在"
// @Security BearerAuth
// @Router /api/v1/sensitivity-routing/policies/{sensitivity} [delete]
func contractDeleteSensitivityRoutingPolicy() {}

// contractSetModelProviderEgressClass documents PUT /api/v1/model-providers/{id}/egress-class.
//
// @Summary 设置模型提供商的出域分类（local / external）
// @Description doc/develop/419 row 11 的另一半：`egress_class` 声明这个模型提供商是否在部署边界内。空字符串与任何非 `local` 值在读取时都按 external 处理（失败关闭）——restricted 及以上密级的路由规则指向 external provider 时会被拒绝。本接口是它唯一的写入口，不与 provider CRUD 混在一起。
// @Tags sensitivity-routing
// @ID setModelProviderEgressClass
// @Accept json
// @Produce json
// @Param id path string true "模型提供商 ID"
// @Param body body object true "{\"egress_class\": \"local\" | \"external\" | \"\"}"
// @Success 200 {object} object
// @Failure 400 {object} docs.Envelope "egress_class 取值不在闭集"
// @Failure 401 {object} docs.Envelope "错误码 401"
// @Failure 403 {object} docs.Envelope "错误码 403"
// @Failure 404 {object} docs.Envelope "模型提供商不存在"
// @Security BearerAuth
// @Router /api/v1/model-providers/{id}/egress-class [put]
func contractSetModelProviderEgressClass() {}

// --- User-level notification centre (doc/develop/419 row 6) -----------------

// contractListNotifications documents GET /api/v1/notifications.
//
// @Summary 读取当前用户的通知收件箱（分页）
// @Description doc/develop/419 row 6（G13）：只读当前登录用户的收件箱，没有「读别人的」端点。可按 `category`（approval / report / sync / quality）过滤，`unread=true` 只看未读。每条通知的 `read_at` 为空即未读。
// @Tags notification
// @ID listNotifications
// @Produce json
// @Param page query string false "查询参数 page（默认 1）"
// @Param page_size query string false "查询参数 page_size（默认 20）"
// @Param category query string false "通知类别：approval / report / sync / quality"
// @Param unread query string false "只看未读（true / 1）"
// @Success 200 {object} NotificationListEnvelope
// @Failure 400 {object} docs.Envelope "category 不在闭集"
// @Failure 401 {object} docs.Envelope "错误码 401"
// @Failure 403 {object} docs.Envelope "错误码 403"
// @Security BearerAuth
// @Router /api/v1/notifications [get]
func contractListNotifications() {}

// contractUnreadNotificationCount documents GET /api/v1/notifications/unread-count.
//
// @Summary 读取当前用户的未读通知数（侧栏徽标）
// @Description 返回 `{"count": n}`：当前用户 `read_at IS NULL` 的通知条数。侧栏徽标用它，所以是一条走索引的计数。
// @Tags notification
// @ID unreadNotificationCount
// @Produce json
// @Success 200 {object} object
// @Failure 401 {object} docs.Envelope "错误码 401"
// @Failure 403 {object} docs.Envelope "错误码 403"
// @Security BearerAuth
// @Router /api/v1/notifications/unread-count [get]
func contractUnreadNotificationCount() {}

// contractMarkNotificationRead documents POST /api/v1/notifications/{id}/read.
//
// @Summary 把一条通知标记为已读
// @Description 给当前用户自己的某条通知盖上 `read_at`。只能标自己的：别人的通知在这里是 404，不是 403——避免把「存在但不可见」告诉调用方。已读的行再标一次是幂等的。
// @Tags notification
// @ID markNotificationRead
// @Produce json
// @Accept json
// @Param id path string true "通知 ID"
// @Param body body object false "本接口不接受请求体"
// @Success 200 {object} map[string]bool
// @Failure 401 {object} docs.Envelope "错误码 401"
// @Failure 403 {object} docs.Envelope "错误码 403"
// @Failure 404 {object} docs.Envelope "通知不存在或不属于当前用户"
// @Security BearerAuth
// @Router /api/v1/notifications/{id}/read [post]
func contractMarkNotificationRead() {}

// contractMarkAllNotificationsRead documents POST /api/v1/notifications/read-all.
//
// @Summary 把当前用户的所有未读通知标记为已读
// @Description 返回 `{"updated": n}`：本次实际被盖 `read_at` 的行数。没有未读时返回 0 而不是报错。
// @Tags notification
// @ID markAllNotificationsRead
// @Produce json
// @Accept json
// @Param body body object false "本接口不接受请求体"
// @Success 200 {object} object
// @Failure 401 {object} docs.Envelope "错误码 401"
// @Failure 403 {object} docs.Envelope "错误码 403"
// @Security BearerAuth
// @Router /api/v1/notifications/read-all [post]
func contractMarkAllNotificationsRead() {}

// contractGetNotificationSubscriptions documents GET /api/v1/notifications/subscriptions.
//
// @Summary 读取当前通知订阅开关（8 个，默认全开）
// @Description 四类别（approval / report / sync / quality）× 两通道（site / digest）共 8 个开关，键形如 `approval:site`。没有显式写过的开关取默认值（开）。`explicit` 标出哪些是用户真的写过行的。
// @Tags notification
// @ID getNotificationSubscriptions
// @Produce json
// @Success 200 {object} NotificationSubscriptionEnvelope
// @Failure 401 {object} docs.Envelope "错误码 401"
// @Failure 403 {object} docs.Envelope "错误码 403"
// @Security BearerAuth
// @Router /api/v1/notifications/subscriptions [get]
func contractGetNotificationSubscriptions() {}

// contractSaveNotificationSubscriptions documents PUT /api/v1/notifications/subscriptions.
//
// @Summary 写入当前通知订阅开关
// @Description 只写请求里点名的开关；键不在 8 个合法键里会被整批拒绝（不会写一半）。`site` 关了该类别就不再写站内行；`digest` 关了就不进每日摘要的候选。返回写入后的完整 8 个开关视图。
// @Tags notification
// @ID saveNotificationSubscriptions
// @Accept json
// @Produce json
// @Param body body service.NotificationSubscriptionInput true "要改的开关（键形如 approval:site）"
// @Success 200 {object} NotificationSubscriptionEnvelope
// @Failure 400 {object} docs.Envelope "未知的开关键或空请求"
// @Failure 401 {object} docs.Envelope "错误码 401"
// @Failure 403 {object} docs.Envelope "错误码 403"
// @Security BearerAuth
// @Router /api/v1/notifications/subscriptions [put]
func contractSaveNotificationSubscriptions() {}

// contractUnsubscribeNotifications documents GET /api/v1/notifications/unsubscribe/{token}.
//
// @Summary 一键退订邮件摘要（免登录）
// @Description 邮件摘要底部的退订链接。令牌本身是能力（capability），没有会话可校验，所以这条路由在认证组之外。令牌一次性：第二次打开仍回 200「已处理」。未知令牌回 404。会把对应的 (category, digest) 开关置关，同类的 site 开关不动。
// @Tags notification
// @ID unsubscribeNotifications
// @Produce text/plain
// @Param token path string true "退订令牌"
// @Success 200 {string} string "已退订"
// @Failure 404 {string} string "退订链接无效"
// @Router /api/v1/notifications/unsubscribe/{token} [get]
func contractUnsubscribeNotifications() {}

// contractGetGovernanceDefaults documents GET /api/v1/knowledge-lifecycle/governance-defaults.
//
// @Summary 读取租户知识治理默认策略
// @Description 返回当前租户的默认治理策略只读视图（DefaultsView）。尚无默认行时不隐式创建，返回 policy_version=0 且六个默认字段全为 null。只读接口不写业务审计、不改版本、不生成待办。需要 read:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID getGovernanceDefaults
// @Produce json
// @Success 200 {object} GovernanceDefaultsEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-lifecycle 权限"
// @Security BearerAuth
// @Router /api/v1/knowledge-lifecycle/governance-defaults [get]
func contractGetGovernanceDefaults() {}

// contractPutGovernanceDefaults documents PUT /api/v1/knowledge-lifecycle/governance-defaults.
//
// @Summary 更新租户知识治理默认策略并刷新建议
// @Description 全量替换租户默认策略；六个默认键均必填且可显式 null，未知键与类型不符严格返回 400。成功后在同一事务内递增 policy_version，刷新受影响的 suggested+tenant_default 字段与数据集版本，为每个受影响数据集写 dataset.governance.sync 审计并写一条 governance_default.update 审计。expected_policy_version 不匹配返回 409/41180 并携带最新 DefaultsView；清空默认不追溯修改既有建议。需要 manage:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID putGovernanceDefaults
// @Accept json
// @Produce json
// @Param body body GovernanceDefaultsPutRequest true "默认策略全量替换请求"
// @Success 200 {object} GovernanceDefaultsPutEnvelope
// @Failure 400 {object} docs.Envelope "40000 默认值非法、未知字段或类型错误"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-lifecycle 权限"
// @Failure 409 {object} GovernanceDefaultsEnvelope "41180 expected_policy_version 冲突，data 为最新 DefaultsView"
// @Failure 500 {object} docs.Envelope "50000 内部写入失败或审计超长，整单回滚"
// @Security BearerAuth
// @Router /api/v1/knowledge-lifecycle/governance-defaults [put]
func contractPutGovernanceDefaults() {}

// contractGetDatasetGovernance documents GET /api/v1/datasets/{id}/governance.
//
// @Summary 读取数据集治理视图
// @Description 返回数据集五字段治理视图：完整度（仅四项必需字段计入分母）、字段状态/来源/值/运行状态、风险项与待办摘要。治理状态与待办实时推导不落库；无 origin 行时按 434 F2-08 兜底，读取失败返回错误而不是伪造 unclassified。只读接口不写业务审计、不改版本。需要 read:dataset 且沿用数据集可见范围。
// @Tags knowledge-lifecycle
// @ID getDatasetGovernance
// @Produce json
// @Param id path string true "数据集 ID"
// @Success 200 {object} DatasetGovernanceEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无读取权限"
// @Failure 404 {object} docs.Envelope "404 数据集不存在、跨租户或不可见"
// @Failure 500 {object} docs.Envelope "50000 治理状态读取失败"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/governance [get]
func contractGetDatasetGovernance() {}

// contractConfirmDatasetGovernance documents POST /api/v1/datasets/{id}/governance/confirm.
//
// @Summary 确认数据集治理字段
// @Description 在同一事务内确认请求中列出的一个或多个治理字段（owner/sensitivity/business_domain/validity/review），写业务列、origin、递增一次 governance_version 并逐字段写 dataset.governance.confirm 审计。expected_governance_version 必须等于当前版本，否则返回 409/41180 且 data 为最新视图；任何校验、归属或写库失败整单回滚。需要 confirm:own 且服务层按角色叠加归属/团队/数据域校验。
// @Tags knowledge-lifecycle
// @ID confirmDatasetGovernance
// @Accept json
// @Produce json
// @Param id path string true "数据集 ID"
// @Param body body GovernanceConfirmRequest true "字段确认请求"
// @Success 200 {object} DatasetGovernanceEnvelope
// @Failure 400 {object} docs.Envelope "40000 字段校验失败、未知字段或类型错误"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无确认权限或归属/团队/数据域不符"
// @Failure 404 {object} docs.Envelope "404 数据集不存在、跨租户或不可见"
// @Failure 409 {object} DatasetGovernanceEnvelope "41180 expected_governance_version 冲突，data 为最新视图"
// @Failure 500 {object} docs.Envelope "50000 内部写入失败，整单回滚"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/governance/confirm [post]
func contractConfirmDatasetGovernance() {}

// contractClaimDatasetGovernance documents POST /api/v1/datasets/{id}/governance/claim.
//
// @Summary 认领数据集个人责任人
// @Description 将当前认证用户写为该数据集 owner_id，按“省略保留、显式 null/空串清空、非空设置”的规则处理可选 owner_team_id，同时把 owner 字段 origin 置为 confirmed、递增 governance_version 并写 dataset.governance.claim 审计。expected_governance_version 不匹配返回 409/41180 并携带最新视图；团队资格与归属不符在写事务前返回 403，不存在/跨租户团队返回 400。需要 confirm:own。
// @Tags knowledge-lifecycle
// @ID claimDatasetGovernance
// @Accept json
// @Produce json
// @Param id path string true "数据集 ID"
// @Param body body GovernanceClaimRequest true "个人责任人认领请求"
// @Success 200 {object} DatasetGovernanceEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求校验失败、未知字段或团队不存在"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无确认权限、归属不符或团队资格不足"
// @Failure 404 {object} docs.Envelope "404 数据集不存在、跨租户或不可见"
// @Failure 409 {object} DatasetGovernanceEnvelope "41180 expected_governance_version 冲突，data 为最新视图"
// @Failure 500 {object} docs.Envelope "50000 内部写入失败，整单回滚"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/governance/claim [post]
func contractClaimDatasetGovernance() {}

// contractGetAsset360 documents GET /api/v1/assets/{assetType}/{assetId}.
//
// @Summary 读取资产 360 只读聚合视图
// @Description 按资产类型返回 identity/governance/relations/lifecycle/audit/quality 六个区块。relations 恒为 not_verified、lifecycle 对数据集与逻辑文档为 not_implemented，这些区块 data 必为 null。unavailable/not_implemented/not_verified 不以空数组或 0 冒充。只读接口不写业务审计、不改版本、不生成待办；assetType 仅接受 dataset/logical_document/connector/knowledge_collection。
// @Tags knowledge-lifecycle
// @ID getAsset360
// @Produce json
// @Param assetType path string true "资产类型（小写闭集）" enums:"dataset,logical_document,connector,knowledge_collection"
// @Param assetId path string true "资产 ID"
// @Success 200 {object} Asset360Envelope
// @Failure 400 {object} docs.Envelope "40000 assetType 不在闭集或参数非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无读取权限"
// @Failure 404 {object} docs.Envelope "404 资产不存在、跨租户或不可见"
// @Failure 500 {object} docs.Envelope "50000 内部失败"
// @Security BearerAuth
// @Router /api/v1/assets/{assetType}/{assetId} [get]
func contractGetAsset360() {}

// contractListGovernanceTodos documents GET /api/v1/knowledge-lifecycle/governance-todos.
//
// @Summary 实时推导知识治理待办列表
// @Description 按当前治理状态实时计算数据集治理待办（12 类闭集），不建任务表、不写审计、不生成通知。按优先级、资产 ID、字段、待办类型确定性排序后分页；total 只统计当前用户可见数据集产生的待办。page>=1，page_size 为 1..100，asset_type 仅接受 dataset，字段/待办类型/优先级必须属于各自闭集，非法查询参数返回 400/40000。
// @Tags knowledge-lifecycle
// @ID listGovernanceTodos
// @Produce json
// @Param page query int false "页码，默认 1，最小 1"
// @Param page_size query int false "每页条数，默认 20，范围 1..100"
// @Param asset_type query string false "资产类型过滤，E1 仅 dataset"
// @Param asset_id query string false "数据集 ID 精确过滤"
// @Param project_id query string false "项目 ID 精确过滤"
// @Param field query string false "治理字段过滤" enums:"owner,sensitivity,business_domain,validity,review"
// @Param todo_type query string false "待办类型过滤" enums:"owner_missing,owner_reassignment,owner_unconfirmed,sensitivity_unclassified,sensitivity_unconfirmed,sensitivity_invalid,business_domain_unconfirmed,validity_unconfirmed,validity_invalid_config,validity_expired,review_unconfirmed,review_overdue"
// @Param priority query string false "优先级过滤" enums:"P0,P1,P2"
// @Success 200 {object} GovernanceTodoPageEnvelope
// @Failure 400 {object} docs.Envelope "40000 查询参数非法或越界"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-lifecycle 权限"
// @Failure 500 {object} docs.Envelope "50000 内部读取失败"
// @Security BearerAuth
// @Router /api/v1/knowledge-lifecycle/governance-todos [get]
func contractListGovernanceTodos() {}

// contractListKnowledgeChangeCases documents GET /api/v1/knowledge-ops/change-cases.
//
// @Summary 列出知识变更 case
// @Description 按当前租户列出知识资产变更/退役/恢复流程 case，支持资产、状态和状态分组过滤并分页。需要 read:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID listKnowledgeChangeCases
// @Produce json
// @Param page query int false "页码，默认 1"
// @Param page_size query int false "每页条数，默认 20，最大 100"
// @Param asset_type query string false "资产类型过滤"
// @Param asset_id query string false "资产 ID 过滤"
// @Param state query string false "case 状态过滤"
// @Param state_group query string false "case 状态分组过滤"
// @Success 200 {object} KnowledgeChangeCaseListEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-lifecycle 权限"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/change-cases [get]
func contractListKnowledgeChangeCases() {}

// contractCreateKnowledgeChangeCase documents POST /api/v1/knowledge-ops/change-cases.
//
// @Summary 创建知识变更 case
// @Description 为知识资产创建变更流程 case；同资产同开启态互斥，idempotency_key 幂等，重复提交返回 409/41195。需要 manage:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID createKnowledgeChangeCase
// @Accept json
// @Produce json
// @Param body body lifecycleCaseWriteRequest true "case 创建请求"
// @Success 200 {object} KnowledgeChangeCaseEnvelope
// @Failure 400 {object} docs.Envelope "40060 请求体非法或 40090 资产类型、资产或变更类型非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-lifecycle 权限"
// @Failure 409 {object} docs.Envelope "41195 存在未关闭 case"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/change-cases [post]
func contractCreateKnowledgeChangeCase() {}

// contractGetKnowledgeChangeCase documents GET /api/v1/knowledge-ops/change-cases/{id}.
//
// @Summary 读取知识变更 case 详情
// @Description 返回指定 case 的九态流程字段、影响索引状态、验证/审批/发布关联与行版本，并附专家层：发布后索引债务（old_cleanup_pending 等）、该资产检索控制与清理详情、case 审计时间线（含清理尝试与并发冲突）；读取失败的区块标记 unavailable，不伪装为空。需要 read:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID getKnowledgeChangeCase
// @Produce json
// @Param id path string true "case ID"
// @Success 200 {object} KnowledgeChangeCaseDetailEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-lifecycle 权限"
// @Failure 404 {object} docs.Envelope "404 case 不存在"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/change-cases/{id} [get]
func contractGetKnowledgeChangeCase() {}

// contractAnalyzeKnowledgeChangeCase documents POST /api/v1/knowledge-ops/change-cases/{id}/impact-analysis.
//
// @Summary 刷新知识变更影响分析
// @Description 重建依赖索引并生成该 case 的影响清单，递增 analysis_seq；依赖索引不完整时返回 partial 状态与原因。需要 manage:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID analyzeKnowledgeChangeCase
// @Accept json
// @Produce json
// @Param id path string true "case ID"
// @Param body body lifecycleCaseWriteRequest false "可选 expected_row_version"
// @Success 200 {object} KnowledgeChangeCaseEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-lifecycle 权限"
// @Failure 404 {object} docs.Envelope "404 case 不存在"
// @Failure 409 {object} docs.Envelope "41180 版本冲突或状态不允许分析"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/change-cases/{id}/impact-analysis [post]
func contractAnalyzeKnowledgeChangeCase() {}

// contractValidateKnowledgeChangeCase documents POST /api/v1/knowledge-ops/change-cases/{id}/validation.
//
// @Summary 提交知识变更验证门
// @Description 记录验证运行结论与覆盖范围并推进 case 状态；失败证据保留，不能以缺失覆盖代替通过。HIGH/CRITICAL 数据集的最新影响报告检索预检未通过且未接受风险时返回 409/41181。传入 eval_set_id 时评估集未就绪返回 202 与等待原因，不创建空跑。需要 manage:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID validateKnowledgeChangeCase
// @Accept json
// @Produce json
// @Param id path string true "case ID"
// @Param body body lifecycleCaseWriteRequest true "验证提交请求"
// @Success 200 {object} KnowledgeValidationWaitEnvelope
// @Success 202 {object} KnowledgeValidationWaitEnvelope "评估集未就绪，返回等待原因，不创建空跑通过"
// @Failure 400 {object} docs.Envelope "40070 / 40072 验证提交参数非法或 40090 未完成影响分析、决策非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-lifecycle 权限"
// @Failure 404 {object} docs.Envelope "404 case 不存在"
// @Failure 409 {object} docs.Envelope "41180 版本冲突 / 41181 最新影响报告检索预检未通过 / 41195 状态不允许验证"
// @Failure 500 {object} docs.Envelope "50000 内部写入失败"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/change-cases/{id}/validation [post]
func contractValidateKnowledgeChangeCase() {}

// contractAcceptKnowledgeChangeRisk documents POST /api/v1/knowledge-ops/change-cases/{id}/risk-acceptance.
//
// @Summary 记录知识变更风险接受
// @Description 由租户管理员在验证或审批待处理阶段记录必填风险接受原因；风险接受持久化在 case 行并写入审计，后续检索预检 409/41181 门禁对已接受风险的 case 放行。缺失覆盖的 validation_pending case 推进到 approval_pending。需要 manage:knowledge-lifecycle 且操作者为 tenant_admin。
// @Tags knowledge-lifecycle
// @ID acceptKnowledgeChangeRisk
// @Accept json
// @Produce json
// @Param id path string true "case ID"
// @Param body body lifecycleCaseWriteRequest true "风险接受请求（expected_row_version 与 reason 必填）"
// @Success 200 {object} KnowledgeChangeCaseEnvelope
// @Failure 400 {object} docs.Envelope "40060 请求体非法 / 40090 风险接受原因为空或超长"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "40305 无 manage:knowledge-lifecycle 权限 / 40300 需要 tenant_admin 角色"
// @Failure 404 {object} docs.Envelope "404 case 不存在"
// @Failure 409 {object} docs.Envelope "41180 版本冲突 / 41195 当前状态不允许风险接受"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/change-cases/{id}/risk-acceptance [post]
func contractAcceptKnowledgeChangeRisk() {}

// contractSubmitKnowledgeChangeApproval documents POST /api/v1/knowledge-ops/change-cases/{id}/approval.
//
// @Summary 提交知识变更审批
// @Description 通过共享审批引擎为 case 提交 update/retire 审批；未命中审批策略时直接记录无审批并允许继续流程。HIGH/CRITICAL 数据集的最新影响报告检索预检未通过且未接受风险时返回 409/41181。需要 manage:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID submitKnowledgeChangeApproval
// @Accept json
// @Produce json
// @Param id path string true "case ID"
// @Param body body lifecycleCaseWriteRequest true "审批提交请求"
// @Success 200 {object} KnowledgeChangeCaseEnvelope
// @Failure 400 {object} docs.Envelope "40000 / 40087 / 40088 / 41167 审批策略或审批主体校验失败"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-lifecycle 权限"
// @Failure 409 {object} docs.Envelope "41180 版本冲突 / 41181 最新影响报告检索预检未通过 / 状态不允许提交审批"
// @Failure 429 {object} docs.Envelope "42940 审批提交过于频繁"
// @Failure 500 {object} docs.Envelope "50000 内部写入失败"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/change-cases/{id}/approval [post]
func contractSubmitKnowledgeChangeApproval() {}

// contractPublishKnowledgeChangeCase documents POST /api/v1/knowledge-ops/change-cases/{id}/publish.
//
// @Summary 执行知识变更发布
// @Description 在验证门、审批门与发布权限均满足时执行发布并记录 publish_attempt_id，使用乐观锁幂等推进。需要 execute:logical-document 与 case 归属范围。
// @Tags knowledge-lifecycle
// @ID publishKnowledgeChangeCase
// @Accept json
// @Produce json
// @Param id path string true "case ID"
// @Param body body lifecycleCaseWriteRequest true "发布请求"
// @Success 200 {object} KnowledgeChangeCaseEnvelope
// @Failure 400 {object} docs.Envelope "40090 发布参数非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 execute:logical-document 权限或 42263 资产被检索控制阻断"
// @Failure 409 {object} docs.Envelope "40995 / 40997 / 41180 / 41194 / 41195 版本或状态冲突、发布门禁阻塞"
// @Failure 502 {object} docs.Envelope "50330 恢复后重新启用文档失败"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/change-cases/{id}/publish [post]
func contractPublishKnowledgeChangeCase() {}

// contractCancelKnowledgeChangeCase documents POST /api/v1/knowledge-ops/change-cases/{id}/cancel.
//
// @Summary 取消知识变更 case
// @Description 取消尚未终态的 case；终态重复取消返回 409/41195，expected_row_version 冲突返回 409/41180。需要 manage:knowledge-lifecycle 与 expected_row_version。
// @Tags knowledge-lifecycle
// @ID cancelKnowledgeChangeCase
// @Accept json
// @Produce json
// @Param id path string true "case ID"
// @Param body body lifecycleCaseWriteRequest true "取消请求"
// @Success 200 {object} KnowledgeChangeCaseEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-lifecycle 权限"
// @Failure 409 {object} docs.Envelope "41180 版本冲突或 41195 case 已关闭"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/change-cases/{id}/cancel [post]
func contractCancelKnowledgeChangeCase() {}

// contractListKnowledgeLifecycleDependencies documents GET /api/v1/knowledge-lifecycle/dependencies.
//
// @Summary 查询知识资产依赖
// @Description 按 target_type/target_id 返回派生依赖索引行及 relation_index_status；索引未构建时返回 not_built。需要 read:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID listKnowledgeLifecycleDependencies
// @Produce json
// @Param target_type query string false "目标资产类型"
// @Param target_id query string false "目标资产 ID"
// @Success 200 {object} KnowledgeLifecycleDependencyEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-lifecycle 权限"
// @Security BearerAuth
// @Router /api/v1/knowledge-lifecycle/dependencies [get]
func contractListKnowledgeLifecycleDependencies() {}

// contractGetReportCitationImpact documents GET /api/v1/reports/citation-impact.
//
// @Summary 聚合报告对知识资产的引用影响
// @Description 按报告修订去重汇总目标知识资产被保存报告引用的数量，并区分已确认版本引用、版本未知引用和无法核实引用；无法映射的引擎文档计为 partial。需要 read:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID getReportCitationImpact
// @Produce json
// @Param target_type query string false "目标资产类型"
// @Param target_id query string false "目标资产 ID"
// @Param target_version query string false "目标版本"
// @Success 200 {object} ReportCitationImpactEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-lifecycle 权限"
// @Security BearerAuth
// @Router /api/v1/reports/citation-impact [get]
func contractGetReportCitationImpact() {}

// contractCreateKnowledgeRetirement documents POST /api/v1/knowledge-lifecycle/retirements.
//
// @Summary 发起知识资产退役
// @Description 同步校验权限与资产存在后，在同一事务内创建退役 case 并写入 blocked 检索控制；提交后异步执行影响分析与清理，清理验证通过前不得确认退役。需要 manage:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID createKnowledgeRetirement
// @Accept json
// @Produce json
// @Param body body lifecycleCaseWriteRequest true "退役申请请求"
// @Success 200 {object} KnowledgeChangeCaseEnvelope
// @Failure 400 {object} docs.Envelope "40060 请求体非法或缺少原因/生效时间"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-lifecycle 权限"
// @Failure 409 {object} docs.Envelope "41180 版本冲突或存在未关闭 case"
// @Security BearerAuth
// @Router /api/v1/knowledge-lifecycle/retirements [post]
func contractCreateKnowledgeRetirement() {}

// contractRetryKnowledgeRetirementCleanup documents POST /api/v1/knowledge-lifecycle/retirements/{caseId}/cleanup-retry.
//
// @Summary 重试退役清理
// @Description 对退役 case 关联的检索控制重新执行清理，不改变控制状态；返回最新控制行。需要 manage:knowledge-lifecycle。
// @Tags knowledge-lifecycle
// @ID retryKnowledgeRetirementCleanup
// @Accept json
// @Produce json
// @Param caseId path string true "退役 case ID"
// @Param body body lifecycleCaseWriteRequest false "可选 expected_row_version"
// @Success 200 {object} KnowledgeRetrievalControlEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-lifecycle 权限"
// @Failure 404 {object} docs.Envelope "404 case 或控制行不存在"
// @Failure 409 {object} docs.Envelope "41195 case 非待退役或控制非 blocked"
// @Security BearerAuth
// @Router /api/v1/knowledge-lifecycle/retirements/{caseId}/cleanup-retry [post]
func contractRetryKnowledgeRetirementCleanup() {}

// contractConfirmKnowledgeRetirement documents POST /api/v1/knowledge-lifecycle/retirements/{caseId}/confirm.
//
// @Summary 最终确认知识资产退役
// @Description 仅在清理验证通过后允许确认 retired；租户启用双人审批时强制确认人不同于申请人。需要 confirm:own 权限。请求体可携带 expected_row_version。
// @Tags knowledge-lifecycle
// @ID confirmKnowledgeRetirement
// @Accept json
// @Produce json
// @Param caseId path string true "退役 case ID"
// @Param body body lifecycleCaseWriteRequest false "确认请求（含 expected_row_version）"
// @Success 200 {object} KnowledgeChangeCaseEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 confirm:own 权限或违反双人约束"
// @Failure 404 {object} docs.Envelope "404 case 不存在"
// @Failure 409 {object} docs.Envelope "41180 版本冲突或清理尚未通过"
// @Security BearerAuth
// @Router /api/v1/knowledge-lifecycle/retirements/{caseId}/confirm [post]
func contractConfirmKnowledgeRetirement() {}

// contractCreateKnowledgeRestoration documents POST /api/v1/knowledge-lifecycle/restorations.
//
// @Summary 发起知识资产恢复
// @Description 为已退役资产创建恢复 case 并解除检索阻断，同一资产未终态恢复唯一；不走撤回快捷方式。需要 manage:knowledge-lifecycle 与发布所需权限。
// @Tags knowledge-lifecycle
// @ID createKnowledgeRestoration
// @Accept json
// @Produce json
// @Param body body lifecycleCaseWriteRequest true "恢复请求"
// @Success 200 {object} KnowledgeChangeCaseEnvelope
// @Failure 400 {object} docs.Envelope "40060 请求体非法或 40090 资产类型、资产或变更类型非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-lifecycle 权限"
// @Failure 409 {object} docs.Envelope "41195 存在未关闭恢复"
// @Security BearerAuth
// @Router /api/v1/knowledge-lifecycle/restorations [post]
func contractCreateKnowledgeRestoration() {}

var (
	_ = docs.Envelope{}
	_ DataScopeActivationRequest
	_ DataScopePolicyInputChangeRequest
	_ DataScopeApprovalAcceptedEnvelope
	_ DataScopePolicyVersionResponse
	_ DataScopePolicyVersionEnvelope
	_ DataScopePurgeResponse
	_ DataScopePurgeEnvelope
	_ DataScopeDecisionEnvelope
	_ = model.User{}
	_ = model.Role{}
	_ = model.Permission{}
	_ = model.Tenant{}
	_ = model.UserClearance{}
	_ = db.ResourceActions{}
	_ = response.Page{}
	_ = service.TokenResult{}
	_ = LoginRequest{}
	_ = RefreshRequest{}
	_ = LogoutResponse{}
	_ = MeResponse{}
	_ = OIDCStatusResponse{}
	_ = CreateUserRequest{}
	_ = UpdateUserRequest{}
	_ = AssignRoleRequest{}
	_ = AssignRoleResponse{}
	_ = UserStatusRequest{}
	_ = UserStatusResponse{}
	_ = IDResponse{}
	_ = SetClearanceRequest{}
	_ = UserClearanceResponse{}
	_ = CreateRoleRequest{}
	_ = UpdateRoleRequest{}
	_ = SetRolePermissionsRequest{}
	_ = RolePermissionsResponse{}
	_ = CreateTenantRequest{}
	_ = UpdateTenantRequest{}
	_ = BatchTenantStatusRequest{}
	_ = BatchTenantStatusResponse{}
	_ = SourceIdentityRegistration{}
	_ = SourceIdentityLookup{}
	_ = model.SourceIdentityMap{}
	_ = model.ConnectorACLPolicy{}
	_ = model.SourceACLProjection{}
	_ = service.SourceIdentityInput{}
	_ = service.SourceIdentityConfirmInput{}
	_ = service.SourceIdentityDisableInput{}
	_ = service.ACLPolicyInput{}
	_ = service.ACLProjectionInput{}
	_ = service.SupersedeDocumentVersionInput{}
	_ = service.PublishIntentDecisionInput{}
	_ = service.PublishQueue{}
	_ = model.VersionPublishAttempt{}
	_ = model.DocumentVersion{}
	_ = SupersedeLogicalDocumentVersionEnvelope{}
	_ = PublishQueueEnvelope{}
	_ = PublishIntentEnvelope{}
	_ = service.PublishAttemptList{}
	_ = service.PublishAttemptResolutionInput{}
	_ = PublishAttemptListEnvelope{}
	_ = PublishAttemptResolutionEnvelope{}
	_ = PublishIntentDecisionEnvelope{}
	_ = incrementalRestoreRequest{}
	_ = SuggestConnectorTablesRequest{}
	_ = SuggestConnectorTablesEnvelope{}
	_ = service.ConnectorSuggestResult{}
	_ = ValidateConnectorTablesRequest{}
	_ = ValidateConnectorTablesEnvelope{}
	_ = service.ConnectorValidateInput{}
	_ = service.ConnectorValidateMapping{}
	_ = service.ConnectorValidateResult{}
	_ = service.ConnectorValidatedTable{}
	_ = service.ConnectorValidateSummary{}
	_ = connectorpkg.TableMapping{}
	_ = connectorpkg.MappingProblem{}
	_ = connectorpkg.ProbeCheck{}
	_ = service.RestoreIncrementalSourceResult{}
	_ = ConfirmConnectorRekeyRequest{}
	_ = ConnectorRekeyEnvelope{}
	_ = service.ConnectorRekeyPreview{}
	_ = service.ConnectorRekeySample{}
	_ = SensitivityRoutingPolicyListEnvelope{}
	_ = SensitivityRoutingPolicyEnvelope{}
	_ = NotificationListEnvelope{}
	_ = NotificationSubscriptionEnvelope{}
	_ = service.SensitivityRoutingPolicyInput{}
	_ = service.NotificationSubscriptionInput{}
	_ = GovernanceDefaultsPutRequest{}
	_ = GovernanceConfirmOwnerField{}
	_ = GovernanceConfirmSensitivityField{}
	_ = GovernanceConfirmBusinessDomainField{}
	_ = GovernanceConfirmValidityField{}
	_ = GovernanceConfirmReviewField{}
	_ = GovernanceConfirmFields{}
	_ = GovernanceConfirmRequest{}
	_ = GovernanceClaimRequest{}
	_ = GovernanceDefaultsEnvelope{}
	_ = GovernanceDefaultsPutEnvelope{}
	_ = DatasetGovernanceEnvelope{}
	_ = GovernanceTodoPageEnvelope{}
	_ = Asset360Envelope{}
	_ = KnowledgeChangeCaseEnvelope{}
	_ = KnowledgeChangeCaseListEnvelope{}
	_ = KnowledgeChangeCasePage{}
	_ = KnowledgeLifecycleDependencyEnvelope{}
	_ = KnowledgeLifecycleDependencyPage{}
	_ = ReportCitationImpactEnvelope{}
	_ = KnowledgeRetrievalControlEnvelope{}
	_ = service.DefaultsView{}
	_ = service.DefaultsPutView{}
	_ = service.DatasetGovernanceView{}
	_ = service.GovernanceTodoPage{}
	_ = service.Asset360View{}
	_ = FeedbackLocalizationEnvelope{}
	_ = KnowledgeTagAssignmentRequest{}
	_ = KnowledgeTagDeletedResponse{}
	_ = KnowledgeTagListEnvelope{}
	_ = KnowledgeTagEnvelope{}
	_ = KnowledgeTagDeletedEnvelope{}
	_ = KnowledgeTagDatasetsEnvelope{}
	_ = KnowledgeTagAssignmentEnvelope{}
	_ = ConversationOpsDashboardEnvelope{}
	_ = ConversationOpsSessionPage{}
	_ = ConversationOpsSessionListEnvelope{}
	_ = ConversationOpsSessionDetailEnvelope{}
	_ = ConversationWelcomeEnvelope{}
	_ = service.KnowledgeTagSummary{}
	_ = service.ConversationOpsDashboard{}
	_ = service.ConversationOpsSessionDetail{}
	_ = service.ConversationWelcome{}
	_ = service.KnowledgeTagInput{}
)

// contractQualityLayers documents GET /api/v1/quality/layers.
//
// @Summary 读取三层知识质量指标
// @Description 返回 L1 知识质量、L2 线上代理、L3 评估闭环三层指标，每项带分子/分母；分母为 0 时 value=null 并给出原因；不输出综合分，不读取 legacy average_quality_score。
// @Tags knowledge-quality
// @ID getQualityLayers
// @Produce json
// @Success 200 {object} QualityLayersEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无读权限"
// @Security BearerAuth
// @Router /api/v1/quality/layers [get]
func contractQualityLayers() {}

// contractQualityGates documents GET /api/v1/datasets/{id}/quality-gates.
//
// @Summary 读取数据集质量门禁解释
// @Description 返回检索回归与回答回归的门禁检查状态与原因；与文档门禁、E2 case 详情共用同一计算；未校准或不可比时保持 skipped，绝不为 passed。
// @Tags knowledge-quality
// @ID getDatasetQualityGates
// @Produce json
// @Param id path string true "数据集 ID"
// @Success 200 {object} QualityGateEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-lifecycle 权限"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/quality-gates [get]
func contractQualityGates() {}

// contractListAnswerJudgeProtocols documents GET /api/v1/eval-judge/protocols.
//
// @Summary 列出回答判分协议
// @Description 返回租户已注册的不可变回答判分协议版本。需要 read:eval-judge。
// @Tags eval-judge
// @ID listAnswerJudgeProtocols
// @Produce json
// @Success 200 {object} AnswerJudgeProtocolListEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:eval-judge 权限"
// @Security BearerAuth
// @Router /api/v1/eval-judge/protocols [get]
func contractListAnswerJudgeProtocols() {}

// contractCreateAnswerJudgeProtocol documents POST /api/v1/eval-judge/protocols.
//
// @Summary 注册回答判分协议
// @Description 创建新的不可变判分协议版本；模型或提示词变化必须创建新版本。需要 manage:eval-judge。
// @Tags eval-judge
// @ID createAnswerJudgeProtocol
// @Accept json
// @Produce json
// @Param body body answerJudgeProtocolRequest true "判分协议"
// @Success 200 {object} AnswerJudgeProtocolEnvelope
// @Failure 400 {object} docs.Envelope "400 参数缺失"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:eval-judge 权限"
// @Failure 409 {object} docs.Envelope "40984 协议版本已存在"
// @Security BearerAuth
// @Router /api/v1/eval-judge/protocols [post]
func contractCreateAnswerJudgeProtocol() {}

// contractListAnswerJudgeCalibrations documents GET /api/v1/eval-judge/calibrations.
//
// @Summary 列出判分校准制品
// @Description 按协议返回人工标注校准制品。需要 read:eval-judge。
// @Tags eval-judge
// @ID listAnswerJudgeCalibrations
// @Produce json
// @Param protocol_id query string false "协议 ID 过滤"
// @Success 200 {object} AnswerJudgeCalibrationListEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:eval-judge 权限"
// @Security BearerAuth
// @Router /api/v1/eval-judge/calibrations [get]
func contractListAnswerJudgeCalibrations() {}

// contractCreateAnswerJudgeCalibration documents POST /api/v1/eval-judge/calibrations.
//
// @Summary 登记判分校准制品
// @Description 为 active 且未过期的协议登记人工校准制品；过期协议拒绝新校准。需要 manage:eval-judge。
// @Tags eval-judge
// @ID createAnswerJudgeCalibration
// @Accept json
// @Produce json
// @Param body body answerJudgeCalibrationRequest true "校准制品"
// @Success 200 {object} AnswerJudgeCalibrationEnvelope
// @Failure 400 {object} docs.Envelope "400 参数缺失"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:eval-judge 权限"
// @Failure 404 {object} docs.Envelope "404 协议不存在"
// @Failure 409 {object} docs.Envelope "41195 协议非 active 或已过期"
// @Security BearerAuth
// @Router /api/v1/eval-judge/calibrations [post]
func contractCreateAnswerJudgeCalibration() {}

// contractGetEvalJudgePolicy documents GET /api/v1/eval-judge/policy.
//
// @Summary 读取租户判分与检索回归策略
// @Description 返回检索回归模式（advisory/enforce）、advisory 显式接受要求与回答判分校准配置。需要 read:eval-judge。
// @Tags eval-judge
// @ID getEvalJudgePolicy
// @Produce json
// @Success 200 {object} TenantEvalJudgePolicyEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:eval-judge 权限"
// @Security BearerAuth
// @Router /api/v1/eval-judge/policy [get]
func contractGetEvalJudgePolicy() {}

// contractUpdateEvalJudgePolicy documents PUT /api/v1/eval-judge/policy.
//
// @Summary 更新租户判分与检索回归策略
// @Description 更新检索回归模式与回答判分策略；启用阻断时必须同时提供未过期校准制品与明确阈值，否则拒绝。需要 manage:eval-judge。
// @Tags eval-judge
// @ID updateEvalJudgePolicy
// @Accept json
// @Produce json
// @Param body body tenantEvalJudgePolicyRequest true "策略配置"
// @Success 200 {object} TenantEvalJudgePolicyEnvelope
// @Failure 400 {object} docs.Envelope "400 模式非法或缺少阈值"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:eval-judge 权限"
// @Failure 409 {object} docs.Envelope "41195 校准或协议失效"
// @Security BearerAuth
// @Router /api/v1/eval-judge/policy [put]
func contractUpdateEvalJudgePolicy() {}

// contractConfirmEvalCase documents POST /api/v1/eval-cases/{id}/confirm.
//
// @Summary 人工确认评估用例
// @Description 人工补全期望答案/关键词/期望引用并确认用例；确认前用例不可参与验证运行，系统不自动用原回答填充。需要 manage:eval-set。
// @Tags eval-set
// @ID confirmEvalCase
// @Accept json
// @Produce json
// @Param id path string true "评估用例 ID"
// @Param body body service.ConfirmEvalCaseInput true "确认内容"
// @Success 200 {object} EvalCaseEnvelope
// @Failure 400 {object} docs.Envelope "400 缺少期望答案/关键词/引用"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:eval-set 权限"
// @Failure 404 {object} docs.Envelope "404 用例不存在"
// @Security BearerAuth
// @Router /api/v1/eval-cases/{id}/confirm [post]
func contractConfirmEvalCase() {}

// contractRunQualitySamples documents POST /api/v1/knowledge-ops/samples/run.
//
// @Summary 立即执行质量抽检
// @Description 对上一个已结束的 UTC ISO 周执行确定性抽样；同一 request_id 永不重复抽样，不足配额不造数据。需要 manage:knowledge-ops。
// @Tags knowledge-ops
// @ID runQualitySamples
// @Accept json
// @Produce json
// @Param body body runQualitySamplesPayload false "可选空对象"
// @Success 200 {object} RunQualitySamplesEnvelope
// @Failure 400 {object} docs.Envelope "40000 缺少租户"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-ops 权限"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/samples/run [post]
func contractRunQualitySamples() {}

// contractListQualitySampleBatches documents GET /api/v1/knowledge-ops/samples/batches.
//
// @Summary 列出质量抽检批次
// @Description 按周返回抽检批次及抽样进度。需要 read:knowledge-ops。
// @Tags knowledge-ops
// @ID listQualitySampleBatches
// @Produce json
// @Param page query int false "页码"
// @Param page_size query int false "每页条数"
// @Success 200 {object} QualitySampleBatchListEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-ops 权限"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/samples/batches [get]
func contractListQualitySampleBatches() {}

// contractListQualitySampleItems documents GET /api/v1/knowledge-ops/samples/batches/{batchId}/items.
//
// @Summary 列出抽检条目
// @Description 返回批次内抽样条目及复核状态，可按 review_status 过滤。需要 read:knowledge-ops。
// @Tags knowledge-ops
// @ID listQualitySampleItems
// @Produce json
// @Param batchId path string true "批次 ID"
// @Param review_status query string false "复核状态"
// @Param page query int false "页码"
// @Param page_size query int false "每页条数"
// @Success 200 {object} QualitySampleItemListEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-ops 权限"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/samples/batches/{batchId}/items [get]
func contractListQualitySampleItems() {}

// contractReviewQualitySampleItem documents POST /api/v1/knowledge-ops/samples/items/{itemId}/review.
//
// @Summary 人工复核抽检条目
// @Description 将条目复核为 passed 或 issue；issue 必须给出 knowledge/retrieval/generation 归因。需要 manage:knowledge-ops。
// @Tags knowledge-ops
// @ID reviewQualitySampleItem
// @Accept json
// @Produce json
// @Param itemId path string true "条目 ID"
// @Param body body reviewQualitySamplePayload true "复核结果"
// @Success 200 {object} QualitySampleItemEnvelope
// @Failure 400 {object} docs.Envelope "40090 复核状态或归因非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-ops 权限"
// @Failure 404 {object} docs.Envelope "404 条目不存在"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/samples/items/{itemId}/review [post]
func contractReviewQualitySampleItem() {}

// contractAssignQualitySampleItem documents POST /api/v1/knowledge-ops/samples/items/{itemId}/assign.
//
// @Summary 指派抽检条目
// @Description 将条目指派给指定复核人并发送站内通知。需要 manage:knowledge-ops。
// @Tags knowledge-ops
// @ID assignQualitySampleItem
// @Accept json
// @Produce json
// @Param itemId path string true "条目 ID"
// @Param body body assignQualitySamplePayload true "指派人"
// @Success 200 {object} QualitySampleItemEnvelope
// @Failure 400 {object} docs.Envelope "40090 指派载荷非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-ops 权限"
// @Failure 404 {object} docs.Envelope "404 条目不存在"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/samples/items/{itemId}/assign [post]
func contractAssignQualitySampleItem() {}

// contractConvertQualitySampleToEvalCase documents POST /api/v1/knowledge-ops/samples/items/{itemId}/convert.
//
// @Summary 抽检条目转为评估用例
// @Description 将复核为 issue 的条目脱敏后生成 draft 评估用例并建立回链；需要 manage:knowledge-ops 与 manage:eval-set。
// @Tags knowledge-ops
// @ID convertQualitySampleToEvalCase
// @Accept json
// @Produce json
// @Param itemId path string true "条目 ID"
// @Param body body convertQualitySamplePayload true "目标评估集"
// @Success 200 {object} EvalCaseEnvelope
// @Failure 400 {object} docs.Envelope "40090 eval_set_id 缺失"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 缺少 manage:knowledge-ops 或 manage:eval-set 权限"
// @Failure 404 {object} docs.Envelope "404 条目或评估集不存在"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/samples/items/{itemId}/convert [post]
func contractConvertQualitySampleToEvalCase() {}

// contractListWeeklyQualityReports documents GET /api/v1/knowledge-ops/weekly-reports.
//
// @Summary 列出每周质量简报
// @Description 按周返回已生成的周报及内容。需要 read:knowledge-ops。
// @Tags knowledge-ops
// @ID listWeeklyQualityReports
// @Produce json
// @Param page query int false "页码"
// @Param page_size query int false "每页条数"
// @Success 200 {object} WeeklyQualityReportListEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-ops 权限"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/weekly-reports [get]
func contractListWeeklyQualityReports() {}

// contractGenerateWeeklyQualityReport documents POST /api/v1/knowledge-ops/weekly-reports/generate.
//
// @Summary 手动生成或刷新每周质量简报
// @Description 生成或覆盖刷新上一个已结束 ISO 周的质量周报，不重发通知。需要 manage:knowledge-ops。
// @Tags knowledge-ops
// @ID generateWeeklyQualityReport
// @Accept json
// @Produce json
// @Param body body generateWeeklyQualityReportPayload false "可选空对象"
// @Success 200 {object} GenerateWeeklyQualityReportEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-ops 权限"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/weekly-reports/generate [post]
func contractGenerateWeeklyQualityReport() {}

// contractGetWeeklyQualityReport documents GET /api/v1/knowledge-ops/weekly-reports/{reportId}.
//
// @Summary 读取每周质量简报
// @Description 返回指定周报内容，含未测量项及原因。需要 read:knowledge-ops。
// @Tags knowledge-ops
// @ID getWeeklyQualityReport
// @Produce json
// @Param reportId path string true "周报 ID"
// @Success 200 {object} WeeklyQualityReportEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-ops 权限"
// @Failure 404 {object} docs.Envelope "404 周报不存在"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/weekly-reports/{reportId} [get]
func contractGetWeeklyQualityReport() {}

// contractRequestAnswerJudge documents POST /api/v1/eval-judge/runs.
//
// @Summary 请求执行回答语义判分
// @Description 为已完成的评估运行创建回答判分任务；同一运行、协议与校准组合只执行一次。需要 manage:eval-judge。
// @Tags eval-judge
// @ID requestAnswerJudge
// @Accept json
// @Produce json
// @Param body body requestAnswerJudgePayload true "判分请求"
// @Success 200 {object} AnswerJudgeRunEnvelope
// @Failure 400 {object} docs.Envelope "40090 请求载荷非法或缺少评估运行"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:eval-judge 权限"
// @Failure 404 {object} docs.Envelope "404 评估运行不存在"
// @Security BearerAuth
// @Router /api/v1/eval-judge/runs [post]
func contractRequestAnswerJudge() {}

// contractListAnswerJudgeRuns documents GET /api/v1/eval-judge/runs.
//
// @Summary 列出回答判分运行
// @Description 返回判分运行及其结果摘要，可按 evaluation_run_id 过滤。需要 read:eval-judge。
// @Tags eval-judge
// @ID listAnswerJudgeRuns
// @Produce json
// @Param evaluation_run_id query string false "评估运行 ID"
// @Param page query int false "页码"
// @Param page_size query int false "每页条数"
// @Success 200 {object} AnswerJudgeRunListEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:eval-judge 权限"
// @Security BearerAuth
// @Router /api/v1/eval-judge/runs [get]
func contractListAnswerJudgeRuns() {}

// contractGetAnswerJudgeRun documents GET /api/v1/eval-judge/runs/{runId}.
//
// @Summary 读取回答判分运行
// @Description 返回指定判分运行的状态、计数与逐例结果。需要 read:eval-judge。
// @Tags eval-judge
// @ID getAnswerJudgeRun
// @Produce json
// @Param runId path string true "判分运行 ID"
// @Success 200 {object} AnswerJudgeRunEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:eval-judge 权限"
// @Failure 404 {object} docs.Envelope "404 判分运行不存在"
// @Security BearerAuth
// @Router /api/v1/eval-judge/runs/{runId} [get]
func contractGetAnswerJudgeRun() {}

// contractKnowledgeOpsFeedbackLocalization documents GET /api/v1/knowledge-ops/events/{id}/localization.
//
// @Summary 读取一条对话事件的反馈定位视图
// @Description 只读聚合既有证据表：回答快照的引用片段、检索决策、引用抽检结果、trace 与关联评估用例的证据绑定，并给出确定性诊断归因及逐条依据。不写任何业务表；空态与未记录项显式区分。需要 read:knowledge-ops。
// @Tags knowledge-ops
// @ID getKnowledgeOpsFeedbackLocalization
// @Produce json
// @Param id path string true "事件 ID"
// @Success 200 {object} FeedbackLocalizationEnvelope
// @Failure 400 {object} docs.Envelope "40000 事件 ID 非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-ops 权限"
// @Failure 404 {object} docs.Envelope "404 事件不存在"
// @Security BearerAuth
// @Router /api/v1/knowledge-ops/events/{id}/localization [get]
func contractKnowledgeOpsFeedbackLocalization() {}

// Swag annotation carrier payloads. These have no runtime fields; the
// documented request bodies are empty objects and are validated by the
// handlers, so the types live here with the other contract-only carriers.
type runQualitySamplesPayload struct{}
type generateWeeklyQualityReportPayload struct{}

// contractListKnowledgeTags documents GET /api/v1/knowledge-tags.
//
// @Summary 列出当前工作区的知识监管标签目录
// @Description G3：坐标签目录及每个标签在当前工作区可见数据集范围内的用量；用量计数遵循 DataScope，不另建一套标签权限。需要 read:knowledge-tag。
// @Tags knowledge-tag
// @ID listKnowledgeTags
// @Produce json
// @Param scope query string false "工作区范围：current / specific / all"
// @Param tenant_id query string false "具体工作区 ID（scope=specific 时）"
// @Success 200 {object} KnowledgeTagListEnvelope
// @Failure 400 {object} docs.Envelope "40000 跨工作区查询缺少单一工作区"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-tag 权限"
// @Security BearerAuth
// @Router /api/v1/knowledge-tags [get]
func contractListKnowledgeTags() {}

// contractCreateKnowledgeTag documents POST /api/v1/knowledge-tags.
//
// @Summary 创建知识监管标签
// @Description 在当前工作区新建租户级标签，名称在同一工作区内唯一（冲突返回 40911），颜色须为十六进制值。需要 manage:knowledge-tag。
// @Tags knowledge-tag
// @ID createKnowledgeTag
// @Accept json
// @Produce json
// @Param body body service.KnowledgeTagInput true "标签名称、描述与颜色"
// @Success 200 {object} KnowledgeTagEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求载荷非法或名称超长"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-tag 权限"
// @Failure 409 {object} docs.Envelope "40911 同工作区标签名已存在"
// @Security BearerAuth
// @Router /api/v1/knowledge-tags [post]
func contractCreateKnowledgeTag() {}

// contractUpdateKnowledgeTag documents PUT /api/v1/knowledge-tags/{id}.
//
// @Summary 更新知识监管标签
// @Description 修改标签名称、描述或颜色；名称冲突返回 40911，标签不存在返回 404。需要 manage:knowledge-tag。
// @Tags knowledge-tag
// @ID updateKnowledgeTag
// @Accept json
// @Produce json
// @Param id path string true "标签 ID"
// @Param body body service.KnowledgeTagInput true "标签名称、描述与颜色"
// @Success 200 {object} KnowledgeTagEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求载荷非法或名称超长"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-tag 权限"
// @Failure 404 {object} docs.Envelope "404 标签不存在"
// @Failure 409 {object} docs.Envelope "40911 同工作区标签名已存在"
// @Security BearerAuth
// @Router /api/v1/knowledge-tags/{id} [put]
func contractUpdateKnowledgeTag() {}

// contractDeleteKnowledgeTag documents DELETE /api/v1/knowledge-tags/{id}.
//
// @Summary 删除知识监管标签
// @Description 删除标签及其全部数据集/文档关联；标签不存在返回 404。需要 manage:knowledge-tag。
// @Tags knowledge-tag
// @ID deleteKnowledgeTag
// @Produce json
// @Param id path string true "标签 ID"
// @Success 200 {object} KnowledgeTagDeletedEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-tag 权限"
// @Failure 404 {object} docs.Envelope "404 标签不存在"
// @Security BearerAuth
// @Router /api/v1/knowledge-tags/{id} [delete]
func contractDeleteKnowledgeTag() {}

// contractListKnowledgeTagDatasets documents GET /api/v1/knowledge-tags/{id}/datasets.
//
// @Summary 列出携带指定标签的数据集
// @Description 返回当前工作区内携带该标签且对调用方 DataScope 可见的数据集摘要。需要 read:knowledge-tag 与 read:dataset。
// @Tags knowledge-tag
// @ID listKnowledgeTagDatasets
// @Produce json
// @Param id path string true "标签 ID"
// @Param scope query string false "工作区范围：current / specific / all"
// @Param tenant_id query string false "具体工作区 ID（scope=specific 时）"
// @Success 200 {object} KnowledgeTagDatasetsEnvelope
// @Failure 400 {object} docs.Envelope "40000 查询范围非单一工作区"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-tag 或 read:dataset 权限"
// @Failure 404 {object} docs.Envelope "404 标签不存在"
// @Security BearerAuth
// @Router /api/v1/knowledge-tags/{id}/datasets [get]
func contractListKnowledgeTagDatasets() {}

// contractGetDatasetTags documents GET /api/v1/datasets/{id}/tags.
//
// @Summary 读取数据集的标签
// @Description 返回数据集当前关联的标签；数据集不可见或越权时按 DataScope 拒绝。需要 read:knowledge-tag 与数据集可见。
// @Tags knowledge-tag
// @ID getDatasetTags
// @Produce json
// @Param id path string true "数据集 ID"
// @Success 200 {object} KnowledgeTagAssignmentEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-tag 权限或越出 DataScope"
// @Failure 404 {object} docs.Envelope "404 数据集不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/tags [get]
func contractGetDatasetTags() {}

// contractSetDatasetTags documents PUT /api/v1/datasets/{id}/tags.
//
// @Summary 整体替换数据集的标签集合
// @Description 用请求中的 tag_ids 全量替换数据集标签，未知标签返回 40000；需要 manage:knowledge-tag 且数据集在 DataScope 内。
// @Tags knowledge-tag
// @ID setDatasetTags
// @Accept json
// @Produce json
// @Param id path string true "数据集 ID"
// @Param body body KnowledgeTagAssignmentRequest true "标签 ID 列表（最多 50 个）"
// @Success 200 {object} KnowledgeTagAssignmentEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求载荷非法或包含未知标签"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-tag 权限或越出 DataScope"
// @Failure 404 {object} docs.Envelope "404 数据集不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/tags [put]
func contractSetDatasetTags() {}

// contractGetDocumentTags documents GET /api/v1/datasets/{id}/documents/{docId}/tags.
//
// @Summary 读取文档的标签
// @Description 返回文档当前关联的标签；文档必须在数据集内且对调用方可见。需要 read:knowledge-tag。
// @Tags knowledge-tag
// @ID getDocumentTags
// @Produce json
// @Param id path string true "数据集 ID"
// @Param docId path string true "文档 ID"
// @Success 200 {object} KnowledgeTagAssignmentEnvelope
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:knowledge-tag 权限或越出 DataScope"
// @Failure 404 {object} docs.Envelope "404 文档不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/documents/{docId}/tags [get]
func contractGetDocumentTags() {}

// contractSetDocumentTags documents PUT /api/v1/datasets/{id}/documents/{docId}/tags.
//
// @Summary 整体替换文档的标签集合
// @Description 用请求中的 tag_ids 全量替换文档标签，未知标签返回 40000；需要 manage:knowledge-tag 且文档在 DataScope 内。
// @Tags knowledge-tag
// @ID setDocumentTags
// @Accept json
// @Produce json
// @Param id path string true "数据集 ID"
// @Param docId path string true "文档 ID"
// @Param body body KnowledgeTagAssignmentRequest true "标签 ID 列表（最多 50 个）"
// @Success 200 {object} KnowledgeTagAssignmentEnvelope
// @Failure 400 {object} docs.Envelope "40000 请求载荷非法或包含未知标签"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 manage:knowledge-tag 权限或越出 DataScope"
// @Failure 404 {object} docs.Envelope "404 文档不存在或不可见"
// @Security BearerAuth
// @Router /api/v1/datasets/{id}/documents/{docId}/tags [put]
func contractSetDocumentTags() {}

// contractConversationOpsSummary documents GET /api/v1/conversation-ops/summary.
//
// @Summary 读取会话运营元数据看板
// @Description G4：只返回元数据 KPI、按日趋势与引用数据集归因，不读取或返回问题/回答正文。legacy_owner_turns 留在总数中但排除在活跃用户与按用户指标之外；结果按 DataScope 过滤。需要 read:conversation-ops。
// @Tags conversation-ops
// @ID getConversationOpsSummary
// @Produce json
// @Param date_from query string false "开始日期 YYYY-MM-DD 或 RFC3339（默认近 14 天）"
// @Param date_to query string false "结束日期 YYYY-MM-DD 或 RFC3339（默认今天）"
// @Param app_type query string false "应用类型 chat / search / agent"
// @Param app_id query string false "应用 ID"
// @Param user_id query string false "按归因到 actor 的用户过滤"
// @Param status query string false "完成状态 completed / no_answer / failed"
// @Param dataset_id query string false "按引用数据集过滤"
// @Param scope query string false "工作区范围：current / specific / all"
// @Param tenant_id query string false "具体工作区 ID（scope=specific 时）"
// @Success 200 {object} ConversationOpsDashboardEnvelope
// @Failure 400 {object} docs.Envelope "40000 日期区间或过滤参数非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:conversation-ops 权限"
// @Security BearerAuth
// @Router /api/v1/conversation-ops/summary [get]
func contractConversationOpsSummary() {}

// contractConversationOpsSessions documents GET /api/v1/conversation-ops/sessions.
//
// @Summary 分页查询会话运营元数据列表
// @Description G4：返回会话级元数据行（不含问题/回答正文），支持日期、应用、用户、状态、引用数据集及会话过滤，并按 DataScope 收窄。需要 read:conversation-ops。
// @Tags conversation-ops
// @ID listConversationOpsSessions
// @Produce json
// @Param page query int false "页码，从 1 开始"
// @Param page_size query int false "每页条数，默认 20"
// @Param date_from query string false "开始日期 YYYY-MM-DD 或 RFC3339"
// @Param date_to query string false "结束日期 YYYY-MM-DD 或 RFC3339"
// @Param app_type query string false "应用类型 chat / search / agent"
// @Param app_id query string false "应用 ID"
// @Param user_id query string false "按归因到 actor 的用户过滤"
// @Param status query string false "完成状态 completed / no_answer / failed"
// @Param dataset_id query string false "按引用数据集过滤"
// @Param session query string false "会话 ID"
// @Param scope query string false "工作区范围：current / specific / all"
// @Param tenant_id query string false "具体工作区 ID（scope=specific 时）"
// @Success 200 {object} ConversationOpsSessionListEnvelope
// @Failure 400 {object} docs.Envelope "40000 日期区间或分页参数非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:conversation-ops 权限"
// @Security BearerAuth
// @Router /api/v1/conversation-ops/sessions [get]
func contractConversationOpsSessions() {}

// contractConversationOpsExport documents GET /api/v1/conversation-ops/sessions/export.
//
// @Summary 导出会话运营元数据 CSV
// @Description G4：按当前过滤条件导出元数据会话行 CSV，不包含对话正文；单元格已做电子表格公式注入防护，并记录导出审计。需要 read:conversation-ops-export。
// @Tags conversation-ops
// @ID exportConversationOpsSessions
// @Produce text/csv
// @Param date_from query string false "开始日期 YYYY-MM-DD 或 RFC3339"
// @Param date_to query string false "结束日期 YYYY-MM-DD 或 RFC3339"
// @Param app_type query string false "应用类型 chat / search / agent"
// @Param app_id query string false "应用 ID"
// @Param user_id query string false "按归因到 actor 的用户过滤"
// @Param status query string false "完成状态 completed / no_answer / failed"
// @Param dataset_id query string false "按引用数据集过滤"
// @Param session query string false "会话 ID"
// @Param scope query string false "工作区范围：current / specific / all"
// @Param tenant_id query string false "具体工作区 ID（scope=specific 时）"
// @Success 200 {string} string "UTF-8 CSV；媒体类型即载荷：text/csv"
// @Failure 400 {object} docs.Envelope "40000 日期区间或过滤参数非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:conversation-ops-export 权限"
// @Security BearerAuth
// @Router /api/v1/conversation-ops/sessions/export [get]
func contractConversationOpsExport() {}

// contractConversationOpsSessionDetail documents GET /api/v1/conversation-ops/sessions/{sessionId}.
//
// @Summary 读取单个会话的元数据详情
// @Description G4：返回会话汇总与逐轮元数据（ID、状态、引用数、耗时、token、反馈分），不包含问题或回答正文；会话不可见或被 DataScope 排除时返回 404。需要 read:conversation-ops。
// @Tags conversation-ops
// @ID getConversationOpsSessionDetail
// @Produce json
// @Param sessionId path string true "会话 ID"
// @Param date_from query string false "开始日期 YYYY-MM-DD 或 RFC3339"
// @Param date_to query string false "结束日期 YYYY-MM-DD 或 RFC3339"
// @Param dataset_id query string false "按引用数据集过滤"
// @Param scope query string false "工作区范围：current / specific / all"
// @Param tenant_id query string false "具体工作区 ID（scope=specific 时）"
// @Success 200 {object} ConversationOpsSessionDetailEnvelope
// @Failure 400 {object} docs.Envelope "40000 会话 ID 为空或日期非法"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:conversation-ops 权限"
// @Failure 404 {object} docs.Envelope "404 会话不存在或不在可见范围"
// @Security BearerAuth
// @Router /api/v1/conversation-ops/sessions/{sessionId} [get]
func contractConversationOpsSessionDetail() {}

// contractConversationWelcome documents GET /api/v1/conversation/welcome.
//
// @Summary 读取会话中心欢迎材料与模式目录
// @Description G5：服务端按 lang（缺省回退 Accept-Language 首段）返回三种模式的目录与欢迎语；指定 kind/target_id 时按 模板 Translations → 助手 shadow 配置 → kind 默认 的优先级解析欢迎语与示例问题。空上下文只返回模式目录，不虚构欢迎语。复用 read:assistant。
// @Tags conversation
// @ID getConversationWelcome
// @Produce json
// @Param lang query string false "语言（zh / en；缺省读取 Accept-Language）"
// @Param kind query string false "应用类型 chat / search / agent"
// @Param target_id query string false "应用/助手 ID（提供时必须同时提供 kind）"
// @Success 200 {object} ConversationWelcomeEnvelope
// @Failure 400 {object} docs.Envelope "40000 kind 非法或提供 target_id 但缺少 kind"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "403 无 read:assistant 权限"
// @Security BearerAuth
// @Router /api/v1/conversation/welcome [get]
func contractConversationWelcome() {}

// contractRunKnowledgeTaskRetrievalTest documents POST /api/v1/knowledge-tasks/{id}/retrieval-test.
//
// @Summary 运行知识任务回归检索快筛
// @Description C2：为 knowledge 类任务执行轻量检索快筛，top-K 任一 chunk 的 document_id 命中目标文档即 passed，并将证据写回任务；query、dataset_id、document_ids 可覆盖来源快照推导。需要 manage:knowledge-ops。
// @Tags knowledge-ops
// @ID runKnowledgeTaskRetrievalTest
// @Accept json
// @Produce json
// @Param id path string true "知识任务 ID"
// @Param body body service.KnowledgeTaskRetrievalTestInput true "可选覆盖查询、数据集与目标文档"
// @Success 200 {object} KnowledgeTaskRetrievalTestEnvelope
// @Failure 400 {object} docs.Envelope "40097 载荷非法或缺少可用查询/目标文档"
// @Failure 401 {object} docs.Envelope "401 未认证"
// @Failure 403 {object} docs.Envelope "40305 / 41316 / 42263"
// @Failure 404 {object} docs.Envelope "404 知识任务不存在"
// @Failure 409 {object} docs.Envelope "41192 任务状态不允许快筛"
// @Failure 500 {object} docs.Envelope "50000 证据编码失败"
// @Failure 503 {object} docs.Envelope "50300 检索控制状态不可用"
// @Security BearerAuth
// @Router /api/v1/knowledge-tasks/{id}/retrieval-test [post]
func contractRunKnowledgeTaskRetrievalTest() {}
