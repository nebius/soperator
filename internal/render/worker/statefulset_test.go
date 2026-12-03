package worker_test

import (
	"strconv"
	"testing"

	kruisev1b1 "github.com/openkruise/kruise-api/apps/v1beta1"
	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/render/worker"
	"nebius.ai/slurm-operator/internal/values"
)

func assertEnvValue(t *testing.T, envs []corev1.EnvVar, name, expectedValue string) {
	t.Helper()

	for _, env := range envs {
		if env.Name == name {
			assert.Equal(t, expectedValue, env.Value)
			return
		}
	}

	t.Fatalf("env var %s not found", name)
}

func Test_RenderContainerWorkerInit(t *testing.T) {
	container := &values.Container{
		NodeContainer: slurmv1.NodeContainer{
			Image:           "test-image",
			ImagePullPolicy: corev1.PullIfNotPresent,
		},
	}

	t.Run("with topology enabled", func(t *testing.T) {
		result := worker.RenderContainerWorkerInit(container, true, true, 300, "fab-test", 0)

		assert.Equal(t, consts.ContainerNameWorkerInit, result.Name)
		assert.Equal(t, container.Image, result.Image)
		assert.Equal(t, container.ImagePullPolicy, result.ImagePullPolicy)
		assert.Equal(t, []string{"python3", "/opt/bin/slurm/worker_init.py", "wait-controller", "wait-topology"}, result.Command)
		assertEnvValue(t, result.Env, "SLURM_TOPOLOGY_FABRIC", "fab-test")
		assertEnvValue(t, result.Env, "TOPOLOGY_WAIT_TIMEOUT", "300")

		// The resolved topology is handed to slurmd through the runtime volume, so that slurmd
		// starts without waiting for the topology config itself.
		assertEnvValue(t, result.Env, "SLURMD_TOPOLOGY_PATH", consts.SlurmdTopologyPath)

		// The plugin is a property of each topology in the config, not of the cluster, so the
		// worker no longer needs to be told one.
		for _, envVar := range result.Env {
			assert.NotEqual(t, "SLURM_TOPOLOGY_PLUGIN", envVar.Name)
		}

		// The topologies a worker joins are derived at runtime from the topology config it already
		// waits for; carrying them in the pod spec would roll the NodeSet on every topology edit.
		for _, envVar := range result.Env {
			assert.NotEqual(t, "SLURM_TOPOLOGY_BINDINGS", envVar.Name)
		}

		expectedMounts := map[string]string{
			consts.VolumeNameJail:               consts.VolumeMountPathJail,
			consts.VolumeNameMungeSocket:        consts.VolumeMountPathMungeSocket,
			consts.VolumeNameTopologyNodeLabels: consts.VolumeMountPathTopologyNodeLabels,
			consts.VolumeNameRuntime:            consts.VolumeMountPathRuntime,
		}
		assert.Equal(t, len(expectedMounts), len(result.VolumeMounts))
		for _, mount := range result.VolumeMounts {
			expectedPath, exists := expectedMounts[mount.Name]
			assert.True(t, exists, "Unexpected volume mount: %s", mount.Name)
			assert.Equal(t, expectedPath, mount.MountPath, "Wrong mount path for volume %s", mount.Name)
		}

		// The munge socket lives inside the runtime volume. A runtime empty dir mounted after it
		// would hide the socket, leaving scontrol ping unable to authenticate for the whole
		// controller wait.
		var runtimeIndex, mungeIndex int
		for i, mount := range result.VolumeMounts {
			switch mount.Name {
			case consts.VolumeNameRuntime:
				runtimeIndex = i
			case consts.VolumeNameMungeSocket:
				mungeIndex = i
			}
		}
		assert.Less(t, runtimeIndex, mungeIndex,
			"%s must be mounted before the %s nested in it", consts.VolumeNameRuntime, consts.VolumeNameMungeSocket)
	})

	t.Run("without topology", func(t *testing.T) {
		result := worker.RenderContainerWorkerInit(container, false, false, 0, "", 0)

		assert.Equal(t, consts.ContainerNameWorkerInit, result.Name)
		assert.Equal(t, []string{"python3", "/opt/bin/slurm/worker_init.py", "wait-controller"}, result.Command,
			"wait-topology should not be present when topology is disabled")
		assert.Equal(t, 2, len(result.Env), "only controller-related env vars expected")

		expectedMounts := map[string]string{
			consts.VolumeNameJail:        consts.VolumeMountPathJail,
			consts.VolumeNameMungeSocket: consts.VolumeMountPathMungeSocket,
		}
		assert.Equal(t, len(expectedMounts), len(result.VolumeMounts))
		for _, mount := range result.VolumeMounts {
			expectedPath, exists := expectedMounts[mount.Name]
			assert.True(t, exists, "Unexpected volume mount: %s", mount.Name)
			assert.Equal(t, expectedPath, mount.MountPath, "Wrong mount path for volume %s", mount.Name)
		}

		for _, envVar := range result.Env {
			assert.NotContains(t, []string{
				"TOPOLOGY_CONFIGMAP_PATH",
				"TOPOLOGY_WAIT_TIMEOUT",
				"TOPOLOGY_POLL_INTERVAL",
				"SLURMD_TOPOLOGY_PATH",
				"SLURM_TOPOLOGY_PLUGIN",
				"SLURM_TOPOLOGY_FABRIC",
			}, envVar.Name,
				"topology env var %s should not be present when topology is disabled", envVar.Name)
		}
	})

	t.Run("random delay env present when positive", func(t *testing.T) {
		result := worker.RenderContainerWorkerInit(container, false, false, 0, "", 120)

		assertEnvValue(t, result.Env, "WORKER_INIT_RANDOM_DELAY_SECONDS", "120")
	})

	t.Run("random delay env absent when zero", func(t *testing.T) {
		result := worker.RenderContainerWorkerInit(container, false, false, 0, "", 0)

		for _, envVar := range result.Env {
			assert.NotEqual(t, "WORKER_INIT_RANDOM_DELAY_SECONDS", envVar.Name,
				"random delay env var should not be present when delay is 0")
		}
	})
}

func TestRenderNodeSetStatefulSet_SlurmdGPUEnv(t *testing.T) {
	tests := []struct {
		name                       string
		clusterWithGPU             bool
		nodeSetGPUEnabled          bool
		expectedClusterWithGPUFlag string
		expectedNodeSetGPUFlag     string
	}{
		{
			name:                       "gpu cluster with gpu nodeset",
			clusterWithGPU:             true,
			nodeSetGPUEnabled:          true,
			expectedClusterWithGPUFlag: "true",
			expectedNodeSetGPUFlag:     "true",
		},
		{
			name:                       "gpu cluster with cpu nodeset",
			clusterWithGPU:             true,
			nodeSetGPUEnabled:          false,
			expectedClusterWithGPUFlag: "true",
			expectedNodeSetGPUFlag:     "false",
		},
		{
			name:                       "cpu cluster with cpu nodeset",
			clusterWithGPU:             false,
			nodeSetGPUEnabled:          false,
			expectedClusterWithGPUFlag: "false",
			expectedNodeSetGPUFlag:     "false",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodeSet := &values.SlurmNodeSet{
				Name: "test-nodeset",
				ParentalCluster: client.ObjectKey{
					Namespace: "test-namespace",
					Name:      "test-cluster",
				},
				ContainerSlurmd: values.Container{
					NodeContainer: slurmv1.NodeContainer{
						Image:           "test-image",
						ImagePullPolicy: corev1.PullIfNotPresent,
						Resources: corev1.ResourceList{
							corev1.ResourceMemory:           resource.MustParse("1Gi"),
							corev1.ResourceCPU:              resource.MustParse("100m"),
							corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
						},
					},
				},
				ContainerMunge: values.Container{
					NodeContainer: slurmv1.NodeContainer{
						Image: "munge-image",
					},
				},
				VolumeSpool: corev1.VolumeSource{
					HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
				},
				VolumeJail: corev1.VolumeSource{
					HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
				},
				StatefulSet: values.StatefulSet{
					Replicas: 1,
				},
				ServiceUmbrella:          values.Service{Name: "test-umbrella"},
				SupervisorDConfigMapName: "supervisord-config",
				SSHDConfigMapName:        "sshd-config",
				GPU:                      &slurmv1alpha1.GPUSpec{Enabled: tt.nodeSetGPUEnabled},
				NodeStatic:               "GRES=gpu:h200:8",
			}

			result, err := worker.RenderNodeSetStatefulSet(
				nodeSet,
				&slurmv1.Secrets{},
				tt.clusterWithGPU,
				false,
			)
			assert.NoError(t, err)

			assertEnvValue(t, result.Spec.Template.Spec.Containers[0].Env, "SLURM_CLUSTER_WITH_GPU", tt.expectedClusterWithGPUFlag)
			assertEnvValue(t, result.Spec.Template.Spec.Containers[0].Env, "NODESET_GPU_ENABLED", tt.expectedNodeSetGPUFlag)
		})
	}
}

