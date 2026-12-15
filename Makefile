# ragflow-x Makefile — common development commands
# Run `make help` to see available targets.

.PHONY: help build assert-build-tree build-server build-web dev dev-web tidy check \
        start start-local stop status restart \
        test test-v test-p0 test-contract test-race test-coverage test-frontend-coverage test-frontend-coverage-report \
        test-d1-freeze test-integration test-pg-contract test-pg-release-rollback test-operational-contracts test-warning-contracts test-e2e test-quality-report test-changed-coverage test-coverage-trend test-query-plan-trend test-flake-report test-governance-report check-nightly check-release lint vet check-gorm-builders typecheck clean \
        release-gate gate-static gate-docs gate-live gate-dry-run clean-clone clean-clone-selftest \
        doc-present doc-present-selftest clean-clone-docs \
        docker-build docker-up docker-down docker-log docker-ps docker-config

# ─── Platform detection ───────────────────────────────────────────────
ifeq ($(OS),Windows_NT)
  PS     := powershell -NoProfile -ExecutionPolicy Bypass -File
  SCRIPT_EXT := .ps1
else
  SCRIPT_EXT := .sh
  # Recipes rely on bash-only features (e.g. `set -o pipefail`); on Ubuntu
  # the sh default is dash which rejects them.
  SHELL := /bin/bash
endif

SCRIPTS := scripts

FLAKE_INPUTS ?= -input test-results/go-test.json -input test-results/vitest.json -input test-results/playwright.json
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null)

# ─── Default target ──────────────────────────────────────────────────
help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

# ─── Build ───────────────────────────────────────────────────────────
# `go build ./...` walks the tree and cannot see .gitignore; a stray extraction
# under test-results/ is then reported as a compile error (doc/339 N-01).
assert-build-tree: ## Refuse to build when an output dir hides Go source
	@bash $(SCRIPTS)/assert-build-tree.sh

build: assert-build-tree ## Build all Go packages
	go build ./...

build-server: ## Build server binary
	go build -o bin/ragflow-x ./cmd/server/

build-web: ## Build frontend (tsc + vite)
	cd web && npm run build

# ─── Dev ─────────────────────────────────────────────────────────────
dev: ## Run Go server in debug mode
	go run ./cmd/server/

dev-web: ## Run frontend dev server
	cd web && npm run dev

# ─── Service lifecycle (background daemon) ───────────────────────────
ifeq ($(OS),Windows_NT)
start: ## Start server (default config/config.yaml)
	@$(PS) $(SCRIPTS)/start$(SCRIPT_EXT)

start-local: ## Start server with local sqlite + mock RAGFlow
	@$(PS) $(SCRIPTS)/start$(SCRIPT_EXT) -Local

stop: ## Stop server
	@$(PS) $(SCRIPTS)/stop$(SCRIPT_EXT)

status: ## Show server status
	@$(PS) $(SCRIPTS)/status$(SCRIPT_EXT)
else
start: ## Start server (default config/config.yaml)
	@bash $(SCRIPTS)/start$(SCRIPT_EXT)

start-local: ## Start server with local sqlite + mock RAGFlow
	@bash $(SCRIPTS)/start$(SCRIPT_EXT) -Local

stop: ## Stop server
	@bash $(SCRIPTS)/stop$(SCRIPT_EXT)

status: ## Show server status
	@bash $(SCRIPTS)/status$(SCRIPT_EXT)
endif

restart: stop start ## Restart server

# ─── Test ────────────────────────────────────────────────────────────
test: ## Run all Go unit tests
	go test -count=1 -shuffle=on ./...

test-v: ## Run all Go tests (verbose)
	go test -v -count=1 -shuffle=on ./...

test-integration: ## Run tests with PostgreSQL (set RGX_TEST_POSTGRES_DSN; optional PostgreSQL/MySQL admin DSNs run SQL Tool integration)
	go test -v -count=1 -shuffle=on -tags=integration ./...

test-pg-contract: ## Run internal/db PG contract tests against a disposable rgx_freeze_contract_* database (set RGX_TEST_POSTGRES_DSN)
	go run ./cmd/testcontract-pg

test-pg-contract-keep: ## Same as test-pg-contract but keeps the disposable database for debugging
	go run ./cmd/testcontract-pg -keep

