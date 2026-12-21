# Docker Image

This is the consumption contract for the `agglayer-dev-ui` container image: what it is,
how to configure it, and how a new build gets published. It is written to stand alone —
you should not need any other document in this repo to run the image.

## Where the image is built and published

This folder is the `dev_ui/` folder of the agglayer/aggkit repository. The image is built from the root of that
repository, because it uses the sdk of the same repository (`sdk/`): see "Building the image locally". Its CI
(`.github/workflows/dev_ui-build-image.yml`) builds and smoke-tests it on every change and never publishes it. It is
published from the release tags `dev_ui/vX.Y.Z` by the gated release pipeline of the repository (see "Release process").

## Image reference

```
ghcr.io/agglayer/agglayer-dev-ui:<tag>
```

The package is public: anyone can pull it without logging in. What the agglayer-dev-ui repository published before the
move to this repository stays in the package: the versions `0.1.0` to `0.1.3` (with `0.1` and `latest`) and some
`dispatch-*` builds. They have no signature or attestation, and the release pipeline refuses a version that is already in
the package, so the first release from this repository has to be `0.1.4` or higher.

### Tag scheme

A release of the component `dev_ui` with the tag `dev_ui/vX.Y.Z` (or `dev_ui/vX.Y.Z-<pre>`) publishes these tags (see
[Release lifecycle](../../docs/release_lifecycle.md)):

| Tag | Content |
|---|---|
| `X.Y.Z` (or `X.Y.Z-<pre>`) | The image, `linux/amd64` and `linux/arm64`. |
| `X.Y` | The highest stable `X.Y.*` (stable releases only). |
| `latest` | The highest stable version of the package (stable releases only). |

The dev_ui has no shell variant (it is nginx and an entrypoint script, with a shell), so, unlike the other
components of the repository, it has no `X.Y.Z-no_shell` and no `X.Y.Z-dev` tag: the release pipeline builds one image
and publishes it with these tags only. A pre-release moves no tag. Pin an exact version in a deployment. The version
baked into `/version.json` is `X.Y.Z`. Every image is signed with cosign (keyless) and every platform image has a build
provenance attestation and an SBOM: how to verify them is in
[Verifying release images](../../docs/release_verification.md), with the component `dev_ui`.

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

Images are published only by the gated release pipeline of the repository, from a published GitHub Release for a tag
`dev_ui/vX.Y.Z`. A tag push or a workflow dispatch never starts a release, and no workflow publishes with the token of a
pull request or a branch.

1. A release manager creates the tag `dev_ui/vX.Y.Z` (or `dev_ui/vX.Y.Z-<pre>`) on a commit of `develop` or of a
   `release/dev_ui/*` branch, and publishes a GitHub Release for it titled `dev_ui vX.Y.Z`.
2. `.github/workflows/dev_ui-release.yml` calls `release-component.yml`: preflight (tag, commit, ancestry, title, release
   target, version not published yet), then build (the two platform images, with no shell variant, are built from the root of the repository with
   `dev_ui/Dockerfile`, attested and staged by digest; the staged image is started and the `/version.json` that it serves
   must name the release and the commit), then the `publish-ghcr` job, which waits for the approval of a member of
   `release-approvers` other than the person who published the release in the environment `release-dev_ui`, verifies the
   attestations, copies exactly the staged images to `ghcr.io/agglayer/agglayer-dev-ui`, signs them and verifies the result.

The details, the settings that protect it and how to verify an image are in
[Release lifecycle](../../docs/release_lifecycle.md),
[Verifying release images](../../docs/release_verification.md) and
[Release settings runbook](../../docs/release_admin_runbook.md).

## Rollback

Because tags are immutable per publish (a given `X.Y.Z` is only ever written once, at
that release), rolling back is pinning a previous tag:

```bash
docker run -d -p 8080:80 \
  -v /path/to/config.json:/etc/agglayer-dev-ui/config.json:ro \
  ghcr.io/agglayer/agglayer-dev-ui:<previous version>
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

## Known deviations from the apps-team conventions

The image deliberately diverges from two conventions of the team's standard Docker setup:

- **GHCR instead of GCP Artifact Registry.** The team standard routes images through a shared release pipeline that
  publishes to GCP Artifact Registry as part of an internal deployment path. The dev_ui is a self-hosted, operator-run
  artifact (like `ghcr.io/agglayer/aggkit`), not a Polygon Labs backend service, so it is published to
  `ghcr.io/agglayer/agglayer-dev-ui`, where its earlier images already are.
- **No `.changeset`.** The package is `private: true` and never published to npm (see `AGENTS.md`, "Other known
  deferrals"), so the changeset machinery that the standard requires for workspace-package PRs does not apply: the image
  tag comes from the release tag.
