import json
import re
import unittest

import policy
from policy import ChangedLines, InvalidDocument, StateError, decode_state, encode_state, evaluate, parse_verdict

GATE, PR = "example", 7
SHAS = [None] + [digit * 40 for digit in "12345"]


def finding(key, line=10, severity="blocking", file="app/main.go", **extra):
    return {
        "id": key,
        "severity": severity,
        "file": file,
        "line": line,
        "title": f"Problem {key}",
        "scenario": "An empty batch makes the loop panic.",
        "fix": "Return early when the batch is empty.",
        **extra,
    }


def document(*findings, verdict="fail"):
    return parse_verdict(json.dumps({"verdict": verdict, "summary": "Reviewed.", "findings": list(findings)}))


def touched(*lines, file="app/main.go"):
    """Lines replaced one by one, so that their numbers do not move."""
    patch = "\n".join(f"@@ -{n} +{n} @@\n-old\n+new" for n in sorted(lines))
    return ChangedLines([{"filename": file, "status": "modified", "changes": 2 * len(lines), "patch": patch}])


class Rounds:
    """A pull request reviewed round after round. `since` has the lines changed from each earlier round to this one."""

    def __init__(self):
        self.state, self.number = None, 0

    def review(self, *findings, since=None, **options):
        self.number += 1
        changes = {SHAS[number]: lines for number, lines in (since or {}).items()}
        outcome = evaluate(
            self.state, document(*findings, **options), gate=GATE, pr=PR, head=SHAS[self.number], changes=changes
        )
        # Every round goes through the comment, as in a real pull request.
        self.state = decode_state(encode_state(outcome.state) + "\n## Verdict", GATE, PR)
        assert self.state == outcome.state
        return outcome


def ids(findings):
    return [item["id"] for item in findings]


class VerdictTest(unittest.TestCase):
    def assert_invalid(self, text):
        with self.assertRaises(InvalidDocument) as caught:
            parse_verdict(text)
        self.assertNotIn("sentinel", str(caught.exception))
        self.assertIsNone(caught.exception.__context__)

    def test_valid(self):
        for kind in ("security", "funds-loss", "data-loss"):
            self.assertEqual(document(finding("a", criticalKind=kind))["findings"][0]["criticalKind"], kind)
        self.assertEqual(document(finding("a", file=None, line=None), verdict="pass")["verdict"], "pass")

    def test_invalid_findings(self):
        missing = finding("a")
        del missing["fix"]
        for bad in (
            finding("a", criticalKind="sentinel"),
            finding("a", criticalKind=None),
            finding("a", severity="sentinel"),
            finding("A sentinel"),
            finding("a\n"),
            finding("a", line=0),
            finding("a", line=True),
            finding("a", line="sentinel"),
            finding("a", file="/sentinel"),
            finding("a", title="sentinel\nsecond line"),
            finding("a", scenario="x" * 601),
            finding("a", sentinel=1),
            missing,
        ):
            with self.subTest(bad=bad):
                self.assert_invalid(json.dumps({"verdict": "fail", "summary": "s", "findings": [bad]}))

    def test_invalid_documents(self):
        good = json.dumps({"verdict": "pass", "summary": "s", "findings": []})
        parse_verdict(f"\n{good}\n")
        repeated = {"verdict": "fail", "summary": "s", "findings": [finding("a"), finding("a")]}
        for text in (
            "",
            "sentinel",
            "[]",
            "NaN",
            good + good,
            f"```json\n{good}\n```",
            good.replace('"pass"', '"sentinel"'),
            good.replace('"verdict"', '"verdict": "fail", "verdict"'),
            good.replace('"s"', '"\\ud800"'),
            good.replace('"s"', '""'),
            json.dumps(repeated),
            json.dumps({**repeated, "findings": [finding(f"f{n}") for n in range(21)]}),
            "[" * 90_000,
            " " * 200_000,
        ):
            with self.subTest(text=text[:80]):
                self.assert_invalid(text)

    def test_the_schema_only_uses_what_the_validator_supports(self):
        with self.assertRaises(ValueError):
            policy.validate({}, {"oneOf": []})

        def patterns(value):
            if isinstance(value, dict):
                if isinstance(value.get("pattern"), str):
                    yield value["pattern"]
                for item in value.values():
                    yield from patterns(item)

        for schema in (policy.load_schema(), policy._state_schema()):
            for pattern in patterns(schema):
                self.assertRegex(pattern, re.compile(r"^\^.*\$$"))


