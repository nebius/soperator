#!/usr/bin/env python3
"""Render the PR status comment for a dispatched E2E workflow."""
from __future__ import annotations

import argparse
import json
import os
from collections.abc import Mapping
from typing import Any


JSON = dict[str, Any]
Context = Mapping[str, str]

UNSUCCESSFUL_CONCLUSIONS = {
    "action_required",
    "cancelled",
    "failure",
    "stale",
    "timed_out",
}


def inline_code(value: object) -> str:
    text = str(value).replace("\n", " ")
    delimiter = "`"
    while delimiter in text:
        delimiter += "`"
    padding = " " if text.startswith("`") or text.endswith("`") else ""
    return f"{delimiter}{padding}{text}{padding}{delimiter}"


def run_url(context: Context) -> str:
    url = (
        f"{context['GITHUB_SERVER_URL']}/{context['GITHUB_REPOSITORY']}"
        f"/actions/runs/{context['GITHUB_RUN_ID']}"
    )
    attempt = int(context.get("GITHUB_RUN_ATTEMPT", "1"))
    if attempt > 1:
        return f"{url}/attempts/{attempt}"
    return url


def marker(context: Context) -> str:
    return f"<!-- soperator-e2e-run:{context['GITHUB_RUN_ID']} -->"


def parameters(context: Context, include_resolved_profile: bool = False) -> str:
    values = [
        ("Soperator workflow branch", context["SOPERATOR_BRANCH"]),
        ("Soperator build branch", context["SOPERATOR_BUILD_BRANCH"]),
        ("Terraform branch", context["TERRAFORM_BRANCH"]),
        ("Soperator E2E branch", context["SOPERATOR_E2E_BRANCH"]),
        ("Profile", context["REQUESTED_PROFILE"]),
    ]
    resolved_profile = context.get("RESOLVED_PROFILE", "")
    if include_resolved_profile and resolved_profile:
        values.append(("Resolved profile", resolved_profile))
    values.extend(
        [
            ("Unstable tests", context["RUN_UNSTABLE_TESTS"]),
            ("Heavy tests", context["RUN_HEAVY"]),
            ("Scenario concurrency", context["SCENARIO_CONCURRENCY"]),
        ]
    )
    if context.get("SCENARIOS", "").strip():
        values.append(("Scenarios", context["SCENARIOS"]))
    return "\n".join(f"- {name}: {inline_code(value)}" for name, value in values)


def render_start(context: Context, build: JSON | None = None, phase: str = "preparing") -> str:
    titles = {
        "preparing": "### ⏳ E2E preparing",
        "waiting": "### ⏳ E2E waiting for build",
        "running": "### 🏃 E2E running",
    }
    sections = [
        marker(context),
        titles[phase],
        "",
        "E2E was dispatched with:",
        "",
        parameters(context, include_resolved_profile=phase == "running"),
    ]
    if build:
        link = f"[build {build['id']}]({build['html_url']}) at {inline_code(build['head_sha'])}"
        if phase == "waiting":
            sections.extend(["", f"Waiting up to one hour for {link}."])
        else:
            sections.extend(["", f"Selected {link}."])
            if phase == "preparing":
                sections.extend(["", "Build is ready; waiting for an E2E profile and execution slot."])
    sections.extend(["", f"[Workflow run]({run_url(context)})", ""])
    return "\n".join(sections)


def render_waiting(context: Context, build: JSON) -> str:
    return render_start(context, build, phase="waiting")


def render_running(context: Context) -> str:
    build = {
        "id": context["BUILD_RUN_ID"],
        "html_url": context["BUILD_URL"],
        "head_sha": context["BUILD_SHA"],
    }
    return render_start(context, build, phase="running")


def find_job(jobs: JSON, name: str | None = None, prefix: str | None = None) -> JSON | None:
    for job in jobs.get("jobs", []):
        if name is not None and job.get("name") == name:
            return job
        if prefix is not None and job.get("name", "").startswith(prefix):
            return job
    return None


