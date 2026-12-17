import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace

WORKFLOWS = Path(__file__).resolve().parents[1] / "workflows"
SHA = "0123456789abcdef0123456789abcdef01234567"

# Records every call except `gh api`, which answers only the permission query of the authorization step.
FAKE_GH = '''#!/usr/bin/env python3
import json, os, sys
args = sys.argv[1:]
if args[0] == "api":
    query = "repos/{REPOSITORY}/collaborators/{COMMENTER}/permission".format(**os.environ)
    if args[1:] != [query, "--jq", ".permission"]:
        sys.exit(f"unexpected gh api call: {args}")
    print(os.environ["PERMISSION"])
    sys.exit(0)
call = dict(args=args, token=os.environ.get("GH_TOKEN"))
if "--body-file" in args:
    with open(args[args.index("--body-file") + 1]) as body:
        call["body"] = body.read()
with open(os.environ["GH_CALLS"], "a") as out:
    out.write(json.dumps(call) + "\\n")
'''

FAKE_SCRIPT = '''import json, os, sys
with open(os.environ["SCRIPT_ARGS"], "w") as out:
    json.dump(sys.argv[1:], out)
print(os.environ["SCRIPT_OUTPUT"])
sys.exit(int(os.environ["SCRIPT_STATUS"]))
'''


def load(workflow):
    return json.loads(subprocess.check_output(["yq", "-o=json", ".", str(WORKFLOWS / workflow)], text=True))


COMMAND = load("fork_pr_mirror_command.yml")
CLEANUP = load("fork_pr_mirror_cleanup.yml")


def step(job, name):
    (found,) = [item for item in COMMAND["jobs"][job]["steps"] if item["name"] == name]
    return found


def expression(text, **contexts):
    text = text.removeprefix("${{").removesuffix("}}").replace("&&", " and ").replace("||", " or ")
    # startsWith of GitHub ignores case.
    functions = {"startsWith": lambda value, prefix: value.lower().startswith(prefix.lower())}
    return eval(" ".join(text.split()), {"__builtins__": {}, **functions}, contexts)


class StepTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.calls = self.root / "gh_calls"
        self.output = self.root / "output"
        gh = self.root / "bin" / "gh"
        gh.parent.mkdir()
        gh.write_text(FAKE_GH)
        gh.chmod(0o755)
        self.env = dict(os.environ, PATH=f"{gh.parent}:{os.environ['PATH']}", GH_CALLS=str(self.calls),
                        GITHUB_OUTPUT=str(self.output), RUNNER_TEMP=str(self.root), GH_TOKEN="app-token",
                        REPOSITORY="nebius/soperator", PR_NUMBER="7", COMMENTER="someone")

    def run_step(self, job, name, **env):
        self.calls.write_text("")
        self.output.write_text("")
        return subprocess.run(["bash", "-eo", "pipefail", "-c", step(job, name)["run"]], cwd=self.root,
                              env=dict(self.env, **env), capture_output=True, text=True)

    def gh_calls(self):
        return [json.loads(line) for line in self.calls.read_text().splitlines()]


class AuthorizeTest(StepTest):
    def parse(self, comment):
        result = self.run_step("authorize", "Parse command", COMMENT_BODY=comment)
        return result, dict(line.split("=", 1) for line in self.output.read_text().splitlines())

    def test_job_starts_only_for_a_pr_comment_that_begins_with_the_command(self):
        def starts(body, pull_request=True):
            event = SimpleNamespace(issue=SimpleNamespace(pull_request=pull_request),
                                    comment=SimpleNamespace(body=body))
            return bool(expression(COMMAND["jobs"]["authorize"]["if"], github=SimpleNamespace(event=event)))

        self.assertTrue(starts(f"/dangerous-mirror {SHA}"))
        self.assertFalse(starts(f"/dangerous-mirror {SHA}", pull_request=None))
        for body in (f" /dangerous-mirror {SHA}", f"Please run\n/dangerous-mirror {SHA}",
                     f"> /dangerous-mirror {SHA}", f"/mirror {SHA}", "/e2e"):
            with self.subTest(body=body):
                self.assertFalse(starts(body))

    def test_only_write_access_is_authorized_and_others_get_no_reply(self):
        for permission, allowed in (("admin", True), ("maintain", True), ("write", True),
                                    ("triage", False), ("read", False), ("none", False), ("", False)):
            with self.subTest(permission=permission):
                result = self.run_step("authorize", "Authorize requester", PERMISSION=permission)
                self.assertEqual(result.returncode == 0, allowed, result.stderr)
                self.assertEqual(self.gh_calls(), [])

    def test_command_names_the_commit_and_optionally_allows_ci_changes(self):
        for comment, allow_ci_changes in (
            (f"/dangerous-mirror {SHA}", "false"),
            (f"/dangerous-mirror \t{SHA}  ", "false"),
            (f"/dangerous-mirror {SHA} --allow-ci-changes", "true"),
            (f"/dangerous-mirror {SHA}\r\n\r\nReviewed, looks good.", "false"),
            # Only the first line is the command.
            (f"/dangerous-mirror {SHA}\n--allow-ci-changes", "false"),
        ):
            with self.subTest(comment=comment):
                result, outputs = self.parse(comment)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(outputs, dict(sha=SHA, allow_ci_changes=allow_ci_changes))
                self.assertEqual(self.gh_calls(), [])

    def test_command_without_a_commit_mirrors_nothing(self):
        for comment, allow_ci_changes in (
            ("/dangerous-mirror", "false"),
            ("/dangerous-mirror  \r\n", "false"),
            ("/dangerous-mirror --allow-ci-changes", "true"),
            # Only the first line is the command.
            (f"/dangerous-mirror\n{SHA}", "false"),
        ):
            with self.subTest(comment=comment):
                result, outputs = self.parse(comment)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(outputs, dict(sha="", allow_ci_changes=allow_ci_changes))
                self.assertEqual(self.gh_calls(), [])

    def test_malformed_command_gets_usage_and_no_outputs(self):
        for comment in (f"/dangerous-mirror {SHA[:12]}", f"/dangerous-mirror {SHA.upper()}", f"/DANGEROUS-MIRROR {SHA}",
                        f"/dangerous-mirror-now {SHA}", f"/dangerous-mirror{SHA}",
                        f"/dangerous-mirror {SHA} --force", f"/dangerous-mirror --allow-ci-changes {SHA}",
                        f"/dangerous-mirror {SHA}; echo $GH_TOKEN", f"/dangerous-mirror $(id) {SHA}"):
            with self.subTest(comment=comment):
                result, outputs = self.parse(comment)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(outputs, {})
                (call,) = self.gh_calls()
                self.assertEqual(call["args"][:3], ["pr", "comment", "7"])
                self.assertIn("Usage: `/dangerous-mirror", call["args"][-1])