class ChangedLinesTest(unittest.TestCase):
    def test_lines_of_a_patch(self):
        patch = "@@ -1,6 +1,6 @@ func\n a\n--- b\n+++ B\n+C\n d\n-e\n f\n g\n\\ No newline at end of file"
        lines = ChangedLines([{"filename": "x", "status": "modified", "patch": patch}])
        self.assertEqual([n for n in range(9) if lines.has_old("x", n)], [2, 4])
        self.assertEqual([n for n in range(9) if lines.has_new("x", n)], [2, 3])
        self.assertEqual([n for n in range(9) if lines.has_gap("x", n)], [4, 5])
        self.assertEqual([lines.move("x", n)[1] for n in range(1, 8)], [1, None, 4, None, 5, 6, 7])
        self.assertFalse(lines.has_new("y", 2))
        self.assertEqual(lines.move("y", 2), ("y", 2))

    def test_hunks_without_context(self):
        patch = "@@ -3,2 +2,0 @@\n-a\n-b\n@@ -8,0 +7 @@\n+c"
        lines = ChangedLines([{"filename": "x", "status": "modified", "patch": patch}])
        self.assertEqual([n for n in range(9) if lines.has_gap("x", n)], [2, 3])
        self.assertEqual([lines.move("x", n)[1] for n in (2, 3, 5, 8, 9)], [2, None, 3, 6, 8])

    def test_renames_copies_and_missing_patches(self):
        patch = "@@ -1 +1 @@\n-a\n+b"
        lines = ChangedLines(
            [
                {"filename": "new", "previous_filename": "old", "status": "renamed", "patch": patch},
                {"filename": "copy", "previous_filename": "source", "status": "copied", "patch": patch},
                {"filename": "moved", "previous_filename": "was", "status": "renamed", "changes": 0},
                {"filename": "large", "status": "modified", "changes": 9000},
            ]
        )
        self.assertTrue(lines.has_old("old", 1) and lines.has_new("new", 1) and lines.has_new("copy", 1))
        self.assertFalse(lines.has_old("source", 1) or lines.has_old("copy", 1) or lines.has_new("large", 1))
        self.assertEqual(lines.move("old", 5), ("new", 5))
        self.assertEqual(lines.move("was", 5), ("moved", 5))
        self.assertEqual(lines.move("large", 5), ("large", None))

    def test_broken_patches(self):
        for patch in ("text", "@@ -1,2 +1,2 @@\n a", "@@ -1 +1 @@\n-a\n-b"):
            with self.subTest(patch=patch), self.assertRaises(ValueError):
                ChangedLines([{"filename": "x", "patch": patch}])


