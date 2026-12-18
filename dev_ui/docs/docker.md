# Docker Image

This is the consumption contract for the `agglayer-dev-ui` container image: what it is,
how to configure it, and how a new build gets published. It is written to stand alone —
you should not need any other document in this repo to run the image.

## Where the image is built and published

This folder is the `dev_ui/` folder of the agglayer/aggkit repository. The image is built from the root of that
repository, because it uses the sdk of the same repository (`sdk/`): see "Building the image locally". Its CI
(`.github/workflows/dev_ui-build-image.yml`) builds and smoke-tests it and never publishes it.

**Publishing has not moved yet.** The image `ghcr.io/agglayer/agglayer-dev-ui` is still published by
`docker-publish.yaml` in the agglayer/agglayer-dev-ui repository, and "Tag scheme" and "Release process" below describe
that workflow. They change when the release of the dev_ui moves here.

## Status: images are published via `workflow_dispatch`

Multiple images have been published to GHCR from this branch via `workflow_dispatch`
(see the "Tag scheme" table below for the `dispatch-<ref>-<sha>-<run-id>` naming), and
have been verified pullable **anonymously** (no `docker login` needed) — the GHCR
package's visibility is public. A tagged, non-prerelease `release: published` event
(the "Cutting a release" path below) has not yet occurred against this repo, so no
semver or `latest` tag exists yet; only dispatch-tagged images do.

## Image reference

```
ghcr.io/agglayer/agglayer-dev-ui:<tag>
```

### Tag scheme

Tags are computed by the "Compute image tags" step in
`.github/workflows/docker-publish.yaml:129-189`:

| Trigger | Tags produced |
|---|---|
| GitHub Release, non-prerelease, semver `X.Y.Z` (or `vX.Y.Z`) | `X.Y.Z`, `X.Y`, `latest` |
| GitHub Release, prerelease (either the GitHub "prerelease" flag, or a semver `-suffix` such as `1.2.3-rc.1`) | `X.Y.Z` (or `X.Y.Z-suffix`) only — never `X.Y`, never `latest` |
| `workflow_dispatch` | `dispatch-<sanitized-ref>-<short-sha>-<run-id>` |

Every dispatch tag carries the literal `dispatch-` prefix, which cannot collide with a
semver tag or with `latest` — see the workflow's header comment
(`.github/workflows/docker-publish.yaml:29-44`) for why this is a structural guarantee,
not just a runtime check (the workflow also asserts it at runtime as defense in depth).

## Ports

The container listens on port **80** (`Dockerfile:111` `EXPOSE 80`, matching
`nginx.conf:4` `listen 80;`).

```bash
docker run -p 8080:80 ghcr.io/agglayer/agglayer-dev-ui:<tag>
```

## Configuration: mounting `config.json`

The image is configured entirely through a single JSON file, bind-mounted at:

```
/etc/agglayer-dev-ui/config.json
```

(`entrypoint.sh:36` `MOUNTED_CONFIG="/etc/agglayer-dev-ui/config.json"`.) The schema is
documented in [`docs/config.md`](./config.md).

### Copy-pasteable example

```bash
docker run -d \
  --name agglayer-dev-ui \
  -p 8080:80 \
  -v /path/to/your/config.json:/etc/agglayer-dev-ui/config.json:ro \
  ghcr.io/agglayer/agglayer-dev-ui:<tag>
```

Then open `http://localhost:8080`.

### Mounting is effectively mandatory

The image ships with a **baked-in default config** — the repo's own committed root
`config.json`, copied into the webroot at build time (`Dockerfile:106`
`COPY --from=app-builder /app/dev_ui/out /usr/share/nginx/html`). That default's `mainnet` and
`testnet` app modes point `aggkitProxy` at placeholder hosts
(`https://PLACEHOLDER-mainnet-aggkit-proxy`, `https://PLACEHOLDER-testnet-aggkit-proxy`)
that do not resolve. The baked default **passes
validation and starts the container, but does not work end-to-end** for any mode that
talks to a real aggkit backend. If you run the image with no `-v` mount, the entrypoint
prints a loud warning to this effect (`entrypoint.sh:89-97`) and serves the baked default
anyway — it does not refuse to start. Treat mounting a real `config.json` as a required
step, not an optional override.

