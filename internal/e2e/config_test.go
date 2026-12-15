package e2e

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validProfile() Profile {
	return Profile{
		NebiusProjectID: "project-123",
		NebiusRegion:    "eu-north1",
		NebiusTenantID:  "tenant-456",
		NodeSets: []NodeSetDef{
			{
				Name:             "worker-gpu",
				Platform:         "gpu-h100-sxm",
				Preset:           "8gpu-128vcpu-1600gb",
				Size:             2,
				InfinibandFabric: "cuda",
			},
		},
	}
}

func TestValidate_Valid(t *testing.T) {
	p := validProfile()
	assert.NoError(t, p.Validate())
}

func TestValidate_MultipleNodeSets(t *testing.T) {
	p := validProfile()
	p.NodeSets = append(p.NodeSets, NodeSetDef{
		Name:     "worker-cpu",
		Platform: "cpu",
		Preset:   "16vcpu-64gb",
		Size:     3,
	})
	assert.NoError(t, p.Validate())
}

func TestProfilePartitions(t *testing.T) {
	p := validProfile()
	p.Partitions = []PartitionDef{{Name: "gpu", NodeSets: []string{"worker-gpu"}}}
	require.NoError(t, p.Validate())
	raw, err := p.YAML()
	require.NoError(t, err)
	parsed, err := ParseProfile(raw)
	require.NoError(t, err)
	assert.Equal(t, p, parsed)
}

func TestValidate_Partitions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		partitions []PartitionDef
		wantErr    string
	}{
		{name: "empty name", partitions: []PartitionDef{{NodeSets: []string{"worker-gpu"}}}, wantErr: "name is required"},
		{name: "reserved main", partitions: []PartitionDef{{Name: "main"}}, wantErr: "is reserved"},
		{name: "reserved hidden", partitions: []PartitionDef{{Name: "HIDDEN"}}, wantErr: "is reserved"},
		{name: "worker collision", partitions: []PartitionDef{{Name: "worker-gpu"}}, wantErr: "conflicts with a worker partition"},
		{name: "missing refs", partitions: []PartitionDef{{Name: "gpu"}}, wantErr: "nodesets must not be empty"},
		{name: "unknown ref", partitions: []PartitionDef{{Name: "gpu", NodeSets: []string{"missing"}}}, wantErr: "unknown nodeset"},
		{name: "duplicate refs", partitions: []PartitionDef{{Name: "gpu", NodeSets: []string{"worker-gpu", "worker-gpu"}}}, wantErr: "duplicate nodeset"},
		{name: "duplicate names", partitions: []PartitionDef{
			{Name: "gpu", NodeSets: []string{"worker-gpu"}},
			{Name: "gpu", NodeSets: []string{"worker-gpu"}},
		}, wantErr: "duplicate name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := validProfile()
			p.Partitions = tc.partitions
			assert.ErrorContains(t, p.Validate(), tc.wantErr)
		})
	}
}

func TestValidate_EmptyNodeSets(t *testing.T) {
	p := validProfile()
	p.NodeSets = nil
	assert.ErrorContains(t, p.Validate(), "nodesets must not be empty")
}

func TestValidate_DuplicateNames(t *testing.T) {
	p := validProfile()
	p.NodeSets = append(p.NodeSets, p.NodeSets[0])
	assert.ErrorContains(t, p.Validate(), "duplicate name")
}

func TestValidate_MissingName(t *testing.T) {
	p := validProfile()
	p.NodeSets[0].Name = ""
	assert.ErrorContains(t, p.Validate(), "name is required")
}

func TestValidate_MissingPlatform(t *testing.T) {
	p := validProfile()
	p.NodeSets[0].Platform = ""
	assert.ErrorContains(t, p.Validate(), "platform is required")
}

func TestValidate_MissingPreset(t *testing.T) {
	p := validProfile()
	p.NodeSets[0].Preset = ""
	assert.ErrorContains(t, p.Validate(), "preset is required")
}

func TestValidate_ZeroSize(t *testing.T) {
	p := validProfile()
	p.NodeSets[0].Size = 0
	assert.ErrorContains(t, p.Validate(), "size must be positive")
}