func TestRenderNodeSetStatefulSet_NvidiaIMEXCLIMount(t *testing.T) {
	nodeSet := &values.SlurmNodeSet{
		Name: "test-nodeset",
		ParentalCluster: client.ObjectKey{
			Namespace: "test-namespace",
			Name:      "test-cluster",
		},
		ContainerSlurmd: values.Container{
			NodeContainer: slurmv1.NodeContainer{
				Image:           "test-image",
				ImagePullPolicy: corev1.PullIfNotPresent,
				Resources: corev1.ResourceList{
					corev1.ResourceMemory:           resource.MustParse("1Gi"),
					corev1.ResourceCPU:              resource.MustParse("100m"),
					corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
				},
			},
		},
		ContainerMunge: values.Container{
			NodeContainer: slurmv1.NodeContainer{
				Image: "munge-image",
			},
		},
		VolumeSpool: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
		},
		VolumeJail: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
		},
		StatefulSet:              values.StatefulSet{Replicas: 1},
		ServiceUmbrella:          values.Service{Name: "test-umbrella"},
		SupervisorDConfigMapName: "supervisord-config",
		SSHDConfigMapName:        "sshd-config",
		GPU:                      &slurmv1alpha1.GPUSpec{Enabled: true},
		NodeStatic:               "GRES=gpu:h200:8",
	}

	result, err := worker.RenderNodeSetStatefulSet(
		nodeSet,
		&slurmv1.Secrets{},
		true,
		false,
	)
	assert.NoError(t, err)

	assertHostPathVolume(t, result.Spec.Template.Spec.Volumes, consts.VolumeNameNvidiaIMEXCLI)
	assertHostPathVolume(t, result.Spec.Template.Spec.Volumes, consts.VolumeNameNvidiaIMEXCLIJail)
	assertHostPathVolume(t, result.Spec.Template.Spec.Volumes, consts.VolumeNameNvidiaIMEXConfig)
	assertHostPathVolume(t, result.Spec.Template.Spec.Volumes, consts.VolumeNameNvidiaIMEXConfigJail)

	slurmd := result.Spec.Template.Spec.Containers[0]
	assertVolumeMount(t, slurmd.VolumeMounts, consts.VolumeNameNvidiaIMEXCLI, consts.NvidiaIMEXCLIMountPath)
	assertVolumeMount(t, slurmd.VolumeMounts, consts.VolumeNameNvidiaIMEXCLIJail, consts.NvidiaIMEXCLIJailPath)
	assertVolumeMount(t, slurmd.VolumeMounts, consts.VolumeNameNvidiaIMEXConfig, consts.NvidiaIMEXConfigMountPath)
	assertVolumeMount(t, slurmd.VolumeMounts, consts.VolumeNameNvidiaIMEXConfigJail, consts.NvidiaIMEXConfigJailPath)
}

func TestRenderNodeSetStatefulSet_NvidiaIMEXNotMountedForCPUWorker(t *testing.T) {
	nodeSet := &values.SlurmNodeSet{
		Name: "test-nodeset",
		ParentalCluster: client.ObjectKey{
			Namespace: "test-namespace",
			Name:      "test-cluster",
		},
		ContainerSlurmd: values.Container{
			NodeContainer: slurmv1.NodeContainer{
				Image:           "test-image",
				ImagePullPolicy: corev1.PullIfNotPresent,
				Resources: corev1.ResourceList{
					corev1.ResourceMemory:           resource.MustParse("1Gi"),
					corev1.ResourceCPU:              resource.MustParse("100m"),
					corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
				},
			},
		},
		ContainerMunge: values.Container{
			NodeContainer: slurmv1.NodeContainer{
				Image: "munge-image",
			},
		},
		VolumeSpool: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
		},
		VolumeJail: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
		},
		StatefulSet:              values.StatefulSet{Replicas: 1},
		ServiceUmbrella:          values.Service{Name: "test-umbrella"},
		SupervisorDConfigMapName: "supervisord-config",
		SSHDConfigMapName:        "sshd-config",
		GPU:                      &slurmv1alpha1.GPUSpec{Enabled: false},
	}

	result, err := worker.RenderNodeSetStatefulSet(
		nodeSet,
		&slurmv1.Secrets{},
		false,
		false,
	)
	assert.NoError(t, err)

	assertNoHostPathVolume(t, result.Spec.Template.Spec.Volumes, consts.VolumeNameNvidiaIMEXCLI)
	assertNoHostPathVolume(t, result.Spec.Template.Spec.Volumes, consts.VolumeNameNvidiaIMEXCLIJail)
	assertNoHostPathVolume(t, result.Spec.Template.Spec.Volumes, consts.VolumeNameNvidiaIMEXConfig)
	assertNoHostPathVolume(t, result.Spec.Template.Spec.Volumes, consts.VolumeNameNvidiaIMEXConfigJail)

	slurmd := result.Spec.Template.Spec.Containers[0]
	assertNoVolumeMount(t, slurmd.VolumeMounts, consts.VolumeNameNvidiaIMEXCLI)
	assertNoVolumeMount(t, slurmd.VolumeMounts, consts.VolumeNameNvidiaIMEXCLIJail)
	assertNoVolumeMount(t, slurmd.VolumeMounts, consts.VolumeNameNvidiaIMEXConfig)
	assertNoVolumeMount(t, slurmd.VolumeMounts, consts.VolumeNameNvidiaIMEXConfigJail)
}

func assertHostPathVolume(t *testing.T, volumes []corev1.Volume, name string) {
	t.Helper()

	for i := range volumes {
		volume := &volumes[i]
		if volume.Name == name {
			if assert.NotNil(t, volume.HostPath) {
				expectedPath, expectedType := expectedNvidiaIMEXHostPath(name)
				assert.Equal(t, expectedPath, volume.HostPath.Path)
				assert.Equal(t, expectedType, *volume.HostPath.Type)
			}
			return
		}
	}

	t.Fatalf("volume %s not found", name)
}

func assertNoHostPathVolume(t *testing.T, volumes []corev1.Volume, name string) {
	t.Helper()

	for i := range volumes {
		assert.NotEqual(t, name, volumes[i].Name)
	}
}

