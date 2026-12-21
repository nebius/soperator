import contextlib
import datetime
import io
import os
import subprocess
import tempfile
import unittest
import urllib.parse
from pathlib import Path
from unittest import mock

from fork_pr_mirror import (CI_CHANGES_EXIT_CODE, CIChangesError, Mirror, MirrorError, ago, main, mirror_body,
                            repo_from_remote)

REPO = "nebius/soperator"
NUMBER = 7
BRANCH = "refs/heads/fork-pr/7"
GIT_ENV = {
    **os.environ,
    "GIT_AUTHOR_NAME": "test", "GIT_AUTHOR_EMAIL": "test@example.com",
    "GIT_COMMITTER_NAME": "test", "GIT_COMMITTER_EMAIL": "test@example.com",
    "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_SYSTEM": os.devnull,
}


def git(cwd, *args):
    return subprocess.run(["git", *args], cwd=cwd, env=GIT_ENV, check=True,
                          capture_output=True, text=True).stdout.strip()


class FakeGitHub:
    def __init__(self):
        self.state = "open"
        self.head_repo = "contributor/soperator"
        self.labels = ["fix", "go"]
        self.head_sha = "f" * 40
        self.pushes = []
        self.mirror_prs = []
        self.gh_calls = []

    def api(self, path):
        if path == f"repos/{REPO}/pulls/{NUMBER}":
            return dict(state=self.state, base=dict(ref="main", repo=dict(full_name=REPO)),
                        head=dict(repo=self.head_repo and dict(full_name=self.head_repo, id=42), ref="fix/a&b",
                                  sha=self.head_sha),
                        labels=[dict(name=name) for name in self.labels])
        # The fork is addressed by ID, because its name can pass to another repository.
        if path == "repositories/42/activity?ref=refs%2Fheads%2Ffix%2Fa%26b&per_page=1":
            if self.pushes is None:
                raise MirrorError("query GitHub: HTTP Error 403")
            return self.pushes[:1]
        if path == f"repos/{REPO}/pulls?state=open&head=nebius%3Afork-pr%2F7":
            return self.mirror_prs
        raise AssertionError(f"unexpected API path {path}")

    def gh(self, args):
        self.gh_calls.append(args)
        return "https://github.com/nebius/soperator/pull/100"


