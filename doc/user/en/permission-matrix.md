# Built-In Roles and Permission Matrix

> Version: v1.21 | Updated: 2026-12-24

The authoritative source is `BuiltinPermissionMatrix()` in
`internal/db/migrate.go`. The service reconciles built-in permissions from this
matrix at startup. Built-in roles do not use wildcard grants.

## Terminology

- Product semantics use **workspace**; database and API compatibility layers
  retain the technical identifier `tenant` / `tenant_id`.
- Platform is the control-plane tenant and does not own business resources.
- Permissions are granted as **resource × action**.
- Implication: `manage`/`execute`/`append`/`test`/`session:create`/`delete:own` **imply `read` on the same
  resource** at authorization time, for built-in and custom roles alike; `deny` rules are literal
  (`deny execute` does not remove read).
- Delegation: a custom role may only be granted permissions the grantor already holds (otherwise
  403/40302). The catalog is the union of the built-in matrix and contains platform-only actions, so
  "in catalog" does not mean "delegable".
- Common actions: `read`, `manage`, `execute`, `append`, `delete:own`,
  `session:create`, and `test`.
- `chat` owns `session:create` (doc/304 §4 E155): starting a thread is a
  separate grant from `manage`, so a talk-only role no longer needs the
  right to rename, reconfigure or delete assistants. Deployments that
  granted `chat:manage` solely to enable conversations should switch to
  `chat:session:create`.
- Governance actions include `governance.read`, `governance.manage`,
  `governance.read_sensitive`, `tenant.resource.*`, `tenant.connection.*`,
  `tenant.audit.read`, and `tenant.usage.read`.

## Additional governance and knowledge resources

In addition to the shared resources (`dataset`, `document`, `assistant`, `chat`,
`search-app`, `agent`, `memory`, …), the matrix exposes governance, memory and
compilation sub-resources:

- `document-governance` (document governance: ownership projection, attribution,
  approval and recovery runs; `execute` granted to platform/workspace admins),
  `compilation` (knowledge compilation runs), `knowledge-profile` (knowledge
  profile), `context-decision` (context-decision read, granted to all business
  roles), `query-template` (platform/workspace admins), and `user-clearance`
  (sensitive-content minimal authorization; `read` includes team admins).
- `release-governance` also carries `execute` (evaluation runs and case-version
  triggers) for platform/workspace admins, operators and team admins.
- `report` is the report-answer resource from the conversation center
  (doc/288 §7.6): `read` lists and opens the caller's own reports (the server
  narrows to `owner_user_id`, so a same-workspace colleague's report is
  `404`/`44109` rather than a hint that it exists), `execute` starts one run (an
  asynchronous, token-billed job; a `blocked` capability check answers `44102`),
  `delete:own` deletes one's own report and opens the 7-day recovery window, and
  `manage` is the admin-side reservation from §11.4. `report-template` is
  read-only in P0-A — the catalog holds platform baselines and workspace forks,
  and cloning (`manage`) belongs to P0-B, so only admins hold `manage`.
- `connector` (data-source connector bindings and sync runs): `read` and
  `manage` for platform admins, workspace admins and operators; `business_user`
  and `team_admin` hold `read` (the source bindings behind a dataset); `viewer`
  holds neither, and only `manage` may create, preview, sync or rotate
  connector credentials (doc/225).
- The memory subsystem is split into `memory`, `memory-content`,
  `memory-forget`, `memory-operation`, `memory-policy` and `memory-write`;
  `business_user` can read/write/forget memory content related to themselves but
  cannot manage memory policies. `memory-write` and `memory-forget` are
  action-only resources: they intentionally carry no `read` grant, because there
  is no enumerable "list of writes/forgets" surface (results are read through
  `memory-operation`). Team admins may forget (they are members first), but
  operators deliberately may **not**: an operator must never forget a user's
  memory on their behalf (doc/137 §10.2/§10.3 — withdrawals belong to the owner,
  and governance deletion requires `manage` plus an approval).

## Built-in roles

