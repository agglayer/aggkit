<div id="top"></div>
<!-- PROJECT LOGO -->
<br />
<div align="center">

<img src="../.github/assets/aggkit-logo.png#gh-light-mode-only" alt="Logo" width="100">
<img src="../.github/assets/aggkit-logo.png#gh-dark-mode-only" alt="Logo" width="100">

## AggKit

**AggKit** is a modular framework that developers can use to connect networks to the AggLayer

</div>

<br />

> **Moving assets between networks?** [Trails](https://docs.trails.build/get-started) is the recommended path for
> [supported transfers](https://docs.trails.build/resources/supported-chains): one signature, and Trails claims on the destination network. To use the proxy directly, with your
> own claims or custom messaging, see the [decision guide](../README.md#moving-assets-between-networks-trails-or-direct-access).

This is the aggkit component of the [AggKit repository](../README.md). The commands of this page, and of the
documentation of aggkit, run in this folder (`aggkit/`): from the root of the repository use `make -C aggkit <target>`.

## Getting Started

### Pre-requisites

Setup Kurtosis following these instructions: [Kurtosis CDK Getting Started](https://github.com/0xPolygon/kurtosis-cdk?tab=readme-ov-file#getting-started)

### Local Testing

- You can run locally against kurtosis-cdk environment using: [docs/local_debug.md](../docs/local_debug.md)

### Build locally

You can locally build a production release of AggKit CLI + AggKit with:

```
make build
```

### Run locally

You can build and run a debug binary locally using:

1. build the `aggkit` binary
```bash
make build-aggkit
```

2. run the `aggkit` binary
```bash
cd aggkit/target/
aggkit run --cfg <CONFIG_FILE> --components <COMPONENTS_TO_RUN>
```

### Running with Kurtosis

1. Run your kurtosis environment
2. build `cdk-erigon` and make it available in your system's PATH
3. Run `scripts/local_config`

## Contributing

Contributions are very welcomed, the guidelines are currently not available (WIP)

## Support

Feel free to [open an issue](https://github.com/agglayer/aggkit/issues/new) if you have any feature request or bug report.<br />


## License

Copyright (c) 2024 PT Services DMCC

Licensed under either of

* Apache License, Version 2.0, ([LICENSE-APACHE](../LICENSE-APACHE) or http://www.apache.org/licenses/LICENSE-2.0)
* MIT license ([LICENSE-MIT](../LICENSE-MIT) or http://opensource.org/licenses/MIT)

at your option. 

The SPDX license identifier for this project is `MIT OR Apache-2.0`.

