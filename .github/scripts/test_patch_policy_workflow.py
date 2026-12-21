import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


WORKFLOW = Path(__file__).resolve().parents[1] / "workflows" / "patch_policy.yml"


def release(tag, **kwargs):
    return {"tag_name": tag, "published_at": "2026-01-01", "draft": False, "prerelease": False, **kwargs}


class PatchBaselineTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.script = subprocess.check_output(
            ["yq", "-r", '.jobs.validate.steps[] | select(.id == "baseline") | .run', WORKFLOW], text=True,
        )

    def select(self, branch, pages=None):
        # With no response configured, a request to the releases API must fail.
        gh = "gh() { return 1; }" if pages is None else "gh() { cat; }"
        with tempfile.TemporaryDirectory() as directory:
            env_file = Path(directory) / "env"
            env_file.touch()
            subprocess.run(
                ["bash", "-eo", "pipefail", "-c", gh + "\n" + self.script],
                env=dict(os.environ, BASE_REF=branch, GITHUB_REPOSITORY="nebius/soperator",
                         GITHUB_ENV=str(env_file), GITHUB_STEP_SUMMARY=str(Path(directory) / "summary")),
                input=json.dumps(pages), text=True, capture_output=True, check=True,
            )
            return dict(line.split("=", 1) for line in env_file.read_text().splitlines())

    def test_main_self_validates_without_querying_releases(self):
        self.assertEqual(self.select("main"), {"BASELINE": "HEAD", "COMPONENT_BASE": "HEAD"})

    def test_unreleased_line_self_validates(self):
        pages = [[release("5.0.0"), release("5.1.0", draft=True), release("5.1.1", prerelease=True)]]
        self.assertEqual(self.select("soperator-release-5.1", pages), {"BASELINE": "HEAD", "COMPONENT_BASE": "HEAD"})

    def test_published_line_compares_latest_patch_and_pr_base(self):
        pages = [[release("5.0.2"), release("5.1.0")], [release("5.0.10"), release("5.0.11", published_at=None)]]
        self.assertEqual(self.select("soperator-release-5.0", pages),
                         {"BASELINE": "refs/tags/5.0.10", "COMPONENT_BASE": "HEAD^1"})

    def test_failed_release_lookup_does_not_fall_back_to_self_validation(self):
        with self.assertRaises(subprocess.CalledProcessError):
            self.select("soperator-release-5.0")
