package common

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	renderutils "nebius.ai/slurm-operator/internal/render/utils"
	"nebius.ai/slurm-operator/internal/utils/jailedpayload"
	"nebius.ai/slurm-operator/internal/values"
)

func Test_GenerateCGroupConfig(t *testing.T) {
	t.Run("default config", func(t *testing.T) {
		cluster := &values.SlurmCluster{}
		got := generateCGroupConfig(cluster).Render()
		want := `CgroupMountpoint=/sys/fs/cgroup
ConstrainCores=yes
ConstrainDevices=yes
ConstrainRAMSpace=yes
CgroupPlugin=cgroup/v2
ConstrainSwapSpace=no
EnableControllers=yes
IgnoreSystemd=yes`
		assert.Equal(t, want, got)
	})

	t.Run("custom overrides defaults", func(t *testing.T) {
		customConfig := "ConstrainCores=no\nMaxRAMPercent=95"
		cluster := &values.SlurmCluster{
			CustomCgroupConfig: &customConfig,
		}
		got := generateCGroupConfig(cluster).Render()
		want := `CgroupMountpoint=/sys/fs/cgroup
ConstrainDevices=yes
ConstrainRAMSpace=yes
CgroupPlugin=cgroup/v2
ConstrainSwapSpace=no
EnableControllers=yes
IgnoreSystemd=yes
###
# Custom config
###
ConstrainCores=no
MaxRAMPercent=95`
		assert.Equal(t, want, got)
	})

	t.Run("custom config with comments", func(t *testing.T) {
		customConfig := "# This is a comment\nConstrainCores=no"
		cluster := &values.SlurmCluster{
			CustomCgroupConfig: &customConfig,
		}
		got := generateCGroupConfig(cluster).Render()
		want := `CgroupMountpoint=/sys/fs/cgroup
ConstrainDevices=yes
ConstrainRAMSpace=yes
CgroupPlugin=cgroup/v2
ConstrainSwapSpace=no
EnableControllers=yes
IgnoreSystemd=yes
###
# Custom config
###
# This is a comment
ConstrainCores=no`
		assert.Equal(t, want, got)
	})

	t.Run("custom config with empty lines between entries", func(t *testing.T) {
		customConfig := "ConstrainCores=no\n   \nMaxRAMPercent=95"
		cluster := &values.SlurmCluster{
			CustomCgroupConfig: &customConfig,
		}
		got := generateCGroupConfig(cluster).Render()
		want := `CgroupMountpoint=/sys/fs/cgroup
ConstrainDevices=yes
ConstrainRAMSpace=yes
CgroupPlugin=cgroup/v2
ConstrainSwapSpace=no
EnableControllers=yes
IgnoreSystemd=yes
###
# Custom config
###
ConstrainCores=no
MaxRAMPercent=95`
		assert.Equal(t, want, got)
	})

	t.Run("custom config with malformed lines", func(t *testing.T) {
		customConfig := "This line lacks equals"
		cluster := &values.SlurmCluster{
			CustomCgroupConfig: &customConfig,
		}
		got := generateCGroupConfig(cluster).Render()
		want := `CgroupMountpoint=/sys/fs/cgroup
ConstrainCores=yes
ConstrainDevices=yes
ConstrainRAMSpace=yes
CgroupPlugin=cgroup/v2
ConstrainSwapSpace=no
EnableControllers=yes
IgnoreSystemd=yes
###
# Custom config
###
This line lacks equals`
		assert.Equal(t, want, got)
	})

	t.Run("empty custom config does not add block", func(t *testing.T) {
		customConfig := "  \n\t"
		cluster := &values.SlurmCluster{
			CustomCgroupConfig: &customConfig,
		}
		got := generateCGroupConfig(cluster).Render()
		want := `CgroupMountpoint=/sys/fs/cgroup
ConstrainCores=yes
ConstrainDevices=yes
ConstrainRAMSpace=yes
CgroupPlugin=cgroup/v2
ConstrainSwapSpace=no
EnableControllers=yes
IgnoreSystemd=yes`
		assert.Equal(t, want, got)
	})

	t.Run("custom config adds new keys without overriding defaults", func(t *testing.T) {
		customConfig := "MaxRAMPercent=95"
		cluster := &values.SlurmCluster{
			CustomCgroupConfig: &customConfig,
		}
		got := generateCGroupConfig(cluster).Render()
		want := `CgroupMountpoint=/sys/fs/cgroup
ConstrainCores=yes
ConstrainDevices=yes
ConstrainRAMSpace=yes
CgroupPlugin=cgroup/v2
ConstrainSwapSpace=no
EnableControllers=yes
IgnoreSystemd=yes
###
# Custom config
###
MaxRAMPercent=95`
		assert.Equal(t, want, got)
	})

	t.Run("custom CgroupPlugin cannot override cgroup v2", func(t *testing.T) {
		customConfig := "CgroupPlugin=cgroup/v1\n  cgroupplugin = autodetect\nConstrainCores=no"
		cluster := &values.SlurmCluster{
			CustomCgroupConfig: &customConfig,
		}
		got := generateCGroupConfig(cluster).Render()
		want := `CgroupMountpoint=/sys/fs/cgroup
ConstrainDevices=yes
ConstrainRAMSpace=yes
CgroupPlugin=cgroup/v2
ConstrainSwapSpace=no
EnableControllers=yes
IgnoreSystemd=yes
###
# Custom config
###
ConstrainCores=no`
		assert.Equal(t, want, got)
	})

	t.Run("custom config with only CgroupPlugin does not add block", func(t *testing.T) {
		customConfig := "CgroupPlugin=cgroup/v1"
		cluster := &values.SlurmCluster{
			CustomCgroupConfig: &customConfig,
		}
		got := generateCGroupConfig(cluster).Render()
		want := `CgroupMountpoint=/sys/fs/cgroup
ConstrainCores=yes
ConstrainDevices=yes
ConstrainRAMSpace=yes
CgroupPlugin=cgroup/v2
ConstrainSwapSpace=no
EnableControllers=yes
IgnoreSystemd=yes`
		assert.Equal(t, want, got)
	})
}

func Test_parseCGroupKV(t *testing.T) {
	tests := []struct {
		name   string
		line   string
		wantOK bool
		want   string
	}{
		{name: "spaces around equals", line: " key = value ", wantOK: true, want: "key"},
		{name: "empty value", line: "key=", wantOK: true, want: "key"},
		{name: "multiple equals", line: "key=value=extra", wantOK: true, want: "key"},
		{name: "comment line", line: "# comment", wantOK: false, want: ""},
		{name: "whitespace only", line: "   \t", wantOK: false, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := parseCGroupKV(tt.line)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRenderConfigMapSecurityLimits(t *testing.T) {
	tests := []struct {
		name          string
		cluster       values.SlurmCluster
		componentType consts.ComponentType
		expectedData  string
		expectedLabel string
	}{
		{
			name: "Login default security limits",
			cluster: values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "slurm",
					Name:      "test",
				},
			},
			componentType: consts.ComponentTypeLogin,
			expectedData:  "#Empty security limits file",
			expectedLabel: consts.ComponentTypeLogin.String(),
		},
		{
			name: "Login custom security limits",
			cluster: values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "slurm",
					Name:      "test",
				},
				NodeLogin: values.SlurmLogin{
					ContainerSshd: values.Container{
						NodeContainer: slurmv1.NodeContainer{
							SecurityLimitsConfig: "* soft memlock 500000\n* hard memlock 500000",
						},
					},
				},
			},
			componentType: consts.ComponentTypeLogin,
			expectedData:  "* soft memlock 500000\n* hard memlock 500000",
			expectedLabel: consts.ComponentTypeLogin.String(),
		},
		{
			name: "Controller default security limits",
			cluster: values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "slurm",
					Name:      "test",
				},
			},
			componentType: consts.ComponentTypeController,
			expectedData:  "#Empty security limits file",
			expectedLabel: "controller",
		},
		{
			name: "Controller custom security limits",
			cluster: values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "slurm",
					Name:      "test",
				},
				NodeController: values.SlurmController{
					ContainerSlurmctld: values.Container{
						NodeContainer: slurmv1.NodeContainer{
							SecurityLimitsConfig: "* soft memlock 100000\n* hard memlock 100000",
						},
					},
				},
			},
			componentType: consts.ComponentTypeController,
			expectedData:  "* soft memlock 100000\n* hard memlock 100000",
			expectedLabel: consts.ComponentTypeController.String(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {

			result := RenderConfigMapSecurityLimits(tt.componentType, &tt.cluster)

			assert.NotNil(t, result)
			assert.Equal(t, tt.expectedLabel, result.Labels[consts.LabelComponentKey])
			assert.Equal(t, tt.expectedData, result.Data[consts.ConfigMapKeySecurityLimits])
		})
	}
}

