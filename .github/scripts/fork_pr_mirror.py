#!/usr/bin/env python3
"""Mirror a reviewed fork pull request to a branch of the main repository so CI runs with secrets.

Only git is required. With an authenticated gh the mirror pull request is created
automatically; without it the script prints a link that opens the prefilled form.
"""
from __future__ import annotations

import argparse
import datetime
import http.client
import json
import os
import re
import shutil
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Callable
from typing import Any

JSON = dict[str, Any]

BRANCH_PREFIX = "fork-pr/"
# Local refs outside refs/heads, so fetched fork commits never show up as branches.
REVIEW_REFS = "refs/fork-pr-review"
CI_PATH_PREFIX = ".github/"
FULL_SHA = re.compile(r"[0-9a-f]{40}")
# Part of the message GitHub rejects a push with when the token may not change workflow files.
WORKFLOW_PUSH_REJECTION = "to create or update workflow"
CI_CHANGES_EXIT_CODE = 3


class MirrorError(Exception):
    pass


class CIChangesError(MirrorError):
    """The mirror was refused because of CI definitions; main exits with CI_CHANGES_EXIT_CODE."""


def run_gh(args: list[str]) -> str:
    result = subprocess.run(["gh", *args], capture_output=True, text=True)
    if result.returncode != 0:
        raise MirrorError(f"gh {' '.join(args[:2])}: {result.stderr.strip()}")
    return result.stdout.strip()


def gh_available() -> bool:
    if not shutil.which("gh"):
        return False
    return subprocess.run(["gh", "auth", "status"], capture_output=True).returncode == 0


def gh_api(path: str) -> Any:
    return json.loads(run_gh(["api", path]))


def http_api(path: str) -> Any:
    request = urllib.request.Request(
        f"https://api.github.com/{path}",
        headers={"Accept": "application/vnd.github+json", "User-Agent": "fork-pr-mirror"},
    )
    token = os.environ.get("GH_TOKEN") or os.environ.get("GITHUB_TOKEN")
    if token:
        request.add_header("Authorization", f"Bearer {token}")
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            return json.load(response)
    # A timeout or a cut connection while reading the body is not a URLError.
    except (OSError, http.client.HTTPException, ValueError) as error:
        raise MirrorError(f"query GitHub {path}: {error}") from error


def printable(path: str) -> str:
    """Escape control characters, so a file name of the fork cannot fake lines of the output."""
    return "".join(char if char.isprintable() else char.encode("unicode_escape").decode() for char in path)


