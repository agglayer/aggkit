import contextlib
import io
import json
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock
from urllib.parse import parse_qs, urlsplit

import dispatch
import policy
import publish
import runner
import test_publish
from test_publish import AT, AUTHOR, BOT, HEAD, METRICS, NEXT, OLD, PR, READER, REPO, WRITER, finding

BASE = "d" * 40
WORKFLOWS = Path(__file__).resolve().parents[2] / ".github" / "workflows"
CALLER, CALLED = WORKFLOWS / "agent-gates.yml", WORKFLOWS / "agent-gates-run.yml"


class FakeGitHub(test_publish.FakeGitHub):
    """Adds the runs of the workflow and the comparisons. `requests` has every call, in order."""

    def __init__(self):
        super().__init__()
        self.runs, self.jobs, self.cancelled, self.requests = [], {}, [], []
        self.comparisons, self.files = {}, []

    def add_run(self, number, *jobs, status="in_progress", conclusion=None, **extra):
        run = {
            "id": number,
            "path": dispatch.WORKFLOW,
            "head_branch": "develop",
            "event": "issue_comment",
            "status": status,
            "conclusion": conclusion,
            "created_at": f"2026-01-02T03:04:{number:02}Z",
            **extra,
        }
        self.runs.append(run)
        self.jobs[number] = [{"name": name} for name in jobs]

    def __call__(self, method, path, body):
        url = urlsplit(path)
        route = url.path[len(f"/repos/{REPO}") :]
        query = {key: value[0] for key, value in parse_qs(url.query).items()}
        self.requests.append((method, route))
        if not any(method == f[0] and re.fullmatch(f[1], route) for f in self.failures):
            answer = self.actions(method, route, query)
            if answer is not None:
                return 200, {}, json.loads(json.dumps(answer))
        return super().__call__(method, path, body)

    def actions(self, method, route, query):
        if route == "/actions/workflows/agent-gates.yml/runs":
            since = query.get("created", ">=")[2:]
            found = [r for r in self.runs if query.get("status", r["status"]) == r["status"]]
            return {"workflow_runs": [r for r in found if r["created_at"] >= since]}
        match = re.fullmatch(r"/actions/runs/(\d+)(/jobs|/cancel)?", route)
        if match:
            number = int(match.group(1))
            if match.group(2) == "/jobs":
                return {"jobs": self.jobs[number]}
            if match.group(2) == "/cancel":
                assert method == "POST"
                self.cancelled.append(number)
                return {}
            return next(r for r in self.runs if r["id"] == number)
        if route == f"/pulls/{PR}":
            return {
                "user": {"login": self.author},
                "head": {"sha": self.head, "ref": "topic"},
                "base": {"sha": BASE, "ref": "develop"},
                "labels": [{"name": name} for name in self.labels],
                "title": "A title",
                "body": None,
                "changed_files": len(self.files),
            }
        if route == f"/pulls/{PR}/files":
            return self.files
        match = re.fullmatch(r"/compare/(\w+)\.\.\.(\w+)", route)
        if match:
            return self.comparisons.get(match.groups())
        return None


def changed(name="app/main.go", **extra):
    return {"filename": name, "status": "modified", "changes": 2, "patch": "@@ -1 +1 @@\n-a\n+b", **extra}


def comparison(*files, status="ahead"):
    commits = [{"sha": HEAD, "commit": {"message": "A commit"}}]
    return {"status": status, "files": list(files), "commits": commits}


