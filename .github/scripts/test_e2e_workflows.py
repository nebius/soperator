import json
import os
from pathlib import Path
import subprocess
import tempfile
from types import SimpleNamespace
import unittest


from workflow_test_helpers import expression, find_step, load


REPOSITORY_ROOT = Path(__file__).resolve().parents[2]
PR_COMMAND = load("e2e_pr_command.yml")
E2E_TEST = load("e2e_test.yml")
SCHEDULER = load("e2e_test_scheduler.yml")


class PRCommandTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        directory = Path(self.tmp.name)
        self.output = directory / "output"
        self.dispatch = directory / "dispatch.json"
        self.env = dict(os.environ, PATH=f"{directory}:{os.environ['PATH']}",
                        GITHUB_OUTPUT=str(self.output), DISPATCH_FILE=str(self.dispatch),
                        COMMENT_FILE=str(directory / "comment"), PR_FILES="[[]]",
                        REPOSITORY="nebius/soperator", PR_NUMBER="123", TERRAFORM_REPOSITORY="nebius/nebius-solution-library")
        scripts = {
            "gh": '''#!/usr/bin/env python3
import json,os,sys
args=sys.argv[1:]
if args[:2]==["workflow","run"]:
    with open(os.environ["DISPATCH_FILE"],"w") as out: json.dump(args,out)
elif args[:2]==["pr","comment"]:
    with open(os.environ["COMMENT_FILE"],"w") as out: out.write(args[args.index("--body")+1])
elif args and args[0]=="api" and "/files" in args[-1]:
    print(os.environ["PR_FILES"])
elif args and args[0]=="api":
    print(json.dumps({"state":"open","head":{"ref":"feature","sha":"abc123","repo":{"full_name":"nebius/soperator"}}}))
''',
            "git": '''#!/bin/bash
if [[ "$1" == "ls-remote" ]]; then exit 0; fi
exec /usr/bin/git "$@"
''',
        }
        for name, content in scripts.items():
            path = directory / name
            path.write_text(content)
            path.chmod(0o755)

    def run_step(self, name, **env):
        return subprocess.run(["bash", "-eo", "pipefail", "-c", find_step(PR_COMMAND["jobs"]["dispatch"], name)["run"]],
                              cwd=REPOSITORY_ROOT, env=dict(self.env, **env), capture_output=True, text=True)

    def request(self, comment):
        self.output.write_text("")
        Path(self.env["COMMENT_FILE"]).write_text("")
        result = self.run_step("Parse command", COMMENT_BODY=comment)
        outputs = self.outputs()
        if result.returncode == 0 and outputs.get("dispatch") == "true":
            result = self.run_step("Validate request", TERRAFORM_REF=outputs["terraform_ref"], USE_LOCAL=outputs["use_local"])
        return result, self.outputs()

    def outputs(self):
        return dict(line.split("=", 1) for line in self.output.read_text().splitlines())

    def reply(self):
        return Path(self.env["COMMENT_FILE"]).read_text()

    def test_commands_dispatch_expected_selection_and_pinned_sha(self):
        for command, e2e_ref, heavy in (
                ("/e2e", "main", "false"), ("/e2e --full", "main", "true"), ("/e2e --local", "feature", "false"),
                ("/e2e --local --full", "feature", "true"), ("/e2e --full --local\r\n", "feature", "true")):
            with self.subTest(command=command):
                result, outputs = self.request(command)
                self.assertEqual(0, result.returncode, result.stdout + result.stderr)
                self.assertEqual("true", outputs["dispatch"])
                dispatched = self.run_step(
                    "Dispatch E2E", E2E_REF=outputs["e2e_ref"], HEAD_REF=outputs["head_ref"], HEAD_SHA=outputs["head_sha"],
                    TERRAFORM_REF=outputs["terraform_ref"], RUN_HEAVY=outputs["run_heavy"], SCENARIOS=outputs["scenarios"])
                self.assertEqual(0, dispatched.returncode, dispatched.stderr)
                args = json.loads(self.dispatch.read_text())
                self.assertEqual("feature", args[args.index("--ref") + 1])
                self.assertIn(f"soperator_e2e_repo_branch={e2e_ref}", args)
                self.assertIn(f"run_heavy={heavy}", args)
                self.assertIn("terraform_repo_ref=main", args)
                self.assertIn("run_unstable_tests=false", args)
                self.assertIn("soperator_build_sha=abc123", args)
                self.assertIn("is_scheduled=false", args)

    def test_arguments_combine_in_any_order(self):
        selectors = "e2e/acceptance/features/active_checks.feature:3, features/observability.feature"
        for comment in (f'/e2e terraform-branch --local --full --scenarios="{selectors}"',
                        f'/e2e --scenarios="{selectors}" --full terraform-branch --local'):
            with self.subTest(comment=comment):
                result, outputs = self.request(comment)
                self.assertEqual(0, result.returncode, result.stdout + result.stderr)
                self.assertEqual("terraform-branch", outputs["terraform_ref"])
                self.assertEqual("feature", outputs["e2e_ref"])
                self.assertEqual("true", outputs["run_heavy"])
                self.assertEqual(selectors, outputs["scenarios"])

    def test_scenarios_accept_unquoted_and_empty_lists(self):
        for value, want in (("features/a.feature:3,features/b.feature", "features/a.feature:3,features/b.feature"), ('""', ""), ("", "")):
            with self.subTest(value=value):
                result, outputs = self.request(f"/e2e --scenarios={value} --full")
                self.assertEqual(0, result.returncode, result.stdout + result.stderr)
                self.assertEqual(want, outputs["scenarios"])
                self.assertEqual("true", outputs["run_heavy"])

    def test_newlines_cannot_add_outputs(self):
        result, outputs = self.request('/e2e --scenarios="features/a.feature\nrun_heavy=true"')
        self.assertEqual(0, result.returncode, result.stdout + result.stderr)
        self.assertEqual("features/a.feature run_heavy=true", outputs["scenarios"])
        self.assertEqual("false", outputs["run_heavy"])

    def test_invalid_terraform_branch_is_rejected(self):
        result, _ = self.request("/e2e bad..branch")
        self.assertNotEqual(0, result.returncode)
        self.assertIn("not a valid Git branch name", self.reply())

    def test_unsupported_commands_and_flags_are_rejected(self):
        for comment in ("/e2e-essential", "/e2e-extra", "/e2e --run-heavy", "/e2e --run-unstable", "/e2e --fullest",
                        "/e2e one-branch other-branch", '/e2e --scenarios="unclosed', "/e2e --scenarios"):
            with self.subTest(comment=comment):
                result, outputs = self.request(comment)
                self.assertNotEqual(0, result.returncode)
                self.assertEqual({}, outputs)
                self.assertTrue(self.reply().startswith("Invalid command: `"), self.reply())
                self.assertIn("usage: /e2e ", self.reply())

    def test_full_command_points_to_flag(self):
        for comment in ("/e2e-full", "/e2e-full terraform-branch --scenarios=features/a.feature"):
            with self.subTest(comment=comment):
                result, outputs = self.request(comment)
                self.assertNotEqual(0, result.returncode)
                self.assertEqual({}, outputs)
                self.assertEqual("Use `/e2e --full`.", self.reply())

    def test_help_replies_without_dispatch(self):
        for comment in ("/e2e help", "/e2e --help", "/e2e -h", "/e2e --full help"):
            with self.subTest(comment=comment):
                result, outputs = self.request(comment)
                self.assertEqual(0, result.returncode, result.stdout + result.stderr)
                self.assertEqual({}, outputs)
                self.assertTrue(self.reply().startswith("```text\nusage: /e2e "), self.reply())
                for text in ("--local", "--full", "--scenarios", "terraform-branch", "examples:"):
                    self.assertIn(text, self.reply())

    def test_warns_only_about_changed_e2e_code(self):
        for files, want in (([[{"filename": "internal/e2e/config.go"}], [{"filename": "e2e/acceptance/runner.go"}]], True),
                            ([[{"filename": "old/runner.go", "previous_filename": "e2e/runner.go"}]], True),
                            ([[{"filename": "e2e/README.md"}, {"filename": "internal/e2e/config.go"}]], False),
                            ([[]], False)):
            with self.subTest(files=files):
                Path(self.env["COMMENT_FILE"]).write_text("")
                result = self.run_step("Warn about unused E2E changes", PR_FILES=json.dumps(files))
                self.assertEqual(0, result.returncode, result.stderr)
                self.assertEqual(want, "/e2e --local" in self.reply())

    def test_acceptance_step_forwards_each_selector_and_tag_control(self):
        selectors = "e2e/acceptance/features/active_checks.feature:3; features/observability.feature,features/internal_ssh.feature:3"
        script = find_step(E2E_TEST["jobs"]["e2e-test"], "Acceptance Tests")["run"]
        self.assertIn('--run-heavy', script)
        concurrency = E2E_TEST["env"]["SCENARIO_CONCURRENCY"]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "bin").mkdir()
            (root / "acceptance").mkdir()
            binary = root / "bin/acceptance"
            binary.write_text('#!/usr/bin/env python3\nimport json,os,sys\nwith open(os.environ["DISPATCH_FILE"],"w") as out: json.dump(sys.argv[1:],out)\n')
            binary.chmod(0o755)
            env = dict(self.env, SCENARIOS=selectors, RUN_HEAVY="true", RUN_UNSTABLE_TESTS="false",
                       SLURM_CLUSTER_NAME="soperator", SOPERATOR_VERSION="5.0.0", E2E_ARTIFACTS_DIR=directory)
            for requested in ("", "1", "8"):
                with self.subTest(concurrency=requested):
                    env["SCENARIO_CONCURRENCY"] = expression(concurrency, inputs=SimpleNamespace(scenario_concurrency=requested))
                    result = subprocess.run(["bash", "-eo", "pipefail", "-c", script], cwd=root, env=env, capture_output=True, text=True)
                    self.assertEqual(0, result.returncode, result.stderr)
                    args = json.loads(self.dispatch.read_text())
                    self.assertIn("--run-heavy", args)
                    self.assertNotIn("--run-unstable", args)
                    self.assertEqual(requested or "8", args[args.index("--concurrency") + 1])
                    selected = [args[i + 1] for i, arg in enumerate(args) if arg == "--scenario"]
                    self.assertEqual(["e2e/acceptance/features/active_checks.feature:3", "features/observability.feature", "features/internal_ssh.feature:3"], selected)


