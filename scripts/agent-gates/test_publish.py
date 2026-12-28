import json
import re
import threading
import unittest
from dataclasses import replace
from http.server import BaseHTTPRequestHandler, HTTPServer
from unittest import mock
from urllib.parse import parse_qs, urlsplit

import policy
import publish
from commands import ADMITTED, IS_AUTHOR, NO_PERMISSION, RESERVED_CONTEXTS, parse_comment
from privacy import REPLACEMENT, PrivacyError
from publish import GitHub, GitHubError, StaleError, TooLongError, bypass, finish, job_summary, prepare, start

REPO, PR, BOT = "acme/service", 7, "gates[bot]"
AUTHOR, WRITER, READER = "alice", "bob", "eve"
OLD, HEAD, NEXT = "a" * 40, "b" * 40, "c" * 40
CONTEXTS = {"example": "gate/example", "second": "gate/second"}
METRICS = {
    "model": "provider/model-1",
    "input_tokens": 1200,
    "output_tokens": 34,
    "cost_microusd": 12_300,
    "duration_ms": 4_500,
}
AT = "2026-01-02T03:04:05Z"
SECRET = "purple walrus quietly counts nine silver lanterns before"


class FakeGitHub:
    """The part of the API that is used, in memory, with pages. It keeps a log of the writes."""

    def __init__(self):
        self.author, self.head, self.labels = AUTHOR, HEAD, []
        self.permissions = {AUTHOR: "admin", WRITER: "write", READER: "read"}
        self.comments, self.issues, self.statuses, self.writes, self.reads = [], [], [], [], []
        self.failures, self.clock = [], 0
        self.writer = BOT

    def fail(self, method, pattern, *, status=502, after=0):
        """Refuse one request that matches, after letting some through."""
        self.failures.append([method, pattern, status, after])

    def add_comment(self, body, login=BOT, kind="Bot"):
        user = {"login": login, "type": kind}
        comment = {"id": 1000 + len(self.comments), "body": body, "user": user, "updated_at": self.now()}
        self.comments.append(comment)
        return comment

    def now(self):
        self.clock += 1
        return f"2026-01-02T04:{self.clock // 60:02}:{self.clock % 60:02}Z"

    def current(self, sha=HEAD):
        """The status of each context of a commit."""
        return {s["context"]: (s["state"], s["description"]) for s in self.statuses if s["sha"] == sha}

    def __call__(self, method, path, body):
        url = urlsplit(path)
        assert url.path.startswith(f"/repos/{REPO}/")
        route = url.path[len(f"/repos/{REPO}") :]
        for failure in self.failures:
            if method == failure[0] and re.fullmatch(failure[1], route):
                if failure[3] == 0:
                    self.failures.remove(failure)
                    return failure[2], {}, None
                failure[3] -= 1
        if method == "GET":
            self.reads.append(route)
            return self.read(route, {key: value[0] for key, value in parse_qs(url.query).items()})
        self.writes.append((method, route))
        return 200, {}, json.loads(json.dumps(self.write(method, route, body)))

    def read(self, route, query):
        if route == f"/pulls/{PR}":
            labels = [{"name": name} for name in self.labels]
            user = {"login": self.author} if self.author else None
            return 200, {}, {"user": user, "head": {"sha": self.head}, "labels": labels}
        match = re.fullmatch(r"/collaborators/(.+)/permission", route)
        if match:
            permission = self.permissions.get(match.group(1))
            return (200, {}, {"permission": permission}) if permission else (404, {}, None)
        match = re.fullmatch(r"/commits/(\w+)/statuses", route)
        if match:
            items = [s for s in reversed(self.statuses) if s["sha"] == match.group(1)]
        elif route == f"/issues/{PR}/comments":
            items = self.comments
        elif route == "/issues":
            assert query["state"] == "all"
            items = [i for i in self.issues if {"name": query["labels"]} in i["labels"]]
        else:
            raise AssertionError(route)
        size, page = int(query["per_page"]), int(query["page"])
        headers = {"link": '<https://example.com>; rel="next"'} if len(items) > size * page else {}
        return 200, headers, json.loads(json.dumps(items[size * (page - 1) : size * page]))

    def write(self, method, route, body):
        if (method, route) == ("POST", f"/issues/{PR}/comments"):
            return self.add_comment(body["body"], self.writer)
        if (method, route) == ("POST", f"/issues/{PR}/labels"):
            self.labels += body["labels"]
            return [{"name": name} for name in self.labels]
        if (method, route) == ("POST", "/issues"):
            issue = {**body, "number": 50 + len(self.issues), "user": {"login": self.writer, "type": "Bot"}}
            issue["labels"] = [{"name": name} for name in body["labels"]]
            self.issues.append(issue)
            return issue
        match = re.fullmatch(r"/issues/comments/(\d+)", route)
        if match and method == "PATCH":
            comment = next(c for c in self.comments if c["id"] == int(match.group(1)))
            comment.update(body, updated_at=self.now())
            return comment
        match = re.fullmatch(r"/issues/(\d+)", route)
        if match and method == "PATCH":
            issue = next(i for i in self.issues if i["number"] == int(match.group(1)))
            issue.update(body)
            return issue
        match = re.fullmatch(r"/statuses/(\w+)", route)
        if match and method == "POST":
            self.statuses.append({**body, "sha": match.group(1), "created_at": self.now()})
            return self.statuses[-1]
        raise AssertionError((method, route))