class Case(unittest.TestCase):
    def setUp(self):
        self.server = FakeGitHub()
        self.github = publish.GitHub(REPO, BOT, self.server)
        self.api = dispatch.Api(REPO, self.server)
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.gates = self.register("example", "second")

    def register(self, *names):
        """Read a registry whose gates only have a prompt and an entry."""
        directory = Path(tempfile.mkdtemp(dir=self.root))
        (directory / "prompts").mkdir()
        slots = iter(slot for slot in runner.SLOTS if slot not in runner.RESERVED_CONTEXTS)
        entries = []
        for name in names:
            variable = name.upper().replace("-", "_")
            (directory / "prompts" / f"{name}.md").write_text("Review.")
            entries.append(
                {
                    "name": name,
                    "context": f"gate/{name}",
                    "prompt": f"prompts/{name}.md",
                    "applies": {"include": ["*"], "exclude": []},
                    "modelVariable": f"AGENT_GATE_MODEL_{variable}",
                    "slot": next(slots),
                }
            )
        (directory / "gates.yml").write_text(json.dumps({"gates": entries}))
        return runner.load_gates(directory)

    def env(self, name, event, **extra):
        path = Path(tempfile.mkdtemp(dir=self.root)) / "event.json"
        path.write_text(json.dumps({"repository": {"default_branch": "develop"}, **event}))
        return {
            "GITHUB_EVENT_PATH": str(path),
            "GITHUB_EVENT_NAME": name,
            "GITHUB_REPOSITORY": REPO,
            "GITHUB_REF": "refs/heads/develop",
            "GITHUB_WORKFLOW_REF": f"{REPO}/{dispatch.WORKFLOW}@refs/heads/develop",
            "GITHUB_RUN_ID": "10",
            "GITHUB_RUN_ATTEMPT": "1",
            "GITHUB_TOKEN": "synthetic-token",
            **extra,
        }

    def comment(self, body="/review", actor=WRITER, kind="User", on_pr=True, action="created", run="10", **extra):
        issue = {"number": PR, **({"pull_request": {"url": "x"}} if on_pr else {})}
        user = {"login": actor, "type": kind}
        comment = {"body": body, "user": user, "created_at": AT, "author_association": "OWNER"}
        event = {"action": action, "issue": issue, "comment": comment}
        return self.env("issue_comment", event, GITHUB_RUN_ID=run, **extra)

    def manual(self, gates="", dry_run="true", actor=WRITER, kind="User", pr=str(PR), **extra):
        inputs = {"pr": pr, "gates": gates, "dry_run": dry_run}
        event = {"inputs": inputs, "sender": {"login": actor, "type": kind}}
        return self.env("workflow_dispatch", event, **extra)

    def admit(self, env):
        return dispatch.check_admission(dispatch.Run.load(env), self.github, self.gates)

    def begin(self, env, github=None, sha=HEAD):
        run = dispatch.Run.load(env)
        self.server.runs = [r for r in self.server.runs if r["id"] != run.id]
        self.server.add_run(run.id)
        return dispatch.begin(github or self.github, self.api, run, self.gates, sha)

    def answer(self, begun, gate, *findings):
        ticket = publish.Ticket(**begun.reviews[gate]["ticket"])
        document = {"verdict": "pass", "summary": "Reviewed.", "findings": list(findings)}
        state = begun.reviews[gate]["state"]
        return publish.prepare(ticket, state, document, changes={}, metrics=METRICS, private=()).encode()

    def finish(self, env, begun, gate, text, github=None, sha=HEAD):
        history = begun.reviews[gate]["ticket"]["history"]
        run = dispatch.Run.load(env)
        return dispatch.finish(github or self.github, run, self.gates, gate=gate, sha=sha, history=history, text=text)

    def main(self, part, env):
        """Run a part as the workflow does. Return the exit code, its outputs and what it printed."""
        output = self.root / "output"
        output.write_text("")
        log = io.StringIO()
        with contextlib.ExitStack() as stack:
            stack.enter_context(mock.patch.dict(os.environ, {**env, "GITHUB_OUTPUT": str(output)}))
            stack.enter_context(mock.patch.object(publish, "http_transport", lambda *_: self.server))
            stack.enter_context(mock.patch.object(runner, "load_gates", lambda: self.gates))
            stack.enter_context(contextlib.redirect_stdout(log))
            code = dispatch.main([part])
        return code, dict(line.split("=", 1) for line in output.read_text().splitlines()), log.getvalue()


