"""Take a command from a comment, or from a manual run, to the agent gates. Each job of the workflow runs one part.

- `admit` checks who gave the command, before anything else happens. Nothing runs for somebody who cannot write.
- `supersede` cancels older runs that ask for the same review.
- `begin` runs once the pull request has no other command in progress. It publishes a bypass, or starts the reviews.
- `prepare` writes the input of one review. It handles the pull request only as data.
- `finish` publishes the result of one review.

Every part reads the command again from the event, which GitHub writes, and not from an earlier job. What this prints
never has text of a comment or of the pull request.
"""

from __future__ import annotations

import argparse
import base64
import json
import os
import re
import subprocess
import sys
import tempfile
from dataclasses import asdict, dataclass
from pathlib import Path
from typing import Any, Iterable, Iterator, Mapping
from urllib.parse import urlencode

import policy
import publish
import runner
from commands import ADMITTED, IS_AUTHOR, REVIEW, Command, CommandError, admit, parse_comment, select_gates
from privacy import PrivacyError

WORKFLOW = ".github/workflows/agent-gates.yml"
COMMENT, MANUAL = "issue_comment", "workflow_dispatch"

ACTIVE = ("in_progress", "pending", "queued", "requested", "waiting")
# GitHub lists at most this many files in a comparison of two commits.
MAX_COMPARED_FILES = 300
MAX_TREE_SIZE = 512 * 1024 * 1024

_PR = re.compile(r"[1-9][0-9]{0,9}")
_SHA = re.compile(r"[0-9a-f]{40}")
_FILE_FIELDS = ("filename", "status", "previous_filename", "changes", "patch")


class DispatchError(Exception):
    """The request cannot go on. The message can be logged."""


# --- Request ----------------------------------------------------------------------------------------------------------


@dataclass(frozen=True)
class Request:
    actor: str
    # A person, and not a bot.
    is_user: bool
    pr: int
    at: str
    dry_run: bool
    # The comment, or the names of the gates of a manual run.
    text: str
    manual: bool

    def command(self, registered: Iterable[str]) -> Command | None:
        if self.manual:
            return Command(REVIEW, select_gates(self.text.split(), registered))
        return parse_comment(self.text, registered)


@dataclass(frozen=True)
class Run:
    repository: str
    id: int
    attempt: int
    branch: str
    # None when the event cannot have a command, such as a comment on an issue.
    request: Request | None

    @classmethod
    def load(cls, env: Mapping[str, str]) -> Run:
        """Read the event, and fail unless this is the workflow of the default branch."""
        event = json.loads(Path(env["GITHUB_EVENT_PATH"]).read_text(encoding="utf-8"))
        repository, branch = env["GITHUB_REPOSITORY"], event["repository"]["default_branch"]
        ref = f"refs/heads/{branch}"
        if env["GITHUB_REF"] != ref or env["GITHUB_WORKFLOW_REF"] != f"{repository}/{WORKFLOW}@{ref}":
            raise DispatchError("the gates only run from the default branch")
        request = _read_request(env["GITHUB_EVENT_NAME"], event)
        return cls(repository, int(env["GITHUB_RUN_ID"]), int(env["GITHUB_RUN_ATTEMPT"]), branch, request)

    def admitted(self, registered: Iterable[str]) -> tuple[Request, Command]:
        """Return the command of a run that was already admitted."""
        command = self.request and self.request.command(registered)
        if not command:
            raise DispatchError("the event has no command")
        return self.request, command


def _read_request(name: str, event: Mapping[str, Any]) -> Request | None:
    if name == MANUAL:
        inputs, sender = event["inputs"], event["sender"]
        pr, dry_run = str(inputs["pr"]).strip(), str(inputs["dry_run"]).lower()
        if not _PR.fullmatch(pr) or dry_run not in ("true", "false"):
            raise DispatchError("the inputs are not valid")
        gates = inputs.get("gates") or ""
        return Request(sender["login"], sender["type"] == "User", int(pr), "", dry_run == "true", gates, True)
    if name != COMMENT:
        raise DispatchError("this event cannot give commands")
    issue, comment = event["issue"], event["comment"]
    if event["action"] != "created" or not issue.get("pull_request") or not comment["user"]:
        return None
    user = comment["user"]
    text = comment["body"] or ""
    return Request(user["login"], user["type"] == "User", issue["number"], comment["created_at"], False, text, False)


