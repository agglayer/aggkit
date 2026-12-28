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
# CGO is needed: the GCP KMS signer of go_signer (op-signer) uses the C implementation of secp256k1
GOENVVARS := GOBIN=$(GOBIN) CGO_ENABLED=1 GOARCH=$(ARCH)

# Fail instead of editing go.mod or go.sum
export GOFLAGS ?= -mod=readonly

SWAG_VERSION ?= v1.16.6
SWAG := $(shell command -v swag 2>/dev/null || echo "$$(go env GOPATH)/bin/swag")

IMAGE ?= ger_validator_signer:local
DEBUG_IMAGE ?= ger_validator_signer:local-debug

PKG := github.com/agglayer/aggkit/ger_validator_signer
LDFLAGS += -X '$(PKG)/version.Version=$(VERSION)'
LDFLAGS += -X '$(PKG)/version.GitRev=$(GITREV)'
LDFLAGS += -X '$(PKG)/version.GitBranch=$(GITBRANCH)'
LDFLAGS += -X '$(PKG)/version.BuildDate=$(DATE)'

# The build context of the images is this folder, which has no .git: the version information is passed as build arguments
DOCKER_BUILD_ARGS = --build-arg VERSION=$(VERSION) --build-arg GIT_REV=$(GITREV) --build-arg GIT_BRANCH=$(GITBRANCH) \
	--build-arg BUILD_DATE="$(DATE)"

# Check dependencies
.PHONY: check-go
check-go: ## Check if golang is installed
	@which go > /dev/null || (echo "Error: Go is not installed" && exit 1)

.PHONY: check-docker
check-docker: ## Check if docker is installed
	@which docker > /dev/null || (echo "Error: docker is not installed" && exit 1)

.PHONY: check-golangci-lint
check-golangci-lint:
	@which golangci-lint > /dev/null || (echo "Error: golangci-lint is not installed. Please install it: https://github.com/golangci/golangci-lint" && exit 1)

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

.PHONY: build
build: check-go ## Builds the ger_validator_signer binary into ./target
	$(GOENVVARS) go build -trimpath -ldflags "all=$(LDFLAGS)" -o $(GOBIN)/ger_validator_signer ./cmd

.PHONY: build-docker
build-docker: check-docker ## Builds the docker image of ger_validator_signer (no shell)
	docker build $(DOCKER_BUILD_ARGS) -t $(IMAGE) -f Dockerfile .

.PHONY: build-docker-ci
build-docker-ci: check-docker ## Builds the docker image of ger_validator_signer with a shell (CI, dev)
	docker build $(DOCKER_BUILD_ARGS) --build-arg INCLUDE_SHELL=true -t $(IMAGE) -f Dockerfile .

.PHONY: build-docker-debug
build-docker-debug: check-docker ## Builds a debug image of ger_validator_signer (dlv headless on :40000, no optimizations)
	docker build $(DOCKER_BUILD_ARGS) -t $(DEBUG_IMAGE) -f Dockerfile.debug .

# What the test targets run. The CI overrides them to run some of the packages, or without -race or the coverage
TEST_PACKAGES ?= ./...
TEST_RACE_FLAGS ?= -race
TEST_COVER_FLAGS ?= -covermode=atomic -coverprofile=coverage.out
# An empty list fails: go test would run only the package of this folder
GO_TEST = MallocNanoZone=0 go test -count=1 -short $(TEST_RACE_FLAGS) $(TEST_COVER_FLAGS) -timeout 15m
GO_TEST_PACKAGES = $(or $(strip $(TEST_PACKAGES)),$(error TEST_PACKAGES is empty))

.PHONY: test-unit
test-unit: check-go ## Runs the unit tests
	$(GO_TEST) $(GO_TEST_PACKAGES)

.PHONY: test-integration
test-integration: check-go ## Runs the unit tests and the ones with the integration build tag
	$(GO_TEST) -tags integration $(GO_TEST_PACKAGES)

.PHONY: lint
lint: check-go check-golangci-lint check-mod ## Runs the linter
	export "GOROOT=$$(go env GOROOT)" && $$(go env GOPATH)/bin/golangci-lint run --config ../.golangci.yml --timeout 5m

.PHONY: generate-swagger-docs
generate-swagger-docs: check-swag ## Generates the swagger docs
	@echo "Generating swagger docs of ger_validator_signer"
	@$(SWAG) init -g server.go -d api -o api/docs --outputTypes json,yaml --parseDependency=false
	@mkdir -p ../docs/assets/swagger/ger_validator_signer
	@cp api/docs/swagger.json ../docs/assets/swagger/ger_validator_signer/swagger.json
	@echo "Copied swagger.json to docs/assets/swagger/ger_validator_signer/"

.PHONY: generate-mocks
generate-mocks: ## Generates the mocks using mockery
	mockery --disable-version-string --with-expecter --exported

.PHONY: vulncheck
vulncheck: ## Runs the vulnerability checker tool
	@command -v govulncheck >/dev/null 2>&1 || { \
		echo "govulncheck is not installed. Please run: go install golang.org/x/vuln/cmd/govulncheck@latest"; \
		exit 1; \
	}
	govulncheck ./...

## Help display.
## Pulls comments from beside commands and prints a nicely formatted
## display with the commands and their usage information.
.DEFAULT_GOAL := help

.PHONY: help
help: ## Prints this help
	@grep -h -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) \
	| sort \
	| awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-30s\033[0m %s\n", $$1, $$2}'
