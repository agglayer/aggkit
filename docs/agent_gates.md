# Agent gates

Agent gates are optional reviews of a pull request by a model, asked for with a comment. Each gate publishes its own
commit status and its own comment. No gate is part of `ci-gate`, and a gate changes nothing in the other checks of the
pull request.

The only gate registered today is `example`. It shows that the framework works: it always passes and has no opinion
about the change.

> **Models.** The key of the Anthropic API is the only model key wired into the workflow today. A model that starts
> with `anthropic/` receives it; any other provider receives no key and ends with the status `agent error`. See
> [Configuration](#configuration).

## Using the gates

1. Ask for a review when the pull request is ready for one, not after every push.
2. Fix the blocking findings, and only those. Notes are optional.
3. Ask again.
4. When a gate says `needs a human decision`, stop and hand it to a person: a reviewer decides whether to fix more, to
   [override](#override) the gate or to change the pull request.

### Commands

A command is the first line of a new comment on a pull request. It starts at the first character of that line, and
editing a comment does not run it.

| Comment | What it does |
|---|---|
| `/review` | Reviews the head of the pull request with every registered gate |
| `/review example` | Reviews it with the gates that are named, separated by spaces |
| `/override <gate> <reason>` | Sets one gate to success on the head of the pull request |
| `/hotfix <reason>` | Sets the four reserved gates to success on the head of the pull request, see [Hotfix](#hotfix) |

For example:

```text
/override example The finding is about code that this change does not touch
```

```text
/hotfix The bridge service cannot start on the released version
```

### Who can use them

Only users with `write`, `maintain` or `admin` permission on the repository can trigger anything. Bots cannot.

GitHub starts a run of the `Agent gates` workflow for any pull request comment that begins with a command. For anybody
else, that run only checks the permission: there is no answer, no status and no call to a model.

`/override` and `/hotfix` also need somebody other than the author of the pull request.

A command from a writer that is not valid, such as an unknown gate or a bypass without a reason, gets no reply either:
its run fails and says why in the Actions tab. To try again, write a new comment instead of running the jobs again.

Commands for one pull request run one after another. A new `/review` for the same set of gates cancels the older one
that is still running or waiting.

## Results

A status belongs to the commit that was the head when the command was given. A new push inherits none: ask for a new
review. If the head moves during a review, the result stays on the reviewed commit and the comment warns about it.

A merged pull request can still be reviewed: the commands use its last head.

| Gate | Status | Description | Meaning |
|---|---|---|---|
| any | pending | `review in progress` | |
| any | success | `passed in round N` | No blocking finding |
| any | success | `not applicable` | No changed file is one that the gate reviews. The model is not called |
| any | failure | `N blocking findings in round N` | |
| any | failure | `needs a human decision: ...` | It still fails in round 3 or later |
| any | success | `overridden by @user` | A person [overrode](#override) it |
| reserved | success | `hotfix bypass by @user` | A person declared a [hotfix](#hotfix) |
| any | error | see [Errors](#errors) | There is no review result |

Each gate keeps one comment on the pull request with the findings of its last finished review and the bypasses. Its
first line is a hidden block with the history of the gate: do not edit it.

Comments are public. So is the reason of a bypass.

## Review policy

The full policy that the model receives is `.github/agent-gates/policy.md`. The scripts enforce the following rules
whatever the model answers.

A **round** is one finished review of a pull request by one gate. Errors, `not applicable` results and bypasses are not
rounds.

A finding blocks only when the model marks it as blocking and gives a concrete scenario and a minimal fix. Otherwise it
is a note. From round 2 on:

- A blocking finding that is still open keeps counting.
- An open finding that a later review no longer reports is dropped.
- A finding that was a note or was dropped does not block later, unless the lines it refers to changed since then.
- From round 3 on, a new finding blocks only if it is on lines changed since the previous round.
- A change counts only when it can be proven. After a force push, for example, the model reviews the whole pull request
  and no line is taken as changed.

### Critical risks

A finding can have a `criticalKind`:

| `criticalKind` | Risk |
|---|---|
| `security` | Someone can do or read something they must not |
| `funds-loss` | Funds are lost, locked or sent to the wrong place |
| `data-loss` | Data is destroyed or corrupted and cannot be rebuilt |

A critical finding blocks in any round, also on unchanged lines and after it was a note or was dropped. It still needs
the scenario and the fix.

## Bypasses

A bypass is recorded in the comment of each gate it affects, with who gave it, when, on which commit and why. It is only
about that commit, it settles no finding, and the next review starts from the same history.

A bypass changes the status of a gate. It does not change `ci-gate`, any release check or the approvals that a pull
request or a release needs.

### Override

`/override <gate> <reason>` sets one gate to success. The gate is a registered one or one of the reserved names, and the
reason has at most 500 characters.

### Hotfix

`/hotfix <reason>` is for a change that cannot wait for reviews. It acts on four contexts that are reserved for future
gates:

| Gate name | Status context |
|---|---|
| `code` | `gate/code-review` |
| `description` | `gate/pr-description` |
| `docs` | `gate/docs-context` |
| `tests` | `gate/tests` |

None of them has a review yet, so `/review` does not accept these names. A gate registered under any other name,
`example` included, is not affected by `/hotfix`.

It also adds the `hotfix` label to the pull request and creates one issue, `Post-merge review of hotfix #<pr>`, with
links to the pull request and the commit. Another `/hotfix` on a later commit adds that commit to the same issue.

The review is still owed. After the merge:

1. Review the change, with `/review` on the merged pull request for the registered gates and by a person for what no
   gate covers.
2. Fix what it finds in a new pull request that links the issue.
3. Close the issue.

## Errors

An error is not a failed review: it says nothing about the change and is not a round.

| Description | What happened |
|---|---|
| `agent error` | The model, its key or the setup did not work, or two answers in a row were not valid |
| `the result is missing or not valid` | The review job left nothing that can be published, for example because it was cancelled |
| `the result is too long to publish` | |
| `the result refers to a private issue` | The answer repeated eight words in a row of a private text. It is replaced by a fixed sentence |
| `the result could not be published` | GitHub refused a write |
| `the history of the gate cannot be used` | The hidden block is corrupt, or more than one comment has it |

For most of them, look at the run in the Actions tab and give the command again. A history that cannot be used also
blocks bypasses of that gate. Deleting its comment starts it again at round 1 and loses the recorded findings and
bypasses.

The gates have no private input today.

## Costs

- A command that is not a review never calls a model. Neither does a gate that is not applicable.
- A review calls the model once, or twice if the first answer is not valid. Each call is limited to 20 minutes.
- The comment of a finished review shows the model, the input and output tokens, the cost and the duration. The summary
  of the job shows them for every result.
- The cost is calculated from the tokens that the provider reports and the prices in the pinned OpenCode release. It is
  not the invoice, and a price that changes later is only right after an update of the release.
- There is no spending limit other than these.

## Dry run

A manual run of the `Agent gates` workflow reviews a pull request without publishing anything: no status, no comment.
It is on by default, and it still calls the model. The job summaries show the status that each gate would have and its
metrics, not the findings.

```bash
gh workflow run agent-gates.yml -f pr=123 -f gates=example -f dry_run=true
```

Leave `gates` empty for every registered gate. With `dry_run=false` the run publishes, as `/review` does. A manual run
cannot bypass a gate.

## Configuration

Set these in the Actions variables and secrets of the repository.

| Name | Kind | Use |
|---|---|---|
| `AGENT_GATE_MODEL` | variable | Model of every gate, as `<provider>/<model>` |
| `AGENT_GATE_MODEL_EXAMPLE` | variable | Model of the `example` gate, instead of the one above |
| `AGENT_GATES_APP_ID` | variable | ID of the GitHub App that publishes. Optional |
| `AGENT_GATES_APP_PRIVATE_KEY` | secret | Private key of that App. Optional |
| `ANTHROPIC_API_KEY` | secret | Key of the Anthropic API, used only for models that start with `anthropic/` |

The secret `ANTHROPIC_API_KEY` is passed only to the review job and only to the step that calls the model. That step
receives the key only when the model of the gate, `AGENT_GATE_MODEL_<GATE>` or else `AGENT_GATE_MODEL`, starts with
`anthropic/`. Any other model gets no key and ends in `agent error`; other providers need their own key before they
can be used.

The model must be one that the pinned OpenCode release knows, for example `anthropic/claude-sonnet-5-6`. The release
includes the list of models and their prices, and nothing newer is downloaded. A model that is not in it, because it is
newer than the release or was retired, ends in `agent error`. To use a newer model, update `OPENCODE_VERSION` and
`OPENCODE_SHA256` in `.github/actions/agent-gate/action.yml` to a release that has it, and run the tests with that
program:

```bash
AGENT_GATES_OPENCODE=/path/to/opencode python3 -m unittest discover -s scripts/agent-gates -p 'test_*.py'
```

Without the App, the workflow token publishes as `github-actions`. Set both App values or neither: with only one, the
commands fail. The App needs read access to contents and write access to issues, pull requests and commit statuses.
A gate only reads the history that was written by the current publisher, so changing it starts every pull request again
at round 1.

## Adding a gate

A gate needs a prompt and an entry in the registry, and no change to the workflows or to the code of the scripts.

1. Write the prompt in `.github/agent-gates/prompts/<name>.md`. It says what the gate looks for. The policy and the
   verdict schema are added to it.
2. Add an entry to `.github/agent-gates/gates.yml`, which is written as JSON:

   ```json
   {
     "name": "changelog",
     "context": "gate/changelog",
     "prompt": "prompts/changelog.md",
     "applies": {"include": ["*.go"], "exclude": ["*_test.go"]},
     "modelVariable": "AGENT_GATE_MODEL_CHANGELOG",
     "slot": "spare_1"
   }
   ```

| Field | Value |
|---|---|
| `name` | Name used in the commands: lower case letters, digits and `-` |
| `context` | Status context, `gate/...`, used by no other gate |
| `prompt` | Path of the prompt, relative to `.github/agent-gates` |
| `applies` | The gate runs if a changed file matches `include` and not `exclude`. `*` also matches `/` |
| `modelVariable` | Variable with the model of this gate, starting with `AGENT_GATE_MODEL_` |
| `slot` | Output of the workflow for its result, used by no other gate |

There are four spare slots, `spare_1` to `spare_4`. A gate with a reserved name (`code`, `description`, `docs` or
`tests`) uses that name as its slot and the context of the table in [Hotfix](#hotfix) instead.

The gates run from the default branch, so a new or changed gate takes effect once it is merged.

## What a gate can read

A gate treats the pull request as data. It gets the title, the description, the commit messages, the diff and the
regular files of the head. Nothing from it is built or run, and the model can only list, search and read those files.
This is tested before every review, and a review that cannot prove it ends in an error.