def finding(key="empty-batch", severity="blocking", **extra):
    return {
        "id": key,
        "severity": severity,
        "file": "app/main.go",
        "line": 10,
        "title": f"Problem {key}",
        "scenario": "An empty batch makes the loop panic.",
        "fix": "Return early when the batch is empty.",
        **extra,
    }


class Case(unittest.TestCase):
    def setUp(self):
        self.server = FakeGitHub()
        self.github = self.client()

    def client(self, **options):
        return GitHub(REPO, BOT, self.server, **options)

    def start(self, gate="example", sha=HEAD, github=None, run="1"):
        return start(github or self.github, gate=gate, contexts=CONTEXTS, pr=PR, sha=sha, run=run)

    def prepare(self, ticket, state, *findings, private=(), summary="Reviewed.", changes=None):
        document = {"verdict": "pass", "summary": summary, "findings": list(findings)}
        document = policy.parse_verdict(json.dumps(document, ensure_ascii=False))
        return prepare(ticket, state, document, changes=changes or {}, metrics=METRICS, private=private)

    def review(self, *findings, gate="example", sha=HEAD, **options):
        ticket, state = self.start(gate, sha)
        return finish(self.github, ticket, self.prepare(ticket, state, *findings, **options).encode())

    def bypass(self, text="/hotfix The network is down", actor=WRITER, sha=HEAD, at=AT, github=None, private=()):
        command = parse_comment(text, CONTEXTS)
        return bypass(
            github or self.github, command, actor=actor, pr=PR, sha=sha, at=at, contexts=CONTEXTS, private=private
        )

    def history(self, gate="example"):
        return publish.find_history(self.github.comments(PR), gate, PR)[1]