class MirrorTest(unittest.TestCase):
    """Runs against real git repositories: a bare "GitHub" remote and a maintainer clone."""

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        self.remote = root / "remote.git"
        self.fork = root / "fork"
        self.clone = root / "clone"

        git(root, "init", "--quiet", "--bare", "--initial-branch=main", str(self.remote))
        git(root, "init", "--quiet", "--initial-branch=main", str(self.fork))
        self.commit("README.md", "base")
        git(self.fork, "push", "--quiet", str(self.remote), "main")
        self.first = self.commit("internal/fix.go", "fix")
        self.push_pr_head()
        git(root, "clone", "--quiet", str(self.remote), str(self.clone))

        self.github = FakeGitHub()
        self.lines = []
        self.tool = self.make_tool(gh=self.github.gh)

    def make_tool(self, gh):
        return Mirror(REPO, "origin", self.github.api, gh=gh, cwd=self.clone, out=self.lines.append)

    def commit(self, path, content):
        target = self.fork / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content)
        git(self.fork, "add", "--all")
        git(self.fork, "commit", "--quiet", "--message", f"change {path}")
        return git(self.fork, "rev-parse", "HEAD")

    def push_pr_head(self):
        git(self.fork, "push", "--quiet", "--force", str(self.remote), f"HEAD:refs/pull/{NUMBER}/head")

    def remote_sha(self, ref):
        return subprocess.run(["git", "rev-parse", "--verify", "--quiet", ref], cwd=self.remote,
                              env=GIT_ENV, capture_output=True, text=True).stdout.strip()

    def output(self):
        return "\n".join(self.lines)

    def test_mirror_pushes_reviewed_commit_and_opens_draft_pr(self):
        self.tool.mirror(NUMBER, self.first)

        self.assertEqual(self.remote_sha(BRANCH), self.first)
        (call,) = self.github.gh_calls
        self.assertEqual(call[:2], ["pr", "create"])
        self.assertIn("--draft", call)
        self.assertEqual(call[call.index("--base") + 1], "main")
        self.assertEqual(call[call.index("--head") + 1], "fork-pr/7")
        self.assertEqual(call[call.index("--body") + 1], mirror_body(NUMBER))
        self.assertEqual([call[i + 1] for i, arg in enumerate(call) if arg == "--label"], ["fix", "go"])

    def test_mirror_takes_only_a_full_commit_sha(self):
        for not_a_full_sha in (self.first[:10], "HEAD", f"refs/fork-pr-review/{NUMBER}/head"):
            with self.assertRaisesRegex(MirrorError, "full 40-character commit SHA"):
                self.tool.mirror(NUMBER, not_a_full_sha)

        self.assertEqual(self.remote_sha(BRANCH), "")

    def test_mirror_stops_when_pr_moved_on(self):
        self.commit("internal/more.go", "more")
        self.push_pr_head()

        with self.assertRaisesRegex(MirrorError, "not the reviewed"):
            self.tool.mirror(NUMBER, self.first)

        self.assertEqual(self.remote_sha(BRANCH), "")
        self.assertEqual(self.github.gh_calls, [])

    def test_mirror_rejects_unknown_commit(self):
        with self.assertRaisesRegex(MirrorError, "not the reviewed"):
            self.tool.mirror(NUMBER, "0123456789abcdef0123456789abcdef01234567")

    def test_mirror_rejects_closed_and_same_repository_prs(self):
        self.github.state = "closed"
        with self.assertRaisesRegex(MirrorError, "is closed"):
            self.tool.mirror(NUMBER, self.first)

        self.github.state, self.github.head_repo = "open", REPO
        with self.assertRaisesRegex(MirrorError, "not from a fork"):
            self.tool.mirror(NUMBER, self.first)

        self.assertEqual(self.remote_sha(BRANCH), "")

    def test_update_moves_branch_and_reuses_mirror_pr(self):
        self.tool.mirror(NUMBER, self.first)
        self.github.mirror_prs = [dict(html_url="https://github.com/nebius/soperator/pull/100")]
        git(self.fork, "commit", "--quiet", "--amend", "--message", "rewritten")
        second = git(self.fork, "rev-parse", "HEAD")
        self.push_pr_head()

        self.tool.mirror(NUMBER, second)

        self.assertEqual(self.remote_sha(BRANCH), second)
        self.assertEqual(len(self.github.gh_calls), 1)
        self.assertIn("Mirror PR: https://github.com/nebius/soperator/pull/100", self.output())

    def test_mirror_refuses_ci_changes_unless_allowed(self):
        self.commit(".github/workflows/one_job.yml", "on: push")
        head = self.commit(".github/dependabot.yml", "version: 2")
        self.push_pr_head()

        for dry_run in (True, False):
            with self.assertRaisesRegex(
                    CIChangesError,
                    r"--allow-ci-changes: \.github/dependabot\.yml, \.github/workflows/one_job\.yml"):
                self.tool.mirror(NUMBER, head, dry_run=dry_run)
        self.assertEqual(self.remote_sha(BRANCH), "")
        self.assertEqual(self.github.gh_calls, [])

        self.tool.mirror(NUMBER, head, allow_ci_changes=True)
        self.assertEqual(self.remote_sha(BRANCH), head)

    def test_ci_changes_are_found_behind_moves_and_unusual_names(self):
        self.commit(".github/scripts/test.sh", "echo test")
        git(self.fork, "push", "--quiet", str(self.remote), "HEAD:main")
        git(self.fork, "mv", ".github/scripts/test.sh", "out.sh")
        git(self.fork, "commit", "--quiet", "--message", "move a CI script out")
        moved = git(self.fork, "rev-parse", "HEAD")
        self.push_pr_head()

        with self.assertRaisesRegex(CIChangesError, r": \.github/scripts/test\.sh$"):
            self.tool.mirror(NUMBER, moved)

        # Git quotes such a name by default, and its second line would be a workflow command in a CI log.
        unusual = self.commit(".github/scripts/é\n##[warning]x.py", "print()")
        self.push_pr_head()

        with self.assertRaises(CIChangesError) as refused:
            self.tool.mirror(NUMBER, unusual)
        self.assertIn("\\n##[warning]x.py", str(refused.exception))
        self.assertNotIn("\n", str(refused.exception))
        self.assertEqual(self.remote_sha(BRANCH), "")

        self.tool.show(NUMBER)
        self.assertTrue([line for line in self.lines
                         if line.startswith("! .github/scripts/") and line.endswith("\\n##[warning]x.py")])

    def test_require_gh_stops_before_the_mirror_starts(self):
        argv = ["mirror", str(NUMBER), "--sha", self.first, "--repo", REPO, "--require-gh"]
        with mock.patch("fork_pr_mirror.gh_available", return_value=False), \
                mock.patch.object(Mirror, "mirror") as mirror, self.assertRaises(SystemExit) as exit_info:
            main(argv)

        self.assertEqual(exit_info.exception.code, "error: gh is not installed or not logged in")
        mirror.assert_not_called()

    def test_push_rejected_for_workflow_files_is_reported_as_ci_changes(self):
        hook = self.remote / "hooks" / "pre-receive"
        hook.parent.mkdir(exist_ok=True)
        hook.write_text("#!/bin/sh\necho 'refusing to allow a GitHub App to create or update workflow "
                        "`.github/workflows/one_job.yml` without `workflows` permission' >&2\nexit 1\n")
        hook.chmod(0o755)

        with self.assertRaisesRegex(CIChangesError, "without `workflows` permission"):
            self.tool.mirror(NUMBER, self.first)

        self.assertEqual(self.github.gh_calls, [])

    def test_ci_changes_have_their_own_exit_code(self):
        argv = ["mirror", str(NUMBER), "--sha", self.first, "--repo", REPO, "--no-gh"]
        for error, code, flags, allowed in (
            (CIChangesError("changes CI definitions"), CI_CHANGES_EXIT_CODE, [], False),
            (MirrorError("is closed"), "error: is closed", ["--allow-ci-changes"], True),
        ):
            with self.subTest(error=error), mock.patch.object(Mirror, "mirror", side_effect=error) as mirror, \
                    contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as exit_info:
                main([*argv, *flags])
            self.assertEqual(exit_info.exception.code, code)
            mirror.assert_called_once_with(NUMBER, self.first, dry_run=False, allow_ci_changes=allowed)

    def push(self, **changes):
        return {**dict(ref="refs/heads/fix/a&b", after=self.github.head_sha, timestamp="2026-12-09T04:40:14Z"),
                **changes}

    def test_head_prints_the_commit_and_the_time_of_its_push(self):
        self.github.pushes = [self.push(), self.push(timestamp="2026-12-01T00:00:00Z")]
        now = datetime.datetime(2026, 12, 9, 7, 39, tzinfo=datetime.timezone.utc)

        self.tool.head(NUMBER, now=now)

        self.assertEqual(self.lines, [self.github.head_sha, "pushed 2 hours ago (2026-12-09 04:40:14 UTC)"])

    def test_head_prints_no_time_that_github_does_not_confirm(self):
        fork = "contributor/soperator"
        for name, pushes, head_repo in (("push of another commit", [self.push(after="e" * 40)], fork),
                                        ("push to another branch", [self.push(ref="refs/heads/fix/a")], fork),
                                        ("no time", [self.push(timestamp=None)], fork),
                                        ("time without a zone", [self.push(timestamp="2026-12-09T04:40:14")], fork),
                                        ("not a time", [self.push(timestamp="yesterday")], fork),
                                        ("no push log", [], fork),
                                        ("failed query", None, fork),
                                        ("deleted fork", [self.push()], None)):
            with self.subTest(name):
                self.github.pushes, self.github.head_repo = pushes, head_repo
                self.lines.clear()
                self.tool.head(NUMBER)
                self.assertEqual(self.lines, [self.github.head_sha])

    def test_head_rejects_closed_pr(self):
        self.github.state = "closed"
        with self.assertRaisesRegex(MirrorError, "is closed"):
            self.tool.head(NUMBER)

    def test_mirror_without_gh_prints_prefilled_link(self):
        self.make_tool(gh=None).mirror(NUMBER, self.first)

        self.assertEqual(self.remote_sha(BRANCH), self.first)
        link = self.lines[-1]
        parsed = urllib.parse.urlparse(link)
        self.assertEqual(parsed.path, "/nebius/soperator/compare/main...fork-pr/7")
        query = urllib.parse.parse_qs(parsed.query)
        self.assertEqual(query, dict(quick_pull=["1"], title=["CI mirror of #7"],
                                     body=[mirror_body(NUMBER)], labels=["fix,go"]))

    def test_dry_run_changes_nothing(self):
        self.tool.mirror(NUMBER, self.first, dry_run=True)

        self.assertEqual(self.remote_sha(BRANCH), "")
        self.assertEqual(self.github.gh_calls, [])

    def test_show_marks_ci_definitions_and_incremental_diff(self):
        self.tool.mirror(NUMBER, self.first)
        second = self.commit(".github/workflows/one_job.yml", "on: push")
        self.push_pr_head()
        self.lines.clear()

        self.tool.show(NUMBER)

        output = self.output()
        self.assertIn(f"head:       {second}", output)
        self.assertIn(f"mirror:     fork-pr/7 at {self.first}", output)
        self.assertIn("! .github/workflows/one_job.yml", output)
        self.assertIn("  internal/fix.go", output)
        self.assertNotIn("README.md", output)
        self.assertIn(f"git diff {self.first} {second}", output)

    def test_show_asks_for_full_review_after_force_push(self):
        self.tool.mirror(NUMBER, self.first)
        git(self.fork, "commit", "--quiet", "--amend", "--message", "rewritten")
        self.push_pr_head()
        self.lines.clear()

        self.tool.show(NUMBER)

        self.assertIn("review the full diff again", self.output())

    def test_cleanup_keeps_open_and_deletes_finished(self):
        self.tool.mirror(NUMBER, self.first)

        self.tool.cleanup([])
        self.assertEqual(self.remote_sha(BRANCH), self.first)

        self.github.state = "closed"
        self.tool.cleanup([], dry_run=True)
        self.assertEqual(self.remote_sha(BRANCH), self.first)

        self.tool.cleanup([])
        self.assertEqual(self.remote_sha(BRANCH), "")
        self.assertEqual(git(self.clone, "for-each-ref", "refs/fork-pr-review"), "")

    def test_cleanup_force_deletes_open_pr_mirror(self):
        self.tool.mirror(NUMBER, self.first)

        self.tool.cleanup([NUMBER], force=True)

        self.assertEqual(self.remote_sha(BRANCH), "")

    def test_working_copy_is_left_untouched(self):
        (self.clone / "README.md").write_text("local edit")
        (self.clone / "staged.txt").write_text("staged")
        git(self.clone, "add", "staged.txt")
        (self.clone / "untracked.txt").write_text("untracked")

        def snapshot():
            return (git(self.clone, "status", "--porcelain"), git(self.clone, "rev-parse", "HEAD"),
                    git(self.clone, "symbolic-ref", "HEAD"), git(self.clone, "branch", "--list"),
                    git(self.clone, "stash", "list"), (self.clone / "README.md").read_text())

        before = snapshot()
        self.tool.show(NUMBER)
        self.tool.mirror(NUMBER, self.first)
        self.tool.cleanup([NUMBER], force=True)

        self.assertEqual(snapshot(), before)

    def test_cleanup_rejects_pr_without_mirror_branch(self):
        with self.assertRaisesRegex(MirrorError, "no mirror branch for PR #7"):
            self.tool.cleanup([NUMBER])


class AgoTest(unittest.TestCase):
    def test_rounds_down_so_a_push_never_looks_older(self):
        for seconds, text in ((-5, "less than a minute ago"), (59, "less than a minute ago"),
                              (60, "1 minute ago"), (3599, "59 minutes ago"), (3600, "1 hour ago"),
                              (2 * 3600 - 1, "1 hour ago"), (24 * 3600 - 1, "23 hours ago"),
                              (24 * 3600, "1 day ago"), (3 * 24 * 3600, "3 days ago")):
            with self.subTest(seconds=seconds):
                self.assertEqual(ago(datetime.timedelta(seconds=seconds)), text)


class RepoFromRemoteTest(unittest.TestCase):
    def test_parses_github_remote_urls(self):
        for url in ("git@github.com:nebius/soperator.git", "https://github.com/nebius/soperator",
                    "ssh://git@github.com/nebius/soperator.git/"):
            self.assertEqual(repo_from_remote(url), REPO)

    def test_rejects_other_urls(self):
        with self.assertRaises(MirrorError):
            repo_from_remote("/tmp/remote.git")


if __name__ == "__main__":
    unittest.main()
