# Releasing @agglayer/sdk

The `sdk` component is the npm package [`@agglayer/sdk`](https://www.npmjs.com/package/@agglayer/sdk), in the folder [`sdk/`](../sdk/). It is released like the other components: from its own tag, through one gated pipeline, with two approvals: a second person approves the deployment on GitHub, and a maintainer of the package approves the staged version on npm with two-factor authentication. This page is for the people who release it, for the ones who install it and for the administrators of the settings. The pipeline for container images is in [Release lifecycle](./release_lifecycle.md); the sdk uses the sibling workflow `release-component-npm.yml`.

## Versions, tags and dist-tags

A release of the sdk has a tag `sdk/vX.Y.Z`, `sdk/vX.Y.Z-alpha.N` or `sdk/vX.Y.Z-beta.N`, on a commit of `develop` or of a `release/sdk/*` branch, and a GitHub Release titled `sdk vX.Y.Z[-alpha.N|-beta.N]`, marked as a pre-release for an alpha or beta. Only the sdk releases of these three shapes can be published, and the version in `sdk/package.json` of the tagged commit must be the version of the tag: bump it in a pull request before tagging.

| Version | Dist-tag | Install |
| --- | --- | --- |
| `X.Y.Z` | `latest` | `npm install @agglayer/sdk` |
| `X.Y.Z-beta.N` | `beta` | `npm install @agglayer/sdk@beta` |
| `X.Y.Z-alpha.N` | `alpha` | `npm install @agglayer/sdk@alpha` |

The dist-tag is computed from the version in `package.json`, never from the tag name or from the event that started the run; any other pre-release (`rc`, `dev`, ...) is refused. The `dev` channel of the old repository does not exist any more.

A channel only moves forward. `preflight` asks the registry which version the channel (`latest`, `beta` or `alpha`) points to, and the release takes the channel only when its version has a higher semver precedence. A version that is not higher is the release of an older line, for example `1.2.5` after `2.0.0`, and it is published under a dist-tag of its own line instead: `release-1.2` (`release-1.2-beta` and `release-1.2-alpha` for pre-releases), installed with `npm install @agglayer/sdk@release-1.2`. It is published and not refused because this pipeline is the only way to publish the package, so refusing would leave an old line without a way to ship a fix; and it never moves `latest`, `beta` or `alpha` backwards. The `publish` job asks again after the approval and stops if another release moved the channel in the meantime. If the registry cannot be asked, or a channel points to something that is not a semver version, the release stops.

### The state of the package on npm today

- `latest` is `1.0.0-beta.22`, so `npm install @agglayer/sdk` installs that beta and not a stable release, and the `beta` dist-tag is `1.0.0-beta.34`. The first stable `X.Y.Z` released by this pipeline takes `latest` (a stable version is higher than any pre-release); until then, install with `@beta`.
- The dist-tags `snapshot` and `dev`, and their versions, come from the old repository. This pipeline never updates them. They are to be cleaned up by the npm owners after the first release from this repository (`npm dist-tag rm @agglayer/sdk snapshot`, the same for `dev`; a published version cannot be removed by a dist-tag change).

## Cutting a release

1. Open a pull request that sets `version` in `sdk/package.json` and merge it into `develop` (or a `release/sdk/*` branch).
2. A member of `release-manager` creates the tag `sdk/vX.Y.Z[-pre]` on that commit and publishes the GitHub Release for it, with the title above. Tags are limited by the tag ruleset, and nothing starts from a tag push or a manual run: publishing the release starts `sdk-release.yml`.
3. The run goes through `preflight` and `build`, and then `publish` waits in the environment `release-sdk`. A reviewer who is not the person who published the release approves it. The reviewer decides on the package that was built: the `build` summary has the name of the tarball, its sha256 and its integrity, and its contents.
4. After that approval the job verifies the attestation of the tarball and stages it with `npm stage publish`. **The version is not on npm yet.** The job summary ("Staged on npm, waiting for the approval of a maintainer") names the package, the version and the dist-tag, gives the sha256 and the integrity that the staged tarball must have, and has the output of `npm stage publish` with the stage.
5. A maintainer of `@agglayer/sdk` with publish access approves the staged version on npm with two-factor authentication: on npmjs.com the Staged Packages tab (find the version, check it, Approve), or `npm stage list @agglayer/sdk`, `npm stage view <stage-id>`, `npm stage download <stage-id>` (the sha256 must be the one of the summary) and `npm stage approve <stage-id>` (npm 11.15 or later). `npm stage reject <stage-id>` drops a version that is wrong.
6. After the approval, anyone checks the result (it only reads the registry and needs `gh` to be logged in): from a checkout of the repository, the command at the end of the job summary, that is `PACKAGE_NAME=@agglayer/sdk VERSION=<version> DIST_TAG=<dist-tag> EXPECTED_INTEGRITY=<integrity> scripts/release/verify_npm_published.sh`. It checks that the version is on the registry with the integrity of the attested tarball, that the dist-tag points to it, that npm has its provenance attestation, `npm audit signatures` of a project that installs it, and `gh attestation verify` of the tarball that `npm pack` downloads.

Releases are immutable once published: check the tag and the notes first. A published version is never published again; if something is wrong, release a new version. A staged version that is not approved never reaches the registry, and re-running a run that already staged would stage it twice: reject the staged version on npm instead and release a new version.

## What the pipeline does

- **`preflight`** checks the tag (`sdk/` prefix, strict semver, the commit of the release, on `develop` or `release/sdk/*`), the title and the pre-release flag of the release, the release target (below), that `sdk/package.json` is the package `@agglayer/sdk` at the version of the tag and is not private, the dist-tag (it does not move a channel backwards), and that the version is not published yet.
- **`build`** installs the dependencies from the frozen lockfile (no install script runs, and a version younger than 14 days is not accepted), runs the type check, the lint, the format check and the tests, builds, packs the tarball and audits the registry signatures of its dependencies. It has no cache. It records a build provenance attestation for the tarball and stores the tarball as a run artifact. It writes to no registry.
- **`publish`** (npmjs.org) or **`publish-github-packages`** (GitHub Packages) runs in the environment `release-sdk`, so only after the approval. It checks the target and the package again, verifies that the tarball has the attestation of this repository, this workflow, this tag and this commit, checks that the version is still free, and stages that tarball (`publish`, npmjs.org) or publishes it directly and compares what the registry holds with it (`publish-github-packages`, GitHub Packages has no staging). It builds nothing.

## The release target

The target depends on the repository and is never chosen by the workflow or by the package:

- `agglayer/aggkit` publishes to the public registry, <https://registry.npmjs.org>, with npm trusted publishing and staged publishing: the job asks GitHub for an OIDC token and npm exchanges it for a short lived token that can only stage, so there is no npm token anywhere, and the package gets its provenance. The version reaches the registry only when a maintainer approves it on npm with two-factor authentication. The job has the `id-token` permission and nothing that writes packages. The package on npmjs.com has to be configured to accept only this repository, the workflow `sdk-release.yml` (npm checks the workflow that started the run, not the reusable one) and the environment `release-sdk`, and to "require two-factor authentication and disallow tokens". The allowed action of the trusted publisher is `npm stage publish`, which npm always allows: `npm publish` is not needed and not used.
- A copy of the repository (`agglayer/aggkit-staging`, `agglayer/aggkit-private`) publishes to GitHub Packages, <https://npm.pkg.github.com>, to the package of its own owner, with the workflow token, in the job `publish-github-packages`. The repository variable `RELEASE_NPM_REGISTRY` has to name that registry, and the check refuses an unset variable, any other registry and npmjs.org, so a copy can never reach the public package. The package is linked to the repository that publishes it, so the build job sets `repository.url` of the packed `package.json` to that repository and removes `publishConfig`; the tarball is otherwise the same. GitHub Packages has no provenance of its own: the attestation of the tarball is the evidence there.

## Verifying a published version

After the approval on npm, `scripts/release/verify_npm_published.sh` (step 6 above) runs all of this. By hand:

```bash
npm view @agglayer/sdk@<version> dist.integrity dist.attestations    # the integrity of the tarball and its provenance
npm audit signatures                                                # in a project that installs it
npm pack @agglayer/sdk@<version>
gh attestation verify agglayer-sdk-<version>.tgz --repo agglayer/aggkit \
  --signer-workflow agglayer/aggkit/.github/workflows/release-component-npm.yml \
  --source-ref refs/tags/sdk/v<version>
```

The first two use the provenance that npm records, the last one the GitHub attestation of the tarball made by the build job, which the publish job verified before it staged the package. In a copy of the repository use the registry and the repository of the copy (`npm pack` with `--registry https://npm.pkg.github.com`, a token that can read the package and `--repo agglayer/aggkit-staging`); the attestation of a private repository can be verified by someone who can read it.

## Settings

- The environment `release-sdk`: `scripts/release/apply_release_settings.sh --repo <repository> --components sdk` creates it with the required reviewers (the organization team `npm-publish-approvers` and the team that owns the package, at most six reviewers), prevent self-review, no administrator bypass, and deployment only from tags `sdk/v*`. In `agglayer/aggkit` the reviewers are `release-approvers` and `aggkit`, and the settings check of the workflows expects `release-approvers`: apply and check with `NPM_APPROVERS_TEAM=release-approvers`. For a copy of the repository to which `npm-publish-approvers` has no access, the reviewers are `release-approvers` too: `NPM_APPROVERS_TEAM=release-approvers NPM_OWNER_TEAMS= scripts/release/apply_release_settings.sh --repo <repository> --components sdk --apply` and `NPM_APPROVERS_TEAM=release-approvers scripts/release/check_release_settings.sh --repo <repository> --components sdk`. A team that is a reviewer needs at least read access to the repository.
- A copy of the repository sets the variable: `gh variable set RELEASE_NPM_REGISTRY --repo <repository> --body https://npm.pkg.github.com`.
- On npmjs.com (the npm owners of `@agglayer/sdk`): a trusted publisher (GitHub Actions) for `agglayer/aggkit`, workflow filename `sdk-release.yml` and environment `release-sdk` (the allowed action is `npm stage publish`, which is always allowed; a trusted publisher created with the default needs no change), and the publishing access "Require two-factor authentication and disallow tokens". npm does not check a trusted publisher when it is saved, and one that has no successful publish within 2 days of its creation expires (its documentation does not say whether a staged publish, or its approval, counts as that first publish, so stage and approve within the 2 days). The script prints the request. The maintainers who approve on npm need publish access to the package and two-factor authentication.
- The tag ruleset and the immutable releases setting are the ones of the other components.
- CodeQL for `javascript-typescript` is the default setup of the repository, an administrator setting; there is no workflow for it.

## When publishing fails part way

If `preflight` or `build` fails nothing was written to a registry and a re-run after the fix is safe. If the attestation verification fails nothing was staged: find out why before anything else. If `npm stage publish` fails with a 403 ("OIDC permission denied"), the trusted publisher of the package on npmjs.com is missing, expired or does not match the repository, workflow file or environment, and nothing was staged. A release run that failed, for example because of the trusted publisher, is not re-run when the fix needs a change of the workflow or of the scripts: a run uses the workflow of the tagged commit, a published release and its tag are immutable, so the next version is released instead. If the stage succeeded, do not re-run: the staged version is approved or rejected on npm. The tarball is kept as a run artifact for 30 days, which is also the longest a run can wait for approval.
