# 备份恢复与升级回滚 SOP

> 适用版本：RAGFlow-X v0.7.7（迁移 v222 起）｜ 更新日期：2026-12-21

## 适用范围

本文适用于使用独立备份工具 `backup-restore/rgx_backup.py` 的 RAGFlow-X 私有化部署运维，覆盖四个备份域：

1. ragflow-x 数据库（PostgreSQL 生产环境；SQLite 用于本地与演练环境）；
2. RAGFlow 引擎元数据（引擎元数据目录或引擎数据库）；
3. 对象存储/上传文件（对象存储目录或挂载目录）；
4. 配置与密钥（配置目录；密钥只做校验哈希，不写入清单明文）。

工具只依赖 Python 标准库；PostgreSQL 与引擎数据库的导出/恢复会调用目标环境已安装的 `pg_dump`/`pg_restore`/`psql`（或 `mysqldump`/`mysql`）。生产演练前必须先确认这些客户端可用。

**RPO/RTO 口径**：在目标客户环境完成实测前，不得向客户承诺 RPO/RTO 数值。工具输出的 `rpo_seconds_at_backup`（备份完成时间减去数据库最近提交时间）和 `rto_seconds`（恢复耗时）只是演练读数，必须写进该环境的演练记录；本地 SQLite 演练读数不能替代生产实测。

## 一、备份

### 1. 执行备份

```bash
python backup-restore/rgx_backup.py backup \
  --output /backup/ragflow-x \
  --label prod \
  --db-url "$RGX_DATABASE_URL" \
  --engine-dir /data/ragflow/engine \
  --objects-dir /data/ragflow/objects \
  --config-dir /etc/ragflow-x
```

- SQLite 演练环境用 `--sqlite /path/to/ragflow-x.db` 替代 `--db-url`。
- 引擎元数据在数据库中时用 `--engine-db-url "$ENGINE_DB_URL"` 替代 `--engine-dir`；也可以两者同时提供。
- 备份会先在临时目录生成，完成后原子改名为 `<label>-<UTC时间戳>`；同一秒重复执行会追加序号。
- 任一关键表缺失、数据库完整性/外键检查失败、导出为空或审计链校验失败时，备份会直接失败退出，不会产出可被误认为成功的归档。

### 2. 校验清单

```bash
python backup-restore/rgx_backup.py verify --backup /backup/ragflow-x/prod-<时间戳>
```

校验内容：

- `manifest.sha256` 与 `manifest.json` 的 SHA-256；
- 每个制品的大小与 SHA-256；
- 目录类制品逐文件哈希；
- ragflow-x 关键治理/生命周期/质量表行数；
- 审计链有效性；
- 引用与检索摘要不变量；
- `manifest.json` 不包含配置密钥内容。

要求 `verify=PASS` 才能进入恢复步骤；任何失败都按备份损坏处理，重新备份并调查原因。

### 3. 保留策略

```bash
# 只列出将被清理的备份
python backup-restore/rgx_backup.py prune --directory /backup/ragflow-x --retention-days 180

# 确认异备副本后执行清理
python backup-restore/rgx_backup.py prune --directory /backup/ragflow-x --retention-days 180 --apply
```

生产最短保留 180 天，预发布最短 30 天；清理前确认异地/对象存储副本存在。

## 二、恢复

### 1. 恢复到隔离目录（默认）

```bash
python backup-restore/rgx_backup.py restore \
  --backup /backup/ragflow-x/prod-<时间戳> \
  --target /restore/ragflow-x-prod-<时间戳> \
  --sqlite /restore/ragflow-x-prod-<时间戳>/ragflow-x.sqlite3 \
  --engine-dir /restore/ragflow-x-prod-<时间戳>/engine \
  --objects-dir /restore/ragflow-x-prod-<时间戳>/objects \
  --config-dir /restore/ragflow-x-prod-<时间戳>/config
```

- 恢复前先验证归档；目标已存在时默认拒绝覆盖，只有显式加 `--force` 才会覆盖。
- PostgreSQL 恢复示例：在隔离目标端口/库执行 `--db-url`（或先把 dump 还原到隔离实例，再通过配置切换指向）。目标库已有数据时同样需要显式 `--force`。
- 引擎数据库可加 `--engine-db-url` 还原；或先用 `--engine-dump-file` 导出到文件，再由数据库管理员在隔离实例恢复。
- 恢复会生成 `restore-report.json`，记录 `rto_seconds`、`db_live_verified` 与各组件恢复结果。

### 2. 恢复后验证

恢复后必须完成以下检查并在演练记录中留读数：

1. `verify --backup <备份目录>` 仍为 `PASS`；
2. 恢复目标数据库满足关键表行数、审计链与引用/检索摘要不变量（工具已在 restore 中复核，`db_live_verified=true`）；
3. 在恢复后的数据库上运行一次干净演示租户重放：`cmd/demo-tenant` 应报告租户/用户/项目 `replayed=true`（或 `created_*=false`）、两个场景包 `replayed=true`、`confirmed_origins=0`；
4. 通过应用验证至少一条检索/引用/审计链路（演练环境可用 `scripts/release-gate/e4-backup-restore-drill.sh` 自动完成）；
5. 检查对象文件内容与恢复前哈希一致、配置密钥可被服务读取且未带入备份后的漂移文件。
6. 确认部署环境注入的密钥（如 `RGX_MASTER_KEY`、`RGX_JWT_SECRET`、Redis 凭据）仍由部署清单或密钥管理系统单独保存并可用：这些环境变量不在四域归档内，缺少它们时服务无法解密 `runtime.secrets.json`（容器部署须在恢复前核对）。

