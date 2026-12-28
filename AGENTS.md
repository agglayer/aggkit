# AGENTS.md

This repository holds several components, each in its own folder with its own build, tests and instructions. Read the
`AGENTS.md` of the component you work on before changing it: this file only has what they share.

| Component | Folder | What it is | Instructions |
|---|---|---|---|
| aggkit | [`aggkit/`](aggkit/) | AggKit, the framework that connects networks to the AggLayer, and its tools | [`aggkit/AGENTS.md`](aggkit/AGENTS.md) |
| ger_validator_signer | [`ger_validator_signer/`](ger_validator_signer/) | A GER validator of the AggOracleCommittee v2 | [`ger_validator_signer/AGENTS.md`](ger_validator_signer/AGENTS.md) |
| sdk | [`sdk/`](sdk/) | `@agglayer/sdk`, the TypeScript SDK (pnpm workspace package, its own licence) | [`sdk/AGENTS.md`](sdk/AGENTS.md) |
| dev_ui | [`dev_ui/`](dev_ui/) | `agglayer-dev-ui`, the bridging interface (pnpm workspace package, built with the sdk of this repository) | [`dev_ui/AGENTS.md`](dev_ui/AGENTS.md) |

## Layout

- Each Go component is a folder with its own `Makefile` (same targets in all of them), `go.mod`, `Dockerfile` and `README.md`.
  The Go components don't import each other. The sdk and the dev_ui are packages of the pnpm workspace at the root (`package.json`,
  `pnpm-workspace.yaml`, one `pnpm-lock.yaml`, `.nvmrc`), with their scripts in `sdk/package.json` and `dev_ui/package.json`.
- Shared at the root: `.github/` (workflows, Dependabot, issue and PR templates), `.golangci.yml` (the linter
  configuration of every Go component), `docs/` (the mdBook documentation, one section per component), `book.toml`
  and the licences.

## Commands

- From the root, `make <target>` runs the target in every component: `make build`, `make test-unit`, `make lint`,
  `make build-docker`, `make vulncheck`, `make generate-mocks`. Limit it with `COMPONENTS`, for example
  `make lint COMPONENTS=ger_validator_signer`.
- For one component use `make -C <component> <target>` or `cd` into it. `make help` lists the targets.
- The Go unit tests run with `make test-unit`, here or in a component. `make -C <component> test-integration` adds the
  tests with the `integration` build tag (none has it yet); the root `Makefile` has no target for it. Both accept
  `TEST_PACKAGES` (default `./...`), `TEST_RACE_FLAGS` (default `-race`) and `TEST_COVER_FLAGS` (default
  `-covermode=atomic -coverprofile=coverage.out`), for example
  `make -C aggkit test-unit TEST_PACKAGES=./sync/... TEST_RACE_FLAGS= TEST_COVER_FLAGS=`.
- `go test ./...` and `go build ./...` run inside a component folder: there is no Go module at the root and no
  committed `go.work`.
- The sdk and the dev_ui: `pnpm install --frozen-lockfile` at the root, then `pnpm -r build`, `pnpm -r test` or
  `pnpm --filter @agglayer/sdk run <script>` (`agglayer-dev-ui` for the dev_ui, which uses the sdk of the repository).
  No install script runs, and the lockfile is never updated by CI. The image of the dev_ui is built from the root:
  `docker build -f dev_ui/Dockerfile .`.

## CI

- `.github/workflows/ci-gate.yml` is the entry point of the CI. It detects which components a change touches, calls their
  workflows (`<component>-*.yml`, and the shared `go-lint.yml`, `go-test-unit.yml`, `go-mockery.yml` and
  `govulncheck.yml`, which run as a matrix over the Go components) and ends with one `ci-gate` check, the one to require.
- A workflow that belongs to one component is named `<component>-<what>.yml`; the ones of the whole repository keep
  plain names (`ci-gate.yml`, `lint-workflows.yml`, `lint-pr.yml`, `mdbook.yml`, ...).
- Every action is pinned to a full commit SHA. `.github/zizmor.yml` configures the workflow linter.
- `ci-gate` fails when a job that the change selects fails, is cancelled or is skipped.

### Go checks

| Event | What runs for the Go components |
|---|---|
| Pull request | `go-lint` (with `make check-mod`), `go-build` (`make build`), `go-test-unit` and `go-mockery`, for the components that changed |
| Push to `develop` | The same for both components, whatever changed, plus `go-test-integration` and the image checks |
| Manual run of `ci-gate` | Every job of every component, `go-test-integration` included |

- A component also counts as changed when `ci-gate.yml`, `.golangci.yml`, a shared Go workflow or `scripts/ci/` changes
  (the filters of `ci-gate.yml` have the full list). `govulncheck` runs when `go.mod`, `go.sum` or its workflow change.
- Images: on a pull request, the image checks that no e2e suite uses (`aggkit-build-image`, `ger_validator_signer-test`)
  run only when the `Dockerfile`, `go.mod` or `go.sum` of the component change. The e2e suites of aggkit build the images
  they use whenever they run, and `aggkit-build-image` is only for when they don't.
- Caches: the Go cache of `actions/setup-go` is keyed by the `go.sum` of the component and by one more file (the workflow
  or the `Makefile`), so that each kind of job saves its own. The results of golangci-lint are keyed by component, Go and
  linter versions, `.golangci.yml` and `go.sum`; the mockery binary by Go and mockery versions. Neither of these two falls
  back to another key. The pull requests can read the caches that `develop` saves.
- Coverage: the artifact `coverage-<component>` comes from the unit tests on a pull request (a missing or repeated part
  fails the check), and from the full suite on `develop` and on manual runs.
- Full suite elsewhere: a workflow that has to qualify a commit can run `make -C <component> test-integration`, or call
  `go-test-unit.yml` with `suite: integration`. To run it by hand:
  `gh workflow run go-test-unit.yml --ref <branch> -f suite=integration`.
- Shards: `scripts/ci/shard_go_packages.sh <component> <index> <total>` prints the packages of one job, split by the times
  in `scripts/ci/go_package_weights.tsv`. The input `aggkit-shards` of `go-test-unit.yml` sets the number of jobs of the
  unit tests of aggkit (default 1). `bash scripts/ci/test_shard_go_packages.sh` tests the script; CI runs it, as the job
  `ci-scripts-test`, when `scripts/ci/` or `ci-gate.yml` change.

## GitHub

- To create a new PR use the template defined in [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md).
- PR titles follow Conventional Commits (`feat:`, `fix:`, `ci:`, `docs:`, ...), checked by `lint-pr.yml`.
