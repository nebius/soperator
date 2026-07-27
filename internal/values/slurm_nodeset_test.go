package values

import (
	"testing"

	kruisev1b1 "github.com/openkruise/kruise-api/apps/v1beta1"
	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/naming"
)

func TestBuildSlurmNodeSetFrom_SSSD(t *testing.T) {
	makeNodeSet := func() *slurmv1alpha1.NodeSet {
		return &slurmv1alpha1.NodeSet{
			ObjectMeta: metav1ObjectMeta("worker-a", "test-ns"),
			Spec: slurmv1alpha1.NodeSetSpec{
				Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
					Image: slurmv1alpha1.Image{Repository: "slurmd", Tag: "latest"},
					Volumes: slurmv1alpha1.WorkerVolumesSpec{
						Spool: corev1.VolumeSource{},
						Jail:  corev1.VolumeSource{},
					},
				},
				Munge: slurmv1alpha1.ContainerMungeSpec{
					Image: slurmv1alpha1.Image{Repository: "munge", Tag: "latest"},
				},
			},
		}
	}

	t.Run("uses default nodeset secret name when ref is empty", func(t *testing.T) {
		nodeSet := makeNodeSet()
		nodeSet.Spec.SSSD = &slurmv1alpha1.ContainerSSSDSpec{
			Image: slurmv1alpha1.Image{Repository: "sssd", Tag: "latest"},
		}

		result := BuildSlurmNodeSetFrom(nodeSet, "test-cluster", nil, nil, nil, nil)

		if assert.NotNil(t, result.ContainerSSSD) {
			assert.Equal(t, "sssd:latest", result.ContainerSSSD.Image)
			assert.Equal(t, consts.ContainerNameSSSD, result.ContainerSSSD.Name)
		}
		assert.True(t, result.IsSSSDSecretDefault)
		assert.Equal(t, naming.BuildNodeSetSecretSSSDConfName("test-cluster", "worker-a"), result.SSSDConfSecretName)
	})

	t.Run("uses referenced secret name when ref is set", func(t *testing.T) {
		nodeSet := makeNodeSet()
		nodeSet.Spec.SSSD = &slurmv1alpha1.ContainerSSSDSpec{
			Image: slurmv1alpha1.Image{Repository: "sssd", Tag: "latest"},
		}
		nodeSet.Spec.SSSDConfSecretRefName = "custom-worker-sssd"

		result := BuildSlurmNodeSetFrom(nodeSet, "test-cluster", nil, nil, nil, nil)

		assert.False(t, result.IsSSSDSecretDefault)
		assert.Equal(t, "custom-worker-sssd", result.SSSDConfSecretName)
	})

	t.Run("keeps sssd disabled when container is not configured", func(t *testing.T) {
		nodeSet := makeNodeSet()

		result := BuildSlurmNodeSetFrom(nodeSet, "test-cluster", nil, nil, nil, nil)

		assert.Nil(t, result.ContainerSSSD)
		assert.Empty(t, result.SSSDConfSecretName)
		assert.False(t, result.IsSSSDSecretDefault)
	})
}

func TestBuildSlurmNodeSetFrom_WorkerInitRandomDelaySeconds(t *testing.T) {
	tests := []struct {
		name     string
		delay    *int32
		expected int32
	}{
		{name: "unset falls back to the default", delay: nil, expected: slurmv1alpha1.DefaultWorkerInitRandomDelaySeconds},
		{name: "explicit zero disables the delay", delay: ptr.To(int32(0)), expected: 0},
		{name: "explicit value is kept", delay: ptr.To(int32(120)), expected: 120},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodeSet := &slurmv1alpha1.NodeSet{
				ObjectMeta: metav1ObjectMeta("worker-a", "test-ns"),
				Spec: slurmv1alpha1.NodeSetSpec{
					WorkerInitRandomDelaySeconds: tt.delay,
				},
			}

			result := BuildSlurmNodeSetFrom(nodeSet, "test-cluster", nil, nil, nil, nil)

			assert.Equal(t, tt.expected, result.WorkerInitRandomDelaySeconds)
		})
	}
}

