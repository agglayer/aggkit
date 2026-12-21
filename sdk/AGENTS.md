# AGENTS.md

`sdk` is `@agglayer/sdk`, the TypeScript SDK for the AggLayer ARC API and the aggkit services. It is a package of the pnpm
workspace at the root of the repository (`pnpm-workspace.yaml`), published to npm. The shared rules of the repository are in
[`../AGENTS.md`](../AGENTS.md); documentation in [`README.md`](README.md), the release in [`RELEASE.md`](RELEASE.md) and
[`../docs/release_sdk.md`](../docs/release_sdk.md). The
licence of this folder is [`LICENSE-SOURCE-AVAILABLE`](LICENSE-SOURCE-AVAILABLE), not the Apache-2.0 or MIT of the Go components.

## Build/Test Commands

Run them from the root of the repository with `pnpm --filter @agglayer/sdk run <script>`, or in this folder with `pnpm run <script>`.
Install first, once, from the root: `pnpm install --frozen-lockfile` (Node 24, see `../.nvmrc`; no script of a dependency runs).

- `build` - Build `dist/` with tsup (ESM, CJS and types)
- `typecheck` - Type check the sources and the scripts
- `lint` - ESLint
- `format:check` - Prettier check (`format` writes)
- `test:run` - Run the tests once with vitest (`test:watch` watches)

## Rules of this package

- There is one lockfile, `../pnpm-lock.yaml`. Dependencies are added from the root: `pnpm --filter @agglayer/sdk add <name>`.
  A version younger than 7 days is not installed (`minimumReleaseAge`), and the supply chain settings are in `../pnpm-workspace.yaml`.
- `src/aggkit/__fixtures__` has captured responses of aggkit, byte for byte: do not format or edit them by hand.
- CI (`.github/workflows/sdk-test.yml`, called by `ci-gate.yml`) runs the type check, lint, format check, tests, build and the
  audit of the signatures of the dependencies.
- The version in `package.json` is the version of the release: it has to equal the tag `sdk/v<version>`.