func TestValidate_NegativeSize(t *testing.T) {
	p := validProfile()
	p.NodeSets[0].Size = -1
	assert.ErrorContains(t, p.Validate(), "size must be positive")
}

func TestValidate_LocalNVMe(t *testing.T) {
	for _, tc := range []struct {
		name    string
		nvme    *LocalNVMeDef
		wantErr string
	}{
		{name: "omitted"},
		{name: "disabled", nvme: &LocalNVMeDef{}},
		{name: "default mount", nvme: &LocalNVMeDef{Enabled: true, DeviceCount: 6, DeviceCapacityGigabytes: 3840}},
		{name: "custom mount", nvme: &LocalNVMeDef{Enabled: true, DeviceCount: 6, DeviceCapacityGigabytes: 3840, MountPath: "/scratch/cache-1"}},
		{name: "shared ext4", nvme: &LocalNVMeDef{Enabled: true, DeviceCount: 6, DeviceCapacityGigabytes: 3840, FilesystemType: "ext4"}},
		{
			name:    "relative path",
			nvme:    &LocalNVMeDef{Enabled: true, MountPath: "scratch"},
			wantErr: "local_nvme.mount_path must be an absolute path",
		},
		{
			name:    "path with spaces",
			nvme:    &LocalNVMeDef{Enabled: true, MountPath: "/scratch with spaces"},
			wantErr: "local_nvme.mount_path must be an absolute path",
		},
		{
			name:    "unsupported filesystem",
			nvme:    &LocalNVMeDef{Enabled: true, FilesystemType: "xfs"},
			wantErr: "local_nvme.filesystem_type must be ext4",
		},
		{
			name:    "missing device count",
			nvme:    &LocalNVMeDef{Enabled: true, DeviceCapacityGigabytes: 3840},
			wantErr: "local_nvme.device_count must be positive when enabled",
		},
		{
			name:    "negative device count",
			nvme:    &LocalNVMeDef{Enabled: true, DeviceCount: -1, DeviceCapacityGigabytes: 3840},
			wantErr: "local_nvme.device_count must be positive when enabled",
		},
		{
			name:    "missing device capacity",
			nvme:    &LocalNVMeDef{Enabled: true, DeviceCount: 6},
			wantErr: "local_nvme.device_capacity_gigabytes must be positive when enabled",
		},
		{
			name:    "negative device capacity",
			nvme:    &LocalNVMeDef{Enabled: true, DeviceCount: 6, DeviceCapacityGigabytes: -1},
			wantErr: "local_nvme.device_capacity_gigabytes must be positive when enabled",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := validProfile()
			p.NodeSets[0].LocalNVMe = tc.nvme
			err := p.Validate()
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, `nodeset[0] "worker-gpu": `+tc.wantErr)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestValidate_CapacityStrategyDefaultsToWarn(t *testing.T) {
	p := validProfile()
	require.NoError(t, p.Validate())
	assert.Equal(t, CapacityStrategyWarn, p.CapacityStrategy)
}

func TestValidate_CapacityStrategyWarn(t *testing.T) {
	p := validProfile()
	p.CapacityStrategy = CapacityStrategyWarn
	require.NoError(t, p.Validate())
	assert.Equal(t, CapacityStrategyWarn, p.CapacityStrategy)
}

func TestValidate_CapacityStrategyCancel(t *testing.T) {
	p := validProfile()
	p.CapacityStrategy = CapacityStrategyCancel
	require.NoError(t, p.Validate())
	assert.Equal(t, CapacityStrategyCancel, p.CapacityStrategy)
}

func TestValidate_CapacityStrategyUnknown(t *testing.T) {
	p := validProfile()
	p.CapacityStrategy = "unknown"
	assert.ErrorContains(t, p.Validate(), "unknown capacity_strategy")
}

func TestNormalizeProfileName(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"MAN_H100", "MAN_H100"},
		{"man_h100", "MAN_H100"},
		{"  man_h100  ", "MAN_H100"},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, NormalizeProfileName(tt.in))
		})
	}
}

