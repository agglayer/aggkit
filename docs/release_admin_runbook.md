# Release settings runbook

This page is for organization owners and repository admins. It describes the GitHub settings and the Google Cloud requests that protect the release process and how to confirm them. For how the images are published and verified, see [Verifying release images](./release_verification.md).

## Purpose

A production image must not be publishable by a single account. Every component that is released as an image (`aggkit`, `ger_validator_signer`, `dev_ui`) has a thin workflow (`.github/workflows/<component>-release.yml`) that starts only when a GitHub Release is published (`release: published`) for a tag `<component>/vX.Y.Z[-pre]`; a tag push or a manual dispatch never starts it. It calls the shared pipeline `.github/workflows/release-component.yml`. Creating the tag is limited to `release-manager` by the tag ruleset (step 3), publishing the release is a second, deliberate action, and the environment approval is a third. The pipeline has these jobs, in this order:

1. `preflight` checks that the tag of the release is the tag the run was started for and has the component prefix, that it resolves to the commit of the release, that this commit is on `develop` or a `release/<component>/*` branch, that the release is titled `<component> vX.Y.Z` and marked as a pre-release exactly when the version is one, that every release target named by the repository variables is valid, and that the version is not published in any of them yet.
2. `build` builds the per-platform images of the production and the development variant (with SBOM and build provenance, without any build cache; a component without a shell variant, the `dev_ui`, sets `single-variant` in its workflow, and only one image is built, staged and attested, and published without `-no_shell` and `-dev` tags) and pushes them by digest to the staging package `ghcr.io/<owner>/<repository>/<image>-dev` with the workflow token. It attests the build provenance of each platform image. It writes nothing to the release target. Its job summaries list the staged digests.
3. `publish-ghcr` (ghcr.io) and, when it is listed in `RELEASE_REGISTRIES`, `publish` (Artifact Registry) use the environment `release-<component>`, so it waits for a reviewer other than the person who published the release to approve it, and the reviewer decides on images that were actually built. After the approval it checks the release target again, prints the tag, the commit, the version and the staged digests, and verifies the provenance attestation of every staged platform image (this workflow, this tag, this commit). It checks again that the version is not published. It builds nothing; it creates the tagged manifest lists in the release target from the approved staged digests of the same run (the digests come from the build job artifacts, not from a tag lookup) and signs them keyless with cosign. It then verifies what it published the way a consumer does (the signature of both manifest lists and the build provenance of every platform image, from the published copy), and fails the run if any of it does not verify.

The release targets are named by repository variables (step 6), never by a default in the workflow. `RELEASE_REGISTRIES` lists the registries (`ghcr` when it is not set):

