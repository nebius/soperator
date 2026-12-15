package worker_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/render/worker"
	"nebius.ai/slurm-operator/internal/values"
)

func memorySubMount(name, mountPath string) slurmv1alpha1.NodeVolumeMount {
	return slurmv1alpha1.NodeVolumeMount{
		Name:      name,
		MountPath: mountPath,
		VolumeSource: &corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory},
		},
	}
}

func TestDropInMemoryJailSubMounts(t *testing.T) {
	nodeSet := &values.SlurmNodeSet{
		Name:            "worker",
		ParentalCluster: client.ObjectKey{Namespace: "soperator", Name: "soperator"},
		ContainerSlurmd: values.Container{NodeContainer: slurmv1.NodeContainer{
			Image: "slurmd",
			Resources: corev1.ResourceList{
				corev1.ResourceMemory:           resource.MustParse("1Gi"),
				corev1.ResourceCPU:              resource.MustParse("100m"),
				corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
			},
		}},
		ContainerMunge:    values.Container{NodeContainer: slurmv1.NodeContainer{Image: "munge"}},
		VolumeSpool:       corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		VolumeJail:        corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		StatefulSet:       values.StatefulSet{Replicas: 1},
		SSHDConfigMapName: "sshd-config",
		GPU:               &slurmv1alpha1.GPUSpec{},
		JailSubMounts: []slurmv1alpha1.NodeVolumeMount{
			memorySubMount("memory", "/mnt/memory"),
			memorySubMount("memory-slash", "/mnt/memory/"),
			memorySubMount("memory-nested", "/mnt/memory/data"),
			memorySubMount("memory-data", "/mnt/memory-data"),
		},
	}

	dropped := worker.DropInMemoryJailSubMounts(nodeSet)

	var droppedNames, keptNames []string
	for _, subMount := range dropped {
		droppedNames = append(droppedNames, subMount.Name)
	}
	for _, subMount := range nodeSet.JailSubMounts {
		keptNames = append(keptNames, subMount.Name)
	}
	assert.Equal(t, []string{"memory", "memory-slash"}, droppedNames)
	assert.Equal(t, []string{"memory-nested", "memory-data"}, keptNames)

	sts, err := worker.RenderNodeSetStatefulSet(nodeSet, &slurmv1.Secrets{}, consts.CGroupV2, false, false)
	require.NoError(t, err)
	for _, volume := range sts.Spec.Template.Spec.Volumes {
		assert.NotContains(t, []string{"memory", "memory-slash"}, volume.Name)
	}
	for _, container := range sts.Spec.Template.Spec.Containers {
		if container.Name != consts.ContainerNameSlurmd {
			continue
		}
		var inMemoryMounts []string
		for _, mount := range container.VolumeMounts {
			if mount.MountPath == consts.VolumeMountPathInMemorySubmount {
				inMemoryMounts = append(inMemoryMounts, mount.Name)
			}
		}
		assert.Equal(t, []string{consts.VolumeNameInMemorySubmount}, inMemoryMounts)
	}
}
