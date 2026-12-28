include version.mk

ARCH := $(shell arch)

ifeq ($(ARCH),x86_64)
	ARCH = amd64
else
	ifeq ($(ARCH),aarch64)
		ARCH = arm64
	endif
endif
GOBASE := $(shell pwd)
GOBIN := $(GOBASE)/target
GOENVVARS := GOBIN=$(GOBIN) CGO_ENABLED=1 GOARCH=$(ARCH)
GOBINARY := aggkit
GOCMD := $(GOBASE)/cmd
SWAG_VERSION ?= v1.16.6
SWAG := $(shell command -v swag 2>/dev/null || echo "$$(go env GOPATH)/bin/swag")

# Fail instead of editing go.mod or go.sum
export GOFLAGS ?= -mod=readonly

LDFLAGS += -X 'github.com/agglayer/aggkit/aggkit.Version=$(VERSION)'
LDFLAGS += -X 'github.com/agglayer/aggkit/aggkit.GitRev=$(GITREV)'
LDFLAGS += -X 'github.com/agglayer/aggkit/aggkit.GitBranch=$(GITBRANCH)'
LDFLAGS += -X 'github.com/agglayer/aggkit/aggkit.BuildDate=$(DATE)'

# The build context of the images is this folder, which has no .git: the version information is passed as build arguments
DOCKER_BUILD_ARGS = --build-arg VERSION=$(VERSION) --build-arg GIT_REV=$(GITREV) --build-arg GIT_BRANCH=$(GITBRANCH) \
	--build-arg BUILD_DATE="$(DATE)"

# Check dependencies
.PHONY: check-go
check-go: ## Check if golang is installed
	@which go > /dev/null || (echo "Error: Go is not installed" && exit 1)

# Check for Docker
.PHONY: check-docker
check-docker: ## Check if docker is installed
	@which docker > /dev/null || (echo "Error: docker is not installed" && exit 1)

# Check for Protoc
.PHONY: check-protoc
check-protoc: ## Check if protoc is installed
	@which protoc > /dev/null || (echo "Error: protoc is not installed" && exit 1) || (echo "Please install protoc from https://grpc.io/docs/protoc-installation/" && exit 1)
	@which protoc-gen-go > /dev/null || (echo "Error: protoc-gen-go is not installed. Run: go install google.golang.org/protobuf/cmd/protoc-gen-go@latest" && exit 1)
	@which protoc-gen-go-grpc > /dev/null || (echo "Error: protoc-gen-go-grpc is not installed. Run: go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest" && exit 1)
	@which buf > /dev/null || (echo "Error: buf is not installed. Please install it from https://docs.buf.build/installation" && exit 1)

# Check for Curl
.PHONY: check-curl
check-curl: ## Check if curl is installed
	@which curl > /dev/null || (echo "Error: curl is not installed" && exit 1)

# Check for Golangci-lint
.PHONY: check-golangci-lint
check-golangci-lint:
	@which golangci-lint > /dev/null || (echo "Error: golangci-lint is not installed. Please install it: https://github.com/golangci/golangci-lint" && exit 1)

# Check for Swag
.PHONY: check-swag
check-swag:
	@test -x "$(SWAG)" || { \
		echo >&2 "Error: swag not installed. Run: make install-swag"; \
		exit 1; \
	}

.PHONY: install-swag
install-swag: check-go ## Install swag for swagger generation
	GOBIN=$$(go env GOPATH)/bin go install github.com/swaggo/swag/cmd/swag@$(SWAG_VERSION)

.PHONY: check-mod
check-mod: check-go ## Verifies the checksums of the dependencies and that go.mod and go.sum are tidy
	go mod verify
	go mod tidy -diff

# Targets that require the checks
build: check-go
lint: check-go check-golangci-lint check-mod
build-docker: check-docker
build-docker-nc: check-docker
generate-swagger-docs: check-swag
generate-code-from-proto: check-protoc

.PHONY: generate-code-from-proto
generate-code-from-proto: check-protoc ## Generate Go code from proto files in-place
	buf dep update
	buf generate

.PHONY: build ## Builds the binaries locally into ./target
build: build-aggkit build-aggkit-proxy build-tools build-probe

