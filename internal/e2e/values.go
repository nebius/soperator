package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

// Keep these provisioning expectations in sync with
// e2e/acceptance/internal/sharedsteps/login_autoscaling.go in the standalone module.
const (
	loginAutoscalingInitialSize = 2
	loginAutoscalingMaxReplicas = 3
	loginAutoscalingTargetCPU   = 10
)

const (
	// One powered-up worker per ephemeral nodeset leaves the others powered down, as in the manual test runbook.
	initialEphemeralNodes = 1
	customPartitionConfig = "Default=NO PriorityTier=10 PreemptMode=OFF MaxTime=INFINITE State=UP OverSubscribe=YES"
)

func readTFVars(filename string) (map[string]interface{}, error) {
	tfVarsFile, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("read tfvars file %s: %w", filename, err)
	}

	hclFile, diags := hclsyntax.ParseConfig(tfVarsFile, filename, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, fmt.Errorf("parse HCL config %s: %w", filename, diags)
	}

	attrs, diags := hclFile.Body.JustAttributes()
	if diags.HasErrors() {
		return nil, fmt.Errorf("extract HCL attributes from %s: %w", filename, diags)
	}

	values := make(map[string]json.RawMessage, len(attrs))
	for name, attr := range attrs {
		value, diags := attr.Expr.Value(nil)
		if diags.HasErrors() {
			return nil, fmt.Errorf("evaluate HCL attribute %q: %w", name, diags)
		}

		buf, err := ctyjson.Marshal(value, value.Type())
		if err != nil {
			return nil, fmt.Errorf("marshal HCL attribute %q to JSON: %w", name, err)
		}

		values[name] = json.RawMessage(buf)
	}

	output, err := json.MarshalIndent(values, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal values to JSON: %w", err)
	}

	var varsMap map[string]interface{}
	if err := json.Unmarshal(output, &varsMap); err != nil {
		return nil, fmt.Errorf("unmarshal values from JSON: %w", err)
	}

	return varsMap, nil
}