| Role | Scope | Primary responsibility |
|---|---|---|
| `platform_admin` | Platform | Cross-workspace governance and platform configuration |
| `tenant_admin` | Workspace | Users, roles, teams, projects, datasets, models, keys, approvals |
| `operator` | Workspace | Knowledge operations, content quality, and task handling |
| `business_user` | Workspace | Ask questions and consume approved answers |
| `viewer` | Workspace | Read-only access |
| `team_admin` | Team | `business_user` capabilities plus management of the caller's own teams and bound projects/datasets |

## Detailed permission matrix

The grid is the same matrix as the Chinese reference (`doc/user/zh-CN/permission-matrix.md`
§3), one row per resource and one column per built-in role, with the same cell abbreviations.

`R=read` view · `M=manage` administer · `E=execute` run · `A=append` add or append documents ·
`D=delete:own` delete the caller's own upload · `C=confirm:own` confirm the caller's own items ·
`S=session:create` start an assistant session · `T=test` connection check ·
`V=read-content` view full question/answer content · `-` no grant.

| resource | `platform_admin` | `tenant_admin` | `operator` | `business_user` | `viewer` | `team_admin` |
|---|---|---|---|---|---|---|
| governance-tenant | R M | - | - | - | - | - |
| tenant / workspace | R M | R | - | - | - | - |
| system | R M | - | - | - | - | - |
| role | R M | R M | - | - | - | - |
| branding | R M | R M | - | - | - | - |
| user | R M | R M | R | R | R | R |
| user-clearance | R M | R M | - | - | - | R |
| team | R M | R M | R | - | - | R M(own) |
| project | R M | R M | R | - | - | R M(own) |
| dataset | R M | R M | R | R | R | R M(own) |
| dataset-export | R | R | - | - | - | - |
| document | R A D E | R A D E | R A D E | R A D | R | R A D E(own) |
| task | R M E | R M E | R M E | - | - | - |
| compilation | R M E | R M E | R M E | - | - | R M E |
| model-provider | R M E | R M E | - | - | - | - |
| model-default | R M | R | - | - | - | - |
| enterprise-connection | R M T | R T | - | - | - | - |
| connector | R M | R M | R M | R | - | R |
| db-connection | R M T | R M T | - | - | - | - |
| model-route | R M | R M | - | - | - | - |
| api-key | R M | R M | - | - | - | - |
| usage | R | R | R | - | - | - |
| usage-export | R | R | - | - | - | - |
| audit | R M | R | - | - | - | - |
| audit-anchor | R | R | - | - | - | - |
| audit-export | R | R | - | - | - | - |
| dashboard | R | R | R | - | - | - |
| system-health | R | R | - | - | - | - |
| assistant | R M E | R M E | R E | R E | R | R E |
| knowledge-ops | R M V | R M V | R M | - | - | - |
| knowledge-tag | R M | R M | R M | R | - | R M |
| conversation-ops | R | R | R | - | - | R |
| conversation-ops-export | R | R | - | - | - | - |
| knowledge-profile | R M | R M | R M | - | - | R M |
| chat | R M E S | R M E S | R E S | R E S | R | R E S |
| search-app | R M E | R M E | R E | R E | R | R E |
| query-template | R M | R M | - | - | - | - |
| memory | R M E | R M E | R M E | R E | R | R E |
| memory-content | R M E | R M E | R E | R E | - | R M E |
| memory-forget | M E | M E | - | E | - | E |
| memory-operation | R | R | R | R | R | R |
| memory-policy | R M E | R M E | R M E | R E | R | R E |
| memory-write | E | E | E | E | - | E |
| agent | R M E S | R M E S | R M E S | R E S | R | R E S |
| ragflow-sync | R M | - | - | - | - | - |
| scenario-template | R M | R M | R | R | R | R |
| scenario-template-baseline | R M | - | - | - | - | - |
| trial-run | R E | R E | R E | R | R | R E |
| prompt-policy | R M | R M | R M | - | - | R |
| parser-policy | R M | R M | R | - | - | R |
| quality-profile | R M | R M | R | - | - | R |
| logical-document | R M E | R M E | R | R | R | R M E(own) |
| document-governance | R M E | R M E | R | - | - | R |
| tool-registry | R M E | R M E | - | - | - | - |
| source-routing-rule | R M | R M | R | - | - | - |
| context-decision | R | R | R | R | R | R |
| knowledge-strategy | R M E | R M E | R E | - | - | R M E(own) |
| evidence-snapshot | R | R | R | - | - | R |
| outbox-event | R E | R E | R | - | - | - |
| knowledge-lifecycle | R M | R M C(own) | R C(own) | - | - | R C(own) |
| freshness-policy | R M | R M | - | - | - | - |
| eval-set | R M E | R M E | R M E | - | - | R |
| eval-judge | R M | R M | - | - | - | - |
| release-governance | R M E | R M E | R E | - | - | R E |
| report | R M E D(own) | R M E D(own) | R E D(own) | R E D(own) | - | R E D(own) |
| report-template | R M | R M | R | R | - | R |
| data-scope | R M | R M | - | - | - | - |
| alert | R M | R M | R | - | - | - |
| sensitivity-routing | R M | R M | - | - | - | - |
| notification | R M | R M | R M | R M | R | R M |
| approval | R M E | R M E | R E | - | - | - |
| approval-policy | R M | R M | - | - | - | - |

