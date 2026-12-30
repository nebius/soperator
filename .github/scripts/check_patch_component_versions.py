#!/usr/bin/env python3
"""Check the component version and build variant changes introduced by a patch PR."""

from __future__ import annotations

import argparse
from dataclasses import dataclass
import json
import re
import subprocess
from typing import Any


RELEASE = "release.yaml"
PR_BASE = "HEAD^1"  # The first parent of GitHub's PR merge commit is the target branch tip.
SLURM_VERSION = re.compile(r"(\d+\.\d+)\.\d+(?:[-+][A-Za-z0-9][A-Za-z0-9.+-]*)?")


@dataclass
class Components:
    slurm_lines: tuple[str, ...]
    ubuntu: tuple[str, ...]
    cuda: tuple[str, ...]
    pyxis: tuple[str, ...]
    slurm_builds: set[tuple[str, ...]]
    jail_builds: set[tuple[str, ...]]


def mapping(value: object, location: str) -> dict[str, Any]:
    if not isinstance(value, dict):
        raise ValueError(f"{location}: expected a mapping")
    return value


def version_string(value: object, location: str) -> str:
    if not isinstance(value, str) or not value.strip():
        raise ValueError(f"{location}: expected a nonempty string")
    return value


def version_list(value: object, location: str) -> tuple[str, ...]:
    if not isinstance(value, list) or not value:
        raise ValueError(f"{location}: expected a nonempty list of versions")
    return tuple(version_string(version, f"{location}[{index}]") for index, version in enumerate(value))


def slurm_release_line(value: object, location: str) -> str:
    match = SLURM_VERSION.fullmatch(value) if isinstance(value, str) else None
    if not match:
        raise ValueError(f"{location}: expected a major.minor.patch version string")
    return match[1]


def build_variants(value: object, fields: tuple[str, ...], location: str) -> set[tuple[str, ...]]:
    rows = mapping(value, location).get("variants")
    if not isinstance(rows, list) or not rows:
        raise ValueError(f"{location}.variants: expected a nonempty list of build variants")
    builds = set()
    for index, row in enumerate(rows):
        row_location = f"{location}.variants[{index}]"
        row = mapping(row, row_location)
        slurm_line = slurm_release_line(row.get("slurm"), f"{row_location}.slurm")
        components = tuple(version_string(row.get(name), f"{row_location}.{name}") for name in fields)
        builds.add((slurm_line, *components))
    return builds


def parse_components(document: object, location: str) -> Components:
    document = mapping(document, location)
    versions = mapping(document.get("versions"), f"{location}.versions")
    slurm_location = f"{location}.versions.slurm"
    slurm = version_list(versions.get("slurm"), slurm_location)
    slurm_lines = tuple(slurm_release_line(version, f"{slurm_location}[{index}]") for index, version in enumerate(slurm))
    ubuntu = version_list(versions.get("ubuntu"), f"{location}.versions.ubuntu")
    cuda = version_list(versions.get("cuda"), f"{location}.versions.cuda")
    libs = mapping(versions.get("libs"), f"{location}.versions.libs")
    pyxis = version_list(libs.get("pyxis"), f"{location}.versions.libs.pyxis")

    bases = mapping(document.get("baseImages"), f"{location}.baseImages")
    slurm_builds = build_variants(bases.get("slurm"), ("ubuntu",), f"{location}.baseImages.slurm")
    jail_builds = build_variants(
        bases.get("slurmTrainingDiag"), ("ubuntu", "cuda"), f"{location}.baseImages.slurmTrainingDiag",
    )
    return Components(slurm_lines, ubuntu, cuda, pyxis, slurm_builds, jail_builds)


def command(*args: str, source: str | None = None) -> str:
    return subprocess.run(args, input=source, capture_output=True, check=True, text=True).stdout


def read_components(ref: str) -> Components:
    location = f"{ref}:{RELEASE}"
    try:
        source = command("git", "show", location)
        document = json.loads(command("yq", "-o=json", "-I=0", ".", "-", source=source))
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        detail = getattr(error, "stderr", None) or str(error)
        raise ValueError(f"{location}: could not read required manifest: {detail.strip()}") from error
    return parse_components(document, location)


def compare(before: Components, after: Components) -> list[str]:
    errors = []
    for name, old_versions, new_versions in (
        ("Slurm release line", before.slurm_lines, after.slurm_lines),
        ("Ubuntu", before.ubuntu, after.ubuntu),
        ("CUDA", before.cuda, after.cuda),
        ("Pyxis", before.pyxis, after.pyxis),
    ):
        for version in sorted(set(old_versions).difference(new_versions)):
            errors.append(f"Supported {name} {version} was removed")

    for name, old_builds, new_builds in (
        ("Slurm", before.slurm_builds, after.slurm_builds),
        ("jail", before.jail_builds, after.jail_builds),
    ):
        for variant in sorted(old_builds - new_builds):
            errors.append(f"Existing {name} build variant was removed: {', '.join(variant)}")
    return errors


def main(base: str = PR_BASE) -> int:
    try:
        errors = compare(read_components(base), read_components("HEAD"))
    except ValueError as error:
        errors = [str(error)]
    for message in errors:
        print(f"::error::{message}")
    if not errors:
        print(f"Component version checks passed against {base}.")
    return int(bool(errors))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("base", nargs="?", default=PR_BASE, help="base commit to compare against HEAD (default: HEAD^1)")
    raise SystemExit(main(parser.parse_args().base))
