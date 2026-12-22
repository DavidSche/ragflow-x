# Operations Runbook and Failure Drill SOP

> Updated: 2026-12-22 | Applies to: RAGFlow-X v0.7.7 (schema migration v222 and later)
> — v0.7.7 brings the schema through migration 222.
> Note: `doc/NNN` identifiers are provenance references to the design record behind each procedure.

## Audience and boundaries

This runbook is for platform administrators, on-call operators, and auditors.
It covers initialization, upgrade, rollback, RAGFlow degradation, resource-sync
failure, gateway quota incidents, notification failure, and audit-chain repair.

Do not bypass approvals to modify production data.

## Daily operations

| Area | Check | Failure action |
|---|---|---|
| Service health | `/system/health` | Inspect DB, Redis, object storage, and RAGFlow |
| Jobs | Task center | Retry after fixing the underlying dependency |
| Approvals | Approval center | Handle overdue or stuck requests |
| Audit | Verify hash chain | Follow the audit repair SOP |
| Quota | Gateway metrics and alerts | Check reservations and finalize/release state |
| RAGFlow sync | Run reports | Resolve conflicts and retry only after diagnosis |
| Notifications | Delivery lifecycle | Check provider credentials and retry policy |

## Initialization

1. Create the database and run migrations with the migration account.
2. Switch the runtime to a least-privilege DML account.
3. Configure JWT secrets, encryption keys, RAGFlow connection, Redis, and
   observability endpoints through environment variables or the secret store.
4. Verify `/system/health` before opening user access.
5. Confirm audit backup scheduling.

## Upgrade

1. Announce the maintenance window.
2. Back up all four domains (ragflow-x database, engine metadata, object storage, configuration/secrets) per the [Backup, restore and upgrade/rollback SOP](./backup-restore-and-upgrade-rollback-sop.md); never proceed with an unverified backup.
3. Obtain the release artifact: v0.7.7 ships as a **binary archive** (frontend embedded) and as
   the multi-arch image `ghcr.io/davidsche/ragflow-x:v0.7.7` (a `PUSH_IMAGE=false` release carries
   the archive only). To run a container from source in staging, use `docker compose up -d --build`
   in `docker/`.
4. Call `POST /api/v1/system/capabilities/verify` and confirm the engine
   version band and capability state before touching storage.
5. Apply migrations with the migration account. v0.7.7 brings the schema to
   **222**; every step is forward-only and re-runnable (steps through 166 are in the
   migration map below, 167–218 in the version table in `internal/db/migrate.go`).
6. Start the new version with the runtime account.
7. Verify health, audit verification, task workers, gateway, and UI login.
8. **Knowledge governance and external-egress gate (v0.7.7 / migration 219)**:
   - Existing datasets start with unconfirmed/unclassified governance fields, so requests to external models (chat, search, agent) are blocked with `403/42262` and reason `unclassified_fallback`. Local models and the confirmation workflow remain available. This is the expected security boundary: **do not disable the gate, create a temporary bypass policy, or fall back to a path without policy**.
   - Inspect each dataset with `GET /api/v1/datasets/{id}/governance` and have an authorized owner confirm via `POST /api/v1/datasets/{id}/governance/confirm` (or claim/confirm); only confirmed `public`/`internal` datasets may egress. A failed governance read stays fail-closed with effective sensitivity `top_secret` and reason `governance_state_unavailable`.
   - Dashboards and health endpoints no longer return the legacy average quality score or low-quality count; they report registration completeness and runtime risk as two separate metrics. The asset-360 quality block reports `not_implemented`, not “no quality issues”.
   - Formal acceptance requires an independent clean demo tenant with repeatable scripts/data; shared test environments such as 151 are for existence and upgrade-impact drills only, and their historical unconfirmed readings do not replace acceptance. Scenarios A/B/C/D, the 8 base checks and dual-driver migration 219 verification must be archived as release-gate evidence before acceptance is declared.
   - Rollback impact: older versions ignore the new governance tables/columns, but rolling back removes the external-egress gate and `confirm:own`, which can allow unconfirmed data to egress. If rollback is unavoidable, isolate external traffic and complete approval first. Never drop the new tables/columns manually; follow the database recovery plan.