class RoundsTest(unittest.TestCase):
    def test_four_rounds(self):
        pr = Rounds()

        first = pr.review(finding("panic", 10), finding("leak", 20), finding("naming", 30, severity="note"))
        self.assertEqual((ids(first.blocking), ids(first.notes)), (["panic", "leak"], ["naming"]))
        self.assertFalse(first.passed or first.needs_human)

        # The leak is fixed. The note comes back as blocking on the same code, and a new problem counts anywhere.
        second = pr.review(
            finding("panic", 10), finding("naming", 30), finding("race", 40), since={1: touched(20)}
        )
        self.assertEqual((ids(second.blocking), second.reasons), (["panic", "race"], {"naming": policy.SETTLED}))
        self.assertFalse(second.needs_human)
        decisions = {item["id"]: item for item in pr.state["decisions"]}
        self.assertEqual((decisions["naming"]["decision"], decisions["naming"]["sha"]), ("note", SHAS[1]))
        self.assertEqual((decisions["leak"]["decision"], decisions["leak"]["sha"]), ("dropped", SHAS[2]))

        # Only the race is fixed. What is new counts on changed lines only.
        third = pr.review(
            finding("panic", 10),
            finding("leak", 20),
            finding("naming", 30),
            finding("old-code", 50),
            finding("new-code", 41),
            since={1: touched(20, 40, 41), 2: touched(40, 41)},
        )
        self.assertEqual(ids(third.blocking), ["panic", "new-code"])
        self.assertEqual(
            third.reasons,
            {"leak": policy.SETTLED, "naming": policy.SETTLED, "old-code": policy.UNCHANGED},
        )
        self.assertTrue(third.needs_human)

        # Everything open is fixed, and the decisions still hold against every earlier commit.
        fourth = pr.review(
            finding("leak", 20),
            finding("naming", 30),
            finding("old-code", 50),
            since={1: touched(10, 20, 40, 41), 2: touched(10, 40, 41), 3: touched(10, 41)},
        )
        self.assertTrue(fourth.passed)
        self.assertFalse(fourth.needs_human)
        self.assertEqual(set(fourth.reasons.values()), {policy.SETTLED})
        self.assertEqual(
            {item["id"]: item["decision"] for item in pr.state["decisions"]},
            {
                "naming": "note",
                "leak": "dropped",
                "race": "dropped",
                "old-code": "note",
                "panic": "dropped",
                "new-code": "dropped",
            },
        )

    def test_a_fourth_failed_round_still_works(self):
        pr = Rounds()
        for _ in range(4):
            last = pr.review(finding("panic"))
        self.assertEqual((ids(last.blocking), last.needs_human, pr.state["round"]), (["panic"], True, 4))

    def test_a_changed_line_reopens_a_decision(self):
        pr = Rounds()
        pr.review(finding("naming", 30, severity="note"))
        self.assertEqual(ids(pr.review(finding("naming", 30), since={1: touched(30)}).blocking), ["naming"])
        self.assertEqual(pr.state["decisions"], [])

    def test_a_removed_line_reopens_a_decision(self):
        pr = Rounds()
        pr.review(finding("check", 30, severity="note"))
        removed = ChangedLines([{"filename": "app/main.go", "status": "modified", "patch": "@@ -30 +29,0 @@\n-a"}])
        self.assertEqual(ids(pr.review(finding("check", 29), since={1: removed}).blocking), ["check"])

    def test_a_fixed_problem_that_comes_back_blocks(self):
        pr = Rounds()
        pr.review(finding("panic", 10))
        self.assertTrue(pr.review(since={1: touched(10)}).passed)
        self.assertEqual(ids(pr.review(finding("panic", 10), since={2: touched(10)}).blocking), ["panic"])

    def test_a_decision_must_change_since_the_last_round_too(self):
        pr = Rounds()
        pr.review(finding("naming", 30, severity="note"))
        pr.review(since={1: touched(30)})
        third = pr.review(finding("naming", 30), since={1: touched(30), 2: touched(99)})
        self.assertEqual(third.reasons, {"naming": policy.UNCHANGED})

    def test_a_dropped_finding_keeps_its_place_in_the_new_commit(self):
        pr = Rounds()
        pr.review(finding("guard", 10))
        patch = "@@ -1,0 +2,3 @@\n+a\n+b\n+c"
        moved = ChangedLines([{"filename": "app/main.go", "status": "modified", "patch": patch}])
        pr.review(since={1: moved})
        self.assertEqual(pr.state["decisions"][0]["line"], 13)
        self.assertEqual(ids(pr.review(finding("guard", 12), since={2: touched(12)}).blocking), ["guard"])

    def test_critical_findings_are_an_exception_only_when_complete(self):
        for kind in ("security", "funds-loss", "data-loss"):
            pr = Rounds()
            pr.review(finding("known", 30, severity="note"))
            pr.review()
            third = pr.review(
                finding("known", 30, criticalKind=kind),
                finding("new", 50, criticalKind=kind),
                finding("no-fix", 60, criticalKind=kind, fix=" "),
                finding("no-scenario", 70, criticalKind=kind, scenario="N/A"),
                finding("only-a-note", 80, criticalKind=kind, severity="note"),
            )
            self.assertEqual(ids(third.blocking), ["known", "new"])
            self.assertEqual(
                third.reasons,
                {
                    "no-fix": policy.INCOMPLETE,
                    "no-scenario": policy.INCOMPLETE,
                    "only-a-note": policy.JUDGED_NOTE,
                },
            )

    def test_the_verdict_comes_from_the_findings(self):
        self.assertTrue(Rounds().review(finding("a", fix=""), verdict="fail").passed)
        self.assertTrue(Rounds().review(verdict="fail").passed)
        self.assertFalse(Rounds().review(finding("a"), verdict="pass").passed)

    def test_nothing_is_assumed_when_a_commit_cannot_be_compared(self):
        pr = Rounds()
        pr.review(finding("naming", 30, severity="note"), finding("panic", 10))
        pr.review(finding("naming", 30), finding("panic", 10))
        third = pr.review(finding("naming", 30), finding("panic", 10), finding("late", 50))
        self.assertEqual(ids(third.blocking), ["panic"])
        self.assertEqual(third.reasons, {"naming": policy.SETTLED, "late": policy.UNCHANGED})

    def test_a_finding_next_to_removed_lines_is_on_a_change(self):
        pr = Rounds()
        pr.review()
        pr.review()
        removed = ChangedLines([{"filename": "app/main.go", "status": "modified", "patch": "@@ -10,2 +9,0 @@\n-a\n-b"}])
        third = pr.review(finding("near", 10), finding("far", 12), since={2: removed})
        self.assertEqual((ids(third.blocking), ids(third.notes)), (["near"], ["far"]))

    def test_commits_to_compare(self):
        pr = Rounds()
        self.assertEqual(policy.comparison_shas(None), set())
        pr.review(finding("naming", severity="note"))
        pr.review()
        self.assertEqual(policy.comparison_shas(pr.state), {SHAS[1], SHAS[2]})