func TestRenderConfigMapSecurityLimitsForNodeSetIncludesRoot(t *testing.T) {
	nodeSet := &values.SlurmNodeSet{
		Name:            "worker",
		ParentalCluster: types.NamespacedName{Namespace: "slurm", Name: "test"},
	}

	result := RenderConfigMapSecurityLimitsForNodeSet(nodeSet)
	limits := result.Data[consts.ConfigMapKeySecurityLimits]
	assert.Contains(t, limits, "*    soft    nofile      1048576")
	assert.Contains(t, limits, "root    soft    nofile      1048576")
	assert.Contains(t, limits, "root    hard    memlock     unlimited")
	assert.Contains(t, limits, "*    soft    nice        -20")
	assert.NotContains(t, limits, "root    soft    nice")
}

func TestRenderSlurmSchedulingConfig(t *testing.T) {
	for _, tt := range []struct {
		name        string
		replicas    int32
		ephemeral   bool
		connections string
	}{
		{"ordinary", 10, false, "1024"},
		{"large ephemeral", 5000, true, "16384"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			custom := "CompleteWait=7\nSchedulerParameters=defer_batch,bf_continue\nSlurmctldParameters=conmgr_max_connections=" +
				tt.connections + ",conmgr_threads=32,validate_nodeaddr_threads=32,enable_stepmgr"
			if tt.ephemeral {
				custom += ",cloud_dns,idle_on_node_suspend"
			}
			cluster := &values.SlurmCluster{
				SlurmConfig: slurmv1.SlurmConfig{
					CompleteWait: ptr.To[int32](0),
					MaxJobCount:  ptr.To[int32](100000),
					MinJobAge:    ptr.To[int32](600),
				},
				NodeSets: []slurmv1alpha1.NodeSet{{Spec: slurmv1alpha1.NodeSetSpec{
					Replicas: tt.replicas, EphemeralNodes: ptr.To(tt.ephemeral),
				}}},
				CustomSlurmConfig: &custom,
			}
			result := RenderConfigMapSlurmConfigs(cluster)
			base := result.Data[consts.ConfigMapKeySlurmBaseConfig]
			properties := make(map[string]string)
			for _, line := range strings.Split(base, "\n") {
				key, value, ok := strings.Cut(line, "=")
				if ok {
					properties[key] = value
				}
			}
			assert.Equal(t, "0", properties["CompleteWait"])
			assert.Equal(t, "100000", properties["MaxJobCount"])
			assert.Equal(t, "600", properties["MinJobAge"])
			assert.Equal(t, "gpu_checks:200", properties["Licenses"])
			assert.Equal(t, "sched/backfill", properties["SchedulerType"])
			assert.ElementsMatch(t, []string{
				"nohold_on_prolog_fail", "extra_constraints", "pack_serial_at_end",
				"salloc_wait_nodes", "sbatch_wait_nodes", "defer_batch", "batch_sched_delay=1",
				"default_queue_depth=500", "sched_interval=30",
				"bf_continue", "bf_max_job_test=1000", "bf_max_job_part=300", "bf_running_job_reserve",
				"bf_yield_interval=500000", "bf_yield_sleep=500000",
			}, strings.Split(properties["SchedulerParameters"], ","))
			var controllerParams = []string{
				"conmgr_max_connections=" + tt.connections, "conmgr_threads=32", "validate_nodeaddr_threads=32",
				"enable_stepmgr", "rl_enable", "rl_refill_period=1", "rl_refill_rate=20", "rl_bucket_size=60", "rl_log_freq=30",
			}
			if tt.ephemeral {
				controllerParams = append(controllerParams, "cloud_dns", "idle_on_node_suspend")
			}
			assert.ElementsMatch(t, controllerParams, strings.Split(properties["SlurmctldParameters"], ","))
			for _, key := range []string{"CompleteWait", "MaxJobCount", "MinJobAge", "Licenses", "SchedulerParameters", "SlurmctldParameters"} {
				assert.Equal(t, 1, strings.Count(base, "\n"+key+"="), key)
			}
			extra := result.Data[consts.ConfigMapKeySlurmK8sExtraConfig]
			assert.Contains(t, extra, custom)
			assert.NotContains(t, extra, "rl_enable")
			entrypoint := result.Data[consts.ConfigMapKeySlurmConfig]
			baseInclude := "include " + slurmConfigPath(consts.ConfigMapKeySlurmBaseConfig)
			extraInclude := "include " + slurmConfigPath(consts.ConfigMapKeySlurmK8sExtraConfig)
			require.Contains(t, entrypoint, baseInclude)
			require.Contains(t, entrypoint, extraInclude)
			assert.Less(t, strings.Index(entrypoint, baseInclude), strings.Index(entrypoint, extraInclude))
		})
	}
}

func TestRenderSlurmConfigMapWithLargeSuspendTime(t *testing.T) {
	result := RenderConfigMapSlurmConfigs(&values.SlurmCluster{
		SlurmConfig: slurmv1.SlurmConfig{
			SuspendTime: ptr.To[int32](1000000000),
		},
	})

	slurmConfig := result.Data[consts.ConfigMapKeySlurmBaseConfig]
	assert.Contains(t, slurmConfig, "SuspendTime=1000000000")
	assert.NotContains(t, slurmConfig, "SuspendTime=-1")
	assert.NotContains(t, slurmConfig, "SuspendTime=INFINITE")
}

func TestRenderSlurmConfigMapResumeTimeout(t *testing.T) {
	result := RenderConfigMapSlurmConfigs(&values.SlurmCluster{
		SlurmConfig: slurmv1.SlurmConfig{ResumeTimeout: ptr.To[int32](3600)},
	})

	slurmConfig := result.Data[consts.ConfigMapKeySlurmBaseConfig]
	assert.Contains(t, slurmConfig, "ResumeTimeout=3600")
	assert.Equal(t, 1, strings.Count(slurmConfig, "ResumeTimeout="),
		"ResumeTimeout must be rendered once, from SlurmConfig")
}

func TestRenderSlurmConfigMapResumeFailProgram(t *testing.T) {
	result := RenderConfigMapSlurmConfigs(&values.SlurmCluster{})

	slurmConfig := result.Data[consts.ConfigMapKeySlurmBaseConfig]
	assert.Contains(t, slurmConfig, "ResumeFailProgram=soperator-resume-fail",
		"without it Slurm leaves the pod running after ResumeTimeout")
	assert.Contains(t, slurmConfig, "ResumeProgram=soperator-resume")
	assert.Contains(t, slurmConfig, "SuspendProgram=soperator-suspend")
}