class AdmissionTest(Case):
    PERMISSION = ("GET", f"/collaborators/{READER}/permission")

    def test_only_a_writer_is_admitted(self):
        for permission in ("write", "maintain", "admin"):
            self.server.permissions[WRITER] = permission
            code, outputs, _ = self.main("admit", self.comment())
            self.assertEqual(code, 0)
            review = f"Review of #{PR}: example, second"
            self.assertEqual(outputs, {"admitted": "true", "pr": str(PR), "sha": HEAD, "review": review})
        self.assertEqual(self.server.writes, [])

    def test_anybody_else_gets_silence_after_one_question(self):
        # The comment says that the association is OWNER, which must not matter.
        for permission in ("read", "triage", "none", None):
            for body in ("/review", "/review nothing", "/override example", "/hotfix The network is down"):
                self.server.permissions[READER], self.server.requests = permission, []
                code, outputs, log = self.main("admit", self.comment(body, READER))
                self.assertEqual((code, outputs, log), (0, {}, "There is nothing to do.\n"))
                self.assertEqual(self.server.requests, [self.PERMISSION])

    def test_error_of_the_permission_check_stops_the_run(self):
        for env in (self.comment, self.manual):
            for status in (401, 403, 500):
                self.server.requests = []
                self.server.fail("GET", "/collaborators/.*", status=status)
                code, outputs, _ = self.main("admit", env(actor=WRITER))
                self.assertEqual((code, outputs), (1, {}))
                self.assertEqual(self.server.requests, [("GET", f"/collaborators/{WRITER}/permission")])

    def test_unexpected_permission_answer_stops_the_run(self):
        with mock.patch.object(publish.GitHub, "permission", side_effect=KeyError("permission")):
            self.assertEqual(self.main("admit", self.comment())[:2], (1, {}))

    def test_bot_is_never_admitted(self):
        self.server.permissions["helper[bot]"] = "admin"
        for env in (self.comment(actor="helper[bot]", kind="Bot"), self.manual(actor="helper[bot]", kind="Bot")):
            self.assertEqual(self.main("admit", env)[:2], (0, {}))
        self.assertEqual(self.server.requests, [])

    def test_manual_run_needs_the_same_permission(self):
        self.assertEqual(self.main("admit", self.manual(actor=READER))[:2], (0, {}))
        self.assertEqual(self.server.requests, [self.PERMISSION])
        outputs = self.main("admit", self.manual("second"))[1]
        self.assertEqual((outputs["admitted"], outputs["review"]), ("true", ""))
        outputs = self.main("admit", self.manual("second", dry_run="false"))[1]
        self.assertEqual(outputs["review"], f"Review of #{PR}: second")

    def test_manual_run_of_another_branch_is_refused(self):
        ref = "refs/heads/topic"
        for extra in (
            {"GITHUB_REF": ref},
            {"GITHUB_WORKFLOW_REF": f"{REPO}/{dispatch.WORKFLOW}@{ref}"},
            {"GITHUB_WORKFLOW_REF": f"{REPO}/.github/workflows/other.yml@refs/heads/develop"},
        ):
            code, outputs, log = self.main("admit", self.manual(**extra))
            self.assertEqual((code, outputs), (1, {}))
            self.assertIn("default branch", log)
        self.assertEqual(self.server.requests, [])

    def test_invalid_inputs_are_refused(self):
        for env in (self.manual(pr="7; ls"), self.manual(pr="0"), self.manual(dry_run=""), self.manual("nothing")):
            self.assertEqual(self.main("admit", env)[:2], (1, {}))

    def test_what_is_not_a_command_on_a_pull_request_is_ignored(self):
        for env in (
            self.comment(on_pr=False),
            self.comment(action="edited"),
            self.comment("Please\n/review"),
            self.comment("/reviewer"),
        ):
            self.assertEqual(self.main("admit", env)[:2], (0, {}))
        self.assertEqual(self.server.requests, [])

    def test_writer_is_told_that_the_command_is_wrong(self):
        for body in ("/review nothing", "/override example", "/hotfix  "):
            code, outputs, log = self.main("admit", self.comment(body))
            self.assertEqual((code, outputs), (1, {}))
            self.assertIn("::error::", log)

    def test_author_cannot_bypass(self):
        code, outputs, log = self.main("admit", self.comment("/hotfix The network is down", AUTHOR))
        self.assertEqual((code, outputs), (1, {}))
        self.assertIn("somebody other than the author", log)
        self.assertEqual(self.main("admit", self.comment(actor=AUTHOR))[1]["admitted"], "true")

    def test_second_attempt_does_not_take_a_new_head(self):
        self.assertEqual(self.main("admit", self.comment(GITHUB_RUN_ATTEMPT="2"))[:2], (1, {}))

    def test_text_of_the_comment_is_not_printed(self):
        log = self.main("admit", self.comment("/review synthetic-sentinel"))[2]
        with mock.patch.object(publish.GitHub, "pull", side_effect=RuntimeError("synthetic-sentinel")):
            log += self.main("admit", self.comment())[2]
        self.assertNotIn("sentinel", log)