func expectedNvidiaIMEXHostPath(name string) (string, corev1.HostPathType) {
	switch name {
	case consts.VolumeNameNvidiaIMEXConfig, consts.VolumeNameNvidiaIMEXConfigJail:
		return consts.NvidiaIMEXConfigHostPath, corev1.HostPathDirectoryOrCreate
	default:
		return consts.NvidiaIMEXCLIHostPath, corev1.HostPathFileOrCreate
	}
}

func assertVolumeMount(t *testing.T, mounts []corev1.VolumeMount, name, expectedPath string) {
	t.Helper()

	for i := range mounts {
		mount := &mounts[i]
		if mount.Name == name {
			assert.Equal(t, expectedPath, mount.MountPath)
			assert.True(t, mount.ReadOnly)
			return
		}
	}

	t.Fatalf("volume mount %s not found", name)
}

func assertNoVolumeMount(t *testing.T, mounts []corev1.VolumeMount, name string) {
	t.Helper()

	for i := range mounts {
		assert.NotEqual(t, name, mounts[i].Name)
	}
}

func TestRenderNodeSetStatefulSet_HostJournalMount(t *testing.T) {
	nodeSet := &values.SlurmNodeSet{
		Name: "test-nodeset",
		ParentalCluster: client.ObjectKey{
			Namespace: "test-namespace",
			Name:      "test-cluster",
		},
		ContainerSlurmd: values.Container{
			NodeContainer: slurmv1.NodeContainer{
				Image:           "test-image",
				ImagePullPolicy: corev1.PullIfNotPresent,
				Resources: corev1.ResourceList{
					corev1.ResourceMemory:           resource.MustParse("1Gi"),
					corev1.ResourceCPU:              resource.MustParse("100m"),
					corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
				},
			},
		},
		ContainerMunge: values.Container{
			NodeContainer: slurmv1.NodeContainer{
				Image: "munge-image",
			},
		},
		VolumeSpool: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
		},
		VolumeJail: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
		},
		StatefulSet: values.StatefulSet{
			Replicas: 1,
		},
		ServiceUmbrella:          values.Service{Name: "test-umbrella"},
		SupervisorDConfigMapName: "supervisord-config",
		SSHDConfigMapName:        "sshd-config",
		GPU:                      &slurmv1alpha1.GPUSpec{Enabled: false},
	}

	result, err := worker.RenderNodeSetStatefulSet(
		nodeSet,
		&slurmv1.Secrets{},
		false,
		false,
	)
	assert.NoError(t, err)

	var journalVolume *corev1.Volume
	for i := range result.Spec.Template.Spec.Volumes {
		volume := &result.Spec.Template.Spec.Volumes[i]
		if volume.Name == consts.VolumeNameHostLogJournal {
			journalVolume = volume
			break
		}
	}
	if assert.NotNil(t, journalVolume, "worker pod should have host journal volume") &&
		assert.NotNil(t, journalVolume.HostPath, "host journal volume should be HostPath") {
		assert.Equal(t, consts.VolumeHostPathJournal, journalVolume.HostPath.Path)
		if assert.NotNil(t, journalVolume.HostPath.Type) {
			assert.Empty(t, *journalVolume.HostPath.Type)
		}
	}

	var slurmdContainer *corev1.Container
	for i := range result.Spec.Template.Spec.Containers {
		container := &result.Spec.Template.Spec.Containers[i]
		if container.Name == consts.ContainerNameSlurmd {
			slurmdContainer = container
			break
		}
	}
	if !assert.NotNil(t, slurmdContainer, "worker pod should have slurmd container") {
		return
	}

	var journalMount *corev1.VolumeMount
	for i := range slurmdContainer.VolumeMounts {
		mount := &slurmdContainer.VolumeMounts[i]
		if mount.Name == consts.VolumeNameHostLogJournal {
			journalMount = mount
			break
		}
	}
	if assert.NotNil(t, journalMount, "slurmd container should mount host journal") {
		assert.Equal(t, consts.VolumeMountPathHostLogJournal, journalMount.MountPath)
		assert.Equal(t, consts.VolumeMountPathJailUpper+"/var/hostlog/journal", journalMount.MountPath)
		assert.True(t, journalMount.ReadOnly)
	}

	var outputsVolume *corev1.Volume
	for i := range result.Spec.Template.Spec.Volumes {
		volume := &result.Spec.Template.Spec.Volumes[i]
		if volume.Name == consts.VolumeNameSoperatorOutputs {
			outputsVolume = volume
			break
		}
	}
	if assert.NotNil(t, outputsVolume, "worker pod should have soperator-outputs volume") &&
		assert.NotNil(t, outputsVolume.HostPath, "soperator-outputs volume should be HostPath") {
		assert.Equal(t, "/var/log/soperator-outputs", outputsVolume.HostPath.Path)
		if assert.NotNil(t, outputsVolume.HostPath.Type) {
			assert.Equal(t, corev1.HostPathDirectoryOrCreate, *outputsVolume.HostPath.Type)
		}
	}

	var outputsMount *corev1.VolumeMount
	for i := range slurmdContainer.VolumeMounts {
		mount := &slurmdContainer.VolumeMounts[i]
		if mount.Name == consts.VolumeNameSoperatorOutputs {
			outputsMount = mount
			break
		}
	}
	if assert.NotNil(t, outputsMount, "slurmd container should mount soperator-outputs") {
		assert.Equal(t, consts.VolumeMountPathJailUpper+"/opt/soperator-outputs/local", outputsMount.MountPath)
		assert.False(t, outputsMount.ReadOnly)
	}
}

