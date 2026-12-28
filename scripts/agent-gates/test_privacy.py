import traceback
import unittest

from privacy import REPLACEMENT, Guarded, PrivacyError, guard

PRIVATE = "Intro. The purple walrus quietly counts nine silver lanterns before midnight arrives. End."
EIGHT = "purple walrus quietly counts nine silver lanterns before"
SEVEN = "purple walrus quietly counts nine silver lanterns"


class GuardTest(unittest.TestCase):
    def assert_leaks(self, body="ok", private=PRIVATE, **parts):
        self.assertEqual(guard(body, [private], **parts), Guarded(REPLACEMENT, True))

    def assert_safe(self, body, private=PRIVATE, **parts):
        self.assertEqual(guard(body, [private], **parts), Guarded(body, False))

    def test_the_replacement_is_the_agreed_sentence(self):
        self.assertEqual(REPLACEMENT, "This finding refers to a private issue; details are on that issue")

    def test_eight_words_leak_and_seven_do_not(self):
        self.assert_leaks(f"See: {EIGHT} noon")
        self.assert_safe(f"See: {SEVEN} after noon")
        self.assert_safe(f"{SEVEN} and before midnight arrives")
        self.assert_leaks(EIGHT, private=EIGHT)
        self.assert_safe(SEVEN, private=SEVEN)

    def test_form_does_not_matter(self):
        for body in (
            EIGHT.upper(),
            EIGHT.replace(" ", ",\n> "),
            EIGHT.replace(" ", "-"),
            EIGHT.replace("walrus", "**wal**rus").replace("nine", "`nine`"),
            EIGHT.replace("walrus", "[walrus](https://example.com/some/page)"),
            EIGHT.replace("walrus", "wal<!-- hidden -->rus"),
            EIGHT.replace("walrus", "<b>wal</b>rus"),
            EIGHT.replace(" ", "<br>"),
            EIGHT.replace("walrus", "wal\u200brus"),
            EIGHT.replace("walrus", "w&#97;lrus"),
            EIGHT.replace("walrus", "w\u00e1lrus"),
            "https://example.com/?q=" + EIGHT.replace(" ", "%20"),
            "\n".join(f"{n}. {word}" for n, word in enumerate(EIGHT.split(), 1)),
            "| " + EIGHT.replace(" ", " | ") + " |",
            f"<!-- {EIGHT} -->",
        ):
            with self.subTest(body=body):
                self.assert_leaks(body)

    def test_form_of_the_private_text_does_not_matter(self):
        self.assert_leaks(EIGHT, private=EIGHT.replace("walrus", "[**walrus**](https://example.com/a)"))

    def test_text_split_between_fields(self):
        first, second = "purple walrus quietly counts", "nine silver lanterns before"
        body = f"Title: {first}\n\nScenario of the finding: {second}"
        self.assert_safe(body)
        self.assert_leaks(body, fields=[first, second])

    def test_hidden_state_and_audit_reason(self):
        self.assert_leaks(hidden={"round": 2, "audit": [{"kind": "override", "reason": EIGHT}]})
        self.assert_safe("ok", hidden={"round": 2, "sha": None, "audit": [{"kind": "override", "reason": SEVEN}]})

    def test_every_private_text_is_compared_separately(self):
        self.assertTrue(guard(EIGHT, ["unrelated", PRIVATE]).redacted)
        self.assertFalse(guard(EIGHT, [SEVEN, "before midnight arrives"]).redacted)
        self.assertFalse(guard(EIGHT, []).redacted)

    def test_it_fails_closed_without_showing_the_text(self):
        for arguments, parts in (
            ((EIGHT, PRIVATE), {}),
            ((EIGHT, None), {}),
            ((EIGHT, [None]), {}),
            ((None, [PRIVATE]), {}),
            ((EIGHT, [PRIVATE]), {"fields": EIGHT}),
            ((EIGHT, [PRIVATE]), {"hidden": {"a": object()}}),
        ):
            with self.subTest(parts=list(parts)):
                try:
                    guard(*arguments, **parts)
                    self.fail("it did not fail")
                except PrivacyError as error:
                    self.assertIsNone(error.__context__)
                    self.assertNotIn("walrus", "".join(traceback.format_exception_only(type(error), error)))


if __name__ == "__main__":
    unittest.main()
