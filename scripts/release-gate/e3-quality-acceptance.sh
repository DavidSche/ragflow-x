#!/usr/bin/env bash
# E3 knowledge quality, feedback evaluation and judge-governance acceptance runner
# (v0.7.7 / migrations 221-222).
#
# Every Go test builds its own fresh SQLite database and tenant, so a run is a
# clean-tenant run and is repeatable without touching a shared environment or 151.
# Set RGX_TEST_POSTGRES_DSN and RGX_TEST_MYSQL_DSN to exercise the dialect
# migration contracts; without them those subtests skip explicitly.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

echo "== service: three quality layers, bindings, badcase conversion, judge policy =="
go test ./internal/service \
  -run '^(TestQualityLayer|TestAnswerSnapshotBinding|TestConvertBadcase|TestEvalJudgeRegistry|TestQualityGate|TestKnowledgeValidationReturnsWait|TestSyncChangeCaseValidationRun)' \
  -count=1 -v -timeout 20m

echo "== handler: governance HTTP contracts =="
go test ./internal/handler \
  -run '^(TestKnowledgeGovernance|TestGatewayRoutesAdvertiseContractVersion)' \
  -count=1 -v -timeout 10m

echo "== router: resource registry and access contracts =="
go test ./internal/router \
  -run '^(TestAccessRulesHaveRegistryContracts|TestResourceRegistryActionsMatchRouteContracts|TestRegistryDeclaresEveryGrantedAction)' \
  -count=1 -v -timeout 10m

echo "== service: weekly sampling, semantic answer judge and weekly quality briefs =="
go test ./internal/service \
  -run '^(TestParseAnswerJudgeOutputContract|TestQualitySampling|TestWeeklyQualityReport|TestAnswerJudge)' \
  -count=1 -v -timeout 20m

echo "== db: migrations 221-222 sqlite + configured dialect contracts =="
go test ./internal/db \
  -run '^TestMigrationV22(1|2)' \
  -count=1 -v -timeout 10m

if [[ -z "${RGX_TEST_POSTGRES_DSN:-}" || -z "${RGX_TEST_MYSQL_DSN:-}" ]]; then
  echo "NOTE: PG/MySQL dialect tests skipped because RGX_TEST_POSTGRES_DSN/RGX_TEST_MYSQL_DSN is unset." >&2
fi
