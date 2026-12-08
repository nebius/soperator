from pathlib import Path
import unittest
from unittest.mock import patch

import check_patch_nfs


class NFSInputsTest(unittest.TestCase):
    def test_explicit_empty_overrides_are_valid(self):
        for key in ("overrideValues", "values"):
            for value in (None, {}):
                with self.subTest(key=key, value=value):
                    with patch.object(check_patch_nfs, "read_yaml", return_value=[{"nfsServer": {key: value}}]):
                        self.assertEqual(check_patch_nfs.nfs_overrides(b"", "ref:values.yaml"), {})

    def test_missing_or_unrecognized_override_values_fail(self):
        for values, expected in (
            ({"relocatedNfs": {}}, "expected an nfsServer mapping"),
            ({"nfsServer": {}}, "expected nfsServer.overrideValues or nfsServer.values"),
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


if __name__ == "__main__":
    unittest.main()