def review_name(pr: int, gates: Iterable[str]) -> str:
    """Return the name of the job that shows which review a run was admitted for."""
    return f"Review of #{pr:d}: {', '.join(sorted(gates))}"


def _contexts(gates: Mapping[str, runner.Gate]) -> dict[str, str]:
    return {gate.name: gate.context for gate in gates.values()}


# --- Admission --------------------------------------------------------------------------------------------------------


def check_admission(run: Run, github: publish.GitHub, gates: Mapping[str, runner.Gate]) -> tuple[Command, str] | None:
    """Return the command and the head of the pull request, or None if there is nothing to do.

    The permission is the first thing that is asked to GitHub, and any error stops the run. Somebody who cannot write
    gets no answer, not even that the command is wrong.
    """
    request, problem, command = run.request, None, None
    if request is None:
        return None
    try:
        command = request.command(gates)
    except CommandError as error:
        problem = str(error)
    if command is None and problem is None:
        return None
    if not request.is_user or not _can_write(github, request.actor):
        return None
    if problem:
        raise DispatchError(problem)
    pull = github.pull(request.pr)
    permission = github.permission(request.actor)
    decision = admit(command, actor=request.actor, author=pull.author, permission=permission)
    if decision == IS_AUTHOR:
        raise DispatchError("a bypass needs somebody other than the author of the pull request")
    return (command, pull.head) if decision == ADMITTED else None


def _can_write(github: publish.GitHub, actor: str) -> bool:
    return admit(Command(REVIEW, ()), actor=actor, author=None, permission=github.permission(actor)) == ADMITTED


# --- Other runs -------------------------------------------------------------------------------------------------------


class Api:
    """Read-only calls and the cancellation of runs. publish.GitHub has every other write."""

    def __init__(self, repository: str, send: publish.Transport) -> None:
        self._root = f"/repos/{repository}"
        self._send = send

    def get(self, path: str, **query: Any) -> Any:
        return self._exchange("GET", path, query)[1]

    def pages(self, path: str, key: str | None = None, **query: Any) -> Iterator[dict]:
        page = 1
        while True:
            headers, answer = self._exchange("GET", path, {**query, "per_page": publish.PAGE_SIZE, "page": page})
            yield from answer[key] if key else answer
            if 'rel="next"' not in headers.get("link", ""):
                return
            page += 1

    def cancel(self, run: int) -> None:
        try:
            self._exchange("POST", f"/actions/runs/{run:d}/cancel", {})
        except publish.GitHubError as error:
            # It finished in the meantime.
            if error.status != 409:
                raise

    def _exchange(self, method: str, path: str, query: Mapping[str, Any]) -> tuple[Mapping[str, str], Any]:
        target = self._root + path + (f"?{urlencode(query)}" if query else "")
        status, headers, answer = self._send(method, target, None)
        if not 200 <= status < 300:
            raise publish.GitHubError(f"GitHub answered {status:d} to {method} {path}", status)
        return headers, answer


def _same_reviews(api: Api, run: Run, name: str, **query: str) -> Iterator[dict]:
    """Return the other runs of the workflow that were admitted for the same review.

    The job with the name only exists in a run after its admission, and only the workflow of the default branch counts.
    """
    path = f"/actions/workflows/{WORKFLOW.rpartition('/')[2]}/runs"
    for other in api.pages(path, "workflow_runs", branch=run.branch, **query):
        source = other["path"], other["head_branch"]
        trusted = source == (WORKFLOW, run.branch) and other["event"] in (COMMENT, MANUAL)
        if not trusted or other["id"] == run.id or other["conclusion"] not in (None, "success"):
            continue
        if any(job["name"] == name for job in api.pages(f"/actions/runs/{other['id']:d}/jobs", "jobs")):
            yield other


def supersede(api: Api, run: Run, gates: Mapping[str, runner.Gate]) -> list[int]:
    """Cancel the older runs that ask for the same review, and return them."""
    request, command = run.admitted(gates)
    if command.kind != REVIEW or request.dry_run:
        raise DispatchError("only a review that is published replaces another one")
    name = review_name(request.pr, command.gates)
    # Collected first: a run can go from one status to another, and must be cancelled once.
    found = {other["id"] for status in ACTIVE for other in _same_reviews(api, run, name, status=status)}
    older = {other for other in found if other < run.id}
    for other in sorted(older):
        api.cancel(other)
    return sorted(older)


