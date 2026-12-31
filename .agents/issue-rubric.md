# Issue rubric

The format of an issue of this project and the rules it is judged against. It applies to issues in
agglayer/aggkit (public) and agglayer/issues (private). The [`write-issue`](skills/write-issue/SKILL.md) skill
writes, evaluates and splits issues with it, and a person writing by hand follows the same text.

An issue has three readers: whoever implements it, a person who reads it to debate it, and whoever checks that a
change closes it. Each rule below serves at least one of them.

## Format

The title is the GitHub title. The body is Markdown: the marker on the first line, then these `##` sections, all of
them, in this order.

```markdown
<!-- issue-format: v1 -->

## Summary

## Why

## Scope

## Proposed approach

## Acceptance criteria

## Pointers for the implementer

## Open questions

## Dependencies
```

The marker tells a reader or a tool that the whole body was written in this format and can be judged strictly. It
goes only on such a body: an older issue stays unmarked until its body is rewritten in full.

| Part | Content | Reason |
|---|---|---|
| Title | The outcome, not the activity: "The bridge service rejects a malformed address filter", not "Look into address filters". | A list of titles shows what will be true when each one is closed. |
| Summary | Two to four sentences: what changes and why. It makes sense on its own. | Many readers stop here. |
| Why | The problem, who it affects and the evidence: numbers, links, a way to see it. | It lets a person decide whether the work is worth doing. |
| Scope | What is in, and what is explicitly out. | It stops the change from growing. |
| Proposed approach | How the problem is meant to be solved, in a few short lines: the main idea and the parts that change, or `None`. See [Proposed approach](#proposed-approach). | A person can debate the solution before anybody writes it. |
| Acceptance criteria | Numbered statements that decide when the issue is done. See [Acceptance criteria](#acceptance-criteria). | The verdict on a change rests on them. |
| Pointers for the implementer | Paths and names in the code, related issues and pull requests, constraints (compatibility, config, migrations, what must stay as it is), and the date and commit of the verification. | The implementer starts from facts. |
| Open questions | What a person still has to decide, each with its options. `None` when there is nothing. | Decisions are visible instead of being guessed. |
| Dependencies | `Blocked by:` and `Blocks:`, with issue references, or `None`. The native GitHub relations say the same. | It gives the order of the work. |

For a bug, "Why" also has what happens, what should happen, how to reproduce it, the version or commit, and the
relevant logs with secrets, tokens, keys and private addresses removed.

## Proposed approach

The summary says what changes and the criteria say when it is done; this section says how to get there.

- **Written for a person.** The idea in plain words, at the level at which somebody would agree or object. Paths,
  helpers and other details go under "Pointers for the implementer".
- **Only what is known.** It rests on the code as it is and on decisions already taken. With no known approach it
  says `None`; when a person has to choose one, the options go under "Open questions".
- **A proposal.** The criteria are what a change is judged against, so another way that meets them, inside the scope,
  is fine. What has to be done in one particular way is a constraint: it goes in the scope or in a criterion.

| Weak | Why | Better |
|---|---|---|
| Validate the filter and add tests. | It repeats the goal. | Check the address where the request is parsed, before any query runs, and answer from there as the other parameters do. |

## Acceptance criteria

```markdown
1. AC1 [test]: A malformed address in the `from` filter gets status 400. Check: `TestAddressFilter` in
   `aggkit/bridgeservice/` sends `0x12` and expects 400.
2. AC2 [command]: The help of the command lists the new flag. Check: `aggkit run --help` prints `--example-flag`.
3. AC3 [diff]: The config reference describes the new field. Check: a line for `ExampleField` in `docs/common_config.md`.
```

Ids are `AC1`, `AC2`, ... with no gaps, so that a pull request can answer each one by id. Once an issue is
published, keep each id on its criterion; a removed criterion leaves a note ("AC2: removed") so that earlier
references keep their meaning.

Each criterion:

- **States one observation.** When one half can hold while the other fails, they are two criteria, and a reviewer
  can point at the one that was missed.
- **Is binary.** It holds or it does not. Name what is observed (a status code, an output line, a field) in place
  of a judgement such as "works well" or "is robust", which two reviewers would answer differently.
- **Says how it is checked**, so that the reader knows where to look:

  | Kind | The check names |
  |---|---|
  | `diff` | the place in the change where it can be seen |
  | `test` | the test, by name or description and location, and what it expects; it passes |
  | `command` | the command and what it must print |
  | `manual` | where a person looks, what they do and what they must see; the last resort, because nobody can repeat it from the diff |

- **Gives a threshold and a way to measure it** when it is about a quantity: "p95 under 200 ms over 100 requests
  with load profile X", not "faster".
- May be negative ("`GET /x` no longer returns `y`").

Together the criteria are sufficient: if all of them hold, the issue is done, and nobody has to read the rest to
decide it.

| Weak | Why | Better |
|---|---|---|
| The API handles bad input properly and is documented. | Two claims, one of them a judgement, no check. | `AC1 [test]`: `GET /x?id=abc` returns 400; a test sends it and expects 400. `AC2 [diff]`: the REST API page lists 400 for `/x`. |
| Sync is faster. | No number, no measurement. | `AC1 [command]`: the sync benchmark over blocks 0 to 10000 reports under 60 s. |

## Rules for the whole issue

- **One issue, one pull request**, as far as possible. More than about seven criteria, or an expected change of more
  than about 1000 lines, means an epic with sub-issues: smaller changes can be reviewed and reverted one at a time.
- **Plain writing.** Short sentences, terms defined once, no filler. The summary, the approach and the criteria can
  be read in a couple of minutes and are enough to discuss the issue.
- **Verified.** Every path, name, command and number was checked against the repository when the issue was written,
  and the pointers say when: `Verified on YYYY-MM-DD at <commit>`. A reader can then tell what may have moved. A
  thing that the issue creates is marked as new.
- **Ready means decided.** An issue with open questions is labelled `needs-decision` and is not ready to be
  implemented. When a question is answered, the answer moves into the scope or the criteria and the question is
  removed, so that there is one place to read the decision.
- **Public or private.** Anything sensitive (security, a partner, credentials, internal infrastructure) goes to
  agglayer/issues, and so does anything you are unsure about: publishing cannot be undone. Secrets are removed in
  both places. A public issue may give the reference of a private one (`agglayer/issues#N`) and never its content.

## Epics

An epic uses the same sections:

- **Summary:** the goal.
- **Scope:** the decisions taken, what is in and what is out.
- **Proposed approach:** the way to the goal, and why the work is split like this.
- **Acceptance criteria:** how to check that the epic as a whole is done.
- **Dependencies:** the sub-issues in order, and which one blocks which.

Each sub-issue follows the format on its own and is understandable without reading its siblings.

## In the pull request

A pull request lists, under "Issues", each issue it closes and, for every criterion id of that issue, where it is
met: the file, the test, or the command and its output. Ids are grouped under the closing reference, because two
issues both have an `AC1`. The text of a criterion of a private issue is not repeated, and the evidence has to be
safe to publish. An issue is closed by a pull request only when every criterion is met; otherwise the description
says "Part of" and what is left.
