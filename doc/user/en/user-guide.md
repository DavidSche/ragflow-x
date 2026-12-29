# RAGFlow-X User Guide

> Applies to: RAGFlow-X v0.7.7 (schema migration v232 and later) | Updated: 2026-12-22

This guide covers administrator and business-user workflows in RAGFlow-X. The
product closes the gap between enterprise production requirements and RAGFlow's
core RAG engine through governed security, a full-lifecycle knowledge system,
and a unified conversation experience.

## Install

This release ships primarily as **binary archives** (the frontend is embedded).
Download `ragflow-x-<version>-<os>-<arch>.tar.gz` (`.zip` on Windows);
the frontend is embedded, so no separate static server is needed. **Unpack into
its own directory before starting it** — config and logs are resolved against the
working directory, so running the binary in a crowded folder means it cannot find
its own files.

```bash
mkdir -p ragflow-x && tar xzf ragflow-x-<version>-linux-amd64.tar.gz -C ragflow-x && cd ragflow-x
./start.sh --sqlite --daemon       # try it first: SQLite under data/, in the background
# once it prints "ready: http://localhost:9191/", open that URL
./start.sh status                  # process and port
./start.sh stop                    # stop the background process
```

On Windows, unpack and double-click `start.cmd` (foreground), or run
`start.cmd --sqlite -Daemon` (background). `start.ps1 -Sqlite -Daemon` is the
PowerShell spelling of the same thing.

The launcher explains the startup, it is not a second configuration system:

| Usage | What it does |
|---|---|
| `./start.sh` | Foreground, Ctrl-C stops it; uses `config/config.yaml` when present |
| `./start.sh --sqlite` | SQLite trial run: absolute DSN and log path (`data/ragflow-x.db`, `logs/ragflow-x.log` when there is no config) |
| `./start.sh --daemon` / `-d` | Background. pid in `logs/ragflow-x.pid`, output in `logs/console.out`, port remembered in `logs/ragflow-x.port` |
| `./start.sh --port 8080` | Another port (same as `RGX_PORT=8080`) |
| `./start.sh --config /etc/ragflow-x/config.yaml` | Explicit config file |
| `./start.sh stop` / `status` | Stop / inspect the background process |
| `./start.sh -- -config x.yaml` | Everything after `--` goes to the binary untouched |

`--sqlite` only removes the database step; the product still needs a RAGFlow
engine. The wizard asks for `base_url` + `api_key` (the two things that cannot be
invented locally), creates the first administrator, and swaps the full router in
place — no restart, no file to edit.

It avoids the two traps that eat the first ten minutes: it **refuses to start**
when something already answers on the port (otherwise the "wait until it listens"
loop would call another service's socket ready), and it says out loud when no
config file exists — that is the case where the first-run setup wizard appears,
not a failed start. The script needs bash; the archive ships cmd/PowerShell
variants with the line endings those shells require.

Running the binary directly is still fully supported (no script required):

```bash
cp config/config.example.yaml config/config.yaml
./ragflow-x                       # Windows: ragflow-x.exe
```

Open `http://<host>:9191/`. If the configured database is not reachable yet, the
server serves the first-run setup wizard instead of a blank page and swaps in the
full router once it succeeds. Use `-config <path>` for another config file. A
container image can be built from source (`cd docker && docker compose up -d
--build`), and the release workflow pushes a multi-arch image to
`ghcr.io/<owner>/<repo>` by default once the artifacts are out — a refused push
never blocks a release, and the release notes only advertise `docker pull` when
the push actually succeeded. Set the repository variable `PUSH_IMAGE=false` to
skip the push entirely.

### First run: read the reason the wizard gives you

When "test connection" fails, the wizard now prints an actionable hint, the raw
driver message, and which field to change. The two cases that account for almost
all first-run failures:

| Hint | Meaning | What to do |
|---|---|---|
| `database_missing` | The server answers, but the target database does not exist (`SQLSTATE 3D000`) | Create it first (`CREATE DATABASE ragflow_x OWNER <user>;`) or point "database name" at an existing one. The wizard never creates a database for you. |
| `not_writable` | The SQLite file cannot be written (read-only mount, root-owned file, relative path resolving somewhere unexpected) | Use an absolute DSN (e.g. `/data/ragflow-x/ragflow-x.db`) and make the directory writable for the account running the server. |

The other two are `auth_failed` (wrong user/password — verify with one `psql`
call using the same values) and `unreachable` (address/port — check
`listen_addresses` in `pg_hba.conf`, the firewall, and container port mapping).
SQLite is the fastest way to try the product: a writable DSN plus a reachable
RAGFlow engine is enough, no PostgreSQL required. Either way you still need a
reachable **RAGFlow engine** (`base_url` + `api_key`); a failed engine probe is
reported separately with its own message.

### First run: why do I only get a login page?

The wizard appears **only when the database holds no account at all**
(`/api/v1/system/setup/status` answers `initialized:false`). Once an account
exists, the product goes straight to the login page — that is expected, not a
lost wizard. If the login is rejected, check three things:

1. **Which database you are hitting.** The wizard stores its connection in
   `config/runtime.secrets.json` (encrypted), not in the YAML. If the binary runs
   with a different `-config` than the wizard wrote, you are logging into a
   different database. `reset-admin-password -list` (below) shows the accounts of
   the configuration that is actually in effect — faster than guessing.
2. **The username** (the wizard lets you choose it; it is not always `admin`).
3. **The password.** Before v0.6.1 the wizard silently ignored the new password
   for an account that already existed (it was there to stop a restart from
   reverting a password changed in the UI). Now submitting the wizard counts as
   an explicit credential decision: it sets the designated administrator password
   and logs `setup: designated admin password set by the setup wizard`. A plain
   **restart** still never touches the password. If you cannot log in, use the
   recovery command below.

### Locked out: resetting the administrator password

The release archive ships an offline recovery subcommand. It reads the **same**
`config/` (including the encrypted connection) the server uses, so it cannot
write to some other database:

```bash
# Who exists under the current configuration? (read-only)
./ragflow-x reset-admin-password -list

# Reset admin to a random strong password, printed once
./ragflow-x reset-admin-password -username admin

# Or choose it yourself (8 characters minimum)
./ragflow-x reset-admin-password -username admin -password '<new-password>'
```

- Run it in the same directory / with the same `-config` as the server.
- It only resets an account that already exists; when the username is unknown it
  lists the existing accounts (so a typo is obvious).
- Sign in with the new password, then change it in the UI.

### Where do the logs go?

The built-in default writes to the console **and** a file (`logging.output: both`):
a foreground run shows what it is doing, and the same records land in
`./logs/ragflow-x-YYYYMMDD.log` (the directory is created when missing). Startup
says which sinks are live:

```json
{"msg":"logging configured","console":true,"file":"./logs/ragflow-x.log"}
```

Four values for `logging.output`:

| Value | Meaning |
| --- | --- |
| `both` (default) | console + rotating file |
| `stdout` | console only (containers/collectors: `docker logs` reads it directly) |
| `file` | rotating file only, at `logging.file` |
| a path | only that file — the pre-0.6.1 form, still honoured |

```bash
RGX_LOG_FILE=/var/log/ragflow-x/ragflow-x.log ./ragflow-x   # move the file, keep both sinks
RGX_LOG_OUTPUT=stdout ./ragflow-x                           # console only
```

Files rotate daily (`ragflow-x-YYYYMMDD.log`) and by size (`.1`, `.2`, …).
stdout is deliberately **not** mirrored only when the setting asks for a file
alone (`file`, or a bare path): a daemon whose stdout is redirected to a capture
file would otherwise write bytes that rotation never sees.

A log file that cannot be written (read-only directory, no permission) **never
blocks startup**: the startup log reports `log file disabled` with the reason and
records keep flowing to the console. Other knobs: `RGX_LOG_LEVEL`,
`RGX_LOG_FORMAT`, `RGX_LOG_ROTATE_DAILY`, `RGX_LOG_MAX_SIZE_MB`,
`RGX_LOG_MAX_BACKUPS`, `RGX_LOG_RETENTION_DAYS`.

## Sign in

1. Open the web UI and sign in with your username and password.
2. If enterprise OIDC is enabled, use the enterprise SSO entry.
3. After sign-in, the sidebar is generated from your effective permissions.

Common login errors:

| Error | Meaning | Action |
|---|---|---|
| `401/40101` | Invalid username or password | Check credentials; avoid repeated attempts. |
| `429` | Too many login attempts | Wait for the rate-limit window to expire. |
| `403/40301` | Workspace disabled | Contact a platform administrator. |

## Dashboard

The dashboard summarizes usage, tenant/workspace activity, service health, and
job state. Use it as the first stop when checking DB, Redis, document engine,
and RAGFlow health.

### Appearance, language and mobile

- **Themes:** six palettes plus "follow system" — Light, Light Blue, Light
  Green, Dark, Dark Blue, Dark Green, System. The choice is stored in this
  browser, so it does not follow you to another device.
- **Language:** the `ZH` / `EN` button switches the interface immediately.
- **Mobile:** below 768 px list pages become cards, the sidebar becomes a
  drawer, and primary controls keep 44 px touch targets. The theme and language
  buttons hide below 640 px (see Troubleshooting).
- **Install to the home screen:** the UI ships a PWA manifest. Offline you get
  the cached app shell only — `/api/` and `/v1/` are deliberately not in the
  service worker, so an offline session shows the interface but no data.
- **Knowledge update** (`/knowledge-freshness`) is its own resource: freshness
  across three dimensions, plus the change-event backlog and reconcile findings.

## Datasets and documents

### Create and configure a dataset

1. Go to **Datasets** and create a dataset.
2. Choose the parser, chunking method, embedding model, similarity threshold,
   top-k, and rerank settings.
3. Save the dataset before uploading documents.

### Upload and parse documents

1. Upload supported files to the dataset.
2. Start parsing from the document list.
3. Track progress in the task center.
4. After parsing completes, inspect chunks, enable the document, and test
   retrieval.

**The sync line at the top of the task center**: parse progress reaches the task
list through a background converge pass. While a pass is running, the header
shows "Syncing: started HH:MM:SS, running for X:XX" — the line exists only while
a pass runs and disappears when it finishes. The **Sync now** button asks for one
immediately:

- "Queued — parse progress updates within a minute": the press was accepted.
- "The previous pass is still running (…), this press enqueued nothing": the pass
  has not finished and **this press queued nothing** — press again once it ends
  (the button never retries for you).
- "A sync pass is already queued; this press enqueued nothing": a pass is waiting
  for execution or a retry, and nothing new was queued either.

No line at all means nothing is running, and **Sync now** will enqueue directly.
Showing the button and the line requires `execute:task` on the task center.

### Quality tracking

The document list shows parser quality status and gate actions. Open the
quality dialog to review the final decision, scores, and fallback attempts.

### Dataset governance fields, shared defaults and the egress gate

Governance fields on datasets and knowledge assets (owner, owning team, business
domain, sensitivity, review state, expiry date) follow a **suggest -> confirm**
flow. The UI never presents a system suggestion or template default as already
confirmed:

- **Workspace default policy:** read with
  `GET /api/v1/knowledge-lifecycle/governance-defaults` and change with
  `PUT /api/v1/knowledge-lifecycle/governance-defaults`. A write carries
  `expected_row_version`; a stale version answers `409 / 41180`, so refresh and
  retry. Per-field precedence is confirmed value > workspace default policy >
  source suggestion (connector/template/scenario pack).
- **To-do list:** `GET /api/v1/knowledge-lifecycle/governance-todos` filters by
  `todo_type`, `priority` (`P0`-`P3`), `asset_id`, and `field`, returning missing
  or unconfirmed governance items.
- **Confirming a field:** `POST /api/v1/datasets/{id}/governance/confirm`
  accepts `field`, `value`, `reason`, and `expected_row_version` and writes an
  audit entry; `claim` claims an unconfirmed item the caller owns. Confirmation
  actions are own-scope (`confirm:own`), so another user's asset cannot be
  confirmed on their behalf.
- **Egress gate:** when a request leaves through an external model, an
  unclassified sensitivity level or missing required governance information is
  refused with `403 / 42262`. Complete and confirm the governance fields, then
  retry.
- **UI entry points:** the **Knowledge health** tab under asset governance shows
  parse readiness, governance registration completeness, and runtime risks; the
  dataset list requires `governance.read`. Field suggestions and confirmations
  are currently operated through the APIs above; the UI shows real status only
  and never fakes a confirmed value.

### Source connectors (six types)

**Datasets → Source connectors** pull external content into a dataset
incrementally instead of by hand:

| Source | What you provide | Note |
|---|---|---|
| Local folder `local_folder` | A readable directory on the server | Only paths visible to the process |
| S3 / MinIO `s3` | Endpoint, bucket, prefix, access key | The `prefix` is part of `source_key` |
| WebDAV `webdav` | Root URL, credentials | The root may carry a path; the server decides whether it is a collection |
| MySQL `mysql` | Host, database, account | One connector manages one database, all tables by default |
| PostgreSQL `postgresql` | Host, database, schema, account | Same; at most 100 tables per dataset (`40344`) |
| REST JSON `rest_json` | Endpoint, auth header | Expects a JSON array or an array of objects |

- **Manual and scheduled sync never stack:** triggering while a run is active
  answers `409/40336`; wait for it to finish instead of queueing a second run.
- **Incremental state is a ledger:** the cursor and the change event commit in
  one transaction, keyed by `source_key`
  (`<provider>:connector:<connectorID>:<relative path>`), so an interrupted run
  cannot silently skip a change.
- **Repeated failures become dead letters:** five consecutive failures on one
  object park it in the dead-letter queue, and a person gives one of two verdicts.
  **Requeue** (`46002`) hands it back to the worker with a written reason.
  **Dismiss** (`46003`) ends it for good — the source was deleted, it pointed at
  the wrong database, it never should have synced — and it will never be
  published. Dismissing is irreversible (only a failed event can be requeued),
  the reason is required and written to the audit log, and the event stays
  readable as ignored; the worker's last error is cleared, so *why* it failed
  lives only in that audit row.
- **Bulk deletion is guarded:** deleting more than 20 % of a source's objects
  or more than 100 objects requires an explicit confirmation (`409/41173`); a
  single object is capped at 25 MiB.

### Freshness and the knowledge update centre

**Knowledge update** (`/knowledge-freshness`) answers "can this knowledge still
be used" with three dimensions that are never merged:

| Dimension | The question it answers |
|---|---|
| Sync health | Did the connector's last sync succeed |
| Publication freshness | How long since the last publication |
| Content validity | Has the document's own validity window expired |

- Each dimension reports its own state; there is **no combined score**, because
  "the connector is dead" and "the document is stale" need opposite fixes.
- Missing data answers `unknown`, never "fine"; when either end is unobserved
  the latency shows empty rather than `0`.
- The panel states when **no freshness policy is configured**: no SLA
  comparison and no inferred expiry date.
- The same page carries the change-event backlog and the reconcile findings.

### The publish queue and the structural gate

A revision goes live only after the **structural evaluation gate** — the panel on
every row of the dataset's publish queue. It answers two questions: **is there
enough evidence for this revision to go live**, and **who resolves the part that
is missing**.

The gate has **twelve checks**, and each lands in exactly one of four states:

| State | What it means | Who resolves it |
|---|---|---|
| passed | Measured, and it cleared the bar | — |
| blocking | Measured, and it did not; no approval can wave it through | The work: re-parse, fix the content |
| advisory | Measured, no verdict; a human has to look | An approver |
| **skipped** | **Not measured**, and the row says why | See below |

- **"Skipped" is neither "passed" nor "a problem".** The headline reads "measured N
  of 12"; when N is below 12 the missing rows are grouped by **who unblocks them**:
  evidence this dataset has not produced yet (run an evaluation, classify the
  dataset), **a build that can measure it** (this version has no vector view, no
  calibrated judge, no row plane for non-tabular sources), or evidence this pass
  did not read (never in the queue — only a single request sees that one).
- **"Waiting on a build" is unblocked by a release**, not by anything an operator
  does; **"waiting on data" is the next move someone can actually make**. They are
  written apart because merging them sends people to wait for the wrong thing.
- **What this version cannot measure depends on the source format**: vector
  integrity, answer regression and the knowledge-model preview always wait on a
  build; citation integrity is only decidable for parses **with page geometry** (a
  plain-text parse has no page to point into); structured integrity and schema
  compatibility are only decidable for **tabular sources**. Read the row's reason
  rather than memorising a list.
- The "only what I can push today" filter runs **on the server**, so it means the
  same thing on page one and page five; the panel renders one page, the counters
  describe the whole queue.
- A blocked publish records a reason (stage not ready, needs review, stage failed,
  ACL not proven, parse incomplete) and **only "needs review" can be approved
  past**; the other four need the work finished, and approving them would put a
  decision in the audit trail that never actually happened.

### Rolling a document back to an earlier revision

A content incident does not have to be fixed by uploading the source file again:
in the dataset's **version timeline**, every `superseded` revision carries
**Roll back to this revision**.

- **A rollback is not a new revision.** It puts that revision back online (its
  engine document is re-enabled in the same transaction), so retrieval and the
  stored "current revision" change together; the version number stays the same
  and nothing new is inserted.
- **It only appears on `superseded` revisions.** The live one, a draft that was
  never published, and an archived one have no entry — an archived revision's
  engine document is gone, so it can only come back through a re-upload or a
  source restore.
- **If it is still cited you are shown a number first.** The form reads "N saved
  citations still point at this revision" and you have to tick that number before
  it can be sent; zero citations need no tick. If new answers cite it while you
  are deciding, the server refuses (`41201`) and asks you to confirm the new
  reading — what you confirm is the number you saw, not a checkbox.
- **A revision whose source a scan removed cannot be rolled back** (`41202`):
  that one belongs in the removed-sources panel, inside its observation window.
  The timeline is not a second way around the window.
- **It goes through the same publish gate.** If the gate passes it publishes on
  the spot; if it does not (needs review, engine gate) it becomes an intent
  waiting for approval, and the citation count is read again at approval time.
- A rollback needs a reason (it goes into the audit trail), and the queue labels
  the intent a **rollback** rather than an ordinary publish, so an approver knows
  what they are approving.

## Conversation center

Four assistants share one surface at `/conversation-center`; `?kind=` selects
which one opens (`chat`, `search`, `agent`, `report`). The left rail indexes
every session, and the composer accepts the slash commands `/chat`, `/search`,
`/agent`, `/report`, `/new` and `/help`. Switching assistants writes the choice
into the URL, so a link can point at a specific assistant. The "conversation
debug" and "run" panels inside a Search App or an Agent open this same surface
with the same capabilities.

1. Select a Chat, Search App, Agent, or Report target.
2. Enter a question; streaming output starts automatically.
3. Review inline citations, citations in the side panel, tool summaries, and
   execution status.
4. Give feedback, stop a long-running response, or retry after a failure.
5. Export conversations to Markdown, HTML, JSON, or PDF where available.

References are tenant-checked before a document deep link is allowed.
Citations expand to the matched chunk, document, and page, and jump to the
corresponding compiled artifact section. Citations travel with the answer into
exported snapshots so they can be re-checked later.

## Trial runs

A trial run validates an assistant or scenario template without publishing it:
the current configuration executes one real retrieval and answer, and the
result, latency, and parameter snapshot are archived for release review.

1. Use **Trial run** on the assistant or scenario template, or call
   `POST /api/v1/trial-runs`.
2. Pick the dataset and question; confirm the model and retrieval parameter
   profile.
3. The result shows the answer, citations, parameter snapshot, and
   `policy_hash`. Repeating a trial run with the same configuration must
   produce the same snapshot; a difference means the configuration drifted.
4. Release review can cite the trial-run id as evidence that the assistant was
   actually exercised.

Starting or cancelling a trial run requires `trial-run:execute`; reading results
requires `trial-run:read`. Trial runs are their own resource and no longer
borrow evaluation-set execution rights. Failures are recorded as
`retrieval_failed` rather than being reported as an empty but successful answer.

## Knowledge compilation and enterprise memory

Knowledge compilation turns parsed documents into auditable structured
artifacts (`wiki` pages) used for cross-document answers and citation
back-tracing. Parsing still owns chunking and indexing; compilation owns the
cited knowledge pages.

1. Start a run from the dataset page or `POST /api/v1/datasets/:id/compilation/runs`;
   track it with `GET /api/v1/datasets/:id/compilation/runs`.
2. Compilation honours the dataset compilation token budget. Too small a
   budget truncates artifacts, too large a budget slows the run; validate the
   path on a single small document before scaling out.
3. Inspect artifacts with `GET /api/v1/datasets/:id/artifacts`; each entry
   carries the rendered body and its source chunk ids for line-by-line
   citation checks.
4. Compiled artifacts are retrievable by conversations and search apps.

**Engine constraint:** the verified band is RAGFlow v1.1.0 (1.0 and 1.1 share the
same OSS vocabulary). `wiki` is the only readable artifact kind. The legacy
`page_index` variant is rejected at the entry point with `422/42261` and a message
to use `wiki`, and a kind the OSS build does not know at all (such as the
enterprise-only `timeline`) is refused before a run row exists (same
`422/42261`, reason `engine_oss_kind_unavailable`) — neither degrades silently
into a run that claims success but produces no artifact. Engines outside the verified
version band require a contract drill before the feature is enabled.

Enterprise memory persists facts confirmed in conversation at workspace, user,
and session scope. Workspace administrators own the policies
(`memory-policy`); business users may write and forget their own memory content
(`memory-write`, `memory-forget`); operators manage workspace-level content;
forgetting is audited and irreversible. `viewer` has no memory write or forget
permission, and reading memory content across workspaces is a sensitive
governance read that plain `memory:read` does not grant.

## Agents

Agents support configurable workflows and versioning. A published agent can be
selected from the conversation center. Use the execution timeline to inspect
titles, summaries, durations, and statuses without exposing raw tool arguments.

## Knowledge operations

Open `/knowledge-ops` to review turns, badcases, feedback attribution and quality operations. On any event row click **Locate** (or enter an event ID in the feedback localization card) to open the read-only **feedback localization view**: it shows the deterministic attribution (knowledge / retrieval / generation / unclassified) with each supporting signal, cited chunks with document, chunk, locator and content hash, retrieval decisions (top similarity, retrieval pushdown, sensitivity routing), citation audit findings, the governance trace, and the evidence binding of a linked evaluation case. Missing snapshots, unrecorded retrieval projections and unlinked evaluation cases are labelled explicitly, never shown as 0% or "normal"; the view never reads the full answer body.

**Historical owner attribution:** search-app and Agent events/metering written before the actor-attribution fix record the resource owner as the caller and cannot be backfilled to the real caller. Those stock rows are marked `owner_legacy`, are **excluded from active users and per-user usage detail**, remain in total turns/cost only, and are flagged on the board and event rows. Per-user figures therefore never treat historical owner rows as real user behavior; all newly written calls are attributed to the actual calling actor.

## Asset governance

Open `/asset-governance`:

- **Template assets:** create, edit, export, import, and archive templates;
  platform admins may copy them across workspaces under governance grants.
  Updating a template creates an immutable version record.
- **Prompt policies:** set workspace- or app-level default presets/tiers;
  inactive versions can be rolled back and history is auditable.
- **Knowledge lifecycle:** maintain a dataset's owner, owning team, business
  domain, sensitivity, review state, and expiry date. The legacy quality score
  and low-quality count are retained for history only and are excluded from
  every quality metric.
- **Knowledge health:** summarises parse completion, governance registration
  completeness (governed/un-governed datasets), runtime risk count and reasons,
  missing-citation count, and missing-field classification. Every metric shows
  its numerator and denominator; when the sample is empty it reads
  **Indeterminate** rather than zero.
- **Knowledge change workbench** (tab **Knowledge change workbench**):
  - Filter cases by state (Detected, Analyzing impact, Impact ready, Pending
    validation, Validation failed, Pending approval, Pending publish, Published,
    Pending retirement confirmation, Retired, Closed). Each row exposes one
    primary action: Run impact analysis, Start validation, Retry validation,
    Submit approval, Publish after approval, Retry retirement cleanup, or
    Withdraw.
  - **Open expert view** shows impact items, attempt count, validation run /
    approval / publish-attempt IDs, and `row_version`. Every action carries
    `expected_row_version`; a mismatch answers `409 / 41180`, so refresh before
    retrying. At most one open case exists per asset and change type; creating a
    duplicate answers `409 / 41195`.
  - Publishing executes after approval. Only **needs manual review** is a
    publish blocker that approval may override; every other blocker stays.
    Retirement blocks retrieval (a hit answers `403 / 42263`). If cleanup did not
    finish, use **Retry retirement cleanup** in the expert view; once cleanup is
    verified the case stays in **Pending retirement confirmation** until a
    permitted user calls `POST /api/v1/knowledge-lifecycle/retirements/{caseId}/confirm`.
    To restore a retired or blocked asset, start the restore flow with
    `POST /api/v1/knowledge-lifecycle/restorations` and follow the verification
    prompts.
- **Knowledge quality** (tab **Knowledge quality layers**): three layers - L1
  Knowledge quality (governance completeness, parse completion), L2 Retrieval
  and answer proxies (abstain rate, missing citation rate, negative-feedback
  proxy, feedback coverage), and L3 Evaluation and evidence loop (full answer
  binding rate, confirmed eval case rate). Each metric shows numerator /
  denominator and how to improve; with insufficient sample or unready data it
  shows **Indeterminate** plus the reason. There is no weighted composite score
  and legacy fields are not mixed in.
  - Answer binding coverage is shown separately as bound / partial / unbound /
    total with a shortcut to evaluation sets.
  - **Quality gates** check retrieval regression and answer regression per
    dataset, including mode and wait reason; `skipped` (for example when answer
    regression or vector integrity is not enabled) means not executed, not
    passed. Answer regression uses the latest semantic-judge run: without a valid
    calibration or when the calibration expired it stays skipped/advisory and
    never passed; a degraded judge run is at least advisory and becomes blocking
    only when the tenant enables blocking.
  - **Periodic sampling** draws real Q&A turns from the previous completed UTC
    week (negative feedback, abnormal turns and sensitive citations first, then
    a deterministic random fill). Administrators can click **Sample last week
    now** to top up the quota at any time. Each item can be marked passed or as an
    issue (which requires a knowledge / retrieval / generation attribution and
    optional note), assigned to a tenant reviewer (who receives an in-app
    notification), or converted on the spot into a draft evaluation case with a
    backlink. Automatic sampling is off by default and can be enabled with its
    weekly quota and sweep interval in system settings.
  - **Weekly quality briefs** are generated per ISO week and keep a history: they
    summarise answer-quality proxies, dataset gates, sampling progress and issue
    attribution, the latest citation audit, and answer-judge/calibration state
    with degraded reasons. Empty tenants still get a report, with unmeasured items
    labelled **unmeasured / no data** and a reason instead of 0%. Regenerating the
    same week bumps the version and updates the content without sending a second
    notification; administrators can generate or refresh manually from the
    quality page.
  - **Semantic answer judge:** for existing actual answers in an evaluation run,
    the judge calls the model declared by the protocol per case and verifies the
    echoed model name; it requires `pass/fail/uncertain` with a reason and
    evidence. Unparseable output or an unavailable model records `unverifiable`
    and marks the run degraded; the system never fabricates an answer or rewrites
    immutable evaluation result rows. Judge protocols, calibration artifacts and
    manual judge runs live under the evaluation-judge API
    (`/api/v1/eval-judge/runs`) and the existing calibration screens; automatic
    judging is off by default.
- **Evaluation sets:** create sets manually, generate them in bulk from
  templates, or convert knowledge-operations badcases into evaluation cases. A
  converted badcase lands as a draft with its redaction hits recorded; it only
  takes effect after **Confirm case** in the evaluation-sets tab supplies an
  expected answer, keywords, or expected citation document IDs. The original
  answer is never copied automatically as ground truth.

## Approvals

1. Submit a governed action.
2. If a policy matches, the action is held in the approval center.
3. Approvers can approve, reject, delegate, or batch-process requests.
4. Approved actions are executed by the worker and audited.

Approval holds are expected behavior, not errors.

Approval is opt-in per tenant: only an **enabled** policy holds an action. An empty policy list is therefore not
"half configured" — it means nothing is held, and deletes and publishes go straight through. The policy page says so
above the table. The platform switch `approval.enabled` is a second gate: while it is off the approval menu does not
appear at all, so an action is held only when both are on and a policy matches.

**Use the recommended policy** pre-fills a "dataset deletion" policy (approver: the built-in `tenant_admin` role, any
one approver is enough); edit it and save. Pre-filled is not enabled — saving the policy is what turns it on.

## Scenario templates (2.0)

Platform baselines → workspace forks → immutable publishes:

- **Platform baseline**: one baseline per template key, maintained by platform
  administrators. Workspaces cannot edit it.
- **Fork**: editing a template inside a workspace forks the baseline; the copy
  and the baseline evolve independently.
- **Publish**: publishing appends an immutable version. Re-publishing identical
  content does not bump the version, and a published payload is never rewritten.
- **Catalog**: `GET /api/v1/scenario-template-catalog` returns exactly "platform
  baselines ∪ templates published in this workspace"; drafts stay private.

**Knowledge contract and capability check.** A template declares the knowledge
capabilities it needs (vector, metadata filter, citation locator, graph, RAPTOR,
vision, compilation, parse profile) and a minimum level.
`POST /api/v1/scenario-template-assets/{id}/capability-check` answers per dataset:

| Verdict | Meaning | Next step |
|---|---|---|
| `satisfied` | every required capability is met | instantiate |
| `repairable` | a concrete repair action exists | apply the offered repairs, then re-check |
| `probe_limited` | only partly probeable (engine does not expose the metric) | proceed only if partial evidence is acceptable |
| `blocked` | a required capability is missing and cannot be repaired | change dataset or template |

Repairs are explicit and never silently mutate your knowledge base: document
metadata via `PUT /api/v1/datasets/{id}/documents/{docId}/metadata`, the metadata
pushdown policy via `PUT /api/v1/datasets/{id}` with `pushdown_enabled` (a
platform-side execution policy that is never pushed upstream), and parse profiles
via `POST /api/v1/datasets/{id}/parse-profile` — an already-parsed dataset
answers `409/40915` first and requires an explicit `rewrite_existing: true`.
Shared datasets without acknowledgement answer `409/40917`.

**Instantiation.** `POST /api/v1/scenario-template-assets/{id}/instantiate`
orchestrates chat, search, and agent creation. The request must carry an
`Idempotency-Key` header (`422/42231` when missing); the same key replays the same
run instead of creating a second application. A key that is still executing
answers `409/40916`; a key whose run **failed** resumes on the same key instead of
answering "in progress" forever. `project_id` is required.

**Skeleton import and health.** `GET /api/v1/scenario-template-skeletons` mirrors
the engine's pipeline / agent / compilation / wiki skeletons read-only;
`POST /api/v1/scenario-template-skeletons/{id}/import` always creates a **draft**
that must clear the eval gate (`409/40918`) and signature checks (`400/40116`).
The template health view reports first-run completion, 7-day activity, eval
feedback, and repair completion; metrics without an evidence source show as
unavailable with a reason rather than as zero.

## Models and API keys

### Default models (platform-scoped)

Default LLM and default embedding models are managed in **Gateway & Models → Model
providers → Default models** (the group is named **Access & Usage** for workspace
administrators and operators); you never need the engine's own admin UI.

1. Pick a type (chat, embedding, rerank, ASR, vision, …). The panel shows the
   current default, its status, and any failure reason.
2. Choose a candidate from the tree (candidates come from models registered on
   the engine; with no embedding model registered the list is empty).
3. Save. Saving is a consistency operation: expectation check, write lock,
   read-back verification, and one audit entry carrying the before/after values
   and the operator.

The permission resource is `model-default` (platform administrators read+manage,
workspace administrators read). `409/40913` means another administrator holds the
write lock; `409/40912` means the expected value changed under you — refresh and
retry. **With no default embedding model, dataset creation is rejected locally**
(`400/41121 no embedding model is registered in the engine…`), so set the default
first.

Administrators manage model providers, instances, routes, and API keys. API
keys are tenant-scoped and support expiry, rate limits, and quotas. Credentials
must be stored in environment variables or a secret store, not committed to
source control.

### Calling the gateway (`/v1`)

Business systems do not need to understand RAGFlow's own API; they call three
OpenAI-compatible routes:

| Route | Purpose |
|---|---|
| `POST /v1/chat/completions` | Direct chat |
| `POST /v1/search-apps/{id}/completions` | A published search app |
| `POST /v1/agents/{id}/completions` | A published agent |

- **Auth:** `Authorization: Bearer <API Key>`. The key's rate limit and monthly
  token/request budget are the gate here.
- **Rate limit:** 120 requests per minute by default (sliding window, per key);
  excess answers `429`.
- **Quota:** an exhausted quota answers `429/42930`; a single bucket's ceiling
  answers `430/42931`.
- **Idempotency:** send `Idempotency-Key` when a retry must not bill twice; the
  same key returns the first result.
- **Degradation:** a governed path that degrades says so in `X-RGX-Degraded`.
- **Error codes:** the gateway contract carries 27 classified codes; each error
  body has both `code` and a displayable `message`.

## Audit

Users with `audit:read` can inspect immutable audit records and verify the hash
chain. Platform administrators can repair a specific tenant through
`POST /api/v1/audit/repair`. See the audit SOP for backup and repair rules.

## System settings and RAGFlow synchronization

The system settings center controls approvals, alerting, observability,
security, gateway, and retention behavior. RAGFlow resource synchronization
supports manual reconciliation and scheduled reconciliation.

For scheduled runs, both **sync enabled** and **scheduled reconciliation** must
be enabled. Only one active run is allowed per source at a time.

## Alerts and quotas

- **Alerts:** overdue approvals, failed release gates, compilation failures, and
  delivery errors surface in **Governance & Notifications → Alerts** (`GET /api/v1/alerts`;
  operators and auditors see alerts under **Audit & Observability**, read-only views under
  **Access & Usage**).
  Operators can mark an alert read, claim it, and retry a failed delivery
  (`GET /api/v1/alerts/deliveries`,
  `POST /api/v1/alerts/:id/deliveries/:channel/retry`).
- **Quotas and rate limits** are counted in multi-dimensional buckets per
  tenant, model, and assistant. Multi-instance deployments keep buckets in
  Redis so each replica does not count its own. Throttled requests return `429`
  with the retry window instead of being dropped silently.
- **Observability:** `GET /api/v1/system/settings/runtime/report` and the metrics
  endpoints report quota hits, alert backlog, and compilation task state.

## Notification centre and subscriptions

- Open **Conversation & Experience → Notifications** (`/notifications`) for
  your personal inbox; the bell shows the unread count. Filter unread only or
  by category (Approval / Report / Sync / Quality operations), and mark one row
  read or all read.
- The **Notification subscriptions** panel exposes eight switches - four
  categories x two channels (In-app, daily email digest) - all on by default;
  a user only writes the switches they flip. The first-generation notification
  for a weekly quality brief belongs to **Quality operations**; sampling
  assignment notifications belong to **Approval** and use the approval channel.
- Notification emails carry a one-time unsubscribe link
  (`GET /api/v1/notifications/unsubscribe/:token`) that affects only that
  category/channel.
- Notifications are a per-user inbox; there is no cross-user or workspace-wide
  read.

## Backup, upgrade and rollback

- Before go-live and before every upgrade, follow the [Backup, restore and
  upgrade/rollback SOP](./backup-restore-and-upgrade-rollback-sop.md) and use
  `backup-restore/rgx_backup.py` to back up four domains: the ragflow-x
  database, engine metadata, object storage files, and configuration/secrets
  (secrets are hashed for verification and never written in plaintext into the
  manifest).
- A backup fails loudly (missing critical table, integrity/foreign-key check
  failure, empty dump, or invalid audit chain); never treat a failed backup as
  usable. Restore goes to an isolated target by default and refuses to
  overwrite without an explicit `--force`.
- Record the baseline schema before upgrading; migrations are additive only.
  Rollback is done by restoring the pre-upgrade snapshot, not by down
  migrations (migrating toward a lower target is a no-op).
- Locally drilled `rpo_seconds_at_backup` and `rto_seconds` readings describe
  only that drill environment. **Do not promise RPO/RTO values before measuring
  in the customer's target environment.**

## Daily checks

| Check | Frequency | Notes |
|---|---|---|
| Engine health | Daily | DB, Redis, document engine, RAGFlow |
| Audit-chain verification | Weekly | Follow the audit SOP on failure |
| Approval backlog | Daily | Clear overdue requests |
| Task center | Daily | Handle failed or stopped tasks |
| Compilation runs | Daily when compilation is on | Review failed/cancelled runs before re-running on a small sample |
| RAGFlow resource sync | Daily when scheduled | Review conflicts and missing resources |
| Alerts and notifications | Daily | Clear OPEN alerts; keep deliveries out of long PENDING/RETRY |
| Usage and quotas | Weekly | Adjust limits as needed |
| Backup | Daily | Back up all four domains per the backup SOP and verify the manifest and audit chain |
| Notifications | Daily | Clear unread items; confirm the daily digest and unsubscribe links work |

## Troubleshooting

- **An action answers `409 / 41180`:** the governance object's or change case's
  version changed (stale `row_version`). Refresh the detail, then retry with the
  latest `expected_row_version`. Rejected concurrent writes are audited and take
  no partial effect.
- **An external-model request answers `403 / 42262`:** a related asset has an
  unclassified sensitivity level or incomplete governance information and was
  refused by the egress gate. Complete and confirm the dataset governance
  fields (or set a workspace default policy), then retry.
- **A quality metric reads "Indeterminate":** its denominator is zero in the
  current window or the data it depends on does not exist yet (for example no
  answer samples, or the eval case is not confirmed). It is an explicit
  no-data state - not a score of zero and not a pass. Follow "how to improve" on
  the card and check again.
- **A change case has no primary action:** published, retired, and closed cases
  are terminal and expose no primary action. In **Pending retirement
  confirmation**, confirm retrieval cleanup first, then have a permitted user
  call the retirement confirmation API. If a button is disabled, check for an
  in-flight request or a missing resource permission.


- **Menus are missing:** the account lacks the corresponding resource
  permissions. Ask an administrator to review the role.
- **Document parsing does not progress:** check the task center, document
  enabled state, RAGFlow health, embedding model, and queue health.
- **No citations:** confirm the dataset is parsed, the document is enabled, and
  the question is semantically covered by the corpus.
- **Sync conflict:** resolve `identity`, `mapping`, or `content` conflicts
  explicitly. Do not allow automatic overwrites.
- **UI is blank:** refresh, check `/api/v1/system/health`, verify the session,
  and inspect browser console/network errors.
- **Compilation is rejected:** a `422/42261` message such as
  `compilation kind ... is not supported by engine ...` means the engine version
  does not support the requested artifact kind. Use `wiki` on RAGFlow v1.0.0 / v1.1.0 (OSS build);
  do not treat the rejection as a permission problem.
- **Trial run cannot be started or is invisible:** starting needs
  `trial-run:execute` (a creative action that read-only roles never hold); a
  missing entry point means `trial-run:read` is absent or the assistant is out
  of scope. A failed trial run stays `retrieval_failed`; fix the cause and
  re-run rather than expecting an empty fallback answer.
- **Dataset creation rejected with `no embedding model is registered`:** the
  platform has no usable default embedding model, so the request is blocked
  locally (not an engine fault). Set one under **Model providers → Default
  models**, then retry.
- **Default model save returns 409 or 502:** `409/40912` — the expected value
  changed, refresh first. `409/40913` — another administrator is writing, wait a
  few seconds. `502/50256` — the engine refused or failed the write (the
  upstream reason is passed through); fix the cause (deleted model, unavailable
  instance) and retry. `502/50257` — the outcome is unknown because read-back
  disagreed with the expectation (the response carries `operation_ref` and
  `status:unknown`); read the current default back and hand `operation_ref` to
  operations instead of retrying in a loop.
- **Capability check stays `repairable`:** that is not a failure; apply the
  offered repairs and re-check. Parse-profile repair answers `409/40915` while
  parsed content exists (send `rewrite_existing: true` to re-parse) and
  `409/40917` while a shared dataset is unacknowledged.
- **Instantiation returns `409/40916`:** the same idempotency key is still
  executing — wait and retry the same key. A previously failed instance resumes
  on that key; check `instantiation_state` via
  `GET /api/v1/template-instances/{id}`.
- **Slow retrieval:** separate gateway latency from engine latency with the
  `ragflow_provider_roundtrip` and `qa_ragflow_chat` baselines. Do not judge
  trial runs or release gates on a slow environment.
- **No theme or language button on a phone:** both hide below 640 px in this
  version — switch at tablet or desktop width. The document's `lang` attribute
  is fixed at build time and does not follow the language switch, so a screen
  reader may still announce Chinese text.
- **The gateway answers 429:** `429` with no sub-code is the per-minute rate
  limit (120/min — wait a minute); `429/42930` is exhausted quota (add budget or
  wait for the monthly reset); `430/42931` is a single-bucket ceiling. The three
  need different responses, so read the code instead of retrying blindly.
