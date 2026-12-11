from contextlib import redirect_stdout
from copy import deepcopy
from io import StringIO
import subprocess
import unittest
from unittest.mock import call, patch

from check_patch_component_versions import (
    compare,
    main,
    parse_components,
    read_components,
)


class ComponentVersionsTest(unittest.TestCase):
    def setUp(self):
        self.base = {
            "versions": {
                "slurm": ["26.05.6-nebius-1"],
                "ubuntu": ["24.04"],
                "cuda": ["13.0.3"],
                "libs": {"pyxis": ["0.24.0"]},
            },
            "defaults": {"ubuntu": "24.04", "cudaByUbuntu": {"24.04": "13.0.3"}},
            "baseImages": {
                "slurm": {"variants": [{"slurm": "26.05.6-nebius-1", "ubuntu": "24.04"}]},
                "slurmTrainingDiag": {"variants": [{"slurm": "26.05.6-nebius-1", "ubuntu": "24.04", "cuda": "13.0.3"}]},
            },
        }
        self.candidate = deepcopy(self.base)

    def differences(self):
        return compare(parse_components(self.base, "base"), parse_components(self.candidate, "candidate"))

    def replace_slurm(self, version):
        self.candidate["versions"]["slurm"][0] = version
        for build in self.candidate["baseImages"].values():
            build["variants"][0]["slurm"] = version

    def add_new_defaults(self, slurm):
        versions = self.candidate["versions"]
        versions["slurm"].insert(0, slurm)
        versions["ubuntu"].insert(0, "26.04")
        versions["cuda"].insert(0, "14.0.0")
        versions["libs"]["pyxis"].insert(0, "0.25.0")
        self.candidate["defaults"] = {"ubuntu": "26.04", "cudaByUbuntu": {"24.04": "14.0.0", "26.04": "14.0.0"}}

        builds = self.candidate["baseImages"]
        for ubuntu in versions["ubuntu"]:
            new_variant = {"slurm": slurm, "ubuntu": ubuntu}
            builds["slurm"]["variants"].append(new_variant)
            builds["slurmTrainingDiag"]["variants"].append({**new_variant, "cuda": "14.0.0"})

    def test_allows_new_defaults_for_all_components_while_preserving_existing_support(self):
        self.add_new_defaults("26.11.0-nebius-1")

        self.assertEqual(self.differences(), [])

    def test_rejects_removal_of_existing_non_slurm_versions(self):
        self.add_new_defaults("26.05.7-nebius-1")
        versions = self.candidate["versions"]
        for component in ("slurm", "ubuntu", "cuda"):
            versions[component].pop()
        versions["libs"]["pyxis"].pop()
        del self.candidate["defaults"]["cudaByUbuntu"]["24.04"]
        for build in self.candidate["baseImages"].values():
            build["variants"] = [variant for variant in build["variants"] if variant["ubuntu"] == "26.04"]

        self.assertCountEqual(self.differences(), [
            "Supported Ubuntu 24.04 was removed",
            "Supported CUDA 13.0.3 was removed",
            "Supported Pyxis 0.24.0 was removed",
            "Existing Slurm build variant was removed: 26.05.6-nebius-1, 24.04",
            "Existing jail build variant was removed: 26.05.6-nebius-1, 24.04, 13.0.3",
        ])

    def test_allows_replacing_slurm_with_a_patch_in_the_same_line(self):
        self.replace_slurm("26.05.7-nebius-1")

        self.assertEqual(self.differences(), [])

    def test_rejects_replacing_an_existing_slurm_release_line(self):
        self.replace_slurm("26.11.0-nebius-1")

        self.assertCountEqual(self.differences(), [
            "Supported Slurm release line 26.05 was removed",
            "Existing Slurm build variant was removed: 26.05.6-nebius-1, 24.04",
            "Existing jail build variant was removed: 26.05.6-nebius-1, 24.04, 13.0.3",
        ])

    def test_rejects_dropping_builds_for_a_slurm_line_that_is_still_declared(self):
        self.replace_slurm("26.11.0-nebius-1")
        self.candidate["versions"]["slurm"].append("26.05.6-nebius-1")

        self.assertCountEqual(self.differences(), [
            "Existing Slurm build variant was removed: 26.05.6-nebius-1, 24.04",
            "Existing jail build variant was removed: 26.05.6-nebius-1, 24.04, 13.0.3",
        ])

    def test_rejects_replacing_jail_build_with_a_different_cuda_patch_while_keeping_old_versions(self):
        self.candidate["versions"]["cuda"].append("13.0.4")
        self.candidate["defaults"]["cudaByUbuntu"]["24.04"] = "13.0.4"
        self.candidate["baseImages"]["slurmTrainingDiag"]["variants"][0]["cuda"] = "13.0.4"

        self.assertEqual(self.differences(), ["Existing jail build variant was removed: 26.05.6-nebius-1, 24.04, 13.0.3"])

    def test_rejects_missing_default_and_undeclared_build_version(self):
        del self.candidate["defaults"]["cudaByUbuntu"]["24.04"]
        with self.assertRaisesRegex(ValueError, r"candidate.defaults.cudaByUbuntu.24.04: expected a version"):
            self.differences()

        self.candidate = deepcopy(self.base)
        self.candidate["baseImages"]["slurmTrainingDiag"]["variants"][0]["cuda"] = "13.1.0"
        with self.assertRaisesRegex(ValueError, r"slurmTrainingDiag.variants\[0\].cuda: expected a version"):
            self.differences()

    @patch("check_patch_component_versions.read_components")
    def test_compares_pull_request_base_and_merge_commit(self, read):
        self.replace_slurm("26.05.7-nebius-1")
        read.side_effect = [parse_components(self.base, "base"), parse_components(self.candidate, "candidate")]

        with redirect_stdout(StringIO()):
            self.assertEqual(main("HEAD^1"), 0)
        self.assertEqual(read.call_args_list, [call("HEAD^1"), call("HEAD")])


class ReadComponentsTest(unittest.TestCase):
    @patch("check_patch_component_versions.command")
    def test_requires_a_manifest_at_both_pull_request_revisions(self, command):
        command.side_effect = subprocess.CalledProcessError(128, ["git", "show"], stderr="missing release.yaml")
        for revision in ("HEAD^1", "HEAD"):
            with self.subTest(revision=revision):
                with self.assertRaises(ValueError) as error:
                    read_components(revision)
                self.assertEqual(
                    str(error.exception),
                    f"{revision}:release.yaml: could not read required manifest: missing release.yaml",
                )
