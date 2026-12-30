#!/usr/bin/env python3
"""Compare checked-in Helm charts with a Git revision."""

from __future__ import annotations

import hashlib
import json
import subprocess
import sys
import tempfile
from collections.abc import Iterator
from copy import deepcopy
from pathlib import Path
from typing import Any, Union


JSON = dict[str, Any]
ObjectKey = tuple[str, str, str]  # kind, namespace, name
Objects = dict[ObjectKey, JSON]
Settings = dict[str, Union[bool, str]]

NAMESPACE = "flux-system"
UMBRELLA = "soperator-fluxcd"
BOOTSTRAP = "soperator-fluxcd-bootstrap"
STORAGE = "slurm-cluster-storage"
SLURM_CLUSTER = "slurm-cluster"
REQUIRED_CHARTS = (UMBRELLA, BOOTSTRAP, STORAGE, SLURM_CLUSTER)
SOURCE_KINDS = {"HelmRepository", "OCIRepository", "GitRepository", "Bucket", "HelmChart"}
KEEP = "helm.sh/resource-policy"
OPTIONAL_FLAGS = ("nodesets.enabled", "notifier.enabled", "tailscale.enabled")


def field(obj: Any, *path: str) -> Any:
    for key in path:
        if not isinstance(obj, dict):
            return None
        obj = obj.get(key)
    return obj


def yaml_docs(content: str) -> list[Any]:
    output = subprocess.run(
        ["yq", "eval-all", "-o=json", "-I=0", ".", "-"],
        input=content, capture_output=True, check=True, text=True,
    ).stdout
    return [doc for line in output.splitlines() if (doc := json.loads(line)) is not None]


def yaml_file(path: Path) -> JSON:
    try:
        docs = yaml_docs(path.read_text())
    except subprocess.CalledProcessError as error:
        raise ValueError(f"{path}: invalid YAML: {error.stderr.strip()}") from error
    if len(docs) != 1 or not isinstance(docs[0], dict):
        raise ValueError(f"{path}: expected one YAML mapping")
    return docs[0]


def snapshot(revision: str, dest: Path) -> None:
    dest.mkdir()
    try:
        archive = subprocess.check_output(["git", "archive", revision, "helm"], stderr=subprocess.PIPE)
        subprocess.run(["tar", "-xf", "-", "-C", str(dest)], input=archive, check=True)
    except subprocess.CalledProcessError as error:
        detail = error.stderr.decode(errors="replace").strip() if error.stderr else str(error)
        raise ValueError(f"{revision}: read required helm/ inputs: {detail}") from error


def chart_inventory(root: Path) -> dict[str, JSON]:
    charts = {}
    for path in sorted(root.glob("helm/*/Chart.yaml")):
        chart = yaml_file(path)
        if not all(isinstance(chart.get(key), str) and chart[key] for key in ("name", "version")):
            raise ValueError(f"{path}: expected nonempty chart name and version")
        charts[path.parent.name] = chart
    for name in REQUIRED_CHARTS:
        path = root / "helm" / name
        if name not in charts:
            raise ValueError(f"{root.name}: required Helm chart {path.relative_to(root)} is missing")
        yaml_file(path / "values.yaml")
        if not any(template.is_file() and template.suffix in (".yaml", ".yml")
                   for template in (path / "templates").rglob("*")):
            raise ValueError(f"{root.name}: no YAML templates found in helm/{name}/templates")
    return charts


def without_synced_versions(value: JSON, version: str, *keys: str) -> JSON:
    result = dict(value)
    for key in keys:
        if key in result and str(result[key]) == version:
            del result[key]
    return result


def frozen_files(root: Path, chart: str, umbrella_version: str) -> dict[Path, JSON | bytes]:
    directory = root / "helm" / chart
    files: dict[Path, JSON | bytes] = {}
    for path in sorted(directory.rglob("*")):
        relative = path.relative_to(directory)
        if not path.is_file() or "tests" in relative.parts or path.suffix == ".md":
            continue
        value: JSON | bytes
        if relative == Path("Chart.yaml"):
            value = without_synced_versions(yaml_file(path), umbrella_version, "version", "appVersion")
        elif relative == Path("values.yaml"):
            value = yaml_file(path)
            if chart == BOOTSTRAP and field(value, "helmRelease", "chart") is not None:
                release = value["helmRelease"]
                release["chart"] = without_synced_versions(release["chart"], umbrella_version, "version")
        else:
            value = path.read_bytes()
        files[relative] = value
    return files