def ago(delta: datetime.timedelta) -> str:
    """Round down to whole units: a push must never look older than it is."""
    minutes = int(delta.total_seconds() // 60)
    for unit, size in (("day", 24 * 60), ("hour", 60), ("minute", 1)):
        if minutes >= size:
            count = minutes // size
            return f"{count} {unit}{'' if count == 1 else 's'} ago"
    return "less than a minute ago"


def mirror_branch(number: int) -> str:
    return f"{BRANCH_PREFIX}{number}"


def mirror_body(number: int) -> str:
    return (
        f"CI mirror of #{number}.\n\n"
        "This pull request exists only to run CI with repository secrets for a pull request "
        f"from a fork. Do not review or merge it. All discussion stays in #{number}."
    )


class Mirror:
    """Operations on one repository; `api` and `gh` are injected so tests can replace them."""

    def __init__(self, repo: str, remote: str, api: Callable[[str], Any], gh: Callable[[list[str]], str] | None = None,
                 cwd: str | os.PathLike[str] | None = None, out: Callable[[str], object] = print) -> None:
        self.repo = repo
        self.remote = remote
        self.api = api
        self.gh = gh
        self.cwd = cwd
        self.out = out

    def git(self, *args: str, check: bool = True) -> str:
        # File names of a fork are arbitrary bytes, so undecodable ones are escaped instead of failing.
        result = subprocess.run(["git", *args], cwd=self.cwd, capture_output=True, text=True,
                                errors="backslashreplace")
        if check and result.returncode != 0:
            raise MirrorError(f"git {' '.join(args)}: {result.stderr.strip()}")
        return result.stdout.strip()

    def pull_request(self, number: int) -> JSON:
        pr = self.api(f"repos/{self.repo}/pulls/{number}")
        head_repo = (pr["head"].get("repo") or {}).get("full_name")
        if head_repo == pr["base"]["repo"]["full_name"]:
            raise MirrorError(f"PR #{number} is not from a fork, CI already runs for it")
        return pr

    def remote_branch_sha(self, number: int) -> str:
        line = self.git("ls-remote", self.remote, f"refs/heads/{mirror_branch(number)}")
        return line.split()[0] if line else ""

    def fetch_refs(self, number: int, base: str, mirrored_sha: str) -> str:
        """Fetch the PR head, its base branch and the current mirror branch into local review refs."""
        refs = f"{REVIEW_REFS}/{number}"
        refspecs = [
            f"+refs/pull/{number}/head:{refs}/head",
            f"+refs/heads/{base}:{refs}/base",
        ]
        if mirrored_sha:
            refspecs.append(f"+refs/heads/{mirror_branch(number)}:{refs}/mirror")
        self.git("fetch", "--no-tags", "--quiet", self.remote, *refspecs)
        return self.git("rev-parse", f"{refs}/head")

    def changed_files(self, number: int, head: str) -> tuple[str, list[str]]:
        """Return the merge base of the fetched PR head with its base branch and the files the PR changes."""
        merge_base = self.git("merge-base", f"{REVIEW_REFS}/{number}/base", head)
        # By default git quotes unusual names and reports a moved file only under its new path,
        # and both would hide a change of CI definitions.
        listing = self.git("diff", "--no-renames", "--name-only", "-z", merge_base, head)
        return merge_base, [path for path in listing.split("\0") if path]

    def show(self, number: int) -> None:
        pr = self.pull_request(number)
        base = pr["base"]["ref"]
        mirrored = self.remote_branch_sha(number)
        head = self.fetch_refs(number, base, mirrored)
        merge_base, files = self.changed_files(number, head)

        self.out(f"PR #{number} ({pr['state']}), base {base}")
        self.out(f"head:       {head}")
        self.out(f"merge base: {merge_base}")
        if not mirrored:
            self.out(f"mirror:     {mirror_branch(number)} is not pushed yet")
        elif mirrored == head:
            self.out(f"mirror:     {mirror_branch(number)} is up to date")
        else:
            self.out(f"mirror:     {mirror_branch(number)} at {mirrored}")
        self.out("")
        self.out(f"Changed files ({len(files)}), '!' marks CI definitions:")
        for path in files:
            self.out(f"{'!' if path.startswith(CI_PATH_PREFIX) else ' '} {printable(path)}")
        self.out("")
        self.out(f"Full diff:  git diff {merge_base} {head}")
        if mirrored and mirrored != head:
            is_ancestor = subprocess.run(
                ["git", "merge-base", "--is-ancestor", mirrored, head], cwd=self.cwd, capture_output=True,
            ).returncode == 0
            if is_ancestor:
                self.out(f"New since the mirrored commit: git diff {mirrored} {head}")
            else:
                self.out("The mirrored commit is not an ancestor of the head (rebase or force push): "
                         "review the full diff again.")

    def head_pushed_at(self, pr: JSON) -> datetime.datetime | None:
        """Return when the fork got the head commit of the PR, or None when GitHub does not tell.

        The dates inside a commit are written by its author, so the time comes from the push log of the fork.
        """
        head = pr["head"]
        ref = f"refs/heads/{head['ref']}"
        try:
            # By ID: the owner can rename the fork and give its name to another repository.
            # The newest entry comes first.
            fork = int(head["repo"]["id"])
            last = self.api(f"repositories/{fork}/activity?ref={urllib.parse.quote(ref, safe='')}&per_page=1")[0]
            if last["ref"] != ref or last["after"] != head["sha"]:
                return None
            pushed = datetime.datetime.fromisoformat(last["timestamp"].replace("Z", "+00:00"))
        # The time is an extra: whatever goes wrong with it, the head commit is still reported.
        except (MirrorError, AttributeError, LookupError, TypeError, ValueError):
            return None
        return pushed if pushed.tzinfo else None

    def head(self, number: int, now: datetime.datetime | None = None) -> None:
        """Print the head commit of the PR and, on a second line, when it was pushed if GitHub tells."""
        pr = self.open_pull_request(number)
        self.out(pr["head"]["sha"])
        pushed = self.head_pushed_at(pr)
        if pushed:
            now = now or datetime.datetime.now(datetime.timezone.utc)
            self.out(f"pushed {ago(now - pushed)} ({pushed.astimezone(datetime.timezone.utc):%Y-%m-%d %H:%M:%S} UTC)")

    def open_pull_request(self, number: int) -> JSON:
        pr = self.pull_request(number)
        if pr["state"] != "open":
            raise MirrorError(f"PR #{number} is {pr['state']}")
        return pr

    def mirror(self, number: int, reviewed: str, dry_run: bool = False, allow_ci_changes: bool = False) -> None:
        pr = self.open_pull_request(number)
        base = pr["base"]["ref"]
        branch = mirror_branch(number)
        mirrored = self.remote_branch_sha(number)
        head = self.fetch_refs(number, base, mirrored)

        # Compared as text on purpose: a ref name or an abbreviation could resolve to a commit nobody reviewed.
        reviewed = reviewed.lower()
        if not FULL_SHA.fullmatch(reviewed):
            raise MirrorError(f"--sha takes the full 40-character commit SHA that show printed, got {reviewed}")
        if reviewed != head:
            raise MirrorError(
                f"PR #{number} head is {head}, not the reviewed {reviewed}: "
                "review the new commits and run again"
            )

        if not allow_ci_changes:
            _, files = self.changed_files(number, head)
            ci_files = [path for path in files if path.startswith(CI_PATH_PREFIX)]
            if ci_files:
                raise CIChangesError(f"PR #{number} changes CI definitions, review them and "
                                     f"run again with --allow-ci-changes: {', '.join(map(printable, ci_files))}")

        if mirrored == head:
            self.out(f"{branch} is already at {head}")
        elif dry_run:
            self.out(f"Would push {head} to {branch}")
        else:
            try:
                # The lease pins the value read above, so a concurrent push by another maintainer is not overwritten.
                self.git("push", "--quiet", f"--force-with-lease=refs/heads/{branch}:{mirrored}",
                         self.remote, f"{head}:refs/heads/{branch}")
            except MirrorError as error:
                # GitHub has its own rule for what changes a workflow and can refuse a PR that passed the check above.
                if WORKFLOW_PUSH_REJECTION in str(error):
                    raise CIChangesError(str(error)) from error
                raise
            self.out(f"Pushed {head} to {branch}")

        owner = self.repo.split("/")[0]
        head_filter = urllib.parse.quote(f"{owner}:{branch}", safe="")
        existing = self.api(f"repos/{self.repo}/pulls?state=open&head={head_filter}")
        if existing:
            self.out(f"Mirror PR: {existing[0]['html_url']}")
            return

        title = f"CI mirror of #{number}"
        body = mirror_body(number)
        labels = [label["name"] for label in pr.get("labels", [])]
        if dry_run:
            self.out(f"Would open a draft mirror PR into {base} with labels: {', '.join(labels) or 'none'}")
            return
        if self.gh:
            command = ["pr", "create", "--repo", self.repo, "--draft", "--base", base,
                       "--head", branch, "--title", title, "--body", body]
            for label in labels:
                command.extend(["--label", label])
            self.out(f"Mirror PR: {self.gh(command)}")
            return

        query = dict(quick_pull="1", title=title, body=body)
        if labels:
            query["labels"] = ",".join(labels)
        link = (f"https://github.com/{self.repo}/compare/{base}...{branch}?"
                + urllib.parse.urlencode(query, quote_via=urllib.parse.quote))
        self.out("Open this link and choose 'Create draft pull request' in the button menu:")
        self.out(link)

    def cleanup(self, numbers: list[int], force: bool = False, dry_run: bool = False) -> None:
        pattern = re.compile(rf"refs/heads/{re.escape(BRANCH_PREFIX)}(\d+)$")
        listing = self.git("ls-remote", self.remote, f"refs/heads/{BRANCH_PREFIX}*")
        pushed = sorted(int(match.group(1)) for line in listing.splitlines()
                        if (match := pattern.search(line)))
        missing = sorted(set(numbers) - set(pushed))
        if missing:
            raise MirrorError(f"no mirror branch for PR {', '.join(f'#{n}' for n in missing)}")
        targets = numbers or pushed
        if not targets:
            self.out("No mirror branches")
        for number in targets:
            branch = mirror_branch(number)
            state = self.api(f"repos/{self.repo}/pulls/{number}")["state"]
            if state == "open" and not force:
                self.out(f"{branch}: kept, PR #{number} is still open")
                continue
            if dry_run:
                self.out(f"{branch}: would delete, PR #{number} is {state}")
                continue
            # Deleting the head branch makes GitHub close the mirror pull request.
            self.git("push", "--quiet", self.remote, "--delete", branch)
            for ref in self.git("for-each-ref", "--format=%(refname)", f"{REVIEW_REFS}/{number}").splitlines():
                self.git("update-ref", "-d", ref)
            self.out(f"{branch}: deleted, PR #{number} is {state}")


def repo_from_remote(url: str) -> str:
    match = re.search(r"github\.com[:/]([^/]+)/([^/]+?)(?:\.git)?/?$", url)
    if not match:
        raise MirrorError(f"parse a GitHub repository from remote URL {url}, pass --repo")
    return f"{match.group(1)}/{match.group(2)}"


def parse_args(argv: list[str] | None) -> argparse.Namespace:
    common = argparse.ArgumentParser(add_help=False)
    common.add_argument("--remote", default="origin", help="git remote of the main repository (default: origin)")
    common.add_argument("--repo", help="owner/name of the main repository (default: taken from the remote URL)")
    common.add_argument("--no-gh", action="store_true", help="do not use gh even when it is installed")
    common.add_argument("--require-gh", action="store_true",
                        help="stop when gh is not installed or not logged in, instead of working without it")

    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest="command", required=True)

    show = commands.add_parser("show", parents=[common],
                               help="fetch a fork PR and print what has to be reviewed")
    show.add_argument("number", type=int)

    head = commands.add_parser("head", parents=[common],
                               help="print the head commit of a fork PR and when it was pushed")
    head.add_argument("number", type=int)

    mirror = commands.add_parser("mirror", parents=[common],
                                 help="push the reviewed commit to fork-pr/<N> and open the mirror PR")
    mirror.add_argument("number", type=int)
    mirror.add_argument("--sha", required=True, help="the commit that was reviewed")
    mirror.add_argument("--dry-run", action="store_true")
    mirror.add_argument("--allow-ci-changes", action="store_true",
                        help=f"mirror a PR that changes files under {CI_PATH_PREFIX}; "
                             f"without it such a PR is refused with exit code {CI_CHANGES_EXIT_CODE}")

    cleanup = commands.add_parser("cleanup", parents=[common],
                                  help="delete mirror branches of merged or closed PRs")
    cleanup.add_argument("numbers", type=int, nargs="*", help="PR numbers (default: every mirror branch)")
    cleanup.add_argument("--force", action="store_true", help="delete even when the PR is still open")
    cleanup.add_argument("--dry-run", action="store_true")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> None:
    args = parse_args(argv)
    try:
        use_gh = not args.no_gh and gh_available()
        if args.require_gh and not use_gh:
            raise MirrorError("gh is not installed or not logged in")
        tool = Mirror(repo="", remote=args.remote, api=gh_api if use_gh else http_api,
                      gh=run_gh if use_gh else None)
        tool.repo = args.repo or repo_from_remote(tool.git("remote", "get-url", args.remote))
        if args.command == "show":
            tool.show(args.number)
        elif args.command == "head":
            tool.head(args.number)
        elif args.command == "mirror":
            tool.mirror(args.number, args.sha, dry_run=args.dry_run, allow_ci_changes=args.allow_ci_changes)
        elif args.command == "cleanup":
            tool.cleanup(args.numbers, force=args.force, dry_run=args.dry_run)
        else:
            raise AssertionError(f"unhandled command {args.command}")
    except CIChangesError as error:
        print(f"error: {error}", file=sys.stderr)
        sys.exit(CI_CHANGES_EXIT_CODE)
    except MirrorError as error:
        sys.exit(f"error: {error}")


if __name__ == "__main__":
    main()
