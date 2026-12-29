# Context rubric

The properties that the context and documentation of this repository must have. Context is what coding and review
agents read to work here: `AGENTS.md` files and their aliases, skills, prompt files and templates. Documentation is
the READMEs, `docs/` and every other page written for people or agents. Each property has a check: apply every one to
every file and record the result, as step 5 of the [context upkeep skill](skills/context-upkeep/SKILL.md) says.
A failure is a finding, not by itself a permission to edit.

| Property | What must hold | How to check |
|---|---|---|
| Reachable | Every context file can be found from the root `AGENTS.md`. | Follow links from the root: each context file is at most two hops away, and each link says when to read it. A symlink alias is as reachable as its target; one with no target fails. |
| One place per fact | A fact is stated once and linked from everywhere else. | Look for the same rule, command or value in two files. Keep one as the source and link to it. A symlink alias is not a second copy. |
| True | Commands, paths, file names, targets, workflows and links exist, and nothing describes a past state. | Look each one up in the current tree and run the commands that are cheap and safe. Report "false" and "not verified" separately. |
| Scoped | What applies to one component is in that component's folder; the root holds only what the components share. | Compare each statement with the component boundaries in the root `AGENTS.md`. |
| Sized | A file that is always loaded is small; long material is in files loaded on demand. | Count lines (`wc -l`). Default budgets, to stay strictly below: 150 for an `AGENTS.md`, 300 for a skill, 500 for a documentation page. |
| Why, not only what | A rule comes with its reason when the reason is not obvious. | For each such rule, ask whether a reader could apply it to a case it does not mention. |
| For the reader it has | Agent context and documentation for people are separate files when their needs differ, and neither copies the other. | Name the reader of each file and look for content meant for the other one. |
| Dated workarounds | An instruction that exists because of a weakness of a model says which model and since when. | Each one carries a date (`YYYY-MM-DD`) and a model ID, so that a later run can test it and remove it. |

A run may change a line budget when it gives the reason in a model note.

## Model notes

A log of what the models that ran the [context upkeep skill](skills/context-upkeep/SKILL.md) needed differently
from what they found, so that the drift between models stays visible. These are dated observations, not rules.
Only an `improve` run adds an entry, and it adds at the end:

```text
### YYYY-MM-DD, <model ID>
Two or three lines: what this model needed, or did not need, and any budget change with its reason.
```
