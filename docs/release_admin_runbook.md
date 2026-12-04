# Release settings runbook

This page is for organization owners and repository admins. It describes the GitHub settings and the Google Cloud requests that protect the release process and how to confirm them. For how the images are published and verified, see [Verifying release images](./release_verification.md).

## Purpose

A production image must not be publishable by a single account. The release workflow (`.github/workflows/release.yml`) starts only when a GitHub Release is published (`release: published`) for a `v*` tag; a tag push or a manual dispatch never starts it. Creating the tag is limited to `release-manager` by the tag ruleset (step 3), publishing the release is a second, deliberate action, and the environment approval is a third. The workflow has three jobs, in this order:

1. `preflight` checks that the tag of the release is the tag the run was started for, that it resolves to the commit of the release, that this commit is on `develop` or a `release/*` branch, that the release target named by the repository variables is valid, and that the version is not published yet.
2. `build` builds the per-platform images (with SBOM and build provenance, without any build cache) and pushes them by digest to the staging package `ghcr.io/agglayer/aggkit-dev` with the workflow token. It attests the build provenance of each platform image. It writes nothing to the production repository. Its job summaries list the staged digests.
3. `publish` uses the `release` environment, so it waits for a reviewer other than the person who published the release to approve it, and the reviewer decides on images that were actually built. After the approval it checks the release target again, prints the tag, the commit, the version and the staged digests, and verifies the provenance attestation of every staged platform image (this workflow, this tag, this commit). Only then does it authenticate to Google Cloud with GitHub OIDC and Workload Identity Federation, creates the tagged manifest lists in the production Artifact Registry repository from the approved staged digests of the same run (the digests come from the build job artifacts, not from a tag lookup) and signs them keyless with cosign. It builds nothing. Its write scope is only `id-token` (for the Google Cloud exchange and the keyless signature); packages and attestations are read-only. It is the only job that can write to the production repository: the workload identity provider accepts only this repository, the `release` environment, a release tag and the release workflow file. There is no registry secret, token or service account key anywhere: a workflow token, a branch or another workflow cannot publish there.

The production repository is a public-read Google Artifact Registry Docker repository, named by repository variables (step 6), never by a default in the workflow: a missing variable, or a target that is not an image of the configured project's own Artifact Registry, fails the run before anything is built or published.

Nothing reaches the production repository before the approval. These checks only hold if the settings below are in place: otherwise one account could move a tag, change a protected branch, widen the federation, or push to the repository directly.

## Prerequisites

- Organization owner: create teams, org-level rulesets, manage package settings of the staging package.
- Repository admin on `agglayer/aggkit`: environments, rulesets, branch rules, repository variables.
- Google Cloud owners (agglayer-infra / polygon-devops): create the Artifact Registry repository, the Workload Identity pool and provider and the service account (step 5).
- GitHub CLI (`gh`) logged in with `repo` and `admin:org` scopes for the `gh api` commands.

Names used below: org `agglayer`, repository `agglayer/aggkit`, teams `release-approvers` and `release-manager`, environment `release`. The npm environments also use the organization team `npm-publish-approvers`, which only the organization owners can create.

## Applying the settings with the script

Steps 2, 3 and 4 below, the npm environments and the immutable releases setting can be applied with one idempotent script, `scripts/release/apply_release_settings.sh`. It needs `gh` and `jq`, and a token with repository admin access to `agglayer/aggkit` (scope `repo`) and read access to the organization teams (`read:org`).

```bash
scripts/release/apply_release_settings.sh --repo agglayer/aggkit            # dry run
scripts/release/apply_release_settings.sh --repo agglayer/aggkit --apply    # make the changes
```

Without `--apply` it only reads settings. It prints every `gh api` call it would make, with a diff against the live state, so the output is what to review before applying. Running it again changes nothing once the settings match. It never creates teams, changes Google Cloud resources, or sets variables or secrets: for those it prints the text to send to the people who own them. It needs the two teams of step 1 to exist; until they do, the dry run shows placeholder ids and `--apply` writes only the branch rules.

What it sets:

