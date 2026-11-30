# Release settings runbook

This page is for organization owners and repository admins. It describes the GitHub settings that protect the release process and how to confirm them. For how the images are published and verified, see [Verifying release images](./release_verification.md).

## Purpose

A production image must not be publishable by a single account. The release workflow (`.github/workflows/release.yml`) starts only when a GitHub Release is published (`release: published`) for a `v*` tag; a tag push or a manual dispatch never starts it. Creating the tag is limited to `release-manager` by the tag ruleset (step 3), publishing the release is a second, deliberate action, and the environment approval is a third. The workflow has three jobs, in this order:

1. `preflight` checks that the tag of the release is the tag the run was started for, that it resolves to the commit of the release, that this commit is on `develop` or a `release/*` branch and that the version is not published yet.
2. `build` builds the per-platform images (with SBOM and build provenance, without any build cache) and pushes them by digest to the staging package `ghcr.io/agglayer/aggkit-dev`. It attests the build provenance of each platform image. It writes nothing to the production package `ghcr.io/agglayer/aggkit`. Its job summaries list the staged digests.
3. `publish` uses the `release` environment, so it waits for a reviewer other than the person who published the release to approve it, and the reviewer decides on images that were actually built. After the approval it prints the tag, the commit, the version and the staged digests, verifies the provenance attestation of every staged platform image (this workflow, this tag, this commit), creates the tagged manifest lists in `ghcr.io/agglayer/aggkit` from the approved staged digests of the same run (the digests come from the build job artifacts, not from a tag lookup) and signs them. It builds nothing. Its only write scope is `id-token` (for the keyless signature), and it is the only job that can write to `aggkit`: it logs in to `ghcr.io` with a credential that is stored only as secrets of the `release` environment (`RELEASE_REGISTRY_USER` and `RELEASE_REGISTRY_TOKEN`). The workflow token (`GITHUB_TOKEN`) has no write access to `aggkit`, so neither `build` nor any other workflow of the repository can publish there.

Nothing reaches `aggkit` before the approval. These checks only hold if the settings below are in place: otherwise one account could move a tag, change a protected branch, read the credential, or push to the packages directly.

## Prerequisites

- Organization owner: create teams, org-level rulesets, manage package settings.
- Repository admin on `agglayer/aggkit`: environments, rulesets, branch rules.
- Package admin on the `aggkit` and `aggkit-dev` container packages.
- A dedicated machine account, owned by the organization and not used by people, to hold the registry credential (step 6).
- GitHub CLI (`gh`) logged in with `repo`, `admin:org` and `read:packages` scopes for the `gh api` commands.

Names used below: org `agglayer`, repository `agglayer/aggkit`, teams `release-approvers` and `release-manager`, environment `release`. The npm environments also use the organization team `npm-publish-approvers`, which only the organization owners can create.

## Applying the settings with the script

Steps 2, 3 and 4 below, the npm environments and the immutable releases setting can be applied with one idempotent script, `scripts/release/apply_release_settings.sh`. It needs `gh` and `jq`, and a token with repository admin access to `agglayer/aggkit` (scope `repo`) and read access to the organization teams (`read:org`).

```bash
scripts/release/apply_release_settings.sh --repo agglayer/aggkit            # dry run
scripts/release/apply_release_settings.sh --repo agglayer/aggkit --apply    # make the changes
```

Without `--apply` it only reads settings. It prints every `gh api` call it would make, with a diff against the live state, so the output is what to review before applying. Running it again changes nothing once the settings match. It never creates teams, changes packages, or sets secrets: for those it prints the text to send to the people who own them. It needs the two teams of step 1 to exist; until they do, the dry run shows placeholder ids and `--apply` writes only the branch rules.

What it sets:

- A tag ruleset `release-tags` on `refs/tags/v*`: creation, update, deletion and force pushes are restricted to the team `release-manager`. An existing `OrganizationAdmin` bypass entry of the same ruleset is kept; any other bypass actor is removed.
- Branch rules on `develop`, `release/*` (and `release/*/*` with components): a pull request with at least one approval, no deletion and no force push. They are added to the existing repository ruleset `Merge only PR ruleset` (override the name with `BRANCH_RULESET_NAME`) instead of a second ruleset, and nothing already in it is removed. If no such ruleset exists, one with that name is created.
- The environment `release`: required reviewers `release-approvers`, prevent self-review, administrators cannot bypass, deployment only from tags `v*` (other deployment policies are removed).
- Immutable releases on the repository: once a GitHub Release is published, its tag and assets cannot be changed or deleted. Releases are what start the release workflow, so this keeps a published release as it was when it was approved.
- With the component `sdk`, the npm environment `release-sdk`: required reviewers are the organization team `npm-publish-approvers` plus the owning team (`NPM_OWNER_TEAMS`, default `aggkit`), at most six reviewers, prevent self-review, administrators cannot bypass, deployment only from tags `sdk/v*` and the default branch. The image environments keep `release-approvers`. The script also prints the request for the npm owners: set the package to "Require two-factor authentication and disallow tokens", and configure a trusted publisher bound to the repository, the release workflow and the environment `release-sdk`.

`--components` takes a comma separated list of `legacy`, `aggkit`, `ger_validator_signer`, `sdk` and `dev_ui`; the default is `legacy`, the layout described on this page. The organization team `npm-publish-approvers` is needed for `sdk`; until it exists the script shows the environment with a placeholder, applies nothing for `sdk` and prints the request to the organization owners. A component other than `legacy` gets an environment `release-<component>` that deploys only from tags `<component>/v*`, the tag ruleset also covers `refs/tags/*/v*`, and the branch rules also cover `release/*/*`. The tests of the script are `scripts/release/apply_release_settings_test.sh`.

After applying, run the settings check (step 8). The package and secret steps (5 to 7) stay manual.

## Steps

### 1. Create the teams

UI: Organization -> Teams -> New team.

- `release-approvers`: people who may approve a release. Keep it small, and do not add everyone who can push tags.
- `release-manager`: people who may bypass the tag ruleset (for example to delete a tag created by mistake). Keep it even smaller.

```bash
gh api -X POST orgs/agglayer/teams -f name=release-approvers -f privacy=closed
gh api -X POST orgs/agglayer/teams -f name=release-manager -f privacy=closed
gh api -X PUT orgs/agglayer/teams/release-approvers/repos/agglayer/aggkit -f permission=push
```

Confirm: `gh api orgs/agglayer/teams/release-approvers --jq .slug` and the same for `release-manager` print the slug.

### 2. Configure the `release` environment

UI: Repository -> Settings -> Environments -> `release`.

- Required reviewers: team `release-approvers`.
- Prevent self-review: on (the person who triggered the run cannot approve it).
- Allow administrators to bypass: off.
- Deployment branches and tags: "Selected branches and tags", with one rule of type tag, pattern `v*`.

```bash
APPROVERS_ID=$(gh api orgs/agglayer/teams/release-approvers --jq .id)
gh api -X PUT repos/agglayer/aggkit/environments/release --input - <<JSON
{
  "reviewers": [{"type": "Team", "id": $APPROVERS_ID}],
  "prevent_self_review": true,
  "can_admins_bypass": false,
  "deployment_branch_policy": {"protected_branches": false, "custom_branch_policies": true}
}
JSON
gh api -X POST repos/agglayer/aggkit/environments/release/deployment-branch-policies \
  -f name='v*' -f type=tag
```

Remove any pre-existing branch policy on the environment: only the tag policy `v*` should remain. The script does all of this (see above).

Confirm:

```bash
gh api repos/agglayer/aggkit/environments/release
gh api repos/agglayer/aggkit/environments/release/deployment-branch-policies
```

The first shows the `required_reviewers` rule with the team and `prevent_self_review: true`; the second lists only `{"type":"tag","name":"v*"}`.

### 3. Protect release tags with a ruleset

UI: Repository (or Organization) -> Settings -> Rules -> Rulesets -> New tag ruleset.

- Enforcement: Active. Target: tags matching `refs/tags/v*` (include pattern `v*`).
- Rules: restrict creations, restrict updates, restrict deletions, block force pushes (non-fast-forward).
- Bypass list: the team `release-manager`. Organization admins may also bypass this ruleset (as "Always"): this is accepted on purpose, and every bypass is recorded in the organization audit log, which should be reviewed. The settings check fails for any other bypass actor.

```bash
RELEASE_MANAGER_ID=$(gh api orgs/agglayer/teams/release-manager --jq .id)
gh api -X POST repos/agglayer/aggkit/rulesets --input - <<JSON
{
  "name": "release-tags",
  "target": "tag",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["refs/tags/v*"], "exclude": []}},
  "rules": [{"type": "creation"}, {"type": "update"}, {"type": "deletion"}, {"type": "non_fast_forward"}],
  "bypass_actors": [{"actor_id": $RELEASE_MANAGER_ID, "actor_type": "Team", "bypass_mode": "always"}]
}
JSON
```

