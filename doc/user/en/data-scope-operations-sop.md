# DataScope Runtime Mode, Restricted Mode and Diagnostics SOP

> Applies to: RAGFlow-X v0.7.8 (schema migration v235 and later) | Updated: 2026-12-31 | Roles: `platform_admin` / `tenant_admin`

## 1. Purpose and boundary

Once activated, a tenant has exactly two persisted DataScope modes: `enforcing` (default) and `restricted`. There is **no** "turn off DataScope" switch. When the authorization kernel fails, policy versions diverge, or data scope may be too permissive, enter `restricted` instead of disabling checks.

- `restricted` refuses business access at three layers: authorization evaluation, passthrough eligibility and authorization-projection sealing; the metadata-only diagnostics channel stays available.
- `restricted` never reads or returns business content. `GET /api/v1/data-scope/diagnostics` reports mode, policy version, counts and retention only, with `no_business_content: true`.
- `emergency_exception` is a derived effective mode, not a persisted mode. It auto-expires without a cleanup job and requires the approval request plus two-person control; it cannot be written by a single operator.
- Entering and exiting a mode increments `policy_version` in the same transaction, invalidating old authorization projections and turn evidence.

## 2. Read current state

```http
GET /api/v1/data-scope/diagnostics
Authorization: Bearer <token>
```

Key fields:

| Field | Meaning |
| --- | --- |
| `activated` / `pre_activation` | Whether DataScope is activated; an unactivated tenant is a compatibility window, not `enforcing` |
| `persisted_mode` | Persisted mode: `enforcing` or `restricted` |
| `effective_mode` | Effective mode, possibly `emergency_exception` or `pre_activation` |
| `policy_version` | Current policy version; every fact/relation/mode write bumps it |
| `restricted` / `restricted_reason_present` | Whether restricted mode is on and a reason was recorded (the reason text is not returned) |
| `active_emergency_exceptions` | Active exception scopes and expiry |
| `last_audit_seq` / `last_audit_at` | Latest audit sequence and time |

## 3. Enter restricted mode (incident containment)

Read the current `policy_version` from diagnostics and prepare an incident reason (≤512 characters).

```http
PUT /api/v1/data-scope/mode
Content-Type: application/json
Authorization: Bearer <token>

{
  "mode": "restricted",
  "reason": "incident-2026-1225: authorization kernel failure, pause business access",
  "expected_policy_version": 17
}
```

- Returns the new `mode` and incremented `policy_version`.
- A stale `expected_policy_version` returns `409 41302`; re-read diagnostics and resubmit instead of retrying blindly.
- Entering is idempotent; repeated entries do not bump the version again.
- Entering appends audit event `data_scope.restricted_mode_entered` (source `data_scope.mode`) and emits a `critical` alert `data_scope.restricted_mode.entered`.

## 4. Exit restricted mode (recovery precheck)

Exiting requires recovery precheck evidence (≤1024 characters), a reason and the current policy version:

```http
PUT /api/v1/data-scope/mode
Content-Type: application/json
Authorization: Bearer <token>

{
  "mode": "enforcing",
  "reason": "root cause fixed and reviewed",
  "precheck_evidence": "checklist: auth-kernel-ok; policy-version-consistent; pending-approvals-reviewed; smoke-tests-passed",
  "expected_policy_version": 18
}
```

- Omitting `reason` or `precheck_evidence` returns `400 40000`.
- Exiting appends `data_scope.restricted_mode_exited` and emits an `info` alert `data_scope.restricted_mode.exited` carrying `precheck_evidence` in its fields.
- Old projections remain unusable after exit; business requests evaluate and seal new projections under the new version.

## 5. Emergency exceptions

For temporary access, submit `POST /api/v1/data-scope/emergency-exception-requests` with object `scopeType|scopeID`. Requirements:

- Scope must be `tenant` or narrower, approved through the shared approval engine with two-person control;
- Expiry must be in the future;
- Approval appends `data_scope.emergency_exception_created` and emits a `critical` alert;
- An exception does not disable fail-closed rules and does not bypass `restricted` mode's passthrough refusal; exit restricted mode explicitly before restoring traffic.

## 6. Release acceptance: pre-activation window and unactivated tenants

Before a production release, run the read-only checklist over every active workspace tenant's DataScope state:

```bash
data-scope-release-check --dsn "<read-only connection string>" \
  [--owner "<pre-activation window owner>" --deadline "<RFC3339 deadline>"] \
  --receipt "<output JSON path>"
```

- The command runs in a read-only transaction and reads tenant/DataScope metadata only, never business content.
- If any tenant is unactivated (`pre_activation`), restricted, or past its pre-activation deadline, it exits `1` and lists them; it exits `0` only when every active workspace tenant is activated and not restricted; with no active workspace tenants it exits `3`, which is not a pass.
- An approved persisted pre-activation window (shared approval object `data-scope-pre-activation`, action `exception`, bound to `pre_activation|<tenant ID>`) takes precedence over CLI flags; the checklist and receipt record the approved owner, deadline and approval ID. Declaring the window does not activate the tenant: it remains `pre_activation` and continues to block release acceptance.
- Unactivated tenants without an approved window require both `--owner` and `--deadline` or the command refuses to run; a persisted window with missing fields is also rejected instead of being mixed with CLI flags. An expired pre-activation window is blocking, and an exceptional extension must be approved and recorded before the release acceptance evidence is updated.
- `--receipt` writes JSON exclusively (version `rgx.data_scope.releasecheck/1`) and never overwrites an existing file, keeping each release-acceptance evidence file independent.

## 7. Troubleshooting order

1. Read diagnostics and confirm `effective_mode`, `policy_version` and `restricted`.
2. Inspect recent audit events and alerts to separate mode changes, fact changes and relation degradation.
3. Projection/passthrough refusals are `403 41312` / `41314`; missing state is `403 41301`; version races are `409 41302`.
4. Keep `restricted` until the root cause is fixed; then exit with `precheck_evidence` and observe recovery.
5. Retention: the 365-day audit, 90-day facts/emergency-exception purge and 90-day decision windows are minimum retention/reconstructability windows. Audit events and decision explanations are kept append-only long-term and are never physically deleted or archived; background cleanup removes only expired grant facts, never audit-chain events or decision explanations.