def identity(obj: JSON) -> ObjectKey:
    kind, name = field(obj, "kind"), field(obj, "metadata", "name")
    namespace = field(obj, "metadata", "namespace") or NAMESPACE
    if not all(isinstance(value, str) and value for value in (kind, namespace, name)):
        raise ValueError("rendered chart object lacks a valid kind or metadata name/namespace")
    return kind, namespace, name


def render_chart(root: Path, chart: str, namespace: str, settings: Settings) -> list[Any]:
    command = ["helm", "template", chart, str(root / "helm" / chart),
               "--namespace", namespace, "--is-upgrade"]
    for path, value in settings.items():
        command.extend(["--set-string" if isinstance(value, str) else "--set", f"{path}={value}"])
    return yaml_docs(subprocess.run(command, capture_output=True, check=True, text=True).stdout)


def render(root: Path, settings: Settings, storage_chart: str) -> Objects:
    objects: Objects = {}
    for obj in render_chart(root, UMBRELLA, NAMESPACE, settings):
        key = identity(obj)
        if key in objects:
            raise ValueError(f"duplicate rendered object: {'/'.join(key)}")
        objects[key] = obj
    releases: dict[ObjectKey, Any] = {key: obj.get("spec") for key, obj in objects.items() if key[0] == "HelmRelease"}
    if not releases or any(not isinstance(spec, dict) or not spec for spec in releases.values()):
        raise ValueError(f"{root.name}: umbrella chart must render HelmReleases with valid specs")
    sources = [obj.get("spec") for key, obj in objects.items() if key[0] in SOURCE_KINDS]
    if not sources or any(not isinstance(spec, dict) or not spec for spec in sources):
        raise ValueError(f"{root.name}: umbrella chart must render recognized Helm sources with valid specs")
    if not any(field(spec, "chart", "spec", "chart") == storage_chart for spec in releases.values()):
        raise ValueError(f"{root.name}: umbrella chart rendered no storage HelmRelease for {storage_chart}")
    namespace_owners = {key: spec for key, spec in releases.items() if key[2].endswith("-ns")}
    if not namespace_owners or not any(
        managed_namespaces(spec, key[1], objects) for key, spec in namespace_owners.items()
    ):
        raise ValueError(f"{root.name}: umbrella chart rendered no identifiable HelmRelease managing namespaces")
    return objects


def bundled_script_keys(root: Path) -> set[str]:
    keys: set[str] = set()
    for obj in render_chart(root, SLURM_CLUSTER, "soperator", {}):
        kind, _, name = identity(obj)
        if kind != "ConfigMap" or not name.endswith("-slurm-scripts"):
            continue
        data = obj.get("data")
        if not isinstance(data, dict):
            raise ValueError(f"{root.name}: script ConfigMap {name} has no valid data map")
        keys.update(data.keys() - {"checks.json"})
    if not keys:
        raise ValueError(f"{root.name}: Slurm chart rendered no bundled script keys")
    return keys


def helm_identity(spec: JSON, namespace: str, name: str) -> JSON:
    target = spec.get("targetNamespace") or namespace
    release = spec.get("releaseName")
    if not release:
        # Flux hashes derived names longer than Helm's limit.
        release = f"{spec['targetNamespace']}-{name}" if spec.get("targetNamespace") else name
        if len(release) > 53:
            release = f"{release[:40]}-{hashlib.sha256(release.encode()).hexdigest()[:12]}"
    return {
        "releaseName": release,
        "targetNamespace": target,
        "storageNamespace": spec.get("storageNamespace") or namespace,
        "kubeConfig": spec.get("kubeConfig"),
        "chart name": field(spec, "chart", "spec", "chart"),
    }


def source_reference(spec: JSON, key: str, namespace: str) -> JSON | None:
    source = spec.get("chartRef") if key == "chartRef" else field(spec, "chart", "spec", "sourceRef")
    return {**source, "namespace": source.get("namespace") or namespace} if source else None


def dependencies(spec: JSON, namespace: str) -> set[tuple[str, str, str]]:
    return {
        (dep.get("namespace") or namespace, dep["name"], dep.get("readyExpr") or "")
        for dep in spec.get("dependsOn") or []
    }


