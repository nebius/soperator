from pathlib import Path
import unittest
from unittest.mock import patch

import check_patch_nfs


class NFSInputsTest(unittest.TestCase):
    def test_explicit_empty_overrides_are_valid(self):
        for value in (None, {}):
            with self.subTest(value=value):
                umbrella = {"nfsServer": {"overrideValues": value, "values": {"storage": {"size": "721Gi"}}}}
                with patch.object(check_patch_nfs, "read_yaml", return_value=[umbrella]):
                    self.assertEqual(check_patch_nfs.nfs_overrides(b"", "ref:values.yaml"), {})

    def test_reads_only_override_values(self):
        overrides = {"storage": {"size": "100Gi"}}
        umbrella = {"nfsServer": {"overrideValues": overrides, "values": False}}
        with patch.object(check_patch_nfs, "read_yaml", return_value=[umbrella]):
            self.assertEqual(check_patch_nfs.nfs_overrides(b"", "ref:values.yaml"), overrides)

    def test_missing_or_unrecognized_override_values_fail(self):
        for values, expected in (
            ({"relocatedNfs": {}}, "expected an nfsServer mapping"),
            ({"nfsServer": {"values": {}}}, "expected nfsServer.overrideValues"),
            ({"nfsServer": {"overrideValues": False}}, "expected nfsServer.overrideValues to be a mapping or null"),
        ):
            with self.subTest(values=values):
                with patch.object(check_patch_nfs, "read_yaml", return_value=[values]):
                    with self.assertRaisesRegex(ValueError, f"ref:values.yaml: {expected}"):
                        check_patch_nfs.nfs_overrides(b"", "ref:values.yaml")

    @patch.object(check_patch_nfs, "command", return_value=b"")
    @patch.object(check_patch_nfs, "read_yaml", return_value=[])
    def test_empty_render_is_an_error(self, _read_yaml, _command):
        with self.assertRaisesRegex(
            ValueError, r"ref:helm/nfs-server \(default\): missing rendered resources:",
        ):
            check_patch_nfs.render(Path("."), "ref", "1.2.3", {}, False)


class NFSServerSettingsTest(unittest.TestCase):
    def split_configuration(self, environment):
        container = {"name": "nfs-server", "image": "nfs-server:1.2.3", "env": environment}
        manifest = {
            "kind": "StatefulSet",
            "metadata": {},
            "spec": {"template": {"spec": {"containers": [container]}}},
        }
        return check_patch_nfs.split_configuration(manifest, "1.2.3")

    def test_added_literal_setting_changes_only_server_configuration(self):
        lease_time = {"name": "LEASE_TIME", "value": "90"}
        max_connections = {"name": "MAX_CONNECTIONS", "value": "8192"}
        before, before_settings = self.split_configuration([lease_time])
        after, after_settings = self.split_configuration([lease_time, max_connections])

        self.assertEqual(before, after)
        self.assertEqual(before_settings, {"env": [lease_time]})
        self.assertEqual(after_settings, {"env": [lease_time, max_connections]})

    def test_unknown_names_and_value_references_remain_protected(self):
        variables = (
            {"name": "EXTRA", "value": "true"},
            {"name": "MAX_CONNECTIONS", "valueFrom": {"fieldRef": {"fieldPath": "metadata.name"}}},
        )
        before, before_settings = self.split_configuration([])
        for variable in variables:
            with self.subTest(variable=variable):
                after, after_settings = self.split_configuration([variable])
                self.assertNotEqual(before, after)
                self.assertEqual(before_settings, after_settings)


if __name__ == "__main__":
    unittest.main()