class OtherRunsTest(Case):
    NAME = f"Review of #{PR}: example, second"

    def supersede(self, env):
        return dispatch.supersede(self.api, dispatch.Run.load(env), self.gates)

    def test_only_older_runs_of_the_same_review_are_cancelled(self):
        self.server.add_run(1, "admit", self.NAME)
        self.server.add_run(2, self.NAME, status="pending")
        self.server.add_run(3, f"Review of #{PR}: example")
        self.server.add_run(4, f"Review of #{PR + 1}: example, second")
        self.server.add_run(5, "admit", "supersede", "run / begin")
        self.server.add_run(6, self.NAME, status="completed", conclusion="success")
        self.server.add_run(7, self.NAME, head_branch="topic")
        self.server.add_run(8, self.NAME, path=".github/workflows/other.yml")
        self.server.add_run(9, self.NAME, event="push")
        self.server.add_run(10, self.NAME)
        self.server.add_run(11, self.NAME)
        self.assertEqual(self.supersede(self.comment("/review second example second")), [1, 2])
        self.assertEqual(self.server.cancelled, [1, 2])

    def test_run_that_just_finished_is_not_an_error(self):
        self.server.add_run(1, self.NAME)
        self.server.fail("POST", "/actions/runs/1/cancel", status=409)
        self.supersede(self.comment())
        self.server.fail("POST", "/actions/runs/1/cancel", status=403)
        with self.assertRaises(publish.GitHubError):
            self.supersede(self.comment())

    def test_bypass_and_dry_run_cancel_nothing(self):
        self.server.add_run(1, self.NAME)
        for env in (self.comment("/hotfix The network is down"), self.comment("/override example x"), self.manual()):
            self.assertEqual(self.main("admit", env)[1]["review"], "")
            with self.assertRaises(dispatch.DispatchError):
                self.supersede(env)
        self.assertEqual(self.server.cancelled, [])

    def test_queued_review_is_skipped_if_a_newer_one_does_it(self):
        for status, conclusion, skipped in (
            ("in_progress", None, True),
            ("completed", "success", True),
            ("completed", "failure", False),
            ("completed", "cancelled", False),
        ):
            self.server.runs = []
            self.server.add_run(11, self.NAME, status=status, conclusion=conclusion)
            self.assertEqual(self.begin(self.comment()).matrix == [], skipped)

    def test_other_reviews_do_not_skip_a_queued_one(self):
        self.server.add_run(9, self.NAME)
        self.server.add_run(11, f"Review of #{PR}: second")
        self.assertEqual(len(self.begin(self.comment()).matrix), 2)

    def test_newer_run_does_not_skip_a_bypass(self):
        self.server.add_run(11, self.NAME)
        self.begin(self.comment("/override example It is a false alarm"))
        self.assertEqual(self.server.current()["gate/example"][0], "success")