class ScriptStepTest(StepTest):
    """Steps that run the mirror script get a fake one, which records its arguments."""

    def setUp(self):
        super().setUp()
        script = self.root / ".github" / "scripts" / "fork_pr_mirror.py"
        script.parent.mkdir(parents=True)
        script.write_text(FAKE_SCRIPT)
        self.script_args = self.root / "script_args"
        self.env.update(SCRIPT_ARGS=str(self.script_args))


class SuggestTest(ScriptStepTest):
    def suggest(self, allow_ci_changes="false", status=0, output=SHA):
        result = self.run_step("authorize", "Suggest the head commit", ALLOW_CI_CHANGES=allow_ci_changes,
                               SCRIPT_STATUS=str(status), SCRIPT_OUTPUT=output)
        self.assertEqual(json.loads(self.script_args.read_text()), ["head", "7", "--repo", "nebius/soperator"])
        (call,) = self.gh_calls()
        self.assertEqual(call["args"][:3], ["pr", "comment", "7"])
        return result, call["body"]

    def test_reply_names_the_head_commit_and_when_it_was_pushed(self):
        pushed = "pushed 2 hours ago (2026-12-09 04:40:14 UTC)"

        result, body = self.suggest(output=f"{SHA}\n{pushed}")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"`{SHA}`, {pushed}. If you reviewed the pull request after this push", body)
        self.assertTrue(body.endswith(f"```\n/dangerous-mirror {SHA}\n```\n"), body)

    def test_reply_keeps_the_flag_of_the_command(self):
        _, body = self.suggest(allow_ci_changes="true")

        self.assertTrue(body.endswith(f"```\n/dangerous-mirror {SHA} --allow-ci-changes\n```\n"), body)

    def test_reply_says_when_the_push_time_is_unknown(self):
        result, body = self.suggest()

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("GitHub does not tell when it was pushed", body)
        self.assertNotIn("after this push", body)

    def test_failure_is_reported_without_a_command_to_copy(self):
        output = "error: PR #7 is closed"

        result, body = self.suggest(status=1, output=output)

        self.assertEqual(result.returncode, 1)
        self.assertIn(f"```\n{output}\n```", body)
        self.assertNotIn("/dangerous-mirror", body)