- A tag ruleset `release-tags` on `refs/tags/v*`: creation, update, deletion and force pushes are restricted to the team `release-manager`. An existing `OrganizationAdmin` bypass entry of the same ruleset is kept; any other bypass actor is removed.
- Branch rules on `develop`, `release/*` (and `release/*/*` with components): a pull request with at least one approval, no deletion and no force push. They are added to the existing repository ruleset `Merge only PR ruleset` (override the name with `BRANCH_RULESET_NAME`) instead of a second ruleset, and nothing already in it is removed. If no such ruleset exists, one with that name is created.
- The environment `release`: required reviewers `release-approvers`, prevent self-review, administrators cannot bypass, deployment only from tags `v*` (other deployment policies are removed).
- The release target variables, read only: it reports which of the repository variables of step 6 exist, and prints the request for the Google Cloud owners (with the federation condition for this repository and environment) while any is missing.
- Immutable releases on the repository: once a GitHub Release is published, its tag and assets cannot be changed or deleted. Releases are what start the release workflow, so this keeps a published release as it was when it was approved.
- With the component `sdk`, the npm environment `release-sdk`: required reviewers are the organization team `npm-publish-approvers` plus the owning team (`NPM_OWNER_TEAMS`, default `aggkit`), at most six reviewers, prevent self-review, administrators cannot bypass, deployment only from tags `sdk/v*` and the default branch. The image environments keep `release-approvers`. The script also prints the request for the npm owners: set the package to "Require two-factor authentication and disallow tokens", and configure a trusted publisher bound to the repository, the release workflow and the environment `release-sdk`.

`--components` takes a comma separated list of `legacy`, `aggkit`, `ger_validator_signer`, `sdk` and `dev_ui`; the default is `legacy`, the layout described on this page. The organization team `npm-publish-approvers` is needed for `sdk`; until it exists the script shows the environment with a placeholder, applies nothing for `sdk` and prints the request to the organization owners. A component other than `legacy` gets an environment `release-<component>` that deploys only from tags `<component>/v*`, the tag ruleset also covers `refs/tags/*/v*`, and the branch rules also cover `release/*/*`. The tests of the script are `scripts/release/apply_release_settings_test.sh`.

After applying, run the settings check (step 9). The Google Cloud request, the variables and the staging package (steps 5 to 8) stay manual.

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

### 5. Request the production Artifact Registry repository and the federation

Images are published to Google Artifact Registry through GitHub OIDC and Workload Identity Federation. Nothing is stored in GitHub: no personal access token, no machine account, no service account key. Ask the Google Cloud owners (`apply_release_settings.sh` prints this request with the right names):

- A Docker repository in Artifact Registry, location `<location>`, for example `<location>-docker.pkg.dev/<project>/aggkit`, with **public read** (`roles/artifactregistry.reader` for `allUsers`; check the organization policy on allowed IAM member domains) so that consumers pull and verify anonymously, with **immutable tags** on, and no cleanup policy that deletes images.
- A Workload Identity pool and an OIDC provider for `https://token.actions.githubusercontent.com`, mapping `google.subject=assertion.sub`, `attribute.repository`, `attribute.environment`, `attribute.ref` and `attribute.job_workflow_ref`, with this attribute condition and nothing wider:

  ```
  assertion.repository == "agglayer/aggkit" && assertion.environment == "release" &&
  assertion.ref.startsWith("refs/tags/v") &&
  assertion.job_workflow_ref.startsWith("agglayer/aggkit/.github/workflows/release.yml@refs/tags/v")
  ```

  Components use `release-<component>`, the tag prefix `<component>/v` and the component release workflow in the same condition.
- A service account whose only role is `roles/artifactregistry.writer` **on that repository**, with service account keys disabled by organization policy, and `roles/iam.workloadIdentityUser` on it for the principal set `attribute.repository/agglayer/aggkit` of the pool.
- An audit-log alert for writes to the repository that do not come from that service account.
- The values for the variables of step 6.

Anyone who can administer Google Cloud IAM or the GitHub settings can still change this gate; keep both groups small and review the audit logs. Separate federations and repositories serve `agglayer/aggkit-staging` (never the production repository) and the private copy.

### 6. Set the repository variables

The release workflow publishes only to the target named by repository variables. They are not secrets; set them as **repository** variables (UI: Repository -> Settings -> Secrets and variables -> Actions -> Variables), never on the `release` environment, where they would shadow the repository values:

| Variable | Value |
| --- | --- |
| `RELEASE_GCP_PROJECT_ID` | the Google Cloud project that owns the repository |
| `RELEASE_GCP_LOCATION` | the Artifact Registry location, for example `europe` |
| `RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER` | `projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>` |
| `RELEASE_GCP_SERVICE_ACCOUNT` | the email of the service account of step 5 |
| `RELEASE_IMAGE_AGGKIT` | `<location>-docker.pkg.dev/<project>/<repository>/aggkit`, without a tag |

```bash
gh variable set RELEASE_GCP_PROJECT_ID --repo agglayer/aggkit --body '<project id>'
gh variable set RELEASE_IMAGE_AGGKIT --repo agglayer/aggkit --body '<location>-docker.pkg.dev/<project>/<repository>/aggkit'
```

The workflow checks them with `scripts/release/check_release_target.sh` in `preflight` and again in `publish` after the approval, and fails if one is missing, if the image is not under `<location>-docker.pkg.dev/<project>/` (so ghcr.io, Docker Hub, `gcr.io` and another project are refused), if the service account does not belong to the project, or if the image changed while the run waited for approval. The settings check (step 9) runs the same check on the live values.

