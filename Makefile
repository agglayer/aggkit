# Every component has its own Makefile, with the same targets. The targets of this one run the component target
# in each component, one after the other:
#
#   make build test-unit lint
#   make lint COMPONENTS=ger_validator_signer
#   make -C aggkit build-docker-ci            (or cd into the component)
COMPONENTS ?= aggkit ger_validator_signer

COMPONENT_TARGETS := build check-mod test-unit lint build-docker build-docker-ci build-docker-debug generate-mocks \
	generate-swagger-docs vulncheck

.PHONY: $(COMPONENT_TARGETS)
build: ## Builds the binaries of every component into <component>/target
check-mod: ## Verifies the checksums of the dependencies and that go.mod and go.sum are tidy
test-unit: ## Runs the unit tests
lint: ## Runs the linter
build-docker: ## Builds the docker images (no shell)
build-docker-ci: ## Builds the docker images for CI and development (with a shell)
build-docker-debug: ## Builds the debug docker images
generate-mocks: ## Generates the mocks using mockery
generate-swagger-docs: ## Generates the swagger docs
vulncheck: ## Runs the vulnerability checker tool

$(COMPONENT_TARGETS):
	@set -e; for component in $(COMPONENTS); do \
		echo "==> $$component: $@"; \
		$(MAKE) --no-print-directory -C $$component $@; \
	done

## Help display.
## Pulls comments from beside commands and prints a nicely formatted
## display with the commands and their usage information.
.DEFAULT_GOAL := help

.PHONY: help
help: ## Prints this help
	@grep -h -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) \
	| sort \
	| awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-30s\033[0m %s\n", $$1, $$2}'