For an organization-level ruleset, post to `orgs/agglayer/rulesets` and add `"repository_name": {"include": ["aggkit"], "exclude": []}` to `conditions`.

The script creates this ruleset under the name `release-tags`. Confirm: `gh api repos/agglayer/aggkit/rulesets --jq '.[] | {name, target, enforcement}'` lists the ruleset as active. Then check that creating a `v*` tag as a normal maintainer is refused: `git push origin test-tag:refs/tags/v0.0.0-check` must be rejected (delete nothing if it is not).

### 4. Protect `develop` and `release/*`

UI: Repository -> Settings -> Rules -> Rulesets -> New branch ruleset, targeting `develop` and `release/**`. The settings check only reads rulesets, not classic branch protection rules, so use rulesets here: a repository protected only by classic branch protection is reported as failing.

- Require a pull request before merging, with at least 1 approving review.
- No direct pushes (do not add bypass actors; the settings check fails when a ruleset that applies to these branches has any).
- Restrict deletions and block force pushes.

The repository already has a ruleset that requires pull requests on the default branch. The script extends it with `release/*` rather than adding a second one; the commands below are the manual alternative when no such ruleset exists.

```bash
gh api -X POST repos/agglayer/aggkit/rulesets --input - <<'JSON'
{
  "name": "protected-branches",
  "target": "branch",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["refs/heads/develop", "refs/heads/release/*", "refs/heads/release/*/*"], "exclude": []}},
  "rules": [
    {"type": "pull_request", "parameters": {"required_approving_review_count": 1, "dismiss_stale_reviews_on_push": true, "require_code_owner_review": false, "require_last_push_approval": false, "required_review_thread_resolution": false}},
    {"type": "deletion"},
    {"type": "non_fast_forward"}
  ],
  "bypass_actors": []
}
JSON
```

Confirm: `gh api repos/agglayer/aggkit/rules/branches/develop --jq '.[].type'` lists `pull_request`, `deletion` and `non_fast_forward`; repeat with a `release/...` branch. The settings check covers `develop` and every `release/*` branch.

### 5. Restrict the `aggkit` package

UI: Organization -> Packages -> `aggkit` -> Package settings.

- Manage Actions access: remove `agglayer/aggkit`. The repository must have no Actions access to this package, so that its workflow token cannot write to it.
- Disable "Inherit access from source repository" (so repository roles do not grant push to the package).
- Visibility: keep the package public. The `preflight` job checks whether a version already exists without logging in, so a private or internal package makes every release fail there.
- Manage access: remove any individual user or team that has Write or Admin, except the package admins and the machine account of step 6.

The API does not expose the Actions access list or inheritance, so this step is checked by hand. Confirm by reading the settings page and by listing direct grants: `gh api orgs/agglayer/packages/container/aggkit --jq '{visibility, repository: .repository.full_name}'`.

The `build` job has `packages: write` because it has to push to `aggkit-dev`. `GITHUB_TOKEN` permissions are not scoped per package: the token can write to every package that grants the repository Actions access. That is why the repository must not appear in the Actions access of `aggkit`. With that setting, no job that uses the workflow token can write to `aggkit`, whatever its steps do, and the only credential that can is the one in the `release` environment, which a job gets only after the environment approval.

### 6. Create the release registry credential

`ghcr.io` accepts a personal access token (classic) of a user, and does not accept a fine-grained token or an app token for packages. Use a dedicated machine account for it:

1. Give the account no access to the `agglayer/aggkit` repository: it must not be able to push branches or tags. Its package access is granted directly on the packages.
2. UI: Organization -> Packages -> `aggkit` -> Package settings -> Manage access: invite the machine account with the role Write.
3. UI: Organization -> Packages -> `aggkit-dev` -> Package settings -> Manage access: invite the machine account with the role Read (or keep `aggkit-dev` public). `publish` reads the staged images there and copies them to `aggkit`.
4. As the machine account, create a personal access token (classic) with the single scope `write:packages` (it includes `read:packages`), a short expiry and a note naming its purpose. If the organization enforces SAML single sign-on, authorize the token for it.
5. Store it as secrets of the `release` environment only (UI: Repository -> Settings -> Environments -> `release` -> Environment secrets), not as repository or organization secrets, because those would be readable by every workflow:

