import contextlib
import io
import unittest

from check_patch_slurm_config import compare, plugin_config


def rendered_config():
    return {
        "plugstack.conf": "required chroot.so /jail\noptional spank_pyxis.so\n",
        "slurm.conf": "ClusterName=fixture\nPluginDir=/usr/lib/slurm\n",
        "cgroup.conf": "CgroupPlugin=cgroup/v2\n",
        "slurm_rest.conf": "AuthType=auth/jwt\nSlurmctldLogFile=/dev/null\n",
    }


class RenderedSlurmConfigTest(unittest.TestCase):
    def test_ignores_comments_and_supports_the_split_slurm_config(self):
        baseline = rendered_config()
        candidate = {
            **baseline,
            "slurm.conf": "include /etc/slurm/slurm_base.conf.noedit\n",
            "slurm_base.conf.noedit": "# Generated\nPluginDir = /usr/lib/slurm\n",
            "plugstack.conf": "# Generated\n\n" + baseline["plugstack.conf"],
        }

        self.assertEqual(plugin_config(baseline, "baseline"), plugin_config(candidate, "candidate"))

    def test_reports_a_new_plugin_and_a_changed_cgroup_plugin(self):
        baseline = rendered_config()
        candidate = {
            **baseline,
            "plugstack.conf": baseline["plugstack.conf"] + "required new.so\n",
            "cgroup.conf": "CgroupPlugin=cgroup/v1\n",
        }

        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.assertTrue(compare(
                {"default": plugin_config(baseline, "baseline")},
                {"default": plugin_config(candidate, "candidate")},
                "5.0.0",
            ))
        self.assertIn("+required new.so", output.getvalue())
        self.assertIn("+cgroupplugin=cgroup/v1", output.getvalue())

    def test_preserves_spank_plugin_order(self):
        baseline = rendered_config()
        candidate = {**baseline, "plugstack.conf": "optional spank_pyxis.so\nrequired chroot.so /jail\n"}

        self.assertNotEqual(plugin_config(baseline, "baseline"), plugin_config(candidate, "candidate"))

    def test_reports_plugin_selector_changes(self):
        for directive in (
            "ProctrackType", "SelectType", "SchedulerType", "PreemptType", "AuthType",
            "AuthAltTypes", "CredType", "AccountingStorageType", "JobCompType", "NamespaceType",
            "MetricsType", "MpiDefault", "AcctGatherFilesystemType", "AcctGatherInterconnectType",
            "AcctGatherProfileType", "JobAcctGatherType",
        ):
            with self.subTest(directive=directive):
                baseline = rendered_config()
                baseline["slurm.conf"] += f"{directive}=plugin/before\n"
                candidate = {**baseline, "slurm.conf": baseline["slurm.conf"].replace(
                    f"{directive}=plugin/before", f"{directive}=plugin/after",
                )}

                output = io.StringIO()
                with contextlib.redirect_stdout(output):
                    self.assertTrue(compare(
                        {"default": plugin_config(baseline, "baseline")},
                        {"default": plugin_config(candidate, "candidate")},
                        "5.0.0",
                    ))
                self.assertIn(f"+{directive.lower()}=plugin/after", output.getvalue())

    def test_detects_proctrack_swap_in_generated_base_config(self):
        baseline = rendered_config()
        baseline["slurm_base.conf.noedit"] = "ProctrackType=proctrack/cgroup\n"
        candidate = {**baseline, "slurm_base.conf.noedit": "ProctrackType=proctrack/linuxproc\n"}

        self.assertNotEqual(plugin_config(baseline, "baseline"), plugin_config(candidate, "candidate"))

    def test_detects_rest_auth_plugin_changes(self):
        baseline = rendered_config()
        candidate = {**baseline, "slurm_rest.conf": "AuthType=auth/munge\nSlurmctldLogFile=/dev/null\n"}

        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.assertTrue(compare(
                {"default": plugin_config(baseline, "baseline")},
                {"default": plugin_config(candidate, "candidate")},
                "5.0.0",
            ))
        self.assertIn("REST plugin directives", output.getvalue())
        self.assertIn("+authtype=auth/munge", output.getvalue())

    def test_allows_unrelated_slurm_configuration_changes(self):
        baseline = rendered_config()
        baseline["slurm.conf"] += "GresTypes=gpu\nSelectTypeParameters=CR_Core_Memory\n"
        candidate = {
            **baseline,
            "slurm.conf": baseline["slurm.conf"].replace(
                "ClusterName=fixture", "ClusterName=renamed",
            ).replace("GresTypes=gpu", "GresTypes=gpu,mps").replace(
                "SelectTypeParameters=CR_Core_Memory", "SelectTypeParameters=CR_CPU_Memory",
            ),
            "slurm_rest.conf": baseline["slurm_rest.conf"].replace(
                "SlurmctldLogFile=/dev/null", "SlurmctldLogFile=/var/log/slurmctld.log",
            ),
        }

        self.assertEqual(plugin_config(baseline, "baseline"), plugin_config(candidate, "candidate"))

    def test_fails_when_the_plugin_stack_is_missing_or_empty(self):
        baseline = rendered_config()
        del baseline["plugstack.conf"]
        with self.assertRaisesRegex(ValueError, "did not render plugstack.conf"):
            plugin_config(baseline, "baseline")

        baseline["plugstack.conf"] = "# Generated\n"
        with self.assertRaisesRegex(ValueError, "rendered no entries for plugstack.conf"):
            plugin_config(baseline, "baseline")


if __name__ == "__main__":
    unittest.main()