def is_superseded(api: Api, run: Run, name: str) -> bool:
    """Whether a newer run does the same review, or did it."""
    since = api.get(f"/actions/runs/{run.id:d}")["created_at"]
    return any(other["id"] > run.id for other in _same_reviews(api, run, name, created=f">={since}"))


# --- Start and end ----------------------------------------------------------------------------------------------------


@dataclass(frozen=True)
class Begun:
    # The entries of runner.matrix for the reviews that started.
    matrix: list[dict[str, str]]
    # The ticket and the state of each one, by gate.
    reviews: dict[str, dict]
    failed: tuple[str, ...] = ()


def begin(github: publish.GitHub, api: Api, run: Run, gates: Mapping[str, runner.Gate], sha: str) -> Begun:
    """Publish a bypass, or start the reviews. `github` must be a dry run if the request is one."""
    request, command = run.admitted(gates)
    # Time has passed in the queue.
    if not request.is_user or not _can_write(github, request.actor):
        raise DispatchError("the command is no longer allowed")
    contexts = _contexts(gates)
    if command.kind != REVIEW:
        # The gates have no private input yet, so there is no private text to compare a reason with.
        decision = publish.bypass(
            github, command, actor=request.actor, pr=request.pr, sha=sha, at=request.at, contexts=contexts, private=()
        )
        if decision != ADMITTED:
            raise DispatchError(f"the bypass was refused: {decision}")
        return Begun([], {})
    if not request.dry_run and is_superseded(api, run, review_name(request.pr, command.gates)):
        return Begun([], {})
    reviews, failed = {}, []
    for gate in command.gates:
        try:
            ticket, state = publish.start(
                github, gate=gate, contexts=contexts, pr=request.pr, sha=sha, run=str(run.id)
            )
            reviews[gate] = {"ticket": asdict(ticket), "state": state}
        except (publish.PublishError, policy.StateError) as error:
            print(f"::error::{gate}: {error}")
            failed.append(gate)
    matrix = runner.matrix(gates, reviews) if reviews else []
    return Begun(matrix, reviews, tuple(failed))


def finish(
    github: publish.GitHub, run: Run, gates: Mapping[str, runner.Gate], *, gate: str, sha: str, history: str, text: str
) -> publish.Published:
    """Publish the result of one gate. Only `history` and `text` come from other jobs, and both are checked."""
    ticket = _ticket(run, gates, gate, sha, history)
    return publish.finish(github, ticket, text or None)


def _ticket(run: Run, gates: Mapping[str, runner.Gate], gate: str, sha: str, history: str) -> publish.Ticket:
    request, command = run.admitted(gates)
    if command.kind != REVIEW or gate not in command.gates:
        raise DispatchError("the command does not ask for this gate")
    return publish.Ticket(gate, gates[gate].context, request.pr, sha, str(run.id), history)


# --- Input of a review ------------------------------------------------------------------------------------------------


def prepare(
    api: Api, run: Run, gates: Mapping[str, runner.Gate], *, gate: str, sha: str, review: Mapping[str, Any],
    directory: Path, url: str, token: str
) -> None:
    """Write the input directory that runner.py describes."""
    state = review["state"]
    ticket = _ticket(run, gates, gate, sha, publish.digest(state))
    if asdict(ticket) != review["ticket"]:
        raise DispatchError("the review was started for something else")
    pull = api.get(f"/pulls/{ticket.pr:d}")
    base = pull["base"]["sha"]
    comparison = api.get(f"/compare/{base}...{sha}")
    files = comparison["files"]
    if len(files) >= MAX_COMPARED_FILES:
        files = _all_files(api, ticket)
    changes = {}
    for old in sorted(policy.comparison_shas(state)):
        since = _changes_since(api, old, sha)
        if since is not None:
            changes[old] = since

    data = directory / "data"
    data.mkdir(parents=True)
    about = {
        "number": ticket.pr,
        "title": pull["title"],
        "description": pull["body"] or "",
        "base": {"branch": pull["base"]["ref"], "sha": base},
        "head": {"branch": pull["head"]["ref"], "sha": sha},
        "commits": [{"sha": item["sha"], "message": item["commit"]["message"]} for item in comparison["commits"]],
    }
    _write_json(data / "pull-request.json", about)
    export_commit(url, sha, data / "files", token)
    _write_json(
        directory / "review.json",
        {"ticket": asdict(ticket), "state": state, "files": _shorten(files), "changes": changes},
    )


