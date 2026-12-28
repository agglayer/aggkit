# AGENTS.md

`ger_validator_signer` is a GER validator of the AggOracleCommittee v2: its own Go module
(`github.com/agglayer/aggkit/ger_validator_signer`), its own binary and its own docker image. It does not import aggkit,
nor the other way round. The shared rules of the repository are in [`../AGENTS.md`](../AGENTS.md); documentation in
[`../docs/gervalidator.md`](../docs/gervalidator.md) and [`README.md`](README.md).

## Build/Test Commands

Run them in this folder, or from the root with `make -C ger_validator_signer <target>`.

- `make build` - Build the binary into `target/`
- `make check-mod` - Verify the dependencies and that `go.mod` and `go.sum` are tidy
- `make build-docker` - Build the docker image `ger_validator_signer:local` (no shell)
- `make lint` - Run golangci-lint with the configuration at the root of the repository (`../.golangci.yml`)
- `make test-unit` - Run the unit tests with the race detector and coverage
- `make test-integration` - The unit tests plus the ones with the `integration` build tag
- `make generate-mocks` - Generate the mocks with mockery (`.mockery.yaml`)
- `make generate-swagger-docs` - Generate the swagger docs of the API
- `make vulncheck` - Run govulncheck
- `go test -v -run TestName ./path/to/package` - Run a single test

`TEST_PACKAGES`, `TEST_RACE_FLAGS`, `TEST_COVER_FLAGS` and what CI runs are described in [`../AGENTS.md`](../AGENTS.md).

## Code Style

The same as aggkit (see [`../aggkit/AGENTS.md`](../aggkit/AGENTS.md)): gofmt, goimports and gci enforced by the linter,
`fmt.Errorf("context: %w", err)` for errors, interfaces for dependencies with mocks in `mocks/` subdirectories, 120
characters per line, testify with `require` in `*_test.go` files.

## Rules of this module

- Do not import aggkit packages: the dependencies stay small and the code easy to audit.
- The wire format is defined by the golden fixtures in `api/testdata`. The tests of this module and the ones of the AggOracle
  client in aggkit (`aggkit/aggoracle/gervalidator`) read them: change them in one commit with both sides.
