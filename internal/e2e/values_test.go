package e2e

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
				"enabled": tc.enabled,
				"spec": map[string]interface{}{
					"version": tc.version, "use_stable_repo": !tc.unstable,
					"size_gibibytes": 3720, "threads": 32, "disk_type": "NETWORK_SSD_IO_M3",
					"node_group": map[string]interface{}{"resource": map[string]interface{}{"platform": "cpu-d3"}},
				},
			}, result["nfs_in_k8s"])
		})
	}
}

func TestOverrideTestValuesProfilePartitions(t *testing.T) {
	p := validProfile()
	p.NodeSets = []NodeSetDef{
		{Name: "worker-h100", Platform: "gpu-h100-sxm", Preset: "8gpu-128vcpu-1600gb", Size: 2},
		{Name: "worker-h200", Platform: "gpu-h200-sxm", Preset: "8gpu-128vcpu-1600gb", Size: 2},
		{Name: "worker-cpu", Platform: "cpu-d3", Preset: "8vcpu-32gb", Size: 2},
	}
	p.Partitions = []PartitionDef{
		{Name: "gpu", NodeSets: []string{"worker-h100", "worker-h200"}},
		{Name: "cpu", NodeSets: []string{"worker-cpu"}},
		{Name: "h100", NodeSets: []string{"worker-h100"}},
		{Name: "h200", NodeSets: []string{"worker-h200"}},
	}
	require.NoError(t, p.Validate())
	vars, err := overrideTestValues(map[string]interface{}{}, Config{SoperatorVersion: "5.0.0", Profile: p})
	require.NoError(t, err)
	partitions := vars["slurm_nodesets_partitions"].([]interface{})
	require.Len(t, partitions, 6)
	assert.Equal(t, "main", partitions[0].(map[string]interface{})["name"])
	assert.Equal(t, "hidden", partitions[1].(map[string]interface{})["name"])
	for i, partition := range p.Partitions {
		got := partitions[i+2].(map[string]interface{})
		assert.Equal(t, partition.Name, got["name"])
		assert.Equal(t, partition.NodeSets, got["slurm_nodeset_refs"])
		assert.Equal(t, false, got["is_all"])
		assert.Equal(t, "flat", got["topology"])
		assert.Contains(t, got["config"], "Default=NO")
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
	result, err := overrideTestValues(map[string]interface{}{}, Config{SoperatorVersion: "5.0.0", NFSVersion: "1.2.2"})
	require.NoError(t, err)
	assert.NotContains(t, result, "nfs_in_k8s")
	result, err = overrideTestValues(map[string]interface{}{"nfs_in_k8s": nil}, Config{SoperatorVersion: "5.0.0", NFSVersion: "1.2.2"})
	require.NoError(t, err)
	assert.Nil(t, result["nfs_in_k8s"])
	for _, nfs := range []map[string]interface{}{
		{"enabled": false},
		{"enabled": false, "spec": nil},
	} {
		expected := map[string]interface{}{}
		for key, value := range nfs {
			expected[key] = value
		}
		result, err = overrideTestValues(map[string]interface{}{"nfs_in_k8s": nfs}, Config{SoperatorVersion: "5.0.0", NFSVersion: "1.2.2"})
		require.NoError(t, err)
		assert.Equal(t, expected, result["nfs_in_k8s"])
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

func TestOverrideTestValuesSSHFeatures(t *testing.T) {
	for _, profile := range []Profile{
		validProfile(),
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