`(own)` means the grant applies only when the caller owns the object (team, project, dataset,
report). It never widens a cross-workspace write: that still needs governance authorization, the
target-workspace check and the approval path.

`project` is the one row where `(own)` is a *scope*, not an ownership boundary: every resource
resolved through a project (project itself, dataset, chunk, memory) answers list, read, update and
delete from the same scope — a direct project member, a member of a team bound to the project, or
the administrator of such a team; workspace administrators keep the whole workspace. The scope used
to be chosen by role (`team_admin` only saw owned teams), which produced "listed, then 403 on open"
and "team administrator cannot see the project it just created"; it is now one predicate
(`doc/develop/414`).

Creating a project binds the creator as a member, so a new project is immediately visible in the
list and the detail page without creating a team first. Teams require an owner (`POST /teams`
defaults `owner_id` to the caller; the service rejects an ownerless team with `40051`) — an
ownerless team is invisible to every non-admin caller and still reserves its name.

A workspace brand is readable without `branding:read`: `GET /branding/public` returns the calling
workspace's name and logo when a session is present (anonymous callers keep the platform brand), so
displaying the brand and being allowed to change it stay separate permissions — `PUT /branding` is
still administrator-only.

`memory-write` and `memory-forget` are action-only resources — they intentionally carry no `read`
grant, because there is no enumerable list of writes or forgets to view (results are read through
`memory-operation`), so their cells start at `M` / `E`. Compound governance actions
(`governance.*`, `tenant.*`) collapse into the `governance-tenant` row and are described in
"Key boundaries" instead of being spelled out per cell.

## Key boundaries

- `platform_admin` permissions are explicitly enumerated. Cross-workspace
  operations also require governance authorization.
- The four fine-grained platform actions became executable in doc/248, and each
  keeps the matching `governance.*` permission as a parallel path so existing
  roles behave identically: `tenant.audit.read` reads audits and audit-chain
  anchors across workspaces, `tenant.usage.read` reads usage and usage exports
  across workspaces, `tenant.resource.manage` edits another workspace's
  settings, and `tenant.resource.delete` deletes a workspace (kept separate from
  editing so a platform operator who may change settings cannot delete). Each
  one is a narrower path to an already-existing capability, never a wider one:
  holding `tenant.audit.read` grants no usage or generic governance read.
- Workspace writes are gated in two layers: the **admin surface** (route-level
  `manage tenant`, i.e. may the caller reach the workspace admin endpoints at
  all) and the **operation** (the fine-grained action, i.e. what may they do
  there). `tenant.resource.manage` covers creating and editing a workspace,
  `tenant.resource.delete` covers deleting only, so a delegated platform
  operator gets exactly the combination they were granted. The audit surfaces
  act as one evidence capability: `tenant.audit.read` reads the audit log, the
  audit-chain anchors, and the audit export across workspaces.
- `tenant_admin` manages resources inside one workspace but cannot implicitly
  write another workspace.