func TestRenderNodeSetStatefulSet_TopologyPlugin(t *testing.T) {
	createNodeSet := func(ephemeralNodes *bool, waitTimeout int32) *values.SlurmNodeSet {
		return &values.SlurmNodeSet{
			Name: "test-nodeset",
			ParentalCluster: client.ObjectKey{
				Namespace: "test-namespace",
				Name:      "test-cluster",
			},
			ContainerSlurmd: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image:           "test-image",
					ImagePullPolicy: corev1.PullIfNotPresent,
					Resources: corev1.ResourceList{
						corev1.ResourceMemory:           resource.MustParse("1Gi"),
						corev1.ResourceCPU:              resource.MustParse("100m"),
						corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
					},
				},
			},
			ContainerMunge: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image: "munge-image",
				},
			},
			VolumeSpool: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
			},
			VolumeJail: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
			},
			StatefulSet: values.StatefulSet{
				Replicas: 1,
			},
			SupervisorDConfigMapName:     "supervisord-config",
			SSHDConfigMapName:            "sshd-config",
			GPU:                          &slurmv1alpha1.GPUSpec{Enabled: false},
			DockerEnabled:                false,
			EphemeralNodes:               ephemeralNodes,
			EphemeralTopologyWaitTimeout: waitTimeout,
		}
	}

	tests := []struct {
		name                       string
		ephemeralNodes             *bool
		waitTimeout                int32
		topologyPluginEnabled      bool
		expectedInitContainerCount int
		expectTopologyVolumes      bool
		expectTopologyEnv          bool
		expectedWaitTimeout        string
	}{
		{
			name:                       "topology plugin enabled with timeout",
			ephemeralNodes:             nil,
			waitTimeout:                300,
			topologyPluginEnabled:      true,
			expectedInitContainerCount: 2, // munge + worker-init
			expectTopologyVolumes:      true,
			expectTopologyEnv:          true,
			expectedWaitTimeout:        "300",
		},
		{
			name:                       "topology plugin enabled with zero timeout uses default",
			ephemeralNodes:             ptr.To(true),
			waitTimeout:                0,
			topologyPluginEnabled:      true,
			expectedInitContainerCount: 2, // munge + worker-init
			expectTopologyVolumes:      true,
			expectTopologyEnv:          true,
			expectedWaitTimeout:        "180", // default timeout is applied
		},
		{
			name:                       "topology plugin disabled",
			ephemeralNodes:             ptr.To(false),
			waitTimeout:                300,
			topologyPluginEnabled:      false,
			expectedInitContainerCount: 2, // munge + worker-init
			expectTopologyVolumes:      false,
			expectTopologyEnv:          false,
		},
		{
			name:                       "topology plugin disabled with ephemeral nodes",
			ephemeralNodes:             ptr.To(true),
			waitTimeout:                300,
			topologyPluginEnabled:      false,
			expectedInitContainerCount: 2,     // munge + worker-init
			expectTopologyVolumes:      false, // no volume without topology plugin
			expectTopologyEnv:          false, // no resolver env without topology plugin
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodeSet := createNodeSet(tt.ephemeralNodes, tt.waitTimeout)

			result, err := worker.RenderNodeSetStatefulSet(
				nodeSet,
				&slurmv1.Secrets{},
				true,
				tt.topologyPluginEnabled,
			)
			assert.NoError(t, err)

			// Verify init container count
			assert.Len(t, result.Spec.Template.Spec.InitContainers, tt.expectedInitContainerCount,
				"expected %d init containers", tt.expectedInitContainerCount)
			assert.Len(t, result.Spec.Template.Spec.Containers, 1, "expected only the supervised slurmd container")

			// worker-init resolves the topology and leaves it on the runtime volume; slurmd only
			// learns where to read it from, so it never waits for the topology config.
			var workerInitContainer *corev1.Container
			for i, container := range result.Spec.Template.Spec.InitContainers {
				if container.Name == consts.ContainerNameWorkerInit {
					workerInitContainer = &result.Spec.Template.Spec.InitContainers[i]
					break
				}
			}
			assert.NotNil(t, workerInitContainer, "worker-init container should be present")

			var hasWaitForTopology bool
			for _, arg := range workerInitContainer.Command {
				if arg == "wait-topology" {
					hasWaitForTopology = true
					break
				}
			}
			assert.Equal(t, tt.expectTopologyEnv, hasWaitForTopology,
				"wait-topology command presence mismatch")

			var slurmdContainer *corev1.Container
			for i, container := range result.Spec.Template.Spec.Containers {
				if container.Name == consts.ContainerNameSlurmd {
					slurmdContainer = &result.Spec.Template.Spec.Containers[i]
					break
				}
			}
			assert.NotNil(t, slurmdContainer, "slurmd container should be present")

			var slurmdHasTopologyEnv bool
			for _, envVar := range slurmdContainer.Env {
				if envVar.Name == "SLURM_TOPOLOGY_ENABLED" {
					slurmdHasTopologyEnv = true
					break
				}
			}
			assert.Equal(t, tt.expectTopologyEnv, slurmdHasTopologyEnv,
				"slurmd topology env presence mismatch")

			if tt.expectTopologyEnv {
				assertEnvValue(t, workerInitContainer.Env, "TOPOLOGY_CONFIGMAP_PATH",
					consts.VolumeMountPathTopologyNodeLabels)
				assertEnvValue(t, workerInitContainer.Env, "TOPOLOGY_WAIT_TIMEOUT", tt.expectedWaitTimeout)
				assertEnvValue(t, workerInitContainer.Env, "SLURMD_TOPOLOGY_PATH", consts.SlurmdTopologyPath)
				assertEnvValue(t, slurmdContainer.Env, "SLURMD_TOPOLOGY_PATH", consts.SlurmdTopologyPath)

				// Both ends of the handoff must see the same volume.
				var initHasRuntimeMount bool
				for _, mount := range workerInitContainer.VolumeMounts {
					if mount.Name == consts.VolumeNameRuntime {
						initHasRuntimeMount = true
						break
					}
				}
				assert.True(t, initHasRuntimeMount, "worker-init should mount the shared runtime volume")
			}

			// Verify topology-related volumes
			var hasTopologyNodeLabelsVolume bool
			for _, volume := range result.Spec.Template.Spec.Volumes {
				if volume.Name == consts.VolumeNameTopologyNodeLabels {
					hasTopologyNodeLabelsVolume = true
					if tt.expectTopologyVolumes {
						assert.NotNil(t, volume.ConfigMap, "topology-node-labels volume should be ConfigMap")
						assert.Equal(t, consts.ConfigMapNameTopologyNodeLabels, volume.ConfigMap.Name)
						assert.NotNil(t, volume.ConfigMap.Optional)
						assert.True(t, *volume.ConfigMap.Optional, "topology-node-labels ConfigMap should be optional")
					}
				}
			}
			assert.Equal(t, tt.expectTopologyVolumes, hasTopologyNodeLabelsVolume,
				"topology-node-labels volume presence mismatch")

			var hasRuntimeVolume bool
			for _, volume := range result.Spec.Template.Spec.Volumes {
				if volume.Name == consts.VolumeNameRuntime {
					hasRuntimeVolume = true
					assert.NotNil(t, volume.EmptyDir, "runtime volume should be EmptyDir")
				}
			}
			for _, container := range result.Spec.Template.Spec.Containers {
				if container.Name == consts.ContainerNameSlurmd {
					var hasRuntimeMount bool
					for _, mount := range container.VolumeMounts {
						if mount.Name == consts.VolumeNameRuntime && mount.MountPath == consts.VolumeMountPathRuntime {
							hasRuntimeMount = true
							break
						}
					}
					assert.True(t, hasRuntimeMount, "slurmd container should mount shared runtime volume")
				}
			}
			assert.True(t, hasRuntimeVolume, "runtime volume should be present")
		})
	}
}

func TestRenderNodeSetStatefulSet_DockerEnabled(t *testing.T) {
	createNodeSet := func(dockerEnabled bool) *values.SlurmNodeSet {
		return &values.SlurmNodeSet{
			Name: "test-nodeset",
			ParentalCluster: client.ObjectKey{
				Namespace: "test-namespace",
				Name:      "test-cluster",
			},
			ContainerSlurmd: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image:           "test-image",
					ImagePullPolicy: corev1.PullIfNotPresent,
					Resources: corev1.ResourceList{
						corev1.ResourceMemory:           resource.MustParse("1Gi"),
						corev1.ResourceCPU:              resource.MustParse("100m"),
						corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
					},
				},
			},
			ContainerMunge: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image: "munge-image",
				},
			},
			VolumeSpool: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
			},
			VolumeJail: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
			},
			StatefulSet: values.StatefulSet{
				Replicas: 1,
			},
			SupervisorDConfigMapName: "supervisord-config",
			SSHDConfigMapName:        "sshd-config",
			GPU:                      &slurmv1alpha1.GPUSpec{Enabled: false},
			DockerEnabled:            dockerEnabled,
		}
	}

	tests := []struct {
		name          string
		dockerEnabled bool
	}{
		{
			name:          "docker enabled is passed to supervised worker processes",
			dockerEnabled: true,
		},
		{
			name:          "docker disabled is passed to supervised worker processes",
			dockerEnabled: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := worker.RenderNodeSetStatefulSet(
				createNodeSet(tt.dockerEnabled),
				&slurmv1.Secrets{},
				false,
				false,
			)
			assert.NoError(t, err)

			if assert.Len(t, result.Spec.Template.Spec.Containers, 1) {
				container := result.Spec.Template.Spec.Containers[0]
				assert.Equal(t, consts.ContainerNameSlurmd, container.Name)
				assertEnvValue(t, container.Env, consts.EnvDockerEnabled, strconv.FormatBool(tt.dockerEnabled))
			}
		})
	}
}

