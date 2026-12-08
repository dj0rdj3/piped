.PHONY: setup frontend frontend-dev web-dev site site-preview build install build-dev docker-binary docker-image plugins lint-docker dev test lint format check check-vuln check-gosec check-setup check-databases check-plugin-browser check-test-contracts coverage coverage-all clean clean-cache

export GOCACHE := $(CURDIR)/.cache/go-build
export GOPATH := $(CURDIR)/.cache/go
export npm_config_cache := $(CURDIR)/.cache/npm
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
GOVULNCHECK := go run golang.org/x/vuln/cmd/govulncheck@$(shell cat scripts/govulncheck.version)
DOCKER_PLATFORM ?= linux/amd64
DOCKER_IMAGE ?= piped:local
export PIPED_BIN_PATH ?= /usr/local/bin/piped

setup:
	sh scripts/setup.sh

frontend:
	npm --prefix web run build

build: frontend
	mkdir -p bin
	CGO_ENABLED=0 go build -buildvcs=false -trimpath -o bin/piped ./cmd/piped
	npm --prefix web run check:production -- ../bin/piped
	$(GOVULNCHECK) -mode=binary bin/piped

install: build
	install -m 755 bin/piped "$${PIPED_BIN_PATH}"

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

build-dev: frontend-dev
	mkdir -p bin
	CGO_ENABLED=0 go build -buildvcs=false -tags development -trimpath -o bin/piped-dev ./cmd/piped
	npm --prefix web run check:development -- ../bin/piped-dev
	$(GOVULNCHECK) -mode=binary bin/piped-dev

dev: export PIPED_ENV_FILE ?= $(CURDIR)/.env
dev: frontend-dev
	CGO_ENABLED=0 go run -buildvcs=false -tags development ./cmd/piped --development --listen 127.0.0.1:8080 --public-url http://127.0.0.1:5173

test: frontend
	CGO_ENABLED=0 $(GO_TEST) test $(GO_PACKAGES)
	CGO_ENABLED=0 $(GO_TEST) test -tags development $(GO_PACKAGES)
	CGO_ENABLED=1 $(GO_TEST) test -race -timeout=20m $(GO_PACKAGES)
	CGO_ENABLED=1 $(GO_TEST) test -tags development -race -timeout=20m $(GO_PACKAGES)
	npm --prefix web test

coverage: frontend
	mkdir -p test-results/coverage
	PIPED_WASI_COVERAGE_PROFILE=$(CURDIR)/test-results/coverage/sdk-wasi-production.out CGO_ENABLED=0 $(GO_TEST) test -coverpkg=$(GO_COVER_PACKAGES) -coverprofile=test-results/coverage/go-production.out $(GO_PACKAGES)
	go tool cover -func=test-results/coverage/go-production.out > test-results/coverage/go-production.txt
	PIPED_WASI_COVERAGE_PROFILE=$(CURDIR)/test-results/coverage/sdk-wasi-development.out CGO_ENABLED=0 $(GO_TEST) test -tags development -coverpkg=$(GO_COVER_PACKAGES) -coverprofile=test-results/coverage/go-development.out $(GO_PACKAGES)
	go tool cover -func=test-results/coverage/go-development.out > test-results/coverage/go-development.txt
	go run ./scripts/coverage-go -output test-results/coverage/go-all.out test-results/coverage/go-production.out test-results/coverage/go-development.out test-results/coverage/sdk-wasi-production.out test-results/coverage/sdk-wasi-development.out
	go tool cover -func=test-results/coverage/go-all.out > test-results/coverage/go-all.txt
	npm --prefix web run test:coverage

coverage-all: coverage
	go run ./scripts/check-databases --database-packages --coverage-dir test-results/coverage/databases --report test-results/coverage/databases.json postgres:18 mariadb:11.8 mysql:8.4
	go run ./scripts/coverage-go -require-complete -output test-results/coverage/go-all.out test-results/coverage/go-production.out test-results/coverage/go-development.out \
		test-results/coverage/sdk-wasi-production.out test-results/coverage/sdk-wasi-development.out \
		test-results/coverage/databases/postgres-18-production.out test-results/coverage/databases/postgres-18-development.out \
		test-results/coverage/databases/mariadb-11.8-production.out test-results/coverage/databases/mariadb-11.8-development.out \
		test-results/coverage/databases/mysql-8.4-production.out test-results/coverage/databases/mysql-8.4-development.out
	go tool cover -func=test-results/coverage/go-all.out > test-results/coverage/go-all.txt

lint:
	shellcheck scripts/*.sh
	@test -z "$$(gofmt -l bundled-plugins cmd internal pluginapi web/embed.go scripts tests)" || (gofmt -l bundled-plugins cmd internal pluginapi web/embed.go scripts tests; exit 1)
	CGO_ENABLED=0 $(GO_TEST) vet $(GO_PACKAGES)
	CGO_ENABLED=0 $(GO_TEST) vet -tags development $(GO_PACKAGES)
	npm --prefix web run lint
	npm --prefix web run format:check
	npm --prefix web exec -- eslint --config web/eslint.config.js internal/httpserver/plugin-bridge.js tests/_go/scripts/check-plugin-browser
	npm --prefix web exec -- prettier --config web/.prettierrc.json --check bundled-plugins internal/httpserver/plugin-bridge.js tests/_go/scripts/check-plugin-browser

format:
	gofmt -w bundled-plugins cmd internal pluginapi web/embed.go scripts tests
	npm --prefix web run format
	npm --prefix web exec -- prettier --config web/.prettierrc.json --write bundled-plugins internal/httpserver/plugin-bridge.js tests/_go/scripts/check-plugin-browser

check-vuln: frontend
	npm --prefix web audit --audit-level=high
	$(GO_TEST) --source-tree run golang.org/x/vuln/cmd/govulncheck@$(shell cat scripts/govulncheck.version) -test $(GO_PACKAGES)
	$(GO_TEST) --source-tree run golang.org/x/vuln/cmd/govulncheck@$(shell cat scripts/govulncheck.version) -test -tags development $(GO_PACKAGES)

check-gosec: frontend
	sh scripts/check-gosec.sh

check: lint test check-vuln check-gosec check-test-contracts
	npm --prefix web run check:production
	npm --prefix web run check:tooling

check-databases: frontend
	go run ./scripts/check-databases

check-plugin-browser: frontend
	PIPED_PLUGIN_BROWSER_CONTAINER_TESTS=1 PIPED_PLUGIN_BROWSER_REPORT=test-results/plugin-native-browser.json $(GO_TEST) test -v -count=1 -timeout 10m ./tests/_go/scripts/check-plugin-browser

check-test-contracts: frontend
	node web/scripts/check-test-contracts.mjs

check-setup:
	PIPED_SETUP_CONTAINER_TESTS=1 $(GO_TEST) test -v -parallel 2 -timeout 90m -run '^TestSetupContainers$$' ./tests/_go/scripts/setup

clean:
	rm -rf bin web/dist web/dist-site

clean-cache:
	@if [ -d .cache ] && [ ! -L .cache ]; then chmod -R u+w .cache; fi
	rm -rf .cache