The mounted `config.json`'s `walletConnect.projectId` field (the Reown/WalletConnect
project ID) is also part of this contract — see
[docs/config.md](./config.md#walletconnect--reown-walletconnectprojectid). Unlike
`NEXT_PUBLIC_PROJECT_ID`, this value is **read at runtime, not baked into the JS bundle**:
`build:production`'s `.env.production` deliberately never sets that env var (see
`Dockerfile:80-93`), so every published image reads whatever `walletConnect.projectId`
value the operator mounts. Leaving it at the baked default's placeholder
(`YOUR_PROJECT_ID_HERE`) runs Reown AppKit in the documented degraded `basic: true` mode
(injected-wallet connect works, WalletConnect-cloud features are skipped); mounting a
`config.json` with a real project id from https://cloud.reown.com enables full AppKit
functionality, per container instance, with no rebuild. See "Proof: the same image, two
different project ids" below.

### Precedence: mounted file vs. baked default

There are exactly two states, decided once at container start by `entrypoint.sh:72-98`:

1. **A regular file exists at `/etc/agglayer-dev-ui/config.json`.** It is validated
   (see below). If valid, it is copied over the webroot's `config.json`
   (`entrypoint.sh:78` `cp "$MOUNTED_CONFIG" "$WEBROOT_CONFIG"`) and served from then on.
   If invalid, the container **exits immediately with a non-zero status** and never
   starts nginx (`entrypoint.sh:75-77`).
2. **Nothing is mounted.** The baked-in default (the webroot's own `config.json`, copied
   in at build time) is served unmodified, after printing the warning described above.

There is no merge of the two, and no environment-variable-based configuration mechanism
at all in the container — the entrypoint does **not** read `NEXT_PUBLIC_AGGKIT_PROXY` or
any other env var to synthesize or override config (see
[`docs/config.md`](./config.md#environment-variables) for why that variable has no effect
here). The mounted file (or the baked default, if nothing is mounted) is the single, only
source of configuration — including each mode's `aggkitProxy` value (see
[docs/config.md](./config.md#aggkit-bridge-apis-aggkitproxy)).

If the host path passed to `-v` does not exist, Docker creates an empty directory at the
container-side mount point rather than failing the `docker run` — this is a classic typo
failure mode. The entrypoint detects that case specifically (a path that exists but is
not a regular file) and fails loudly with a dedicated message rather than silently
falling through to the baked default (`entrypoint.sh:80-88`).

### Proof: the same image, two different project ids

This is the property that makes the image production-usable: **one built image, run
twice, with two mounted `config.json` files carrying different `walletConnect.projectId`
values, produces two different AppKit sessions** — not one frozen build-time value.
Verified (D0e) by running the identical image digest twice with disjoint project ids and
capturing the browser's own outgoing network requests (Reown AppKit forwards `projectId`
to its remote-config/RPC endpoints on init):

```
run A: mounted config.json walletConnect.projectId = "proof-project-id-AAA111"
  -> https://api.web3modal.org/appkit/v1/config?projectId=proof-project-id-AAA111&...
  -> https://rpc.walletconnect.org/v1/?...&projectId=proof-project-id-AAA111
  (zero requests contain "BBB222")

run B: SAME image digest, mounted config.json walletConnect.projectId = "proof-project-id-BBB222"
  -> https://api.web3modal.org/appkit/v1/config?projectId=proof-project-id-BBB222&...
  -> https://rpc.walletconnect.org/v1/?...&projectId=proof-project-id-BBB222
  (zero requests contain "AAA111")
```

`docker inspect --format '{{.Image}}'` confirmed both containers ran the exact same image
content digest — this is one build, reconfigured twice at `docker run` time. Contrast
this with `NEXT_PUBLIC_AGGKIT_PROXY`, which genuinely has no effect in a container (see
above) because it is inlined at build time; `walletConnect.projectId` behaves oppositely
by design.

The container also **fails loudly** (non-zero exit, no nginx start) when
`walletConnect.projectId` is missing or empty — see "Validation is structural only" below
and `entrypoint.sh:44-70`.

### Validation is structural only — not a substitute for the app's schema

The runtime (`nginx:alpine`) stage has no Node.js, so the app's real validator
(`config/configValidator.mjs`, a Zod schema) cannot run inside the container. The
entrypoint instead runs a **`jq`-based structural check** (`entrypoint.sh:44-70`), which
verifies only:

1. The file is well-formed JSON (`jq empty`).
2. A small set of required top-level fields exist and have the right JSON *type*:
   - `chains` is a non-empty object
   - `appModes.default` is a string
   - `appModes.configs` is a non-empty object **containing the key named by
     `appModes.default`**
   - `autoclaim` is an object
   - `externalLinks` is an object
   - `walletConnect.projectId` is a non-empty string

**This check does not validate:** URL formats or reachability, individual chain object
shapes, `chainKeys` entries referencing chains that don't exist, `autoclaim`/`currency`
field types, or duplicate `networkId`s across chains — any of the semantic rules that
`config/configValidator.mjs` enforces. A config that is well-formed JSON with the right
top-level shape can pass this check and container startup, and then **fail at the
browser**, where the app's real Zod validation runs (behind `AppConfigGate`, rendering
its `data-test-id="app-config-error"` screen). Always run the repo's real validator
against a candidate `config.json` before mounting it — from a checkout of the repository, in `dev_ui/`:

```bash
pnpm run validate:config -- /path/to/your/config.json
```

(with no argument it validates the `config.json` of this folder). See
[`docs/config.md`](./config.md#validation).

## Cache semantics

Verified response headers from a running container (see
`plans/dev-ui-docker-ghcr/c2-runtime-config-proof.md` §2–3):

| Path | `Cache-Control` | Why |
|---|---|---|
| `/config.json` | `no-store` | `nginx.conf:17-20`. A container restart with a different mounted `config.json` must be reflected on the very next request — nothing may cache a stale config, in the browser or in an intermediary proxy. Belt-and-braces with the app's own `fetch(..., { cache: 'no-store' })` (`app/configLoader.ts:27`). |
| `/_next/static/*` | `public, max-age=31536000, immutable` | `nginx.conf:25-28`. Next's static export content-hashes every asset under this path, so the path itself changes whenever the content does — safe to cache forever. |

## Runtime config is read once per page load

The app fetches `/config.json` exactly once, when it mounts, plus once per explicit user
"Retry" click after a failed fetch. There is no polling, no automatic re-fetch, and no
way to push new configuration into an already-loaded page. To apply a new
`config.json`, either restart the container (after replacing the mounted file) or simply
reload the browser tab if the container is already serving the new file. See
`plans/dev-ui-docker-ghcr/a1-runtime-config-design.md` §8 for the full rationale
(in short: `@agglayer/sdk`'s chain registry is an append-only singleton with no reset
path, so re-initializing the app in place without a reload/restart could leave stale
chain data resident).

## Image size and startup time

Measured (see `plans/dev-ui-docker-ghcr-plan.md:432`): image size **106MB** (29MB
compressed), and **286ms** from container start to the first HTTP 200 response. These
numbers are for the specific verification build described in that plan step and are not
re-measured on every publish; expect them to be representative, not exact, for any given
tag.

## Building the image locally

The build context is the root of the repository (the image is built with the sdk of the same
repository, from source: nothing of it is fetched from a registry), and the Dockerfile is
`dev_ui/Dockerfile`:

```bash
docker build -f dev_ui/Dockerfile -t agglayer-dev-ui .
```

`.dockerignore` at the root keeps everything but the pnpm workspace, `sdk/` and `dev_ui/` out of the
context. The same command works identically locally and in CI. Build arguments `DEV_UI_BUILD_COMMIT`
and `DEV_UI_BUILD_VERSION` set the commit and the version that `/version.json` reports. The loadtest
image is built the same way, with `-f dev_ui/Dockerfile.loadtest`.

## Release process

This section describes the workflow of the agglayer/agglayer-dev-ui repository, which still publishes the image.

### Prerequisite for either path: the workflow must be on `main`

**`.github/workflows/docker-publish.yaml` must be merged to this repo's default branch
(`main`) before either a release or a `workflow_dispatch` publish can occur.** This is a
hard GitHub Actions rule, not specific to this repo: both the `release` and
`workflow_dispatch` triggers are only registered against a workflow file once that file
is present on the default branch — GitHub does not honor either trigger for a workflow
that exists only on a feature branch.

As of this writing, `docker-publish.yaml` exists only on `feat/aggkit-backend` (not yet
merged to `main`), and this is exactly what the first real dispatch attempt hit:

```
$ gh workflow run docker-publish.yaml --repo agglayer/agglayer-dev-ui --ref feat/aggkit-backend
HTTP 404: workflow docker-publish.yaml not found on the default branch
(https://api.github.com/repos/agglayer/agglayer-dev-ui/actions/workflows/docker-publish.yaml)
```

Contrast this with W-2's **PR-triggered** run, which executed successfully on this same
branch (run `31535596365`, "Docker PR Build and Smoke Test", success in 2m21s) — a
`pull_request` trigger runs from the PR's own branch and does not require the workflow
file to be on `main`. `release` and `workflow_dispatch` are different: both require the
workflow file on the default branch to be dispatchable/registered at all, regardless of
which branch, tag, or SHA the triggered run itself then checks out or builds.

### Cutting a release (the normal path)

Publishing `ghcr.io/agglayer/agglayer-dev-ui:<tag>` happens automatically when a GitHub
Release is published against this repo (`release: published` in
`.github/workflows/docker-publish.yaml:47-49`). Cut a release the usual way (tag a
commit `vX.Y.Z` or `X.Y.Z`, publish a GitHub Release against it) and the workflow builds
and pushes the image with the tag set described above. Mark the release as a GitHub
"prerelease" (or use a semver `-suffix`, e.g. `1.2.3-rc.1`) if it should not move
`latest` or the `X.Y` tag.

**This only works once `docker-publish.yaml` is merged to `main`** — see "Prerequisite
for either path" above. Publishing a GitHub Release while the workflow file exists only
on a feature branch will not trigger a build.

### Building an arbitrary branch via dispatch

You can also build and publish an image from any branch, tag, or full commit SHA that is
**already reachable in the repository** by running the workflow via
`workflow_dispatch`, passing the desired revision as the `ref` input.

**Documented limitation: `workflow_dispatch` requires `docker-publish.yaml` to already be
merged to `main`.** See "Prerequisite for either path" above — this is a separate
constraint from the bare-SHA one below, and it is the one that actually blocked the
first real dispatch attempt (`HTTP 404: workflow docker-publish.yaml not found on the
default branch`). Merging the workflow file to `main` is required before any dispatch
can be fired at all, regardless of which branch/tag/SHA you intend to pass as the `ref`
input.

**Documented limitation: `workflow_dispatch` cannot target a bare commit SHA.** The ref
you pick when firing the dispatch event itself (the branch selector in the "Run workflow"
button, or `--ref` on `gh workflow run` / the REST API) must be an existing branch or
tag — GitHub uses that ref to decide which version of the workflow file to run, and its
API rejects a bare SHA there. This is a separate thing from the workflow's own `ref`
input, which **is** just a string forwarded to `actions/checkout` and does accept a full
commit SHA (the checkout uses `fetch-depth: 0` so an arbitrary SHA is resolvable). See
`.github/workflows/docker-publish.yaml:9-19` for the full explanation.

**Net effect:** to publish an unreleased commit that has no branch or tag yet, push it to
a branch (or tag it) first, then dispatch the workflow against that branch/tag, passing
whichever revision you actually want built (branch name, tag, or full SHA) as the `ref`
input.

```bash
git push origin HEAD:my-temp-branch
gh workflow run docker-publish.yaml --ref my-temp-branch -f ref=my-temp-branch
```

Dispatch builds are tagged `dispatch-<ref>-<sha>-<run_id>` and can never collide with a
semver tag or move `latest` (see "Tag scheme" above).

## Rollback

Because tags are immutable per publish (a given `X.Y.Z` is only ever written once, at
that release), rolling back is pinning a previous tag:

```bash
docker run -d -p 8080:80 \
  -v /path/to/config.json:/etc/agglayer-dev-ui/config.json:ro \
  ghcr.io/agglayer/agglayer-dev-ui:X.Y.Z-1
```

For a running deployment, this typically means changing the image tag in whatever
orchestrator/compose file references it and redeploying — there is no in-image rollback
mechanism, and none is needed: the container has no persistent state, so replacing the
image and reusing the same mounted `config.json` is sufficient. See
[`docs/deployment.md`](./deployment.md) for this alongside the Cloudflare Worker rollback
path.

## The generated `public/config.json` artifact (background, for context)

The image's webroot `config.json` ultimately comes from this repo's root `config.json`
via a generated, gitignored intermediate file, `public/config.json`, produced by
`node scripts/syncPublicConfig.mjs` and consumed by `next build`'s static-asset copy.
This is a build-time mechanism, not something the running container does — see
[`docs/config.md`](./config.md) for the full explanation of that pipeline and its
implications for local development.

## Known deviations from `docs/team-standards.md`

This image and its publish workflow deliberately diverge from a few conventions in
`docs/team-standards.md`. Recorded here per that document's expectation that deviations
be explained, not silently made:

- **GHCR instead of GCP Artifact Registry** (`docs/team-standards.md:114,168,210`). The
  team standard's Dockerfile/release conventions route through the shared
  `docker-release-trigger.yml` → `apps-docker-release.yml` pipeline, which publishes to
  GCP Artifact Registry as part of the dry-dock/Kargo deployment path. This repo instead
  publishes directly to `ghcr.io/agglayer/agglayer-dev-ui` via its own
  `.github/workflows/docker-publish.yaml`. Rationale: `agglayer-dev-ui` is a
  self-hosted, operator-run artifact (like `ghcr.io/agglayer/aggkit`), not a GCP-deployed
  Polygon Labs backend service — there is no dry-dock stage or Kargo project for it, and
  GHCR is where its sibling `agglayer/*` images already live.
- **No `.changeset`** (`docs/team-standards.md:80-90`). This repo is `private: true` and
  never published to npm (see `CLAUDE.md`'s "Other known deferrals"), so the changeset
  machinery the team standard requires for workspace-package PRs and Docker release tags
  does not apply here — there is no npm package whose version a changeset would bump, and
  the image tag is instead derived directly from the GitHub Release tag (see "Tag
  scheme" above).
- **Workflow logic inline, not under `.github/scripts/`** (deviates from
  `docs/team-standards.md:105-109`, "Keep workflow YAML thin"). The tag-computation and
  smoke-test logic in `docker-publish.yaml` lives inline in `run:` steps rather than in a
  separate script file. Accepted as a one-workflow-file exception; the logic is under 70
  lines total and heavily commented in place.
- **`concurrency.cancel-in-progress: false`**, unlike this repo's `deploy.yaml`/
  `e2e.yaml` (`.github/workflows/docker-publish.yaml:62-70`). A cancelled build mid-push
  could leave a partially-written manifest or tag in GHCR; overlapping runs (e.g. a
  release publish racing a manual dispatch) queue and run strictly serially instead.