func overrideTestValues(tfVars map[string]interface{}, cfg Config) (map[string]interface{}, error) {
	version, err := semver.NewVersion(cfg.SoperatorVersion)
	if err != nil {
		return nil, fmt.Errorf("parse SOPERATOR_VERSION %q: %w", cfg.SoperatorVersion, err)
	}

	if cfg.Profile.UbuntuVersion != "" {
		tfVars["ubuntu_version"] = cfg.Profile.UbuntuVersion
	}
	tfVars["active_checks_scope"] = "testing"
	tfVars["tailscale_enabled"] = true
	tfVars["slurm_sssd_enabled"] = true
	tfVars["slurm_sssd_conf_secret_ref_name"] = ""
	tfVars["slurm_sssd_ldap_ca_config_map_ref_name"] = ""
	tfVars["slurm_login_image_disk"] = map[string]interface{}{
		"enabled": true,
		"spec": map[string]interface{}{
			"size_gibibytes":  93,
			"filesystem_type": "ext4",
			"disk_type":       "NETWORK_SSD_IO_M3",
		},
	}
	tfVars["slurm_login_user_isolation_enabled"] = true
	// These accounts need worker SSH without a Slurm job. Adoption checks use
	// separate non-exempt users; keep this list in sync with e2e/acceptance/internal/sharedsteps/test_users.go.
	var pamAdoptExemptTestUsers = []string{"bob", "dockeruser"}
	tfVars["pam_slurm_adopt"] = map[string]interface{}{
		"enabled":      true,
		"exempt_users": pamAdoptExemptTestUsers,
	}
	tfVars["slurm_operator_version"] = cfg.SoperatorVersion
	tfVars["slurm_operator_stable"] = !cfg.SoperatorUnstable
	nfs, _ := tfVars["nfs_in_k8s"].(map[string]interface{})
	if nfs == nil {
		nfs = make(map[string]interface{})
	}
	nfs["enabled"] = true
	spec, _ := nfs["spec"].(map[string]interface{})
	if spec == nil {
		spec = map[string]interface{}{
			"size_gibibytes": 3720, "disk_type": "NETWORK_SSD_IO_M3", "filesystem_type": "ext4", "threads": 128,
			"node_group": map[string]interface{}{"resource": map[string]interface{}{"platform": "cpu-d3"}},
		}
	}
	// Newer recipes take the NFS version and registry from the Soperator release and reject
	// these attributes, so override them only where the recipe still sets them.
	if _, ok := spec["version"]; ok {
		spec["version"] = cfg.NFSVersion
	}
	if _, ok := spec["use_stable_repo"]; ok {
		spec["use_stable_repo"] = !cfg.SoperatorUnstable
	}
	nfs["spec"] = spec
	tfVars["nfs_in_k8s"] = nfs
	tfVars["production"] = false
	tfVars["company_name"] = "e2e-test"

	tfVars["filesystem_jail"] = map[string]interface{}{
		"spec": map[string]interface{}{
			"type":                 "NETWORK_SSD",
			"size_gibibytes":       2048,
			"block_size_kibibytes": 4,
		},
	}

	tfVars["filesystem_jail_submounts"] = []interface{}{
		map[string]interface{}{
			"name":       "data",
			"mount_path": "/data",
			"spec": map[string]interface{}{
				"type":                 "NETWORK_SSD",
				"size_gibibytes":       2048,
				"block_size_kibibytes": 4,
			},
		},
	}

	var nodesetWorkers []interface{}
	for _, ns := range cfg.Profile.NodeSets {
		entry := map[string]interface{}{
			"name": ns.Name,
			"size": ns.Size,
			"autoscaling": map[string]interface{}{
				"enabled": false,
			},
			"resource": map[string]interface{}{
				"platform": ns.Platform,
				"preset":   ns.Preset,
			},
			"boot_disk": map[string]interface{}{
				"type":                 "NETWORK_SSD",
				"size_gibibytes":       128,
				"block_size_kibibytes": 4,
			},
			"gpu_cluster":      gpuClusterValue(ns.InfinibandFabric),
			"preemptible":      preemptibleValue(ns.Preemptible),
			"features":         nil,
			"create_partition": true,
			"node_local_jail_submounts": []map[string]interface{}{
				{
					"name":            "local-data",
					"mount_path":      "/scratch",
					"size_gibibytes":  256,
					"disk_type":       "NETWORK_SSD",
					"filesystem_type": "ext4",
				},
			},
			"node_local_image_disk": map[string]interface{}{
				"enabled": true,
				"spec": map[string]interface{}{
					"size_gibibytes":  93,
					"filesystem_type": "ext4",
					"disk_type":       "NETWORK_SSD_IO_M3",
				},
			},
		}
		if nvme := ns.LocalNVMe; nvme != nil {
			localNVMe := map[string]interface{}{
				"enabled": nvme.Enabled,
			}
			if nvme.MountPath != "" {
				localNVMe["mount_path"] = nvme.MountPath
			}
			if nvme.DeviceCount != 0 {
				localNVMe["device_count"] = nvme.DeviceCount
			}
			if nvme.DeviceCapacityGigabytes != 0 {
				localNVMe["device_capacity_gigabytes"] = nvme.DeviceCapacityGigabytes
			}
			entry["local_nvme"] = localNVMe
		}
		if ns.Ephemeral {
			entry["ephemeral_nodes"] = true
			entry["initial_number_ephemeral_nodes"] = initialEphemeralNodes
			entry["auto_resume"] = ns.AutoResume
		}
		nodesetWorkers = append(nodesetWorkers, entry)
	}
	tfVars["slurm_nodeset_workers"] = nodesetWorkers

	var partitions []interface{}
	partitions = append(partitions,
		map[string]interface{}{
			"name":     "main",
			"is_all":   true,
			"topology": "flat",
			"config":   "Default=YES PriorityTier=10 PreemptMode=OFF MaxTime=INFINITE State=UP OverSubscribe=YES",
		},
		map[string]interface{}{
			"name":     "hidden",
			"is_all":   true,
			"topology": "flat",
			"config":   "Default=NO PriorityTier=10 PreemptMode=OFF Hidden=YES MaxTime=INFINITE State=UP OverSubscribe=YES",
		},
	)
	for _, partition := range cfg.Profile.Partitions {
		config := strings.Join(append([]string{customPartitionConfig}, partition.SlurmConfig...), " ")
		partitions = append(partitions, map[string]interface{}{
			"name":               partition.Name,
			"slurm_nodeset_refs": partition.NodeSets,
			"topology":           "flat",
			"config":             config,
		})
	}
	tfVars["slurm_nodesets_partitions"] = partitions

	if version.Major() >= 5 {
		login, _ := tfVars["slurm_nodeset_login"].(map[string]any)
		if login == nil {
			login = make(map[string]any)
		}
		login["size"] = loginAutoscalingInitialSize
		// The scenario enables this low target through Helm, then restores the disabled baseline.
		login["autoscaling"] = map[string]any{
			"enabled":                           false,
			"min_size":                          loginAutoscalingInitialSize,
			"max_size":                          loginAutoscalingMaxReplicas,
			"target_cpu_utilization_percentage": loginAutoscalingTargetCPU,
		}
		tfVars["slurm_nodeset_login"] = login
	}

	tfVars["slurm_login_ssh_root_public_keys"] = []string{cfg.SSHPublicKey}
	tfVars["cleanup_bucket_on_destroy"] = true

	return tfVars, nil
}

func gpuClusterValue(infinibandFabric string) interface{} {
	if infinibandFabric == "" {
		return nil
	}
	return map[string]interface{}{
		"infiniband_fabric": infinibandFabric,
	}
}

func preemptibleValue(enabled bool) interface{} {
	if enabled {
		return struct{}{}
	}
	return nil
}