class WorkflowSelectionTest(unittest.TestCase):
    def run_scheduler(self, config, schedule="cpu", history=()):
        script = find_step(SCHEDULER["jobs"]["trigger-e2e"], "Trigger E2E tests")["run"].replace('${{ github.repository }}', 'nebius/soperator')
        with tempfile.TemporaryDirectory() as directory:
            gh = Path(directory) / "gh"
            gh.write_text('#!/bin/bash\nif [[ $1 == api ]]; then echo "$HISTORY"; else echo "$*" >> "$DISPATCH_FILE"; fi\n')
            gh.chmod(0o755)
            dispatch = Path(directory) / "dispatched"
            dispatch.touch()
            env = dict(os.environ, PATH=directory + ":" + os.environ["PATH"], DISPATCH_FILE=str(dispatch),
                       SCHEDULE=schedule, CPU_SCHEDULE="cpu", GPU_SCHEDULE="gpu",
                       E2E_CONFIG=config, HISTORY=json.dumps({"workflow_runs": history}))
            result = subprocess.run(["bash", "-eo", "pipefail", "-c", script], env=env, capture_output=True, text=True)
            return result, dispatch.read_text().splitlines()

    def test_scheduler_rotates_labels_on_allowed_branches(self):
        release = "soperator-release-5.0"
        variant = "@auto-cpu-ubuntu-26-04"
        for allowed, schedule, last_ref, last_profile, ref, profile in [
                (None, "cpu", release, "@auto-cpu", "main", "@auto-cpu"),
                (["main"], "cpu", "main", "@auto-cpu", release, "@auto-cpu"),
                (["main"], "cpu", release, "@auto-cpu", "main", variant),
                (["main"], "cpu", "main", variant, "main", "@auto-cpu"),
                (["main", release], "cpu", "main", variant, release, variant),
                ([], "cpu", release, "@auto-cpu", "main", "@auto-cpu"),
                (["main"], "gpu", release, "@auto-gpu", "main", "@auto-gpu")]:
            with self.subTest(allowed=allowed, schedule=schedule, last_profile=last_profile, last_ref=last_ref):
                scheduler = dict(e2e_release_branches=[release])
                profiles = {"KCS_CPU": {"labels": ["auto-cpu"]}, "MAN_H100": {"labels": ["auto-gpu"]}}
                if allowed is not None:
                    profiles["KCS_CPU_UBUNTU_26_04"] = {"labels": [variant[1:]], "allowed_branches": allowed}
                history = [dict(actor={"login": "github-actions[bot]"}, status="completed",
                                head_branch=last_ref, display_title="E2E " + last_profile)]
                result, dispatched = self.run_scheduler(json.dumps({"scheduler": scheduler, "profiles": profiles}), schedule, history)
                self.assertEqual(0, result.returncode, result.stdout + result.stderr)
                self.assertEqual([f"workflow run e2e_test.yml --ref {ref} -f terraform_repo_ref={ref} "
                                  f"-f is_scheduled=true -f profile={profile}"], dispatched)

    def test_scheduler_fails_empty_cpu_rotation(self):
        config = {"scheduler": {"e2e_release_branches": ["soperator-release-5.0"]},
                  "profiles": {"KCS_CPU": {"labels": ["atuo-cpu"]}}}
        result, dispatched = self.run_scheduler(json.dumps(config))
        self.assertNotEqual(0, result.returncode)
        self.assertIn("@auto-cpu", result.stdout)
        self.assertIn("soperator-release-5.0", result.stdout)
        self.assertEqual([], dispatched)

    def test_scheduled_runs_force_heavy_and_exclude_unstable(self):
        heavy = E2E_TEST["env"]["RUN_HEAVY"]
        unstable = E2E_TEST["env"]["RUN_UNSTABLE_TESTS"]
        for scheduled, requested_heavy, requested_unstable, want_heavy, want_unstable in (
                ("true", "false", "true", "true", "false"),
                ("false", "false", "false", "false", "false"),
                ("false", "true", "false", "true", "false"),
                ("false", "true", "true", "true", "true")):
            inputs = SimpleNamespace(is_scheduled=scheduled, run_heavy=requested_heavy, run_unstable_tests=requested_unstable)
            self.assertEqual(want_heavy, expression(heavy, inputs=inputs))
            self.assertEqual(want_unstable, expression(unstable, inputs=inputs))

    def test_only_periodic_default_ref_failures_notify_slack(self):
        condition = E2E_TEST["jobs"]["notify-failure"]["if"]
        for scheduled, branch, result, custom_ref, want in (
                ("true", "main", "failure", "", True),
                ("true", "soperator-release-4.1", "failure", "", True),
                ("false", "main", "failure", "", False),
                ("false", "feature", "failure", "", False),
                ("true", "main", "success", "", False),
                ("true", "main", "failure", "custom", False)):
            inputs = SimpleNamespace(is_scheduled=scheduled, soperator_build_branch="", terraform_repo_ref=custom_ref, soperator_e2e_repo_branch="main")
            needs = SimpleNamespace(**{job: SimpleNamespace(result=result if job == "e2e-test" else "success")
                                      for job in ("resolve-build", "resolve-profile", "e2e-test")})
            actual = expression(condition, inputs=inputs, needs=needs, github=SimpleNamespace(ref_name=branch))
            self.assertEqual(want, actual)


if __name__ == "__main__":
    unittest.main()