- **ghcr.io** (`ghcr`): one package per component, `RELEASE_GHCR_IMAGE_<COMPONENT>`. For `agglayer/aggkit` these are `ghcr.io/agglayer/aggkit` (shared with the plain `v*` releases of `release/0.12`) `ghcr.io/agglayer/ger-validator-signer` and `ghcr.io/agglayer/agglayer-dev-ui`. The job `publish-ghcr` writes them with the workflow token, which has `packages: write` for that reason; no credential is stored. `agglayer/aggkit` may name any package of its owner; a copy of the repository only `ghcr.io/<owner>/<repository>` or a package under it, so a copy can never write a package of `agglayer/aggkit`. ghcr.io tags can be overwritten, so the job refuses a version that is already in the package (whichever flow published it), and it moves `X.Y` (every component) and `latest` (`aggkit` only) only for the highest stable version, as described in [Release lifecycle](./release_lifecycle.md#publishing-and-verifying-images).
- **Artifact Registry** (`artifact-registry`): a public-read Google Artifact Registry Docker repository, `RELEASE_IMAGE_<COMPONENT>` and the `RELEASE_GCP_*` variables. The `publish` job authenticates with GitHub OIDC and Workload Identity Federation, so there is no registry secret, token or service account key anywhere. Its write scope is only `id-token` (for the Google Cloud exchange and the keyless signature); packages and attestations are read-only. The workload identity provider accepts only this repository, the environment `release-<component>`, a tag of the component and the file `release-component.yml` at that tag, so a workflow token, a branch or another workflow cannot publish there. Its repositories have immutable tags: only the exact version tags.

An unknown registry, a missing variable, or a target that is not valid for the repository fails the run before anything is built or published. Nothing reaches the release target before the approval. These checks only hold if the settings below are in place: otherwise one account could move a tag, change a protected branch, widen the federation, or push to the repository directly.

## Prerequisites

- Organization owner: create teams, org-level rulesets, manage package settings.
- Repository admin: environments, rulesets, branch rules, repository variables.
- Google Cloud owners (agglayer-infra / polygon-devops): create the Artifact Registry repositories, the Workload Identity pool and provider and the service accounts (step 5).
- GitHub CLI (`gh`) logged in with `repo` and `admin:org` scopes for the `gh api` commands.

Names used below: org `agglayer`, repository `agglayer/aggkit`, teams `release-approvers` and `release-manager`, components `aggkit` and `ger_validator_signer`, environments `release-<component>`. The npm environments (`sdk`) also use the organization team `npm-publish-approvers`, which only the organization owners can create. `agglayer/aggkit` is the exception: its `release-sdk` is reviewed by `release-approvers` (see step 9). The plain `v*` tags and the environment `release` belong to the legacy flow of the `release/0.12` branch (see the [release lifecycle](./release_lifecycle.md#exception-the-release012-branch)).

## Applying the settings with the script

Steps 2, 3 and 4 below, the npm environments and the immutable releases setting can be applied with one idempotent script, `scripts/release/apply_release_settings.sh`. It needs `gh` and `jq`, and a token with repository admin access (scope `repo`) and read access to the organization teams (`read:org`).

```bash
scripts/release/apply_release_settings.sh --repo agglayer/aggkit --components aggkit,ger_validator_signer,dev_ui            # dry run
scripts/release/apply_release_settings.sh --repo agglayer/aggkit --components aggkit,ger_validator_signer,dev_ui --apply    # make the changes
```

Without `--apply` it only reads settings. It prints every `gh api` call it would make, with a diff against the live state, so the output is what to review before applying. Running it again changes nothing once the settings match. It never creates teams, changes Google Cloud resources, or sets secrets: for those it prints the text to send to the people who own them. It needs the teams of step 1 to exist; until they do, the dry run shows placeholder ids and `--apply` writes only the branch rules.

What it sets:

- A tag ruleset `release-tags` on `refs/tags/v*` and, with a component, `refs/tags/*/v*`: creation, update, deletion and force pushes are restricted to the team `release-manager`. An existing `OrganizationAdmin` bypass entry of the same ruleset is kept; any other bypass actor is removed.
- Branch rules on `develop`, `release/*` and `release/*/*` (component release branches): a pull request with at least one approval, no deletion and no force push. They are added to the existing repository ruleset `Merge only PR ruleset` (override the name with `BRANCH_RULESET_NAME`) instead of a second ruleset, and nothing already in it is removed. If no such ruleset exists, one with that name is created.
- The environment `release-<component>` of each component: required reviewers `release-approvers`, prevent self-review, administrators cannot bypass, deployment only from tags `<component>/v*` (other deployment policies are removed). The component `legacy` is the environment `release` of the plain `v*` flow.
- Immutable releases on the repository: once a GitHub Release is published, its tag and assets cannot be changed or deleted. Releases are what start the release workflows, so this keeps a published release as it was when it was approved.
- The release target variables: with `--ghcr` it sets `RELEASE_GHCR_IMAGE_<COMPONENT>` (aggkit: `ghcr.io/<repository>`; another component: `ghcr.io/<owner>/<image>` for `agglayer/aggkit`, `ghcr.io/<repository>/<image>` for a copy). Without it, it reports which of them exist. When `RELEASE_REGISTRIES` names `artifact-registry`, it also reports the Artifact Registry variables and prints the request for the Google Cloud owners (with the federation condition for this repository and environment) while any is missing.
- With the component `sdk`, the npm environment `release-sdk`: required reviewers are the organization team `npm-publish-approvers` plus the owning team (`NPM_OWNER_TEAMS`, default `aggkit`), at most six reviewers, prevent self-review, administrators cannot bypass, deployment only from tags `sdk/v*` and the default branch. For `agglayer/aggkit` run it with `NPM_APPROVERS_TEAM=release-approvers`: those are the reviewers that the settings check of the workflows expects. The script also prints the request for the npm owners: set the package to "Require two-factor authentication and disallow tokens", and configure a trusted publisher bound to the repository, the release workflow and the environment `release-sdk`.

`--components` takes a comma separated list of `legacy`, `aggkit`, `ger_validator_signer`, `sdk` and `dev_ui`. The organization team `npm-publish-approvers` is needed for `sdk`; until it exists the script shows the environment with a placeholder, applies nothing for `sdk` and prints the request to the organization owners. The tests of the script are `scripts/release/apply_release_settings_test.sh`.

`--no-branch-rules` leaves the branch rules untouched, for a throwaway copy where changes are merged without a second reviewer (the settings check takes the same option).

After applying, run the settings check (step 9). The Google Cloud request, the Artifact Registry variables and the staging packages (steps 5 to 8) stay manual.

## Steps

### 1. Create the teams

UI: Organization -> Teams -> New team.

- `release-approvers`: people who may approve a release. Keep it small, and do not add everyone who can push tags.
- `release-manager`: people who may bypass the tag ruleset (to create the release tags, or to delete a tag created by mistake). Keep it even smaller.

```bash
gh api -X POST orgs/agglayer/teams -f name=release-approvers -f privacy=closed
gh api -X POST orgs/agglayer/teams -f name=release-manager -f privacy=closed
gh api -X PUT orgs/agglayer/teams/release-approvers/repos/agglayer/aggkit -f permission=push
```

Confirm: `gh api orgs/agglayer/teams/release-approvers --jq .slug` and the same for `release-manager` print the slug. A team that is a required reviewer of an environment must have access to the repository; without it nobody can approve.

### 2. Configure the `release-<component>` environments

UI: Repository -> Settings -> Environments -> `release-<component>`.

- Required reviewers: team `release-approvers`.
- Prevent self-review: on (the person who published the release cannot approve the run).
- Allow administrators to bypass: off.
- Deployment branches and tags: "Selected branches and tags", with one rule of type tag, pattern `<component>/v*`.

```bash
COMPONENT=aggkit
APPROVERS_ID=$(gh api orgs/agglayer/teams/release-approvers --jq .id)
gh api -X PUT "repos/agglayer/aggkit/environments/release-$COMPONENT" --input - <<JSON
{
  "reviewers": [{"type": "Team", "id": $APPROVERS_ID}],
  "prevent_self_review": true,
  "can_admins_bypass": false,
  "deployment_branch_policy": {"protected_branches": false, "custom_branch_policies": true}
}
JSON
gh api -X POST "repos/agglayer/aggkit/environments/release-$COMPONENT/deployment-branch-policies" \
  -f name="$COMPONENT/v*" -f type=tag
```

Remove any pre-existing branch policy on the environment: only the tag policy should remain. The script does all of this (see above).

Confirm:

```bash
gh api "repos/agglayer/aggkit/environments/release-$COMPONENT"
gh api "repos/agglayer/aggkit/environments/release-$COMPONENT/deployment-branch-policies"
```

The first shows the `required_reviewers` rule with the team and `prevent_self_review: true`; the second lists only `{"type":"tag","name":"<component>/v*"}`.

### 3. Protect release tags with a ruleset

UI: Repository (or Organization) -> Settings -> Rules -> Rulesets -> New tag ruleset.

- Enforcement: Active. Target: tags matching `refs/tags/v*` (legacy) and `refs/tags/*/v*` (components).
- Rules: restrict creations, restrict updates, restrict deletions, block force pushes (non-fast-forward).
- Bypass list: the team `release-manager`. Organization admins may also bypass this ruleset (as "Always"): this is accepted on purpose, and every bypass is recorded in the organization audit log, which should be reviewed. The settings check fails for any other bypass actor.

```bash
RELEASE_MANAGER_ID=$(gh api orgs/agglayer/teams/release-manager --jq .id)
gh api -X POST repos/agglayer/aggkit/rulesets --input - <<JSON
{
  "name": "release-tags",
  "target": "tag",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["refs/tags/v*", "refs/tags/*/v*"], "exclude": []}},
  "rules": [{"type": "creation"}, {"type": "update"}, {"type": "deletion"}, {"type": "non_fast_forward"}],
  "bypass_actors": [{"actor_id": $RELEASE_MANAGER_ID, "actor_type": "Team", "bypass_mode": "always"}]
}
JSON
```

For an organization-level ruleset, post to `orgs/agglayer/rulesets` and add `"repository_name": {"include": ["aggkit"], "exclude": []}` to `conditions`.

The script creates this ruleset under the name `release-tags`. Confirm: `gh api repos/agglayer/aggkit/rulesets --jq '.[] | {name, target, enforcement}'` lists the ruleset as active. Then check that creating a component tag as a normal maintainer is refused: `git push origin test-tag:refs/tags/aggkit/v0.0.0-check` must be rejected (delete nothing if it is not).

### 4. Protect `develop` and `release/*`

UI: Repository -> Settings -> Rules -> Rulesets -> New branch ruleset, targeting `develop`, `release/*` and `release/*/*`. The settings check only reads rulesets, not classic branch protection rules, so use rulesets here: a repository protected only by classic branch protection is reported as failing.

- Require a pull request before merging, with at least 1 approving review.
- No direct pushes (do not add bypass actors; the settings check fails when a ruleset that applies to these branches has any).
- Restrict deletions and block force pushes.

The repository already has a ruleset that requires pull requests on the default branch. The script extends it with `release/*` and `release/*/*` rather than adding a second one; the commands below are the manual alternative when no such ruleset exists.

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

### 5. Request the Artifact Registry repositories and the federation

Only for repositories whose `RELEASE_REGISTRIES` names `artifact-registry`. Images are published to Google Artifact Registry through GitHub OIDC and Workload Identity Federation. Nothing is stored in GitHub: no personal access token, no machine account, no service account key. Ask the Google Cloud owners (`apply_release_settings.sh` prints this request with the right names; the Terraform that implements it is in the `polygon-infrastructure` repository, root `google-cloud/aggkit/development`, file `aggkit_public_images.tf`, and its outputs give the values of step 6):

- One Docker repository per component in Artifact Registry, location `<location>`, for example `<location>-docker.pkg.dev/<project>/aggkit`, with **public read** (`roles/artifactregistry.reader` for `allUsers`; the organization policy allows it) so that consumers pull and verify anonymously, with **immutable tags** on, and no cleanup policy that deletes images. With immutable tags a second signature or attestation on the same digest is refused, and a release that already pushed its tags cannot be run again: it needs a new version.
- A Workload Identity pool and an OIDC provider for `https://token.actions.githubusercontent.com`, mapping `google.subject=assertion.sub`, `attribute.repository`, `attribute.environment`, `attribute.ref` and `attribute.job_workflow_ref`, with this attribute condition per component and nothing wider:

  ```
  assertion.repository == "agglayer/aggkit" && assertion.environment == "release-aggkit" &&
  assertion.ref.startsWith("refs/tags/aggkit/v") &&
  assertion.job_workflow_ref.startsWith("agglayer/aggkit/.github/workflows/release-component.yml@refs/tags/aggkit/v")
  ```

  The environment, the tag prefix and the workflow file are those of the component (`release-ger_validator_signer` and `ger_validator_signer/v`, and so on).
- A push service account per component repository whose only role is `roles/artifactregistry.writer` **on that repository**, impersonated only by the principal set of this repository and that component's environment. **No service account keys**: key creation is not blocked by an organization policy, so check before the first release and after any IAM change that `gcloud iam service-accounts keys list --managed-by=user --iam-account=<service account>` is empty, and delete any key that exists.
- Audit logging of Artifact Registry writes and an alert for writes, deletes, tag and IAM changes to a production repository that do not come from its push service account.
- The values for the variables of step 6.

Anyone who can administer Google Cloud IAM or the GitHub settings can still change this gate; keep both groups small and review the audit logs. Separate federations and repositories serve `agglayer/aggkit-staging` (never the production repository) and the private copy.

### 6. Set the repository variables

The release workflow publishes only to the targets named by variables. They are not secrets; set them as **repository** variables (UI: Repository -> Settings -> Secrets and variables -> Actions -> Variables).

| Variable | Value |
| --- | --- |
| `RELEASE_REGISTRIES` | optional: `ghcr` (the default), `artifact-registry`, or both (`ghcr,artifact-registry`) |
| `RELEASE_GHCR_IMAGE_AGGKIT` | `ghcr.io/agglayer/aggkit` (a copy: `ghcr.io/<owner>/<repository>`) |
| `RELEASE_GHCR_IMAGE_GER_VALIDATOR_SIGNER` | `ghcr.io/agglayer/ger-validator-signer` (a copy: `ghcr.io/<owner>/<repository>/ger-validator-signer`) |
| `RELEASE_GHCR_IMAGE_DEV_UI` | `ghcr.io/agglayer/agglayer-dev-ui` (a copy: `ghcr.io/<owner>/<repository>/agglayer-dev-ui`) |

```bash
scripts/release/apply_release_settings.sh --components aggkit,ger_validator_signer,dev_ui --ghcr --apply
# or by hand:
gh variable set RELEASE_GHCR_IMAGE_AGGKIT --repo agglayer/aggkit --body 'ghcr.io/agglayer/aggkit'
gh variable set RELEASE_GHCR_IMAGE_GER_VALIDATOR_SIGNER --repo agglayer/aggkit --body 'ghcr.io/agglayer/ger-validator-signer'
gh variable set RELEASE_GHCR_IMAGE_DEV_UI --repo agglayer/aggkit --body 'ghcr.io/agglayer/agglayer-dev-ui'
```

For a target in Artifact Registry (only when `RELEASE_REGISTRIES` names `artifact-registry`):

| Variable | Value |
| --- | --- |
| `RELEASE_GCP_PROJECT_ID` | the Google Cloud project that owns the repository |
| `RELEASE_GCP_LOCATION` | the Artifact Registry location, for example `europe-west2` |
| `RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER` | `projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>` |
| `RELEASE_GCP_SERVICE_ACCOUNT` | the email of the push service account of the component |
| `RELEASE_IMAGE_AGGKIT` | `<location>-docker.pkg.dev/<project>/<repository>/aggkit`, without a tag |
| `RELEASE_IMAGE_GER_VALIDATOR_SIGNER` | `<location>-docker.pkg.dev/<project>/<repository>/ger-validator-signer`, without a tag |

When the push service account differs per component, set `RELEASE_GCP_SERVICE_ACCOUNT` as a variable of the environment `release-<component>` of each component that has its own (the environment variable wins over the repository variable). It is the only variable an environment may have: any other variable or secret on it would shadow the repository values, and the settings check fails for it.

Optional variables name the runners of the build job: `RELEASE_RUNNER_AMD64` and `RELEASE_RUNNER_ARM64`. They default to the organisation runner groups `amd-runner-2204` and `arm-runner-2204`; a copy of the repository without access to them sets, for example, `ubuntu-latest` and `ubuntu-24.04-arm`.

The workflow checks each target with `scripts/release/check_release_target.sh` in `preflight` and again in its publish job after the approval, and fails if a variable is missing, if a ghcr.io package is outside the allowed namespace (the owner for `agglayer/aggkit`, the repository itself for a copy), if an Artifact Registry image is not under `<location>-docker.pkg.dev/<project>/` (so ghcr.io, Docker Hub, `gcr.io` and another project are refused), if the service account does not belong to the project, or if the image changed while the run waited for approval. The settings check (step 9) runs the same check on the live values.

### 7. Staging packages

Release builds stage their per-platform images in GitHub packages of the repository, `ghcr.io/<owner>/<repository>/<image>-dev` (`aggkit-dev`, `ger-validator-signer-dev`, `dev-ui-dev`), with the workflow token, so the package settings must exist and be right before the first release is published. They are the only place the build job writes to: they are never the release target. A package is created the first time an image is pushed to it, for example by running `Build and Push Docker Image` on a branch once, and is linked to the repository that pushed it. After that, open the package settings and set:

- Manage Actions access: the repository with role Write, and no other repository. `build` needs it to stage the images, and the publish jobs read them with the same token.
- Visibility: as wanted for test images (private for a copy of the repository). The `preflight` job does not read it.
- Manage access: do not grant individual users or other teams Write beyond the package admins. `publish` copies the digests recorded by the `build` job of the same run, so nothing that someone else pushes to the package is published, but keeping the package tight limits pollution and confusion.
- Do not enable a cleanup policy that deletes untagged versions: the staged release images are untagged digests, and they must still exist when the approval is given and `publish` runs.

The staging packages are not a release channel and nothing in them is signed as a release. They hold branch builds and the staged, not yet approved, release images. They stay on ghcr.io instead of moving to a second Artifact Registry repository because they need no new federation, branch builds already use them and nothing in them is trusted by consumers.

### 8. The release packages in ghcr.io

The release packages are written by the workflow token of `agglayer/aggkit`, so the repository needs Write in Manage Actions access of each of them, and consumers need them public:

- `ghcr.io/agglayer/aggkit` exists and is public, and `agglayer/aggkit` already writes it (the plain `v*` releases). Check Organization -> Packages -> `aggkit` -> Package settings: Manage Actions access lists `agglayer/aggkit` with Write and no other repository, and the visibility is public.
- `ghcr.io/agglayer/ger-validator-signer` is created by the first `ger_validator_signer` release, linked to `agglayer/aggkit` with Write, and private, as every new package. Right after that release, an owner of the package (an organization owner) opens Organization -> Packages -> `ger-validator-signer` -> Package settings -> Change visibility and makes it public, and checks Manage Actions access as above. If the package already exists, the same owner first adds `agglayer/aggkit` with Write to its Manage Actions access, otherwise `preflight` cannot read it and the release stops there.
- `ghcr.io/agglayer/agglayer-dev-ui` exists and is public: it was published by the `agglayer-dev-ui` repository, which is linked to it. Before the first `dev_ui` release an owner of the package opens Organization -> Packages -> `agglayer-dev-ui` -> Package settings -> Manage Actions access and adds `agglayer/aggkit` with Write (otherwise `preflight` cannot read the package and the release stops there). While the `agglayer-dev-ui` repository is still linked, keep its access too until its release workflow is retired, then remove it so that only `agglayer/aggkit` writes the package.
- Check anonymously: `docker buildx imagetools inspect ghcr.io/agglayer/<package>:<version>` without a login succeeds.
- Do not grant Write to other repositories, users or teams beyond the package admins: anyone who can write a package can move its tags.

### 9. Run the settings check

From a checkout of the repository, with `gh` and `jq` available and enough access to read the settings:

```bash
scripts/release/check_release_settings.sh --components aggkit,ger_validator_signer,dev_ui
```

Optional: `--json` prints the results as JSON; `--repo owner/name` selects another repository and `--components` selects what to check (`legacy` is the default, the environment `release` of the plain `v*` flow; `aggkit`, `ger_validator_signer` and `dev_ui` add the environment `release-<component>` with its credentials and release targets; `sdk` adds the npm environment `release-sdk`, its reviewers `npm-publish-approvers` and its deployment policies); the environment variables `REPO`, `ORG`, `APPROVERS_TEAM`, `RELEASE_TEAM`, `ENVIRONMENT`, `NPM_APPROVERS_TEAM`, `NPM_ENVIRONMENT`, `IMAGE_VARIABLE` and `GHCR_IMAGE_VARIABLE` override the defaults (`agglayer/aggkit`, `agglayer`, `release-approvers`, `release-manager`, `release`, `npm-publish-approvers`, `release-sdk`, `RELEASE_IMAGE_AGGKIT`, `RELEASE_GHCR_IMAGE_AGGKIT`). The check also fails when immutable releases are not enabled on the repository.

Expected: every line is `PASS`. `release-target[<component>]` reads the variables of step 6 and prints one line per registry of `RELEASE_REGISTRIES`; it fails when the list names an unknown registry, when a variable is missing or when a target is not valid for the repository (a ghcr.io package in the allowed namespace, an Artifact Registry image of the configured project); `environment-credentials[<component>]` fails when the environment holds any secret or any variable other than `RELEASE_GCP_SERVICE_ACCOUNT`. Both print `MANUAL` when the token cannot read them (this needs repository admin access). The script exits non-zero when any control prints `FAIL`. It only reads settings; it changes nothing. What it cannot read are the package settings of step 8 and the Google Cloud side (repository visibility, the federation condition, the service account role and keys): confirm those with the owners from steps 5 and 8, and with the dry run of step 10.

#### When the check runs

The workflow `release-settings-check.yml` runs the check for `legacy,aggkit,ger_validator_signer,dev_ui,sdk`, with `NPM_APPROVERS_TEAM=release-approvers`: in `agglayer/aggkit` the environment `release-sdk` is reviewed by `release-approvers` and the team that owns the package (`aggkit`), because `release-approvers` already has access to the repository and `npm-publish-approvers` does not. The `preflight` of an npm release expects the same. The other controls of `release-sdk` are unchanged. Run by hand, pass the same variable:

```bash
NPM_APPROVERS_TEAM=release-approvers scripts/release/check_release_settings.sh --components sdk
```


| Start | What it covers | What it does not cover |
|---|---|---|
| Every 15 minutes (minutes 7, 22, 37 and 52) | Everything the script reads: rulesets, environments, environment secrets and variables, repository variables, immutable releases and team membership | See the limits below |
| Mondays 06:17 UTC | The same, as a backstop | |
| `push` (`develop`, `release/**`) and `pull_request`, filtered by path | Changes of the check workflow and its scripts | Any change of a setting |
| `branch_protection_rule` | Creating, editing or deleting a classic branch protection rule | Rulesets, which this repository uses. The script reads rulesets only, so it does not read the classic rule that changed |
| `workflow_dispatch` | A run by hand | It detects nothing by itself |

The release pipelines also run the check for their component in `preflight`, before anything is built (`release-component.yml` and `release-component-npm.yml`, in `agglayer/aggkit` only). It checks only at release time, uses the workflow token and stops the release on any `FAIL`. It does not run again after the approval. The `release/0.12` branch has its own release workflow, without this check, and so does any older branch whose workflows do not have it.

Limits:

- Polling is complete only with a read credential in the secret `RELEASE_SETTINGS_READ_TOKEN` (fine-grained: repository Administration, Actions, Environments, Variables and Metadata read, organization Members read). Without it the run uses the workflow token, and teams, environment secrets and variables, repository variables, immutable releases and the bypass list of the tag ruleset are `MANUAL`. `MANUAL` does not fail the run, so a green run does not prove these settings.
- A change that is reverted between two runs is not detected. GitHub can also delay or drop scheduled runs.
- Ruleset bypass actors stay `MANUAL` with a read-only token.
- A pull request never gets the read credential.

A failed run on `develop` is posted to the Slack release channel with its `FAIL` lines. The same set of failures is posted once, and again after a day while it lasts. The state is the artifact `release-settings-state`. Errors of the GitHub API can also make a run fail.

### 10. Dry run with a release candidate

Before the first real release of a component, create a pre-release tag (for example `<component>/v0.0.1-rc.1`, on a commit of `develop` or a `release/<component>/*` branch), publish a GitHub Release for it titled `<component> v0.0.1-rc.1` and marked as a pre-release, and check each control:

1. The release run (event `release`, the workflow `Release <component>`) finishes `preflight` and `build`, and then `publish` waits for review of the environment `release-<component>`. The `build` job summaries show the staged image digests in the staging package, and nothing exists yet in the release target for the version (`docker buildx imagetools inspect <image>:<version>` reports not found).
2. The person who published the release cannot approve the run, and a user outside `release-approvers` cannot either.
3. A release for a tag of the component on a commit that is not on `develop` or a `release/<component>/*` branch fails in `preflight` and never reaches `build` or `publish`. A published release cannot be deleted once immutable releases are on, so run this case in a copy of the repository, and test the tag check locally with `COMPONENT=<component> scripts/release/check_tag_ancestry.sh` (`RELEASE_TAG` and `RELEASE_SHA` reproduce the release event). Clear one variable of step 6 in the copy to see `preflight` fail on the release target. Re-running the whole workflow of a published version fails in `preflight` because the version is already published, and so does a component release whose version is already in the package from a plain `v*` release.
4. After approval, `publish` prints the tag, the commit, the version and the same digests, and its attestation verification step passes for every staged image. The job summary says which moving tags were moved and why. For Artifact Registry the Google Cloud authentication succeeds without any secret, and the login and the copy create the tags in the production repository. The platform image digests inside the published manifest list match the staged digests, and the signature push works.
5. The federation refuses everything else: a run from a branch is not accepted by the environment, and the same workflow in a fork, another repository or another environment fails at `Authenticate to Google Cloud`. A tag push without a published release, and a manual dispatch, do not start the workflow at all. The audit log of the repository shows only writes from the push service account.
6. After a green run, verify the result as described in [Verifying release images](./release_verification.md): `cosign verify` succeeds for the new tags, and `gh attestation verify` succeeds for the platform images.

Tag names are immutable once published, so use a throwaway version for the dry run and do not reuse it.

## When publishing fails part way

If `preflight` or `build` fails, nothing was written to the release target; only untagged staged digests may remain in the staging package, and a re-run after fixing the cause is safe. If the release target check fails, fix the variables of step 6 (the message names the variable). If the attestation verification in `publish` fails, nothing was promoted either; do not work around it, find out why a staged image has no valid attestation. If a run is not approved or is rejected, the staged images stay in the staging package unreferenced and are not published. The staged digests that `publish` needs are kept as run artifacts for 30 days, which is also the longest a run can wait for approval; a run approved or re-run after the artifacts expired fails in `publish` without writing anything, so publish a new version instead. If `Authenticate to Google Cloud` fails, the federation condition did not match the run (repository, environment, tag, workflow file) or the provider or service account variable is wrong; nothing was written.

The publish job pushes the manifest lists first and then signs them. If signing fails after the manifests were pushed, the version is already visible in the registry but is not signed. Do not trust or use an unsigned published version. Use "Re-run failed jobs" on the run only when the registry accepts a second write of the same tags (a repository with immutable tags refuses it, and so does the check that the version is not published), otherwise cut a new version. A full re-run of the whole workflow fails in `preflight` because the version is already published.

Besides the version tags, the repository also lists signature artifacts (tags such as `sha256-<digest>.sig`) and the SBOM and provenance manifests of the platform images. These are expected and are not extra releases.

## Residual risks

- Two colluding maintainers (one starting the run, one in `release-approvers`) can still publish an image. Keep the approver team small and review membership regularly.
- Whoever can administer Google Cloud IAM for the project (widen the federation condition, add a key, grant the writer role), or administer the GitHub repository settings (the environment rules and the variables), can publish to the production repository without a release run. Keep both groups small, check that the push service accounts have no keys, and use the audit-log alert on writes that do not come from the push service account.
- A tag that passes the environment rules gives its workflow run, after the approval, write access to the release target. The run uses the workflow file of the tagged commit, so the tag ruleset (step 3), the protection of the branches the tag must come from (step 4) and the review of the approvers are what keep a modified workflow from using it. The federation condition adds the second lock for Artifact Registry: it only accepts the environment of the component, a tag of the component and the workflow file path, and the environment only deploys from tags of the component, so a workflow on a branch cannot get the access.
- The repository variables name the target but grant nothing in Artifact Registry: changing them to another project only makes the publish fail, because the federation and the service account belong to the configured project, and the checks refuse a registry that is not that project's own. A variable set on a release environment would shadow the repository value, so the settings check fails when an environment has any other than the service account. In ghcr.io the variables of a copy can only name a package of the copy itself.
- ghcr.io has no federation condition: the write access of the release packages is the Write role of `agglayer/aggkit` in their Manage Actions access, and any workflow of the repository with `packages: write` could use it. The workflows of `develop` that have `packages: write` are the release pipeline and the branch builds (which write only `<image>-dev` packages); a modified workflow needs a reviewed pull request (step 4) or a protected tag (step 3), and `release/0.12` publishes its plain `v*` versions there by design. ghcr.io tags can be overwritten by anyone with Write, so consumers verify the signature and pin a digest ([Verifying release images](./release_verification.md)).
- A staged image can be tampered with only in a bounded way. `publish` copies the exact digests recorded by the `build` job of the same run, and a digest is the hash of the content, so a different image pushed to the staging package cannot take their place and is never published. Anyone with write access to the package can still add or delete versions there (for example delete a staged image, which makes `publish` fail), but cannot change what is published. For that reason the staging packages should grant write access only to the repository and the package admins, but they are not part of the trust base of a published image.
- The reviewer sees the staged digests in the `build` job summaries before approving, not a human-readable review of the code in the images. The approval confirms the tag, the commit and that the build succeeded, including the version check inside the image.
- The ancestry check in `preflight` relies on steps 3 and 4. A release run uses the workflow file from the tagged commit, so someone who can create a tag could also create it on a modified workflow. Protecting tags (step 3) and the branches the tags must come from (step 4) is what keeps this check meaningful, and immutable releases keep a published release and its tag from being replaced afterwards.
- The release workflows of this branch no longer run for a plain tag push. The `release/0.12` branch keeps the earlier tag-triggered workflow under a documented, time-limited exception (see [Release lifecycle](./release_lifecycle.md#exception-the-release012-branch)); until it ends, a `v*` tag created on that branch starts a release run without a GitHub Release and without an approval, and the tag ruleset and the branch rules are what protect it. It writes `ghcr.io/agglayer/aggkit`, the package of the `aggkit` component: it refuses a version that is already in the package from another commit, and never moves `latest` away from a higher stable version.