### 3. 切换与回退

- 先保留当前生产数据和配置的完整备份，再停止写入；
- 切换数据库/对象目录/配置后，按运维 Runbook 完成健康检查、登录、检索、引用与审计链校验；
- 若切换失败，停止服务并切回切换前备份与配置，禁止在失败目标上继续写入。

## 三、升级与回滚

### 1. 升级前检查

1. 运行 `GET /api/v1/readyz` 确认服务健康；
2. 完整执行一次备份并 `verify=PASS`；
3. 记录当前应用版本、`LatestMigrationVersion()` 对应迁移号、引擎版本与配置版本；
4. 核对中英文 Runbook 开头声明的目标版本与迁移号一致；
5. 运行 `bash scripts/release-gate/e4-migration-compat.sh`（SQLite 本地）或在目标环境跑 `cmd/migration-drill`，确认旧版本数据升级到当前版本只做增量变更、旧行保留、重复迁移幂等。

### 2. 新增迁移可逆性标注

本阶段迁移均为增量变更，不提供 down migration；`db.MigrateTo` 目标低于已执行版本时是 no-op。**回滚路径是恢复升级前快照，而不是执行降级 SQL**。

| 迁移 | 内容 | 可逆性 | 回滚方式 |
|---|---|---|---|
| v219 `knowledge_governance` | 知识治理默认值、资产治理来源等 | 增量加表/列，不可 down | 恢复升级前备份/快照 |
| v220 `knowledge_lifecycle` | 依赖关系、变更 case、影响项、检索控制 | 增量加表/约束，不可 down | 恢复升级前备份/快照 |
| v221 `knowledge_quality` | 回答绑定列、判分协议/校准、变更验证列 | 增量加表/列，不可 down | 恢复升级前备份/快照 |
| v222 `quality_ops_phase2` | 周期抽检批次/样本、回答判分运行、每周质量简报 | 增量加表/索引，不可 down | 恢复升级前备份/快照 |

执行任何升级前必须重新运行兼容性演练；新迁移也必须在上表补充可逆性标注和回滚方式。

### 3. 升级后验证

- 迁移结束无错误，服务启动并通过 `readyz`；
- 运行完整验收脚本与文档测试；
- 在干净演示租户走通黄金路径，确认旧数据可查询、可引用、审计链 `valid=true`；
- 检查 E2/E3 新表纳入备份清单与恢复对账。

### 4. 回滚决策

- **应用层回滚**：仅当新版本未写入旧版本不认识的数据结构时可用；否则禁止只回退镜像/二进制，必须使用快照恢复。
- **不兼容回滚**：停止服务 → 保留故障现场备份 → 恢复升级前四域快照（数据库、引擎元数据、对象、配置密钥）→ 启动旧版本 → 验证旧数据可用、审计链有效、演示租户闭环可重复。
- **迁移后回退目标版本**：`MigrateTo` 不会降低 schema 版本，必须通过快照恢复完成。
- **禁止**：直接手工删列/删表、只回退镜像不回退数据库、在未验证备份可恢复前升级。

## 四、演练记录要求

每次演练至少记录：日期、环境（主机/版本/迁移号/引擎版本）、操作人、备份目录与耗时、`schema_version`、`critical_tables`、`rpo_seconds_at_backup`、`restore_duration_seconds`、`rto_seconds`、`db_live_verified`、审计链结果、恢复后应用验证结果、失败路径（篡改检测/覆盖拒绝）结果、已知限制。演练记录归档到 `doc/develop/436-*` 或新编号记录，不得用历史残留读数替代。

本地 SQLite 演练（2026-12-20，迁移 v221）实测：`schema_version=221`，`critical_tables=23`，`backup_duration_seconds=0.078`，`rpo_seconds_at_backup=0.294`，`restore_duration_seconds=0.062`，`rto_seconds=0.062`，四域恢复、恢复后漂移不存在、应用重放、篡改检测与覆盖拒绝均通过；该读数仅代表本机 SQLite + mock 引擎演练，不是生产承诺。

## 验收标准

- `backup` 对缺失关键表、完整性/外键异常、审计链断裂、空导出快速失败；
- `verify` 能发现制品或清单篡改，且清单不含密钥明文；
- `restore` 默认隔离且拒绝覆盖已有目标，恢复后四域内容与备份一致；
- 恢复后审计链、关键表计数、引用/检索摘要与干净演示租户重放通过；
- 升级演练证明迁移增量且幂等，回滚通过快照恢复并保留旧数据可用；
- 目标环境实测 RPO/RTO 已写入演练记录后才可用于对外承诺。