func TestRenderSlurmConfigMapRebootPrograms(t *testing.T) {
	result := RenderConfigMapSlurmConfigs(&values.SlurmCluster{})

	slurmConfig := result.Data[consts.ConfigMapKeySlurmBaseConfig]
	assert.Contains(t, slurmConfig, "RebootProgram=/opt/bin/slurm/reboot.sh")
	assert.Contains(t, slurmConfig,
		"PowerAction=soperator-worker-handoff Location=slurmd Program=/opt/bin/slurm/worker_handoff.py")
}

func TestRenderSlurmConfigMapPAMSlurmAdoptLaunchParameters(t *testing.T) {
	for _, tt := range []struct {
		name     string
		enabled  bool
		expected string
	}{
		{
			name:     "disabled",
			expected: "LaunchParameters=use_interactive_step",
		},
		{
			name:     "enabled",
			enabled:  true,
			expected: "LaunchParameters=use_interactive_step,ulimit_pam_adopt",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result := RenderConfigMapSlurmConfigs(&values.SlurmCluster{
				PAMSlurmAdopt: values.PAMSlurmAdopt{Enabled: tt.enabled},
			})

			slurmConfig := result.Data[consts.ConfigMapKeySlurmBaseConfig]
			assert.Contains(t, slurmConfig, tt.expected)
			assert.Contains(t, slurmConfig, "PrologFlags=contain")
			if !tt.enabled {
				assert.NotContains(t, slurmConfig, "ulimit_pam_adopt")
			}
		})
	}
}

func TestRenderSlurmConfigMapNamespace(t *testing.T) {
	tests := []struct {
		name      string
		config    values.NamespaceConfig
		generated bool
	}{
		{name: "generated", config: values.NamespaceConfig{Enabled: true}, generated: true},
		{name: "custom", config: values.NamespaceConfig{Enabled: true, ConfigMapName: "custom-namespace"}},
		{name: "disabled"},
		{name: "disabled with custom reference", config: values.NamespaceConfig{ConfigMapName: "custom-namespace"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster := &values.SlurmCluster{NamespaceConfig: tt.config}
			result := RenderConfigMapSlurmConfigs(cluster)
			assert.Equal(t, tt.config.Enabled, strings.Contains(result.Data[consts.ConfigMapKeySlurmBaseConfig], "NamespaceType=namespace/linux"))
			_, generated := result.Data[consts.ConfigMapKeyNamespaceConfig]
			assert.Equal(t, tt.generated, generated)
			if generated {
				assert.Contains(t, result.Data[consts.ConfigMapKeyNamespaceConfig], ManagedSlurmConfigWarning())
			}
			jailedConfig := RenderJailedConfigSlurmConfigs(cluster)
			for _, item := range jailedConfig.Spec.Items {
				assert.NotEqual(t, consts.ConfigMapKeyNamespaceConfig, item.Key)
			}
		})
	}
}

// Every change of the Slurm configs has to reach slurmctld at once, so the ConfigMap carries an
// immediate reconfigure key that follows its content.
func TestRenderConfigMapSlurmConfigs_ReconfigureKey(t *testing.T) {
	cluster := &values.SlurmCluster{NamespaceConfig: values.NamespaceConfig{Enabled: true}}
	result := RenderConfigMapSlurmConfigs(cluster)

	keys := jailedpayload.ReconfigureKeysOf(&result)
	assert.Equal(t, jailedpayload.ContentKey(&result), keys.Immediate)
	assert.Empty(t, keys.Deferred)
	assert.Equal(t, keys, jailedpayload.ReconfigureKeysOf(new(RenderConfigMapSlurmConfigs(cluster))), "the key is stable")

	cluster.NamespaceConfig.Enabled = false
	assert.NotEqual(t, keys.Immediate, jailedpayload.ReconfigureKeysOf(new(RenderConfigMapSlurmConfigs(cluster))).Immediate,
		"other content, other key")
}

func TestRenderConfigMapSlurmConfigs_NamespaceConfig(t *testing.T) {
	cluster := &values.SlurmCluster{NamespaceConfig: values.NamespaceConfig{Enabled: true}}
	generated := RenderConfigMapSlurmConfigs(cluster).Data[consts.ConfigMapKeyNamespaceConfig]
	assert.Contains(t, generated, "tmpfs: true")

	cluster.NamespaceConfig.ConfigMapName = "custom-namespace"
	assert.NotContains(t, RenderConfigMapSlurmConfigs(cluster).Data, consts.ConfigMapKeyNamespaceConfig,
		"nothing to copy before the referenced ConfigMap was read")

	custom := "custom configuration"
	cluster.NamespaceConfig.CustomContent = &custom
	assert.Equal(t, custom, RenderConfigMapSlurmConfigs(cluster).Data[consts.ConfigMapKeyNamespaceConfig])

	cluster.NamespaceConfig.Enabled = false
	assert.NotContains(t, RenderConfigMapSlurmConfigs(cluster).Data, consts.ConfigMapKeyNamespaceConfig)
}

func TestRenderConfigMapSlurmConfigs_FileNamesAndWarnings(t *testing.T) {
	result := RenderConfigMapSlurmConfigs(&values.SlurmCluster{})

	assert.Contains(t, result.Data, consts.ConfigMapKeySlurmConfig)
	assert.Contains(t, result.Data, consts.ConfigMapKeySlurmBaseConfig)
	assert.Contains(t, result.Data, consts.ConfigMapKeySlurmK8sExtraConfig)
	for _, staleName := range []string{
		"custom_slurm.conf",
		"autogen_slurm.conf",
		"slurm.gen.conf",
		"override_slurm.conf",
	} {
		assert.NotContains(t, result.Data, staleName)
	}

	entrypointConfig := result.Data[consts.ConfigMapKeySlurmConfig]
	baseInclude := "include " + slurmConfigPath(consts.ConfigMapKeySlurmBaseConfig)
	extraInclude := "include " + slurmConfigPath(consts.ConfigMapKeySlurmK8sExtraConfig)
	assert.Contains(t, entrypointConfig, SlurmConfigEntrypointWarning())
	assert.Contains(t, entrypointConfig, baseInclude)
	assert.Contains(t, entrypointConfig, extraInclude)
	assert.Less(t, strings.Index(entrypointConfig, baseInclude), strings.Index(entrypointConfig, extraInclude))
	assert.Contains(t, result.Data[consts.ConfigMapKeySlurmBaseConfig], ManagedSlurmConfigWarning())
	assert.NotContains(t, result.Data[consts.ConfigMapKeySlurmBaseConfig], "include "+slurmConfigPath(consts.ConfigMapKeySlurmK8sExtraConfig))
	assert.Contains(t, result.Data[consts.ConfigMapKeySlurmK8sExtraConfig], "Overrides are generated by Soperator.")
	assert.Contains(t, result.Data[consts.ConfigMapKeyRESTConfig], "include "+slurmConfigPath(consts.ConfigMapKeySlurmConfig))
	warningText := strings.Join([]string{
		result.Data[consts.ConfigMapKeySlurmConfig],
		result.Data[consts.ConfigMapKeySlurmBaseConfig],
		result.Data[consts.ConfigMapKeySlurmK8sExtraConfig],
	}, "\n")
	for _, forbidden := range []string{"SlurmCluster", "customSlurmConfig", "Helm", "spec."} {
		assert.NotContains(t, warningText, forbidden)
	}

	for _, key := range []string{
		consts.ConfigMapKeyRESTConfig,
		consts.ConfigMapKeyCGroupConfig,
		consts.ConfigMapKeySpankConfig,
		consts.ConfigMapKeyGresConfig,
		consts.ConfigMapKeyMPIConfig,
	} {
		assert.Contains(t, result.Data[key], ManagedSlurmConfigWarning())
	}

	for _, warning := range []string{
		ManagedSlurmConfigWarning(),
		SlurmConfigEntrypointWarning(),
		result.Data[consts.ConfigMapKeySlurmK8sExtraConfig],
	} {
		for _, line := range strings.Split(warning, "\n") {
			if strings.HasPrefix(line, "#") {
				assert.LessOrEqual(t, len(line), 80)
			}
		}
	}
}