func TestRenderNodeSetStatefulSet_PAMSlurmAdopt(t *testing.T) {
	createNodeSet := func(enabled bool) *values.SlurmNodeSet {
		return &values.SlurmNodeSet{
			Name: "test-nodeset",
			ParentalCluster: client.ObjectKey{
				Namespace: "test-namespace",
				Name:      "test-cluster",
			},
			ContainerSlurmd: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image: "test-image",
					Resources: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("1Gi"),
						corev1.ResourceCPU:    resource.MustParse("1"),
					},
				},
			},
			ContainerMunge: values.Container{
				NodeContainer: slurmv1.NodeContainer{Image: "munge-image"},
			},
			VolumeSpool: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
			},
			VolumeJail: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
			},
			StatefulSet:       values.StatefulSet{Replicas: 1},
			SSHDConfigMapName: "sshd-config",
			GPU:               &slurmv1alpha1.GPUSpec{},
			PAMSlurmAdopt: values.PAMSlurmAdopt{
				Enabled: enabled,
			},
		}
	}

	for _, enabled := range []bool{false, true} {
		t.Run(strconv.FormatBool(enabled), func(t *testing.T) {
			result, err := worker.RenderNodeSetStatefulSet(
				createNodeSet(enabled),
				&slurmv1.Secrets{},
				false,
				false,
			)
			assert.NoError(t, err)

			var adoptVolume *corev1.Volume
			for index := range result.Spec.Template.Spec.Volumes {
				volume := &result.Spec.Template.Spec.Volumes[index]
				if volume.Name == consts.VolumeNamePAMSlurmAdopt {
					adoptVolume = volume
					break
				}
			}

			slurmd := result.Spec.Template.Spec.Containers[0]
			var adoptMounts []corev1.VolumeMount
			for _, mount := range slurmd.VolumeMounts {
				if mount.Name == consts.VolumeNamePAMSlurmAdopt {
					adoptMounts = append(adoptMounts, mount)
				}
			}

			if assert.NotNil(t, adoptVolume) && assert.NotNil(t, adoptVolume.ConfigMap) {
				assert.Equal(t, "test-cluster-pam-slurm-adopt", adoptVolume.ConfigMap.Name)
			}
			if assert.Len(t, adoptMounts, 1) {
				assert.Equal(t, consts.VolumeMountPathPAMSlurmAdopt, adoptMounts[0].MountPath)
				assert.Empty(t, adoptMounts[0].SubPath)
				assert.True(t, adoptMounts[0].ReadOnly)
			}
		})
	}

	t.Run("configuration changes preserve the pod template", func(t *testing.T) {
		configs := []values.PAMSlurmAdopt{
			{},
			{Enabled: true},
			{Enabled: true, ExemptUsers: []string{"bob"}, ExemptGroups: []string{"admins"}},
		}

		var expected corev1.PodTemplateSpec
		for index, config := range configs {
			nodeSet := createNodeSet(config.Enabled)
			nodeSet.PAMSlurmAdopt = config
			statefulSet, err := worker.RenderNodeSetStatefulSet(
				nodeSet,
				&slurmv1.Secrets{},
				false,
				false,
			)
			assert.NoError(t, err)
			if index == 0 {
				expected = statefulSet.Spec.Template
				continue
			}
			assert.Equal(t, expected, statefulSet.Spec.Template)
		}
	})
}

func TestRenderNodeSetStatefulSet_SupervisordConfig(t *testing.T) {
	createNodeSet := func(configMapName string) *values.SlurmNodeSet {
		return &values.SlurmNodeSet{
			Name: "test-nodeset",
			ParentalCluster: client.ObjectKey{
				Namespace: "test-namespace",
				Name:      "test-cluster",
			},
			ContainerSlurmd: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image:           "test-image",
					ImagePullPolicy: corev1.PullIfNotPresent,
					Resources: corev1.ResourceList{
						corev1.ResourceMemory:           resource.MustParse("1Gi"),
						corev1.ResourceCPU:              resource.MustParse("100m"),
						corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
					},
				},
			},
			ContainerMunge: values.Container{
				NodeContainer: slurmv1.NodeContainer{Image: "munge-image"},
			},
			VolumeSpool: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
			},
			VolumeJail: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
			},
			StatefulSet: values.StatefulSet{
				Replicas: 1,
			},
			SupervisorDConfigMapName: configMapName,
			SSHDConfigMapName:        "sshd-config",
			GPU:                      &slurmv1alpha1.GPUSpec{Enabled: false},
		}
	}

	for _, tt := range []struct {
		name          string
		configMapName string
		wantMount     bool
	}{
		{
			name:      "bundled configuration",
			wantMount: false,
		},
		{
			name:          "custom ConfigMap override",
			configMapName: "custom-supervisord",
			wantMount:     true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result, err := worker.RenderNodeSetStatefulSet(
				createNodeSet(tt.configMapName),
				&slurmv1.Secrets{},
				false,
				false,
			)
			if !assert.NoError(t, err) {
				return
			}

			slurmd := result.Spec.Template.Spec.Containers[0]
			if tt.wantMount {
				assertVolumeMount(
					t,
					slurmd.VolumeMounts,
					consts.VolumeNameSupervisordConfigMap,
					consts.VolumeMountPathSupervisordConfig,
				)

				for i := range result.Spec.Template.Spec.Volumes {
					volume := &result.Spec.Template.Spec.Volumes[i]
					if volume.Name == consts.VolumeNameSupervisordConfigMap {
						if assert.NotNil(t, volume.ConfigMap) {
							assert.Equal(t, tt.configMapName, volume.ConfigMap.Name)
						}
						return
					}
				}
				t.Fatalf("volume %s not found", consts.VolumeNameSupervisordConfigMap)
			}

			assertNoVolumeMount(t, slurmd.VolumeMounts, consts.VolumeNameSupervisordConfigMap)
			for i := range result.Spec.Template.Spec.Volumes {
				assert.NotEqual(t, consts.VolumeNameSupervisordConfigMap, result.Spec.Template.Spec.Volumes[i].Name)
			}
		})
	}
}

