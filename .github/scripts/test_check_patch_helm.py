import json
import unittest
from unittest.mock import patch

from check_patch_helm import managed_namespaces


class ManagedNamespacesTest(unittest.TestCase):
    @patch("check_patch_helm.yaml_docs", side_effect=lambda content: [json.loads(content)])
    def test_inline_resources_override_target_path(self, _yaml_docs):
        namespace = {"kind": "Namespace", "metadata": {"name": "worker"}}
        reference = {"kind": "ConfigMap", "name": "targeted", "targetPath": "resources"}
        objects = {
            ("ConfigMap", "flux-system", "targeted"): {"data": {"values.yaml": json.dumps([namespace])}},
        }
        spec = {"valuesFrom": [reference]}

        self.assertEqual(managed_namespaces(spec, "flux-system", objects), {"worker"})
        spec["values"] = {"resources": []}
        self.assertEqual(managed_namespaces(spec, "flux-system", objects), set())

    @patch("check_patch_helm.yaml_docs", side_effect=lambda content: [json.loads(content)])
    def test_later_values_reference_overrides_target_path(self, _yaml_docs):
        namespace = {"kind": "Namespace", "metadata": {"name": "worker"}}
        spec = {
            "valuesFrom": [
                {"kind": "ConfigMap", "name": "targeted", "targetPath": "resources"},
                {"kind": "ConfigMap", "name": "later"},
            ],
        }
        objects = {
            ("ConfigMap", "flux-system", "targeted"): {"data": {"values.yaml": json.dumps([namespace])}},
            ("ConfigMap", "flux-system", "later"): {"data": {"values.yaml": '{"resources": []}'}},
        }

        self.assertEqual(managed_namespaces(spec, "flux-system", objects), set())
