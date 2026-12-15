#!/usr/bin/env python3
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

from acceptance_summary import NS_PER_SEC, render_comment
from e2e_pr_comment import render_final, render_running, render_start, render_waiting


def cucumber_step(name, status, seconds=1, error_message="", line=4):
    step = {
        "keyword": "Given ",
        "name": name,
        "line": line,
        "result": {"status": status, "duration": seconds * NS_PER_SEC},
    }
    if error_message:
        step["result"]["error_message"] = error_message
    return step


def cucumber_scenario(feature, name, steps):
    return {
        "name": feature,
        "uri": "features/example.feature:3",
        "elements": [{"name": name, "steps": steps}],
    }


def context(**overrides):
    values = {
        "GITHUB_SERVER_URL": "https://github.com",
        "GITHUB_REPOSITORY": "nebius/soperator",
        "GITHUB_RUN_ID": "12345",
        "GITHUB_RUN_ATTEMPT": "1",
        "SOPERATOR_BRANCH": "feature",
        "SOPERATOR_BUILD_BRANCH": "soperator-release-4.1",
        "TERRAFORM_BRANCH": "main",
        "SOPERATOR_E2E_BRANCH": "feature",
        "REQUESTED_PROFILE": "@auto-gpu",
        "RESOLVED_PROFILE": "KCS_B200",
        "RUN_UNSTABLE_TESTS": "false",
        "RUN_HEAVY": "true",
        "SCENARIO_CONCURRENCY": "8",
        "RESOLVE_RESULT": "success",
        "E2E_RESULT": "success",
        "ACCEPTANCE_OUTCOME": "success",
        "ACCEPTANCE_REPORT_AVAILABLE": "true",
    }
    values.update(overrides)
    return values


def workflow_jobs(before=None, acceptance="success", after=None):
    steps = [
        {"name": "Set up job", "number": 1, "conclusion": "success"},
        {"name": "Terraform Apply", "number": 2, "conclusion": before or "success"},
        {"name": "Acceptance Tests", "number": 3, "conclusion": acceptance},
        {"name": "Upload Acceptance Reports", "number": 4, "conclusion": "success"},
        {"name": "Terraform Destroy", "number": 5, "conclusion": after or "success"},
    ]
    return {
        "jobs": [
            {
                "name": "resolve-profile",
                "steps": [
                    {"name": "Resolve profile", "number": 1, "conclusion": "success"}
                ],
            },
            {"name": "e2e-test (KCS_B200)", "steps": steps},
        ]
    }


