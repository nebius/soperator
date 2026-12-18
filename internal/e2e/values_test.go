package e2e

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUbuntuCPUProfile(t *testing.T) {
	cpu := Profile{
		Labels: []string{"auto-cpu"}, NebiusProjectID: "kcs",
		NodeSets: []NodeSetDef{{Name: "worker-cpu", Platform: "cpu-d3", Preset: "8vcpu-32gb", Size: 2}},
	}
	for _, tc := range []struct {
		name                       string
		enabled, main, wantProfile bool
	}{
		{name: "before activation", main: true},
		{name: "release branch", enabled: true},
		{name: "main after activation", enabled: true, main: true, wantProfile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profiles := map[string]Profile{"KCS_CPU": cpu}
			if tc.enabled {
				variant := cpu
				variant.Labels = []string{"auto-cpu-ubuntu-26-04"}
				variant.AllowedBranches = []string{"main"}
				variant.UbuntuVersion = "26.04"
				profiles["KCS_CPU_UBUNTU_26_04"] = variant
			}
			rawConfig, err := json.Marshal(E2EConfig{Profiles: profiles})
			require.NoError(t, err)
			t.Setenv("E2E_CONFIG", string(rawConfig))
			ref := "refs/heads/soperator-release-5.0"
			if tc.main {
				ref = "refs/heads/main"
			}
			t.Setenv("GITHUB_REF", ref)
			cfg, err := LoadE2EConfig()
			require.NoError(t, err)
			base := cfg.Profiles["KCS_CPU"]
			require.Equal(t, []string{"KCS_CPU"}, cfg.Candidates("auto-cpu"))
			vars, err := overrideTestValues(map[string]any{}, Config{SoperatorVersion: "6.0.0", Profile: base})
			require.NoError(t, err)
			assert.NotContains(t, vars, "ubuntu_version")

			profile, ok := cfg.Profiles["KCS_CPU_UBUNTU_26_04"]
			require.Equal(t, tc.enabled, ok)
			if !tc.wantProfile {
				assert.Empty(t, cfg.Candidates("auto-cpu-ubuntu-26-04"))
				return
			}
			assert.Equal(t, []string{"KCS_CPU_UBUNTU_26_04"}, cfg.Candidates("auto-cpu-ubuntu-26-04"))
			assert.Equal(t, base.NebiusProjectID, profile.NebiusProjectID)
			assert.Equal(t, base.NodeSets, profile.NodeSets)
			raw, err := profile.YAML()
			require.NoError(t, err)
			selected, err := ParseProfile(raw)
			require.NoError(t, err)
			vars, err = overrideTestValues(map[string]any{}, Config{SoperatorVersion: "6.0.0", Profile: selected})
			require.NoError(t, err)
			assert.Equal(t, "26.04", vars["ubuntu_version"])
		})
	}
}

func TestUbuntu2604RejectsMixedWorkers(t *testing.T) {
	p := mixedGPUProfile()
	p.UbuntuVersion = "26.04"
	require.ErrorContains(t, p.Validate(), "requires CPU-only nodesets")
}

