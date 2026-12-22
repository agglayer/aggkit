This document presents the Aggkit [Software release lifecycle](https://simple.wikipedia.org/wiki/Software_release_life_cycle). The Aggkit team has adopted a process grounded in industry-standard best practices to avoid reinventing the wheel and, more importantly, to prevent confusion among new developers and users. By adhering to these widely recognized practices, we ensure that anyone in the industry can intuitively understand and follow our internal procedures with minimal explanation.

## Versioning

The versioning process follows the standard [Semantic Versioning](https://semver.org/) to tag new versions

Summary 

1. MAJOR version when you make incompatible API changes
2. MINOR version when you add functionality in a backward compatible manner
3. PATCH version when you make backward compatible bug fixes

At this time the project is in development phase so refer to the [FAQ](https://semver.org/#faq) for the current versioning criteria:

### How should I deal with revisions in the 0.y.z initial development phase?

The simplest thing to do is start your initial development release at 0.1.0 and then increment the minor version for each subsequent release.

### How do I know when to release 1.0.0?

If your software is being used in production, it should probably already be 1.0.0. If you have a stable API on which users have come to depend, you should be 1.0.0. If you’re worrying a lot about backward compatibility, you should probably already be 1.0.0.

## Pre-Releases

Refer to the [Software release lifecycle](https://simple.wikipedia.org/wiki/Software_release_life_cycle) Wikipedia article for a definition and criteria this project is following regarding pre-releases.

## Release process

The release process is based on the [Gitflow workflow](https://www.atlassian.com/git/tutorials/comparing-workflows/gitflow-workflow) for managing the source code repository.

For a quick reference you can check https://cheatography.com/mikesac/cheat-sheets/gitflow/

As a quick reference this is the diagram of the branching cycle:

![image.png](assets/gitflow.png)

## Components, tags and releases

The repository holds several components, and each one has its own version line. A release is for one component and has a tag that starts with the component:

| Component | Tag | Release title | Image |
| --- | --- | --- | --- |
| `aggkit` | `aggkit/vX.Y.Z` or `aggkit/vX.Y.Z-<pre>` | `aggkit vX.Y.Z` | `ghcr.io/agglayer/aggkit` |
| `ger_validator_signer` | `ger_validator_signer/vX.Y.Z` or `ger_validator_signer/vX.Y.Z-<pre>` | `ger_validator_signer vX.Y.Z` | `ghcr.io/agglayer/ger-validator-signer` |
| `dev_ui` | `dev_ui/vX.Y.Z` or `dev_ui/vX.Y.Z-<pre>` | `dev_ui vX.Y.Z` | `ghcr.io/agglayer/agglayer-dev-ui` |
| `sdk` | `sdk/vX.Y.Z`, `sdk/vX.Y.Z-alpha.N` or `sdk/vX.Y.Z-beta.N` | `sdk vX.Y.Z` | npm package `@agglayer/sdk` |

Versions follow [Semantic Versioning](https://semver.org/) without leading zeros; a pre-release part named `dev` or ending in `-dev` is reserved for the development images and is refused. The version inside the binary and the image is the tag without the component, for example `v0.9.0` (`git describe --match '<component>/v*'`). Only the `aggkit` release is marked as the latest release of the repository; the other components' releases are not.

Release branches of a component are named `release/<component>/<minor>`, for example `release/aggkit/0.13`. A tag of a component must be on `develop` or on a `release/<component>/*` branch.

The `sdk` component is an npm package, not an image: its release has the same gates (tag, published GitHub Release, approval of the environment `release-sdk`) through the workflow `release-component-npm.yml`, plus the approval of the staged version on npm by a maintainer of the package, and is described in [Releasing @agglayer/sdk](./release_sdk.md). The rest of this page is about the images.

## Publishing and verifying images

Release images are published only when a release manager publishes a GitHub Release for a component tag. A tag push or a manual run never starts a release. Each component has a small workflow (`aggkit-release.yml`, `ger_validator_signer-release.yml`, `dev_ui-release.yml`) that starts on the published release of its own tag prefix and calls the shared pipeline `release-component.yml`. To cut a release:

1. Create the tag `<component>/vX.Y.Z` (or `<component>/vX.Y.Z-<pre>` for a pre-release) on a commit of `develop` or a `release/<component>/*` branch. Only the `release-manager` team can create release tags.
2. Publish a GitHub Release for that tag, titled `<component> vX.Y.Z` (marked as a pre-release for a pre-release version, and as the latest release only for `aggkit`). This starts the release workflow of the component. Releases are immutable once published, so check the tag and the notes first.
3. The pipeline runs `preflight` (the tag, its commit, its ancestry, the title and the pre-release flag of the release, the release targets, and that the version is not published in any of them yet), then `build` (the images are built, attested and staged by digest in a package of this repository, `<repository>/<image>-dev`, with the workflow token). A reviewer from `release-approvers`, other than the person who published the release, then approves the `release-<component>` environment. Only after the approval the publish job verifies the attestations of the staged images, checks again that the version is not published, copies exactly those images by digest to the release target with the tags `X.Y.Z`, `X.Y.Z-no_shell` and `X.Y.Z-dev` (only `X.Y.Z` for an image with `single-variant`), and signs them. Each image has an SBOM and build provenance.

Each component is published to a ghcr.io package of its own, with the workflow token of the release run (no stored credential): `aggkit` to `ghcr.io/agglayer/aggkit`, the package that also holds the earlier plain `v*` releases, `ger_validator_signer` to `ghcr.io/agglayer/ger-validator-signer`, and `dev_ui` to `ghcr.io/agglayer/agglayer-dev-ui`, the package that its images have always used (earlier tags stay in it, and the pipeline refuses a version that is already there). The packages are named only by repository variables (`RELEASE_GHCR_IMAGE_<COMPONENT>`), never by a default in the workflow, and a missing or wrong variable fails the run before anything is built. A copy of the repository (`agglayer/aggkit-staging`, `agglayer/aggkit-private`) can only name `ghcr.io/<owner>/<repository>` or a package under it, so a copy never reaches a package of `agglayer/aggkit`.

The repository variable `RELEASE_REGISTRIES` lists the registries a release goes to: `ghcr` (the default when it is not set) and `artifact-registry`, a Google Artifact Registry repository reached with GitHub OIDC and Workload Identity Federation (`RELEASE_IMAGE_<COMPONENT>` and the `RELEASE_GCP_*` variables). Each listed registry has its own publish job in the same environment, and a release is published to every one of them after the same approval.

ghcr.io tags can be overwritten, so the pipeline refuses a version that is already in the package, whichever flow published it: the version tags of a component never replace an existing image. A stable release also moves tags, decided from the versions already in the package so that the order of the releases does not matter:

| Tag | Moved by | Condition |
| --- | --- | --- |
| `X.Y`, `X.Y-no_shell`, `X.Y-dev` | a stable release of any component | the version is the highest stable `X.Y.*` in the package |
| `latest` | a stable release of `aggkit` or `dev_ui` | the version is the highest stable version in its package (`ghcr.io/agglayer/aggkit`, `ghcr.io/agglayer/agglayer-dev-ui`) |

A pre-release moves no tag, and the `ger-validator-signer` package has no `latest` tag: pin a version (or `X.Y`). The `dev_ui` image is a web server without a shell variant, so its workflow sets `single-variant`: only one image is built, attested and staged (two platform images, not four) and published as `X.Y.Z`, with `X.Y` and `latest` when they move by the rules above, and with no `-no_shell` and no `-dev` tag (the image has a shell, nginx and an entrypoint script, so `-no_shell` would be wrong, and there is no development variant to tell apart). It is one manifest list, with one digest and one signature. The pipeline checks the image by starting it and reading the version that it serves at `/version.json`; it is built from the root of the repository, with `dev_ui/Dockerfile`, because it uses the sdk of the repository. Artifact Registry repositories have immutable tags, so only the exact version tags are published there.

- [Verifying release images](./release_verification.md): published tags, signature and provenance verification, pinning by digest.
- [Release settings runbook](./release_admin_runbook.md): the repository and organization settings that protect the release process, and how to check them.

### Exception: the `release/0.12` branch

The `release/0.12` branch keeps its earlier release workflow, which starts on a plain `v*` tag push instead of a published GitHub Release. This deviates from the rule above that releases start only from a published GitHub Release.

- Reason: a tag push runs the workflow file of the tagged commit, so the workflow of `release/0.12` is part of that branch and is not changed by the pipeline described here; the 0.12 line must stay releasable until it is retired.
- Scope: only tags on commits of `release/0.12`. Nothing on `develop` or any other branch starts a release from a tag push, and the plain `v*` workflow no longer exists there. A tag `<component>/vX.Y.Z` does not start it (its tag patterns are `v*.*.*` and `v*.*.*-*`), and a plain tag does not start the component pipeline.
- Where it publishes: `ghcr.io/agglayer/aggkit`, the package of the `aggkit` component releases. It moves `0.12` and its variants as before, and moves `latest` only when the version is the highest stable version in the package, so a `v0.12.x` hotfix published after `aggkit/v0.13.0` does not take `latest`. Publish the GitHub Release of such a hotfix with "Set as latest release" off (`gh release create … --latest=false`): only `aggkit` releases are the latest release of the repository.
- Controls that still apply: the tag ruleset (only `release-manager` can create the tag) and the settings check. The workflow has no approval step.
- End date: 2027-06-30 at the latest. By then `release/0.12` is retired or its workflow is moved to the published-release trigger, and this section is removed. The exception is not renewed without a new review.

## FAQ

### Should I cherry pick commits made to a release branch while it’s still unmerged?

As stated by the Gitflow workflow, release branches should be short-lived and merged back to `main` and `develop` branches, but it can happen from time to time that `develop` branch needs a commit from a release branch before it’s released.

In that case, a cherry-pick commit can be merged into `develop` containing the desired changes, as they would have end-up in `develop` at some point in the future anyway.

### How do we manage several developments in parallel?

Sometimes there's a necessity to release a new stable version of the previous branch with certain features while simultaneously working on the next version. In that case, we'll maintain two release branches like `release/4.0.0` and `release/5.0.0`. These branches will evolve in parallel, but most of the changes from the lower release will need to be cherry-picked onto the newest release. Additionally, if any critical fix is made to the newest release, it should be back-ported to the older release.

### How to create a hotfix for an older release?

When a release branch is merged into `main` and `develop`, it is removed, and only the tag is left. To create a hotfix release, a new release branch will be created from the tag so the necessary fixes can be applied. Then follow the normal release cycle: create a new beta for the release, test it in all environments, then create the final tag and release it.

The fixes may need to be cherry-picked into any open release branches.

### Why we should not squash merge when merging a release branch to `main` or `develop` ?

This is opinionated but in general there’s quite a lot of downsides when squash merging release branches, see this response for some of them https://stackoverflow.com/questions/41139783/gitflow-should-i-squash-commits-when-merging-from-a-release-branch-into-master/41298098#41298098

Another big downside is that `main` and `develop` branch will distance more and more in terms of commits as time passes, making them totally different after some time.

## Reference

Comparison of popular branching strategies https://docs.aws.amazon.com/prescriptive-guidance/latest/choosing-git-branch-approach/git-branching-strategies.html