const (
	autoGPULabel = "auto-gpu"
	autoCPULabel = "auto-cpu"
)

func validConfig() E2EConfig {
	labelled := validProfile()
	labelled.Labels = []string{autoGPULabel}
	return E2EConfig{
		Profiles: map[string]Profile{"MAN_H100": labelled},
	}
}

func TestConfigValidate_Valid(t *testing.T) {
	s := validConfig()
	assert.NoError(t, s.Validate())
}

func TestConfigValidate_EmptyProfiles(t *testing.T) {
	s := E2EConfig{}
	assert.ErrorContains(t, s.Validate(), "profiles must not be empty")
}

func TestConfigValidate_BadProfileName(t *testing.T) {
	for _, name := range []string{
		"man-h100",  // lowercase and a hyphen
		"100_H100",  // leading digit
		"MAN H100",  // space
		"@MAN_H100", // label marker
		"_MAN_H100", // leading underscore
		"",          // empty
	} {
		t.Run(name, func(t *testing.T) {
			s := validConfig()
			s.Profiles[name] = validProfile()
			assert.ErrorContains(t, s.Validate(), "name must match")
		})
	}
}

func TestConfigValidate_ProfileErrorNamesTheProfile(t *testing.T) {
	s := validConfig()
	broken := validProfile()
	broken.NodeSets = nil
	s.Profiles["BROKEN"] = broken
	assert.ErrorContains(t, s.Validate(), `profile "BROKEN": nodesets must not be empty`)
}

func TestNormalizeLabel(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"auto-gpu", "auto-gpu"},
		{"Auto-GPU", "auto-gpu"},
		{"  @auto-gpu  ", "auto-gpu"},
		{"@AUTO-GPU", "auto-gpu"},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, NormalizeLabel(tt.in))
		})
	}
}

func TestValidate_NormalizesLabels(t *testing.T) {
	// The "@" that marks a label in the profile input is tolerated in config too.
	p := validProfile()
	p.Labels = []string{"  @Auto-GPU "}
	require.NoError(t, p.Validate())
	assert.Equal(t, []string{autoGPULabel}, p.Labels)
	assert.True(t, p.HasLabel(autoGPULabel))
}

func TestValidate_EmptyLabel(t *testing.T) {
	p := validProfile()
	p.Labels = []string{"  "}
	assert.ErrorContains(t, p.Validate(), "labels[0]: must not be empty")
}

func TestValidate_MalformedLabel(t *testing.T) {
	for _, label := range []string{
		"auto select", // space
		"4-gpu",       // leading digit
		"-auto-gpu",   // leading hyphen
		"auto/select", // separator that is not . _ or -
	} {
		t.Run(label, func(t *testing.T) {
			p := validProfile()
			p.Labels = []string{label}
			assert.ErrorContains(t, p.Validate(), "must match")
		})
	}
}

func TestValidate_AcceptedLabelShapes(t *testing.T) {
	p := validProfile()
	p.Labels = []string{"auto-gpu", "auto-cpu", "gpu4", "a.b_c-d"}
	assert.NoError(t, p.Validate())
}

func TestValidate_DuplicateLabel(t *testing.T) {
	p := validProfile()
	p.Labels = []string{autoGPULabel, "@AUTO-GPU"}
	assert.ErrorContains(t, p.Validate(), "duplicate label")
}

func TestConfigCandidates(t *testing.T) {
	s := validConfig()
	cpu := validProfile()
	cpu.Labels = []string{autoCPULabel}
	s.Profiles["KCS_CPU"] = cpu

	// GPU-labelled, and sorts before MAN_H100.
	labelled := validProfile()
	labelled.Labels = []string{autoGPULabel}
	s.Profiles["KCS_B200"] = labelled

	require.NoError(t, s.Validate())
	assert.Equal(t, []string{"KCS_B200", "MAN_H100"}, s.Candidates(autoGPULabel))
	assert.Equal(t, []string{"KCS_CPU"}, s.Candidates(autoCPULabel))
}