def _all_files(api: Api, ticket: publish.Ticket) -> list[dict]:
    """Read a list that is always about the current head, so it is only good if the head did not move."""
    files = list(api.pages(f"/pulls/{ticket.pr:d}/files"))
    pull = api.get(f"/pulls/{ticket.pr:d}")
    if pull["head"]["sha"] != ticket.sha or pull["changed_files"] != len(files):
        raise DispatchError("the list of changed files is not complete")
    return files


def _changes_since(api: Api, old: str, sha: str) -> list[dict] | None:
    """Return what changed since a commit, or None if it cannot be known, such as after a force push."""
    try:
        comparison = api.get(f"/compare/{old}...{sha}")
    except publish.GitHubError as error:
        if error.status == 404:
            return None
        raise
    # In any other case GitHub compares with the common ancestor, which is not the old commit.
    if comparison["status"] not in ("ahead", "identical") or len(comparison["files"]) >= MAX_COMPARED_FILES:
        return None
    return _shorten(comparison["files"])


def _shorten(files: Iterable[Mapping[str, Any]]) -> list[dict]:
    return [{name: entry[name] for name in _FILE_FIELDS if name in entry} for entry in files]


def _write_json(path: Path, value: Any) -> None:
    path.write_text(json.dumps(value, ensure_ascii=False, indent=1), encoding="utf-8")


