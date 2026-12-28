# AGENTS.md

`dev_ui` is the `agglayer-dev-ui` package: a configurable, self-hosted
bridging interface powered by the Agglayer SDK (`../sdk`, the same
repository) and the aggkit bridge service REST API. It is a package of the
pnpm workspace at the root of the repository and depends on the sdk as
`"@agglayer/sdk": "workspace:*"`. The shared rules of the repository are in
[`../AGENTS.md`](../AGENTS.md).

## What this component is

It is a Next.js 16 **static-export** app (`output: 'export'`) served by
nginx in a container image (see `docs/docker.md`). There are no API routes, no middleware, no SSR.

## Install and build

Install once, from the root of the repository, and build the sdk, which the
dev_ui imports from its `dist/`:

```bash
pnpm install --frozen-lockfile      # Node 24 (../.nvmrc); no install script runs
pnpm --filter @agglayer/sdk run build
```

Then run the scripts below in this folder (or with
`pnpm --filter agglayer-dev-ui run <script>` from the root). There is one
lockfile, `../pnpm-lock.yaml`; add dependencies with
`pnpm --filter agglayer-dev-ui add <name>`. The supply chain settings
(release age of 14 days, overrides, trust policy) are in
`../pnpm-workspace.yaml`. A security fix that is younger than 14 days is
installed by adding its exact version to `minimumReleaseAgeExclude` there
(`- '<package>@<version>'`) in the same pull request as the fix, and removing
the entry once that version is 14 days old; see `../sdk/AGENTS.md`. The image
is built from the root of the repository: `docker build -f dev_ui/Dockerfile .`.

## Run what CI runs

The fast job (`.github/workflows/dev_ui-ci.yml`), from the root of the repository:

```bash
corepack enable pnpm
pnpm install --frozen-lockfile
pnpm --filter agglayer-dev-ui run format          # checks, `format:fix` writes
pnpm --filter "agglayer-dev-ui..." run build      # the sdk first, then the dev_ui
pnpm --filter agglayer-dev-ui run lint
pnpm --filter agglayer-dev-ui run typecheck
pnpm --filter agglayer-dev-ui run test
pnpm --filter agglayer-dev-ui run validate:config
pnpm --filter agglayer-dev-ui run check:prod-e2e  # no production build enables the E2E signer
```

The two image jobs build from the root and start the image:

```bash
docker build -f dev_ui/Dockerfile -t agglayer-dev-ui .
docker run -d --rm --name devui-smoke -p 8080:80 agglayer-dev-ui
curl -fsS --retry 30 --retry-delay 1 --retry-all-errors http://localhost:8080/config.json
curl -fsS http://localhost:8080/version.json
docker stop devui-smoke

docker build -f dev_ui/Dockerfile.loadtest -t agglayer-dev-ui-loadtest .
docker run --rm agglayer-dev-ui-loadtest pnpm loadtest   # prints the usage
```

CI also checks that the UI image exits with an error when the mounted `config.json` is invalid
(`.github/workflows/dev_ui-build-image.yml`).

## Source layout

Two directories of this folder hold source:

- `app/` — Next.js App Router (routes, layouts, components, hooks,
  context, services, types, utils consumed by the app)
- `src/` — also present, mirrors the same subdirectory shape; check
  both when looking for a file

`config.json` of this folder is the source of truth for chains, app
modes (mainnet / testnet / devnet), bridge addresses, and external
links. `scripts/validateConfig.mjs` validates its shape; run via
`pnpm run validate:config`.

`loadtest/` is a separate, standalone tool (not part of the app bundle,
run via `pnpm loadtest <command>`) that load-tests the aggkit-proxy by
simulating many users bridging through it, using a mix of real-browser
(Playwright) and headless (viem + `@agglayer/sdk`) workers. See
[`loadtest/README.md`](loadtest/README.md) and
[`loadtest/DESIGN.md`](loadtest/DESIGN.md). It has its own generated
config (`loadtest.config.json`) and output directory
(`loadtest-results/`), both gitignored.

## E2E runtime private-key override

`app/context/e2eAccount.ts` honours a runtime override,
`window.__AGGLAYER_E2E_PRIVATE_KEY__`, in addition to the build-time
`NEXT_PUBLIC_E2E_PRIVATE_KEY` constant. This lets a single E2E-enabled
build (`NEXT_PUBLIC_E2E_ENABLED=true`) serve many distinct signer keys
without a rebuild per key — e.g. one wallet per `loadtest/` browser
worker. It is read **only** when `IS_E2E_ENABLED` is true; production
builds never touch that `window` property. Set it via Playwright's
`context.addInitScript` **before** `newPage()`, since it must be present
before the app bundle evaluates the module. An invalid value (not a
`0x`-prefixed 32-byte hex key) throws at module load rather than
silently falling back to the build-time key.

## Commands

Read `package.json` for the canonical list. Highlights:

- `pnpm run dev` — Next dev server
- `pnpm run build` / `pnpm run build:production` — Next build (the
  `:production` variant copies `.env.production` into `.env.local`
  before building)
- `pnpm run format` (Prettier check; `format:fix` writes)
- `pnpm run lint`, `pnpm run typecheck`, `pnpm run test` (Vitest unit
  tests), `pnpm run test:e2e` (Playwright)
- `pnpm run check` — runs validate:config + lint + typecheck + test

## Wallet integration: Reown is permanent

The apps-team standards prefer `@0xsequence/connect`, but this app
**stays on `@reown/appkit*` indefinitely**. Sequence Connect does not
support some Agglayer-specific chains; Reown does. Treat the team's
"migrate to Sequence" guidance as not applicable here and do not flag
Reown in reviews or future assessments.

Practical consequence in `../pnpm-workspace.yaml`: an `overrides` entry
pins `@wagmi/connectors` to `^5.9.9`. Reown's adapter declares
`@wagmi/connectors >= 5.9.9` as an optional dep, which without the
override resolves to v8 (the wagmi-v3 ecosystem) and breaks the Next
build (`Can't resolve '@wagmi/core/tempo'`). The override forces the
v5 line that matches `wagmi@2.x`.

For the same reason, **stay on `wagmi@^2.x`**. Reown 1.8.x's optional
deps and tested peer surface target the v2 ecosystem. wagmi v3 may
work but is not Reown's tested configuration.

## Other known deferrals

These are deliberate gaps against the apps-team standards, tracked but
out of scope for general-purpose changes:

- **Vite migration** — this is a static-export Next.js app and a known
  migration candidate, but not now.
- **Three-tier `tsconfig`** — single-package Next.js app, the three-tier
  shape doesn't apply.
- **Changesets** — repo is `private: true` and never published to npm.
