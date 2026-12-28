import unittest

import commands
from commands import ADMITTED, IS_AUTHOR, NO_PERMISSION, Command, CommandError, admit, parse_comment, select_gates

REGISTERED = {"example", "second"}


class ParseCommentTest(unittest.TestCase):
    def test_review(self):
        for body, gates in {
            "/review": ("example", "second"),
            "/review  \r\nsecond line": ("example", "second"),
            "/review second": ("second",),
            "/review second\texample  second": ("example", "second"),
        }.items():
            with self.subTest(body=body):
                self.assertEqual(parse_comment(body, REGISTERED), Command("review", gates))

    def test_not_a_command(self):
        for body in ("", "please /review", " /review", "\n/review", "/reviews", "/Review", "> /review", "/hotfixed x"):
            with self.subTest(body=body):
                self.assertIsNone(parse_comment(body, REGISTERED))

    def test_a_new_gate_only_needs_to_be_registered(self):
        with self.assertRaises(CommandError):
            parse_comment("/review third", REGISTERED)
        self.assertEqual(parse_comment("/review third", REGISTERED | {"third"}).gates, ("third",))
        self.assertEqual(parse_comment("/override third why", REGISTERED | {"third"}).gates, ("third",))

    def test_unknown_gates_are_rejected_without_repeating_them(self):
        for body in ("/review example sentinel", "/review code", "/override sentinel reason", "/override"):
            with self.subTest(body=body), self.assertRaises(CommandError) as caught:
                parse_comment(body, REGISTERED)
            self.assertNotIn("sentinel", str(caught.exception))

    def test_override(self):
        self.assertEqual(
            parse_comment("/override example  false   alarm\nmore", REGISTERED),
            Command("override", ("example",), "false alarm"),
        )
        self.assertEqual(parse_comment("/override code\tknown issue", REGISTERED).gates, ("code",))

    def test_hotfix_covers_the_reserved_gates_only(self):
        command = parse_comment("/hotfix chain is halted", REGISTERED)
        self.assertEqual(command, Command("hotfix", ("code", "description", "docs", "tests"), "chain is halted"))
        self.assertEqual(
            {commands.RESERVED_CONTEXTS[gate] for gate in command.gates},
            {"gate/code-review", "gate/pr-description", "gate/docs-context", "gate/tests"},
        )

    def test_blank_reasons_are_rejected(self):
        for reason in ("", "   ", "\t", "\nreason on the next line", "\u200b\u2060", "\u00a0", "...", "x" * 501):
            for command in ("/override example ", "/hotfix "):
                with self.subTest(command=command, reason=reason), self.assertRaises(CommandError):
                    parse_comment(command + reason, REGISTERED)

    def test_select_gates(self):
        self.assertEqual(select_gates([], REGISTERED), ("example", "second"))
        with self.assertRaises(CommandError):
            select_gates([], set())
        with self.assertRaises(TypeError):
            select_gates([], "example")
        with self.assertRaises(ValueError):
            select_gates([], {"bad name"})


class AdmitTest(unittest.TestCase):
    review = Command("review", ("example",))
    bypasses = (Command("override", ("example",), "r"), Command("hotfix", ("code",), "r"))

    def test_only_writers(self):
        for permission in ("write", "maintain", "admin"):
            self.assertEqual(admit(self.review, actor="ana", author="ana", permission=permission), ADMITTED)
        for permission in ("read", "triage", "none", "", None):
            for command in (self.review, *self.bypasses):
                self.assertEqual(admit(command, actor="ana", author="bob", permission=permission), NO_PERMISSION)
        self.assertEqual(admit(self.review, actor="", author="bob", permission="admin"), NO_PERMISSION)

    def test_a_bypass_needs_a_second_person(self):
        for command in self.bypasses:
            self.assertEqual(admit(command, actor="Ana", author="ana", permission="admin"), IS_AUTHOR)
            self.assertEqual(admit(command, actor="ana", author=None, permission="admin"), IS_AUTHOR)
            self.assertEqual(admit(command, actor="bob", author="ana", permission="write"), ADMITTED)


if __name__ == "__main__":
    unittest.main()
