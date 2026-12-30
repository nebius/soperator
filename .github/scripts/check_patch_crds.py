#!/usr/bin/env python3

from __future__ import annotations

import argparse
import json
import subprocess
import sys
from collections.abc import Iterable
from pathlib import PurePosixPath
from typing import Any


JSON = dict[str, Any]

CHART_DIRECTORIES = ("helm/soperator-crds/templates", "helm/soperator/crds")
GENERATOR_ANNOTATION = "controller-gen.kubebuilder.io/version"


def git(*args: str) -> bytes:
    return subprocess.check_output(["git", *args])


def validate_schema(schema: object, location: str) -> None:
    if not isinstance(schema, dict):
        raise ValueError(f"{location} must be a mapping")

    required = schema.get("required", [])
    if not isinstance(required, list) or not all(isinstance(name, str) for name in required):
        raise ValueError(f"{location}.required must be a list of field names")

    properties = schema.get("properties", {})
    if not isinstance(properties, dict):
        raise ValueError(f"{location}.properties must be a mapping")
    for name, child in properties.items():
        validate_schema(child, f"{location}.properties[{name!r}]")

    if "items" in schema:
        validate_schema(schema["items"], f"{location}.items")
    if "additionalProperties" in schema and not isinstance(schema["additionalProperties"], bool):
        validate_schema(schema["additionalProperties"], f"{location}.additionalProperties")


def validate_crd(crd: object, source: str) -> str:
    if not isinstance(crd, dict):
        raise ValueError(f"{source} contains a CRD that is not a mapping")
    metadata = crd.get("metadata")
    name = metadata.get("name") if isinstance(metadata, dict) else None
    if not isinstance(name, str) or not name.strip():
        raise ValueError(f"{source} contains a CRD without a name")
    location = f"{source} CRD {name!r}"

    spec = crd.get("spec")
    versions = spec.get("versions") if isinstance(spec, dict) else None
    if not isinstance(versions, list) or not versions:
        raise ValueError(f"{location} must define a nonempty spec.versions list")

    names = set()
    for version in versions:
        version_name = version.get("name") if isinstance(version, dict) else None
        if not isinstance(version_name, str) or not version_name.strip():
            raise ValueError(f"{location} contains an unnamed version")
        if version_name in names:
            raise ValueError(f"{location} duplicates version {version_name!r}")
        names.add(version_name)

        version_path = f"{location}.spec.versions[{version_name!r}]"
        schema = version.get("schema")
        openapi = schema.get("openAPIV3Schema") if isinstance(schema, dict) else None
        if not isinstance(openapi, dict) or not openapi:
            raise ValueError(f"{version_path} must define a nonempty schema.openAPIV3Schema mapping")
        validate_schema(openapi, f"{version_path}.schema.openAPIV3Schema")

    return name


def load_crds(revision: str, directory: str) -> dict[str, JSON]:
    manifests = {}
    paths = git("ls-tree", "-r", "--name-only", "-z", revision, "--", f"{directory}/")
    for path in paths.decode().split("\0"):
        if PurePosixPath(path).suffix not in (".yaml", ".yml"):
            continue
        source = f"{revision}:{path}"
        try:
            data = subprocess.check_output(
                ["yq", "-N", "-o=json", "-I=0", 'select(.kind == "CustomResourceDefinition")', "-"],
                input=git("show", source),
            )
            documents = [json.loads(line) for line in data.splitlines()]
        except (subprocess.CalledProcessError, json.JSONDecodeError) as error:
            raise ValueError(f"{source} could not be read as CRD YAML") from error

        for crd in documents:
            name = validate_crd(crd, source)
            if name in manifests:
                raise ValueError(f"{source} duplicates CRD {name!r} in {directory}")
            manifests[name] = crd
    if not manifests:
        raise ValueError(f"{revision}:{directory} contains no usable standalone CRDs")
    return manifests


def same_value(left: object, right: object) -> bool:
    return json.dumps(left, sort_keys=True) == json.dumps(right, sort_keys=True)


def compare_fields(before: JSON, after: JSON, path: str, issues: list[str], *, skip: Iterable[str] = ()) -> None:
    for key in sorted((before.keys() | after.keys()) - set(skip)):
        if key not in after:
            issues.append(f"{path}.{key}: removed")
        elif key not in before:
            issues.append(f"{path}.{key}: added")
        elif not same_value(before[key], after[key]):
            issues.append(f"{path}.{key}: changed")


