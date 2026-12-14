# RAGFlow-X

> An enterprise control plane and gateway for RAGFlow in private data centers. RAGFlow stays the
> only execution and data plane — integrated strictly through its official `/api/v1` HTTP API,
> never forked, never bypassed. RAGFlow-X is the single business operations surface: knowledge
> bases, parsing, chunk governance, retrieval tuning, conversations, agents, reports, approvals and
> audit all happen in the RAGFlow-X UI, and RAGFlow's native web UI is reserved for engine-level
> administration (the service account / API key behind the engine, and the few engine adjustments
> the HTTP API does not expose).

[English](./README.md) | [简体中文](./README.zh-CN.md)

[![license](https://img.shields.io/badge/license-GPL--3.0-blue.svg)](./LICENSE)
[![version](https://img.shields.io/badge/version-v0.7.6-green.svg)](./CHANGELOG.md)
[![Discord](https://img.shields.io/badge/Discord-community-blueviolet?logo=discord&logoColor=white)](https://discord.gg/fnc8Ds9nj)
![backend](https://img.shields.io/badge/backend-Go%20%2B%20Gin-informational.svg)
![frontend](https://img.shields.io/badge/frontend-React%20%2B%20shadcn--admin--kit-blueviolet.svg)

RAGFlow-X is built for private data centers and real production environments. "No fork" is a
data-plane architecture decision, not a scope statement: RAGFlow remains the sole execution plane
(parsing, chunking, retrieval, model inference, workflow execution), reached exclusively through its
official HTTP API. At the business layer the opposite applies — RAGFlow-X is the single pane of
glass. Business users, knowledge operators and administrators do their daily work in one UI, and on
top of that surface RAGFlow-X adds multi-tenant governance, RBAC/ABAC, an OpenAI-compatible gateway,
audit compliance, approvals, metering and quota, observability, alerting, full-lifecycle knowledge
operations, scenario templates, reports, and a unified conversation experience.

## Capabilities

### Knowledge Q&A

- **One conversation centre, four assistants.** Chat, Search, Agent and Report share one workbench —
  tab-driven and URL-driven (`?kind=chat|search|agent|report`), with slash commands, a cross-session
  index, a citation viewer, and a routing-decision card that explains which assistant was chosen.
- **Citations you can point at.** Every citation carries `ref_index` and pid-level positions, and the
  conversation centre rehydrates citations from the completion-time snapshot, so in-document
  positioning survives engines that no longer echo `references` on read-back.
- **Answerability, recorded not rewritten.** Each turn stores a structured claim (answerable /
  confidence / source / abstain reason) beside the engine's own answer. The engine's text is
  annotated, never edited.
- **Search-app binding foolproofing.** `dataset_ids` resolve across `link_id` / `link_name` /
  `engine_id` with tenant-ownership checks, near-miss library suggestions instead of raw engine
  errors, and contract-as-documentation codes (`40092` / `40093` / `40095`).
- **Q&A quality board.** Query volume, empty-result rate, answers-without-citation rate and
  follow-up rate, each derived server-side from counts and printed as `n/m`; it is labelled a proxy,
  because "fewer follow-ups" can also mean "users gave up".
- **Sampled citation audit.** Chat turns with citations are re-read weekly (default 50 turns/week,
  8 citations each) and re-checked against the original text, mechanically first and semantically
  only when a model budget is configured. `skipped` is never counted as `passed`.

### Knowledge processing — ingest, parse, publish

- **Six source types, one incremental ledger.** `local_folder`, `s3` (including MinIO), `webdav`,
  `mysql`, `postgresql`, `rest_json`. Manual and scheduled sync never stack (`409` / `40336`); the
  cursor and the change event commit in one transaction, so a crash cannot silently skip a change;
  five failed attempts land in a dead-letter queue that an operator requeues with a written reason
  (`46002`), and workspace-level view answers "which dataset is waiting for a human".
- **Guarded bulk operations.** Deletions above 20 % of a source or 100 objects require an explicit
  force (`409` / `41173`); objects are capped at 25 MiB; a dataset may hold at most 100 tables
  (`40344`).
- **Document lifecycle.** Logical document → document version (6 states, 9-segment stage machine) →
  publication queue → version diff. Document-level governance projects classification, authority and
  permissions onto every version.
- **Knowledge compilation.** Profile → readiness → run → dispatch → artifact binding → compiled-first
  retrieval, with an improvement gate and per-run recovery. On engine `≥ 1.0.0` only `wiki` artifacts
  are reachable, so any other kind is rejected at the trigger (`422` / `42261`) instead of producing
  something that can never be listed.
- **Scenario templates.** Nine built-ins, each a v3 pack that can declare several application forms
  (chat / search / agent) and carries an editable canvas for the agent form. Four-step wizard,
  a per-dataset capability check answering `satisfied / repairable / probe_limited / blocked`, and a
  report entry that deep-links into the report workspace with the dataset preselected.
- **Reports.** Five-stage workspace (templates → configure → confirm outline → running → published)
  over SSE, with an assertion panel, five export formats (`markdown` / `docx` / `pdf` / `html` /
  `xlsx`), and a report centre for revisions, readers, schedules, sharing, retention and budget
  top-ups.

### Knowledge governance

- **RBAC + ABAC.** 6 built-in roles, 63 resources, 18 actions, 458 grants; custom roles inherit
  through `parent_id`; "write implies read" is enforced at evaluation; protected routes that are not
  registered in the rule table are denied by default.
- **Audit chain.** 27-column audit rows with a sha256 hash chain, external anchors, and
  verify/repair/CSV-export endpoints; exports are sanitised against spreadsheet formula injection.
- **Approvals.** 16 object types × 17 actions, with cross-tenant writes requiring the approval
  capability. Approval is opt-in on two levels: the platform switch `RGX_APPROVAL_ENABLED` is off by
  default (with it off the approval menu does not appear at all), and a tenant policy must be enabled
  and match. With no policy configured a submission is accepted as-is, which is why the platform
  states it this way instead of claiming a universal gate; the policy page says so above its table
  and offers a ready-to-save recommended policy.
- **Gates and freshness.** 12 document-level publication gates and 11 release/compilation gates.
  Freshness is three independent dimensions — sync health, publication freshness, content validity —
  each answering one of six states, with no merged score: "the connector is dead" and "the document
  is stale" need opposite fixes. Missing data answers `unknown`, and latency is `null` rather than
  `0` when either end is unobserved.
- **Retention.** Audit retention is configurable; connector run records are kept 90 days; deletion
  tombstones are observed for 7 days before purge.

### Platform

- **Enterprise gateway.** Three routes (`/v1/chat/completions`, `/v1/search-apps/:id/completions`,
  `/v1/agents/:id/completions`) behind API-key auth, RBAC, IP allow-listing, idempotency ledger,
  atomic quota reservation, metering, audit and 27 classified error codes, with `429` handling and an
  `X-RGX-Degraded` header when a governed path degrades. Rate limiting is a sliding window (in-memory
  or Redis ZSET) per API key, default 120/min.
- **Observability.** Structured JSON logs with `request_id`, `ragflow_x_*` Prometheus metrics, 50
  alerting rules, `/metrics` behind token/CIDR guards, and a `/readyz` that answers `503` when a
  dependency is unhealthy.
- **UI.** Six built-in themes plus "follow system", Chinese and English with an equivalence test over
  the key trees, a 768 px mobile breakpoint with drawer navigation and 44 px touch targets, and a PWA
  shell that opens offline while `/api/` and `/v1/` stay out of the service worker.
- **Deployment.** One process: gateway, control plane, augmentation services and an in-process
  worker. Multiple replicas are supported in shape but require the rate limiter, idempotency ledger
  and worker leases to be satisfied first — no Helm chart is shipped.

## By the numbers

Each figure is computable from the tree, and the two API surfaces are deliberately kept apart:

| Measure | Value | Where it lives |
|---|---|---|
| Product REST surface | **489 paths / 671 operations** | `internal/docs/swagger.json` |
| Upstream engine endpoints registered | **100** (58 documented + 42 internal) | `internal/provider/ragflow/endpoint_registry.go` |
| Upstream engine client methods | **114** | `internal/provider/ragflow/ragflow.go` |
| Built-in roles / resources / actions / grants | **6 / 63 / 18 / 458** | `internal/db/migrate.go` `BuiltinPermissionMatrix()` |
| Built-in scenario templates | **9** | `internal/service/scenario_template_seed.go` |
| Connector source types | **6** | `internal/provider/connector/interface.go` |
| Gateway routes / classified error codes | **3 / 27** | `internal/router/router.go`, `internal/gateway/contract/contract.go` |
| Document gates / release-compilation gates | **12 / 11** | `internal/model/document_gate.go`, `internal/model/release_governance.go` |
| UI themes / languages | **6 + system / 2** | `web/src/index.css`, `web/src/i18n/{zh,en}.ts` |
| Schema migrations | **v211** | `internal/db/migrate.go` `LatestMigrationVersion()` |
| Pinned engine baseline | **RAGFlow v1.1.0** | `internal/provider/ragflow/version.go` |

## What's new in v0.7.x

Full list in [CHANGELOG.md](./CHANGELOG.md); the lines that change how the product is used:

- **Evidence that can name its denominator (v0.7.0).** Report assurance went from one support ratio
  to four rates over a decidable denominator (supported / partial / unsupported / undecidable), each
  printed as `n/m`, with append-only claim evaluation rows. A model call that fails is recorded as a
  degraded run, never as "unsupported".
- **Four ledgers reconciled daily (v0.7.0).** Idempotency, metering, cost and quota are cross-checked
  for the last completed UTC day into seven specific divergence kinds; `findings == 0` with
  `checked == 0` is not a healthy day.
- **API keys rotate without downtime (v0.7.0).** `POST /api/v1/api-keys/:id/rotate` writes the
  successor pointer, expiry and constraints in one statement; rotation is itself an approval action.
- **Change events got a consumer (v0.7.0).** A worker with leases and a fence on `claimed_at`
  publishes queued change events; dead letters are a state that waits for a person, not a tombstone.
- **Release gating became a file fact (v0.7.0).** `scripts/release-gate.sh` runs static / build /
  live tiers, and the pre-push hook refuses a `v*` tag whose report does not match the commit, the
  version, the 72 h window and `built == served`.
- **Mobile and gateway fixes (v0.7.3).** List pages are cards instead of a table you drag sideways,
  the conversation sidebar is a drawer, a rejected request no longer spends quota or replays as an
  answer, and the centre says up front when an application form cannot be executed.
- **Offline shell and honest paging (v0.7.4).** The conversation centre keeps its cursor so "load
  more" exists at all, the service worker precaches only the build shell (bypassing `Vary` on hashed
  assets), and tags now record which gate run they belong to.

## Engine compatibility

| RAGFlow engine | Status | Notes |
|---|---|---|
| `0.27.x` | Degraded band | Legacy baseline; `page_index` compilation artifacts supported |
| `1.0.0` | **Verified** (2026-11-10) | Pins and live drills re-run; only `wiki` compilation artifacts are reachable |
| `1.1.0` | **Verified** (2026-12-13) | Band re-pinned: 100 endpoints and 9 capability bands re-read, `--full` with every `RGX_ALLOW_*` fixture green. Compiled kinds outside the OSS vocabulary (`timeline` is EE-only) are now refused before a run exists |
| `> 1.1.0` | `verification_required` | Fail-closed: release creation and capability use require a fresh live contract drill before re-pinning |
| unparseable / unreachable | `blocked` | Fail-closed on release creation; runtime degrades to the last verified band |

A drill on a `1.1.0` engine (2026-12-12) exercised agent canvases, datasets and retrieval end to end,
and also showed why the band is not pinned on a smoke test: canvases created through the API are
registered with a different `canvas_type` than the engine's own agents, so agent listing behaves
differently across 1.0.x and 1.1.x builds. The pin itself was raised on 2026-12-13, after the full
drill suite ran green on `1.1.0`.

Re-verification: `./scripts/upstream-verify.sh --full` (provider-seam contract tests plus the serial
`service` E2E suite, opt-in through `RGX_ALLOW_*` flags), then archive the evidence. The
operator-facing upgrade checklist — including the five verified upstream behaviours (dataset
`embedding_model`, the moved chat endpoint, wiki-only artifacts, `compilation_template_group` rows,
`pipeline_version_id` binding) — lives in the
[operations runbook](./doc/user/en/operations-runbook-and-failure-drill-sop.md).

### Known upstream issues on v1.1.0

Defects and unannounced contract changes that are **still open upstream** on the verified `1.1.0`
band, as observed during verification. Nothing here is silently degraded: each row is either absorbed
by an explicit platform behaviour or rejected fail-closed. The machine-readable, per-capability view
is served at runtime by `GET /api/v1/system/capabilities` (`version_issues` +
`version_issues_summary`).

| Upstream issue | Effect without a workaround | RAGFlow-X handling |
|---|---|---|
| Structured compilation artifacts have no read surface: `GET /datasets/{id}/artifacts` serves only `type_kwd=wiki_page`, and retrieval returns only `compile_kwd=wiki`, although the Compiler still writes `page_index` / `timeline` / `knowledge_graph` rows | Runs succeed but their products can never be listed, bound, or cited | Declarative `engine version → artifact kind` map; non-`wiki` kinds are rejected at trigger time (`422` / `42261`, "use kind `wiki` instead") |
| `POST /auth/login` in the shipped web bundle sends `RSA(base64(password))` while the backend decrypts `RSA(plaintext)` → **code `109` for every browser login** | Engine-admin browser login is unusable | RAGFlow-X never proxies that page: operators authenticate against RAGFlow-X, and engine access uses API keys |
| Dataset creation requires an explicit `embedding_model`; without it the engine resolves the literal `"0"` and parsing fails with `500 model configuration unavailable` | First parse of a new dataset fails | The platform resolves the tenant's default embedding model (`ListDefaultModels` → `ListModels`, 5-minute TTL) and always sends it |
| `GET /agents` mixes `type=compilation_template_group` rows into `data.canvas` **and counts them in `total`** | Shadow sync imports template groups as runnable agents; `GET /agents/{id}/versions` on them returns `103 permission to access the agent` | `ListAgents` filters by `type`, keeps rows with no `type` (older engines), and decrements `total` by the filtered count |
| Re-binding a document to a different canvas fails with `102 pipeline version does not exist / does not belong to canvas X` unless that canvas' published version is named | Pipeline-dataset re-binding and parse-only drills break | `pipeline_version_id` is published (`POST /agents/{id}/publish`) and sent with the binding; older engines ignore the field |
| [`#21095`](https://github.com/infiniflow/ragflow/issues/21095) — the retrieval `_source` projection drops `source_doc_ids` (community fix PR [#21106](https://github.com/infiniflow/ragflow/pull/21106) still unreviewed) | Citation → chunk mapping is lost on read-back | `ref_index` / `positions` are persisted with the answer and citations are rehydrated from the completion-time snapshot |
| [`#21097`](https://github.com/infiniflow/ragflow/issues/21097) — `ResponseHeaderTimeout` (20 min) and the stream timeout (60 s) are hardcoded; merged on `main` via [#21434](https://github.com/infiniflow/ragflow/pull/21434) but **not yet in any release tag** | Long compilations and slow LLMs hit upstream timeouts with no knob | Long-running work is driven by the RAGFlow-X scheduler with explicit deadlines and per-run recovery |
| Graph retrieval, the Memory `team-me` permission model, and the agent `sandbox`/`skills` surface differ from the documented form across 1.0.x builds | Behaviour can drift between patch releases | Tracked as `untested` in the version-issue registry: exercised only in dry runs, never promoted to a release gate on an unverified band |

## Quick start

### Run a release archive (recommended, UI included)

Every release binary embeds the frontend build, so API and UI come out of one file:

```bash
# unpack ragflow-x-<version>-<os>-<arch>.tar.gz / .zip, then
./start.sh --sqlite --daemon    # try it on SQLite, prints the URL once it listens
./start.sh                      # foreground, using config/config.yaml if present
./start.sh stop                 # stop the background process ("status" to inspect)
```

On Windows the archive carries the same launcher for PowerShell / cmd:

```
start.cmd --sqlite -Daemon      :: or start.ps1 -Sqlite -Daemon
start.cmd                       :: double-click friendly: foreground run
start.cmd stop                  :: stop the background process
```

The launcher is a thin wrapper, not a second configuration system: it creates `logs/` (and `data/`
for `--sqlite`), refuses to start when the port is already answering, waits until the port really
opens before printing `http://localhost:9191/`, and says out loud when no config file exists — which
is exactly the case where the server boots the first-run setup wizard. It also pins the log file next
to the launcher (`logs/ragflow-x-YYYYMMDD.log`), so a foreground run shows what it is doing and the
same records survive the terminal.

The `--sqlite` trial still needs a RAGFlow engine: the wizard asks for its `base_url` + `api_key`
(the only thing that cannot be made up locally), then creates the first administrator and swaps the
full router in place — no restart, no file to edit.

Without the launcher (one binary, one config file):

```bash
cp config/config.example.yaml config/config.yaml   # Windows: copy
./ragflow-x                 # Windows: ragflow-x.exe
```

Open `http://localhost:9191/`. The server reads `config/config.yaml` (or `config.yaml`) from the
working directory without any flag, and `-config <path>` points it somewhere else. If the database in
your config is not reachable yet, the server boots the first-run setup wizard instead of failing: the
same URL serves the UI, the wizard posts to `/api/v1/system/setup/{preflight,apply}`, and the router
is swapped in place once it succeeds. The API alone stays at `/api/v1/...` (`GET /api/v1/health`),
and `/metrics` never falls back to the UI.

### Local development

```bash
make start-local
cd web && npm install && npm run dev
make status    # inspect services
make stop      # stop services
```

The local profile uses SQLite and a mock RAGFlow client.

### Connect a real RAGFlow instance

1. Copy `config/config.example.yaml` to `config/config.yaml`.
2. Configure `ragflow.base_url`, `api_key`, PostgreSQL and Redis. Inject secrets through `RGX_*`
   environment variables.
3. Start with `make start`.

### Docker (optional: build the image yourself)

Release archives remain the supported install path. The `docker/` directory builds a working image
and a Compose stack from source:

```bash
cd docker
cp .env.example .env
docker compose up -d --build
```

The image and the archive are two different launch contracts, on purpose: in a container the binary
stays PID 1 (signals), so the image ships a small `docker-entrypoint.sh` instead of the archive
launcher — it uses `/app/config/config.yaml` when you mount one and otherwise starts on the built-in
defaults, which serves the first-run setup wizard and says so in the log. `/api/v1/healthz` and
`/api/v1/readyz` answer during the wizard too, so the container's `HEALTHCHECK` reports `healthy`
while it waits for the operator. `bash docker/verify-image.sh` builds the image and asserts that
contract from a shell.

The release workflow pushes a multi-arch (`amd64`/`arm64`) image to `ghcr.io/<owner>/<repo>` by
default once the artifacts are already published — a refused push never blocks a release, and the
release notes only advertise `docker pull` when the push actually succeeded. Set the repository
variable `PUSH_IMAGE=false` to skip the push entirely. If `proxy.golang.org` is unreachable, build
with `GOPROXY=https://goproxy.cn,direct` (in `docker/.env` or as a build arg).

## User documentation

| Document | Purpose |
|---|---|
| [User guide](./doc/user/en/user-guide.md) | Daily workflows for administrators and business users |
| [Built-in permission matrix](./doc/user/en/permission-matrix.md) | Built-in roles, resources, actions, and boundaries |
| [Operations runbook](./doc/user/en/operations-runbook-and-failure-drill-sop.md) | Initialization, upgrade, rollback, degradation, sync, and quota operations |
| [Audit-chain backup and repair SOP](./doc/user/en/audit-chain-backup-and-repair-sop.md) | Verification, backup, repair, and evidence archiving |
| [API reference](./doc/specification/api/api-reference.md) | Every HTTP route the binary serves (also as a single-file [HTML page](./doc/specification/api/api-reference.html)), rendered from the same spec bytes the server serves and gated by `s28.api-doc`. No network or container needed: `Docs.Enabled` is off by default |

Chinese is the primary documentation language: start from the
[user documentation index](./doc/user/README.md), which also covers the
scenario-template best practices, the agent practice kit, the Word/PDF manuals
(report, integration, agent, role-permission and knowledge-update guides), and
the trial-run labs.

## Product video

![RAGFlow-X product overview](https://github.com/user-attachments/assets/a5a7dad3-fd23-4a08-ac64-0abf563a6ad2)

## Development checks

```bash
make build
make test
make vet
cd web && npm run typecheck && npm test
```

## Contributing

Before opening a pull request, read [`CONTRIBUTING.md`](./CONTRIBUTING.md). Standard flow:

1. Fork and clone the repository:
   ```bash
   git clone git@github.com:DavidSche/ragflow-x.git
   ```
2. Create a feature branch: `git checkout -b feat/my-feature`.
3. Run local quality gates: `make check` and `cd web && npm test`.
4. Submit a pull request using the repository PR template.

## Community

- Discord: [join the community](https://discord.gg/fnc8Ds9nj)
- Issues: [GitHub Issues](https://github.com/DavidSche/ragflow-x/issues)
- Security: follow [`SECURITY.md`](./SECURITY.md); do not report vulnerabilities publicly.

## License

This project is licensed under GPL-3.0. Distributing binaries, modified source, or derivative works
requires distributing the corresponding source under the same license.

RAGFlow remains an independent project and is integrated only through its official HTTP API. Follow
the upstream license terms when deploying a complete solution.