def uninstall_attempts(spec: JSON, action: str) -> float:
    config = spec.get(action) or {}
    remediation = config.get("remediation") or {}
    if field(config, "strategy", "name") == "RetryOnFailure":
        return 0
    if action == "upgrade" and remediation.get("strategy") != "uninstall":
        return 0
    retries: int = remediation.get("retries") or 0
    if retries < 0:
        return float("inf")
    remediate_last = remediation.get("remediateLastFailure", action == "upgrade" and retries > 0)
    return retries + bool(remediate_last)


def destructive_changes(old: JSON, new: JSON) -> Iterator[str]:
    for action, option in (("install", "replace"), ("upgrade", "force"), ("rollback", "force")):
        if field(new, action, option) is True and field(old, action, option) is not True:
            yield f"{action}.{option}"
    for action in ("install", "upgrade"):
        if uninstall_attempts(new, action) > uninstall_attempts(old, action):
            yield f"{action}.remediation increases possible uninstalls"


def managed_namespaces(spec: JSON, namespace: str, objects: Objects) -> set[str]:
    resources: Any = []
    for ref in spec.get("valuesFrom") or []:
        obj = objects.get((ref["kind"], namespace, ref["name"]))
        payload = field(obj, "data", ref.get("valuesKey", "values.yaml"))
        if not payload:
            continue
        docs = yaml_docs(payload)
        if len(docs) != 1:
            continue
        target = ref.get("targetPath")
        if target == "resources":
            resources = docs[0]
        elif not target and isinstance(docs[0], dict):
            resources = docs[0].get("resources", resources)
    # The pinned helm-controller merges inline values last for top-level keys.
    values = spec.get("values") or {}
    resources = values.get("resources", resources)
    if resources is not None and not isinstance(resources, list):
        raise ValueError(f"{namespace}: expected a resource list for managed namespaces")
    return {
        resource["metadata"]["name"] for resource in resources or []
        if isinstance(resource, dict) and resource.get("kind") == "Namespace"
    }


def storage_spec(spec: JSON, version: str) -> JSON:
    spec = deepcopy(spec)
    chart = field(spec, "chart", "spec")
    if chart is not None:
        spec["chart"]["spec"] = without_synced_versions(chart, version, "version")
    return spec


def compare_objects(
    before: Objects, after: Objects, storage_chart: str, before_storage_version: str, after_storage_version: str,
) -> tuple[list[str], list[str]]:
    failures: list[str] = []
    warnings: list[str] = []
    existing_releases = {key[1:] for key in before if key[0] == "HelmRelease"}
    for key in before:
        if key[0] == "HelmRelease":
            existing_releases.update(
                dep[:2] for dep in dependencies(before[key]["spec"], key[1])
            )
    for key, old in before.items():
        kind, namespace, name = key
        label = f"{kind} {namespace}/{name}"
        new = after.get(key)
        if field(old, "metadata", "annotations", KEEP) == "keep" and field(new, "metadata", "annotations", KEEP) != "keep":
            failures.append(f"{label} lost the resource retention annotation")
        if kind in SOURCE_KINDS and field(old, "spec") != field(new, "spec"):
            failures.append(f"{label} source changed or was removed")
        if kind == "Namespace" and new is None:
            failures.append(f"{label} disappeared")
        if kind != "HelmRelease":
            continue
        if new is None:
            failures.append(f"{label} disappeared")
            continue
        old_spec = old["spec"]
        new_spec = new["spec"]
        old_identity = helm_identity(old_spec, namespace, name)
        new_identity = helm_identity(new_spec, namespace, name)
        for property_name in old_identity:
            if old_identity[property_name] != new_identity[property_name]:
                failures.append(f"{label} changed {property_name}")
        for ref in ("chartRef", "sourceRef"):
            if source_reference(old_spec, ref, namespace) != source_reference(new_spec, ref, namespace):
                failures.append(f"{label} changed its chart {ref}")
        if new_spec.get("suspend") and not old_spec.get("suspend"):
            failures.append(f"{label} was suspended")
        old_deps = {dep for dep in dependencies(old_spec, namespace) if dep[:2] in existing_releases}
        new_deps = {dep for dep in dependencies(new_spec, namespace) if dep[:2] in existing_releases}
        if old_deps != new_deps:
            failures.append(f"{label} changed dependencies on existing releases")
        for setting in destructive_changes(old_spec, new_spec):
            failures.append(f"{label} enabled a destructive setting: {setting}")
        if old_identity["chart name"] == "raw" or name.endswith("-ns"):
            removed = managed_namespaces(old_spec, namespace, before) - managed_namespaces(new_spec, namespace, after)
            for managed in sorted(removed):
                failures.append(f"{label} stopped managing namespace {managed}")
        if old_identity["chart name"] == storage_chart:
            if storage_spec(old_spec, before_storage_version) != storage_spec(new_spec, after_storage_version):
                failures.append(f"{label} changed the cluster storage release")
        if old_spec.get("postRenderers") != new_spec.get("postRenderers"):
            warnings.append(f"{label} post-renderers changed. Review effects on existing resources.")

    for kind, namespace, name in sorted(after.keys() - before.keys()):
        if kind in SOURCE_KINDS:
            failures.append(f"{kind} {namespace}/{name} introduced a new chart source")
    return failures, warnings


