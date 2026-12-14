import os
import subprocess
import tempfile
import unittest
import urllib.parse
from pathlib import Path

from fork_pr_mirror import Mirror, MirrorError, mirror_body, repo_from_remote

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
        self.mirror_prs = []
        self.gh_calls = []

    def api(self, path):
        if path == f"repos/{REPO}/pulls/{NUMBER}":
            return dict(state=self.state, base=dict(ref="main", repo=dict(full_name=REPO)),
                        head=dict(repo=dict(full_name=self.head_repo)),
                        labels=[dict(name=name) for name in self.labels])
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