class AcceptanceCommentTest(unittest.TestCase):
    def test_cli_aggregates_reports_with_failure_in_either_suite(self):
        for failed_suite in ("serial", "parallel"):
            with self.subTest(failed_suite=failed_suite), tempfile.TemporaryDirectory() as directory:
                reports = []
                for name in ("serial", "parallel"):
                    status = "failed" if name == failed_suite else "passed"
                    path = Path(directory) / f"{name}.cucumber.json"
                    feature = cucumber_scenario("Shared feature", name, [cucumber_step(name, status)])
                    path.write_text(json.dumps([feature]))
                    reports.append(str(path))
                result = subprocess.run(
                    [sys.executable, str(Path(__file__).with_name("acceptance_summary.py")), *reports, "--format", "comment"],
                    check=True, capture_output=True, text=True,
                )
                self.assertIn("1 passed · 1 failed · 0 skipped", result.stdout)
                self.assertIn(f"Scenario: {failed_suite}", result.stdout)

    def test_cli_rejects_invalid_reports_with_filename(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "invalid.cucumber.json"
            for content in ("{", "{}"):
                with self.subTest(content=content):
                    path.write_text(content)
                    result = subprocess.run(
                        [sys.executable, str(Path(__file__).with_name("acceptance_summary.py")), str(path)],
                        capture_output=True, text=True,
                    )
                    self.assertNotEqual(0, result.returncode)
                    self.assertIn(str(path), result.stderr)
                    self.assertEqual("", result.stdout)

    def test_renders_compact_failure_details(self):
        features = [
            cucumber_scenario(
                "Enroot *GPU*",
                "containers [see] GPUs",
                [
                    cucumber_step("the cluster exists", "passed", 2),
                    cucumber_step(
                        "the GPU smoke job succeeds",
                        "failed",
                        65,
                        "pod gpu-smoke is not Ready",
                    ),
                ],
            ),
            cucumber_scenario(
                "Accounting",
                "jobs are recorded",
                [cucumber_step("sacct contains the job", "passed", 3)],
            ),
            cucumber_scenario("Skipped", "not selected", []),
        ]
        output = io.StringIO()

        render_comment(features, output)

        result = output.getvalue()
        self.assertIn("1 passed · 1 failed · 1 skipped", result)
        self.assertIn("--- Failed steps:", result)
        self.assertIn(
            "Scenario: containers [see] GPUs # features/example.feature:3",
            result,
        )
        self.assertIn(
            "Given the GPU smoke job succeeds # features/example.feature:3:4",
            result,
        )
        self.assertIn("Error: pod gpu-smoke is not Ready", result)
        self.assertNotIn("Duration:", result)

    def test_renders_multiline_error_with_safe_code_fence(self):
        features = [
            cucumber_scenario(
                "Cluster creation",
                "cluster is ready",
                [
                    cucumber_step(
                        "all pods are Ready",
                        "failed",
                        error_message="first line\ncontains ``` from command output",
                    )
                ],
            )
        ]
        output = io.StringIO()

        render_comment(features, output)

        result = output.getvalue()
        self.assertIn("````text\n", result)
        self.assertIn("      Error: first line\n", result)
        self.assertIn("             contains ``` from command output\n", result)

    def test_truncates_long_error_message(self):
        features = [
            cucumber_scenario(
                "Feature",
                "Scenario",
                [cucumber_step("failure", "failed", error_message="x" * 5_000)],
            )
        ]
        output = io.StringIO()

        render_comment(features, output)

        result = output.getvalue()
        self.assertIn("… (truncated; see workflow run)", result)
        self.assertNotIn("x" * 4_001, result)

    def test_limits_failed_scenarios(self):
        features = [
            cucumber_scenario(
                "Feature",
                f"Scenario {index}",
                [cucumber_step("failure", "failed")],
            )
            for index in range(12)
        ]
        output = io.StringIO()

        render_comment(features, output)

        result = output.getvalue()
        self.assertEqual(result.count("  Scenario:"), 10)
        self.assertIn("  2 more failed scenarios; see the workflow run.", result)


class E2EPRCommentTest(unittest.TestCase):
    def test_ready_build_clears_waiting_status(self):
        result = render_start(context(), {"id": 42, "head_sha": "abc123", "html_url": "https://github.com/build/42"})
        self.assertIn("E2E preparing", result)
        self.assertIn("Build is ready", result)
        self.assertNotIn("E2E waiting for build", result)
        self.assertNotIn("Waiting up to one hour", result)

    def test_running_comment_shows_resolved_profile_and_build(self):
        result = render_running(context(BUILD_RUN_ID="42", BUILD_SHA="abc123", BUILD_URL="https://github.com/build/42", SCENARIO_CONCURRENCY="1"))
        self.assertIn("E2E running", result)
        self.assertIn("Resolved profile: `KCS_B200`", result)
        self.assertIn("Scenario concurrency: `1`", result)
        self.assertIn("[build 42](https://github.com/build/42)", result)
        self.assertNotIn("Waiting up to one hour", result)

    def test_running_cli_does_not_require_final_report_files(self):
        env = dict(os.environ, **context(
            BUILD_RUN_ID="42", BUILD_SHA="abc123", BUILD_URL="https://github.com/build/42",
        ))
        result = subprocess.run(
            [sys.executable, str(Path(__file__).with_name("e2e_pr_comment.py")), "running"],
            env=env, capture_output=True, text=True, check=True,
        )
        self.assertIn("E2E running", result.stdout)
        self.assertIn("Resolved profile: `KCS_B200`", result.stdout)

    def test_waiting_comment_links_to_the_pinned_build(self):
        result = render_waiting(context(), {"id": 42, "head_sha": "abc123", "html_url": "https://github.com/build/42"})
        self.assertIn("E2E waiting for build", result)
        self.assertIn("Scenario concurrency: `8`", result)
        self.assertIn("[build 42](https://github.com/build/42)", result)
        self.assertIn("`abc123`", result)

    def test_build_skip_is_not_reported_as_failure(self):
        result = render_final(context(
            BUILD_RESULT="success", BUILD_STATUS="skipped", BUILD_REASON="The selected build concluded with failure.",
            BUILD_URL="https://github.com/build/42", BUILD_SHA="abc123",
            RESOLVE_RESULT="skipped", E2E_RESULT="skipped",
        ), {"jobs": []}, "")
        self.assertIn("E2E skipped", result)
        self.assertIn("selected build concluded with failure", result)
        self.assertIn("Acceptance tests: not run", result)
        self.assertNotIn("Failure before acceptance", result)

    def test_build_api_failure_is_reported_before_profile_selection(self):
        jobs = {"jobs": [{"name": "resolve-build", "steps": [
            {"name": "Select build", "number": 2, "conclusion": "failure"}]}]}
        result = render_final(context(BUILD_RESULT="failure", RESOLVE_RESULT="skipped", E2E_RESULT="skipped"), jobs, "")
        self.assertIn("E2E failed", result)
        self.assertIn("Failed step: `Select build`", result)

    def test_initial_comment_has_exact_run_and_parameters(self):
        result = render_start(context())

        self.assertIn("### ⏳ E2E preparing", result)
        self.assertIn("- Soperator workflow branch: `feature`", result)
        self.assertIn(
            "- Soperator build branch: `soperator-release-4.1`",
            result,
        )
        self.assertIn("- Heavy tests: `true`", result)
        self.assertIn("- Scenario concurrency: `8`", result)
        self.assertIn(
            "[Workflow run](https://github.com/nebius/soperator/actions/runs/12345)",
            result,
        )
        self.assertNotIn("Build All", result)

    def test_failure_before_acceptance_shows_only_first_failure(self):
        jobs = workflow_jobs(before="failure", after="failure")
        result = render_final(
            context(E2E_RESULT="failure", ACCEPTANCE_OUTCOME="skipped"),
            jobs,
            "",
        )

        self.assertIn("### Failure before acceptance", result)
        self.assertIn("Failed step: `Terraform Apply`", result)
        self.assertIn("Acceptance tests: not run", result)
        self.assertNotIn("Failure after acceptance", result)
        self.assertNotIn("Terraform Destroy", result)

    def test_acceptance_and_later_failure_are_both_reported(self):
        result = render_final(
            context(E2E_RESULT="failure", ACCEPTANCE_OUTCOME="failure"),
            workflow_jobs(acceptance="failure", after="failure"),
            "16 passed · 2 failed · 1 skipped",
        )

        self.assertIn("### Acceptance results", result)
        self.assertIn("16 passed · 2 failed · 1 skipped", result)
        self.assertIn("### Failure after acceptance", result)
        self.assertIn("Failed step: `Terraform Destroy`", result)

    def test_after_acceptance_failure_omits_successful_steps(self):
        result = render_final(
            context(E2E_RESULT="failure"),
            workflow_jobs(after="failure"),
            "18 passed · 0 failed · 0 skipped",
        )

        self.assertIn("18 passed · 0 failed · 0 skipped", result)
        self.assertIn("Failed step: `Terraform Destroy`", result)
        self.assertNotIn("Terraform Apply", result)

    def test_only_first_failure_after_acceptance_is_shown(self):
        jobs = workflow_jobs(after="failure")
        jobs["jobs"][1]["steps"][3]["conclusion"] = "failure"

        result = render_final(
            context(E2E_RESULT="failure"),
            jobs,
            "18 passed · 0 failed · 0 skipped",
        )

        self.assertIn("Failed step: `Upload Acceptance Reports`", result)
        self.assertNotIn("Terraform Destroy", result)

    def test_success_does_not_list_cleanup(self):
        result = render_final(
            context(),
            workflow_jobs(),
            "18 passed · 0 failed · 0 skipped",
        )

        self.assertIn("### ✅ E2E passed", result)
        self.assertIn("Scenario concurrency: `8`", result)
        self.assertNotIn("Terraform Destroy", result)

    def test_missing_acceptance_report_is_explicit(self):
        result = render_final(
            context(ACCEPTANCE_REPORT_AVAILABLE="false"),
            workflow_jobs(),
            "",
        )

        self.assertIn("Acceptance report unavailable", result)

    def test_rerun_links_to_attempt(self):
        result = render_start(context(GITHUB_RUN_ATTEMPT="2"))

        self.assertIn("/actions/runs/12345/attempts/2", result)


if __name__ == "__main__":
    unittest.main()