func TestRenderNodeSetStatefulSet_NodeRealMemoryMetadata(t *testing.T) {
	createNodeSet := func() *values.SlurmNodeSet {
		return &values.SlurmNodeSet{
			Name: "test-nodeset",
			ParentalCluster: client.ObjectKey{
				Namespace: "test-namespace",
				Name:      "test-cluster",
			},
			ContainerSlurmd: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image: "test-image",
					Resources: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("1G"),
						corev1.ResourceCPU:    resource.MustParse("1"),
					},
				},
			},
			ContainerMunge: values.Container{
				NodeContainer: slurmv1.NodeContainer{Image: "munge-image"},
			},
			VolumeSpool: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
			},
			VolumeJail: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
			},
			StatefulSet:              values.StatefulSet{Replicas: 1},
			SupervisorDConfigMapName: "supervisord-config",
			SSHDConfigMapName:        "sshd-config",
			GPU:                      &slurmv1alpha1.GPUSpec{Enabled: false},
		}
	}

	t.Run("exports the rendered Slurm RealMemory in bytes", func(t *testing.T) {
		result, err := worker.RenderNodeSetStatefulSet(
			createNodeSet(),
			&slurmv1.Secrets{},
			false,
			false,
		)
		assert.NoError(t, err)

		for _, container := range result.Spec.Template.Spec.Containers {
			if container.Name == consts.ContainerNameSlurmd {
				// Slurm RealMemory is expressed in whole MiB: 1G becomes 953 MiB.
				assertEnvValue(t, container.Env, consts.EnvNodeRealMemoryBytes, "999292928")
				return
			}
		}
		t.Fatal("slurmd container not found")
	})

	for _, envName := range []string{
		consts.EnvDockerEnabled,
		consts.EnvNodeRealMemoryBytes,
		consts.EnvNodePlatformTag,
		consts.EnvNodePlatformTags,
		"SOPERATOR_NODE_CPUS",
		"NODESET_GPU_ENABLED",
		"CHECKS_PLATFORM_TAG",
		"CHECKS_PLATFORM_TAGS",
		"CHECKS_NODE_REAL_MEM_BYTES",
	} {
		t.Run("rejects a custom override of "+envName, func(t *testing.T) {
			nodeSet := createNodeSet()
			nodeSet.ContainerSlurmd.CustomEnv = []corev1.EnvVar{{
				Name:  envName,
				Value: "1",
			}}

			_, err := worker.RenderNodeSetStatefulSet(
				nodeSet,
				&slurmv1.Secrets{},
				false,
				false,
			)
			assert.ErrorContains(t, err, "is managed by Soperator")
		})
	}

	for _, gpuEnabled := range []bool{false, true} {
		t.Run("GPU platform configuration enabled="+strconv.FormatBool(gpuEnabled), func(t *testing.T) {
			nodeSet := createNodeSet()
			nodeSet.GPU.Enabled = gpuEnabled
			nodeSet.NodeStatic = "CPUs=128 Boards=1 SocketsPerBoard=2 CoresPerSocket=32 ThreadsPerCore=2 GRES=gpu:nvidia_h200:8"
			result, err := worker.RenderNodeSetStatefulSet(nodeSet, &slurmv1.Secrets{}, true, false)
			if !assert.NoError(t, err) {
				return
			}
			for _, container := range result.Spec.Template.Spec.Containers {
				if container.Name != consts.ContainerNameSlurmd {
					continue
				}
				assertEnvValue(t, container.Env, "NODESET_GPU_ENABLED", strconv.FormatBool(gpuEnabled))
				for name, value := range map[string]string{
					"CPUS": "128", "SOCKETSPERBOARD": "2", "CORESPERSOCKET": "32",
					"THREADSPERCORE": "2", "GRES": "gpu:nvidia_h200:8",
				} {
					assertEnvValue(t, container.Env, consts.EnvNodePrefix+name, value)
				}
				for _, env := range container.Env {
					assert.NotEqual(t, consts.EnvNodePrefix+"BOARDS", env.Name)
				}
				tag, tags := "CPU", "CPU"
				if gpuEnabled {
					tag, tags = "8xH200", "8xH200,8xGPU"
				}
				assertEnvValue(t, container.Env, consts.EnvNodePlatformTag, tag)
				assertEnvValue(t, container.Env, consts.EnvNodePlatformTags, tags)
				return
			}
			t.Fatal("slurmd container not found")
		})
	}
}

func TestRenderNodeSetStatefulSet_PersistentVolumeClaimRetentionPolicy(t *testing.T) {
	createNodeSet := func(ephemeralNodes *bool, jailSubMounts []slurmv1alpha1.NodeVolumeMount, customVolumeMounts []slurmv1alpha1.NodeVolumeMount) *values.SlurmNodeSet {
		return &values.SlurmNodeSet{
			Name: "test-nodeset",
			ParentalCluster: client.ObjectKey{
				Namespace: "test-namespace",
				Name:      "test-cluster",
			},
			ContainerSlurmd: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image:           "test-image",
					ImagePullPolicy: corev1.PullIfNotPresent,
					Resources: corev1.ResourceList{
						corev1.ResourceMemory:           resource.MustParse("1Gi"),
						corev1.ResourceCPU:              resource.MustParse("100m"),
						corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
					},
				},
			},
			ContainerMunge: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image: "munge-image",
				},
			},
			VolumeSpool: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
			},
			VolumeJail: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
			},
			JailSubMounts:      jailSubMounts,
			CustomVolumeMounts: customVolumeMounts,
			StatefulSet: values.StatefulSet{
				Replicas: 1,
			},
			SupervisorDConfigMapName: "supervisord-config",
			SSHDConfigMapName:        "sshd-config",
			GPU:                      &slurmv1alpha1.GPUSpec{Enabled: false},
			EphemeralNodes:           ephemeralNodes,
		}
	}

	tests := []struct {
		name                string
		nodeSet             *values.SlurmNodeSet
		expectedWhenDeleted kruisev1b1.PersistentVolumeClaimRetentionPolicyType
		expectedWhenScaled  kruisev1b1.PersistentVolumeClaimRetentionPolicyType
	}{
		{
			name:                "default delete for non-ephemeral nodes when no explicit policy is set",
			nodeSet:             createNodeSet(ptr.To(false), nil, nil),
			expectedWhenDeleted: kruisev1b1.DeletePersistentVolumeClaimRetentionPolicyType,
			expectedWhenScaled:  kruisev1b1.DeletePersistentVolumeClaimRetentionPolicyType,
		},
		{
			name:                "default delete for ephemeral nodes when no explicit policy is set",
			nodeSet:             createNodeSet(ptr.To(true), nil, nil),
			expectedWhenDeleted: kruisev1b1.DeletePersistentVolumeClaimRetentionPolicyType,
			expectedWhenScaled:  kruisev1b1.DeletePersistentVolumeClaimRetentionPolicyType,
		},
		{
			name: "delete when nodeSet policy requests delete on scale down",
			nodeSet: func() *values.SlurmNodeSet {
				ns := createNodeSet(ptr.To(true), nil, nil)
				ns.PersistentVolumeClaimRetentionPolicy = &kruisev1b1.StatefulSetPersistentVolumeClaimRetentionPolicy{
					WhenDeleted: kruisev1b1.DeletePersistentVolumeClaimRetentionPolicyType,
					WhenScaled:  kruisev1b1.DeletePersistentVolumeClaimRetentionPolicyType,
				}
				return ns
			}(),
			expectedWhenDeleted: kruisev1b1.DeletePersistentVolumeClaimRetentionPolicyType,
			expectedWhenScaled:  kruisev1b1.DeletePersistentVolumeClaimRetentionPolicyType,
		},
		{
			name: "retain when nodeSet policy is retain",
			nodeSet: func() *values.SlurmNodeSet {
				ns := createNodeSet(ptr.To(true), nil, nil)
				ns.PersistentVolumeClaimRetentionPolicy = &kruisev1b1.StatefulSetPersistentVolumeClaimRetentionPolicy{
					WhenDeleted: kruisev1b1.RetainPersistentVolumeClaimRetentionPolicyType,
					WhenScaled:  kruisev1b1.RetainPersistentVolumeClaimRetentionPolicyType,
				}
				return ns
			}(),
			expectedWhenDeleted: kruisev1b1.RetainPersistentVolumeClaimRetentionPolicyType,
			expectedWhenScaled:  kruisev1b1.RetainPersistentVolumeClaimRetentionPolicyType,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := worker.RenderNodeSetStatefulSet(
				tt.nodeSet,
				&slurmv1.Secrets{},
				true,
				false,
			)
			assert.NoError(t, err)
			if assert.NotNil(t, result.Spec.PersistentVolumeClaimRetentionPolicy) {
				assert.Equal(t, tt.expectedWhenDeleted, result.Spec.PersistentVolumeClaimRetentionPolicy.WhenDeleted)
				assert.Equal(t, tt.expectedWhenScaled, result.Spec.PersistentVolumeClaimRetentionPolicy.WhenScaled)
			}
		})
	}
}

