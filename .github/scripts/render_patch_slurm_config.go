package main

import (
	"encoding/json"
	"fmt"
	"os"

	"k8s.io/utils/ptr"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/render/common"
	"nebius.ai/slurm-operator/internal/values"
)

func main() {
	fixtures := map[string]values.SlurmCluster{
		"default":   {},
		"cgroup-v1": {CgroupVersion: consts.CGroupV1},
		"cgroup-v2": {CgroupVersion: consts.CGroupV2},
		"enabled-components": {
			NamespaceConfig: values.NamespaceConfig{Enabled: true},
			NodeAccounting: values.SlurmAccounting{
				Enabled: true,
				SlurmConfig: slurmv1.AccountingSlurmConf{
					AcctGatherFilesystemType:   ptr.To("acct_gather_filesystem/none"),
					AcctGatherInterconnectType: ptr.To("acct_gather_interconnect/none"),
					AcctGatherProfileType:      ptr.To("acct_gather_profile/none"),
					JobAcctGatherType:          ptr.To("jobacct_gather/none"),
				},
			},
			NodeRest: values.SlurmREST{Enabled: true},
		},
		"configured-plugins": {
			PlugStackConfig: slurmv1.PlugStackConfig{
				Pyxis: slurmv1.PluginConfigPyxis{
					Required:     ptr.To(true),
					ImporterPath: "/opt/slurm_scripts/pyxis_caching_importer.sh",
				},
				NcclDebug: slurmv1.PluginConfigNcclDebug{
					Required: true,
					Enabled:  ptr.To(true),
					LogLevel: "DEBUG",
				},
				CustomPlugins: []slurmv1.PluginConfigCustom{
					{Path: "/usr/lib/slurm/custom.so", Arguments: map[string]string{"mode": "test"}},
				},
			},
		},
	}
	output := make(map[string]map[string]string, len(fixtures))
	for name, cluster := range fixtures {
		output[name] = common.RenderConfigMapSlurmConfigs(&cluster).Data
	}
	if err := json.NewEncoder(os.Stdout).Encode(output); err != nil {
		fmt.Fprintf(os.Stderr, "encode rendered Slurm configuration: %v\n", err)
		os.Exit(1)
	}
}
