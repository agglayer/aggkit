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

### Which jobs a change runs

Every run has `changes` and `ci-gate`, and a pull request also has `dependency-review`. The other jobs depend on the
changed files, and a change of several rows runs the union of them. "dev_ui jobs" are `dev_ui-ci`,
`dev_ui-build-image`, `dev_ui-loadtest-image` and `dev_ui-e2e`; "Go jobs" are `go-lint`, `go-test-unit` and
`go-mockery` for the component.

| Changed files (Markdown excluded unless named) | Jobs |
|---|---|
| `aggkit/` | Go jobs, `aggkit-test-e2e`, `aggkit-test-go-e2e` |
| `ger_validator_signer/` | Go jobs, `ger_validator_signer-test` |
| `go.mod` or `go.sum` of a Go component | also `govulncheck` for it |
| `aggkit/Dockerfile`, `aggkit/tools/exit_certificate/`, `aggkit/tools/exit_certificate_claimer/`, `aggkit/test/e2e-exit_certificate/` | also `aggkit-test-e2e-exit-certificate` (not on a push) |
| `sdk/` | `sdk-test`, dev_ui jobs |
| `dev_ui/` | dev_ui jobs |
| `package.json`, `pnpm-workspace.yaml`, `pnpm-lock.yaml`, `.npmrc`, `.nvmrc` | `sdk-test`, dev_ui jobs |
| `.dockerignore` (root) | dev_ui jobs |
| `.golangci.yml` | jobs of both Go components, without `govulncheck` and the exit certificate test |
| `.github/`, `scripts/release/` | `lint-workflows`, plus the owners below |
| `.github/workflows/<component>-*.yml` | the jobs of that component (for the exit certificate test, only its own workflow) |
| `.github/workflows/go-*.yml`, `.github/workflows/govulncheck.yml` | jobs of both Go components; `govulncheck.yml` also runs `govulncheck` |
| `.github/test_e2e_*.json` | jobs of aggkit |
| `.github/workflows/ci-gate.yml` | jobs of aggkit, ger_validator_signer, sdk and dev_ui |
| `docs/` and any other Markdown | no component |

Markdown that a check reads does run it: `docs/bridgetracker/`, `aggkit/bridgeservice/docs/API_REVISIONS.md` and
`ger_validator_signer/api/testdata/` (aggkit), `dev_ui/loadtest/metrics/__fixtures__/` (dev_ui jobs) and
`sdk/src/**/*.md` (`sdk-test`).

The local commands of the sdk and dev_ui jobs are in [`sdk/AGENTS.md`](sdk/AGENTS.md) and
[`dev_ui/AGENTS.md`](dev_ui/AGENTS.md). For `lint-workflows`, with the zizmor version that
`.github/workflows/lint-workflows.yml` pins and `shellcheck` installed:

```bash
zizmor --min-severity medium .github/workflows
shellcheck -x scripts/release/*.sh
for t in scripts/release/*_test.sh; do bash "$t"; done
```

## GitHub

- To create a new PR use the template defined in [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md).
- PR titles follow Conventional Commits (`feat:`, `fix:`, `ci:`, `docs:`, ...), checked by `lint-pr.yml`.