func TestRenderNodeSetStatefulSet_ScaleStrategy(t *testing.T) {
	makeNodeSet := func(maxUnavailable intstr.IntOrString) *values.SlurmNodeSet {
		return &values.SlurmNodeSet{
			Name: "test-nodeset",
			ParentalCluster: client.ObjectKey{
				Namespace: "test-namespace",
				Name:      "test-cluster",
			},
			ContainerSlurmd: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image:           "test-image",
					ImagePullPolicy: corev1.PullIfNotPresent,
					Resources: corev1.ResourceList{
						corev1.ResourceMemory:           resource.MustParse("1Gi"),
						corev1.ResourceCPU:              resource.MustParse("100m"),
						corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
					},
				},
			},
			ContainerMunge: values.Container{
				NodeContainer: slurmv1.NodeContainer{Image: "munge-image"},
			},
			VolumeSpool: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"}},
			VolumeJail:  corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"}},
			StatefulSet: values.StatefulSet{
				Replicas:       1,
				MaxUnavailable: maxUnavailable,
			},
			SupervisorDConfigMapName: "supervisord-config",
			SSHDConfigMapName:        "sshd-config",
			GPU:                      &slurmv1alpha1.GPUSpec{Enabled: false},
		}
	}

	tests := []struct {
		name           string
		maxUnavailable intstr.IntOrString
	}{
		{
			name:           "absolute MaxUnavailable is propagated to scale and update strategies",
			maxUnavailable: intstr.FromInt32(500),
		},
		{
			name:           "percentage MaxUnavailable is propagated to scale and update strategies",
			maxUnavailable: intstr.FromString("10%"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := worker.RenderNodeSetStatefulSet(
				makeNodeSet(tt.maxUnavailable),
				&slurmv1.Secrets{},
				true,
				false,
			)
			assert.NoError(t, err)

			if assert.NotNil(t, result.Spec.ScaleStrategy) &&
				assert.NotNil(t, result.Spec.ScaleStrategy.MaxUnavailable) {
				assert.Equal(t, tt.maxUnavailable, *result.Spec.ScaleStrategy.MaxUnavailable,
					"ScaleStrategy.MaxUnavailable should mirror StatefulSet.MaxUnavailable")
			}

			if assert.NotNil(t, result.Spec.UpdateStrategy.RollingUpdate) &&
				assert.NotNil(t, result.Spec.UpdateStrategy.RollingUpdate.MaxUnavailable) {
				assert.Equal(t, tt.maxUnavailable, *result.Spec.UpdateStrategy.RollingUpdate.MaxUnavailable,
					"UpdateStrategy.RollingUpdate.MaxUnavailable should mirror StatefulSet.MaxUnavailable")
			}

			assert.Equal(t, appsv1.RollingUpdateStatefulSetStrategyType, result.Spec.UpdateStrategy.Type)
			assert.Equal(t, consts.LabelWorkerValue, result.Labels[consts.LabelWorkerKey])
		})
	}

	t.Run("slurm-aware rolling update uses onDelete internally", func(t *testing.T) {
		nodeSet := makeNodeSet(intstr.FromString("20%"))
		nodeSet.UpdateStrategy = consts.UpdateStrategySlurmAwareRollingUpdate

		result, err := worker.RenderNodeSetStatefulSet(
			nodeSet,
			&slurmv1.Secrets{},
			true,
			false,
		)
		assert.NoError(t, err)
		assert.Equal(t, appsv1.OnDeleteStatefulSetStrategyType, result.Spec.UpdateStrategy.Type)
		assert.Nil(t, result.Spec.UpdateStrategy.RollingUpdate)
		assert.Equal(t, kruisev1b1.OnPVCDeleteVolumeClaimUpdateStrategyType, result.Spec.VolumeClaimUpdateStrategy.Type)
		assert.Equal(t, consts.LabelWorkerValue, result.Labels[consts.LabelWorkerKey])
		assert.Equal(t, intstr.FromString("20%"), *result.Spec.ScaleStrategy.MaxUnavailable)
	})

	t.Run("unsupported strategy returns an error", func(t *testing.T) {
		nodeSet := makeNodeSet(intstr.FromString("20%"))
		nodeSet.UpdateStrategy = consts.UpdateStrategy("unsupported")

		_, err := worker.RenderNodeSetStatefulSet(
			nodeSet,
			&slurmv1.Secrets{},
			true,
			false,
		)
		assert.ErrorContains(t, err, `unsupported update strategy "unsupported"`)
	})
}

func TestRenderNodeSetStatefulSet_EphemeralNodesReserveOrdinals(t *testing.T) {
	createNodeSetWithActiveNodes := func(ephemeralNodes bool, activeNodes []int32) *values.SlurmNodeSet {
		return &values.SlurmNodeSet{
			Name: "test-nodeset",
			ParentalCluster: client.ObjectKey{
				Namespace: "test-namespace",
				Name:      "test-cluster",
			},
			ContainerSlurmd: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image:           "test-image",
					ImagePullPolicy: corev1.PullIfNotPresent,
					Resources: corev1.ResourceList{
						corev1.ResourceMemory:           resource.MustParse("1Gi"),
						corev1.ResourceCPU:              resource.MustParse("100m"),
						corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
					},
				},
			},
			ContainerMunge: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Image: "munge-image",
				},
			},
			VolumeSpool: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
			},
			VolumeJail: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
			},
			StatefulSet: values.StatefulSet{
				Name:     "test-sts",
				Replicas: 10, // Original replicas, should be overridden for ephemeral
			},
			ServiceUmbrella:          values.Service{Name: "test-umbrella"},
			SupervisorDConfigMapName: "supervisord-config",
			SSHDConfigMapName:        "sshd-config",
			GPU:                      &slurmv1alpha1.GPUSpec{Enabled: false},
			EphemeralNodes:           &ephemeralNodes,
			ActiveNodes:              activeNodes,
		}
	}

	tests := []struct {
		name                    string
		ephemeralNodes          bool
		activeNodes             []int32
		expectedReplicas        int32
		expectedReserveOrdinals []int32 // ordinal values
	}{
		{
			name:                    "ephemeral disabled uses original replicas",
			ephemeralNodes:          false,
			activeNodes:             []int32{0, 1, 2},
			expectedReplicas:        10, // Original replicas
			expectedReserveOrdinals: nil,
		},
		{
			name:                    "ephemeral enabled with empty activeNodes creates zero replicas",
			ephemeralNodes:          true,
			activeNodes:             []int32{},
			expectedReplicas:        0,
			expectedReserveOrdinals: nil,
		},
		{
			name:                    "ephemeral enabled with consecutive nodes",
			ephemeralNodes:          true,
			activeNodes:             []int32{0, 1, 2},
			expectedReplicas:        3,
			expectedReserveOrdinals: nil, // No gaps, no reserved ordinals
		},
		{
			name:                    "ephemeral enabled with gaps in ordinals",
			ephemeralNodes:          true,
			activeNodes:             []int32{0, 3, 5, 7, 12},
			expectedReplicas:        5,
			expectedReserveOrdinals: []int32{1, 2, 4, 6, 8, 9, 10, 11},
		},
		{
			name:                    "ephemeral enabled with single high ordinal",
			ephemeralNodes:          true,
			activeNodes:             []int32{5},
			expectedReplicas:        1,
			expectedReserveOrdinals: []int32{0, 1, 2, 3, 4},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodeSet := createNodeSetWithActiveNodes(tt.ephemeralNodes, tt.activeNodes)

			result, err := worker.RenderNodeSetStatefulSet(
				nodeSet,
				&slurmv1.Secrets{},
				true,
				false,
			)
			assert.NoError(t, err)

			// Verify replicas
			assert.NotNil(t, result.Spec.Replicas, "replicas should not be nil")
			assert.Equal(t, tt.expectedReplicas, *result.Spec.Replicas,
				"expected replicas to be %d, got %d", tt.expectedReplicas, *result.Spec.Replicas)

			// Verify reserveOrdinals
			if tt.expectedReserveOrdinals == nil {
				assert.Empty(t, result.Spec.ReserveOrdinals,
					"expected no reserveOrdinals, but got %v", result.Spec.ReserveOrdinals)
			} else {
				assert.Len(t, result.Spec.ReserveOrdinals, len(tt.expectedReserveOrdinals),
					"expected %d reserveOrdinals, got %d",
					len(tt.expectedReserveOrdinals), len(result.Spec.ReserveOrdinals))

				// Verify each reserved ordinal matches expected value
				for i, expected := range tt.expectedReserveOrdinals {
					actual := result.Spec.ReserveOrdinals[i].IntValue()
					assert.Equal(t, int(expected), actual,
						"reserveOrdinals[%d] mismatch: expected %d, got %d", i, expected, actual)
				}

				// Build sets for comprehensive verification
				activeSet := make(map[int32]bool)
				for _, ord := range tt.activeNodes {
					activeSet[ord] = true
				}

				reservedSet := make(map[int32]bool)
				for _, ord := range result.Spec.ReserveOrdinals {
					reservedSet[int32(ord.IntValue())] = true
				}

				// Verify: no reserved ordinal should be in activeNodes
				for _, ord := range result.Spec.ReserveOrdinals {
					ordVal := int32(ord.IntValue())
					assert.False(t, activeSet[ordVal],
						"reserveOrdinals contains %d which is in activeNodes - should be mutually exclusive", ordVal)
				}

				// Verify: no active ordinal should be in reserveOrdinals
				for _, ord := range tt.activeNodes {
					assert.False(t, reservedSet[ord],
						"activeNodes contains %d which is in reserveOrdinals - should be mutually exclusive", ord)
				}

				// Verify: every ordinal from 0 to maxOrdinal is in exactly one of the sets
				maxOrdinal := int32(0)
				for _, ord := range tt.activeNodes {
					if ord > maxOrdinal {
						maxOrdinal = ord
					}
				}

				for i := int32(0); i <= maxOrdinal; i++ {
					isActive := activeSet[i]
					isReserved := reservedSet[i]
					assert.True(t, isActive != isReserved,
						"ordinal %d should be in exactly one of activeNodes or reserveOrdinals (active=%v, reserved=%v)",
						i, isActive, isReserved)
				}
			}

			// Verify that with ephemeral nodes, OpenKruise will create pods only at activeNodes ordinals
			if tt.ephemeralNodes && len(tt.activeNodes) > 0 {
				t.Logf("With activeNodes=%v and reserveOrdinals=%v, OpenKruise will create pods at ordinals: %v",
					tt.activeNodes, tt.expectedReserveOrdinals, tt.activeNodes)

				// Verify that replicas + len(reserveOrdinals) = maxOrdinal + 1
				maxOrdinal := int32(0)
				for _, ord := range tt.activeNodes {
					if ord > maxOrdinal {
						maxOrdinal = ord
					}
				}
				expectedTotal := maxOrdinal + 1
				actualTotal := *result.Spec.Replicas + int32(len(result.Spec.ReserveOrdinals))
				assert.Equal(t, expectedTotal, actualTotal,
					"replicas + reserveOrdinals should equal maxOrdinal+1")
			}
		})
	}
}