def compare_charts(before: Path, after: Path) -> tuple[list[str], list[str]]:
    old_charts = chart_inventory(before)
    new_charts = chart_inventory(after)
    failures: list[str] = []
    warnings: list[str] = []
    for name, old in old_charts.items():
        new = new_charts.get(name)
        if new is None or old["name"] != new["name"]:
            failures.append(f"Shipped chart {name} disappeared or was renamed")
            continue
        old_sources = {(dep["name"], dep.get("repository")) for dep in old.get("dependencies", [])}
        new_sources = {(dep["name"], dep.get("repository")) for dep in new.get("dependencies", [])}
        if old_sources != new_sources:
            failures.append(f"Chart {name} changed dependency sources")

    for chart in (BOOTSTRAP, STORAGE):
        old_files, new_files = (
            frozen_files(root, chart, charts[UMBRELLA]["version"])
            for root, charts in ((before, old_charts), (after, new_charts))
        )
        for relative in sorted(old_files.keys() | new_files.keys()):
            if old_files.get(relative) != new_files.get(relative):
                failures.append(f"Protected chart file changed: helm/{chart}/{relative}")

    old_values = yaml_file(before / "helm" / UMBRELLA / "values.yaml")
    new_values = yaml_file(after / "helm" / UMBRELLA / "values.yaml")
    storage_defaults = []
    for root, values in ((before, old_values), (after, new_values)):
        defaults = field(values, "slurmCluster", "slurmClusterStorage")
        if not isinstance(defaults, dict) or not defaults:
            raise ValueError(f"{root.name}: umbrella chart has no recognized cluster storage defaults")
        storage_defaults.append(defaults)
        for flag in OPTIONAL_FLAGS:
            if not isinstance(field(values, *flag.split(".")), bool):
                raise ValueError(f"{root.name}: helm/{UMBRELLA}/values.yaml: expected boolean {flag}")
    if storage_defaults[0] != storage_defaults[1]:
        failures.append("The umbrella chart changed cluster storage defaults")

    optional: Settings = {flag: True for flag in OPTIONAL_FLAGS}
    optional["notifier.values.slack.webhookUrl"] = "https://example.invalid/webhook"
    profiles: list[tuple[str, Settings]] = [("defaults", {}), ("optional components", optional)]
    old_storage = old_charts[STORAGE]
    new_storage = new_charts[STORAGE]
    for profile, settings in profiles:
        errors, notices = compare_objects(
            render(before, settings, old_storage["name"]), render(after, settings, new_storage["name"]),
            old_storage["name"], old_storage["version"], new_storage["version"],
        )
        failures.extend(f"[{profile}] {error}" for error in errors)
        warnings.extend(f"[{profile}] {warning}" for warning in notices)
    for script in sorted(bundled_script_keys(before) - bundled_script_keys(after)):
        failures.append(f"The Slurm chart stopped publishing bundled script {script}")
    return failures, warnings


def main(baseline: str) -> int:
    with tempfile.TemporaryDirectory(prefix="soperator-patch-helm-") as directory:
        before = Path(directory) / "baseline"
        after = Path(directory) / "candidate"
        snapshot(baseline, before)
        snapshot("HEAD", after)
        failures, warnings = compare_charts(before, after)
    for warning in warnings:
        print(f"::warning::{warning}")
    for failure in failures:
        print(f"::error::{failure}")
    if not failures:
        print(f"Helm chart and Flux release checks passed against {baseline}.")
    return int(bool(failures))


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("usage: check_patch_helm.py BASELINE_REF")
    try:
        sys.exit(main(sys.argv[1]))
    except (AttributeError, KeyError, OSError, TypeError, ValueError, subprocess.CalledProcessError) as error:
        print(f"::error::Could not compare Helm charts against {sys.argv[1]}: {getattr(error, 'stderr', None) or error}")
        sys.exit(1)
