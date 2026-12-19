.PHONY: setup frontend frontend-dev web-dev site site-preview build install build-dev docker-binary docker-image plugins lint-docker dev test lint format check check-vuln check-gosec check-setup check-install check-databases check-plugin-browser check-update-integration check-capacity check-test-contracts coverage coverage-all clean clean-cache
.PHONY: coverage-production coverage-development coverage-frontend coverage-databases coverage-merge
.PHONY: test-production test-development test-race-production test-race-development test-frontend check-static
.PHONY: test-race-shard

.DEFAULT_GOAL := setup
# CI already schedules independent runners. Local commands share one bounded pool.
LOCAL_CUSTOM_OVERRIDES := $(strip $(foreach name,GO_PACKAGES GO_COVER_PACKAGES GO_TEST GOCACHE GOPATH npm_config_cache DATABASE_COVERAGE_IMAGES DATABASE_COVERAGE_REPORT,$(if $(filter command override,$(origin $(name))),$(name))))
LOCAL_PARALLEL ?= $(if $(or $(filter true,$(CI)),$(LOCAL_CUSTOM_OVERRIDES)),0,1)
LOCAL_JOBS ?= auto
LOCAL_GOALS := check test test-production test-development test-race-production test-race-development test-frontend coverage coverage-all build build-dev lint check-static check-vuln check-gosec check-test-contracts
.PHONY: local-run $(addprefix build-,$(foreach stage,compile isolation scan,$(addprefix $(stage)-,production development)))

ifeq ($(LOCAL_PARALLEL),1)
$(LOCAL_GOALS): local-run
local-run:
	$(if $(LOCAL_CUSTOM_OVERRIDES),$(error Use LOCAL_PARALLEL=0 with custom suite or cache overrides: $(LOCAL_CUSTOM_OVERRIDES)))
	node web/scripts/local-verification-cli.mjs "$(LOCAL_JOBS)" $(filter $(LOCAL_GOALS),$(MAKECMDGOALS)) $(if $(filter install,$(MAKECMDGOALS)),build)
endif

# Resolve shared cache links so isolated workers use identical dependency paths.
export GOCACHE := $(or $(realpath $(CURDIR)/.cache/go-build),$(CURDIR)/.cache/go-build)
export GOPATH := $(or $(realpath $(CURDIR)/.cache/go),$(CURDIR)/.cache/go)
export npm_config_cache := $(or $(realpath $(CURDIR)/.cache/npm),$(CURDIR)/.cache/npm)
export CGO_ENABLED := 0
# Keep local verification bounded; operators may explicitly raise these limits.
export GOMAXPROCS ?= 2
export GOMEMLIMIT ?= 768MiB
export GOFLAGS ?= -p=1
export NODE_OPTIONS ?= --max-old-space-size=1536
export PATH := $(CURDIR)/.tools/bin:$(CURDIR)/.tools/go/bin:$(CURDIR)/.tools/node/bin:$(PATH)

GO_PACKAGES := ./bundled-plugins/... ./cmd/... ./internal/... ./pluginapi/... ./web ./scripts/check-databases ./scripts/coverage-go ./scripts/pack-plugin ./scripts/test-go ./tests/testdatabase ./tests/testsyscall ./tests/_go/internal/httpserver/integration ./tests/_go/scripts/check-plugin-browser/... ./tests/_go/scripts/setup
GO_TEST := go run ./scripts/test-go
GO_COVER_PACKAGES := ./bundled-plugins/...,./cmd/...,./internal/...,./pluginapi/...,./web
DATABASE_COVERAGE_IMAGES ?= postgres:18 mariadb:11.8 mysql:8.4
DATABASE_COVERAGE_REPORT ?= test-results/coverage/databases.json

