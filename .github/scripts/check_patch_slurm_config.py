#!/usr/bin/env python3
"""Compare rendered Slurm plugin configuration with a Git revision."""

from __future__ import annotations

import argparse
import difflib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
from typing import Any


Sections = dict[str, list[str]]

PROBE = Path(__file__).with_name("render_patch_slurm_config.go")
PLUGIN_SELECTORS = {
    "accountingstoragetype",
    "acctgatherfilesystemtype",
    "acctgatherinterconnecttype",
    "acctgatherprofiletype",
    "authalttypes",
    "authtype",
    "credtype",
    "jobacctgathertype",
    "jobcomptype",
    "metricstype",
    "mpidefault",
    "namespacetype",
    "preempttype",
    "proctracktype",
    "schedulertype",
    "selecttype",
}


def render(revision: str, directory: Path) -> dict[str, Sections]:
    directory.mkdir()
    try:
        archive = subprocess.check_output(["git", "archive", revision])
        subprocess.run(["tar", "-xf", "-", "-C", str(directory)], input=archive, check=True)
        probe = Path(tempfile.mkdtemp(prefix="patch-slurm-config-probe-", dir=directory)) / PROBE.name
        shutil.copyfile(PROBE, probe)
        output = subprocess.check_output(
            ["go", "run", "-mod=readonly", str(probe.relative_to(directory))],
            cwd=directory, env={**os.environ, "GOWORK": "off"},
        )
        fixtures = json.loads(output)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        raise ValueError(f"render Slurm configuration at {revision}: {error}") from error
    if not isinstance(fixtures, dict) or not fixtures:
        raise ValueError(f"{revision} produced no rendered Slurm configuration fixtures")
    return {name: plugin_config(data, f"{revision} ({name})") for name, data in fixtures.items()}


def config_lines(data: object, key: str, label: str) -> list[str]:
    if not isinstance(data, dict) or not isinstance(data.get(key), str):
        raise ValueError(f"{label} did not render {key}")
    return [line for text in data[key].splitlines() if (line := text.strip()) and not line.startswith("#")]


def plugin_directives(lines: list[str]) -> list[str]:
    entries = []
    for line in lines:
        key, separator, value = line.partition("=")
        key = key.strip().lower()
        if separator and ("plugin" in key or key in PLUGIN_SELECTORS):
            entries.append((key, value.strip()))
    return [f"{key}={value}" for key, value in sorted(entries, key=lambda entry: entry[0])]


def plugin_config(data: dict[str, Any], label: str) -> Sections:
    spank = config_lines(data, "plugstack.conf", label)
    slurm = config_lines(data, "slurm.conf", label)
    # Older releases render all Slurm settings directly into slurm.conf.
    if "slurm_base.conf.noedit" in data:
        slurm += config_lines(data, "slurm_base.conf.noedit", label)
    sections = {
        "plugstack.conf": spank,
        "Slurm plugin directives": plugin_directives(slurm),
        "cgroup plugin directives": plugin_directives(config_lines(data, "cgroup.conf", label)),
        "REST plugin directives": plugin_directives(config_lines(data, "slurm_rest.conf", label)),
    }
    for name, lines in sections.items():
        if not lines:
            raise ValueError(f"{label} rendered no entries for {name}")
    return sections


def compare(released: dict[str, Sections], candidate: dict[str, Sections], baseline: str) -> bool:
    if released.keys() != candidate.keys():
        raise ValueError("the baseline and candidate produced different Slurm configuration fixtures")

    changed = False
    for fixture, sections in sorted(released.items()):
        for section, old in sections.items():
            new = candidate[fixture][section]
            if old != new:
                print(f"::error::Rendered Slurm plugin configuration changed ({fixture}, {section}).")
                diff = difflib.unified_diff(
                    old, new, fromfile=baseline, tofile="candidate", lineterm="",
                )
                for line in diff:
                    print(f"  {line}")
                changed = True
    return changed


def main(baseline: str) -> int:
    try:
        with tempfile.TemporaryDirectory(prefix="patch-policy-slurm-config-") as workdir:
            root = Path(workdir)
            released = render(baseline, root / "released")
            candidate = render("HEAD", root / "candidate")
        if compare(released, candidate, baseline):
            return 1
    except ValueError as error:
        print(f"::error::Could not compare rendered Slurm plugin configuration: {error}")
        return 1
    print(f"Rendered Slurm plugin configuration matches {baseline}.")
    return 0


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", help="release tag or HEAD for self-validation")
    raise SystemExit(main(parser.parse_args().baseline))
