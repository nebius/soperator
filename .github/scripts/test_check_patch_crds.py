import copy
import json
import subprocess
import unittest
from unittest.mock import patch

from check_patch_crds import compare_crd, load_crds


def existing_crd():
    schema = {
        "type": "object",
        "properties": {
            "workers": {
                "type": "array",
                "items": {
                    "type": "object",
                    "properties": {"name": {"type": "string"}, "replicas": {"type": "integer", "default": 1}},
                    "required": ["name"],
                },
            },
            "pools": {
                "type": "object",
                "additionalProperties": {"type": "object", "properties": {"label": {"type": "string"}}},
            },
        },
    }
    return {
        "apiVersion": "apiextensions.k8s.io/v1",
        "kind": "CustomResourceDefinition",
        "metadata": {"name": "clusters.example.com"},
        "spec": {
            "versions": [
                {"name": "v1", "served": True, "storage": True, "schema": {"openAPIV3Schema": schema}},
            ],
        },
    }


def schema(crd):
    return crd["spec"]["versions"][0]["schema"]["openAPIV3Schema"]


def properties(crd):
    return schema(crd)["properties"]


class ShippedCRDTest(unittest.TestCase):
    def setUp(self):
        self.baseline = existing_crd()
        self.candidate = copy.deepcopy(self.baseline)

    def changes(self):
        issues = []
        compare_crd(self.baseline, self.candidate, issues)
        return issues

    def test_accepts_defaults_and_optional_fields_in_existing_list_and_map_items(self):
        spec = properties(self.candidate)
        spec["workers"]["items"]["properties"]["replicas"]["default"] = 2
        spec["pools"]["additionalProperties"]["properties"]["settings"] = {
            "type": "object",
            "properties": {"value": {"type": "string"}},
            "required": ["value"],
        }
        self.assertEqual(self.changes(), [])

    def test_accepts_descriptions_in_schema_nodes_including_validation_branches(self):
        baseline = schema(self.baseline)
        baseline["description"] = "Cluster definiton"
        baseline["properties"]["workers"]["items"]["anyOf"] = [
            {"properties": {"name": {"minLength": 1, "description": "Worker naem"}}},
        ]
        self.candidate = copy.deepcopy(self.baseline)
        candidate = schema(self.candidate)
        candidate["description"] = "Cluster definition"
        candidate["properties"]["workers"]["items"]["anyOf"][0]["properties"]["name"]["description"] = "Worker name"
        candidate["properties"]["pools"]["additionalProperties"]["description"] = "Pool settings"

        self.assertEqual(self.changes(), [])

    def test_still_checks_fields_and_enum_literals_named_description_and_constraints(self):
        baseline = properties(self.baseline)
        baseline["description"] = {"type": "string"}
        baseline["workers"]["items"]["anyOf"] = [
            {"properties": {"name": {"minLength": 1}}},
        ]
        baseline["setting"] = {"type": "object", "enum": [{"description": "original"}]}
        self.candidate = copy.deepcopy(self.baseline)
        candidate = properties(self.candidate)
        del candidate["description"]
        candidate["workers"]["items"]["anyOf"][0]["properties"]["name"]["minLength"] = 2
        candidate["setting"]["enum"] = [{"description": "different"}]

        changes = "\n".join(self.changes())
        self.assertIn("properties['description']: removed", changes)
        self.assertIn("properties['workers'].items.anyOf: changed", changes)
        self.assertIn("properties['setting'].enum: changed", changes)

    def test_accepts_only_the_generator_version_annotation_change(self):
        self.baseline["metadata"]["annotations"] = {
            "controller-gen.kubebuilder.io/version": "v0.20.0",
            "example.com/retention": "keep",
        }
        self.candidate = copy.deepcopy(self.baseline)
        self.candidate["metadata"]["annotations"]["controller-gen.kubebuilder.io/version"] = "v0.21.0"
        self.assertEqual(self.changes(), [])

        self.candidate["metadata"]["annotations"].pop("example.com/retention")
        self.candidate["metadata"]["labels"] = {"example.com/role": "worker"}
        self.assertEqual(self.changes(), ["metadata.annotations: removed", "metadata.labels: added"])

    def test_treats_a_generator_only_annotation_map_as_empty(self):
        self.baseline["metadata"]["annotations"] = {"controller-gen.kubebuilder.io/version": "v0.20.0"}
        self.assertEqual(self.changes(), [])

        self.candidate["metadata"]["annotations"] = {}
        self.assertEqual(self.changes(), [])

    def test_rejects_making_a_field_required_inside_an_existing_list_item(self):
        item = properties(self.candidate)["workers"]["items"]
        item["properties"]["zone"] = {"type": "string"}
        item["required"].append("zone")

        self.assertEqual(len(self.changes()), 1)
        self.assertIn("properties['workers'].items.required: required fields changed", self.changes()[0])

    def test_rejects_making_an_existing_required_field_optional(self):
        item = properties(self.candidate)["workers"]["items"]
        del item["required"]

        self.assertEqual(len(self.changes()), 1)
        self.assertIn("properties['workers'].items.required: required fields changed", self.changes()[0])

    def test_rejects_removing_fields_and_changing_validation_inside_a_map_item(self):
        item = properties(self.candidate)["pools"]["additionalProperties"]["properties"]
        item["label"]["maxLength"] = 10
        del properties(self.candidate)["workers"]

        self.assertEqual(len(self.changes()), 2)
        changes = "\n".join(self.changes())
        self.assertIn("properties['pools'].additionalProperties.properties['label'].maxLength: added", changes)
        self.assertIn("properties['workers']: removed", changes)

    def test_rejects_changing_serving_flags_and_adding_versions(self):
        versions = self.candidate["spec"]["versions"]
        versions[0]["served"] = False
        versions.append({"name": "v2", "served": True, "storage": False})

        self.assertEqual(
            self.changes(),
            ["spec.versions['v2']: added", "spec.versions['v1'].served: changed"],
        )