func TestConfigCandidates_NoneLabelled(t *testing.T) {
	// A config with no candidates is valid; only labelled selection fails on it, so
	// explicitly requested profiles keep working.
	s := validConfig()
	s.Profiles["MAN_H100"] = validProfile()
	require.NoError(t, s.Validate())
	assert.Empty(t, s.Candidates(autoGPULabel))
}

func TestConfigValidate_DefaultsSettings(t *testing.T) {
	s := validConfig()
	require.NoError(t, s.Validate())
	assert.Equal(t, SchedulerSettings{
		RunsPerTick: defaultRunsPerTick,
		MaxInFlight: defaultMaxInFlight,
	}, s.Scheduler)
	assert.Equal(t, SelectorSettings{
		TimeoutMinutes: defaultTimeoutMinutes,
		PollSeconds:    defaultPollSeconds,
	}, s.Selector)
}

func TestConfigValidate_KeepsExplicitSettings(t *testing.T) {
	s := validConfig()
	s.Scheduler = SchedulerSettings{RunsPerTick: 3, MaxInFlight: 5}
	s.Selector.TimeoutMinutes = 30
	s.Selector.PollSeconds = 15
	require.NoError(t, s.Validate())
	assert.Equal(t, 3, s.Scheduler.RunsPerTick)
	assert.Equal(t, 30, s.Selector.TimeoutMinutes)
}

func TestConfigValidate_WritesProfileDefaultsBack(t *testing.T) {
	s := validConfig()
	require.NoError(t, s.Validate())
	assert.Equal(t, CapacityStrategyWarn, s.Profiles["MAN_H100"].CapacityStrategy)
}

func TestConfigNames(t *testing.T) {
	s := validConfig()
	s.Profiles["KCS_B200"] = validProfile()
	assert.Equal(t, []string{"KCS_B200", "MAN_H100"}, s.Names())
}

func TestAllowedBranchesFiltersNamedAndLabelledProfiles(t *testing.T) {
	const release = "soperator-release-5.0"
	t.Setenv("E2E_CONFIG", `{"profiles": {
        "BASE": {"labels": ["auto-cpu"], "nodesets": [{"name": "worker", "platform": "cpu-d3", "preset": "cpu", "size": 1}]},
        "LIMITED": {"labels": ["auto-cpu"], "nodesets": [{"name": "worker", "platform": "cpu-d3", "preset": "cpu", "size": 1}], "allowed_branches": ["main", "soperator-release-5.0"]},
        "DISABLED": {"labels": ["auto-cpu"], "nodesets": [{"name": "worker", "platform": "cpu-d3", "preset": "cpu", "size": 1}], "allowed_branches": []}
    }}`)
	for _, tc := range []struct {
		name, ref, build, terraform, acceptance string
		eligible                                bool
	}{
		{name: "main", ref: "refs/heads/main", eligible: true},
		{name: "allowed release", ref: "refs/heads/" + release, terraform: release, acceptance: "main", eligible: true},
		{name: "other branch", ref: "refs/heads/other"},
		{name: "tag", ref: "refs/tags/main"},
		{name: "no workflow ref"},
		{name: "build override", ref: "refs/heads/main", build: "other"},
		{name: "Terraform override", ref: "refs/heads/main", terraform: "other"},
		{name: "acceptance override", ref: "refs/heads/main", acceptance: "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GITHUB_REF", tc.ref)
			t.Setenv("E2E_BUILD_BRANCH", tc.build)
			t.Setenv("E2E_TERRAFORM_REF", tc.terraform)
			t.Setenv("E2E_ACCEPTANCE_REF", tc.acceptance)
			cfg, err := LoadE2EConfig()
			require.NoError(t, err)
			want := []string{"BASE"}
			if tc.eligible {
				want = append(want, "LIMITED")
			}
			assert.Equal(t, tc.eligible, cfg.Profiles["LIMITED"].AllowsCurrentRun())
			assert.False(t, cfg.Profiles["DISABLED"].AllowsCurrentRun())
			assert.Equal(t, want, cfg.Candidates("auto-cpu"))
		})
	}
}
