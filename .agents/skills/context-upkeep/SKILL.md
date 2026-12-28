---
name: context-upkeep
description: Evaluate or improve the context files and documentation of this repository (AGENTS.md files, skills, docs, READMEs, templates, prompts) by probing what the model that runs it needs on real tasks. Use when asked to audit, clean up, shrink or update agent context or docs. Takes a mode, evaluate (report only) or improve (report and changes).
---

# Context upkeep

Each generation of models needs different context. This skill does not say what good context looks like: it is a
procedure to find out what **you**, the model running it, need to work in this repository. Run it with the same kind
of model that writes and reviews code here. The properties the context must have are in the
[context rubric](../../context-rubric.md) (`.agents/context-rubric.md`); read it before you start.

## Mode

The request names one of two modes:

- `evaluate`: report only. Create, edit, move or delete no file in the checkout, not even a model note, and publish
  nothing (no commit, push, pull request or comment). Return the report to whoever asked.
- `improve`: report, and change context and documentation files, delivered as a pull request.

If the mode is missing or is anything else, say which two are accepted and stop. Write nothing.

In both modes keep your own files (snapshots, notes, probe records) in a temporary folder outside the repository.
Record `git status --porcelain` and `git rev-parse HEAD` before you start. After an `evaluate` run both must be the
same: check it and say so in the report.

## 1. Inventory

List every context and documentation file with its line count and what links to it.

- Start at the root `AGENTS.md` and follow links, visiting each file once. Note how many hops away each file is.
- Reconcile with the tracked files (`git ls-files`, and `git ls-files -s` to spot symlinks, mode `120000`). Cover
  nested instruction files, aliases and whether their target exists, skills, READMEs, pull request and issue
  templates, prompt files, the mdBook (`docs/`, `book.toml`) and documentation outside it, including the load tests
  of `dev_ui`.
- List the files that nothing links to, and the broken links and aliases.

## 2. Probe your own needs

Choose five recently merged pull requests of different kinds (for example a bug fix, a configuration change, a CI
change, a new endpoint, a documentation change) with `git log` or `gh pr list --state merged`, spread over the
components. If you were given the cases, use exactly those. For each one record:

- the pull request and the SHA of the commit it was merged onto (the parent);
- one paragraph that states the task as a person would have asked for it, without the solution.

Give each case to a fresh probe: a subagent running the same model as you, which gets only the parent snapshot and
the paragraph. Ask it to find what it needs and to write a plan. It edits nothing.

- Make the snapshot outside the repository without history, so that the solution cannot be read:
  `git archive <parent> | tar -x -C <folder>`. The probe does not look up the pull request or newer commits.
- The probes must measure the context as it is now. Where a context file differs between the parent and the
  revision you evaluate, copy the current one into the snapshot, in the place where the parent had it or its
  predecessor. Keep the parent's version of any file that the pull request itself changed, since the current one may
  contain the answer. Record every file you copied. If the current context cannot be placed sensibly, choose
  another case.
- Without subagents, do the probes yourself, one at a time, restarting discovery as if you had read none of the
  files before. Say in the report that the probes were not independent.

Record for each probe:

1. the files it opened, in order, up to the first relevant one;
2. what it had to infer from the code that one line of context would have told it;
3. context it loaded and did not use;
4. wrong assumptions, each with the sentence that caused it or the sentence that was missing;
5. instructions it found that it would have followed anyway.

## 3. Reflect

Answer each question in the report, with the probe records as evidence:

1. What would you do without being told? It can be removed.
2. Which sentence would have prevented a mistake of the probes? It can be added.
3. Which sentences are ambiguous, or contradict each other or the code?
4. What is written for a model weaker than you (hand-holding, repeated warnings, emphasis), and what assumes
   abilities that you do not have?
5. What should move from always loaded (`AGENTS.md`) to loaded on demand (a skill or a linked page), or the other
   way round?

## 4. Check the facts

Every command, path, file name, Make target, workflow name and link in the context files must exist; check the
documentation the same way. Run only commands that are cheap and safe: no network writes, no deployments, nothing
that changes tracked files (formatters, generators, dependency updates). Mark each claim you could not check as not
verified, which is different from false.

## 5. Apply the rubric

Apply every property of the [rubric](../../context-rubric.md) to each file of the inventory and list what fails,
with the file and the evidence.

## 6. Change the files (`improve` only)

- Edit context and documentation only, never code or configuration, and only for a finding of steps 2 to 5.
- When people still need some material, move it and link to it instead of deleting it.
- If the diff is large, use one pull request per area.

## 7. Probe again (`improve` only)

Run the same five probes with the same model, parents and paragraphs, overlaying the candidate context this time,
and compare each one with its record of step 2. Discard a change, and probe again if others remain, when with it a
probe:

- makes a mistake that it did not make before;
- misses guidance that the task needs;
- reads more irrelevant files, or writes a worse plan.

When two runs cannot be compared, do not claim an improvement: keep the case as an open decision for a person.

## 8. Report

Use this checklist. In `evaluate` mode return the report to whoever asked. In `improve` mode it is the description
of the pull request (follow [the template](../../../.github/PULL_REQUEST_TEMPLATE.md)), never a file in the
repository.

- [ ] Mode, exact model ID, evaluated SHA, and whether the probes were independent.
- [ ] Inventory: line counts, links, hops, unlinked files, broken links and aliases.
- [ ] Five cases (pull request, parent SHA, paragraph, copied context files) and their five probe records.
- [ ] The five answers of step 3.
- [ ] Fact checks: false and not verified.
- [ ] Rubric failures per file.
- [ ] `improve` only: changes made and discarded, and the probe results before and after. In `evaluate` mode, write
      "rerun not applicable".
- [ ] Decisions left for a person.
- [ ] A model note of two or three lines: proposed only in `evaluate` mode, added in step 9 in `improve` mode.

## 9. Add the model note (`improve` only)

Append the date, your model ID and two or three lines about what you needed differently from what was there to the
[model notes](../../context-rubric.md#model-notes), in the same pull request.
