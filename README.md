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

## Components

This repository holds one folder per component. Each one is built, tested and documented on its own.

| Component | Folder | What it is |
|---|---|---|
| aggkit | [`aggkit/`](aggkit/) | The AggKit binaries (aggoracle, aggsender, bridge service, ...) and their tools. Go module `github.com/agglayer/aggkit/aggkit`. [README](aggkit/README.md) |
| ger_validator_signer | [`ger_validator_signer/`](ger_validator_signer/) | A GER validator of the AggOracleCommittee v2, its own binary and docker image. Go module `github.com/agglayer/aggkit/ger_validator_signer`. [README](ger_validator_signer/README.md) |

At the root of the repository:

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

### Continuous integration

[`ci-gate.yml`](.github/workflows/ci-gate.yml) is the entry point of the CI. It detects the components that a pull
request changes, runs the workflows of those (lint, unit tests, mock check and vulnerability check as a matrix over the
Go components, the end-to-end tests of aggkit, the image test of ger_validator_signer, workflow lint) and reports a
single `ci-gate` check. That is the check to require before merging.

## Contributing

Contributions are very welcomed, the guidelines are currently not available (WIP)

## Support

Feel free to [open an issue](https://github.com/agglayer/aggkit/issues/new) if you have any feature request or bug report.<br />


## License

Copyright (c) 2024 PT Services DMCC

Licensed under either of

* Apache License, Version 2.0, ([LICENSE-APACHE](LICENSE-APACHE) or http://www.apache.org/licenses/LICENSE-2.0)
* MIT license ([LICENSE-MIT](LICENSE-MIT) or http://opensource.org/licenses/MIT)

at your option. 

The SPDX license identifier for this project is `MIT OR Apache-2.0`.