GO_DEPENDENCY_COVERAGE := test-results/coverage/recovery-dependencies-production.out test-results/coverage/recovery-dependencies-development.out test-results/coverage/store-catalog-production.out test-results/coverage/store-catalog-development.out
GOVULNCHECK := go run golang.org/x/vuln/cmd/govulncheck@$(shell cat scripts/govulncheck.version)
DOCKER_PLATFORM ?= linux/amd64
DOCKER_IMAGE ?= piped:local
DATABASE_TEST_PARALLELISM ?= 1
export PIPED_BIN_PATH ?= /usr/local/lib/piped/piped
export PIPED_LINK_PATH ?= /usr/local/bin/piped

setup:
	sh scripts/setup.sh

frontend:
	npm --prefix web run build

ifneq ($(LOCAL_PARALLEL),1)
build: build-isolation-production build-scan-production
build-dev: build-isolation-development build-scan-development
endif

build-compile-production: frontend
	mkdir -p bin
	CGO_ENABLED=0 go build -buildvcs=false -trimpath -o bin/piped ./cmd/piped

build-isolation-production: build-compile-production
	npm --prefix web run check:production -- ../bin/piped

build-scan-production: build-compile-production
	$(GOVULNCHECK) -mode=binary bin/piped

install: build
	mkdir -p "$$(dirname "$${PIPED_BIN_PATH}")"
	install -m 755 bin/piped "$${PIPED_BIN_PATH}"
	ln -sfnT "$${PIPED_BIN_PATH}" "$${PIPED_LINK_PATH}"

docker-binary:
	docker buildx build --no-cache-filter checked --platform $(DOCKER_PLATFORM) --target binary --output type=local,dest=bin .

plugins:
	docker buildx build --platform $(DOCKER_PLATFORM) --target plugins --output type=local,dest=bin/plugins .

docker-image:
	docker buildx build --no-cache-filter checked --platform $(DOCKER_PLATFORM) --load --tag $(DOCKER_IMAGE) .

lint-docker:
	docker buildx build --check .

frontend-dev:
	npm --prefix web run build:development

web-dev:
	npm --prefix web run dev

site:
	npm --prefix web run site:build

site-preview: site
	npm --prefix web run site:preview

build-compile-development: frontend-dev
	mkdir -p bin
	CGO_ENABLED=0 go build -buildvcs=false -tags development -trimpath -o bin/piped-dev ./cmd/piped

build-isolation-development: build-compile-development
	npm --prefix web run check:development -- ../bin/piped-dev

build-scan-development: build-compile-development
	$(GOVULNCHECK) -mode=binary bin/piped-dev

dev: export PIPED_ENV_FILE ?= $(CURDIR)/.env
dev: frontend-dev
	CGO_ENABLED=0 go run -buildvcs=false -tags development ./cmd/piped --development --listen 127.0.0.1:8080 --public-url http://127.0.0.1:5173

ifneq ($(LOCAL_PARALLEL),1)
test-production: frontend
	CGO_ENABLED=0 $(GO_TEST) test $(GO_PACKAGES)

test-development: frontend
	CGO_ENABLED=0 $(GO_TEST) test -tags development $(GO_PACKAGES)

test-race-production: frontend
	CGO_ENABLED=1 $(GO_TEST) test -race -timeout=30m $(GO_PACKAGES)

test-race-development: frontend
	CGO_ENABLED=1 $(GO_TEST) test -tags development -race -timeout=30m $(GO_PACKAGES)

endif

test-race-shard: frontend
	CGO_ENABLED=1 node web/scripts/race-shards-cli.mjs "$(RACE_PROFILE)" "$(RACE_SHARD)" $(GO_PACKAGES)

ifneq ($(LOCAL_PARALLEL),1)
test-frontend: frontend
	npm --prefix web test

test: test-production test-development test-race-production test-race-development test-frontend

endif