9. **Lifecycle, retirement and quality (v0.7.7 / migrations 220–222)**:
   - Migration 220 adds the knowledge change case / impact / retrieval-control surface; migration 221 adds the quality-layer and feedback tables; migration 222 adds periodic sampling, answer-judge runs and weekly quality reports. All are additive; the migration drill proves v219 -> 220 -> 222 keeps baseline tables/columns and is idempotent. Rollback is snapshot restore, not down migration.
   - Confirm no change case is stuck in `retirement_pending` with unverified cleanup (`403/42263` blocks retrieval for the referenced asset), and that conflicting writes answer `409/41180` rather than silently overwriting.
   - Check `GET /api/v1/quality/layers` for three layers with explicit numerators/denominators: metrics with no denominator read `indeterminate` with a reason, never `0`, and legacy average-quality/low-quality fields stay excluded. `GET /api/v1/datasets/:id/quality-gates` reports `skipped` separately from `passed`.
   - Converted badcases stay `draft` until confirmed via `POST /api/v1/eval-cases/:id/confirm`; the original answer is never copied as ground truth automatically.
10. Keep the previous artifact available for rollback.

### Migration map (150–166)

| Migration | Content | Rollback impact |
|---|---|---|
| 150 | Governance dictionary seed | Data only |
| 151 | Multi-dimensional quota buckets (tenant/model/assistant) |
  Older versions ignore the new buckets |
| 152 | Release version-band preflight | Older versions do not read it |
| 153–156 | Connector base tables (binding/run/actor_enabled/source_identity) |
  Ignored by older versions |
| 157 | `rgx_trial_run`, `rgx_trial_case_result`, two `rgx_chat` columns |
  Never `DROP TABLE` manually: trial evidence is lost |
| 158–161 | RBAC data sync (`business_user` read intent, `team_admin` member
  surfaces, `trial-run` resource, `viewer` read convergence) | Data only and
  idempotent; a restart re-reconciles the built-in matrix |
| 162 | Citation locator columns + per-turn top retrieval similarity |
  Additive; older versions ignore the new columns |
| 163 | `model-default` permission resource backfill (**data only**, idempotent) |
  Older versions do not know the resource; after a rollback its endpoints 403 |
| 164 | `rgx_model_default_recovery_claim` (idempotent claim table for failed
  default-model writes) | Older versions ignore it; never drop it by hand while a
  compensation is in flight |
| 165 | Template baseline lineage (`baseline_key`/`baseline_version`/
  `lineage_state`) plus idempotent stamping of historical rows | Additive columns;
  payloads are never rewritten |
| 166 | Template-instance `idempotency_key`/`assistant_kind`/`instantiation_state`/
  `upstream_refs`, template provenance on trial-run and shadow tables, and the
  `uidx_rgx_template_instance_idempotency` partial unique index | Older versions
  ignore the columns; after a rollback duplicate instantiation on one key can
  reappear (the old version never had the guarantee) |

### Upstream engine upgrade checklist (v1.0.0)

These are verified upstream behaviours, not compatibility switches:

| Item | Constraint | Field note |
|---|---|---|
| D1 | A new dataset must pass `embedding_model` explicitly | Otherwise the
  engine falls back to `"0"` and parsing fails with
  `500 model configuration unavailable` |
| D2 | Chat moved from `POST /chats/{id}/completions` to `POST /chat/completions` |
  The old endpoint returns 404; send `chat_id`/`session_id` |
| D3 | Compilation artifacts are limited to `wiki` | `page_index` is rejected
  at the entry point with `422/42261`, never silently empty |
| D4 | `/agents` mixes in `type=compilation_template_group` rows | Treating a
  template group as a canvas yields `103 permission to access the agent` |
