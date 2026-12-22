# Release guide

`@agglayer/sdk` is released from the `agglayer/aggkit` repository, from tags of the form `sdk/vX.Y.Z`, through a gated
pipeline: the release has to be approved by a second person before the package is published. The full description is in
[docs/release_sdk.md](../docs/release_sdk.md); this page is the short version for whoever cuts a release.

## Channels

| Version | Dist-tag | Install |
| --- | --- | --- |
| `X.Y.Z` | `latest` | `npm install @agglayer/sdk` |
| `X.Y.Z-beta.N` | `beta` | `npm install @agglayer/sdk@beta` |
| `X.Y.Z-alpha.N` | `alpha` | `npm install @agglayer/sdk@alpha` |

The dist-tag comes from the version in `package.json`. Any other pre-release is refused. A channel only moves forward: the release of an older line (`1.2.5` after `2.0.0`) is published under `release-1.2`, see [docs/release_sdk.md](../docs/release_sdk.md).

## Cutting a release

1. Set `version` in `sdk/package.json` and merge it into `develop` with a pull request (or into a `release/sdk/*` branch for a
   fix of an older line). CI runs the type check, the lint, the format check, the tests and the build on the pull request;
   the release run runs them again.
2. A member of the `release-manager` team creates the tag `sdk/vX.Y.Z` (`sdk/vX.Y.Z-beta.N`, ...) on that commit and
   publishes a GitHub Release for it, titled `sdk vX.Y.Z`, marked as a pre-release for an alpha or a beta.
3. The `Release sdk` workflow starts: it checks the tag and the package, builds, packs and attests the tarball, and then waits
   for a reviewer of the environment `release-sdk` (not the person who published the release) to approve it.
4. After that approval the tarball is staged on npm (`npm stage publish`): it is **not on the registry yet**. A maintainer
   of `@agglayer/sdk` approves the staged version on npm with two-factor authentication (the Staged Packages tab of npmjs.com,
   or `npm stage approve <stage-id>`); the summary of the run says what to approve.
5. After the approval, run `scripts/release/verify_npm_published.sh` (the command is at the end of the run summary). Releases
   are immutable: a published version is never published again, release a new one instead.

Nothing starts from a tag push or a manual run, and there is no way to publish from a laptop: the package can only be
published by the pipeline. Do not run `npm publish`.

## Troubleshooting

- *The version of `package.json` is not the version of the tag*: preflight stops and nothing is published. A published
  release and its tag can not be changed (releases are immutable), so fix the version and release the next one.
- *Lint, tests or build fail in the release run*: the release stops before the approval. Fix on `develop` and release a new
  version.
- *The audit of the signatures fails*: a dependency has a bad registry signature. Do not release; find out which one with
  `npm audit signatures` in a project that installs the packed tarball.

Changelog generation (`pnpm run changelog`) is not part of the release.
