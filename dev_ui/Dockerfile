# syntax=docker/dockerfile:1
#
# Multi-stage build for agglayer-dev-ui: Node/pnpm build -> static export ->
# nginx:alpine runtime. Runtime-configurable via a mounted config.json (see
# entrypoint.sh) -- no Node, pnpm, source, or node_modules ship in the final
# image.
#
# The dev_ui is a package of the pnpm workspace at the root of the repository and
# uses the sdk of the same repository (sdk/), so the build context is the root of
# the repository, identically locally and in CI:
#   docker build -f dev_ui/Dockerfile -t agglayer-dev-ui .
# The .dockerignore at the root keeps everything but the workspace, the sdk and the
# dev_ui out of the context.

# =============================================================================
# Stage: app-builder
# =============================================================================
# Both base images (app-builder and runtime) are pinned by digest, the
# multi-arch index, so linux/amd64 and linux/arm64 both resolve. Dependabot's
# docker ecosystem bumps tag and digest together.
FROM node:25-slim@sha256:81db02c4b671288a03915da9534dbd54f96d0e7c24d80ccc54f5b36b2e684370 AS app-builder

# Pin to pnpm 10.30.3 per package.json's packageManager field, on Node 24 per
# .nvmrc / package.json engines.node -- do not mirror whatever Node version
# happens to run the local shell.
RUN corepack enable && corepack prepare pnpm@10.30.3 --activate

WORKDIR /app

# Copy only the manifests needed to resolve the dependency graph first, so
# this (expensive) layer is cached across source-only changes. The workspace
# has two packages, the sdk and the dev_ui; the lockfile is the one of the root,
# and no install script runs (.npmrc).
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml .npmrc ./
COPY sdk/package.json sdk/package.json
COPY dev_ui/package.json dev_ui/package.json
RUN pnpm install --frozen-lockfile --filter agglayer-dev-ui...

COPY sdk sdk
COPY dev_ui dev_ui

# The dev_ui consumes the sdk of this repository ("workspace:*"), built from
# source: nothing is fetched from a registry for it.
RUN pnpm --filter @agglayer/sdk run build

WORKDIR /app/dev_ui

# A-1 §6.3(a) binding constraint: the builder must NOT set or forward
# NEXT_PUBLIC_AGGKIT_PROXY. It is a build-time-only affordance for local dev /
# Cloudflare Workers builds (baked into the JS bundle by Next at build time);
# in a container the mounted config.json is the only configuration mechanism
# (see entrypoint.sh). build:production also copies .env.production over
# .env.local and deletes .env.staging -- .env.production is deliberately
# empty of NEXT_PUBLIC_* values (see its own header comment), so this build
# never bakes in a WalletConnect/Reown project id, an aggkit-proxy override,
# or any E2E value. The project id is a RUNTIME value instead: it comes from
# the mounted config.json's `walletConnect.projectId` field (see
# entrypoint.sh's structural validation and docs/config.md), settable per
# container instance with no rebuild. A container run with no real project
# id mounted (or the baked default's placeholder) runs Reown AppKit in the
# documented degraded `basic: true` mode -- see app/context/wallet.tsx.
#
# DEV_UI_BUILD_COMMIT / DEV_UI_BUILD_VERSION: forwarded to
# scripts/writeVersionInfo.mjs (invoked by build:production) so the baked
# public/version.json reflects the real commit and released version instead
# of falling back to "unknown" / package.json's untouched placeholder. This
# stage has no .git directory (the context has no .git), so a build
# pipeline that knows both must pass them in as build args; unset here (a
# plain `docker build`) writeVersionInfo.mjs falls back to "unknown" /
# package.json as before.
#
# The release pipeline (.github/workflows/release-component.yml) passes the same
# build arguments to every component: VERSION is the release version with a
# leading "v" (v1.2.3) and GIT_REV the short commit. When they are set they win
# over DEV_UI_BUILD_*, and the version is baked without the "v".
ARG DEV_UI_BUILD_COMMIT
ARG DEV_UI_BUILD_VERSION
ARG VERSION
ARG GIT_REV
RUN set -eu; \
    [ -z "${GIT_REV:-}" ] || export DEV_UI_BUILD_COMMIT="${GIT_REV}"; \
    [ -z "${VERSION:-}" ] || export DEV_UI_BUILD_VERSION="${VERSION#v}"; \
    pnpm run build:production

# =============================================================================
# Stage: runtime
# =============================================================================
FROM nginx:1.31.11-alpine@sha256:25a0ee122bb000ec1286aa01f6dd34c8e01fb1a2c730e723398c513093cdc2c8 AS runtime

# jq is used by entrypoint.sh for a structural (non-schema) validation check
# of a mounted config.json. This runtime image has no Node, so the app's own
# Zod schema (config/configSchema.mjs) cannot run here -- see entrypoint.sh's
# header comment for the explicit limitations of the jq-based check.
RUN apk add --no-cache jq

COPY dev_ui/nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=app-builder /app/dev_ui/out /usr/share/nginx/html
COPY dev_ui/entrypoint.sh /entrypoint.sh
RUN chmod +x /entrypoint.sh

# See nginx.conf for the listen directive this matches.
EXPOSE 80

ENTRYPOINT ["/entrypoint.sh"]
