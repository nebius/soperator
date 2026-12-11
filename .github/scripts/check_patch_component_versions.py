#!/usr/bin/env python3
"""Check the component version and build variant changes introduced by a patch PR."""

import argparse
from dataclasses import dataclass
import json
import re
import subprocess


RELEASE = "release.yaml"
VERSION = re.compile(r"\d+\.\d+\.\d+(?:[-+][A-Za-z0-9][A-Za-z0-9.+-]*)?")
UBUNTU = re.compile(r"\d{2}\.\d{2}")
CUDA = re.compile(r"\d+\.\d+\.\d+")


@dataclass
class Components:
    slurm: tuple[str, ...]
    ubuntu: tuple[str, ...]
    cuda: tuple[str, ...]
    pyxis: tuple[str, ...]
    slurm_builds: set[tuple[str, ...]]
    jail_builds: set[tuple[str, ...]]


def mapping(value, location):
    if not isinstance(value, dict):
        raise ValueError(f"{location}: expected a mapping")
    return value


def version_list(value, pattern, location):
    if not isinstance(value, list) or not value:
        raise ValueError(f"{location}: expected a nonempty list of versions")
    for version in value:
        if not isinstance(version, str) or not pattern.fullmatch(version):
            raise ValueError(f"{location}: invalid version {version!r}; expected a version string")
    if len(set(value)) != len(value):
        raise ValueError(f"{location}: duplicate versions")
    return tuple(value)


def build_variants(value, versions, location):
    rows = mapping(value, location).get("variants")
    if not isinstance(rows, list) or not rows:
        raise ValueError(f"{location}.variants: expected a nonempty list of build variants")
    builds = set()
    for index, row in enumerate(rows):
        row_location = f"{location}.variants[{index}]"
        row = mapping(row, row_location)
        for component, supported in versions.items():
            if row.get(component) not in supported:
                raise ValueError(f"{row_location}.{component}: expected a version declared in versions.{component}")
        variant = tuple(row[component] for component in versions)
        if variant in builds:
            raise ValueError(f"{row_location}: duplicate build variant {', '.join(variant)}")
        builds.add(variant)
    return builds


def parse_components(document, location):
    document = mapping(document, location)
    versions = mapping(document.get("versions"), f"{location}.versions")
    slurm = version_list(versions.get("slurm"), VERSION, f"{location}.versions.slurm")
    ubuntu = version_list(versions.get("ubuntu"), UBUNTU, f"{location}.versions.ubuntu")
    cuda = version_list(versions.get("cuda"), CUDA, f"{location}.versions.cuda")
    libs = mapping(versions.get("libs"), f"{location}.versions.libs")
    pyxis = version_list(libs.get("pyxis"), VERSION, f"{location}.versions.libs.pyxis")

    defaults = mapping(document.get("defaults"), f"{location}.defaults")
    default_ubuntu = defaults.get("ubuntu")
    if default_ubuntu not in ubuntu:
        raise ValueError(f"{location}.defaults.ubuntu: expected a version declared in versions.ubuntu")
    default_cuda = mapping(defaults.get("cudaByUbuntu"), f"{location}.defaults.cudaByUbuntu")
    for os_version in ubuntu:
        if default_cuda.get(os_version) not in cuda:
            raise ValueError(f"{location}.defaults.cudaByUbuntu.{os_version}: expected a version declared in versions.cuda")

    bases = mapping(document.get("baseImages"), f"{location}.baseImages")
    slurm_versions = {"slurm": slurm, "ubuntu": ubuntu}
    slurm_builds = build_variants(bases.get("slurm"), slurm_versions, f"{location}.baseImages.slurm")
    jail_builds = build_variants(
        bases.get("slurmTrainingDiag"), {**slurm_versions, "cuda": cuda}, f"{location}.baseImages.slurmTrainingDiag",
    )
    return Components(slurm, ubuntu, cuda, pyxis, slurm_builds, jail_builds)


def command(*args, source=None):
    return subprocess.run(args, input=source, capture_output=True, check=True, text=True).stdout


def read_components(ref):
    location = f"{ref}:{RELEASE}"
    try:
        source = command("git", "show", location)
        document = json.loads(command("yq", "-o=json", "-I=0", ".", "-", source=source))
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        detail = getattr(error, "stderr", None) or str(error)
        raise ValueError(f"{location}: could not read required manifest: {detail.strip()}") from error
    return parse_components(document, location)


def slurm_release_line(version):
    return ".".join(version.split(".", 2)[:2])


def compare(before, after):
    errors = []
    old_slurm_lines = {slurm_release_line(version) for version in before.slurm}
    new_slurm_lines = {slurm_release_line(version) for version in after.slurm}
    for line in sorted(old_slurm_lines - new_slurm_lines):
        errors.append(f"Supported Slurm release line {line} was removed")

    for name, old_versions, new_versions in (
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
        new_variants = {(slurm_release_line(slurm), *components) for slurm, *components in new_builds}
        for slurm, *components in sorted(old_builds):
            if (slurm_release_line(slurm), *components) not in new_variants:
                errors.append(f"Existing {name} build variant was removed: {', '.join([slurm, *components])}")
    return errors


def main(base):
    try:
        errors = compare(read_components(base), read_components("HEAD"))
    except ValueError as error:
        errors = [str(error)]
    for error in errors:
        print(f"::error::{error}")
    if not errors:
        print(f"Component version checks passed against PR base {base}.")
    return int(bool(errors))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("base", help="base commit to compare against HEAD")
    raise SystemExit(main(parser.parse_args().base))