func TestBuildSlurmNodeSetFrom_ExtraLabelsAndAnnotations(t *testing.T) {
	makeNodeSet := func() *slurmv1alpha1.NodeSet {
		return &slurmv1alpha1.NodeSet{
			ObjectMeta: metav1ObjectMeta("worker-a", "test-ns"),
			Spec: slurmv1alpha1.NodeSetSpec{
				Slurmd: slurmv1alpha1.ContainerSlurmdSpec{
					Image: slurmv1alpha1.Image{Repository: "slurmd", Tag: "latest"},
					Volumes: slurmv1alpha1.WorkerVolumesSpec{
						Spool: corev1.VolumeSource{},
						Jail:  corev1.VolumeSource{},
					},
				},
				Munge: slurmv1alpha1.ContainerMungeSpec{
					Image: slurmv1alpha1.Image{Repository: "munge", Tag: "latest"},
				},
			},
		}
	}

	t.Run("cluster-wide labels/annotations flow through when NodeSet sets none", func(t *testing.T) {
		nodeSet := makeNodeSet()

		result := BuildSlurmNodeSetFrom(nodeSet, "test-cluster", nil, nil,
			map[string]string{"gcore.com/project-id": "proj-1"},
			map[string]string{"gcore.com/note": "cluster-wide"},
		)

		assert.Equal(t, "proj-1", result.Labels["gcore.com/project-id"])
		assert.Equal(t, "cluster-wide", result.Annotations["gcore.com/note"])
	})

	t.Run("NodeSet WorkerLabels/WorkerAnnotations take precedence on conflicting keys", func(t *testing.T) {
		nodeSet := makeNodeSet()
		nodeSet.Spec.WorkerLabels = map[string]string{"gcore.com/project-id": "override", "gcore.com/flavor": "gpu-8x-h100"}
		nodeSet.Spec.WorkerAnnotations = map[string]string{"gcore.com/note": "override"}

		result := BuildSlurmNodeSetFrom(nodeSet, "test-cluster", nil, nil,
			map[string]string{"gcore.com/project-id": "proj-1"},
			map[string]string{"gcore.com/note": "cluster-wide"},
		)

		assert.Equal(t, "override", result.Labels["gcore.com/project-id"])
		assert.Equal(t, "gpu-8x-h100", result.Labels["gcore.com/flavor"])
		assert.Equal(t, "override", result.Annotations["gcore.com/note"])
	})
}

func TestDefaultPersistentVolumeClaimRetentionPolicy(t *testing.T) {
	t.Run("defaults to delete for both fields when unset", func(t *testing.T) {
		got := defaultPersistentVolumeClaimRetentionPolicy(nil)

		if assert.NotNil(t, got) {
			assert.Equal(t, kruisev1b1.DeletePersistentVolumeClaimRetentionPolicyType, got.WhenDeleted)
			assert.Equal(t, kruisev1b1.DeletePersistentVolumeClaimRetentionPolicyType, got.WhenScaled)
		}
	})

	t.Run("keeps explicit retain values", func(t *testing.T) {
		got := defaultPersistentVolumeClaimRetentionPolicy(&slurmv1alpha1.PersistentVolumeClaimRetentionPolicy{
			WhenDeleted: appsv1.RetainPersistentVolumeClaimRetentionPolicyType,
			WhenScaled:  appsv1.RetainPersistentVolumeClaimRetentionPolicyType,
		})

		if assert.NotNil(t, got) {
			assert.Equal(t, kruisev1b1.RetainPersistentVolumeClaimRetentionPolicyType, got.WhenDeleted)
			assert.Equal(t, kruisev1b1.RetainPersistentVolumeClaimRetentionPolicyType, got.WhenScaled)
		}
	})

	t.Run("defaults missing fields independently to delete", func(t *testing.T) {
		got := defaultPersistentVolumeClaimRetentionPolicy(&slurmv1alpha1.PersistentVolumeClaimRetentionPolicy{
			WhenScaled: appsv1.RetainPersistentVolumeClaimRetentionPolicyType,
		})

		if assert.NotNil(t, got) {
			assert.Equal(t, kruisev1b1.DeletePersistentVolumeClaimRetentionPolicyType, got.WhenDeleted)
			assert.Equal(t, kruisev1b1.RetainPersistentVolumeClaimRetentionPolicyType, got.WhenScaled)
		}
	})
}

func metav1ObjectMeta(name, namespace string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:      name,
		Namespace: namespace,
	}
}