class LoadShippedCRDsTest(unittest.TestCase):
    directory = "helm/soperator/crds"
    manifest_path = f"{directory}/definitions.yaml"

    @patch("check_patch_crds.git", return_value=b"")
    def test_missing_manifest_directory_names_the_revision_and_path(self, git):
        for revision in ("refs/tags/5.0.0", "HEAD"):
            with self.subTest(revision=revision):
                with self.assertRaisesRegex(ValueError, f"{revision}:{self.directory} contains no usable standalone CRDs"):
                    load_crds(revision, self.directory)

    def test_rejects_malformed_new_crds_alongside_existing_definitions(self):
        existing = existing_crd()
        for broken, expected_error in (
            ({"metadata": []}, "contains a CRD without a name"),
            ({"spec": []}, "must define a nonempty spec.versions list"),
            ({"spec": {"versions": [{"name": "v1"}]}}, "must define a nonempty schema.openAPIV3Schema mapping"),
            ({"spec": {"versions": [{"name": "v1", "schema": {"openAPIV3Schema": {"properties": []}}}]}},
             "properties must be a mapping"),
        ):
            with self.subTest(broken=broken):
                new_crd = {**existing_crd(), "metadata": {"name": "new.example.com"}, **broken}
                documents = "\n".join(json.dumps(doc) for doc in (existing, new_crd)).encode()
                with patch("check_patch_crds.git", side_effect=[f"{self.manifest_path}\0".encode(), b"yaml"]):
                    with patch("check_patch_crds.subprocess.check_output", return_value=documents):
                        with self.assertRaisesRegex(ValueError, f"HEAD:{self.manifest_path}.*{expected_error}"):
                            load_crds("HEAD", self.directory)

    def test_unparseable_yaml_names_the_revision_and_file(self):
        with patch("check_patch_crds.git", side_effect=[f"{self.manifest_path}\0".encode(), b"yaml"]):
            with patch("check_patch_crds.subprocess.check_output", side_effect=subprocess.CalledProcessError(1, ["yq"])):
                with self.assertRaisesRegex(ValueError, f"HEAD:{self.manifest_path} could not be read as CRD YAML"):
                    load_crds("HEAD", self.directory)


if __name__ == "__main__":
    unittest.main()