class ReviewTest(Case):
    def test_two_slots_keep_their_results(self):
        env = self.comment()
        begun = self.begin(env)
        self.assertEqual({status[0] for status in self.server.current().values()}, {"pending"})
        slots = {entry["gate"]: entry["slot"] for entry in begun.matrix}
        self.assertEqual(len(set(slots.values())), 2)
        outputs = {
            slots["example"]: self.answer(begun, "example"),
            slots["second"]: self.answer(begun, "second", finding()),
        }
        for gate, slot in slots.items():
            self.finish(env, begun, gate, outputs[slot])
        states = {context: status[0] for context, status in self.server.current().items()}
        self.assertEqual(states, {"gate/example": "success", "gate/second": "failure"})

    def test_result_of_another_slot_is_refused(self):
        env = self.comment()
        begun = self.begin(env)
        self.assertEqual(self.finish(env, begun, "second", self.answer(begun, "example")).status, "error")

    def test_failed_sibling_ends_in_an_error(self):
        env = self.comment()
        begun = self.begin(env)
        self.finish(env, begun, "example", self.answer(begun, "example"))
        self.finish(env, begun, "second", "")
        states = {context: status[0] for context, status in self.server.current().items()}
        self.assertEqual(states, {"gate/example": "success", "gate/second": "error"})

    def test_gate_that_cannot_start_does_not_stop_the_others(self):
        self.server.add_comment("<!-- agent-gate:v1 gate=second broken -->")
        with contextlib.redirect_stdout(io.StringIO()):
            begun = self.begin(self.comment())
        self.assertEqual(([entry["gate"] for entry in begun.matrix], begun.failed), (["example"], ("second",)))

    def test_dry_run_never_writes(self):
        env = self.manual()
        github = publish.GitHub(REPO, BOT, self.server, dry_run=True)
        begun = self.begin(env, github)
        published = self.finish(env, begun, "second", self.answer(begun, "second", finding()), github)
        self.assertEqual(published.status, "failure")
        self.assertEqual((self.server.writes, self.server.cancelled), ([], []))

    def test_dry_run_of_the_command_line_never_writes(self):
        env = {**self.manual(), "POST_TOKEN": "x", "BOT": "gates", "HEAD_SHA": HEAD}
        self.server.add_run(10)
        code, outputs, _ = self.main("begin", env)
        self.assertEqual((code, len(json.loads(outputs["matrix"]))), (0, 2))
        review = json.loads(outputs["reviews"])["example"]
        begun = dispatch.Begun([], {"example": review})
        summary = self.root / "summary"
        env.update(
            GATE="example", HISTORY=review["ticket"]["history"], RESULT=self.answer(begun, "example"),
            GITHUB_STEP_SUMMARY=str(summary),
        )
        self.assertEqual(self.main("finish", env)[0], 0)
        self.assertIn("Dry run", summary.read_text())
        self.assertIn(METRICS["model"], summary.read_text())
        self.assertEqual(self.server.writes, [])

    def test_missing_result_fails_the_job(self):
        env = {**self.comment(), "POST_TOKEN": "x", "BOT": "gates", "HEAD_SHA": HEAD}
        self.server.add_run(10)
        review = json.loads(self.main("begin", env)[1]["reviews"])["example"]
        env.update(GATE="example", HISTORY=review["ticket"]["history"], RESULT="")
        env.update(GITHUB_STEP_SUMMARY=str(self.root / "summary"))
        self.assertEqual(self.main("finish", env)[0], 1)
        self.assertEqual(self.server.current()["gate/example"][0], "error")

    def test_only_the_admitted_commit_is_written(self):
        self.server.head = NEXT
        env = self.comment()
        begun = self.begin(env)
        self.finish(env, begun, "example", self.answer(begun, "example"))
        self.assertEqual({status["sha"] for status in self.server.statuses}, {HEAD})

    def test_permission_lost_in_the_queue_stops_the_command(self):
        self.server.permissions[WRITER] = "read"
        for env in (self.comment(), self.comment("/hotfix The network is down")):
            with self.assertRaises(dispatch.DispatchError):
                self.begin(env)
        self.assertEqual(self.server.writes, [])

    def test_bypass_publishes_and_starts_no_review(self):
        begun = self.begin(self.comment("/hotfix The network is down"))
        self.assertEqual(begun.matrix, [])
        self.assertEqual(len(self.server.current()), 4)
        with self.assertRaises(dispatch.DispatchError):
            self.begin(self.comment("/hotfix The network is down", AUTHOR))

    def test_gate_that_was_not_asked_for_is_refused(self):
        begun = self.begin(self.comment())
        with self.assertRaises(dispatch.DispatchError):
            self.finish(self.comment("/review example"), begun, "second", self.answer(begun, "second"))

    def test_app_needs_its_two_parts(self):
        for app_id, has_key, expected in (
            ("", "false", (0, {"app": "false"})),
            ("1", "true", (0, {"app": "true"})),
            ("1", "false", (1, {})),
            ("", "true", (1, {})),
        ):
            env = {"APP_ID": app_id, "HAS_APP_PRIVATE_KEY": has_key}
            self.assertEqual(self.main("credentials", env)[:2], expected)