coverage-production: frontend
	mkdir -p test-results/coverage
	PIPED_RECOVERY_DEPENDENCY_COVERAGE_PROFILE=$(CURDIR)/test-results/coverage/recovery-dependencies-production.out PIPED_STORE_CATALOG_COVERAGE_PROFILE=$(CURDIR)/test-results/coverage/store-catalog-production.out PIPED_WASI_COVERAGE_PROFILE=$(CURDIR)/test-results/coverage/sdk-wasi-production.out CGO_ENABLED=0 $(GO_TEST) test -count=1 -coverpkg=$(GO_COVER_PACKAGES) -coverprofile=test-results/coverage/go-production.out $(GO_PACKAGES)
	go tool cover -func=test-results/coverage/go-production.out > test-results/coverage/go-production.txt

coverage-development: frontend
	mkdir -p test-results/coverage
	PIPED_RECOVERY_DEPENDENCY_COVERAGE_PROFILE=$(CURDIR)/test-results/coverage/recovery-dependencies-development.out PIPED_STORE_CATALOG_COVERAGE_PROFILE=$(CURDIR)/test-results/coverage/store-catalog-development.out PIPED_WASI_COVERAGE_PROFILE=$(CURDIR)/test-results/coverage/sdk-wasi-development.out CGO_ENABLED=0 $(GO_TEST) test -count=1 -tags development -coverpkg=$(GO_COVER_PACKAGES) -coverprofile=test-results/coverage/go-development.out $(GO_PACKAGES)
	go tool cover -func=test-results/coverage/go-development.out > test-results/coverage/go-development.txt

coverage-frontend: frontend
	npm --prefix web run test:coverage

ifneq ($(LOCAL_PARALLEL),1)
coverage: coverage-production coverage-development coverage-frontend
	go run ./scripts/coverage-go -output test-results/coverage/go-all.out test-results/coverage/go-production.out test-results/coverage/go-development.out test-results/coverage/sdk-wasi-production.out test-results/coverage/sdk-wasi-development.out $(GO_DEPENDENCY_COVERAGE)
	go tool cover -func=test-results/coverage/go-all.out > test-results/coverage/go-all.txt

endif

coverage-databases: frontend
	go run ./scripts/check-databases --memory 2g --database-packages --parallel $(DATABASE_TEST_PARALLELISM) --coverage-dir test-results/coverage/databases --report $(DATABASE_COVERAGE_REPORT) $(DATABASE_COVERAGE_IMAGES)

coverage-merge:
	go run ./scripts/coverage-go -require-complete -output test-results/coverage/go-all.out test-results/coverage/go-production.out test-results/coverage/go-development.out \
		test-results/coverage/sdk-wasi-production.out test-results/coverage/sdk-wasi-development.out \
		test-results/coverage/databases/postgres-18-production.out test-results/coverage/databases/postgres-18-development.out \
		test-results/coverage/databases/mariadb-11.8-production.out test-results/coverage/databases/mariadb-11.8-development.out \
		test-results/coverage/databases/mysql-8.4-production.out test-results/coverage/databases/mysql-8.4-development.out $(GO_DEPENDENCY_COVERAGE)
	go tool cover -func=test-results/coverage/go-all.out > test-results/coverage/go-all.txt

ifneq ($(LOCAL_PARALLEL),1)
coverage-all: coverage
	$(MAKE) coverage-databases
	$(MAKE) coverage-merge