test-pg-release-rollback: ## Run pg_dump/pg_restore release rollback contract (set RGX_TEST_POSTGRES_DSN)
	go run ./cmd/testcontract-pg -run '^TestPostgresReleaseRollbackContract$$' -timeout 10m

test-p0: ## Run P0 scenario regressions selected by TestP0_ naming
	go test -v -timeout 20m -count=1 -shuffle=on -run '^TestP0_' ./...

test-contract: ## Run API, provider, repository, and streaming contract tests
	go test -v -timeout 20m -count=1 -shuffle=on -run '^Test.*\(Contract\)$$|^TestContract|^TestP0_' ./internal/handler/... ./internal/provider/... ./internal/repository/... ./internal/service/... ./internal/testquality/...

test-operational-contracts: ## Validate alert rules and PostgreSQL operational query plans
	go test -count=1 -run '^TestOBS_003_PrometheusAlertRulesMatchOperationalThresholds$$' ./internal/obs
	go test -count=1 -run '^TestP0_PG_014_PostgresOperationalQueriesUsePartialIndexes$$|^TestP0_PG_015_PostgresOperationalQueriesRemainIndexedAtTenTimesScale$$' ./internal/repository

test-warning-contracts: ## Run opt-in capacity probes that report regressions without blocking merge
	RGX_QUERY_PLAN_100X_ENABLED=true go test -count=1 -run '^TestP1_PG_016_PostgresOperationalIndexSelectionAtHundredTimesScale$$' ./internal/repository

test-race: ## Run the full backend suite with race detection
	CGO_ENABLED=1 go test -race -timeout 50m -count=1 -shuffle=on ./...

test-coverage: ## Generate Go coverage profile
	@mkdir -p test-results
	set -o pipefail; \
	go test -timeout 30m -json -count=1 -shuffle=on -coverpkg=./... -coverprofile=test-results/go-coverage.out -covermode=atomic ./... | tee test-results/go-test.json
	go tool cover -html=test-results/go-coverage.out -o test-results/go-coverage.html

test-frontend-coverage: ## Generate frontend coverage report
	cd web && npm run test:coverage

test-frontend-coverage-report: ## Generate full-source frontend coverage for changed-line attribution
	cd web && npm run test:coverage:report

test-e2e: ## Run browser E2E smoke tests
	cd web && npm run test:e2e

test-d1-freeze: ## Verify the frozen D1 regression manifest contract (doc/227 C4.1)
	go test -count=1 -run '^TestD1' ./internal/testquality

test-quality-report: ## Write machine-readable scenario governance report
	go run ./cmd/testquality-report -catalogue internal/testquality/testdata/scenario_catalogue.json -output test-results/scenario-quality-report.json

test-changed-coverage: test-frontend-coverage-report ## Evaluate Changed Lines Coverage against P0/P1 thresholds
	go run ./cmd/testquality-report -changed-coverage \
		-catalogue internal/testquality/testdata/scenario_catalogue.json \
		-output test-results/scenario-quality-report-changed.json \
		-base-ref origin/main \
		-go-coverage test-results/go-coverage.out \
		-frontend-coverage web/coverage-report/coverage-report-final.json

test-flake-report: ## Evaluate P0/P1 active flake evidence
	@if [ -z "$(FLAKE_INPUTS)" ]; then \
		echo "FLAKE_INPUTS is required for test-flake-report"; \
		exit 1; \
	fi
	go run ./cmd/testquality-flake \
		-catalogue internal/testquality/testdata/scenario_catalogue.json \
		-output test-results/flake-report.json \
		$(FLAKE_INPUTS)

test-coverage-trend: ## Generate package and frontend statement coverage trend
	go run ./cmd/testquality-coverage-trend \
		-repository . \
		-go-coverage test-results/go-coverage.out \
		-frontend-coverage web/coverage/coverage-final.json \
		-targets internal/testquality/testdata/coverage_targets.json \
		-output test-results/coverage-trend.json \
		-previous internal/testquality/testdata/coverage_trend_baseline.json \
		-history test-results/coverage-trend-history.json