class MirrorTest(ScriptStepTest):
    def mirror(self, allow_ci_changes, status=0, output="Mirror PR: https://github.com/nebius/soperator/pull/100"):
        result = self.run_step("mirror", "Mirror", SHA=SHA, ALLOW_CI_CHANGES=allow_ci_changes,
                               COMMENT_TOKEN="comment-token", SCRIPT_STATUS=str(status), SCRIPT_OUTPUT=output)
        (call,) = self.gh_calls()
        self.assertEqual(call["args"][:3], ["pr", "comment", "7"])
        # The reply must not start workflows, so it is not posted with the app token.
        self.assertEqual(call["token"], "comment-token")
        return result, json.loads(self.script_args.read_text()), call["body"]

    def test_script_is_allowed_ci_changes_only_when_the_command_allows_them(self):
        # Without --require-gh the script could push the branch and report success with no mirror PR.
        expected = ["mirror", "7", "--sha", SHA, "--repo", "nebius/soperator", "--require-gh"]
        for allow_ci_changes, args in (("false", expected), ("true", [*expected, "--allow-ci-changes"]),
                                       ("", expected)):
            with self.subTest(allow_ci_changes=allow_ci_changes):
                result, script_args, body = self.mirror(allow_ci_changes)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(script_args, args)
                self.assertIn(f"Mirrored `{SHA}`.", body)
                self.assertIn("Mirror PR: https://github.com/nebius/soperator/pull/100", body)

    def test_script_output_cannot_issue_workflow_commands(self):
        output = "error: PR #7 changes CI definitions: .github/scripts/x##[warning]forged"

        result, _, _ = self.mirror("false", status=3, output=output)

        stop, logged, resume = result.stdout.splitlines()
        self.assertEqual(logged, output)
        token = stop.removeprefix("::stop-commands::")
        self.assertRegex(token, r"^[0-9A-Fa-f-]{36}$")
        self.assertEqual(resume, f"::{token}::")

    def test_refused_ci_changes_point_to_the_flag(self):
        hint = f"`/dangerous-mirror {SHA} --allow-ci-changes`"

        output = "error: PR #7 changes CI definitions: .github/workflows/one_job.yml"
        result, _, body = self.mirror("false", status=3, output=output)
        self.assertEqual(result.returncode, 3)
        self.assertIn(f"```\n{output}\n```", body)
        self.assertIn(hint, body)

        # With the flag only GitHub can refuse the push, and repeating the flag would not help.
        output = "error: git push: refusing to allow a GitHub App to create or update workflow"
        result, _, body = self.mirror("true", status=3, output=output)
        self.assertEqual(result.returncode, 3)
        self.assertIn(f"```\n{output}\n```", body)
        self.assertNotIn(hint, body)

    def test_other_failures_are_reported_without_the_flag(self):
        output = "error: PR #7 head is abc, not the reviewed def: review the new commits and run again"

        result, _, body = self.mirror("false", status=1, output=output)

        self.assertEqual(result.returncode, 1)
        self.assertIn(f"Could not mirror `{SHA}`.", body)
        self.assertIn(f"```\n{output}\n```", body)
        self.assertNotIn("--allow-ci-changes", body)


class DefinitionTest(unittest.TestCase):
    def test_nothing_is_interpolated_into_scripts(self):
        for workflow in (COMMAND, CLEANUP):
            for job in workflow["jobs"].values():
                for item in job["steps"]:
                    with self.subTest(step=item["name"]):
                        self.assertNotIn("${{", item.get("run", ""))

    def test_app_credentials_are_reachable_only_after_authorization(self):
        jobs = COMMAND["jobs"]
        self.assertEqual(COMMAND["permissions"], {})
        self.assertNotIn("environment", jobs["authorize"])
        self.assertEqual(jobs["mirror"]["needs"], "authorize")
        self.assertEqual(jobs["mirror"]["environment"], "ci-bot")

    def test_command_without_a_commit_gets_a_suggestion_instead_of_the_mirror_job(self):
        # The conditions below read the outputs of the parse step under these names.
        self.assertEqual(step("authorize", "Parse command")["id"], "request")
        self.assertEqual(COMMAND["jobs"]["authorize"]["outputs"],
                         dict(sha="${{ steps.request.outputs.sha }}",
                              allow_ci_changes="${{ steps.request.outputs.allow_ci_changes }}"))
        suggestion_steps = [item["name"] for item in COMMAND["jobs"]["authorize"]["steps"] if "if" in item]
        self.assertEqual(suggestion_steps, ["Checkout the mirror script", "Suggest the head commit"])
        for sha, mirrors in ((SHA, True), ("", False)):
            with self.subTest(sha=sha):
                outputs = SimpleNamespace(sha=sha)
                needs = SimpleNamespace(authorize=SimpleNamespace(outputs=outputs))
                self.assertEqual(bool(expression(COMMAND["jobs"]["mirror"]["if"], needs=needs)), mirrors)
                for name in suggestion_steps:
                    steps = SimpleNamespace(request=SimpleNamespace(outputs=outputs))
                    self.assertEqual(bool(expression(step("authorize", name)["if"], steps=steps)), not mirrors)

    def test_token_may_change_workflows_only_when_ci_changes_are_allowed(self):
        inputs = step("mirror", "Create CI bot token")["with"]
        permissions = {name: value for name, value in inputs.items() if name.startswith("permission-")}
        workflows = permissions.pop("permission-workflows")

        self.assertEqual(permissions, {"permission-contents": "write", "permission-pull-requests": "write"})
        for allow_ci_changes, granted in (("true", "write"), ("false", ""), ("", "")):
            outputs = SimpleNamespace(allow_ci_changes=allow_ci_changes)
            needs = SimpleNamespace(authorize=SimpleNamespace(outputs=outputs))
            self.assertEqual(expression(workflows, needs=needs), granted)

    def test_script_is_checked_out_from_the_default_branch(self):
        for name, job in COMMAND["jobs"].items():
            with self.subTest(job=name):
                (checkout,) = [item for item in job["steps"] if item.get("uses", "").startswith("actions/checkout@")]
                self.assertEqual(checkout["with"]["ref"], "${{ github.event.repository.default_branch }}")


if __name__ == "__main__":
    unittest.main()