def export_commit(url: str, sha: str, target: Path, token: str = "") -> None:
    """Write the regular files of a commit. Links and submodules are left out.

    There is no checkout and no archive: their hooks, filters and attributes could run something or hide a file.
    """
    with tempfile.TemporaryDirectory(prefix="agent-gate-git-") as name:
        environment = {
            "PATH": "/usr/bin:/bin",
            "HOME": name,
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": "/dev/null",
            "GIT_TERMINAL_PROMPT": "0",
        }
        if token:
            credentials = base64.b64encode(f"x-access-token:{token}".encode()).decode()
            environment.update(
                GIT_CONFIG_COUNT="1",
                GIT_CONFIG_KEY_0=f"http.{url}.extraHeader",
                GIT_CONFIG_VALUE_0=f"Authorization: Basic {credentials}",
            )
        git = ["git", "-C", name]
        options: dict[str, Any] = {"env": environment, "stderr": subprocess.DEVNULL}
        try:
            subprocess.run([*git, "init", "--quiet", "--bare"], check=True, stdout=subprocess.DEVNULL, **options)
            fetch = [*git, "fetch", "--quiet", "--no-tags", "--depth=1", url, sha]
            subprocess.run(fetch, check=True, stdout=subprocess.DEVNULL, **options)
            listing = subprocess.run([*git, "ls-tree", "-r", "-z", sha], check=True, stdout=subprocess.PIPE, **options)
        except subprocess.CalledProcessError:
            listing = None
        if listing is None:
            raise DispatchError("the commit cannot be fetched")
        target.mkdir()
        with subprocess.Popen(
            [*git, "cat-file", "--batch"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, **options
        ) as objects:
            left = MAX_TREE_SIZE
            for entry in listing.stdout.split(b"\0")[:-1]:
                details, _, path = entry.partition(b"\t")
                mode, _, oid = details.split(b" ")
                if mode not in (b"100644", b"100755"):
                    continue
                destination = _destination(target, os.fsdecode(path))
                objects.stdin.write(oid + b"\n")
                objects.stdin.flush()
                header = objects.stdout.readline().split()
                if len(header) != 3 or header[1] != b"blob":
                    raise DispatchError("a file of the commit is missing")
                size = int(header[2])
                left -= size
                if left < 0:
                    raise DispatchError("the files of the commit are too large")
                content = objects.stdout.read(size)
                objects.stdout.read(1)
                destination.parent.mkdir(parents=True, exist_ok=True)
                with open(destination, "xb") as file:
                    file.write(content)


def _destination(target: Path, path: str) -> Path:
    if any(part in ("", ".", "..") or part.casefold() == ".git" for part in path.split("/")):
        raise DispatchError("a file of the commit has a path that is not valid")
    return target / path


# --- Command line -----------------------------------------------------------------------------------------------------


def _output(**values: str) -> None:
    with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as output:
        output.writelines(f"{name}={value}\n" for name, value in values.items())


def _json(value: Any) -> str:
    return json.dumps(value, separators=(",", ":"))


def _credentials(env: Mapping[str, str]) -> str:
    """Return whether the App is configured. Half a configuration must not fall back to the token of the workflow."""
    has_id, has_key = bool(env["APP_ID"]), env["HAS_APP_PRIVATE_KEY"] == "true"
    if has_id != has_key:
        raise DispatchError("the App of the gates needs both its ID and its private key")
    return "true" if has_id else "false"


def _run_part(part: str, env: Mapping[str, str]) -> int:
    if part == "credentials":
        _output(app=_credentials(env))
        return 0
    run, gates = Run.load(env), runner.load_gates()
    token = env["GITHUB_TOKEN"]
    api_url = env.get("GITHUB_API_URL", "https://api.github.com")
    send = publish.http_transport(token, api_url)
    api = Api(run.repository, send)

    if part == "admit":
        # Another attempt would take the current head, which is not the one that the person saw.
        if run.attempt != 1:
            raise DispatchError("give the command again instead of running all the jobs again")
        admission = check_admission(run, publish.GitHub(run.repository, "none", send, dry_run=True), gates)
        if admission is None:
            print("There is nothing to do.")
            return 0
        command, sha = admission
        request = run.request
        replaces = command.kind == REVIEW and not request.dry_run
        review = review_name(request.pr, command.gates) if replaces else ""
        _output(admitted="true", pr=str(request.pr), sha=sha, review=review)
        return 0
    if part == "supersede":
        print(f"Cancelled runs: {supersede(api, run, gates) or 'none'}")
        return 0

    sha = env["HEAD_SHA"]
    if not _SHA.fullmatch(sha):
        raise DispatchError("the commit is not valid")
    if part == "prepare":
        prepare(
            api,
            run,
            gates,
            gate=env["GATE"],
            sha=sha,
            review=json.loads(env["REVIEW"]),
            directory=Path(env["INPUT_DIRECTORY"]),
            url=f"{env.get('GITHUB_SERVER_URL', 'https://github.com')}/{run.repository}",
            token=token,
        )
        return 0

    dry_run = run.admitted(gates)[0].dry_run
    github = publish.GitHub(
        run.repository, f"{env['BOT']}[bot]", publish.http_transport(env["POST_TOKEN"], api_url), dry_run=dry_run
    )
    if part == "begin":
        begun = begin(github, api, run, gates, sha)
        _output(matrix=_json(begun.matrix), reviews=_json(begun.reviews))
        print(f"Reviews started: {', '.join(begun.reviews) or 'none'}")
        return 1 if begun.failed else 0
    published = finish(
        github, run, gates, gate=env["GATE"], sha=sha, history=env["HISTORY"], text=env["RESULT"]
    )
    with open(env["GITHUB_STEP_SUMMARY"], "a", encoding="utf-8") as summary:
        note = "Dry run: nothing was published.\n\n" if dry_run else ""
        summary.write(note + publish.job_summary(published.result))
    print(f"{published.result.gate}: {published.status}, {published.description}")
    # A review that fails has its own status. The job only fails if there was no review.
    return 1 if published.status == "error" else 0


def main(arguments: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Run one part of the agent gates workflow.")
    parser.add_argument("part", choices=("credentials", "admit", "supersede", "begin", "prepare", "finish"))
    options = parser.parse_args(arguments)
    try:
        return _run_part(options.part, os.environ)
    except (DispatchError, CommandError, publish.PublishError, policy.StateError, PrivacyError) as error:
        problem = str(error)
    except Exception as error:
        # The message and the traceback could show text of the event.
        problem = f"unexpected {type(error).__name__}"
    print(f"::error::{problem}")
    return 1


if __name__ == "__main__":
    sys.exit(main())
