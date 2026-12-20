#!/usr/bin/env bash
# E2 knowledge asset change & lifecycle acceptance runner (v0.7.7 / migration 220).
#
# Every Go test builds its own fresh SQLite database and tenant, so a run is a
# clean-tenant run and is repeatable without touching a shared environment or 151.
# Set RGX_TEST_POSTGRES_DSN and RGX_TEST_MYSQL_DSN to exercise the dialect
# migration contracts; without them those subtests skip explicitly.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

echo "== service: lifecycle states, CAS, restore, retirement controls, impact/supersedes =="
go test ./internal/service \
  -run '^(TestKnowledgeLifecycle|TestKnowledgeImpact|TestKnowledgeChangeCaseDetail|TestDuplicateCandidateSupersedes|TestKnowledgeChangeCaseTransitionsNotify)' \
  -count=1 -v -timeout 20m

echo "== handler: governance HTTP contracts =="
go test ./internal/handler \
  -run '^TestKnowledgeGovernance' \
  -count=1 -v -timeout 10m

echo "== db: migration 220 sqlite + configured dialect contracts =="
go test ./internal/db \
  -run '^TestMigrationV220' \
  -count=1 -v -timeout 10m

if [[ -z "${RGX_TEST_POSTGRES_DSN:-}" || -z "${RGX_TEST_MYSQL_DSN:-}" ]]; then
  echo "NOTE: PG/MySQL dialect tests skipped because RGX_TEST_POSTGRES_DSN/RGX_TEST_MYSQL_DSN is unset." >&2
fi