func TestOverrideTestValuesMixedProfile(t *testing.T) {
	p := mixedGPUProfile()
	vars, err := overrideTestValues(map[string]interface{}{}, Config{SoperatorVersion: "5.0.0", Profile: p})
	require.NoError(t, err)
	data, err := json.Marshal(vars)
	require.NoError(t, err)
	var rendered struct {
		Workers []struct {
			Name     string `json:"name"`
			Size     int    `json:"size"`
			Resource struct {
				Platform string `json:"platform"`
				Preset   string `json:"preset"`
			} `json:"resource"`
			GPUCluster *struct {
				Fabric string `json:"infiniband_fabric"`
			} `json:"gpu_cluster"`
			CreatePartition bool `json:"create_partition"`
		} `json:"slurm_nodeset_workers"`
		Partitions []struct {
			Name             string   `json:"name"`
			IsAll            bool     `json:"is_all"`
			SlurmNodeSetRefs []string `json:"slurm_nodeset_refs"`
			Topology         string   `json:"topology"`
			Config           string   `json:"config"`
		} `json:"slurm_nodesets_partitions"`
	}
	require.NoError(t, json.Unmarshal(data, &rendered))
	require.Len(t, rendered.Workers, 3)
	var total int
	for i, worker := range rendered.Workers {
		ns := p.NodeSets[i]
		assert.Equal(t, ns.Name, worker.Name)
		assert.Equal(t, ns.Size, worker.Size)
		assert.Equal(t, ns.Platform, worker.Resource.Platform)
		assert.Equal(t, ns.Preset, worker.Resource.Preset)
		assert.True(t, worker.CreatePartition)
		total += worker.Size
		if ns.InfinibandFabric == "" {
			assert.Nil(t, worker.GPUCluster)
			continue
		}
		require.NotNil(t, worker.GPUCluster)
		assert.Equal(t, ns.InfinibandFabric, worker.GPUCluster.Fabric)
	}
	assert.Equal(t, 6, total)
	require.Len(t, rendered.Partitions, 4)
	assert.Equal(t, "main", rendered.Partitions[0].Name)
	assert.True(t, rendered.Partitions[0].IsAll)
	assert.Contains(t, rendered.Partitions[0].Config, "Default=YES")
	assert.Equal(t, "hidden", rendered.Partitions[1].Name)
	assert.True(t, rendered.Partitions[1].IsAll)
	assert.Contains(t, rendered.Partitions[1].Config, "Hidden=YES")
	for i, partition := range rendered.Partitions[2:] {
		assert.Equal(t, p.Partitions[i].Name, partition.Name)
		assert.Equal(t, p.Partitions[i].NodeSets, partition.SlurmNodeSetRefs)
		assert.False(t, partition.IsAll)
		assert.Equal(t, "flat", partition.Topology)
		assert.Contains(t, partition.Config, "Default=NO")
	}
}

func TestOverrideTestValuesDefaultPartitions(t *testing.T) {
	vars, err := overrideTestValues(map[string]interface{}{}, Config{SoperatorVersion: "5.0.0", Profile: validProfile()})
	require.NoError(t, err)
	partitions, ok := vars["slurm_nodesets_partitions"].([]interface{})
	require.True(t, ok)
	require.Len(t, partitions, 2)
	assert.Equal(t, "main", partitions[0].(map[string]interface{})["name"])
	assert.Equal(t, "hidden", partitions[1].(map[string]interface{})["name"])
}

func TestOverrideTestValuesSSHFeatures(t *testing.T) {
	for _, profile := range []Profile{
		validProfile(),
		mixedGPUProfile(),
		{NodeSets: []NodeSetDef{{Name: "cpu", Platform: "cpu-d3", Preset: "16vcpu-64gb", Size: 1}}},
	} {
		vars, err := overrideTestValues(map[string]interface{}{}, Config{SoperatorVersion: "5.0.0", Profile: profile})
		require.NoError(t, err)
		assert.Equal(t, map[string]interface{}{
			"enabled": true,
			"spec": map[string]interface{}{
				"size_gibibytes":  93,
				"filesystem_type": "ext4",
				"disk_type":       "NETWORK_SSD_IO_M3",
			},
		}, vars["slurm_login_image_disk"])
		assert.Equal(t, true, vars["slurm_login_user_isolation_enabled"])
		policy, ok := vars["pam_slurm_adopt"].(map[string]interface{})
		require.True(t, ok)
		assert.Equal(t, true, policy["enabled"])
		assert.Equal(t, []string{"bob", "dockeruser"}, policy["exempt_users"])
	}
}

