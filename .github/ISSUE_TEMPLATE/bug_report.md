---
name: Bug report
about: Something behaves differently from what it should
title: ""
labels: bug
assignees: ""
---

<!-- issue-format: v1 -->
<!--
Title: the outcome once this is closed, not the activity.
Format and rules: https://github.com/agglayer/aggkit/blob/develop/.agents/issue-rubric.md
Anything sensitive, or that you are unsure about, does not belong in a public issue. Remove secrets everywhere.
-->

## Summary

<!-- Two to four sentences that make sense on their own: what changes and why. -->

## Why

<!-- Who it affects and the evidence: numbers, links, a way to see it. -->

**What happens:**

**What should happen:**

**How to reproduce:**

**Version or commit:**

**Logs:**
<!-- Only the relevant lines, with secrets, tokens, keys and private addresses removed. -->

## Scope

**In:**

**Out:**

## Proposed approach

<!--
How the problem is meant to be solved, in a few short lines: the main idea and the parts that change. It is a
proposal; the criteria decide. None if there is no known approach; if a person has to choose, use Open questions.
-->

## Acceptance criteria

<!--
Numbered AC1, AC2, ... with no gaps. Each one states one observation that holds or does not, and says how it is
checked: [diff], [test], [command] or, as a last resort, [manual]. For example:
1. AC1 [test]: A malformed address in the `from` filter gets status 400. Check: `TestAddressFilter` in
   `aggkit/bridgeservice/` sends `0x12` and expects 400.
If all of them hold, the issue is done. More than about seven calls for an epic.
-->

1. AC1 [test]:

## Pointers for the implementer

<!--
Paths and names in the code, related issues and pull requests, constraints (compatibility, config, migrations,
what must stay as it is). Mark as new what does not exist yet.
-->

Verified on YYYY-MM-DD at <commit>

## Open questions

<!-- What a person still has to decide, each with its options, or None. With open questions, add the `needs-decision` label if you can. -->

## Dependencies

Blocked by:
Blocks:
