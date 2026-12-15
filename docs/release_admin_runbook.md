# Release administration runbook

The settings that gate releases of `agglayer/aggkit` are scripted. Both scripts need `gh` and `jq`.

## Check

`scripts/release/check_release_settings.sh` is read-only. It prints one line per control (`PASS`, `FAIL` or `MANUAL`) and exits 1 when any control fails.

```bash
scripts/release/check_release_settings.sh --repo agglayer/aggkit --components legacy,aggkit,ger_validator_signer,dev_ui
```

`--components` takes a comma separated list of `legacy` (environment `release`, tags `v*`), `aggkit`, `ger_validator_signer`, `dev_ui` (environment `release-<component>`, tags `<component>/v*`) and `sdk` (npm environment `release-sdk`). The default is `legacy`. The npm settings of `sdk` (two-factor only, trusted publisher) are applied at the cutover and are reported as manual.

The workflow `Release settings check` runs it every Monday and on demand. It needs the repository secret `RELEASE_SETTINGS_READ_TOKEN`, a fine-grained token with read access to administration, environments and variables of the repository and read access to the organization members; without it the workflow token is used and the controls that need more report `MANUAL` or fail.

## Apply

`scripts/release/apply_release_settings.sh` is idempotent and a dry run by default: it prints each `gh api` call and the difference with the live state. Add `--apply` to make the changes. It needs a token with repository admin access and read access to the organization teams.

```bash
scripts/release/apply_release_settings.sh --repo agglayer/aggkit --components legacy,aggkit,ger_validator_signer,sdk,dev_ui
scripts/release/apply_release_settings.sh --repo agglayer/aggkit --components legacy,aggkit,ger_validator_signer,sdk,dev_ui --apply
```

It manages:

- the tag ruleset `release-tags`: creation, update and deletion limited to the team `release-manager`, for `v*` and, with components, `*/v*`;
- the branch rules of `develop`, `release/*` and `release/*/*` (pull request, one approval, no force push, no deletion) in the existing ruleset;
- the environments `release` and `release-<component>`: required reviewers `release-approvers` (`npm-publish-approvers` for `release-sdk`), self review prevented, no admin bypass, a deployment policy per component tag;
- the immutable releases setting and the release target variables, which it only reports.

It never changes organization teams, packages or cloud resources: for those it prints the text of the request to send to the organization owners, the Google Cloud owners or the npm owners. A team that is a reviewer needs access to the repository, otherwise GitHub drops it.

## Tests

```bash
scripts/release/apply_release_settings_test.sh
scripts/release/check_release_settings_test.sh
scripts/release/check_release_target_test.sh
```

They use fixtures and make no network calls.
