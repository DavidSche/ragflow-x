# DataScope 运行模式、受限模式与诊断 SOP

> 适用版本：RAGFlow-X v0.7.8（迁移 v234 起）｜ 更新日期：2026-12-31｜ 角色：`platform_admin` / `tenant_admin`

## 1. 目的与边界

DataScope 激活后只有两种持久运行模式：`enforcing`（默认）与 `restricted`。系统不提供“关闭 DataScope”开关；发生授权内核故障、策略版本异常或数据范围误放行风险时，必须进入 `restricted`，而不是停用校验。

- `restricted` 会在授权求值、直通资格判断和授权投影封存三处同时拒绝业务访问，诊断只读通道保持可用。
- `restricted` 不读取或展示业务正文；`GET /api/v1/data-scope/diagnostics` 只返回模式、策略版本、计数与保留期等元数据，并显式标记 `no_business_content: true`。
- 紧急例外（`emergency_exception`）是计算出的有效模式，不改变持久化的 `restricted` 状态；例外到期自动失效，无需清理任务。创建紧急例外必须通过审批请求与双人控制，不能由单人直写。
- 进入/退出模式都会在同一事务内递增 `policy_version`，旧授权投影和轮次证据随即失效。

## 2. 查看当前状态

```http
GET /api/v1/data-scope/diagnostics
Authorization: Bearer <token>
```

关注字段：

| 字段 | 含义 |
| --- | --- |
| `activated` / `pre_activation` | 租户是否已激活 DataScope；未激活为兼容窗口，不能当作 `enforcing` |
| `persisted_mode` | 持久模式：`enforcing` 或 `restricted` |
| `effective_mode` | 有效模式：可能为 `emergency_exception` 或 `pre_activation` |
| `policy_version` | 当前策略版本；任何事实/关系/模式写入都会递增 |
| `restricted` / `restricted_reason_present` | 是否处于受限模式及是否记录了原因（原因正文不返回） |
| `active_emergency_exceptions` | 当前生效的紧急例外范围与过期时间 |
| `last_audit_seq` / `last_audit_at` | 最近审计序号与时间 |

## 3. 进入受限模式（应急止血）

前提：先取得当前 `policy_version`（来自 diagnostics），准备好事件原因（≤512 字符）。

```http
PUT /api/v1/data-scope/mode
Content-Type: application/json
Authorization: Bearer <token>

{
  "mode": "restricted",
  "reason": "incident-2026-1225: 授权内核故障，暂停业务访问",
  "expected_policy_version": 17
}
```

- 成功返回新的 `mode` 与递增后的 `policy_version`。
- 若 `expected_policy_version` 已过期返回 `409 41302`；重新读取 diagnostics 后再提交，不要盲目重试。
- 进入操作幂等；重复进入不会再次递增版本。
- 进入后会记录审计事件 `data_scope.restricted_mode_entered`（来源 `data_scope.mode`），并发出 `critical` 告警 `data_scope.restricted_mode.entered`。

## 4. 退出受限模式（恢复前检查）

退出必须具备恢复前检查证据（≤1024 字符），且仍要带原因与当前策略版本：

```http
PUT /api/v1/data-scope/mode
Content-Type: application/json
Authorization: Bearer <token>

{
  "mode": "enforcing",
  "reason": "故障修复并复核通过",
  "precheck_evidence": "checklist: auth-kernel-ok; policy-version-consistent; pending-approvals-reviewed; smoke-tests-passed",
  "expected_policy_version": 18
}
```

- 缺少 `reason` 或 `precheck_evidence` 会返回 `400 40000`。
- 成功后记录 `data_scope.restricted_mode_exited` 与 `info` 告警 `data_scope.restricted_mode.exited`，并在告警字段中保留 `precheck_evidence`。
- 退出后旧投影仍不可复用；业务请求会按新版本重新求值并生成新投影。

## 5. 紧急例外

需要临时放行时，通过审批接口 `POST /api/v1/data-scope/emergency-exception-requests` 提交，对象为 `scopeType|scopeID`。要求：

- 租户范围或更小范围，必须经过审批引擎与双人控制；
- 到期时间必须晚于当前时间；
- 审批通过后触发 `data_scope.emergency_exception_created` 审计与 `critical` 告警；
- 例外不解除 `restricted` 之外的 fail-closed 规则；`restricted` 模式本身拒绝直通，必须显式退出后才能恢复业务流量。

## 6. 发布验收：预激活窗口与未激活租户清单

生产发布前使用只读清单命令检查所有活动工作区租户的 DataScope 状态：

```bash
data-scope-release-check --dsn "<读写账号的只读连接串>" \
  [--owner "<预激活窗口责任人>" --deadline "<RFC3339 截止时间>"] \
  --receipt "<输出 JSON 路径>"
```

- 命令在只读事务中运行，只读取租户与 DataScope 元数据，不读取业务正文。
- 只要存在未激活租户（`pre_activation`）、受限租户（`restricted`）或已超过截止时间的预激活窗口，命令以退出码 `1` 结束并列出清单；全部已激活且非受限时为 `0`；没有活动工作区租户时退出码为 `3`，不是通过。
- 已通过共享审批流程批准并落库的预激活窗口（审批对象 `data-scope-pre-activation`、动作 `exception`，绑定 `pre_activation|<租户 ID>`）优先于命令行参数；清单与回执记录已批准窗口的责任人、截止时间与审批 ID。该窗口不会激活租户，租户仍为 `pre_activation` 并继续阻塞发布验收。
- 没有已批准窗口的未激活租户必须同时提供 `--owner` 与 `--deadline`，否则命令拒绝执行；只有部分字段的落库窗口也会被拒绝，不会与命令行参数混用。预激活窗口超期属于阻塞项，异常延期必须按审批流程留档后再更新发布验收记录。
- `--receipt` 以独占方式写入 JSON（版本 `rgx.data_scope.releasecheck/1`），已存在的文件不会被覆盖，保证每次发布验收证据独立。

## 7. 故障排查顺序

1. 读取 diagnostics，确认 `effective_mode`、`policy_version`、`restricted`。
2. 检查最近审计事件与告警，确认是模式切换、策略事实变更还是关系降级导致拒绝。
3. 授权投影/直通拒绝统一为 `403 41312` / `41314`；缺策略状态为 `403 41301`；版本冲突为 `409 41302`。
4. 修复根因前保持 `restricted`；修复后带 `precheck_evidence` 退出并观察业务恢复。
5. 保留策略：审计 365 天、授权事实/紧急例外清理 90 天、决策记录 90 天是“最短保留/可重建窗口”；审计事件与决策解释按 append-only 长期保留，不做物理删除或归档；后台清理只删除过期 grant 事实行，不会移除审计链事件与决策解释。
