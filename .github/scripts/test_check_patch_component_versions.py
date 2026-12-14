from contextlib import redirect_stdout
from copy import deepcopy
from io import StringIO
import json
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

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

    def add_supported_variants(self, slurm="26.11.0-nebius-1"):
        versions = self.candidate["versions"]
        versions["slurm"].append(slurm)
        versions["ubuntu"].append("26.04")
        versions["cuda"].append("14.0.0")
        versions["libs"]["pyxis"].append("0.25.0")
        self.candidate["defaults"]["cudaByUbuntu"]["26.04"] = "13.0.3"

        builds = self.candidate["baseImages"]
        builds["slurm"]["variants"] = [
            {"slurm": version, "ubuntu": ubuntu}
            for version in versions["slurm"] for ubuntu in versions["ubuntu"]
        ]
        builds["slurmTrainingDiag"]["variants"] = [
            {**variant, "cuda": cuda}
            for variant in builds["slurm"]["variants"] for cuda in versions["cuda"]
        ]

    def test_allows_additive_support_without_changing_defaults(self):
        self.add_supported_variants()

        self.assertEqual(self.differences(), [])

    def test_allows_switching_defaults_while_preserving_existing_support(self):
        self.add_supported_variants()
        self.base = deepcopy(self.candidate)
        self.candidate["versions"]["slurm"].reverse()
        self.candidate["defaults"]["ubuntu"] = "26.04"
        self.candidate["defaults"]["cudaByUbuntu"]["26.04"] = "14.0.0"

        self.assertEqual(self.differences(), [])

    def test_rejects_removal_of_existing_non_slurm_versions(self):
        self.add_supported_variants("26.05.7-nebius-1")
        versions = self.candidate["versions"]
        for component in ("slurm", "ubuntu", "cuda"):
            versions[component].pop(0)
        versions["libs"]["pyxis"].pop(0)
        self.candidate["defaults"] = {"ubuntu": "26.04", "cudaByUbuntu": {"26.04": "14.0.0"}}
        for build in self.candidate["baseImages"].values():
            build["variants"] = [
                variant for variant in build["variants"]
                if all(value in versions[component] for component, value in variant.items())
            ]

        self.assertCountEqual(self.differences(), [
            "Supported Ubuntu 24.04 was removed",
            "Supported CUDA 13.0.3 was removed",
            "Supported Pyxis 0.24.0 was removed",
            "Existing Slurm build variant was removed: 26.05, 24.04",
            "Existing jail build variant was removed: 26.05, 24.04, 13.0.3",
        ])

    def test_allows_same_line_slurm_and_default_cuda_patches(self):
        self.replace_slurm("26.05.7-nebius-1")
        self.candidate["versions"]["cuda"].append("13.0.4")
        self.candidate["defaults"]["cudaByUbuntu"]["24.04"] = "13.0.4"
        variants = self.candidate["baseImages"]["slurmTrainingDiag"]["variants"]
        variants.append({**variants[0], "cuda": "13.0.4"})

        self.assertEqual(self.differences(), [])

    def test_rejects_replacing_an_existing_slurm_release_line(self):
        self.add_supported_variants()
        self.base = deepcopy(self.candidate)
        self.candidate["versions"]["slurm"].pop()
        for build in self.candidate["baseImages"].values():
            build["variants"] = [variant for variant in build["variants"] if variant["slurm"] == "26.05.6-nebius-1"]

        self.assertIn("Supported Slurm release line 26.11 was removed", self.differences())

    def test_rejects_dropping_builds_for_a_slurm_line_that_is_still_declared(self):
        self.replace_slurm("26.11.0-nebius-1")
        self.candidate["versions"]["slurm"].insert(0, "26.05.6-nebius-1")

        self.assertCountEqual(self.differences(), [
            "Existing Slurm build variant was removed: 26.05, 24.04",
            "Existing jail build variant was removed: 26.05, 24.04, 13.0.3",
        ])

    def test_rejects_replacing_jail_build_with_a_different_cuda_patch_while_keeping_old_versions(self):
        self.candidate["versions"]["cuda"].append("13.0.4")
        self.candidate["defaults"]["cudaByUbuntu"]["24.04"] = "13.0.4"
        self.candidate["baseImages"]["slurmTrainingDiag"]["variants"][0]["cuda"] = "13.0.4"

        self.assertEqual(self.differences(), ["Existing jail build variant was removed: 26.05, 24.04, 13.0.3"])

    def test_compares_support_without_reading_defaults(self):
        del self.candidate["defaults"]

        self.assertEqual(self.differences(), [])

    def test_rejects_missing_build_field(self):
        del self.candidate["baseImages"]["slurmTrainingDiag"]["variants"][0]["cuda"]
        with self.assertRaisesRegex(ValueError, r"slurmTrainingDiag\.variants\[0\]\.cuda: expected a nonempty string"):
            self.differences()

    def test_compares_pull_request_to_the_first_parent_of_its_merge_commit(self):
        self.add_supported_variants()

        with TemporaryDirectory() as directory:
            manifest = Path(directory) / "release.yaml"

            def command(*args, source=None):
                if args[0] == "yq":
                    # The fixture is JSON, a subset of YAML.
                    return source
                return subprocess.run(args, cwd=directory, capture_output=True, check=True, text=True).stdout

            command("git", "init", "--quiet", "--initial-branch=base")
            command("git", "config", "user.name", "Patch policy test")
            command("git", "config", "user.email", "patch-policy@example.invalid")
            command("git", "config", "commit.gpgsign", "false")
            manifest.write_text(json.dumps(self.candidate), encoding="utf-8")
            command("git", "add", "release.yaml")
            command("git", "commit", "-qm", "Common ancestor")
            command("git", "checkout", "-qb", "pull-request")
            command("git", "commit", "--allow-empty", "-qm", "Pull request")

            command("git", "checkout", "-q", "base")
            manifest.write_text(json.dumps(self.base), encoding="utf-8")
            command("git", "commit", "-qam", "Drop the extra build variants on the base branch")
            command("git", "merge", "--no-ff", "--no-edit", "pull-request")

            output = StringIO()
            with patch("check_patch_component_versions.command", side_effect=command), redirect_stdout(output):
                self.assertEqual(main(), 0)
                self.assertEqual(main("HEAD^2"), 1)
            self.assertIn("Supported CUDA 14.0.0 was removed", output.getvalue())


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