```bash
gh secret set RELEASE_REGISTRY_USER --repo agglayer/aggkit --env release --body '<machine account login>'
gh secret set RELEASE_REGISTRY_TOKEN --repo agglayer/aggkit --env release
```

The second command asks for the token on the terminal. Delete the token from any other place afterwards. Rotate it before it expires: create a new token, update the environment secret, then revoke the old one. A dry run (step 9) confirms the new token works.

Confirm:

```bash
gh api repos/agglayer/aggkit/environments/release/secrets --jq '.secrets[].name'
gh secret list --repo agglayer/aggkit
gh secret list --org agglayer
```

The first lists `RELEASE_REGISTRY_TOKEN` and `RELEASE_REGISTRY_USER`; the other two must not list either name. Values are never readable through the API.

### 7. Configure `aggkit-dev` before the first release

Release builds push their per-platform images to `aggkit-dev`, so the package settings must exist and be right before the first release is tagged. The package is created the first time an image is pushed to it, for example by running `Build and Push Docker Image` on a branch once. After that, open Organization -> Packages -> `aggkit-dev` -> Package settings and set:

- Manage Actions access: `agglayer/aggkit` with role Write. The `build` job needs it to stage the images. `publish` reads the staged images with the machine account of step 6, which has the Read role here.
- Visibility: as wanted for test images (public or internal).
- Manage access: do not grant individual users or other teams Write beyond the package admins, and do not add other repositories to Actions access. `publish` promotes the digests recorded by the `build` job of the same run, so nothing that someone else pushes to `aggkit-dev` is promoted, but keeping the package tight limits pollution and confusion.
- Do not enable a cleanup policy that deletes untagged versions: the staged release images are untagged digests, and they must still exist when the approval is given and `publish` runs.

`aggkit-dev` is not a release channel and nothing in it is signed as a release. It holds branch builds and the staged, not yet approved, release images. The `Build and Push Docker Image` workflow keeps writing branch builds there with the same permission.

### 8. Run the settings check

From a checkout of the repository, with `gh` and `jq` available and enough access to read the settings:

```bash
scripts/release/check_release_settings.sh
```

Optional: `--json` prints the results as JSON; `--repo owner/name` selects another repository and `--components legacy,sdk` selects what to check (`legacy` is the default; `sdk` adds the npm environment `release-sdk`, its reviewers `npm-publish-approvers` and its deployment policies; the other components are not checked yet); the environment variables `REPO`, `ORG`, `APPROVERS_TEAM`, `RELEASE_TEAM`, `ENVIRONMENT`, `NPM_APPROVERS_TEAM`, `NPM_ENVIRONMENT` and `REGISTRY_SECRETS` override the defaults (`agglayer/aggkit`, `agglayer`, `release-approvers`, `release-manager`, `release`, `npm-publish-approvers`, `release-sdk`, `RELEASE_REGISTRY_USER RELEASE_REGISTRY_TOKEN`). The check also fails when immutable releases are not enabled on the repository.

Expected: every line is `PASS`, except the package control, which prints `MANUAL` and must be confirmed by hand as in steps 5 and 6. The check lists the names of the environment secrets (`environment-secrets`); it cannot tell whether the same names also exist as repository or organization secrets, so confirm that with the commands of step 6. If the token cannot read environment secrets (this needs repository admin access), that line prints `MANUAL` instead. The script exits non-zero when any control prints `FAIL`. The script only reads settings; it changes nothing.

### 9. Dry run with a release candidate

Before the first real release, create a pre-release tag (for example `v0.0.0-rc.1`, on a commit of `develop` or a `release/*` branch), publish a GitHub Release for it marked as a pre-release, and check each control:

1. The `Release` run (event `release`) finishes `preflight` and `build`, and then `publish` waits for review of the `release` environment. The `build` job summaries show the staged image digests in `ghcr.io/agglayer/aggkit-dev`, and nothing exists yet in `ghcr.io/agglayer/aggkit` for the version (`docker buildx imagetools inspect ghcr.io/agglayer/aggkit:<version>` reports not found).
2. The person who published the release cannot approve the run, and a user outside `release-approvers` cannot either.
3. A release for a `v*` tag on a commit that is not on `develop` or a `release/*` branch fails in `preflight` and never reaches `build` or `publish`. A published release cannot be deleted once immutable releases are on, so run this case in a copy of the repository, and test the tag check locally with `scripts/release/check_tag_ancestry.sh` (`RELEASE_TAG` and `RELEASE_SHA` reproduce the release event).
4. After approval, `publish` prints the tag, the commit, the version and the same digests, and its attestation verification step passes for every staged image. It creates the tags in `aggkit`. The platform image digests inside the published manifest list match the staged digests. The login to `ghcr.io` in `publish` succeeds with the release credential, and the signature push works with it.
5. A run started from a branch is not accepted by the `release` environment, so it cannot read `RELEASE_REGISTRY_TOKEN`. A tag push without a published release, and a manual dispatch, do not start the workflow at all.
6. After a green run, verify the result as described in [Verifying release images](./release_verification.md): `cosign verify` succeeds for the new tags, and `gh attestation verify` succeeds for the platform images.

Tag names are immutable once published, so use a throwaway version for the dry run and do not reuse it.

## When publishing fails part way

If `preflight` or `build` fails, nothing was written to `aggkit`; only untagged staged digests may remain in `aggkit-dev`, and a re-run after fixing the cause is safe. If the attestation verification in `publish` fails, nothing was promoted either; do not work around it, find out why a staged image has no valid attestation. If a run is not approved or is rejected, the staged images stay in `aggkit-dev` unreferenced and are not published. The staged digests that `publish` needs are kept as run artifacts for 30 days, which is also the longest a run can wait for approval; a run approved or re-run after the artifacts expired fails in `publish` without writing anything, so tag a new version instead.

The `publish` job pushes the manifest lists first and then signs them. If signing fails after the manifests were pushed, the version is already visible in the registry but is not signed. Do not trust or use an unsigned published version. Either use "Re-run failed jobs" on the run, which skips `preflight` and `build`, asks for the approval of the `release` environment again, and finishes the publication with the same staged digests, or cut a new version. A full re-run of the whole workflow fails in `preflight` because the version is already published.

Besides the version tags, the package also lists signature artifacts (tags such as `sha256-<digest>.sig`) and the SBOM and provenance manifests of the platform images. These are expected and are not extra releases.

## Residual risks

- Two colluding maintainers (one starting the run, one in `release-approvers`) can still publish an image. Keep the approver team small and review membership regularly.
- Whoever can read the `release` environment secrets, or create and replace the machine account token, can publish to `aggkit` without a release run. Keep the repository admins and the owners of the machine account few, audit changes to the environment secrets, and rotate the token on a schedule and after any change in who can administer the repository.
- A tag that passes the environment rules gives its workflow run, after the approval, the registry credential. The run uses the workflow file of the tagged commit, so the tag ruleset (step 3), the protection of the branches the tag must come from (step 4) and the review of the approvers are what keep a modified workflow from using it. The environment only deploys from `v*` tags, so a workflow on a branch cannot get the credential.
- If the `aggkit` package ever grants the repository Actions access again (for example when the package is recreated, or inheritance is switched back on), `GITHUB_TOKEN` with `packages: write` can write to it again from any workflow, and the environment credential no longer is the only way in. Re-check step 5 after any change to the package, and keep running the settings check.
- A staged image can be tampered with only in a bounded way. `publish` promotes the exact digests recorded by the `build` job of the same run, and a digest is the hash of the content, so a different image pushed to `aggkit-dev` cannot take their place and is never promoted. Anyone with write access to `aggkit-dev` can still add or delete versions there (for example delete a staged image, which makes `publish` fail), but cannot change what is promoted. For that reason `aggkit-dev` should grant write access only to the repository and the package admins, but it is not part of the trust base of a published image.
- The reviewer sees the staged digests in the `build` job summaries before approving, not a human-readable review of the code in the images. The approval confirms the tag, the commit and that the build succeeded, including the version check inside the image.
- The ancestry check in `preflight` relies on steps 3 and 4. A release run uses the workflow file from the tagged commit, so someone who can create a tag could also create it on a modified workflow. Protecting tags (step 3) and the branches the tags must come from (step 4) is what keeps this check meaningful, and immutable releases keep a published release and its tag from being replaced afterwards.
- The release workflow of this branch no longer runs for a plain tag push. The `release/0.12` branch keeps the earlier tag-triggered workflow under a documented, time-limited exception (see [Release lifecycle](./release_lifecycle.md#exception-the-release012-branch)); until it ends, a `v*` tag created on that branch starts a release run without a GitHub Release, and the controls of steps 2 to 4 are what protect it.