func TestRenderSlurmConfig_MetricsType(t *testing.T) {
	tests := []struct {
		name        string
		openMetrics slurmv1.OpenMetrics
		expectLine  bool
	}{
		{
			name:        "default (Enabled nil) renders MetricsType",
			openMetrics: slurmv1.OpenMetrics{},
			expectLine:  true,
		},
		{
			name:        "Enabled=true renders MetricsType",
			openMetrics: slurmv1.OpenMetrics{Enabled: ptr.To(true)},
			expectLine:  true,
		},
		{
			name:        "Enabled=false omits MetricsType",
			openMetrics: slurmv1.OpenMetrics{Enabled: ptr.To(false)},
			expectLine:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster := &values.SlurmCluster{
				NodeController: values.SlurmController{
					OpenMetrics: tt.openMetrics,
				},
			}
			result := RenderConfigMapSlurmConfigs(cluster)
			conf := result.Data[consts.ConfigMapKeySlurmBaseConfig]
			if tt.expectLine {
				assert.Contains(t, conf, "MetricsType=metrics/openmetrics")
			} else {
				assert.NotContains(t, conf, "MetricsType=")
			}
		})
	}
}

func TestRenderPlugstack(t *testing.T) {
	t.Run("Pyxis no options", func(t *testing.T) {
		result := generateSpankConfig(&values.SlurmCluster{
			PlugStackConfig: slurmv1.PlugStackConfig{
				Pyxis: slurmv1.PluginConfigPyxis{},
			},
		}).Render()
		assert.NotEmpty(t, result)
		assert.Contains(t, result, "optional spank_pyxis.so runtime_path=/run/pyxis execute_entrypoint=0 container_scope=global sbatch_support=1 importer= use_squashfuse=0")
	})

	t.Run("Pyxis options", func(t *testing.T) {
		result := generateSpankConfig(&values.SlurmCluster{
			PlugStackConfig: slurmv1.PlugStackConfig{
				Pyxis: slurmv1.PluginConfigPyxis{
					Required:     ptr.To(true),
					ImporterPath: "/opt/importer.sh",
				},
			},
		}).Render()
		assert.NotEmpty(t, result)
		assert.Contains(t, result, "required spank_pyxis.so runtime_path=/run/pyxis execute_entrypoint=0 container_scope=global sbatch_support=1 importer=/opt/importer.sh use_squashfuse=0")
	})

	t.Run("Pyxis direct SquashFS options", func(t *testing.T) {
		result := generateSpankConfig(&values.SlurmCluster{
			PlugStackConfig: slurmv1.PlugStackConfig{
				Pyxis: slurmv1.PluginConfigPyxis{
					Required:      ptr.To(true),
					UseSquashfuse: ptr.To(true),
					ImporterPath:  "/opt/importer.sh",
				},
			},
		}).Render()
		assert.NotEmpty(t, result)
		assert.Contains(t, result, "required spank_pyxis.so runtime_path=/run/pyxis execute_entrypoint=0 container_scope=global sbatch_support=1 importer=/opt/importer.sh use_squashfuse=1")
	})

	t.Run("NCCL Debug no options", func(t *testing.T) {
		result := generateSpankConfig(&values.SlurmCluster{
			PlugStackConfig: slurmv1.PlugStackConfig{
				NcclDebug: slurmv1.PluginConfigNcclDebug{},
			},
		}).Render()
		assert.NotEmpty(t, result)
		assert.Contains(t, result, "optional spanknccldebug.so enabled=0 log-level=INFO out-file=0 out-dir=/opt/soperator-outputs/local/nccl_logs out-stdout=0")
	})

	t.Run("NCCL Debug options", func(t *testing.T) {
		result := generateSpankConfig(&values.SlurmCluster{
			PlugStackConfig: slurmv1.PlugStackConfig{
				NcclDebug: slurmv1.PluginConfigNcclDebug{
					Required:        true,
					Enabled:         ptr.To(true),
					LogLevel:        "TRACE",
					OutputToFile:    true,
					OutputDirectory: "/tmp",
					OutputToStdOut:  true,
				},
			},
		}).Render()
		assert.NotEmpty(t, result)
		assert.Contains(t, result, "required spanknccldebug.so enabled=1 log-level=TRACE out-file=1 out-dir=/tmp out-stdout=1")
	})

	t.Run("NCCL Inspector Pre-Configuration no options", func(t *testing.T) {
		result := generateSpankConfig(&values.SlurmCluster{
			PlugStackConfig: slurmv1.PlugStackConfig{
				NcclInspectorPreConf: slurmv1.PluginConfigNcclInspectorPreConf{},
			},
		}).Render()
		assert.NotEmpty(t, result)
		assert.Contains(t, result, "optional spank_nccl_inspector_preconf.so enabled=0 dump-dir=/opt/soperator-outputs/shared/nccl_profiles/%j/%s dump-verbose=0 dump-thread-interval-microseconds=1000000")
	})

	t.Run("NCCL Inspector Pre-Configuration options", func(t *testing.T) {
		result := generateSpankConfig(&values.SlurmCluster{
			PlugStackConfig: slurmv1.PlugStackConfig{
				NcclInspectorPreConf: slurmv1.PluginConfigNcclInspectorPreConf{
					Required:                       ptr.To(true),
					Enabled:                        ptr.To(true),
					ProfilerPlugin:                 "/usr/lib/a.so",
					DumpDir:                        "/tmp",
					DumpVerbose:                    ptr.To(true),
					DumpThreadIntervalMicroseconds: 500,
				},
			},
		}).Render()
		assert.NotEmpty(t, result)
		assert.Contains(t, result, "required spank_nccl_inspector_preconf.so enabled=1 profiler-plugin=/usr/lib/a.so dump-dir=/tmp dump-verbose=1 dump-thread-interval-microseconds=500")
	})

	t.Run("Custom not provided", func(t *testing.T) {
		result := generateSpankConfig(&values.SlurmCluster{
			PlugStackConfig: slurmv1.PlugStackConfig{
				CustomPlugins: []slurmv1.PluginConfigCustom{},
			},
		}).Render()
		assert.NotEmpty(t, result)
		assert.Equal(t, 4, len(strings.Split(result, "\n")))
	})

	t.Run("Custom no options", func(t *testing.T) {
		result := generateSpankConfig(&values.SlurmCluster{
			PlugStackConfig: slurmv1.PlugStackConfig{
				CustomPlugins: []slurmv1.PluginConfigCustom{{
					Path: "/lol/kek.so",
				}},
			},
		}).Render()
		assert.NotEmpty(t, result)
		assert.Equal(t, 5, len(strings.Split(result, "\n")))
		assert.Contains(t, result, "optional /lol/kek.so")
	})

	t.Run("Custom options", func(t *testing.T) {
		result := generateSpankConfig(&values.SlurmCluster{
			PlugStackConfig: slurmv1.PlugStackConfig{
				CustomPlugins: []slurmv1.PluginConfigCustom{{
					Required: true,
					Path:     "/lol/kek.so",
					Arguments: map[string]string{
						"lol": "kek",
					},
				}, {
					Required: true,
					Path:     "/kek/lol.so",
					Arguments: map[string]string{
						"kek": "lol",
					},
				}},
			},
		}).Render()
		assert.NotEmpty(t, result)
		assert.Equal(t, 6, len(strings.Split(result, "\n")))
		assert.Contains(t, result, "required /lol/kek.so lol=kek")
		assert.Contains(t, result, "required /kek/lol.so kek=lol")
	})
}