.PHONY: build-probe
build-probe:
	@echo 'temporary broken build recipe'; exit 1

.PHONY: build-aggkit
build-aggkit: ## Builds aggkit binary
	GIN_MODE=release $(GOENVVARS) go build -ldflags "all=$(LDFLAGS)" -o $(GOBIN)/$(GOBINARY) $(GOCMD)

.PHONY: build-aggkit-proxy
build-aggkit-proxy: ## Builds aggkit-proxy binary
	$(GOENVVARS) go build -ldflags "all=$(LDFLAGS)" -o $(GOBIN)/aggkit-proxy ./proxy/cmd

ARGS ?= run
.PHONY: run-proxy
run-proxy: build-aggkit-proxy ## Runs aggkit-proxy (pass args with ARGS, e.g. make run-proxy ARGS="run --cfg proxy.toml")
	$(GOBIN)/aggkit-proxy $(ARGS)

.PHONY: build-tools
build-tools: $(GOBIN)/aggsender_find_imported_bridge $(GOBIN)/remove_ger $(GOBIN)/exit_certificate $(GOBIN)/exit_certificate_claimer $(GOBIN)/force_ger_update $(GOBIN)/config_render ## Builds the tools


.PHONY: build-aggsender_find_imported_bridge
build-aggsender_find_imported_bridge: $(GOBIN)/aggsender_find_imported_bridge ## Build aggsender_find_imported_bridge tool

.PHONY: build-remove_ger
build-remove_ger: $(GOBIN)/remove_ger ## Build remove_ger tool

.PHONY: build-exit_certificate
build-exit_certificate: $(GOBIN)/exit_certificate ## Build exit_certificate tool

.PHONY: build-exit_certificate_claimer
build-exit_certificate_claimer: $(GOBIN)/exit_certificate_claimer ## Build exit_certificate_claimer backend tool

.PHONY: build-force_ger_update
build-force_ger_update: $(GOBIN)/force_ger_update ## Build force_ger_update tool

.PHONY: build-config_render
build-config_render: $(GOBIN)/config_render ## Build config_render tool

.PHONY: $(GOBIN)/aggsender_find_imported_bridge
$(GOBIN)/aggsender_find_imported_bridge:
	$(GOENVVARS) go build -o $(GOBIN)/aggsender_find_imported_bridge ./tools/aggsender_find_imported_bridge


.PHONY: $(GOBIN)/remove_ger
$(GOBIN)/remove_ger:
	$(GOENVVARS) go build -ldflags "all=$(LDFLAGS)" -o $(GOBIN)/remove_ger ./tools/remove_ger/cmd

.PHONY: $(GOBIN)/exit_certificate
$(GOBIN)/exit_certificate:
	$(GOENVVARS) go build -ldflags "all=$(LDFLAGS)" -o $(GOBIN)/exit_certificate ./tools/exit_certificate/cmd

.PHONY: $(GOBIN)/exit_certificate_claimer
$(GOBIN)/exit_certificate_claimer:
	$(GOENVVARS) go build -ldflags "all=$(LDFLAGS)" -o $(GOBIN)/exit_certificate_claimer ./tools/exit_certificate_claimer/service/cmd

.PHONY: $(GOBIN)/force_ger_update
$(GOBIN)/force_ger_update:
	$(GOENVVARS) go build -ldflags "all=$(LDFLAGS)" -o $(GOBIN)/force_ger_update ./tools/force_ger_update/cmd

.PHONY: $(GOBIN)/config_render
$(GOBIN)/config_render:
	$(GOENVVARS) go build -ldflags "all=$(LDFLAGS)" -o $(GOBIN)/config_render ./tools/config_render/cmd

.PHONY: build-docker
build-docker: ## Builds a docker image with the aggkit binary
	docker build $(DOCKER_BUILD_ARGS) -t aggkit:local -t aggkit:local-no_shell -f ./Dockerfile .

.PHONY: build-docker-ci
build-docker-ci: ## Builds a docker image with the aggkit binary for CI (includes shell)
	docker build $(DOCKER_BUILD_ARGS) --build-arg INCLUDE_SHELL=true -t aggkit:local -t aggkit:local-dev -f ./Dockerfile .