### 7. Configure `aggkit-dev` before the first release

Release builds stage their per-platform images in the GitHub package `ghcr.io/agglayer/aggkit-dev`, with the workflow token, so the package settings must exist and be right before the first release is published. It is the only place the workflow token writes to: it is never the release target. The package is created the first time an image is pushed to it, for example by running `Build and Push Docker Image` on a branch once. After that, open Organization -> Packages -> `aggkit-dev` -> Package settings and set:

- Manage Actions access: `agglayer/aggkit` with role Write. `build` needs it to stage the images, and `publish` reads them with the same token (`packages: read`).
- Visibility: as wanted for test images (public or internal). The `preflight` job does not read it.
- Manage access: do not grant individual users or other teams Write beyond the package admins, and do not add other repositories to Actions access. `publish` copies the digests recorded by the `build` job of the same run, so nothing that someone else pushes to `aggkit-dev` is published, but keeping the package tight limits pollution and confusion.
- Do not enable a cleanup policy that deletes untagged versions: the staged release images are untagged digests, and they must still exist when the approval is given and `publish` runs.

`aggkit-dev` is not a release channel and nothing in it is signed as a release. It holds branch builds and the staged, not yet approved, release images. The staging package stays on ghcr.io instead of moving to a second Artifact Registry repository because it needs no new federation, branch builds already use it and nothing in it is trusted by consumers.

### 8. Retire the old `aggkit` package

Versions already published to `ghcr.io/agglayer/aggkit` stay readable, and nothing new is pushed there. To keep it that way, open Organization -> Packages -> `aggkit` -> Package settings and remove `agglayer/aggkit` from Manage Actions access, and leave the package public. Verification instructions point to the Artifact Registry image only; a version that appears in the old package from now on did not come from the release workflow.

### 9. Run the settings check

From a checkout of the repository, with `gh` and `jq` available and enough access to read the settings:

```bash
scripts/release/check_release_settings.sh
```

Optional: `--json` prints the results as JSON; `--repo owner/name` selects another repository and `--components legacy,sdk` selects what to check (`legacy` is the default; `sdk` adds the npm environment `release-sdk`, its reviewers `npm-publish-approvers` and its deployment policies; the other components are not checked yet); the environment variables `REPO`, `ORG`, `APPROVERS_TEAM`, `RELEASE_TEAM`, `ENVIRONMENT`, `NPM_APPROVERS_TEAM`, `NPM_ENVIRONMENT` and `IMAGE_VARIABLE` override the defaults (`agglayer/aggkit`, `agglayer`, `release-approvers`, `release-manager`, `release`, `npm-publish-approvers`, `release-sdk`, `RELEASE_IMAGE_AGGKIT`). The check also fails when immutable releases are not enabled on the repository.

Expected: every line is `PASS`. `release-target` reads the repository variables of step 6 and fails when one is missing or the target is not an image of the configured project's Artifact Registry; `environment-credentials` fails when the `release` environment holds any secret or variable. Both print `MANUAL` when the token cannot read them (this needs repository admin access). The script exits non-zero when any control prints `FAIL`. It only reads settings; it changes nothing. What it cannot read are the Google Cloud side (repository visibility, the federation condition, the service account role): confirm those with the owners from step 5, and with the dry run of step 10.

### 10. Dry run with a release candidate

Before the first real release, create a pre-release tag (for example `v0.0.0-rc.1`, on a commit of `develop` or a `release/*` branch), publish a GitHub Release for it marked as a pre-release, and check each control:

1. The `Release` run (event `release`) finishes `preflight` and `build`, and then `publish` waits for review of the `release` environment. The `build` job summaries show the staged image digests in `ghcr.io/agglayer/aggkit-dev`, and nothing exists yet in the production repository for the version (`docker buildx imagetools inspect <image>:<version>` reports not found).
2. The person who published the release cannot approve the run, and a user outside `release-approvers` cannot either.
3. A release for a `v*` tag on a commit that is not on `develop` or a `release/*` branch fails in `preflight` and never reaches `build` or `publish`. A published release cannot be deleted once immutable releases are on, so run this case in a copy of the repository, and test the tag check locally with `scripts/release/check_tag_ancestry.sh` (`RELEASE_TAG` and `RELEASE_SHA` reproduce the release event). Clear one variable of step 6 in the copy to see `preflight` fail on the release target.
4. After approval, `publish` prints the tag, the commit, the version and the same digests, and its attestation verification step passes for every staged image. The Google Cloud authentication succeeds without any secret, and the login to Artifact Registry and the copy create the tags in the production repository. The platform image digests inside the published manifest list match the staged digests, and the signature push works.
5. The federation refuses everything else: a run from a branch is not accepted by the `release` environment, and the same workflow in a fork, another repository or another environment fails at `Authenticate to Google Cloud`. A tag push without a published release, and a manual dispatch, do not start the workflow at all. The audit log of the repository shows only writes from the publisher service account.
6. After a green run, verify the result as described in [Verifying release images](./release_verification.md): `cosign verify` succeeds for the new tags, and `gh attestation verify` succeeds for the platform images, both without any login.