func Test_RenderRealMemorySlurmd(t *testing.T) {
	tests := []struct {
		name           string
		container      corev1.ResourceRequirements
		resourceMemory string // Original memory resource as a string (e.g., "512Mi", "1G")
		expectedValue  int64  // Expected memory value in mebibytes
	}{
		{
			name: "Valid memory resource - 512Mi",
			container: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("512Mi"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("512Mi"),
				},
			},
			resourceMemory: "512Mi", // Input memory value
			expectedValue:  512,     // Expected value in MiB
		},
		{
			name: "Valid memory resource - 1G",
			container: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("1G"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("1G"),
				},
			},
			resourceMemory: "1G", // Input memory value
			expectedValue:  953,  // Expected value in MiB (1G = 1024MB, 1024MB / 1.048576 = 953MiB)
		},
		{
			name: "Valid memory resource - 1000MB",
			container: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("1000M"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("1000M"),
				},
			},
			resourceMemory: "1000M", // Input memory value
			expectedValue:  953,     // Expected value in MiB (1000MB / 1.048576 = 953MiB)
		},
		{
			name:           "No memory resource",
			container:      corev1.ResourceRequirements{},
			resourceMemory: "", // No memory specified
			expectedValue:  0,  // Expected value in MiB
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Call the function under test
			value := RenderRealMemorySlurmd(tt.container)

			// Validate the value
			if value != tt.expectedValue {
				t.Errorf("renderRealMemorySlurmd() = %v, expectedValue %v (from %s)", value, tt.expectedValue, tt.resourceMemory)
			}
		})
	}
}

func TestAddNodesToSlurmConfig(t *testing.T) {
	tests := []struct {
		name     string
		cluster  *values.SlurmCluster
		expected string
	}{
		{
			name: "Single nodeset with AutoResume enabled",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeA",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 1,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Features:   []string{"a", "b"},
								AutoResume: ptr.To(true),
								Static:     "Gres=gpu:nvidia-a100:4 NodeCPUs=64 Boards=1 SocketsPerBoard=2 CoresPerSocket=32 ThreadsPerCode=1 Feature=c,d",
							},
						},
					},
				},
			},
			expected: "NodeName=nodeA-0 State=CLOUD NodeAddr=nodeA-0.slurm-test-nodeset-svc.soperator.svc.cluster.local RealMemory=2048 Feature=a,b Gres=gpu:nvidia-a100:4 NodeCPUs=64 Boards=1 SocketsPerBoard=2 CoresPerSocket=32 ThreadsPerCode=1",
		},
		{
			name: "Single nodeset with AutoResume disabled",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeA",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 1,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								AutoResume: ptr.To(false),
							},
						},
					},
				},
			},
			expected: "NodeName=nodeA-0 State=CLOUD NodeAddr=nodeA-0.slurm-test-nodeset-svc.soperator.svc.cluster.local RealMemory=2048 AutoResume=Off",
		},
		{
			name: "Single nodeset with AutoSuspendSeconds set to zero",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeA",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 1,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								AutoResume:         ptr.To(false),
								AutoSuspendSeconds: ptr.To[int32](0),
							},
						},
					},
				},
			},
			expected: "NodeName=nodeA-0 State=CLOUD NodeAddr=nodeA-0.slurm-test-nodeset-svc.soperator.svc.cluster.local RealMemory=2048 AutoResume=Off SuspendTime=0",
		},
		{
			name: "Single nodeset with positive AutoSuspendSeconds",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeA",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 1,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								AutoSuspendSeconds: ptr.To[int32](600),
							},
						},
					},
				},
			},
			expected: "NodeName=nodeA-0 State=CLOUD NodeAddr=nodeA-0.slurm-test-nodeset-svc.soperator.svc.cluster.local RealMemory=2048 SuspendTime=600",
		},
		{
			name: "Single nodeset with AutoSuspendSeconds drops SuspendTime from static",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeA",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 1,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								AutoSuspendSeconds: ptr.To[int32](0),
								Static:             `CPUs=4 SuspendTime = 600 suspendtime= 700 Boards=1 Reason="keep SuspendTime=600"`,
							},
						},
					},
				},
			},
			expected: "NodeName=nodeA-0 State=CLOUD NodeAddr=nodeA-0.slurm-test-nodeset-svc.soperator.svc.cluster.local RealMemory=2048 SuspendTime=0 CPUs=4 Boards=1 Reason=\"keep SuspendTime=600\"",
		},
		{
			name: "Single nodeset without AutoSuspendSeconds keeps SuspendTime from static",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeA",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 1,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Static: "CPUs=4 SuspendTime=600",
							},
						},
					},
				},
			},
			expected: "NodeName=nodeA-0 State=CLOUD NodeAddr=nodeA-0.slurm-test-nodeset-svc.soperator.svc.cluster.local RealMemory=2048 CPUs=4 SuspendTime=600",
		},
		{
			name: "Single nodeset without AutoSuspendSeconds keeps Feature and State filtering unchanged",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeA",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 1,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Static: "feature=existing-license Feature = existing-license CPUs=4 Feature=dropped State=DOWN",
							},
						},
					},
				},
			},
			expected: "NodeName=nodeA-0 State=CLOUD NodeAddr=nodeA-0.slurm-test-nodeset-svc.soperator.svc.cluster.local RealMemory=2048 feature=existing-license Feature = existing-license CPUs=4",
		},
		{
			name: "Single nodeset with AutoSuspendSeconds keeps Feature and State filtering unchanged",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeA",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 1,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								AutoSuspendSeconds: ptr.To[int32](0),
								Static:             "feature=existing-license Feature = existing-license SuspendTime = 600 Feature=dropped State=DOWN CPUs=4\tFeature=existing-license",
							},
						},
					},
				},
			},
			expected: "NodeName=nodeA-0 State=CLOUD NodeAddr=nodeA-0.slurm-test-nodeset-svc.soperator.svc.cluster.local RealMemory=2048 SuspendTime=0 feature=existing-license Feature = existing-license CPUs=4\tFeature=existing-license",
		},
		{
			name: "Single nodeset with multiple replicas and AutoResume unspecified",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeB",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 3,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("4Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Static: "Gres=gpu:nvidia-a100:8 NodeCPUs=128 Boards=1 SocketsPerBoard=4 CoresPerSocket=32 ThreadsPerCode=1",
							},
						},
					},
				},
			},
			expected: "NodeName=nodeB-[0-2] State=CLOUD NodeAddr=nodeB-[0-2].slurm-test-nodeset-svc.soperator.svc.cluster.local RealMemory=4096 Gres=gpu:nvidia-a100:8 NodeCPUs=128 Boards=1 SocketsPerBoard=4 CoresPerSocket=32 ThreadsPerCode=1",
		},
		{
			name: "Multiple nodesets with varying replicas",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeC",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 2,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("8Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Static: "Gres=gpu:nvidia-a100:16 NodeCPUs=256 Boards=2 SocketsPerBoard=4 CoresPerSocket=32 ThreadsPerCode=1",
							},
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeD",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 1,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("16Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Static: "Gres=gpu:nvidia-a100:32 NodeCPUs=512 Boards=4 SocketsPerBoard=4 CoresPerSocket=32 ThreadsPerCode=1",
							},
						},
					},
				},
			},
			expected: "NodeName=nodeC-[0-1] State=CLOUD NodeAddr=nodeC-[0-1].slurm-test-nodeset-svc.soperator.svc.cluster.local RealMemory=8192 Gres=gpu:nvidia-a100:16 NodeCPUs=256 Boards=2 SocketsPerBoard=4 CoresPerSocket=32 ThreadsPerCode=1\n" +
				"NodeName=nodeD-0 State=CLOUD NodeAddr=nodeD-0.slurm-test-nodeset-svc.soperator.svc.cluster.local RealMemory=16384 Gres=gpu:nvidia-a100:32 NodeCPUs=512 Boards=4 SocketsPerBoard=4 CoresPerSocket=32 ThreadsPerCode=1",
		},
		{
			name: "Nodeset with zero replicas",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeE",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 0,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Static: "Gres=gpu:nvidia-a100:4 NodeCPUs=64 Boards=1 SocketsPerBoard=2 CoresPerSocket=32 ThreadsPerCode=1",
							},
						},
					},
				},
			},
			expected: "#WARNING: NodeSet nodeE has 0 replicas, skipping",
		},
		{
			name: "Nodeset with zero replicas",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{},
			},
			expected: "#WARNING: No nodesets defined in structured configuration!",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := &renderutils.PropertiesConfig{}
			AddNodesToSlurmConfig(res, tt.cluster)
			result := res.Render()

			// Check if the expected string is present in the result
			if !strings.Contains(result, tt.expected) {
				t.Errorf("Expected string not found in result.\nExpected to contain:\n%s\n\nGot:\n%s", tt.expected, result)
			}
		})
	}
}

func TestAddNodeSetsToSlurmConfig(t *testing.T) {
	tests := []struct {
		name     string
		cluster  *values.SlurmCluster
		expected string
	}{
		{
			name: "Single nodeset with 1 replica",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeA",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 1,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Static: "Gres=gpu:nvidia-a100:4 NodeCPUs=64 Boards=1 SocketsPerBoard=2 CoresPerSocket=32 ThreadsPerCode=1",
							},
						},
					},
				},
			},
			expected: "NodeSet=nodeA Nodes=nodeA-0",
		},
		{
			name: "Single nodeset with multiple replicas",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeB",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 3,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("4Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Static: "Gres=gpu:nvidia-a100:8 NodeCPUs=128 Boards=1 SocketsPerBoard=4 CoresPerSocket=32 ThreadsPerCode=1",
							},
						},
					},
				},
			},
			expected: "NodeSet=nodeB Nodes=nodeB-[0-2]",
		},
		{
			name: "Multiple nodesets with varying replicas",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeC",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 2,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("8Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Static: "Gres=gpu:nvidia-a100:16 NodeCPUs=256 Boards=2 SocketsPerBoard=4 CoresPerSocket=32 ThreadsPerCode=1",
							},
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeD",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 1,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("16Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Static: "Gres=gpu:nvidia-a100:32 NodeCPUs=512 Boards=4 SocketsPerBoard=4 CoresPerSocket=32 ThreadsPerCode=1",
							},
						},
					},
				},
			},
			expected: "NodeSet=nodeC Nodes=nodeC-[0-1]\n" +
				"NodeSet=nodeD Nodes=nodeD-0",
		},
		{
			name: "Nodeset with zero replicas",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "nodeE",
							Namespace: "soperator",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 0,
							Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
								Resources: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							NodeConfig: slurmv1alpha1.NodeConfig{
								Static: "Gres=gpu:nvidia-a100:4 NodeCPUs=64 Boards=1 SocketsPerBoard=2 CoresPerSocket=32 ThreadsPerCode=1",
							},
						},
					},
				},
			},
			expected: "#WARNING: NodeSet nodeE has 0 replicas, skipping",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := &renderutils.PropertiesConfig{}
			AddNodeSetsToSlurmConfig(res, tt.cluster)
			result := res.Render()

			// Check if the expected string is present in the result
			if !strings.Contains(result, tt.expected) {
				t.Errorf("Expected string not found in result.\nExpected to contain:\n%s\n\nGot:\n%s", tt.expected, result)
			}
		})
	}
}

// gpuNodeSetWithReplicas builds a NodeSet a user-defined topology can cover: CPU-only NodeSets are
// pulled out of those and described by the generated flat topology instead.
func gpuNodeSetWithReplicas(name string, replicas int32) slurmv1alpha1.NodeSet {
	nodeSet := nodeSetWithReplicas(name, replicas)
	nodeSet.Spec.GPU.Enabled = true
	return nodeSet
}

func nodeSetWithReplicas(name string, replicas int32) slurmv1alpha1.NodeSet {
	return slurmv1alpha1.NodeSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "soperator",
		},
		Spec: slurmv1alpha1.NodeSetSpec{
			Replicas: replicas,
		},
	}
}

func nodeSetWithAggregateSlurmNodeSets(name string, replicas int32, aggregates ...string) slurmv1alpha1.NodeSet {
	nodeSet := nodeSetWithReplicas(name, replicas)
	nodeSet.Spec.AggregateSlurmNodeSets = aggregates
	return nodeSet
}

func TestAddNodeSetsToSlurmConfig_AggregateSlurmNodeSets(t *testing.T) {
	tests := []struct {
		name     string
		nodeSets []slurmv1alpha1.NodeSet
		expected []string
	}{
		{
			name: "Aggregate of several NodeSets",
			nodeSets: []slurmv1alpha1.NodeSet{
				nodeSetWithAggregateSlurmNodeSets("worker-rack0", 18, "worker"),
				nodeSetWithAggregateSlurmNodeSets("worker-rack1", 18, "worker"),
				nodeSetWithReplicas("cpu", 2),
			},
			expected: []string{
				"#NodeSet section",
				"NodeSet=worker-rack0 Nodes=worker-rack0-[0-17]",
				"NodeSet=worker-rack1 Nodes=worker-rack1-[0-17]",
				"NodeSet=cpu Nodes=cpu-[0-1]",
				"NodeSet=worker Nodes=worker-rack0-[0-17],worker-rack1-[0-17]",
			},
		},
		{
			name: "NodeSet belonging to several aggregates",
			nodeSets: []slurmv1alpha1.NodeSet{
				nodeSetWithAggregateSlurmNodeSets("rack0", 18, "dept1", "all"),
				nodeSetWithAggregateSlurmNodeSets("rack1", 1, "dept2", "all"),
			},
			expected: []string{
				"#NodeSet section",
				"NodeSet=rack0 Nodes=rack0-[0-17]",
				"NodeSet=rack1 Nodes=rack1-0",
				"NodeSet=all Nodes=rack0-[0-17],rack1-0",
				"NodeSet=dept1 Nodes=rack0-[0-17]",
				"NodeSet=dept2 Nodes=rack1-0",
			},
		},
		{
			name: "Scaled down members are left out of the aggregate",
			nodeSets: []slurmv1alpha1.NodeSet{
				nodeSetWithAggregateSlurmNodeSets("worker-rack0", 18, "worker"),
				nodeSetWithAggregateSlurmNodeSets("worker-rack1", 0, "worker"),
			},
			expected: []string{
				"#NodeSet section",
				"NodeSet=worker-rack0 Nodes=worker-rack0-[0-17]",
				"#WARNING: NodeSet worker-rack1 has 0 replicas, skipping",
				"NodeSet=worker Nodes=worker-rack0-[0-17]",
			},
		},
		{
			name: "Aggregate without replicas is skipped",
			nodeSets: []slurmv1alpha1.NodeSet{
				nodeSetWithAggregateSlurmNodeSets("worker-rack0", 0, "worker"),
			},
			expected: []string{
				"#NodeSet section",
				"#WARNING: NodeSet worker-rack0 has 0 replicas, skipping",
				"#WARNING: Aggregate Slurm NodeSet worker has 0 replicas, skipping",
			},
		},
		{
			name: "Aggregate shadowed by a NodeSet with the same name is skipped",
			nodeSets: []slurmv1alpha1.NodeSet{
				nodeSetWithReplicas("worker", 2),
				nodeSetWithAggregateSlurmNodeSets("worker-rack0", 18, "worker"),
			},
			expected: []string{
				"#NodeSet section",
				"NodeSet=worker Nodes=worker-[0-1]",
				"NodeSet=worker-rack0 Nodes=worker-rack0-[0-17]",
				"#WARNING: Aggregate Slurm NodeSet worker matches the name of a NodeSet, skipping",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := &renderutils.PropertiesConfig{}
			AddNodeSetsToSlurmConfig(res, &values.SlurmCluster{NodeSets: tt.nodeSets})

			assert.Equal(t, strings.Join(tt.expected, "\n"), res.Render())
		})
	}
}