class NewGateTest(Case):
    def test_gate_with_only_a_prompt_and_an_entry_is_reviewed(self):
        self.gates = self.register("example", "brand-new")
        env = self.comment("/review brand-new")
        self.assertEqual(self.main("admit", env)[1]["review"], f"Review of #{PR}: brand-new")
        begun = self.begin(env)
        self.assertEqual([entry["prompt"] for entry in begun.matrix], ["prompts/brand-new.md"])
        self.assertIn(begun.matrix[0]["slot"], output_slots())
        self.finish(env, begun, "brand-new", self.answer(begun, "brand-new"))
        self.assertEqual(self.server.current(), {"gate/brand-new": ("success", "passed in round 1")})
        self.assertEqual(len(self.begin(self.comment()).matrix), 2)

    def test_nothing_names_a_registered_gate(self):
        # The name of a slot can be the one of a gate, but it is only a place for a result.
        text = re.sub(r"(?m)^      \w+: \$\{\{ matrix\.slot == .*$", "", CALLER.read_text() + CALLED.read_text())
        text += Path(dispatch.__file__).read_text()
        for gate in runner.load_gates().values():
            for value in (gate.context, gate.prompt, gate.model_variable):
                self.assertNotIn(value, text)
            # A name such as `code` is also a common word, so only what picks a gate counts.
            name = re.escape(gate.name)
            picks = rf"""(?:[=!]=\s*|\bgates\[)["']{name}["']|--gate[ =]["']?{name}(?![\w-])"""
            self.assertIsNone(re.search(picks, text))
        # The example has a name that nothing else needs.
        self.assertIsNone(re.search(r"\bexample\b", text))


class PrepareTest(Case):
    def setUp(self):
        super().setUp()
        self.server.comparisons[BASE, HEAD] = comparison(changed())
        self.source = self.root / "source"
        self.source.mkdir()
        self.git("init", "--quiet")
        self.write("app/main.go", "package app\n")

    def git(self, *arguments, **options):
        command = ["git", "-c", "user.name=x", "-c", "user.email=x@example.com", "-C", str(self.source), *arguments]
        return subprocess.run(command, check=True, stdout=subprocess.PIPE, **options).stdout.decode().strip()

    def write(self, path, text):
        (self.source / path).parent.mkdir(parents=True, exist_ok=True)
        (self.source / path).write_text(text)

    def commit(self):
        self.git("add", "--all")
        self.git("commit", "--quiet", "--message", "x")
        return self.git("rev-parse", "HEAD")

    def export(self, sha):
        target = Path(tempfile.mkdtemp(dir=self.root)) / "files"
        dispatch.export_commit(str(self.source), sha, target)
        return {str(path.relative_to(target)): path for path in target.rglob("*") if not path.is_dir()}

    def prepare(self, begun, sha=HEAD, env=None):
        directory = Path(tempfile.mkdtemp(dir=self.root)) / "input"
        with mock.patch.object(dispatch, "export_commit", lambda url, sha, target, token: target.mkdir()):
            dispatch.prepare(
                self.api, dispatch.Run.load(env or self.comment()), self.gates, gate="example", sha=sha,
                review=begun.reviews["example"], directory=directory, url="", token="",
            )
        return runner.load_input(directory, "example")

    def second_round(self, *files, status="ahead", first=OLD):
        begun = self.begin(self.comment(), sha=first)
        self.finish(self.comment(), begun, "example", self.answer(begun, "example"), sha=first)
        self.server.comparisons[first, HEAD] = comparison(*files, status=status)
        return self.begin(self.comment())

    def test_input_is_what_the_runner_reads(self):
        review = self.prepare(self.begin(self.comment()))
        self.assertEqual((review.ticket.sha, review.files, review.changes), (HEAD, [changed()], {}))
        about = json.loads((review.directory / "data" / "pull-request.json").read_text())
        self.assertEqual((about["title"], about["description"]), ("A title", ""))
        self.assertEqual(about["commits"][0]["message"], "A commit")

    def test_changes_since_the_previous_round(self):
        review = self.prepare(self.second_round(changed("new.go")))
        self.assertEqual([entry["filename"] for entry in review.changes[OLD]], ["new.go"])

    def test_commit_that_cannot_be_compared_is_left_out(self):
        self.assertEqual(self.prepare(self.second_round(changed(), status="diverged")).changes, {})
        many = [changed(str(number)) for number in range(300)]
        self.assertEqual(self.prepare(self.second_round(*many)).changes, {})
        begun = self.second_round()
        self.server.fail("GET", rf"/compare/{OLD}\.\.\.{HEAD}", status=404)
        self.assertEqual(self.prepare(begun).changes, {})
        self.server.fail("GET", rf"/compare/{OLD}\.\.\.{HEAD}", status=500)
        with self.assertRaises(publish.GitHubError):
            self.prepare(begun)

    def test_long_list_of_files_is_complete_or_refused(self):
        self.server.files = [changed(str(number)) for number in range(320)]
        self.server.comparisons[BASE, HEAD] = comparison(*self.server.files[:300])
        begun = self.begin(self.comment())
        self.assertEqual(len(self.prepare(begun).files), 320)
        self.server.head = NEXT
        with self.assertRaises(dispatch.DispatchError):
            self.prepare(begun)

    def test_ticket_of_something_else_is_refused(self):
        begun = self.begin(self.comment())
        for options in ({"sha": NEXT}, {"env": self.comment(run="11")}):
            with self.assertRaises(dispatch.DispatchError):
                self.prepare(begun, **options)

    def test_files_are_exported_as_they_are(self):
        self.write("hidden.txt", "$Format:%H$\n")
        self.write(".gitattributes", "hidden.txt export-ignore export-subst\n*.go filter=x\n")
        (self.source / "link").symlink_to("/etc/passwd")
        (self.source / "directory").symlink_to("..")
        self.write("run.sh", "exit 1\n")
        (self.source / "run.sh").chmod(0o755)
        self.git("update-index", "--add", "--cacheinfo", f"160000,{OLD},module")
        files = self.export(self.commit())
        self.assertEqual(set(files), {"app/main.go", "hidden.txt", ".gitattributes", "run.sh"})
        self.assertEqual(files["hidden.txt"].read_text(), "$Format:%H$\n")
        self.assertFalse(any(path.is_symlink() or os.access(path, os.X_OK) for path in files.values()))

    def test_path_that_leaves_the_directory_is_refused(self):
        for path in ("../x", "a/../../x", "/x", "a//x", ".git/config", "a/.GIT/hooks/x", "."):
            with self.assertRaises(dispatch.DispatchError):
                dispatch._destination(self.root, path)

    def test_unknown_commit_and_large_tree_are_refused(self):
        sha = self.commit()
        with self.assertRaises(dispatch.DispatchError):
            self.export(OLD)
        with mock.patch.object(dispatch, "MAX_TREE_SIZE", 3), self.assertRaises(dispatch.DispatchError):
            self.export(sha)