class ReviewTest(Case):
    def test_pending_then_result_linked_to_one_comment(self):
        self.review()
        self.assertEqual(len(self.server.comments), 1)
        url = f"https://github.com/{REPO}/pull/{PR}#issuecomment-1000"
        self.assertEqual(
            [(s["sha"], s["context"], s["state"], s["target_url"]) for s in self.server.statuses],
            [(HEAD, "gate/example", "pending", url), (HEAD, "gate/example", "success", url)],
        )
        body = self.server.comments[0]["body"]
        for text in ("Gate `example`: passed", HEAD, "round 1", "provider/model-1", "1200", "34", "$0.0123", "4.5 s"):
            self.assertIn(text, body)
        self.assertNotIn("has moved", body)

    def test_blocking_findings_and_notes(self):
        published = self.review(finding(), finding("naming", "note"))
        self.assertEqual((published.status, published.description), ("failure", "1 blocking finding in round 1"))
        shown, _, notes = self.server.comments[0]["body"].partition("<details>")
        self.assertIn("Problem empty-batch", shown)
        self.assertNotIn("Problem naming", shown)
        self.assertIn("Problem naming", notes)
        self.assertIn(policy.JUDGED_NOTE, notes)

    def test_moved_head_writes_only_on_the_reviewed_commit(self):
        ticket, state = self.start()
        self.server.head = NEXT
        finish(self.github, ticket, self.prepare(ticket, state, finding()).encode())
        self.assertEqual({s["sha"] for s in self.server.statuses}, {HEAD})
        self.assertEqual(len(self.server.comments), 1)
        self.assertIn(f"has moved to `{NEXT}`", self.server.comments[0]["body"])
        self.review(sha=NEXT)
        self.assertEqual(len(self.server.comments), 1)
        self.assertNotIn("has moved", self.server.comments[0]["body"])
        self.assertEqual(self.server.current(HEAD), {"gate/example": ("failure", "1 blocking finding in round 1")})
        self.assertEqual(self.server.current(NEXT), {"gate/example": ("success", "passed in round 2")})

    def test_a_person_is_needed_from_the_third_round(self):
        for number in range(1, 5):
            published = self.review(finding())
            self.assertEqual("needs a human decision" in published.description, number >= 3)
            self.assertEqual("needs a human decision" in self.server.comments[0]["body"], number >= 3)
        self.assertEqual(self.history()["round"], 4)

    def test_gates_have_their_own_comment_and_context(self):
        self.review()
        self.review(finding(), gate="second")
        self.assertEqual(len(self.server.comments), 2)
        states = {context: status[0] for context, status in self.server.current().items()}
        self.assertEqual(states, {"gate/example": "success", "gate/second": "failure"})

    def test_history_is_found_after_the_first_page(self):
        for _ in range(230):
            self.server.add_comment("Hello", "someone", "User")
        self.review()
        self.review()
        self.assertEqual(len(self.server.comments), 231)
        self.assertEqual(self.history()["round"], 2)

    def test_forged_state_is_ignored(self):
        forged = {**policy.new_state("example", PR), "round": 9, "sha": OLD}
        for login, kind in ((AUTHOR, "User"), (BOT, "User"), ("other[bot]", "Bot")):
            self.server.add_comment(policy.encode_state(forged), login, kind)
        self.server.add_comment("<!-- agent-gate:v1 broken", AUTHOR, "User")
        before = json.dumps(self.server.comments)
        self.review()
        self.assertEqual(self.history()["round"], 1)
        self.assertEqual(json.dumps(self.server.comments[:4]), before)

    def test_unusable_trusted_history_fails_closed(self):
        block = policy.encode_state(policy.new_state("example", PR))
        other = policy.encode_state(policy.new_state("example", PR + 1))
        for bodies in (["<!-- agent-gate:v1 gate=example state=AAAA -->"], [block, block], [other]):
            with self.subTest(bodies=len(bodies)):
                self.server = FakeGitHub()
                self.github = self.client()
                for body in bodies:
                    self.server.add_comment(body)
                with self.assertRaises(policy.StateError):
                    self.start()
                self.assertEqual(self.server.current()["gate/example"][0], "error")
                self.assertEqual([c["body"] for c in self.server.comments], bodies)
                writes = len(self.server.writes)
                with self.assertRaises(policy.StateError):
                    self.bypass("/override example It is a false alarm")
                self.assertEqual(len(self.server.writes), writes)

    def test_history_that_breaks_during_the_review(self):
        ticket, state = self.start()
        text = self.prepare(ticket, state).encode()
        self.server.comments[0]["body"] = "<!-- agent-gate:v1 gate=example state=AAAA -->"
        with self.assertRaises(policy.StateError):
            finish(self.github, ticket, text)
        self.assertEqual(self.server.current()["gate/example"][0], "error")

    def test_results_without_a_review_keep_the_history(self):
        self.review(finding())
        body = self.server.comments[0]["body"]
        for kind, status in (
            (publish.NOT_APPLICABLE, ("success", "not applicable")),
            (publish.AGENT_ERROR, ("error", "agent error")),
        ):
            ticket, _ = self.start(sha=NEXT)
            published = finish(self.github, ticket, publish.result_without_review(ticket, kind).encode())
            self.assertEqual((published.status, published.description), status)
            self.assertEqual(self.server.current(NEXT)["gate/example"], status)
            self.assertIn("$0.0000", job_summary(published.result))
        self.assertEqual(self.server.comments[0]["body"], body)

    def test_invalid_results_are_errors(self):
        ticket, state = self.start()
        good = self.prepare(ticket, state, finding())
        data = json.loads(good.encode())
        bad = [None, "", "[]", "{}", "[" * 50_000, " " * (publish.MAX_RESULT_LENGTH + 1)]
        for change in (
            {"gate": "second"},
            {"pr": 8},
            {"sha": NEXT},
            {"run": "2"},
            {"history": "0"},
            {"kind": "sentinel"},
            {"kind": publish.NOT_APPLICABLE},
            {"state": None},
            {"state": {**data["state"], "sha": NEXT}},
            {"state": {**data["state"], "round": 2}},
            {"state": {**data["state"], "audit": [dict(kind="override", actor="x", at=AT, sha=HEAD, reason="x")]}},
            {"notes": [{"finding": finding(), "reason": "sentinel"}]},
            {"metrics": {**METRICS, "model": "a\nb"}},
            {"metrics": {**METRICS, "cost_microusd": -1}},
            {"extra": 1},
        ):
            bad.append(json.dumps({**data, **change}))
        before = self.server.comments[0]["body"]
        for text in bad:
            with self.subTest(text=(text or "")[:200]):
                published = finish(self.github, ticket, text)
                self.assertEqual((published.result.kind, published.status), (publish.INVALID, "error"))
                self.assertEqual(self.server.current()["gate/example"][0], "error")
        self.assertEqual(self.server.comments[0]["body"], before)

    def test_repeated_delivery_changes_nothing_else(self):
        ticket, state = self.start()
        text = self.prepare(ticket, state, finding()).encode()
        finish(self.github, ticket, text)
        body = self.server.comments[0]["body"]
        finish(self.github, ticket, text)
        self.assertEqual(self.server.comments[0]["body"], body)
        self.assertEqual(self.server.current()["gate/example"][0], "failure")

    def test_newer_decisions_are_not_overwritten(self):
        ticket, state = self.start()
        text = self.prepare(ticket, state, finding()).encode()
        self.assertEqual(self.bypass("/override example It is a false alarm"), ADMITTED)
        body, writes = self.server.comments[0]["body"], len(self.server.writes)
        with self.assertRaises(StaleError):
            finish(self.github, ticket, text)
        self.assertEqual((self.server.comments[0]["body"], len(self.server.writes)), (body, writes))

    def test_deleted_comment(self):
        ticket, state = self.start()
        self.server.comments.clear()
        with self.assertRaises(StaleError):
            finish(self.github, ticket, self.prepare(ticket, state).encode())
        self.assertEqual(self.server.current()["gate/example"][0], "pending")

    def test_failed_writes_are_never_a_success_and_can_be_repeated(self):
        for method, route in (("PATCH", r"/issues/comments/\d+"), ("POST", r"/statuses/\w+"), ("GET", r"/pulls/7")):
            with self.subTest(route=route):
                self.server = FakeGitHub()
                self.github = self.client()
                ticket, state = self.start()
                text = self.prepare(ticket, state).encode()
                self.server.fail(method, route)
                with self.assertRaises(GitHubError):
                    finish(self.github, ticket, text)
                self.assertNotEqual(self.server.current()["gate/example"][0], "success")
                finish(self.github, ticket, text)
                self.assertEqual(self.server.current()["gate/example"][0], "success")
                self.assertEqual(self.history()["round"], 1)

    def test_comment_by_another_login_is_an_error(self):
        self.server.writer = "other[bot]"
        with self.assertRaises(GitHubError):
            self.start()
        self.assertEqual(self.server.statuses, [])

    def test_dry_run_writes_nothing(self):
        github = self.client(dry_run=True)
        ticket, state = self.start(github=github)
        for text in (self.prepare(ticket, state, finding()).encode(), None):
            finish(github, ticket, text)
        withheld = self.prepare(ticket, state, summary=SECRET, private=[SECRET])
        self.assertEqual(finish(github, ticket, withheld.encode()).status, "error")
        self.server.add_comment("<!-- agent-gate:v1 broken")
        with self.assertRaises(policy.StateError):
            self.start(github=github)
        with self.assertRaises(GitHubError):
            github.create_comment(PR, "Hello")
        self.assertEqual(self.server.writes, [])