| D5 | Pipeline datasets and document binding need `pipeline_version_id` |
  Versions come only from `POST /agents/{id}/publish` |

Order: upgrade the engine but keep the old instance rollback-ready, verify the
version band, then re-bind compilation and pipeline datasets (most sensitive to
artifact kind and version ids), and only then open business traffic. Engines
above the verified band always require a contract drill first.

#### Known upstream issues (open on v1.0.0, measured 2026-11-10)

U1–U5 are absorbed by platform behaviour, U6–U8 are tracked public issues,
U9–U11 are unverified surfaces, U12 is already fixed upstream. Before
troubleshooting, compare against `GET /api/v1/system/capabilities` — its
`version_issues` field is the machine-readable copy of this table.

| Item | Upstream defect | Symptom in the field | Action / caution |
|---|---|---|---|
| U1 | Structured compilation artifacts have no read surface (`artifacts` is fixed to `type_kwd=wiki_page`, retrieval returns only `compile_kwd=wiki`, yet the Compiler still writes entity/relation rows) | A run reports `state=completed` but no artifact can be bound and retrieval returns nothing | Trigger-time rejection (`422/42261`) suggests `wiki`; do **not** assert `page_index` artifacts exist on `1.0+` |
| U2 | The upstream web bundle sends `RSA(base64(password))` on login while the backend decrypts `RSA(plaintext)` | Browser login always returns `109` (engine's own UI) | Business login goes through RAGFlow-X; use API keys for the engine; the upstream UI needs a dist patch (deployment-side) |
| U3 | Omitting `embedding_model` on dataset creation makes the engine resolve `"0"` | Parsing fails with `500 model configuration unavailable` | The platform resolves the tenant default embedding model (5-minute TTL); switching the default model instance is enough, no restart |
| U4 | `/agents` mixes `type=compilation_template_group` rows into the list and counts them in `total` | Shadow sync imports phantom agents; the version surface returns `103` | Filtered by `type` and `total` corrected; subtract those rows when reconciling resource counts |
| U5 | Re-binding a document to another canvas without that canvas' published version | `102 pipeline version does not exist / does not belong to canvas X` | `POST /agents/{id}/publish` first, then send `pipeline_version_id`; document re-binding needs it too |
| U6 | #21095 — the retrieval `_source` projection drops `source_doc_ids` (PR #21106 unreviewed) | Citations cannot be mapped back to chunks on read-back | Citations are rehydrated from the completion-time snapshot with `ref_index`/`positions` persisted; never rely on the dropped field |
| U7 | #21097 — `ResponseHeaderTimeout` (20 min) and the 60 s stream timeout are hardcoded (merged to `main` via PR #21434, not in a release tag yet) | Long compilations and slow models get cut off upstream | Long work always runs through the RAGFlow-X scheduler (explicit deadline + per-run recovery); never judge failure by the engine timeout |
| U8 | #21096 — Windows build breakage in the agent sandbox (`statusFromExitCode`, PR #21099 unreviewed) | The upstream sandbox cannot be built on Windows | The upstream sandbox runs on Linux only; the platform governs and audits it, never re-implements it |
| U9–U11 | Graph-retrieval scoring form / Memory `team-me` permission model / agent `sandbox`·`skills` surfaces drift between builds | Behaviour differs across versions (`untested`) | Exercised in dry runs only; never used as a release gate on an unverified band; pilot small traffic after an upgrade |
| U12 | The singular search-app `/completion` path regressed with `50265` | Old path errors out | Fixed upstream; this product pins the plural `/searches/{id}/completions` — check contract tests before changing it |
| U13 | Dataset config read/write shapes disagree: writes reject `chunk_method` (`101 extra inputs are not permitted`), reads return only `parser_id`, a no-op `PUT` answers `102 no properties were modified` | Parse-type writes look ignored or rejected | Read/write go through `ParseMethod()` / `{parse_type:1, parser_id:…}`; message 102 is treated as idempotent success |
| U14 | `GET /agents/templates/{id}` returns 404 for templates that exist in the list; `components` is serialised as an object keyed by node id, not an array | Single-template detail looks missing; canvas validation fails on shape | A 404 on single-read falls back to the catalogue; the canvas whitelist accepts both shapes |
| U15 | With no embedding model registered, `POST /datasets` answers **HTTP 200 + `code:500 model configuration unavailable`** (runtime face of U3) | Dataset creation fails with an opaque engine message | Blocked locally with `400/41121` and an actionable hint; upstream business rejections map to `400/41140` with the engine's text |

## Rollback

1. Stop the new version.
2. Restore the pre-upgrade snapshot per the [Backup, restore and upgrade/rollback SOP](./backup-restore-and-upgrade-rollback-sop.md) when the release procedure requires it. Restore to an isolated target first, verify the manifest and audit chain, and only then switch traffic. Do not guess schema compatibility and do not run down migrations.
3. Start the previous version.
4. Run health checks and audit-chain verification.
5. Re-check platform defaults after a rollback: `GET /api/v1/model-providers/defaults`
   (a resource unknown to an older build answers 403) and confirm scenario templates
   still list their published versions before reopening business traffic.
5. Record the rollback cause and evidence.

## v0.5.2 additions: default models and scenario templates

**Default model writes.** `PATCH /api/v1/model-providers/defaults` is a
consistency operation, so the failure codes are operational, not cosmetic:
`409/40912` means the expected value changed (refresh, then retry);
`409/40913` means another request holds the write lock (wait, never hammer it);
`502/50256` means the engine refused or failed the write (the upstream reason is
passed through — fix the model or instance and retry); `502/50257` means the
outcome is unknown because read-back disagreed with the expectation (read the
current default back and hand `operation_ref` to engineering, do not loop). A type showing `unset` blocks dataset creation locally with
`400/41121 no embedding model is registered in the engine…`. The compensator
coordinates through `rgx_model_default_recovery_claim` and never updates audit
rows — if audit verification reports a broken chain, follow the audit SOP
instead of "repairing" it through this path.

**Scenario templates.** Capability verdicts are
`satisfied / repairable / probe_limited / blocked` (priority
`blocked > probe_limited > repairable > satisfied`); `repairable` is a work item,
not an incident. Parse-profile repair has a fixed order: `403` → `409/40915`
(parsed content exists, send `rewrite_existing: true`) → `409/40917` (shared
dataset unacknowledged, send `acknowledge_shared_impact: true`) → approval →
write. `pushdown_enabled` is a platform-side execution policy and is never
pushed upstream. Instantiation accepts only the `Idempotency-Key` header
(`422/42231` when missing), answers `409/40916` while the key is executing, and
**resumes a failed run on the same key** — check `instantiation_state` via
`GET /api/v1/template-instances/{id}`. Imports always create drafts that must
clear the eval gate (`409/40918`) and signature checks (`400/40116`). Metrics
without an evidence source report as unavailable, never as zero.

## RAGFlow degradation

1. Confirm connectivity, API key, model availability, and document engine.
2. Check whether the failure is read-only, write-only, or full outage.
3. Disable new parse or write workflows if RAGFlow cannot accept them safely.
4. Preserve audit and job evidence.
5. Resume only after health and capability probes pass.

## Resource-sync failure

1. Inspect the latest run plan and result.
2. Classify conflicts:
   - `identity`: local shadow missing or inconsistent.
   - `mapping`: external tenant cannot map to a valid workspace.
   - `content`: both upstream and local content changed.
3. Resolve explicitly. Do not allow automatic overwrite.
4. Retry only after the conflicting state is corrected.
5. Confirm there is only one active run per source.

## Gateway quota incident

1. Check request logs, tenant quotas, and reservation state.
2. Confirm whether reservations are active, finalized, released, or stale.
3. Reconcile stale reservations using the worker or admin procedure.
4. Restore quota configuration only after understanding the root cause.
5. Verify `X-Quota-Remaining` behavior and audit records.

## Notification failure

1. Check provider credentials, endpoint reachability, and signing configuration.
2. Inspect `GET /api/v1/alerts/deliveries` and retry counts.
3. Trigger a controlled retry: `POST /api/v1/alerts/:id/deliveries/:channel/retry`.
4. Confirm deduplication and audit records.

## Compilation failure

1. Check the run state with `GET /api/v1/datasets/:id/compilation/runs`.
2. `422/42261` means the engine band does not support the requested artifact
   kind; on v1.0.0 use `wiki`.
3. Truncated artifacts usually mean the dataset compilation token budget is
   too small; validate on a small document before re-running the full set.
4. Contract-drill evidence stays mandatory when the engine version is outside
   the verified band.

## Change-event queue and freshness signals (v0.7.0)

These six alerts are the operator surface for the incremental-sync pipeline
(doc/306 P0a/P0b). They are grouped here rather than beside the other alerts in
the engineering docs because the procedures are operator-facing and this file is
the one that ships with the product.

Series and their meaning:

| Series | Question it answers |
| --- | --- |
| `ragflow_x_change_event_queue_depth{tenant_id,status}` | how many events sit in each status; `failed` is the dead letter |
| `ragflow_x_change_event_oldest_waiting_seconds{tenant_id}` | how long the oldest `pending`/`staged`/`failed` event has waited |
| `ragflow_x_change_event_worker_passes_total{result}` | did the settle pass run, and did it finish |
| `ragflow_x_change_event_settled_total{result}` | how many events ended as published / superseded / retried / dead_lettered |
| `ragflow_x_change_event_reconcile_orphans_total{kind}` | what the read-only sweep found, by orphan class |
| `ragflow_x_freshness_sources{tenant_id,dimension,state}` | sources per freshness dimension and state |
| `ragflow_x_freshness_coverage_ratio{tenant_id,dimension}` | fraction of sources with a known state on that dimension |
| `ragflow_x_freshness_overview_truncated{scope}` | 1 when the overview hit its dataset cap, so counts are a floor |

All of them are republished from the database every `metrics_refresh_sec`
(default 300s, `RGX_METRICS_REFRESH_SEC`). If `RGX_METRICS_ENABLED=false` or the
interval is 0, the gauges are absent and only the `absent()` arms of the two
liveness alerts fire — an instance that does not measure cannot report a clean
queue.

**A dead letter (`ChangeEventDeadLettersWaiting`).** The Worker retried five
times and stopped on purpose. Read the row (its `last_error`, its
`ledger_revision`), fix the cause, then requeue **with a reason** naming what
changed. Requeueing without a fix reproduces the same dead letter in about ten
seconds, and the reason is what tells the next reader why the sixth attempt was
worth making.

1. `GET /api/v1/datasets/{dataset_id}/change-events?status=failed` (or the
   workspace view `GET /api/v1/change-events?status=failed`) — the row carries
   `last_error`; `ledger_revision: null` means the event is not associated with
   any revision, not that it points at revision 0.
2. Fix the cause. An `acl_update` dead letter is expected before the ACL
   projection exists (P1a): it is routed, not projectable, so requeueing it
   without the projection only re-dead-letters it.
3. `POST /api/v1/datasets/{dataset_id}/change-events/{id}/requeue` with
   `{"reason": "..."}`. The workspace view is read-only: both verdicts hang off the
   dataset (one `execute document` door). `409/46002`
   means the row is no longer `failed` (someone else moved it) — re-read, do not
   retry blindly.
4. **The one that can never be fixed: dismiss it.**
   `POST /api/v1/datasets/{dataset_id}/change-events/{id}/dismiss` with the same
   `{"reason": "..."}`.
   A deleted source, a connector pointed at the wrong database, a change that
   never should have synced — these belong here, because leaving them in the
   dead-letter queue keeps `ChangeEventDeadLettersWaiting` lit over a remedy that
   does not exist. Dismissing is **terminal**: the event goes `failed → ignored`
   with `ignored_reason=dismissed`, the row stays readable under
   `?status=ignored`, and `last_error` is cleared — so *why* it failed lives only
   in the audit row you wrote (`dataset.change_event.dismissed`). `409/46003`
   means what `46002` means (the row is no longer `failed`) — re-read, do not
   retry blindly. A later change to the same source enqueues a **new** event:
   dismissing ends that change, not that object.

**A waiting age over an hour (`ChangeEventOldestWaiting`).** Compare with
`ChangeEventWorkerStalled` before doing anything: a fresh worker plus an ageing
queue means the events are genuinely blocked (a lease repeatedly lost, an engine
that will not verify), not that the loop died. Per-dataset detail is
`GET /api/v1/change-events`.

**The worker has not completed a pass (`ChangeEventWorkerStalled`, critical).**
The interval is 60s by default, so fifteen minutes is fifteen missed passes.
Check the log for `change event worker pass failed`, confirm the instance can
write `rgx_change_event`, and remember that a restart alone settles whatever the
previous process left leased — the worker's first action is a pass, not a tick.

**The orphan sweep has not completed (`ChangeEventReconcileStalled`).** The sweep
runs hourly and **never repairs** (a repair needs the P1b intent path).
`GET /api/v1/change-events/orphans` returns both classes with their own counts;
`kind` narrows the rows and never the `totals`. `reconcile_orphans_total == 0`
from a sweep that never ran is the ambiguous zero this alert removes.

**Coverage below half (`FreshnessCoverageLow`).** The three dimensions are
separate on purpose and are never averaged. `unknown` is the absence of a
reading: it is not a failure rate, and a dashboard that paints it green is the
defect the coverage ratio exists to prevent. Start with
`GET /api/v1/knowledge-freshness/overview` (per-dimension `coverage_pct` and the
`basis` it judged by), then
`GET /api/v1/datasets/{id}/freshness/sources` for the sources that are unknown.

**Truncated overview (`FreshnessOverviewTruncated`).** The overview walks at most
200 datasets per tenant per refresh. Above that cap every count is a lower
bound, so coverage reads low rather than high; per-tenant pages are unaffected
because they read their whole set and report their own truncation flags.

## Failure-drill evidence

Record each drill with:

- Trigger time and operator
- Fault injection method
- Expected fail-safe behavior
- Actual result
- Recovery time
- Audit and alert evidence
- Follow-up actions

Do not declare production operational acceptance complete without archived evidence.

## Orphan logical documents after a dataset delete (2026-12-16)

Deleting a dataset must take its logical documents with it. These are not history worth
keeping: every revision points at a document id inside the dataset and every read route
resolves that dataset first, so a surviving row answers 200 while its own `dataset_id`
answers 404. `doc/419` row 17 measured this on the 151 test deployment: 866 logical
documents pointed at 178 datasets that no longer existed, with zero revisions and zero
publish attempts — shells the delete never closed.

**New deletes no longer leave orphans.** `DeleteDataset` and the engine-side sweep
(`ReconcileExternalResources`, for a dataset the engine lost out of band) both remove
`rgx_logical_document` / `rgx_document_version` / `rgx_version_publish_attempt` in one
transaction, and the `dataset.delete` audit row carries `logical_documents` /
`document_versions` / `version_publish_attempts`. Both paths are patched on purpose: there
are two ways a link goes away, and fixing one is how the second copy survives.

**Existing rows are counted first and removed only on a human's word.** Read-only report:

```bash
go run ./cmd/orphan-documents -config config/config.yaml
```

It prints the orphan document count, their revisions and publish attempts, and each gone
dataset id with its document count. After reviewing that list and deciding to clean up,
pass **only ids named in the report** together with `--yes`:

```bash
go run ./cmd/orphan-documents -config config/config.yaml   --dataset-ids=<id from the report>,<id from the report> --yes
```

Three rules: `--yes` without `--dataset-ids` is an error (nothing is deleted by pattern); an
id that is not in the report is an error, not a delete, and each id is removed under the
tenant the report gives it; the delete is the same repository method the cascade uses
(`DeleteLogicalDocumentsByDataset`), so repeating it is a no-op.

**Pass criteria**: rerun the report — zero orphan documents; and
`GET /api/v1/logical-documents/{id}` answers 404 for a document of a deleted dataset.

## Knowledge asset change and lifecycle (E2, 2026-12-20)

### Retirement and retrieval blocking

- Retirement is always human-initiated: `POST /api/v1/knowledge-lifecycle/retirements` creates the retirement case and the `rgx_retrieval_control(blocked)` row in one transaction, then cleans up the engine-side asset asynchronously. Expiry/review only raises reminders; nothing retires automatically.
- Every retrieval entry point (chat, search, agent, knowledge strategy, reports, evidence preview, trial runs, evaluation executor and retrieval test) enforces retrieval controls before recall:
  - blocked asset: `403 / 42263` (`referenced asset is blocked by a lifecycle control`). Never bypass by deleting the control row, disabling the check or routing around it;
  - control table unreadable: `503 / 50300`, fail closed and restore database availability instead of retrying around the gate.
- Confirming retirement requires verified cleanup. Only after cleanup status is `verified` may an operator holding `confirm:own` move the case to `retired`. If cleanup fails, call `POST /api/v1/knowledge-lifecycle/retirements/:caseId/cleanup-retry`; never hand-edit the case to `retired`.
- Restoration must go through `POST /api/v1/knowledge-lifecycle/restorations`, creating a restore case that re-runs validation and the publication gate. Do not delete the blocking control row manually before confirmation.

### Version conflicts and approvals

- Every change-case write requires the current `expected_row_version`; a mismatch returns `409 / 41180`. Refresh and retry; never force-overwrite.
- Change-case approvals reuse the shared approval engine (`knowledge-change-case` object type); a case cannot enter `publish_pending` without approval. Publication reuses the existing publication gate and publish-attempt reconciliation: gate block `409 / 41194`, intent not open `409 / 41195`.
- Evaluation and publication gates stay separate. High-impact changes without evaluation coverage remain at validation and may add an evaluation run or record an explicit risk acceptance with a required reason (stored in audit and evidence snapshot).

## Knowledge quality layers and feedback loop (E3, 2026-12-20)

- `GET /api/v1/quality/layers` returns L1 knowledge quality, L2 retrieval/answer proxies, and L3 evaluation/evidence loop. Every metric carries an explicit numerator/denominator. A zero denominator or missing evidence returns `indeterminate` with a reason; never substitute `0`, a weighted composite score, or the legacy average-quality/low-quality fields.
- `GET /api/v1/datasets/:id/quality-gates` reports retrieval regression and answer regression separately; `skipped` (for example when answer regression or vector integrity is not enabled) is not a pass. Advisory acceptance is shown explicitly.
- Feedback closure: a badcase converted through `POST /api/v1/knowledge-ops/events/:id/to-eval-case` is desensitised and stays `draft` with `redaction_summary_json`. Only `POST /api/v1/eval-cases/:id/confirm` with an expected answer, keywords, or expected citation document ids moves it to confirmed; a missing answer/keyword/citation set answers `400 / 40090`.
- Judge protocols and calibrations are managed via `/api/v1/eval-judge/protocols` and `/api/v1/eval-judge/calibrations`. An inactive/expired protocol cannot accept calibration or be enabled (`409 / 41195`); when a judge protocol output schema is invalidated, the protocol is retired and its calibrations become `stale` — recalibrate before re-enabling.
- Change-case validation runs record `validation_eval_set_id` and `validation_wait_reason`; when evaluation readiness is incomplete the workflow stays `validation_pending` with an explicit wait reason instead of reporting a pass.