def jobs_of(path):
    """Split the jobs of a workflow by their indentation, which is enough for these two files."""
    text = path.read_text().split("\njobs:\n", 1)[1]
    parts = re.split(r"(?m)^  ([\w-]+):\n", text)
    return dict(zip(parts[1::2], parts[2::2]))


def output_slots():
    output = r"(?m)^      (\w+): \$\{\{ matrix\.slot == '\1' && steps\.gate\.outputs\.result"
    return re.findall(output, CALLED.read_text())


class WorkflowTest(unittest.TestCase):
    def permissions(self, job):
        block = re.search(r"(?m)^    permissions:\n((?:      .+\n)+)", job).group(1)
        return dict(line.strip().split(": ") for line in block.splitlines())

    def needs(self, job):
        match = re.search(r"(?m)^    needs: \[?([^\]\n]+)", job)
        return set(match.group(1).split(", ")) if match else set()

    def test_every_other_job_needs_the_admission(self):
        jobs = jobs_of(CALLER)
        self.assertEqual(set(jobs), {"admit", "supersede", "run"})
        self.assertEqual(self.needs(jobs["admit"]), set())
        for name in set(jobs) - {"admit"}:
            self.assertIn("admit", self.needs(jobs[name]))
            condition = re.search(r"(?m)^    if: ((?:.|\n      )+)", jobs[name]).group(1)
            self.assertIn("needs.admit.outputs.admitted == 'true'", condition)
            self.assertNotIn("always()", condition)
        self.assertNotIn("||", re.search(r"(?m)^    if: (.+)$", jobs["supersede"]).group(1))
        self.assertIn("needs.admit.result == 'success' &&", jobs["run"])

    def test_admission_can_only_read_and_takes_no_lock(self):
        text = CALLER.read_text()
        admit = jobs_of(CALLER)["admit"]
        self.assertEqual(self.permissions(admit), {"contents": "read", "pull-requests": "read"})
        self.assertNotIn("concurrency", admit)
        self.assertNotIn("secrets.", admit)
        self.assertNotIn("concurrency", text.split("\njobs:\n")[0])
        self.assertIn("\npermissions: {}\n", text)

    def test_the_other_workflow_can_only_be_called(self):
        events = CALLED.read_text().split("\non:\n")[1].split("\npermissions:")[0]
        self.assertEqual(re.findall(r"(?m)^  (\w+):", events), ["workflow_call"])
        jobs = jobs_of(CALLED)
        self.assertEqual({name: self.needs(job) for name, job in jobs.items()},
                         {"begin": set(), "review": {"begin"}, "finish": {"begin", "review"}})

    def test_lock_waits_and_cancels_nothing(self):
        run = jobs_of(CALLER)["run"]
        for line in ("group: agent-gates-${{ needs.admit.outputs.pr }}", "queue: max", "cancel-in-progress: false"):
            self.assertIn(f"      {line}\n", run)

    def test_job_of_the_model_can_only_read(self):
        review = jobs_of(CALLED)["review"]
        self.assertEqual(self.permissions(review), {"contents": "read"})
        # The only secret it may use is the key of the model, in the step that runs it.
        self.assertEqual(review.count("secrets."), 1)
        self.assertIn("secrets.ANTHROPIC_API_KEY", review)
        self.assertIn("fail-fast: false", review)

    def test_the_model_key_only_reaches_the_review_job_and_step(self):
        caller, called = CALLER.read_text(), CALLED.read_text()
        # The caller passes the secret by name, never with inherit.
        self.assertIn(
            "    secrets:\n"
            "      AGENT_GATES_APP_PRIVATE_KEY: ${{ secrets.AGENT_GATES_APP_PRIVATE_KEY }}\n"
            "      ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}\n",
            caller,
        )
        self.assertNotIn("secrets: inherit", caller + called)
        self.assertEqual(caller.count("ANTHROPIC_API_KEY"), 2)
        for name, job in jobs_of(CALLER).items():
            self.assertEqual(job.count("ANTHROPIC_API_KEY"), 2 if name == "run" else 0, name)
        # The called workflow declares the secret as optional.
        self.assertIn(
            "      ANTHROPIC_API_KEY:\n"
            "        description: Key of the Anthropic API. Sent only to a review whose model starts with anthropic/\n"
            "        required: false\n",
            called,
        )
        self.assertEqual(called.count("ANTHROPIC_API_KEY"), 2)
        jobs = jobs_of(CALLED)
        for name in ("begin", "finish"):
            self.assertNotIn("ANTHROPIC_API_KEY", jobs[name])
        review = jobs["review"]
        self.assertEqual(review.count("ANTHROPIC_API_KEY"), 1)
        self.assertEqual(review.count("secrets.ANTHROPIC_API_KEY"), 1)
        self.assertEqual(review.count("api-key:"), 1)
        self.assertIn("          api-key:", review[review.index("      - name: Review\n") :])

    def test_the_model_key_only_goes_to_an_anthropic_model(self):
        review = jobs_of(CALLED)["review"]
        match = re.search(r"(?m)^          api-key: (.+)$", review)
        self.assertIsNotNone(match)
        self.assertEqual(
            match.group(1),
            "${{ startsWith(vars[matrix.modelVariable] || vars.AGENT_GATE_MODEL, 'anthropic/')"
            " && secrets.ANTHROPIC_API_KEY || '' }}",
        )
        # Actions string comparisons ignore case, so the runner's lower-case-only provider pattern is what stops an
        # upper-case provider from matching the condition and reaching the model with the key.
        self.assertEqual(runner._MODEL.fullmatch("anthropic/claude-sonnet-4").group(1), "anthropic")
        for model in ("ANTHROPIC/claude", "Anthropic/claude", "anthropic"):
            self.assertIsNone(runner._MODEL.fullmatch(model), model)
        self.assertFalse("openai/gpt-4".lower().startswith("anthropic/"))

    def test_only_one_job_can_cancel(self):
        for path in (CALLER, CALLED):
            for name, job in jobs_of(path).items():
                self.assertEqual(self.permissions(job).get("actions") == "write", name == "supersede")

    def test_every_slot_has_an_output(self):
        self.assertEqual(sorted(output_slots()), sorted(runner.SLOTS))

    def test_only_the_default_branch_is_checked_out(self):
        for path in (CALLER, CALLED):
            text = path.read_text()
            self.assertEqual(text.count("actions/checkout@"), text.count("ref: ${{ github.sha }}"))
            self.assertEqual(text.count("actions/checkout@"), text.count("persist-credentials: false"))
            for line in re.findall(r"(?m)^ +uses: (?!\./)(.+)$", text):
                self.assertRegex(line, r"@[0-9a-f]{40}  # v")
            for script in re.findall(r"(?m)^        run: (.+)$", text):
                self.assertNotIn("${{", script)


if __name__ == "__main__":
    unittest.main()
