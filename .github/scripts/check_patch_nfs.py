#!/usr/bin/env python3
"""Compare the NFS chart while allowing server configuration changes."""

from __future__ import annotations

import argparse
import copy
import json
from pathlib import Path
import subprocess
import tempfile
from typing import Any


JSON = dict[str, Any]
ObjectKey = tuple[str, str, str]  # kind, namespace, name

CHART = "helm/nfs-server"
UMBRELLA_VALUES = "helm/soperator-fluxcd/values.yaml"
IMAGE_SOURCES = "images/nfs-server"
SERVER_SETTINGS = {"GRACE_TIME", "LEASE_TIME", "THREADS", "MAX_CONNECTIONS"}


def command(*args: str, stdin: bytes | None = None) -> bytes:
    return subprocess.check_output(args, input=stdin, stderr=subprocess.PIPE)


def error_detail(error: BaseException) -> str:
    if isinstance(error, subprocess.CalledProcessError) and error.stderr:
        return error.stderr.decode(errors="replace").strip()
    return str(error)


def read_yaml(source: bytes) -> list[Any]:
    data = command("yq", "-N", "-o=json", "-I=0", ".", "-", stdin=source)
    return [json.loads(line) for line in data.splitlines()]


def render(root: Path, ref: str, app_version: str, overrides: JSON, monitoring: bool) -> dict[ObjectKey, tuple[JSON, JSON]]:
    profile = "monitoring enabled" if monitoring else "default"
    location = f"{ref}:{CHART} ({profile})"
    args = ["helm", "template", "nfs-server", str(root / CHART), "--namespace", "nfs-system", "--skip-tests"]
    if overrides:
        values = root / "nfs-overrides.json"
        values.write_text(json.dumps(overrides))
        args.extend(["--values", str(values)])
    if monitoring:
        args.extend(["--set", "monitoring.enabled=true,monitoring.serviceMonitor.enabled=true"])

    manifests: dict[ObjectKey, tuple[JSON, JSON]] = {}
    try:
        for obj in read_yaml(command(*args)):
            if obj is None:
                continue
            meta = obj["metadata"]
            identity = (obj["kind"], meta.get("namespace", "nfs-system"), meta["name"])
            if not all(isinstance(part, str) and part for part in identity):
                raise ValueError(f"invalid rendered resource identity {identity}")
            if identity in manifests:
                raise ValueError(f"duplicate rendered resource {identity}")
            manifests[identity] = split_configuration(obj, app_version)
    except (OSError, ValueError, TypeError, KeyError, AttributeError, subprocess.CalledProcessError) as error:
        raise ValueError(f"{location}: could not read rendered resources: {error_detail(error)}") from error

    kinds = {kind for kind, _, _ in manifests}
    required = {"StatefulSet", "Service", "ConfigMap"}
    if monitoring:
        required.add("ServiceMonitor")
    if missing := required - kinds:
        raise ValueError(f"{location}: missing rendered resources: {', '.join(sorted(missing))}")
    if not any(isinstance(settings.get("exports"), str) for _, settings in manifests.values()):
        raise ValueError(f"{location}: missing rendered NFS exports ConfigMap data")
    if not any(isinstance(settings.get("export root"), str) and settings["export root"]
               for _, settings in manifests.values()):
        raise ValueError(f"{location}: missing rendered nfs-server container export mount")
    return manifests


def split_configuration(manifest: JSON, app_version: str) -> tuple[JSON, JSON]:
    obj = copy.deepcopy(manifest)
    settings: JSON = {}
    labels = obj["metadata"].get("labels", {})
    for key in ("helm.sh/chart", "app.kubernetes.io/version"):
        if key in labels:
            labels[key] = "<chart metadata>"

    if obj["kind"] == "ConfigMap" and "exports" in obj.get("data", {}):
        settings["exports"] = obj["data"]["exports"]
        obj["data"]["exports"] = "<server exports>"

    if obj["kind"] == "StatefulSet":
        template = obj["spec"]["template"]
        annotations = template.get("metadata", {}).get("annotations", {})
        if "checksum/exports" in annotations:
            annotations["checksum/exports"] = "<exports checksum>"
        for container in template["spec"]["containers"]:
            if container["name"] != "nfs-server":
                continue
            image = container.get("image")
            if not isinstance(image, str) or not image:
                raise ValueError("expected an image for the rendered nfs-server container")
            repository, separator, tag = image.rpartition(":")
            if separator and "@" not in repository and tag == app_version:
                container["image"] = f"{repository}:<release version>"
            environment = container.get("env", [])
            if not isinstance(environment, list):
                raise ValueError("expected an env list for the rendered nfs-server container")
            server_environment = []
            protected_environment = []
            for variable in environment:
                if (
                    variable["name"] in SERVER_SETTINGS
                    and variable.keys() == {"name", "value"}
                    and isinstance(variable["value"], str)
                ):
                    server_environment.append(variable)
                else:
                    protected_environment.append(variable)
            if server_environment:
                settings["env"] = server_environment
            if protected_environment:
                container["env"] = protected_environment
            else:
                container.pop("env", None)
            for mount in container.get("volumeMounts", []):
                if mount["name"] == "nfs-storage" and "mountPath" in mount:
                    settings["export root"] = mount["mountPath"]
                    mount["mountPath"] = "<server export root>"
    return obj, settings