class PrivacyTest(Case):
    def test_leak_keeps_the_history_and_answers_apart(self):
        self.review(finding())
        body = self.server.comments[0]["body"]
        for options in (
            {"summary": SECRET},
            {"summary": "purple walrus quietly counts", "title": "nine silver lanterns before"},
        ):
            title = options.pop("title", "A title")
            published = self.review(finding(title=title), private=[SECRET], **options)
            self.assertEqual((published.result.kind, published.status), (publish.WITHHELD, "error"))
        self.assertEqual([c["body"] for c in self.server.comments], [body, REPLACEMENT])
        self.assertTrue(self.server.statuses[-1]["target_url"].endswith("#issuecomment-1001"))
        self.assertNotIn("walrus", json.dumps([self.server.statuses, published.result.encode()]))
        self.assertEqual(self.history()["round"], 1)

    def test_seven_words_are_published(self):
        published = self.review(summary=SECRET.rsplit(" ", 1)[0], private=[SECRET])
        self.assertEqual(published.status, "success")

    def test_guard_failure_publishes_nothing(self):
        ticket, state = self.start()
        writes = len(self.server.writes)
        with self.assertRaises(PrivacyError):
            self.prepare(ticket, state, private=[None])
        with self.assertRaises(PrivacyError):
            self.bypass(private=[None])
        self.assertEqual(len(self.server.writes), writes)

    def test_leak_in_the_reason_of_a_bypass(self):
        self.review(finding())
        body = self.server.comments[0]["body"]
        self.assertEqual(self.bypass(f"/override example {SECRET}", private=[SECRET]), publish.WITHHELD)
        self.assertEqual(self.bypass(f"/hotfix {SECRET}", private=[SECRET]), publish.WITHHELD)
        self.assertEqual([c["body"] for c in self.server.comments], [body, REPLACEMENT])
        self.assertEqual(self.server.current(), {"gate/example": ("failure", "1 blocking finding in round 1")})
        self.assertEqual((self.server.issues, self.server.labels), ([], []))

    def test_model_text_is_shown_as_it_is(self):
        text = "<!-- agent-gates audit --> @acme/team #12 GH-3 https://example.com www.example.com"
        text += " [a](b) ![c](d) `e` $f$"
        self.review(finding(title="# " + text, scenario=f"a\n\n{policy._BLOCK_PREFIX}\n## b"), summary=text)
        first, _, shown = self.server.comments[0]["body"].partition("\n")
        self.assertEqual(policy.decode_state(first, "example", PR)["round"], 1)
        for raw in ("<!--", "@acme", "#12", "GH-3", "https://", "www.", " [a]", " ![", " `e`", " $f", "\n## b"):
            self.assertNotIn(raw, shown)

    def test_summary_has_no_model_text(self):
        published = self.review(finding(title="sentinel"), summary="sentinel")
        self.assertNotIn("sentinel", job_summary(published.result))
        self.assertIn("provider/model-1", job_summary(published.result))


