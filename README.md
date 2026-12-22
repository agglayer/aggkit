<div id="top"></div>
<!-- PROJECT LOGO -->
<br />
<div align="center">

<img src="./.github/assets/aggkit-logo.png#gh-light-mode-only" alt="Logo" width="100">
<img src="./.github/assets/aggkit-logo.png#gh-dark-mode-only" alt="Logo" width="100">

## AggKit

**AggKit** is a modular framework that developers can use to connect networks to the AggLayer

</div>

<br />

## Moving assets between networks: Trails or direct access

Pick the path that matches what you are building.

| | Trails (recommended for supported transfers) | Direct access to the AggKit proxy |
|---|---|---|
| Use it for | Moving a supported token between supported Agglayer networks | Permissionless access, your own claim logic, or custom messaging between networks |
| User experience | One signature | Two transactions: the bridge on the source network and the claim on the destination network |
| Who claims | Trails claims on the destination network, using claim inputs from the AggKit proxy | The caller claims, with the claim inputs from the proxy |
| Start here | [Trails documentation](https://docs.trails.build/get-started) | [SDK](sdk/README.md) or [dev UI](dev_ui/README.md), both talking to the [bridge service](docs/bridge_service.md) behind the proxy |

AggKit no longer claims bridges for you. A transfer that does not go through Trails stays unclaimed until the caller
claims it.

**Availability.** The Trails integration is a pilot on the Bali networks, Agglayer network IDs 82 and 85, in both
directions. It is not available on other networks or routes yet: check the Trails documentation for the networks it
supports before you rely on it.

Direct access is fully permissionless and works on any network behind an AggKit proxy:

- [`sdk/`](sdk/README.md) is the TypeScript SDK (`@agglayer/sdk`). It builds the bridge, claim and approval
  transactions, reads claim inputs and tracks bridge activity. For custom messaging it builds the bridge contract's
  `bridgeMessage` call (`buildBridgeMessage`) and the matching claim (`buildClaimMessageFromHash`).
- [`dev_ui/`](dev_ui/README.md) is a self-hosted web interface to bridge assets and claim them interactively. It
  bridges assets: messages are sent through the SDK or the contract.

## Components

This repository holds one folder per component. Each one is built, tested and documented on its own.

| Component | Folder | What it is |
|---|---|---|
| aggkit | [`aggkit/`](aggkit/) | The AggKit binaries (aggoracle, aggsender, bridge service, ...) and their tools. Go module `github.com/agglayer/aggkit/aggkit`. [README](aggkit/README.md) |
| ger_validator_signer | [`ger_validator_signer/`](ger_validator_signer/) | A GER validator of the AggOracleCommittee v2, its own binary and docker image. Go module `github.com/agglayer/aggkit/ger_validator_signer`. [README](ger_validator_signer/README.md) |
| sdk | [`sdk/`](sdk/) | `@agglayer/sdk`, the TypeScript SDK for the AggLayer API and the aggkit services, published to npm. A package of the pnpm workspace at the root. Its own licence, [`sdk/LICENSE-SOURCE-AVAILABLE`](sdk/LICENSE-SOURCE-AVAILABLE). [README](sdk/README.md) |
| dev_ui | [`dev_ui/`](dev_ui/) | `agglayer-dev-ui`, a configurable, self-hosted bridging interface (Next.js static export served by nginx) built on the sdk and the bridge service API. A package of the pnpm workspace at the root that uses the sdk of this repository. Apache-2.0, [`dev_ui/LICENSE`](dev_ui/LICENSE). [README](dev_ui/README.md) |

At the root of the repository:

- `package.json`, `pnpm-workspace.yaml` and `pnpm-lock.yaml`: the pnpm workspace of the JavaScript and TypeScript components
  (the sdk and the dev_ui). Node version in `.nvmrc`.
- [`docs/`](docs/) and `book.toml`: the documentation, built with mdBook. It has one section per component.
- [`.github/`](.github/): the workflows, Dependabot and the issue and pull request templates. The linter configuration of
  every Go component is the [`.golangci.yml`](.golangci.yml) at the root.

## Build and test

Every component has a `Makefile` with the same targets (`make help` lists them). The `Makefile` at the root runs a target
in every component:

```bash
make build test-unit lint          # in aggkit and ger_validator_signer
make lint COMPONENTS=ger_validator_signer
make -C aggkit build-docker        # or: cd aggkit && make build-docker
```

The Go modules are in the component folders: run `go test ./...` and the like inside them.

The sdk and the dev_ui are built with pnpm from the root (Node 24, see `.nvmrc`); the dev_ui uses the sdk of the
repository:

```bash
pnpm install --frozen-lockfile
pnpm -r build && pnpm -r test
pnpm --filter @agglayer/sdk run lint        # or: cd sdk && pnpm run lint
pnpm --filter agglayer-dev-ui run test      # or: cd dev_ui && pnpm run test
docker build -f dev_ui/Dockerfile -t agglayer-dev-ui .   # the image of the dev_ui, from the root
```

### Continuous integration

[`ci-gate.yml`](.github/workflows/ci-gate.yml) is the entry point of the CI. It detects the components that a pull
request changes, runs the workflows of those (lint, unit tests, mock check and vulnerability check as a matrix over the
Go components, the end-to-end tests of aggkit, the image test of ger_validator_signer, the checks of the sdk, the checks and images of the dev_ui, workflow lint) and reports a
single `ci-gate` check. That is the check to require before merging.

## Releases and images

Each component is released on its own, from a tag that starts with the component, and each one has its own image
package:

| Component | Tag | Image |
|---|---|---|
| aggkit | `aggkit/vX.Y.Z` | `ghcr.io/agglayer/aggkit` |
| ger_validator_signer | `ger_validator_signer/vX.Y.Z` | `ghcr.io/agglayer/ger-validator-signer` |
| dev_ui | `dev_ui/vX.Y.Z` | `ghcr.io/agglayer/agglayer-dev-ui` |

A release is published only from a published GitHub Release and after the approval of a second person. Every image is
tagged `X.Y.Z`, `X.Y.Z-no_shell` and `X.Y.Z-dev` (the `dev_ui` image has no shell variant, so it has only `X.Y.Z`, `X.Y` and `latest`, with no `-no_shell` and no `-dev` tag), signed, and has an SBOM and build provenance. A version that is already
published is never overwritten. A stable release also moves `X.Y` when it is the highest `X.Y.*`. `latest` (only in
`ghcr.io/agglayer/aggkit` and `ghcr.io/agglayer/agglayer-dev-ui`) points to the highest stable version of the package, and
only aggkit releases are marked as the latest GitHub Release.

The 0.12 line keeps its plain `v0.12.x` tags, released from the `release/0.12` branch to `ghcr.io/agglayer/aggkit`
until that line is retired. A `v0.12.x` hotfix moves `0.12` but does not take `latest` from a newer aggkit release.

- [Release lifecycle](docs/release_lifecycle.md): tags, branches, how a release is cut and where it is published.
- [Verifying release images](docs/release_verification.md): signatures, provenance and pinning by digest.

## Contributing

Contributions are very welcomed, the guidelines are currently not available (WIP)

## Support

Feel free to [open an issue](https://github.com/agglayer/aggkit/issues/new) if you have any feature request or bug report.<br />


## License

The components have their own licences:

| Folder | Licence |
|---|---|
| `aggkit/`, `ger_validator_signer/` and the rest of the repository | `MIT OR Apache-2.0`, see below |
| `sdk/` | Polygon Labs Source Available licence, [`sdk/LICENSE-SOURCE-AVAILABLE`](sdk/LICENSE-SOURCE-AVAILABLE) |
| `dev_ui/` | Apache License, Version 2.0, [`dev_ui/LICENSE`](dev_ui/LICENSE) |

Copyright (c) 2024 PT Services DMCC

The Go components are licensed under either of

* Apache License, Version 2.0, ([LICENSE-APACHE](LICENSE-APACHE) or http://www.apache.org/licenses/LICENSE-2.0)
* MIT license ([LICENSE-MIT](LICENSE-MIT) or http://opensource.org/licenses/MIT)

at your option. 

The SPDX license identifier of those components is `MIT OR Apache-2.0`; the one of the sdk is `LicenseRef-PolygonLabs-Source-Available`.