def compare_schema(before: Any, after: Any, path: str, issues: list[str]) -> None:
    if not isinstance(before, dict) or not isinstance(after, dict):
        if not same_value(before, after):
            issues.append(f"{path}: changed")
        return

    children = ("items", "additionalProperties")
    compare_fields(
        before, after, path, issues, skip=("default", "properties", "required", *children)
    )
    if set(before.get("required", [])) != set(after.get("required", [])):
        issues.append(f"{path}.required: required fields changed")

    before_properties = before.get("properties", {})
    after_properties = after.get("properties", {})
    for name in sorted(before_properties):
        property_path = f"{path}.properties[{name!r}]"
        if name not in after_properties:
            issues.append(f"{property_path}: removed")
        else:
            compare_schema(before_properties[name], after_properties[name], property_path, issues)

    for key in children:
        if key in before or key in after:
            compare_schema(before.get(key), after.get(key), f"{path}.{key}", issues)


def crd_versions(crd: JSON) -> dict[str, JSON]:
    return {version["name"]: version for version in crd["spec"]["versions"]}


def schema_without_descriptions(schema: Any) -> Any:
    if not isinstance(schema, dict):
        return schema

    # Descend only through schema keywords. Literal values such as enums may also contain this key.
    result = {}
    for key, value in schema.items():
        if key == "description":
            continue
        if key in ("properties", "patternProperties", "definitions", "dependencies") and isinstance(value, dict):
            value = {name: schema_without_descriptions(child) for name, child in value.items()}
        elif key in ("items", "allOf", "anyOf", "oneOf") and isinstance(value, list):
            value = [schema_without_descriptions(child) for child in value]
        elif key in ("items", "additionalProperties", "additionalItems", "not") and isinstance(value, dict):
            value = schema_without_descriptions(value)
        result[key] = value
    return result


def metadata_without_generator_annotation(metadata: JSON) -> JSON:
    result = metadata.copy()
    annotations = result.get("annotations")
    if isinstance(annotations, dict):
        remaining = {key: value for key, value in annotations.items() if key != GENERATOR_ANNOTATION}
        if remaining:
            result["annotations"] = remaining
        else:
            del result["annotations"]
    return result


def compare_crd(before: JSON, after: JSON, issues: list[str]) -> None:
    compare_fields(before, after, "CRD", issues, skip=("spec", "metadata"))
    compare_fields(
        metadata_without_generator_annotation(before["metadata"]),
        metadata_without_generator_annotation(after["metadata"]),
        "metadata",
        issues,
    )
    compare_fields(before["spec"], after["spec"], "spec", issues, skip=("versions",))
    prior_versions = crd_versions(before)
    current_versions = crd_versions(after)

    for name in sorted(prior_versions.keys() - current_versions.keys()):
        issues.append(f"spec.versions[{name!r}]: removed")
    for name in sorted(current_versions.keys() - prior_versions.keys()):
        issues.append(f"spec.versions[{name!r}]: added")
    for name in sorted(prior_versions.keys() & current_versions.keys()):
        path = f"spec.versions[{name!r}]"
        prior = prior_versions[name]
        current = current_versions[name]
        compare_fields(prior, current, path, issues, skip=("schema",))
        prior_schema = prior.get("schema", {})
        current_schema = current.get("schema", {})
        compare_fields(prior_schema, current_schema, f"{path}.schema", issues, skip=("openAPIV3Schema",))
        compare_schema(
            schema_without_descriptions(prior_schema.get("openAPIV3Schema")),
            schema_without_descriptions(current_schema.get("openAPIV3Schema")),
            f"{path}.schema.openAPIV3Schema",
            issues,
        )


def main() -> int:
    parser = argparse.ArgumentParser(description="Check shipped CRDs against a Git revision.")
    parser.add_argument("baseline", help="release tag or HEAD for self-validation")
    args = parser.parse_args()

    failures = []
    try:
        for directory in CHART_DIRECTORIES:
            released = load_crds(args.baseline, directory)
            candidate = load_crds("HEAD", directory)
            for name in sorted(released):
                issues: list[str] = []
                if name in candidate:
                    compare_crd(released[name], candidate[name], issues)
                else:
                    issues.append("CRD removed")
                if issues:
                    failures.append((directory, name, issues))
    except (subprocess.CalledProcessError, OSError, TypeError, ValueError, KeyError) as error:
        print(f"Could not compare shipped CRDs: {error}", file=sys.stderr)
        return 1

    if failures:
        print("::error::Patch releases may add CRDs, add optional fields, and change field defaults.")
        for directory, name, issues in failures:
            print(f"{directory} / {name!r}")
            for issue in issues:
                print(f"  {issue}")
        return 1

    print(f"Shipped CRDs satisfy the patch rules compared with {args.baseline}.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