func TestOverrideTestValuesNFS(t *testing.T) {
	for _, tc := range []struct {
		name     string
		version  string
		unstable bool
		enabled  bool
	}{
		{name: "candidate", version: "1.2.2-r2012dad5", unstable: true, enabled: true},
		{name: "stable", version: "1.2.2", enabled: true},
		{name: "disabled", version: "1.2.2-r2012dad5", unstable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nfs := map[string]interface{}{
				"enabled": tc.enabled,
				"spec": map[string]interface{}{
					"version": "1.2.0", "use_stable_repo": true,
					"size_gibibytes": 3720, "threads": 32, "disk_type": "NETWORK_SSD_IO_M3",
					"node_group": map[string]interface{}{"resource": map[string]interface{}{"platform": "cpu-d3"}},
				},
			}
			result, err := overrideTestValues(map[string]interface{}{"nfs_in_k8s": nfs}, Config{
				SoperatorVersion: "4.1.12-r2012dad5", SoperatorUnstable: tc.unstable, NFSVersion: tc.version,
			})
			require.NoError(t, err)
			assert.Equal(t, map[string]interface{}{
				"enabled": true,
				"spec": map[string]interface{}{
					"version": tc.version, "use_stable_repo": !tc.unstable,
					"size_gibibytes": 3720, "threads": 32, "disk_type": "NETWORK_SSD_IO_M3",
					"node_group": map[string]interface{}{"resource": map[string]interface{}{"platform": "cpu-d3"}},
				},
			}, result["nfs_in_k8s"])
		})
	}
}

func TestOverrideTestValuesKeepsReleaseDefaultNFS(t *testing.T) {
	// A recipe that takes the NFS version and registry from the Soperator release has neither
	// attribute, and rejects them when set.
	newSpec := func() map[string]interface{} {
		return map[string]interface{}{
			"size_gibibytes": 3720, "threads": 32, "disk_type": "NETWORK_SSD_IO_M3",
			"node_group": map[string]interface{}{"resource": map[string]interface{}{"platform": "cpu-d3"}},
		}
	}
	for _, unstable := range []bool{false, true} {
		nfs := map[string]interface{}{"enabled": true, "spec": newSpec()}
		result, err := overrideTestValues(map[string]interface{}{"nfs_in_k8s": nfs}, Config{
			SoperatorVersion: "5.0.0", SoperatorUnstable: unstable, NFSVersion: "1.2.3",
		})
		require.NoError(t, err)
		assert.Equal(t, map[string]interface{}{"enabled": true, "spec": newSpec()}, result["nfs_in_k8s"])
	}
}

func TestOverrideTestValuesWithoutNFS(t *testing.T) {
	for _, nfs := range []map[string]interface{}{
		nil,
		{"enabled": false},
		{"enabled": false, "spec": nil},
	} {
		result, err := overrideTestValues(map[string]interface{}{"nfs_in_k8s": nfs}, Config{SoperatorVersion: "5.0.0", NFSVersion: "1.2.2"})
		require.NoError(t, err)
		assert.Equal(t, map[string]interface{}{
			"enabled": true,
			"spec": map[string]interface{}{
				"size_gibibytes": 3720, "disk_type": "NETWORK_SSD_IO_M3", "filesystem_type": "ext4", "threads": 128,
				"node_group": map[string]interface{}{"resource": map[string]interface{}{"platform": "cpu-d3"}},
			},
		}, result["nfs_in_k8s"])
	}
}

func TestOverrideTestValuesUsesTestingActiveChecksScope(t *testing.T) {
	result, err := overrideTestValues(map[string]interface{}{}, Config{SoperatorVersion: "5.0.0"})
	require.NoError(t, err)
	assert.Equal(t, "testing", result["active_checks_scope"])
}

func TestOverrideTestValuesDefaultSSSD(t *testing.T) {
	for _, profile := range []Profile{
		validProfile(),
		{NodeSets: []NodeSetDef{{Name: "cpu", Platform: "cpu-d3", Preset: "16vcpu-64gb", Size: 1}}},
	} {
		vars, err := overrideTestValues(map[string]interface{}{
			"slurm_sssd_enabled":                     false,
			"slurm_sssd_conf_secret_ref_name":        "external-config",
			"slurm_sssd_ldap_ca_config_map_ref_name": "external-ca",
		}, Config{SoperatorVersion: "5.0.0", Profile: profile})
		require.NoError(t, err)
		assert.Equal(t, true, vars["slurm_sssd_enabled"])
		assert.Equal(t, "", vars["slurm_sssd_conf_secret_ref_name"])
		assert.Equal(t, "", vars["slurm_sssd_ldap_ca_config_map_ref_name"])
	}
}