def read_required_file(ref: str, path: str) -> bytes:
    location = f"{ref}:{path}"
    try:
        return command("git", "show", location)
    except (OSError, subprocess.CalledProcessError) as error:
        raise ValueError(f"{location}: could not read required input: {error_detail(error)}") from error


def read_yaml_mapping(source: bytes, location: str) -> JSON:
    try:
        documents = read_yaml(source)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        raise ValueError(f"{location}: could not parse YAML: {error_detail(error)}") from error
    if len(documents) != 1 or not isinstance(documents[0], dict):
        raise ValueError(f"{location}: expected one YAML mapping")
    return documents[0]


def nfs_overrides(source: bytes, location: str) -> JSON:
    nfs = read_yaml_mapping(source, location).get("nfsServer")
    if not isinstance(nfs, dict):
        raise ValueError(f"{location}: expected an nfsServer mapping")
    if "values" not in nfs:
        raise ValueError(f"{location}: expected nfsServer.values")
    if nfs.get("valuesFrom") != []:
        raise ValueError(f"{location}: expected an empty nfsServer.valuesFrom list, external values are unsupported")
    overrides = nfs["values"]
    if overrides is not None and not isinstance(overrides, dict):
        raise ValueError(f"{location}: expected nfsServer.values to be a mapping or null")
    return overrides or {}


def snapshot(ref: str, root: Path) -> tuple[str, JSON]:
    try:
        archive = command("git", "archive", ref, CHART)
        command("tar", "-xf", "-", "-C", str(root), stdin=archive)
    except (OSError, subprocess.CalledProcessError) as error:
        raise ValueError(f"{ref}:{CHART}: could not read required chart: {error_detail(error)}") from error
    for filename in ("Chart.yaml", "values.yaml"):
        if not (root / CHART / filename).is_file():
            raise ValueError(f"{ref}:{CHART}/{filename}: missing required chart file")

    paths = command("git", "ls-tree", "-r", "--name-only", "-z", ref, "--", IMAGE_SOURCES)
    if not any(path and not path.endswith(b".md") for path in paths.split(b"\0")):
        raise ValueError(f"{ref}:{IMAGE_SOURCES}: no tracked NFS image sources")

    chart_path = f"{CHART}/Chart.yaml"
    location = f"{ref}:{chart_path}"
    app_version = read_yaml_mapping((root / chart_path).read_bytes(), location).get("appVersion")
    if not isinstance(app_version, str) or not app_version.strip():
        raise ValueError(f"{location}: expected a nonempty string appVersion")
    overrides = nfs_overrides(read_required_file(ref, UMBRELLA_VALUES), f"{ref}:{UMBRELLA_VALUES}")
    return app_version, overrides


def check(baseline: str) -> int:
    with tempfile.TemporaryDirectory(prefix="patch-policy-nfs-") as workdir:
        directory = Path(workdir)
        old, new = directory / "released", directory / "candidate"
        old.mkdir()
        new.mkdir()
        old_app_version, old_overrides = snapshot(baseline, old)
        new_app_version, new_overrides = snapshot("HEAD", new)
        errors: set[str] = set()
        review: set[str] = set()
        for profile, monitoring in (("default", False), ("monitoring enabled", True)):
            before = render(old, baseline, old_app_version, old_overrides, monitoring)
            after = render(new, "HEAD", new_app_version, new_overrides, monitoring)
            for identity in before.keys() | after.keys():
                label = f"{identity[0]} {identity[1]}/{identity[2]} ({profile})"
                if identity not in before or identity not in after:
                    errors.add(f"{label} was added or removed")
                elif before[identity][0] != after[identity][0]:
                    errors.add(f"{label} changed outside server settings")
                elif before[identity][1] != after[identity][1]:
                    review.add(label)

    source_changes = command(
        "git", "diff", "--name-only", baseline, "HEAD", "--",
        IMAGE_SOURCES, f"{CHART}/values.schema.json", ":(exclude)**/*.md",
    ).decode().splitlines()
    if review or source_changes:
        print("::warning::Review compatibility with the previous NFS client configuration.")
        for item in sorted(review | set(source_changes)):
            print(f"  {item}")
    if errors:
        print("::error::Patch releases must preserve NFS resources outside server configuration.")
        for error in sorted(errors):
            print(f"  {error}")
        return 1
    print(f"NFS resource checks passed against {baseline}.")
    return 0


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", help="release tag or HEAD for self-validation")
    args = parser.parse_args()
    try:
        raise SystemExit(check(args.baseline))
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"::error::Could not compare NFS inputs: {error_detail(error)}")
        raise SystemExit(1) from None