func newNodeSetWithExtras(labels, annotations map[string]string) *values.SlurmNodeSet {
	return &values.SlurmNodeSet{
		Name: "test-nodeset",
		ParentalCluster: client.ObjectKey{
			Namespace: "test-namespace",
			Name:      "test-cluster",
		},
		Labels:      labels,
		Annotations: annotations,
		ContainerSlurmd: values.Container{
			NodeContainer: slurmv1.NodeContainer{
				Image:           "test-image",
				ImagePullPolicy: corev1.PullIfNotPresent,
				Resources: corev1.ResourceList{
					corev1.ResourceMemory:           resource.MustParse("1Gi"),
					corev1.ResourceCPU:              resource.MustParse("100m"),
					corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
				},
			},
		},
		ContainerMunge: values.Container{
			NodeContainer: slurmv1.NodeContainer{
				Image: "munge-image",
			},
		},
		VolumeSpool: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/spool"},
		},
		VolumeJail: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/jail"},
		},
		StatefulSet: values.StatefulSet{
			Replicas: 1,
		},
		ServiceUmbrella:          values.Service{Name: "test-umbrella"},
		SupervisorDConfigMapName: "supervisord-config",
		SSHDConfigMapName:        "sshd-config",
		GPU:                      &slurmv1alpha1.GPUSpec{Enabled: false},
	}
}

func renderNodeSetStatefulSetWithExtras(t *testing.T, nodeSet *values.SlurmNodeSet) kruisev1b1.StatefulSet {
	t.Helper()

	result, err := worker.RenderNodeSetStatefulSet(
		nodeSet,
		&slurmv1.Secrets{},
		false,
		false,
	)
	assert.NoError(t, err)

	return result
}

func TestRenderNodeSetStatefulSet_CustomLabelsAndAnnotations(t *testing.T) {
	result := renderNodeSetStatefulSetWithExtras(t, newNodeSetWithExtras(
		map[string]string{"gcore.com/flavor": "gpu-8x-h100"},
		map[string]string{"gcore.com/note": "abc"},
	))

	assert.Equal(t, "gpu-8x-h100", result.Labels["gcore.com/flavor"])
	assert.Equal(t, "gpu-8x-h100", result.Spec.Template.Labels["gcore.com/flavor"])
	assert.Equal(t, consts.LabelWorkerValue, result.Spec.Template.Labels[consts.LabelWorkerKey])
	assert.Equal(t, "abc", result.Spec.Template.Annotations["gcore.com/note"])
}

func TestRenderNodeSetStatefulSet_ExtraLabelsDoNotOverrideSelector(t *testing.T) {
	selector := renderNodeSetStatefulSetWithExtras(t, newNodeSetWithExtras(nil, nil)).Spec.Selector.MatchLabels
	assert.NotEmpty(t, selector)

	hijack := make(map[string]string, len(selector))
	for k := range selector {
		hijack[k] = "hijacked"
	}

	result := renderNodeSetStatefulSetWithExtras(t, newNodeSetWithExtras(hijack, nil))

	assert.Equal(t, selector, result.Spec.Selector.MatchLabels)
	for k, v := range selector {
		assert.Equal(t, v, result.Spec.Template.Labels[k], "pod template label %q must match the selector", k)
		assert.Equal(t, v, result.Labels[k], "StatefulSet label %q must not be overridden", k)
	}
}

func TestRenderNodeSetStatefulSet_ExtraLabelsAndAnnotationsOnClaimTemplates(t *testing.T) {
	nodeSet := newNodeSetWithExtras(
		map[string]string{
			"gcore.com/project-id":   "123",
			consts.LabelComponentKey: "hijacked",
		},
		map[string]string{"gcore.com/note": "abc"},
	)
	nodeSet.CustomVolumeMounts = []slurmv1alpha1.NodeVolumeMount{{
		Name:      "scratch",
		MountPath: "/mnt/scratch",
		VolumeClaimTemplateSpec: &corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
		},
	}}

	result := renderNodeSetStatefulSetWithExtras(t, nodeSet)

	if assert.Len(t, result.Spec.VolumeClaimTemplates, 1) {
		pvc := result.Spec.VolumeClaimTemplates[0]
		assert.Equal(t, "scratch", pvc.Name)
		assert.Equal(t, "123", pvc.Labels["gcore.com/project-id"])
		assert.Equal(t, "abc", pvc.Annotations["gcore.com/note"])
		assert.Equal(t, consts.ComponentTypeNodeSet.String(), pvc.Labels[consts.LabelComponentKey],
			"operator-owned labels must not be overridden")
	}
}