func TestOverrideTestValuesEnablesTailscale(t *testing.T) {
	result, err := overrideTestValues(map[string]interface{}{"tailscale_enabled": false}, Config{SoperatorVersion: "5.0.0"})
	require.NoError(t, err)
	assert.Equal(t, true, result["tailscale_enabled"])
}

func TestOverrideTestValuesCreatesWorkerPartitions(t *testing.T) {
	tfVars := map[string]interface{}{}
	cfg := Config{
		SoperatorVersion: "5.0.0",
		Profile: Profile{
			NodeSets: []NodeSetDef{
				{Name: "cpu", Platform: "cpu-d3", Preset: "16vcpu-64gb", Size: 1},
				{Name: "gpu", Platform: "gpu-h100-sxm", Preset: "8gpu-128vcpu-1600gb", Size: 2},
			},
		},
	}

	got, err := overrideTestValues(tfVars, cfg)
	require.NoError(t, err)
	workers, ok := got["slurm_nodeset_workers"].([]interface{})
	if !ok {
		t.Fatalf("slurm_nodeset_workers has type %T, want []interface{}", got["slurm_nodeset_workers"])
	}

	for i, worker := range workers {
		values, ok := worker.(map[string]interface{})
		if !ok {
			t.Fatalf("slurm_nodeset_workers[%d] has type %T, want map[string]interface{}", i, worker)
		}
		if create, ok := values["create_partition"].(bool); !ok || !create {
			t.Errorf("slurm_nodeset_workers[%d].create_partition = %#v, want true", i, values["create_partition"])
		}
	}
}