test-query-plan-trend: ## Generate cross-run PostgreSQL query plan runtime trend
	go run ./cmd/testquality-query-plan-trend \
		-report-1x test-results/postgres-query-plan-report-1x.json \
		-report-10x test-results/postgres-query-plan-report-10x.json \
		-report-100x test-results/postgres-query-plan-report-100x.json \
		-output test-results/query-plan-trend.json \
		-history test-results/query-plan-trend-history.json \
		-commit "$(COMMIT)"

test-governance-report: ## Merge catalogue, coverage, flake, runtime, and mutation evidence
	go run ./cmd/testquality-governance \
		-catalogue internal/testquality/testdata/scenario_catalogue.json \
		-flake-report test-results/flake-report.json \
		-changed-coverage test-results/scenario-quality-report-changed.json \
		-coverage-trend test-results/coverage-trend.json \
		-query-plan-trend test-results/query-plan-trend.json \
		-mutation-evidence internal/testquality/testdata/mutation_sample.json \
		-output test-results/governance-report.json

check-nightly: ## Run nightly quality gate
	$(MAKE) vet build test test-integration test-race test-coverage test-frontend-coverage test-changed-coverage test-coverage-trend test-query-plan-trend test-flake-report test-governance-report test-e2e

check-release: ## Run release-candidate quality gate
	$(MAKE) lint check test-integration test-race test-coverage test-frontend-coverage test-e2e deploy-drill

# The release gate is the authoritative "may this tree ship?" command
# (scripts/release-gate.sh). `check-release` above is the older, broader drill;
# a tag push is gated on the gate's report by scripts/git-hooks/pre-push.
PARALLEL ?= 6

release-gate: ## Run the full pre-release gate (static+build+live); needs VERSION=v0.6.5
	@test -n "$(VERSION)" || { echo "usage: make release-gate VERSION=v0.6.5" >&2; exit 2; }
	bash $(SCRIPTS)/release-gate.sh --tier all --version $(VERSION) --parallel $(PARALLEL)

gate-static: ## Run the static tier of the release gate (any machine, CI-safe)
	bash $(SCRIPTS)/release-gate.sh --tier static --parallel $(PARALLEL)

# The document rows (s13/s14/s15/s17/s18/s19/s21/s23/s24/s37) are a tier of their own and are
# NOT part of `--tier all`: every one of them opens a file under `doc/`, and .gitignore keeps
# nearly all of `doc/` out of the index — a release must not depend on a file the commit does
# not carry (2026-12-15: a checkout without `doc/` turned a release run into a report about
# documents it could not open). Run them here, on a machine that has the documents.
gate-docs: ## Run the doc-reading rows (needs doc/develop + doc/specification in this tree)
	bash $(SCRIPTS)/release-gate.sh --tier docs --parallel $(PARALLEL)

gate-live: ## Verify a running deployment (needs RGX_BASE + RGX_USER/RGX_PASSWORD)
	bash $(SCRIPTS)/release-gate.sh --tier live

gate-dry-run: ## Run every tier on the current tree (never releasable)
	bash $(SCRIPTS)/release-gate.sh --tier all --label "dry run, not a release" --parallel $(PARALLEL)

# "It also passes in a fresh clone" used to be done by hand: worktree, copy doc/, remember
# which directory name a test wanted. doc/ is gitignored, so CI can only ever see the half
# without it; this is the half with it (doc/304 §7 item 38).
clean-clone: ## Run the static gate in a fresh worktree (frontend rows skipped: no node_modules)
	bash $(SCRIPTS)/release-gate/clean-clone.sh

clean-clone-docs: ## Same, but copy doc/ and run the docs tier instead of the static one
	bash $(SCRIPTS)/release-gate/clean-clone.sh --docs

clean-clone-selftest: ## Prove clean-clone.sh reads the worktree it built, not your dirty tree
	bash $(SCRIPTS)/release-gate/clean-clone.sh --selftest

doc-present: ## Prove the doc rows really run in a checkout that carries doc/ (item 39, ~2.5 min)
	bash $(SCRIPTS)/release-gate/doc-present.sh

doc-present-selftest: ## Prove that row can be red (doc/ removed from the worktree; a `doc` marker dropped)
	bash $(SCRIPTS)/release-gate/doc-present.sh --selftest

deploy-drill: ## Run deployment readiness drill and write reports
	go run ./cmd/deploy-drill --config config/config.yaml --base-url http://localhost:9191 --output doc/deployment/drill