class StateTest(unittest.TestCase):
    bypass = {
        "gate": GATE,
        "pr": PR,
        "kind": "override",
        "actor": "ana",
        "at": "2026-01-02T03:04:05Z",
        "sha": SHAS[2],
        "reason": "false alarm --> with markup",
    }

    def setUp(self):
        self.rounds = Rounds()
        self.rounds.review(finding("panic"))
        self.block = encode_state(self.rounds.state)

    def test_a_bypass_is_not_a_round(self):
        state = policy.record_bypass(self.rounds.state, **self.bypass)
        self.assertEqual({**state, "audit": []}, self.rounds.state)
        self.assertEqual(decode_state(encode_state(state), GATE, PR)["audit"][0]["reason"], self.bypass["reason"])
        before_any_review = policy.record_bypass(None, **self.bypass)
        self.assertEqual((before_any_review["round"], before_any_review["sha"]), (0, None))
        after = evaluate(before_any_review, document(), gate=GATE, pr=PR, head=SHAS[1], changes={})
        self.assertEqual((after.state["round"], len(after.state["audit"])), (1, 1))
        with self.assertRaises(StateError):
            policy.record_bypass(None, **{**self.bypass, "reason": " "})

    def test_other_comments_are_ignored(self):
        self.assertIsNone(decode_state("A comment", GATE, PR))
        self.assertIsNone(decode_state(f"Quoted:\n{self.block}", GATE, PR))
        self.assertIsNone(decode_state(self.block, "second", PR))
        self.assertEqual(decode_state(f"{self.block}\r\ntext\r\n{self.block}", GATE, PR), self.rounds.state)

    def test_corrupt_history_is_an_error(self):
        for block in (
            "<!-- agent-gate: -->",
            self.block.replace("agent-gate:v1", "agent-gate:v2"),
            self.block[:-20],
            self.block.replace("state=", "state=AAAA"),
            self.block + self.block,
        ):
            with self.subTest(block=block[:60]), self.assertRaises(StateError):
                decode_state(block, GATE, PR)
        with self.assertRaises(StateError):
            decode_state(self.block, GATE, PR + 1)

    def test_inconsistent_states(self):
        state = self.rounds.state
        for change in (
            {"round": 0},
            {"sha": None},
            {"sha": "abc"},
            {"open": state["open"] * 2},
            {"extra": 1},
            {"version": 2},
            {"round": 0, "sha": None},
        ):
            with self.subTest(change=list(change)), self.assertRaises(StateError):
                encode_state({**state, **change})

    def test_a_state_that_does_not_fit_is_an_error(self):
        state = self.rounds.state
        for _ in range(400):
            state = policy.record_bypass(state, **self.bypass)
        with self.assertRaises(StateError):
            encode_state(state)

    def test_the_head_must_be_a_full_commit(self):
        with self.assertRaises(ValueError):
            evaluate(None, document(), gate=GATE, pr=PR, head="abc", changes={})


if __name__ == "__main__":
    unittest.main()