func TestAddPartitionsToSlurmConfig(t *testing.T) {
	tests := []struct {
		name        string
		cluster     *values.SlurmCluster
		expected    []string
		notExpected []string
	}{
		{
			name: "Single partition with isAll",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{
						{
							Name:   "main",
							IsAll:  true,
							Config: "Default=YES PriorityTier=10 MaxTime=INFINITE State=UP",
						},
					},
				},
			},
			expected: []string{"PartitionName=main Nodes=ALL Default=YES PriorityTier=10 MaxTime=INFINITE State=UP"},
		},
		{
			name: "Partition bound to a named topology",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{gpuNodeSetWithReplicas("h100", 4)},
				Topology: &slurmv1.Topology{
					Topologies: []slurmv1.NamedTopology{
						{Name: "ib-gpu", Topo: slurmv1.TopologyPlugin{Type: consts.SlurmTopologyTypeBlock}},
					},
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{
						{
							Name:        "gpu",
							IsAll:       true,
							TopologyRef: "ib-gpu",
							Config:      "Default=YES State=UP",
						},
					},
				},
			},
			expected: []string{"PartitionName=gpu Nodes=ALL Topology=ib-gpu Default=YES State=UP"},
		},
		{
			name: "Partition bound to a declared but unpopulated topology keeps the binding",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{gpuNodeSetWithReplicas("h100", 4)},
				Topology: &slurmv1.Topology{
					Topologies: []slurmv1.NamedTopology{
						{
							Name:        "ghost",
							Topo:        slurmv1.TopologyPlugin{Type: consts.SlurmTopologyTypeBlock},
							NodeSetRefs: []string{"never-applied"},
						},
					},
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{
						{
							Name:        "spooky",
							IsAll:       true,
							TopologyRef: "ghost",
							Config:      "Default=YES State=UP",
						},
					},
				},
			},
			// The topology is written out empty until its NodeSets arrive, so the binding still
			// resolves and must not be dropped.
			expected: []string{"PartitionName=spooky Nodes=ALL Topology=ghost Default=YES State=UP"},
		},
		{
			name: "Partition referencing an undefined topology drops the binding",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{gpuNodeSetWithReplicas("h100", 4)},
				Topology: &slurmv1.Topology{
					Topologies: []slurmv1.NamedTopology{
						{Name: "ib-gpu", Topo: slurmv1.TopologyPlugin{Type: consts.SlurmTopologyTypeBlock}},
					},
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{
						{
							Name:        "gpu",
							IsAll:       true,
							TopologyRef: "not-applied-yet",
							Config:      "Default=YES State=UP",
						},
					},
				},
			},
			expected:    []string{"PartitionName=gpu Nodes=ALL Default=YES State=UP"},
			notExpected: []string{"Topology=not-applied-yet"},
		},
		{
			name: "Single partition with nodeset refs",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					nodeSetWithReplicas("nodeA", 1),
					nodeSetWithReplicas("nodeB", 3),
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{
						{
							Name:        "gpu",
							NodeSetRefs: []string{"nodeA", "nodeB"},
							Config:      "Default=NO PriorityTier=5 State=UP",
						},
					},
				},
			},
			expected: []string{"PartitionName=gpu Nodes=nodeA,nodeB Default=NO PriorityTier=5 State=UP"},
		},
		{
			name: "Multiple partitions with varying configurations",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					nodeSetWithReplicas("nodeC", 2),
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{
						{
							Name:        "high-priority",
							NodeSetRefs: []string{"nodeC"},
							Config:      "Default=YES PriorityTier=10 State=UP",
						},
						{
							Name:   "all-nodes",
							IsAll:  true,
							Config: "Default=NO PriorityTier=1 State=UP",
						},
					},
				},
			},
			expected: []string{
				"PartitionName=high-priority Nodes=nodeC Default=YES PriorityTier=10 State=UP",
				"PartitionName=all-nodes Nodes=ALL Default=NO PriorityTier=1 State=UP",
			},
		},
		{
			name: "Partition with no nodeset refs and not isAll",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{
						{
							Name:   "invalid",
							Config: "Default=NO State=UP",
						},
					},
				},
			},
			expected: []string{"#WARNING: Partition invalid has no nodeset refs and is not 'all', skipping"},
		},
		{
			name: "Partition referencing a nodeset that does not exist yet",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					nodeSetWithReplicas("nodeA", 1),
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{
						{
							Name:        "gpu",
							NodeSetRefs: []string{"nodeA", "missing"},
							Config:      "Default=NO State=UP",
						},
					},
				},
			},
			expected: []string{
				"#WARNING: Partition gpu references NodeSet missing ignored: NodeSet does not exist",
				"PartitionName=gpu Nodes=nodeA Default=NO State=UP",
			},
			notExpected: []string{"Nodes=nodeA,missing"},
		},
		{
			name: "Partition referencing a nodeset with zero replicas",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					nodeSetWithReplicas("nodeA", 2),
					nodeSetWithReplicas("scaled-down", 0),
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{
						{
							Name:        "gpu",
							NodeSetRefs: []string{"scaled-down", "nodeA"},
							Config:      "Default=NO State=UP",
						},
					},
				},
			},
			expected: []string{
				"#WARNING: Partition gpu references NodeSet scaled-down ignored: NodeSet has no replicas",
				"PartitionName=gpu Nodes=nodeA Default=NO State=UP",
			},
		},
		{
			name: "Partition losing all of its nodeset refs keeps an empty node list",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					nodeSetWithReplicas("nodeA", 1),
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{
						{
							Name:        "gpu",
							NodeSetRefs: []string{"missing", "also-missing"},
							Config:      "Default=NO State=UP",
						},
						{
							Name:        "cpu",
							NodeSetRefs: []string{"nodeA"},
							Config:      "Default=YES State=UP",
						},
					},
				},
			},
			expected: []string{
				"#WARNING: Partition gpu references NodeSet missing ignored: NodeSet does not exist",
				"#WARNING: Partition gpu references NodeSet also-missing ignored: NodeSet does not exist",
				"#WARNING: Partition gpu has no usable nodeset refs, rendering it without nodes",
				`PartitionName=gpu Nodes="" Default=NO State=UP`,
				"PartitionName=cpu Nodes=nodeA Default=YES State=UP",
			},
			notExpected: []string{"Nodes=missing"},
		},
		{
			name: "Partitions referencing aggregate Slurm NodeSets",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				NodeSets: []slurmv1alpha1.NodeSet{
					nodeSetWithAggregateSlurmNodeSets("worker-rack0", 18, "worker"),
					nodeSetWithAggregateSlurmNodeSets("worker-rack1", 18, "worker"),
					nodeSetWithAggregateSlurmNodeSets("spare-rack0", 0, "spare"),
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{
						{
							Name:        "gpu",
							NodeSetRefs: []string{"worker"},
							Config:      "Default=YES State=UP",
						},
						{
							Name:        "rack",
							NodeSetRefs: []string{"worker-rack1", "spare"},
							Config:      "Default=NO State=UP",
						},
					},
				},
			},
			expected: []string{
				"PartitionName=gpu Nodes=worker Default=YES State=UP",
				"#WARNING: Partition rack references NodeSet spare ignored: NodeSet has no replicas",
				"PartitionName=rack Nodes=worker-rack1 Default=NO State=UP",
			},
		},
		{
			name: "No partitions defined",
			cluster: &values.SlurmCluster{
				NamespacedName: types.NamespacedName{
					Namespace: "soperator",
					Name:      "slurm-test",
				},
				PartitionConfiguration: values.PartitionConfiguration{
					ConfigType: "structured",
					Partitions: []slurmv1.Partition{},
				},
			},
			expected: []string{"#WARNING: No partitions defined in structured configuration!"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := &renderutils.PropertiesConfig{}
			AddPartitionsToSlurmConfig(res, tt.cluster)
			result := res.Render()

			for _, expected := range tt.expected {
				assert.Contains(t, result, expected)
			}
			for _, notExpected := range tt.notExpected {
				assert.NotContains(t, result, notExpected)
			}
		})
	}
}