- `model-default` (platform-scoped, doc/269): default models are global settings
  on the shared RAGFlow tenant, so only `platform_admin` may write them
  (`read`+`manage`); `tenant_admin` may read them (read-only panel in the UI).
  No other built-in role holds either grant.
- `operator` can run knowledge operations but cannot manage system settings,
  roles, brands, model providers, API keys, or audit.
- `business_user` can ask questions and read/export answer snapshots within
  granted scope, can browse the scenario-template catalog
  (`scenario-template:read` — the only non-403 exit from the empty conversation
  state), can write/forget memory content related to themselves, can read
  practice-run results (`trial-run:read`), but cannot create templates, cannot
  start a practice run (`trial-run:execute`), and cannot manage knowledge
  operations or infrastructure.
- Read access is monotonic across the built-in roles. Since doc/245 there is no
  escape hatch left: `viewer`'s reads are a strict subset of `business_user`'s
  reads (`TestViewerOnlyReadsAreGone`), so a read-only role can never out-read
  the role that does the work. A new resource must be readable by the working
  role first; a rationale no longer substitutes for convergence.
- `viewer` is the **read-only slice of `business_user`** (doc/245): it holds
  `read` on exactly the 14 business surfaces (assistant / chat / search-app /
  agent / dataset / document / logical-document / memory / memory-policy /
  memory-operation / context-decision / scenario-template / trial-run / user)
  and nothing else. It used to also read tenant-wide operational and governance
  ledgers — task queues, cost and dashboard aggregates, `knowledge-ops`,
  `approval`, `eval-set`, `release-governance`, plus the policy/configuration
  resources — which meant a guest could see more of the workspace than a paying
  member. That was the mirror image of the doc/242 inversion and was removed in
  migration 161.
- `team_admin` is `business_user` plus team-scoped management (doc/243): it holds
  the full member surface (`chat` / `search-app` / `agent` / `assistant` /
  `memory` read+execute, including `agent:session:create`) so a team
  administrator can enter the product and supervise its own team's assistants,
  and can browse the template catalog (`scenario-template:read`, which is how the
  product is entered) and can start practice runs on its own templates
  (`trial-run:execute`, doc/244). Practice runs are a **separate resource**
  precisely so this does not require `eval-set:execute`, which also drives
  `POST /eval-cases/:id/revalidate` (tenant-scoped evidence recompute, no team
  ABAC — doc/129 §1178,
  `TestEvalSetExecutePermissionsMatchRevalidationContract`). `manage` stays
  narrowed to owned teams, and cross-team
  writes are not automatically allowed. Team owners are auto-granted this role,
  which is why it must never be weaker than `business_user`.
- The built-in role lattice is declared in `internal/db/role_lattice.go` and
  enforced by `TestRoleSupersetRelationsHoldOnMatrix`: every ordered role pair is
  either a declared superset relation or a declared incomparability with a
  rationale, and `manage`/`execute`/`append`/`test`/`session:create` always
  implies `read` (except for the `memory-write` / `memory-forget` action-only
  resources). `trial-run` carries only `read` and `execute`: a practice run has
  no independent lifecycle to administer (`scenario-template:manage` still gates
  authoring the template it exercises), which keeps the resource from becoming a
  second way to delete run history.

## Custom-role inheritance

Each `(resource, action)` can be configured as:

| State | Meaning |
|---|---|
| `inherit` | Use the nearest explicit rule from the parent chain; deny if none matches |
| `allow` | Explicitly allow |
| `deny` | Explicitly deny; this overrides an inherited allow |

Built-in roles have no parent role. Historical wildcard permissions are removed
during startup reconciliation.

### Source-side ACL: three modes

The three-state table above is about *this product's own roles*. A source-side ACL is about what the
*source system* says, and the two never substitute for each other: a source ACL can only narrow, it
can never admit an account that is not a dataset member.

| Mode | What it means | When the ACL cannot be read |
|---|---|---|
| `inherit` | Allow per principal from the source ACL; deny wins | Denied — cannot prove it, do not serve it |
| `public` | The source declared it public and reviewable evidence was recorded | No evidence, not public |
| `restricted` | Dataset members only | The ACL is not read at all |

- `restricted` is the default: a connector that registered no ACL behaves exactly as it did before
  the upgrade (dataset members can read).
