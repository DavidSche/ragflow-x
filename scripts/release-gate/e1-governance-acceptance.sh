#!/usr/bin/env bash
# E1 knowledge-governance acceptance runner (v0.7.7 / migration 219).
#
# Each Go test creates its own fresh SQLite database and tenant(s), so every run is a
# clean-tenant run and can be repeated without touching a shared environment or 151.
# Set RGX_TEST_POSTGRES_DSN and RGX_TEST_MYSQL_DSN to exercise the dialect migration
# tests; without them those subtests skip (SQLite still runs).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

echo "== service: formal acceptance A/B/C/D + base governance/egress checks =="
go test ./internal/service \
  -run '^(TestE1T7Acceptance|TestGovernance|TestReviewRuntime|TestEgressGate|TestSensitivity)' \
  -count=1 -v -timeout 20m

echo "== handler: governance HTTP contracts (versioning, permissions, read-only 360) =="
go test ./internal/handler \
  -run '^TestKnowledgeGovernance' \
  -count=1 -v -timeout 10m

echo "== db: migration 219 sqlite + configured dialect contracts =="
go test ./internal/db \
  -run '^TestMigrationV219' \
  -count=1 -v -timeout 10m

if [[ -z "${RGX_TEST_POSTGRES_DSN:-}" || -z "${RGX_TEST_MYSQL_DSN:-}" ]]; then
  echo "NOTE: PG/MySQL dialect tests skipped because RGX_TEST_POSTGRES_DSN/RGX_TEST_MYSQL_DSN is unset." >&2
fi
