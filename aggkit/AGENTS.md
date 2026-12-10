# AGENTS.md

This file covers the aggkit component. The rules that the components of the repository share are in
[`../AGENTS.md`](../AGENTS.md).

## Build/Test Commands

Run them in this folder (`aggkit/`), or from the root of the repository with `make -C aggkit <target>`.

- `make build` - Build all binaries
- `make lint` - Run golangci-lint (timeout set to 5m via command-line argument in the Makefile)
- `make test-unit` - Run all unit tests with coverage
- `go test -v -run TestName ./path/to/package` - Run a single test
- `go test -v -run TestName ./...` - Run single test across all packages
- `make generate-mocks` - Generate all mocks

## Code Style

- **Formatting**: gofmt, goimports, gci (auto-enforced by linter)
- **Imports**: Group stdlib, then external, then internal (gci enforced). Use aliases for conflicts: `aggkitcommon` (`github.com/agglayer/aggkit/aggkit/common`), `aggkittypes` (`github.com/agglayer/aggkit/aggkit/types`), `agglayertypes` (`github.com/agglayer/aggkit/aggkit/agglayer/types`)
- **Naming**: CamelCase for exports, camelCase for private. Avoid stuttering (e.g., `config.Config` not `config.ConfigStruct`)
- **Errors**: Use `fmt.Errorf("context: %w", err)` for wrapping. Check errors immediately after calls
- **Types**: Prefer interfaces for dependencies. Define mocks in `mocks/` subdirectories
- **Line length**: 120 chars max (lll linter)
- **Constants**: Use typed constants, group related ones in const blocks
- **Comments**: Exported functions require doc comments starting with function name

## Project Structure

- Main components: aggoracle, aggsender, bridgeservice, l1infotreesync, bridgesync, l2gersync, reorgdetector, etherman, sync, multidownloader
- Each component has: config, types, mocks subdirectories
- Tests use testify; files named `*_test.go`. Use `require` (not `assert`) when creating unit tests
- Database migrations in `migrations/` subdirectories


## GitHub

- To create a new PR use the template defined in [.github/PULL_REQUEST_TEMPLATE.md](../.github/PULL_REQUEST_TEMPLATE.md)

## Types to use

- To set a block reference (as a tag or block number) use the type `BlockNumberFinality` (in the types folder). Use `NewBlockNumberFinality` for block tags or `NewBlockNumber` for block numbers.