- Two backstops: a historical empty value reads as `restricted`, and an unrecognised value is treated
  as the strictest mode and denied — it never quietly degrades to "nothing is wrong".
- Several connectors in one dataset resolve to the **strictest** one: if a single connector declares
  `inherit`, documents in that dataset with no ACL row yet are unreadable too.
- Chunks the ACL dropped carry a reason in the audit row (`acl_no_projection`, `acl_stale`,
  `acl_denied`, `acl_public_without_evidence`, …) instead of disappearing silently.
- `none` does not exist: a mode that means "ignore the ACL" cannot be told apart from "we failed to
  read the ACL", so the product does not offer one.

## Navigation mapping

The UI derives navigation from effective permissions returned by `/auth/me`.
Unmapped or unauthorized resources are hidden. The audit view appears only when
the effective permission set includes `audit:read`.

## The chat-only role (v0.6.5, migration 191)

A role that may only use the conversation center needs exactly four grants:

| Resource | Action | Why |
| --- | --- | --- |
| `chat` | `read` | list its own sessions (`session:create` implies `read`) |
| `chat` | `execute` | ask questions; this key alone selects the `chat-user-view` navigation profile |
| `chat` | `session:create` | start a session — standalone since migration 191, no longer `manage` |
| `user` | `read` | `/auth/me` and the member directory |

`chat:manage` must not be granted: it also covers editing/deleting assistants and
deleting other members' sessions. Roles that were given `chat:manage` only to allow
"start a chat" should be changed to `chat:session:create`. The view is inferred, not
configured: a custom role holding `chat:execute` gets `chat-user-view` (conversation
center, chats, search apps only) and `/` redirects to `/conversation-center`; an
explicit `deny` outranks `allow`, so denying `chat:execute` falls back to the read-only
view.

Known residue (`E157`, not fixed in v0.6.5): deleting a user does not remove its
`rgx_user_role` rows, so a role created for that user then fails to delete with
`40083 role is assigned to users`. Unassign it on the role page first.

## Reconciliation and compatibility

Migrations 128 and 129 backfill newer built-in permissions into databases that
had already reached the latest schema version. Startup reconciliation converges
the built-in matrix to the current explicit grants (stale rows removed, missing
rows inserted) and prevents stale wildcard permissions from remaining active.

As of schema 235 the matrix holds **507 rows across 71 resources with
zero read-privilege inversions**. `viewer` keeps read-only access to 14 business
resources, `trial-run` has been its own resource (`read`/`execute`) since
migration 160, and the superset edges `business_user ⊇ viewer` and
`team_admin ⊇ business_user` are declared in `role_lattice.go` and guarded by
tests. The knowledge change workbench reuses `knowledge-lifecycle`
(`read`/`manage`/`confirm:own`) for case actions and `logical-document:execute`
for publish execution; the three quality layers read `knowledge-ops:read`,
dataset quality gates read `knowledge-lifecycle:read`, and eval-case
confirmation plus judge protocols/calibrations use `eval-set:manage` and
`eval-judge:read/manage`. Periodic sampling and weekly reports reuse
`knowledge-ops:read/manage` (converting a sampled issue to an evaluation case
additionally checks `eval-set:manage`), and judge execution/read reuse
`eval-judge:read/manage`; no new permission resource is added. Knowledge operations
separates aggregate metrics from full body access: aggregate metrics reuse
`knowledge-ops:read`, while full `question`/`answer_excerpt`/feedback text and
single-event localization, review and sampled-item review additionally require
`knowledge-ops:read-content` (only `platform_admin` and `tenant_admin` hold it in
the built-in matrix; `governance.read` on `tenant` is accepted as the governance
alternative); callers without it receive redacted summary previews only. `doc/NNN` identifiers in this document are provenance
references to the design record behind each decision.

G1 DataScope second-layer authorization (doc/develop/450): `data-scope:read` guards decision explanations (requires `data-scope:read` or audit permission; ordinary callers receive a generic non-enumerating denial), and `data-scope:manage` is the governance writer for grants, exceptions and capability declarations. It never grants business actions; RBAC keeps owning `read`/`manage`/`execute`.