func TestOverrideTestValuesLocalNVMe(t *testing.T) {
	const configYAML = `profiles:
  UK_B300:
    nebius_project_id: project-123
    nebius_region: uk-south1
    nebius_tenant_id: tenant-456
    nodesets:
      - name: worker
        platform: gpu-b300-sxm
        preset: 8gpu-192vcpu-2768gb
        size: 2
        infiniband_fabric: uk-south1-a
%s      - name: worker-cpu
        platform: cpu-d3
        preset: 32vcpu-128gb
        size: 2
`
	for _, tc := range []struct {
		name     string
		settings string
		wantJSON string
	}{
		{name: "omitted"},
		{
			name: "enabled with default mount",
			settings: `        local_nvme:
          enabled: true
          device_count: 6
          device_capacity_gigabytes: 3840
`,
			wantJSON: `{"enabled":true,"device_count":6,"device_capacity_gigabytes":3840}`,
		},
		{
			name: "shared release-4.1 config with custom mount",
			settings: `        local_nvme:
          enabled: true
          mount_path: /scratch
          filesystem_type: ext4
          device_count: 6
          device_capacity_gigabytes: 3840
`,
			wantJSON: `{"enabled":true,"mount_path":"/scratch","device_count":6,"device_capacity_gigabytes":3840}`,
		},
		{
			name: "explicitly disabled",
			settings: `        local_nvme:
          enabled: false
`,
			wantJSON: `{"enabled":false}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("E2E_CONFIG", fmt.Sprintf(configYAML, tc.settings))
			config, err := LoadE2EConfig()
			require.NoError(t, err)
			profile := config.Profiles["UK_B300"]
			raw, err := profile.YAML()
			require.NoError(t, err)
			profile, err = ParseProfile(raw)
			require.NoError(t, err)
			require.Equal(t, config.Profiles["UK_B300"], profile)

			vars, err := overrideTestValues(map[string]interface{}{}, Config{SoperatorVersion: "5.0.0", Profile: profile})
			require.NoError(t, err)
			data, err := json.Marshal(vars)
			require.NoError(t, err)
			var decoded struct {
				Workers []map[string]json.RawMessage `json:"slurm_nodeset_workers"`
			}
			require.NoError(t, json.Unmarshal(data, &decoded))
			require.Len(t, decoded.Workers, 2)
			gpu, cpu := decoded.Workers[0], decoded.Workers[1]
			assert.JSONEq(t, `"worker"`, string(gpu["name"]))
			assert.JSONEq(t, `"worker-cpu"`, string(cpu["name"]))
			if tc.wantJSON == "" {
				assert.NotContains(t, gpu, "local_nvme")
			} else {
				assert.JSONEq(t, tc.wantJSON, string(gpu["local_nvme"]))
			}
			assert.NotContains(t, cpu, "local_nvme")
			assert.JSONEq(t, `true`, string(gpu["create_partition"]))
			assert.JSONEq(t, `true`, string(cpu["create_partition"]))
		})
	}
}

func TestOverrideTestValuesEphemeralCPUProfile(t *testing.T) {
	const configYAML = `profiles:
  KCS_CPU_EPHEMERAL:
    nebius_project_id: project-123
    nebius_region: us-central1
    nebius_tenant_id: tenant-456
    nodesets:
      - name: worker-manual
        platform: cpu-d3
        preset: 16vcpu-64gb
        size: 2
        ephemeral: true
      - name: worker-auto
        platform: cpu-d3
        preset: 16vcpu-64gb
        size: 2
        ephemeral: true
        auto_resume: true
      - name: worker
        platform: cpu-d3
        preset: 16vcpu-64gb
        size: 1
    partitions:
      - name: manual
        nodesets: [worker-manual]
      - name: auto
        nodesets: [worker-auto]
        slurm_config: ["SuspendTime=0"]
`
	t.Setenv("E2E_CONFIG", configYAML)
	config, err := LoadE2EConfig()
	require.NoError(t, err)
	profile := config.Profiles["KCS_CPU_EPHEMERAL"]
	raw, err := profile.YAML()
	require.NoError(t, err)
	parsed, err := ParseProfile(raw)
	require.NoError(t, err)
	require.Equal(t, profile, parsed)

	vars, err := overrideTestValues(map[string]interface{}{}, Config{SoperatorVersion: "5.1.0", Profile: parsed})
	require.NoError(t, err)
	data, err := json.Marshal(vars)
	require.NoError(t, err)
	var decoded struct {
		Workers    []map[string]json.RawMessage `json:"slurm_nodeset_workers"`
		Partitions []struct {
			Name   string `json:"name"`
			Config string `json:"config"`
		} `json:"slurm_nodesets_partitions"`
	}
	require.NoError(t, json.Unmarshal(data, &decoded))

	require.Len(t, decoded.Workers, 3)
	for i, want := range []struct{ name, autoResume string }{
		{name: `"worker-manual"`, autoResume: `false`},
		{name: `"worker-auto"`, autoResume: `true`},
	} {
		worker := decoded.Workers[i]
		assert.JSONEq(t, want.name, string(worker["name"]))
		assert.JSONEq(t, `2`, string(worker["size"]))
		assert.JSONEq(t, `true`, string(worker["ephemeral_nodes"]))
		assert.JSONEq(t, `1`, string(worker["initial_number_ephemeral_nodes"]))
		assert.JSONEq(t, want.autoResume, string(worker["auto_resume"]))
		assert.JSONEq(t, `{"enabled":false}`, string(worker["autoscaling"]))
	}
	static := decoded.Workers[2]
	assert.JSONEq(t, `"worker"`, string(static["name"]))
	assert.JSONEq(t, `{"enabled":false}`, string(static["autoscaling"]))
	for _, key := range []string{"ephemeral_nodes", "initial_number_ephemeral_nodes", "auto_resume"} {
		assert.NotContains(t, static, key)
	}

	const base = "Default=NO PriorityTier=10 PreemptMode=OFF MaxTime=INFINITE State=UP OverSubscribe=YES"
	require.Len(t, decoded.Partitions, 4)
	assert.Equal(t, "manual", decoded.Partitions[2].Name)
	assert.Equal(t, base, decoded.Partitions[2].Config)
	assert.Equal(t, "auto", decoded.Partitions[3].Name)
	assert.Equal(t, base+" SuspendTime=0", decoded.Partitions[3].Config)
}

func TestOverrideTestValuesPartitionSlurmConfig(t *testing.T) {
	p := validProfile()
	p.Partitions = []PartitionDef{{Name: "gpu", NodeSets: []string{"worker-gpu"}, SlurmConfig: []string{"SuspendTime=0", "ResumeTimeout=600"}}}
	vars, err := overrideTestValues(map[string]interface{}{}, Config{SoperatorVersion: "5.1.0", Profile: p})
	require.NoError(t, err)
	partitions, ok := vars["slurm_nodesets_partitions"].([]interface{})
	require.True(t, ok)
	require.Len(t, partitions, 3)
	assert.Equal(t,
		"Default=NO PriorityTier=10 PreemptMode=OFF MaxTime=INFINITE State=UP OverSubscribe=YES SuspendTime=0 ResumeTimeout=600",
		partitions[2].(map[string]interface{})["config"])
}

func TestOverrideTestValuesLoginAutoscaling(t *testing.T) {
	for _, version := range []string{"5.0.0", "5.0.0-rabcdef", "v5.1.0", "6.0.0-rc.1"} {
		t.Run(version, func(t *testing.T) {
			for _, original := range []map[string]any{nil, {
				"size": float64(7), "resource": map[string]any{"platform": "cpu-g1"},
				"node_group_enabled": false, "placement_policy_nodes": []string{"host"},
				"autoscaling": map[string]any{"enabled": false, "max_size": 10},
			}} {
				vars := map[string]any{"slurm_nodeset_login": original}
				result, err := overrideTestValues(vars, Config{SoperatorVersion: version})
				require.NoError(t, err)
				got := result["slurm_nodeset_login"].(map[string]any)
				assert.Equal(t, loginAutoscalingInitialSize, got["size"])
				assert.Equal(t, map[string]any{
					"enabled":                           false,
					"min_size":                          loginAutoscalingInitialSize,
					"max_size":                          loginAutoscalingMaxReplicas,
					"target_cpu_utilization_percentage": loginAutoscalingTargetCPU,
				}, got["autoscaling"])
				if original != nil {
					assert.Equal(t, map[string]any{"platform": "cpu-g1"}, got["resource"])
					assert.Equal(t, false, got["node_group_enabled"])
					assert.Equal(t, []string{"host"}, got["placement_policy_nodes"])
				}
			}
		})
	}
	for _, version := range []string{"4.1.18", "4.1.18-rabcdef"} {
		t.Run(version, func(t *testing.T) {
			vars := map[string]any{}
			result, err := overrideTestValues(vars, Config{SoperatorVersion: version})
			require.NoError(t, err)
			assert.NotContains(t, result, "slurm_nodeset_login")
			login := map[string]any{"size": 7, "autoscaling": nil}
			vars["slurm_nodeset_login"] = login
			result, err = overrideTestValues(vars, Config{SoperatorVersion: version})
			require.NoError(t, err)
			assert.Equal(t, map[string]any{"size": 7, "autoscaling": nil}, result["slurm_nodeset_login"])
		})
	}
}

func TestOverrideTestValuesRejectsInvalidSoperatorVersion(t *testing.T) {
	for _, version := range []string{"", "invalid", "5.0.0-", " 5.0.0 "} {
		t.Run(version, func(t *testing.T) {
			vars := map[string]any{"active_checks_scope": "original"}
			result, err := overrideTestValues(vars, Config{SoperatorVersion: version})
			require.ErrorContains(t, err, fmt.Sprintf("parse SOPERATOR_VERSION %q:", version))
			assert.ErrorContains(t, err, "invalid semantic version")
			assert.Nil(t, result)
			assert.Equal(t, map[string]any{"active_checks_scope": "original"}, vars)
		})
	}
}