deploy-drill-production: ## Run deployment drill including production security baseline
	go run ./cmd/deploy-drill --config config/config.yaml --base-url http://localhost:9191 --output doc/deployment/drill --security-baseline

release-drill: ## Rehearse release packaging locally (make release-drill VERSION=v0.2.0-drill)
	bash $(SCRIPTS)/release-drill.sh $(VERSION)

# ─── Lint & Vet ──────────────────────────────────────────────────────
lint: ## Run golangci-lint
	golangci-lint run ./...

vet: assert-build-tree ## Run go vet
	go vet ./...

# A count and a read that share one GORM builder must not carry Group/Select/Distinct/
# Having/Unscoped: the read inherits the count's clause and PostgreSQL rejects or
# mis-reads it (the 2026-11 knowledge-ops 500). Sibling of the PG contract tests, but
# static, so it fails before the code reaches a database.
check-gorm-builders: ## Flag count/read builders shared with a grouping or projection clause
	go run ./cmd/gormguard ./internal

# ─── Typecheck ───────────────────────────────────────────────────────
typecheck: ## Typecheck frontend
	cd web && npm run typecheck

# ─── Check (all-in-one) ─────────────────────────────────────────────
check: vet check-gorm-builders build test typecheck test-operational-contracts ## Run vet + gorm builder guard + build + test + typecheck + operational contracts

# ─── Dependency management ───────────────────────────────────────────
tidy: ## Run go mod tidy
	go mod tidy

# ─── Clean ───────────────────────────────────────────────────────────
clean: ## Remove build artifacts
	rm -rf bin/ dist/ web/dist/ run/ logs/

# ─── Docker / Compose ────────────────────────────────────────────────
docker-build: ## Build the server image with docker compose
	docker compose -f docker/docker-compose.yml build

docker-up: ## Start the stack (postgres + redis + ragflow-x)
	docker compose -f docker/docker-compose.yml up -d

docker-down: ## Stop the stack (keep volumes)
	docker compose -f docker/docker-compose.yml down

docker-log: ## Tail ragflow-x logs
	docker compose -f docker/docker-compose.yml logs -f ragflow-x

docker-ps: ## Show stack status
	docker compose -f docker/docker-compose.yml ps

docker-config: ## Validate the compose file
	docker compose -f docker/docker-compose.yml config

# OpenAPI / Swagger
# The generator version, the flags and the file set live in ONE place now:
# scripts/release-gate/openapi.sh. That script is also the release-gate row
# (s25.openapi-freshness, doc/310 §12.2), so `make swagger-check` and the gate
# cannot disagree about what "fresh" means — two copies of a generator
# invocation is exactly how artifacts and the recipe drift apart.

swagger:
	bash scripts/release-gate/openapi.sh gen internal/docs

swagger-check:
	bash scripts/release-gate/openapi.sh check

# The hand-out-able reference: rendered from internal/docs/swagger.json (the bytes the
# binary serves), tracked under doc/specification/api/, and checked byte-for-byte by
# s28.api-doc. `make api` is the one command a handler change has to remember:
# regenerate the spec, then re-render the document, then look at the coverage line.
api-doc:
	bash scripts/release-gate/api-doc.sh gen

api-doc-check:
	bash scripts/release-gate/api-doc.sh

# One command for "I changed a route": the three artifacts, the document, and the
# annotation ratchet (s29 refuses a new endpoint that has no contract).
api: swagger api-doc
	@python scripts/release-gate/openapi_annotations.py --write-baseline
	@python scripts/release-gate/openapi_annotations.py --check

# What a release package promises (s30, doc/304 §4 E163): the index bytes, the packaged
# `api/openapi-<version>.{json,yaml}`, and the bytes embedded in the binary are the same
# bytes. Runs the same assertions the release job does, on a binary built here.
release-spec:
	bash scripts/release/spec-artifact.sh gate
# What a container user gets (s31, doc/304 §4 E164): the release job's docker build compiles
# a SECOND binary, so the three equations above say nothing about it. Start the image with a
# controlled config and compare the bytes it SERVES (HTTP, not a file inside the image).
# Host note: this needs RGX_IMAGE_SPEC_GOPROXY=https://goproxy.cn,direct behind the GFW.
release-image-spec:
	bash scripts/release/image-spec.sh gate