func TestAddNodesToGresConfig(t *testing.T) {
	tests := []struct {
		name     string
		cluster  *values.SlurmCluster
		expected string
	}{
		{
			name: "Empty NodeSets",
			cluster: &values.SlurmCluster{
				NodeSets: []slurmv1alpha1.NodeSet{},
			},
			expected: `
#Nodes section
#WARNING: No nodesets defined in structured configuration!`,
		},
		{
			name: "NodeSets without replicas",
			cluster: &values.SlurmCluster{
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "a",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 0,
							NodeConfig: slurmv1alpha1.NodeConfig{
								GRESConfig: []string{"lol"},
							},
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "b",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 0,
							NodeConfig: slurmv1alpha1.NodeConfig{
								GRESConfig: []string{"kek"},
							},
						},
					},
				},
			},
			expected: `
#Nodes section
#WARNING: NodeSet a has 0 replicas, skipping
#WARNING: NodeSet b has 0 replicas, skipping
`,
		},
		{
			name: "One NodeSet with custom config",
			cluster: &values.SlurmCluster{
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "worker",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 4,
							NodeConfig: slurmv1alpha1.NodeConfig{
								GRESConfig: []string{
									"AutoDetect=off Name=gpu Type=nvidia_h200 File=/dev/nvidia[0-7] Cores=0-63 Flags=nvidia_gpu_env",
								},
							},
						},
					},
				},
			},
			expected: `
#Nodes section
#NodeSet worker:
NodeName=worker-[0-3] AutoDetect=off Name=gpu Type=nvidia_h200 File=/dev/nvidia[0-7] Cores=0-63 Flags=nvidia_gpu_env
`,
		},
		{
			name: "Multi-line custom configs",
			cluster: &values.SlurmCluster{
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "worker-h100",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 4,
							NodeConfig: slurmv1alpha1.NodeConfig{
								GRESConfig: []string{
									"AutoDetect=off Name=gpu Type=nvidia_h100 File=/dev/nvidia[0-3] Cores=32-63 Flags=nvidia_gpu_env",
									"AutoDetect=off Name=gpu Type=nvidia_h100 File=/dev/nvidia[4-7] Cores=0-31 Flags=nvidia_gpu_env",
								},
							},
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "worker-h200",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 8,
							NodeConfig: slurmv1alpha1.NodeConfig{
								GRESConfig: []string{
									"AutoDetect=off Name=gpu Type=nvidia_h200 File=/dev/nvidia[0-7] Cores=0-63 Flags=nvidia_gpu_env",
								},
							},
						},
					},
				},
			},
			expected: `
#Nodes section
#NodeSet worker-h100:
NodeName=worker-h100-[0-3] AutoDetect=off Name=gpu Type=nvidia_h100 File=/dev/nvidia[0-3] Cores=32-63 Flags=nvidia_gpu_env
NodeName=worker-h100-[0-3] AutoDetect=off Name=gpu Type=nvidia_h100 File=/dev/nvidia[4-7] Cores=0-31 Flags=nvidia_gpu_env
#NodeSet worker-h200:
NodeName=worker-h200-[0-7] AutoDetect=off Name=gpu Type=nvidia_h200 File=/dev/nvidia[0-7] Cores=0-63 Flags=nvidia_gpu_env
`,
		},
		{
			name: "NodeSets without custom configs",
			cluster: &values.SlurmCluster{
				NodeSets: []slurmv1alpha1.NodeSet{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "worker-h100",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 4,
							NodeConfig: slurmv1alpha1.NodeConfig{
								GRESConfig: []string{
									"AutoDetect=off Name=gpu Type=nvidia_h100 File=/dev/nvidia[0-3] Cores=32-63 Flags=nvidia_gpu_env",
									"AutoDetect=off Name=gpu Type=nvidia_h100 File=/dev/nvidia[4-7] Cores=0-31 Flags=nvidia_gpu_env",
								},
							},
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "worker-h200",
						},
						Spec: slurmv1alpha1.NodeSetSpec{
							Replicas: 8,
							NodeConfig: slurmv1alpha1.NodeConfig{
								GRESConfig: nil,
							},
						},
					},
				},
			},
			expected: `
#Nodes section
#NodeSet worker-h100:
NodeName=worker-h100-[0-3] AutoDetect=off Name=gpu Type=nvidia_h100 File=/dev/nvidia[0-3] Cores=32-63 Flags=nvidia_gpu_env
NodeName=worker-h100-[0-3] AutoDetect=off Name=gpu Type=nvidia_h100 File=/dev/nvidia[4-7] Cores=0-31 Flags=nvidia_gpu_env
#NodeSet worker-h200:
#No custom configuration provided
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := &renderutils.PropertiesConfig{}
			AddNodesToGresConfig(res, tt.cluster)
			result := res.Render()

			if strings.TrimSpace(result) != strings.TrimSpace(tt.expected) {
				t.Errorf("Unexpected gres.conf\n wanted:\n %s\n got:\n%s", tt.expected, result)
			}
		})
	}
}

func TestRenderSlurmConfigMapSuspendTimeout(t *testing.T) {
	cluster := &values.SlurmCluster{SlurmConfig: slurmv1.SlurmConfig{SuspendTimeout: ptr.To[int32](300)}}
	config := generateSlurmConfig(cluster).Render()
	assert.Contains(t, config, "SuspendTimeout=300")
	assert.Equal(t, 1, strings.Count(config, "SuspendTimeout="))
}