.PHONY: build-docker-nc
build-docker-nc: ## Builds a docker image with the aggkit binary - but without build cache
	docker build $(DOCKER_BUILD_ARGS) --no-cache=true -t aggkit:local -t aggkit:local-no_shell -f ./Dockerfile .

.PHONY: build-docker-debug
build-docker-debug: ## Builds a debug docker image (dlv headless on :40000, no optimizations)
	docker build -t aggkit:local-debug -f ./Dockerfile.debug .

# What the test targets run. The CI overrides them to run some of the packages, or without -race or the coverage
TEST_PACKAGES ?= ./...
TEST_RACE_FLAGS ?= -race
TEST_COVER_FLAGS ?= -covermode=atomic -coverprofile=coverage.out
# An empty list fails: go test would run only the package of this folder
GO_TEST = MallocNanoZone=0 go test -count=1 -short $(TEST_RACE_FLAGS) $(TEST_COVER_FLAGS) -timeout 15m
GO_TEST_PACKAGES = $(or $(strip $(TEST_PACKAGES)),$(error TEST_PACKAGES is empty))

.PHONY: test-unit
test-unit: ## Runs the unit tests
	trap '$(STOP)' EXIT; $(GO_TEST) $(GO_TEST_PACKAGES)

.PHONY: test-integration
test-integration: ## Runs the unit tests and the ones with the integration build tag
	trap '$(STOP)' EXIT; $(GO_TEST) -tags integration $(GO_TEST_PACKAGES)

TEST_RUN ?=
.PHONY: test-e2e
test-e2e: ## Runs the e2e tests
	# Keep this aligned with aggkit-test-go-e2e.yml's job timeout; remove-GER scenarios have long retry budgets.
	go test -v -timeout 60m $(if $(TEST_RUN),-run "$(TEST_RUN)") ./test/e2e/...

.PHONY: test-e2e-force_ger_update
test-e2e-force_ger_update: ## Runs the isolated force_ger_update e2e test (dedicated CI job/runner only)
	AGGKIT_E2E_ENV=anvil-2chains RUN_FORCE_GER_UPDATE_E2E=true E2E_SKIP_POSTTEST_BRIDGE_CHECK=true \
		go test -v -timeout 30m -run TestForceGERUpdateE2E ./test/e2e/...

.PHONY: lint
lint: ## Runs the linter
	export "GOROOT=$$(go env GOROOT)" && $$(go env GOPATH)/bin/golangci-lint run --config ../.golangci.yml --timeout 5m

.PHONY: generate-swagger-docs
generate-swagger-docs: ## Generates the swagger docs
	@echo "Generating swagger docs"
	@$(SWAG) init -g bridgeservice/bridge.go -o bridgeservice/docs --exclude bridgetracker
	@$(SWAG) init -g api.go -d bridgetracker/api,bridgetracker/types -o bridgetracker/api/docs --parseDependency --instanceName bridgetracker
	@mkdir -p ../docs/assets/swagger/bridge_service
	@cp bridgeservice/docs/swagger.json ../docs/assets/swagger/bridge_service/swagger.json
	@echo "Copied swagger.json to ../docs/assets/swagger/bridge_service/"
	@mkdir -p ../docs/assets/swagger/bridge_tracker
	@cp bridgetracker/api/docs/bridgetracker_swagger.json ../docs/assets/swagger/bridge_tracker/swagger.json
	@echo "Copied bridgetracker_swagger.json to ../docs/assets/swagger/bridge_tracker/"

.PHONY: vulncheck
vulncheck: ## Runs the vulnerability checker tool
	@command -v govulncheck >/dev/null 2>&1 || { \
		echo "govulncheck is not installed. Please run: go install golang.org/x/vuln/cmd/govulncheck@latest"; \
		exit 1; \
	}
	@echo "Running govulncheck on all packages..."
	@go list ./... | xargs -n1 govulncheck

.PHONY: generate-mocks
generate-mocks: ## Generates the mocks using mockery
	@cd test && $(MAKE) generate-mocks

## Help display.
## Pulls comments from beside commands and prints a nicely formatted
## display with the commands and their usage information.
.DEFAULT_GOAL := help

.PHONY: help
help: ## Prints this help
	@grep -h -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) \
	| sort \
	| awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-30s\033[0m %s\n", $$1, $$2}'