Tag names are immutable once published, so use a throwaway version for the dry run and do not reuse it.

## When publishing fails part way

If `preflight` or `build` fails, nothing was written to the production repository; only untagged staged digests may remain in `aggkit-dev`, and a re-run after fixing the cause is safe. If the release target check fails, fix the repository variables of step 6 (the message names the variable). If the attestation verification in `publish` fails, nothing was promoted either; do not work around it, find out why a staged image has no valid attestation. If a run is not approved or is rejected, the staged images stay in `aggkit-dev` unreferenced and are not published. The staged digests that `publish` needs are kept as run artifacts for 30 days, which is also the longest a run can wait for approval; a run approved or re-run after the artifacts expired fails in `publish` without writing anything, so publish a new version instead. If `Authenticate to Google Cloud` fails, the federation condition did not match the run (repository, environment, tag, workflow file) or the provider or service account variable is wrong; nothing was written.

The `publish` job pushes the manifest lists first and then signs them. If signing fails after the manifests were pushed, the version is already visible in the registry but is not signed. Do not trust or use an unsigned published version. Either use "Re-run failed jobs" on the run, which skips `preflight` and `build`, asks for the approval of the `release` environment again, and repeats the copy from the same staged digests before signing (if the registry refuses to write a tag that already exists, because the repository has immutable tags, this is not possible), or cut a new version. A full re-run of the whole workflow fails in `preflight` because the version is already published.

Besides the version tags, the repository also lists signature artifacts (tags such as `sha256-<digest>.sig`) and the SBOM and provenance manifests of the platform images. These are expected and are not extra releases.

## Residual risks

- Two colluding maintainers (one starting the run, one in `release-approvers`) can still publish an image. Keep the approver team small and review membership regularly.
- Whoever can administer Google Cloud IAM for the project (widen the federation condition, add a key, grant the writer role), or administer the GitHub repository settings (the environment rules and the variables), can publish to the production repository without a release run. Keep both groups small, keep service account keys disabled by organization policy, and use the audit-log alert on writes that do not come from the publisher service account.
- A tag that passes the environment rules gives its workflow run, after the approval, write access to the production repository. The run uses the workflow file of the tagged commit, so the tag ruleset (step 3), the protection of the branches the tag must come from (step 4) and the review of the approvers are what keep a modified workflow from using it. The federation condition adds the second lock: it only accepts the environment `release`, a release tag and the workflow file path, and the environment only deploys from `v*` tags, so a workflow on a branch cannot get the access.
- The repository variables name the target but grant nothing: changing them to another project only makes the publish fail, because the federation and the service account belong to the configured project, and the checks refuse a registry that is not that project's own. A variable set on the `release` environment would shadow the repository value, so the settings check fails when the environment has any.
- The old `ghcr.io/agglayer/aggkit` package can still be written by anyone with write access to it, and a workflow with `packages: write` could write to it if its Actions access is granted again. Nothing documented points to it any more, but keep step 8 and re-check it after any change to the package.
- A staged image can be tampered with only in a bounded way. `publish` copies the exact digests recorded by the `build` job of the same run, and a digest is the hash of the content, so a different image pushed to `aggkit-dev` cannot take their place and is never published. Anyone with write access to `aggkit-dev` can still add or delete versions there (for example delete a staged image, which makes `publish` fail), but cannot change what is published. For that reason `aggkit-dev` should grant write access only to the repository and the package admins, but it is not part of the trust base of a published image.
- The reviewer sees the staged digests in the `build` job summaries before approving, not a human-readable review of the code in the images. The approval confirms the tag, the commit and that the build succeeded, including the version check inside the image.
- The ancestry check in `preflight` relies on steps 3 and 4. A release run uses the workflow file from the tagged commit, so someone who can create a tag could also create it on a modified workflow. Protecting tags (step 3) and the branches the tags must come from (step 4) is what keeps this check meaningful, and immutable releases keep a published release and its tag from being replaced afterwards.
- The release workflow of this branch no longer runs for a plain tag push. The `release/0.12` branch keeps the earlier tag-triggered workflow under a documented, time-limited exception (see [Release lifecycle](./release_lifecycle.md#exception-the-release012-branch)); until it ends, a `v*` tag created on that branch starts a release run without a GitHub Release, and the controls of steps 2 to 4 are what protect it. That workflow is not changed by the Artifact Registry publication and is not covered by the federation.
