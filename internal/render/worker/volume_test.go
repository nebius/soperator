package worker

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/values"
)

func TestRenderVolumesForNodeSetMemoryBackedLimits(t *testing.T) {
	memory := resource.MustParse("96Gi")
	nodeSet := &values.SlurmNodeSet{
		ContainerSlurmd: values.Container{NodeContainer: slurmv1.NodeContainer{
			Resources: corev1.ResourceList{corev1.ResourceMemory: memory},
		}},
		GPU: &slurmv1alpha1.GPUSpec{},
	}

	volumes, _, err := renderVolumesAndClaimTemplateSpecsForNodeSet(nodeSet, &slurmv1.Secrets{})
	require.NoError(t, err)

	byName := make(map[string]corev1.Volume, len(volumes))
	for _, volume := range volumes {
		byName[volume.Name] = volume
	}
	for _, name := range []string{consts.VolumeNameInMemorySubmount, consts.VolumeNameSharedMemory} {
		emptyDir := byName[name].EmptyDir
		require.NotNil(t, emptyDir, name)
		assert.Equal(t, corev1.StorageMediumMemory, emptyDir.Medium, name)
		require.NotNil(t, emptyDir.SizeLimit, name)
		assert.True(t, memory.Equal(*emptyDir.SizeLimit), name)
	}
}

func TestRenderNvidiaPersistencedDirectory(t *testing.T) {
	for name, gpuEnabled := range map[string]bool{"GPU worker": true, "CPU worker": false} {
		t.Run(name, func(t *testing.T) {
			nodeSet := &values.SlurmNodeSet{
				ContainerSlurmd: values.Container{NodeContainer: slurmv1.NodeContainer{
					Resources: corev1.ResourceList{
						corev1.ResourceCPU:              resource.MustParse("1"),
						corev1.ResourceMemory:           resource.MustParse("1Gi"),
						corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
					},
				}},
				GPU: &slurmv1alpha1.GPUSpec{Enabled: gpuEnabled},
			}
			if gpuEnabled {
				nodeSet.NodeStatic = "Gres=gpu:8"
			}

			volumes, _, err := renderVolumesAndClaimTemplateSpecsForNodeSet(nodeSet, &slurmv1.Secrets{})
			require.NoError(t, err)
			slurmd, err := renderContainerNodeSetSlurmd(nodeSet, false, gpuEnabled)
			require.NoError(t, err)

			volume := corev1.Volume{
				Name: "nvidia-persistenced",
				VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{
					Path: "/run/nvidia-persistenced",
					Type: new(corev1.HostPathDirectoryOrCreate),
				}},
			}
			mount := corev1.VolumeMount{Name: "nvidia-persistenced", MountPath: "/run/nvidia-persistenced"}
			if gpuEnabled {
				assert.Contains(t, volumes, volume)
				assert.Contains(t, slurmd.VolumeMounts, mount)
			} else {
				assert.NotContains(t, volumes, volume)
				assert.NotContains(t, slurmd.VolumeMounts, mount)
			}
		})
	}
}