class SizeTest(Case):
    def test_result_that_does_not_fit(self):
        self.review(finding())
        body = self.server.comments[0]["body"]
        large = [finding(f"f{n}", title="t" * 120, scenario="s" * 600, fix="f" * 600) for n in range(20)]
        notes = [finding(f"f{n}", "note", scenario="\u20ac" * 600, fix="\u20ac" * 600) for n in range(20)]
        for findings in (large, notes):
            published = self.review(*findings, sha=NEXT)
            self.assertEqual((published.result.kind, published.status), (publish.TOO_LONG, "error"))
        self.assertEqual([c["body"] for c in self.server.comments], [body])
        self.assertEqual(self.server.current(NEXT)["gate/example"][0], "error")
        self.assertEqual(self.history()["round"], 1)

    def test_comment_that_grows_past_the_limit_when_it_is_published(self):
        ticket, state = self.start()
        result = self.prepare(ticket, state, finding())
        body = self.server.comments[0]["body"]
        self.server.head = NEXT
        with mock.patch.object(publish, "MAX_BODY_LENGTH", len(publish.render_review(result).encode())):
            published = finish(self.github, ticket, result.encode())
        self.assertEqual(published.result.kind, publish.TOO_LONG)
        self.assertEqual(self.server.comments[0]["body"], body)
        self.assertEqual(self.server.current()["gate/example"][0], "error")

    def test_bypass_that_does_not_fit(self):
        entry = {"kind": "override", "actor": WRITER, "at": AT, "sha": OLD, "reason": "r" * 500}
        state = policy.new_state("tests", PR)
        with self.assertRaises(policy.StateError):
            while policy.encode_state({**state, "audit": [*state["audit"], entry]}):
                state["audit"].append(entry)
        full = self.server.add_comment(publish.render_bypass(state, None))
        body = full["body"]
        with self.assertRaises(policy.StateError):
            self.bypass("/hotfix " + "r" * 500)
        full["body"] += "\n" + "x" * publish.MAX_BODY_LENGTH
        with mock.patch.object(policy, "MAX_STATE_LENGTH", 10**6), self.assertRaises(TooLongError):
            self.bypass("/hotfix " + "r" * 500)
        self.assertTrue(full["body"].startswith(body))
        self.assertEqual(self.server.writes, [])