lint:
	shellcheck install.sh scripts/*.sh
	@test -z "$$(gofmt -l bundled-plugins cmd internal pluginapi web/embed.go scripts tests)" || (gofmt -l bundled-plugins cmd internal pluginapi web/embed.go scripts tests; exit 1)
	CGO_ENABLED=0 $(GO_TEST) vet $(GO_PACKAGES)
	CGO_ENABLED=0 $(GO_TEST) vet -tags development $(GO_PACKAGES)
	npm --prefix web run lint
	npm --prefix web run format:check
	npm --prefix web exec -- eslint --config web/eslint.config.js internal/httpserver/plugin-bridge.js tests/_go/scripts/check-plugin-browser
	npm --prefix web exec -- prettier --config web/.prettierrc.json --check bundled-plugins internal/httpserver/plugin-bridge.js tests/_go/scripts/check-plugin-browser

endif

format:
	gofmt -w bundled-plugins cmd internal pluginapi web/embed.go scripts tests
	npm --prefix web run format
	npm --prefix web exec -- prettier --config web/.prettierrc.json --write bundled-plugins internal/httpserver/plugin-bridge.js tests/_go/scripts/check-plugin-browser

ifneq ($(LOCAL_PARALLEL),1)
check-vuln: frontend
	npm --prefix web audit --audit-level=high
	$(GO_TEST) --source-tree run golang.org/x/vuln/cmd/govulncheck@$(shell cat scripts/govulncheck.version) -test $(GO_PACKAGES)
	$(GO_TEST) --source-tree run golang.org/x/vuln/cmd/govulncheck@$(shell cat scripts/govulncheck.version) -test -tags development $(GO_PACKAGES)

check-gosec: frontend
	sh scripts/check-gosec.sh

check-static: lint check-vuln check-gosec check-test-contracts
	npm --prefix web run check:production
	npm --prefix web run check:tooling

check: lint test check-static

endif

check-databases: frontend
	go run ./scripts/check-databases --memory 2g --parallel $(DATABASE_TEST_PARALLELISM)

check-plugin-browser: frontend
	PIPED_PLUGIN_BROWSER_CONTAINER_TESTS=1 PIPED_PLUGIN_BROWSER_REPORT=test-results/plugin-native-browser.json $(GO_TEST) test -v -count=1 -timeout 10m ./tests/_go/scripts/check-plugin-browser

check-update-integration: docker-image
	PIPED_UPDATE_DOCKER_TESTS=1 PIPED_UPDATE_COMPOSE_TESTS=1 PIPED_UPDATE_COMPANION_TESTS=1 $(GO_TEST) test -v -count=1 -timeout 30m -run '^(TestDockerUpdateRecreatesRealContainerAndRestoresFailedCandidate|TestComposeUIUpdateAndRollbackSurviveRealReconciliation|TestCompanionUpdatesEntireDeploymentFromTheRealUIEndpoint|TestNativeUIUpdatesRefreshBothProcessesTwiceAndRollbackFailedSupervisor|TestComposeStopDrainsActiveWorkBeforeSlowDatabaseClose)$$' ./internal/update

check-capacity: frontend docker-image
	PIPED_OUTPUT_IO_REPORT=$(CURDIR)/test-results/output-io.json PIPED_DISK_FULL_TESTS=1 $(GO_TEST) test -v -count=1 -timeout 5m -run '^(TestOutputCommitMeasurementPreservesEveryAcknowledgedPacket|TestDiskFullPreservesAcknowledgedOutputAndAllowsRecovery)$$' ./internal/store
	PIPED_CAPACITY_SOAK_TESTS=1 PIPED_CAPACITY_SOAK_SECONDS="$${PIPED_CAPACITY_SOAK_SECONDS:-300}" $(GO_TEST) test -v -count=1 -timeout 70m -run '^TestSupportedWorkloadCapacitySoak$$' ./internal/update

ifneq ($(LOCAL_PARALLEL),1)
check-test-contracts: frontend
	node web/scripts/check-test-contracts.mjs

endif

check-setup:
	PIPED_SETUP_CONTAINER_TESTS=1 $(GO_TEST) test -v -parallel 2 -timeout 90m -run '^TestSetupContainers$$' ./tests/_go/scripts/setup

check-install:
	PIPED_INSTALL_CONTAINER_TESTS=1 npm --prefix web test -- tests/scripts/install-containers.test.js

clean:
	rm -rf bin web/dist web/dist-site

clean-cache:
	@if [ -d .cache ] && [ ! -L .cache ]; then chmod -R u+w .cache; fi
	rm -rf .cache