def first_unsuccessful_step(job: JSON | None, before: int | None = None, after: int | None = None) -> str | None:
    if not job:
        return None
    for step in sorted(job.get("steps", []), key=lambda item: item.get("number", 0)):
        number = step.get("number", 0)
        if before is not None and number >= before:
            continue
        if after is not None and number <= after:
            continue
        if step.get("conclusion") in UNSUCCESSFUL_CONCLUSIONS:
            return step.get("name")
    return None


def acceptance_step_number(job: JSON | None) -> int | None:
    if not job:
        return None
    for step in job.get("steps", []):
        if step.get("name") == "Acceptance Tests":
            return step.get("number")
    return None


def result_header(context: Context) -> str:
    results = (context.get("BUILD_RESULT", "success"), context["RESOLVE_RESULT"], context["E2E_RESULT"])
    if "cancelled" in results:
        return "### ⏹️ E2E cancelled"
    if context.get("BUILD_STATUS") == "skipped":
        return "### ⏭️ E2E skipped"
    if results == ("success", "success", "success"):
        return "### ✅ E2E passed"
    return "### ❌ E2E failed"


def acceptance_result(context: Context, summary: str) -> str:
    outcome = context.get("ACCEPTANCE_OUTCOME", "")
    report_available = context.get("ACCEPTANCE_REPORT_AVAILABLE") == "true"
    if outcome == "skipped" or not outcome:
        return "Acceptance tests: not run"
    if outcome == "cancelled":
        return "Acceptance tests: cancelled"
    if report_available and summary.strip():
        return summary.strip()
    return "Acceptance report unavailable"


def render_final(context: Context, jobs: JSON, acceptance_summary: str) -> str:
    build_job = find_job(jobs, name="resolve-build")
    resolve_job = find_job(jobs, name="resolve-profile")
    e2e_job = find_job(jobs, prefix="e2e-test (")
    acceptance_number = acceptance_step_number(e2e_job)

    before_failure = None
    after_failure = None
    if context.get("BUILD_RESULT", "success") != "success":
        before_failure = first_unsuccessful_step(build_job) or "resolve-build"
    elif context["RESOLVE_RESULT"] != "success":
        before_failure = first_unsuccessful_step(resolve_job) or "resolve-profile"
    elif acceptance_number is None:
        before_failure = first_unsuccessful_step(e2e_job) or "e2e-test"
    else:
        before_failure = first_unsuccessful_step(e2e_job, before=acceptance_number)
        after_failure = first_unsuccessful_step(e2e_job, after=acceptance_number)

    sections = [
        marker(context),
        result_header(context),
        "",
        "E2E was dispatched with:",
        "",
        parameters(context, include_resolved_profile=True),
    ]

    if context.get("BUILD_URL"):
        sections.extend(["", f"[Selected build]({context['BUILD_URL']}) at {inline_code(context.get('BUILD_SHA', ''))}"])

    if context.get("BUILD_STATUS") == "skipped":
        sections.extend(["", context["BUILD_REASON"], "", "Acceptance tests: not run"])
    elif before_failure:
        sections.extend(
            [
                "",
                "### Failure before acceptance",
                "",
                f"- Failed step: {inline_code(before_failure)}",
                "- Acceptance tests: not run",
            ]
        )
    else:
        sections.extend(
            [
                "",
                "### Acceptance results",
                "",
                acceptance_result(context, acceptance_summary),
            ]
        )
        if after_failure:
            sections.extend(
                [
                    "",
                    "### Failure after acceptance",
                    "",
                    f"- Failed step: {inline_code(after_failure)}",
                ]
            )

    sections.extend(["", f"[Workflow run]({run_url(context)})", ""])
    return "\n".join(sections)


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("phase", choices=("start", "running", "final"))
    parser.add_argument("--jobs")
    parser.add_argument("--acceptance-summary")
    args = parser.parse_args()

    if args.phase in ("start", "running"):
        render = render_start if args.phase == "start" else render_running
        print(render(os.environ), end="")
        return

    with open(args.jobs) as jobs_file:
        jobs = json.load(jobs_file)
    summary = ""
    if args.acceptance_summary:
        with open(args.acceptance_summary) as summary_file:
            summary = summary_file.read()
    print(render_final(os.environ, jobs, summary), end="")


if __name__ == "__main__":
    main()