class BypassTest(Case):
    HOTFIXED = {context: ("success", f"hotfix bypass by @{WRITER}") for context in RESERVED_CONTEXTS.values()}

    def test_override_keeps_the_review_and_applies_to_one_gate(self):
        self.review(finding())
        self.review(finding(), gate="second")
        self.assertEqual(self.bypass("/override example It is a false alarm"), ADMITTED)
        self.assertEqual(self.server.current()["gate/example"], ("success", f"overridden by @{WRITER}"))
        self.assertEqual(self.server.current()["gate/second"][0], "failure")
        body = self.server.comments[0]["body"]
        for text in ("Problem empty-batch", "It is a false alarm", WRITER, AT, HEAD):
            self.assertIn(text, body)
        state = self.history()
        self.assertEqual((state["round"], len(state["open"]), len(state["audit"])), (1, 1, 1))
        self.assertEqual((self.server.issues, self.server.labels), ([], []))
        # The next review keeps the audit.
        self.review(sha=NEXT)
        self.assertIn("It is a false alarm", self.server.comments[0]["body"])
        self.assertEqual(self.server.comments[0]["body"].count("### Bypasses"), 1)

    def test_override_of_a_reserved_gate_that_is_not_registered(self):
        self.assertEqual(self.bypass("/override code The review is stuck"), ADMITTED)
        self.assertEqual(self.server.current(), {"gate/code-review": ("success", f"overridden by @{WRITER}")})

    def test_hotfix(self):
        self.assertEqual(self.bypass(), ADMITTED)
        self.assertEqual(self.server.current(), self.HOTFIXED)
        self.assertEqual(self.server.labels, ["hotfix"])
        (issue,) = self.server.issues
        self.assertEqual(issue["title"], f"Post-merge review of hotfix #{PR}")
        self.assertEqual(
            issue["body"],
            f"- Pull request: https://github.com/{REPO}/pull/{PR}\n- Commit: https://github.com/{REPO}/commit/{HEAD}",
        )
        self.assertEqual(len(self.server.comments), 4)
        for comment in self.server.comments:
            self.assertIn(f"#{issue['number']}", comment["body"])
        first_status = self.server.writes.index(("POST", f"/statuses/{HEAD}"))
        self.assertLess(self.server.writes.index(("POST", "/issues")), first_status)
        self.assertLess(self.server.writes.index(("POST", f"/issues/{PR}/labels")), first_status)

    def test_hotfix_recovers_from_a_failure_at_any_write(self):
        self.bypass()
        for number in range(len(self.server.writes)):
            with self.subTest(write=number):
                self.server = FakeGitHub()
                self.github = self.client()
                self.review(finding())
                self.server.fail("POST", ".*", after=number)
                with self.assertRaises(GitHubError):
                    self.bypass()
                self.assertNotEqual({**self.server.current(), **self.HOTFIXED}, self.server.current())
                self.assertEqual(self.bypass(), ADMITTED)
                self.assertEqual(
                    self.server.current(),
                    {**self.HOTFIXED, "gate/example": ("failure", "1 blocking finding in round 1")},
                )
                self.assertEqual((len(self.server.issues), self.server.labels), (1, ["hotfix"]))
                self.assertEqual(len(self.server.comments), 5)
                for gate in RESERVED_CONTEXTS:
                    self.assertEqual(len(self.history(gate)["audit"]), 1)
                writes = len(self.server.writes)
                self.assertEqual(self.bypass(), ADMITTED)
                self.assertEqual(len(self.server.writes), writes)

    def test_only_a_second_writer(self):
        self.server.permissions[AUTHOR.upper()] = "admin"
        denied = {AUTHOR: IS_AUTHOR, AUTHOR.upper(): IS_AUTHOR, READER: NO_PERMISSION, "stranger": NO_PERMISSION}
        for actor, answer in denied.items():
            for text in ("/hotfix The network is down", "/override example It is a false alarm"):
                self.assertEqual(self.bypass(text, actor=actor), answer)
        self.server.author = None
        self.assertEqual(self.bypass(), IS_AUTHOR)
        self.assertEqual(self.server.writes, [])

    def test_permission_error_is_not_an_answer(self):
        self.server.fail("GET", "/collaborators/.*", status=403)
        with self.assertRaises(GitHubError):
            self.bypass()
        self.assertEqual(self.server.writes, [])

    def test_dry_run(self):
        github = self.client(dry_run=True)
        self.assertEqual(self.bypass(github=github), ADMITTED)
        self.assertEqual(self.bypass(f"/hotfix {SECRET}", github=github, private=[SECRET]), publish.WITHHELD)
        self.assertEqual(self.server.writes, [])

    def test_bypass_is_only_about_its_commit(self):
        self.server.head = NEXT
        self.bypass()
        self.assertEqual({s["sha"] for s in self.server.statuses}, {HEAD})
        self.assertEqual(self.bypass(sha=NEXT, at="2026-01-02T03:05:00Z"), ADMITTED)
        self.assertEqual(self.server.current(NEXT), self.HOTFIXED)
        (issue,) = self.server.issues
        self.assertIn(HEAD, issue["body"])
        self.assertIn(NEXT, issue["body"])
        self.assertEqual(len(self.server.comments), 4)

    def test_repeated_run_does_not_hide_a_newer_review(self):
        self.server.fail("POST", r"/statuses/\w+")
        with self.assertRaises(GitHubError):
            self.bypass("/override example It is a false alarm")
        self.review(finding())
        with self.assertRaises(StaleError):
            self.bypass("/override example It is a false alarm")
        self.assertEqual(self.server.current()["gate/example"][0], "failure")

    def test_follow_up_of_somebody_else_is_ignored(self):
        title, labels = f"Post-merge review of hotfix #{PR}", [{"name": "hotfix"}]
        user = {"login": READER, "type": "User"}
        self.server.issues.append({"number": 9, "title": title, "labels": labels, "body": "", "user": user})
        self.bypass()
        self.assertEqual(len(self.server.issues), 2)

    def test_review_after_a_hotfix_links_the_follow_up(self):
        contexts = {"code": "gate/code-review"}
        self.bypass()
        ticket, state = start(self.github, gate="code", contexts=contexts, pr=PR, sha=HEAD, run="1")
        finish(self.github, ticket, self.prepare(ticket, state, finding()).encode())
        body = next(c["body"] for c in self.server.comments if "gate=code " in c["body"])
        self.assertIn(f"#{self.server.issues[0]['number']}", body)
        self.assertIn("Problem empty-batch", body)


class GitHubTest(Case):
    def test_only_gate_contexts(self):
        for context in ("ci-gate", "gate/", "gate/a b", "xgate/a", "gate/a\n"):
            with self.assertRaises(ValueError):
                self.github.set_status(HEAD, context, "success", "ok", "")
            with self.assertRaises(ValueError):
                publish.known_contexts({"new": context})
        with self.assertRaises(ValueError):
            self.github.set_status("main", "gate/a", "success", "ok", "")
        self.assertEqual(self.server.writes, [])

    def test_contexts_cannot_collide(self):
        for registered in ({"code": "gate/other"}, {"new": "gate/tests"}, {"a": "gate/x", "b": "gate/x"}):
            with self.assertRaises(ValueError):
                publish.known_contexts(registered)
        self.assertEqual(publish.known_contexts({"code": "gate/code-review"}), RESERVED_CONTEXTS)

    def test_ticket_travels_as_data(self):
        ticket, _ = self.start()
        self.assertEqual(publish.Ticket(**json.loads(json.dumps(publish.asdict(ticket)))), ticket)
        self.assertNotEqual(ticket, replace(ticket, run="2"))

    def test_errors_do_not_show_the_answer(self):
        def send(*_):
            return 422, {}, {"message": "sentinel"}

        with self.assertRaises(GitHubError) as caught:
            GitHub(REPO, BOT, send).create_comment(PR, "sentinel")
        self.assertNotIn("sentinel", str(caught.exception))
        self.assertEqual(caught.exception.status, 422)

    def test_http_transport(self):
        seen = []

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                body = self.rfile.read(int(self.headers["Content-Length"]))
                seen.append((self.path, body, self.headers["Authorization"]))
                self.send_response({"/moved": 307, "/missing": 404}.get(self.path, 201))
                self.send_header("Location", "/elsewhere")
                self.end_headers()
                self.wfile.write(b"sentinel" if self.path == "/broken" else b'{"id": 1}')

            def log_message(self, *_):
                pass

        server = HTTPServer(("127.0.0.1", 0), Handler)
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.shutdown)
        send = publish.http_transport("token", f"http://127.0.0.1:{server.server_port}")
        status, headers, answer = send("POST", "/ok", {"a": 1})
        self.assertEqual((status, headers["location"], answer), (201, "/elsewhere", {"id": 1}))
        self.assertEqual(send("POST", "/missing", {})[0], 404)
        # The token does not follow a redirect.
        self.assertEqual(send("POST", "/moved", {})[0], 307)
        with self.assertRaises(GitHubError) as caught:
            send("POST", "/broken", {})
        self.assertNotIn("sentinel", str(caught.exception))
        self.assertIsNone(caught.exception.__context__)
        self.assertEqual([path for path, *_ in seen], ["/ok", "/missing", "/moved", "/broken"])
        self.assertEqual(seen[0][1:], (b'{"a": 1}', "Bearer token"))


if __name__ == "__main__":
    unittest.main()
