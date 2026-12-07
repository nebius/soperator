package login

import (
	"reflect"
	"testing"

	kruisev1b1 "github.com/openkruise/kruise-api/apps/v1beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/values"
)

func TestRenderStatefulSet_PriorityClass(t *testing.T) {
	tests := []struct {
		name          string
		priorityClass string
		expectedClass string
	}{
		{
			name:          "empty priority class",
			priorityClass: "",
			expectedClass: "",
		},
		{
			name:          "custom priority class",
			priorityClass: "high-priority",
			expectedClass: "high-priority",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			namespace := "test-namespace"
			clusterName := "test-cluster"
			nodeFilters := []slurmv1.K8sNodeFilter{{Name: "test-filter"}}
			secrets := &slurmv1.Secrets{}
			volumeSources := []slurmv1.VolumeSource{{
				Name: "test-volume",
				VolumeSource: corev1.VolumeSource{
					HostPath: &corev1.HostPathVolumeSource{},
				},
			}}

			login := &values.SlurmLogin{
				SlurmNode: slurmv1.SlurmNode{
					K8sNodeFilterName: "test-filter",
					PriorityClass:     tt.priorityClass,
				},
				ContainerSshd: values.Container{
					NodeContainer: slurmv1.NodeContainer{
						Image:           "test-sshd-image",
						ImagePullPolicy: corev1.PullIfNotPresent,
						Port:            22,
						Resources: corev1.ResourceList{
							corev1.ResourceMemory:           resource.MustParse("1Gi"),
							corev1.ResourceCPU:              resource.MustParse("100m"),
							corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
						},
					},
				},
				ContainerMunge: values.Container{
					NodeContainer: slurmv1.NodeContainer{
						Image:           "test-munge-image",
						ImagePullPolicy: corev1.PullIfNotPresent,
						Resources: corev1.ResourceList{
							corev1.ResourceMemory:           resource.MustParse("1Gi"),
							corev1.ResourceCPU:              resource.MustParse("100m"),
							corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
						},
					},
				},
				VolumeJail: slurmv1.NodeVolume{
					VolumeSourceName: &[]string{"test-volume"}[0],
				},
				StatefulSet: values.StatefulSet{
					Name:     "test-login",
					Replicas: 1,
				},
				HeadlessService:      values.Service{Name: "test-headless"},
				SSHDConfigMapName:    "test-sshd-config",
				CustomInitContainers: []corev1.Container{},
				JailSubMounts:        []slurmv1.NodeVolumeMount{},
				CustomVolumeMounts:   []slurmv1.NodeVolumeMount{},
			}

			desiredReplicas := login.StatefulSet.Replicas
			result, err := RenderStatefulSet(
				namespace,
				clusterName,
				true,
				nodeFilters,
				secrets,
				volumeSources,
				login,
				&desiredReplicas,
			)
			if err != nil {
				t.Fatalf("RenderStatefulSet() error = %v", err)
			}

			if result.Spec.Template.Spec.PriorityClassName != tt.expectedClass {
				t.Errorf("PriorityClassName = %v, want %v", result.Spec.Template.Spec.PriorityClassName, tt.expectedClass)
			}
			if result.Spec.ServiceName != login.HeadlessService.Name {
				t.Errorf("ServiceName = %q, want %q", result.Spec.ServiceName, login.HeadlessService.Name)
			}
			if result.Spec.Replicas == nil || *result.Spec.Replicas != desiredReplicas {
				t.Errorf("Replicas = %v, want %d", result.Spec.Replicas, desiredReplicas)
			}

			sshd := result.Spec.Template.Spec.Containers[0]
			if sshd.Lifecycle == nil || sshd.Lifecycle.PreStop == nil || sshd.Lifecycle.PreStop.Exec == nil {
				t.Fatal("SSHD container preStop exec hook is not configured")
			}
			if got, want := sshd.Lifecycle.PreStop.Exec.Command, []string{"/bin/sh", "-c", "sleep 15"}; !reflect.DeepEqual(got, want) {
				t.Errorf("SSHD container preStop command = %v, want %v", got, want)
			}

			externallyScaled, err := RenderStatefulSet(
				namespace,
				clusterName,
				true,
				nodeFilters,
				secrets,
				volumeSources,
				login,
				nil,
			)
			if err != nil {
				t.Fatalf("RenderStatefulSet() with externally owned replicas error = %v", err)
			}
			if externallyScaled.Spec.Replicas != nil {
				t.Errorf("externally owned Replicas = %v, want nil", externallyScaled.Spec.Replicas)
			}

			zeroReplicas := int32(0)
			scaledToZero, err := RenderStatefulSet(
				namespace,
				clusterName,
				true,
				nodeFilters,
				secrets,
				volumeSources,
				login,
				&zeroReplicas,
			)
			if err != nil {
				t.Fatalf("RenderStatefulSet() with zero replicas error = %v", err)
			}
			if scaledToZero.Spec.Replicas == nil || *scaledToZero.Spec.Replicas != zeroReplicas {
				t.Errorf("zero Replicas = %v, want %d", scaledToZero.Spec.Replicas, zeroReplicas)
			}
		})
	}
}

func TestRenderStatefulSetDocker(t *testing.T) {
	t.Run("disabled preserves the existing pod shape", func(t *testing.T) {
		podSpec, err := renderTestLogin(newTestLogin(false, false))
		if err != nil {
			t.Fatalf("RenderStatefulSet() error = %v", err)
		}
		if len(podSpec.Containers) != 1 {
			t.Fatalf("containers = %d, want 1", len(podSpec.Containers))
		}
		if got := loginEnvValue(podSpec.Containers[0].Env, consts.EnvDockerEnabled); got != "" {
			t.Fatalf("%s = %q, want absent", consts.EnvDockerEnabled, got)
		}
		if hasLoginVolumeMount(podSpec.Containers[0].VolumeMounts, "image-storage", consts.ImageStorageMountPath) {
			t.Fatal("disabled login unexpectedly has a direct image-storage mount")
		}
	})

	t.Run("enabled requires image storage", func(t *testing.T) {
		_, err := renderTestLogin(newTestLogin(true, false))
		if err == nil {
			t.Fatal("RenderStatefulSet() error = nil, want missing image-storage error")
		}
	})

	t.Run("enabled requires user isolation", func(t *testing.T) {
		login := newTestLogin(true, true)
		login.UserIsolation = nil
		_, err := renderTestLogin(login)
		if err == nil {
			t.Fatal("RenderStatefulSet() error = nil, want missing user-isolation error")
		}
	})

	t.Run("reserved Docker environment is rejected", func(t *testing.T) {
		login := newTestLogin(false, false)
		login.ContainerSshd.CustomEnv = []corev1.EnvVar{{Name: consts.EnvDockerEnabled, Value: "true"}}
		_, err := renderTestLogin(login)
		if err == nil {
			t.Fatal("RenderStatefulSet() error = nil, want reserved environment error")
		}
	})

	t.Run("enabled rejects read-only image storage", func(t *testing.T) {
		login := newTestLogin(true, true)
		login.JailSubMounts[0].ReadOnly = true
		_, err := renderTestLogin(login)
		if err == nil {
			t.Fatal("RenderStatefulSet() error = nil, want read-only image-storage error")
		}
	})

	t.Run("enabled keeps one container and mounts storage directly", func(t *testing.T) {
		podSpec, err := renderTestLogin(newTestLogin(true, true))
		if err != nil {
			t.Fatalf("RenderStatefulSet() error = %v", err)
		}
		if len(podSpec.Containers) != 1 {
			t.Fatalf("containers = %d, want 1", len(podSpec.Containers))
		}
		sshd := podSpec.Containers[0]
		if got := loginEnvValue(sshd.Env, consts.EnvDockerEnabled); got != "true" {
			t.Fatalf("%s = %q, want true", consts.EnvDockerEnabled, got)
		}
		for _, mountPath := range []string{
			consts.ImageStorageMountPath,
			consts.VolumeMountPathJailUpper + consts.ImageStorageMountPath,
		} {
			if !hasLoginVolumeMount(sshd.VolumeMounts, "image-storage", mountPath) {
				t.Fatalf("image-storage mount %q is missing", mountPath)
			}
		}
		for _, volume := range podSpec.Volumes {
			if volume.Name == consts.VolumeNameRuntime {
				t.Fatal("same-container login Docker must not add a shared runtime volume")
			}
		}
	})
}

func newTestLogin(dockerEnabled, withStorage bool) *values.SlurmLogin {
	login := &values.SlurmLogin{
		SlurmNode: slurmv1.SlurmNode{K8sNodeFilterName: "test-filter"},
		ContainerSshd: values.Container{NodeContainer: slurmv1.NodeContainer{
			Image: "test-sshd-image",
			Resources: corev1.ResourceList{
				corev1.ResourceMemory: resource.MustParse("1Gi"),
			},
		}},
		ContainerMunge:    values.Container{NodeContainer: slurmv1.NodeContainer{Image: "test-munge-image"}},
		VolumeJail:        slurmv1.NodeVolume{VolumeSourceName: ptr.To("test-volume")},
		StatefulSet:       values.StatefulSet{Name: "test-login", Replicas: 1},
		HeadlessService:   values.Service{Name: "test-headless"},
		SSHDConfigMapName: "test-sshd-config",
		DockerEnabled:     dockerEnabled,
	}
	if dockerEnabled {
		login.UserIsolation = &slurmv1.LoginUserIsolation{Enabled: ptr.To(true)}
	}
	if withStorage {
		login.JailSubMounts = []slurmv1.NodeVolumeMount{{
			Name:                    "image-storage",
			MountPath:               consts.ImageStorageMountPath,
			VolumeClaimTemplateSpec: &corev1.PersistentVolumeClaimSpec{},
		}}
	}
	return login
}

func renderTestLogin(login *values.SlurmLogin) (corev1.PodSpec, error) {
	desiredReplicas := login.StatefulSet.Replicas
	result, err := RenderStatefulSet(
		"test-namespace",
		"test-cluster",
		false,
		[]slurmv1.K8sNodeFilter{{Name: "test-filter"}},
		&slurmv1.Secrets{},
		[]slurmv1.VolumeSource{{
			Name:         "test-volume",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		}},
		login,
		&desiredReplicas,
	)
	return result.Spec.Template.Spec, err
}

func loginEnvValue(env []corev1.EnvVar, name string) string {
	for _, variable := range env {
		if variable.Name == name {
			return variable.Value
		}
	}
	return ""
}

func hasLoginVolumeMount(mounts []corev1.VolumeMount, name, mountPath string) bool {
	for _, mount := range mounts {
		if mount.Name == name && mount.MountPath == mountPath {
			return true
		}
	}
	return false
}

func TestRenderStatefulSetUpdateStrategy(t *testing.T) {
	tests := []struct {
		name      string
		strategy  consts.UpdateStrategy
		expected  appsv1.StatefulSetUpdateStrategyType
		wantError bool
	}{
		{"omitted without API defaults", "", appsv1.OnDeleteStatefulSetStrategyType, false},
		{"delayed rollout", consts.UpdateStrategyDelayedRollout, appsv1.OnDeleteStatefulSetStrategyType, false},
		{"automatic rolling updates", consts.UpdateStrategyRollingUpdate, appsv1.RollingUpdateStatefulSetStrategyType, false},
		{"unsupported strategy", "unsupported", "", true},
	}
	var defaultTemplate *corev1.PodTemplateSpec
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			login := newTestLogin(false, false)
			login.UpdateStrategy = tt.strategy
			login.StatefulSet.MaxUnavailable = intstr.FromString("40%")
			for _, replicas := range []*int32{ptr.To(int32(3)), nil} {
				result, err := RenderStatefulSet(
					"test-namespace", "test-cluster", false,
					[]slurmv1.K8sNodeFilter{{Name: "test-filter"}}, &slurmv1.Secrets{},
					[]slurmv1.VolumeSource{{Name: "test-volume", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
					login, replicas,
				)
				if tt.wantError {
					require.ErrorContains(t, err, "configure login update strategy: unsupported value")
					continue
				}
				require.NoError(t, err)
				require.Equal(t, replicas, result.Spec.Replicas)
				require.Equal(t, tt.expected, result.Spec.UpdateStrategy.Type)
				if tt.expected == appsv1.OnDeleteStatefulSetStrategyType {
					require.Nil(t, result.Spec.UpdateStrategy.RollingUpdate)
				} else {
					rolling := result.Spec.UpdateStrategy.RollingUpdate
					require.NotNil(t, rolling)
					require.Equal(t, login.StatefulSet.MaxUnavailable, *rolling.MaxUnavailable)
					require.Equal(t, kruisev1b1.RecreatePodUpdateStrategyType, rolling.PodUpdatePolicy)
					require.EqualValues(t, 0, *rolling.Partition)
					require.EqualValues(t, 0, *rolling.MinReadySeconds)
				}
				if defaultTemplate == nil {
					defaultTemplate = result.Spec.Template.DeepCopy()
				}
				require.Equal(t, *defaultTemplate, result.Spec.Template, "strategy selection must not change the pod template")
			}
		})
	}
}

func renderStatefulSetWithExtras(t *testing.T, labels, annotations map[string]string) kruisev1b1.StatefulSet {
	t.Helper()

	namespace := "test-namespace"
	clusterName := "test-cluster"
	nodeFilters := []slurmv1.K8sNodeFilter{{Name: "test-filter"}}
	secrets := &slurmv1.Secrets{}
	volumeSources := []slurmv1.VolumeSource{
		{
			Name:         "test-volume",
			VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{}},
		},
	}

	login := &values.SlurmLogin{
		SlurmNode: slurmv1.SlurmNode{
			K8sNodeFilterName: "test-filter",
		},
		Labels:      labels,
		Annotations: annotations,
		ContainerSshd: values.Container{
			NodeContainer: slurmv1.NodeContainer{
				Image: "test-sshd-image",
				Port:  22,
				Resources: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("1Gi"),
					corev1.ResourceCPU:    resource.MustParse("100m"),
				},
			},
		},
		ContainerMunge: values.Container{
			NodeContainer: slurmv1.NodeContainer{
				Image: "test-munge-image",
				Resources: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("1Gi"),
					corev1.ResourceCPU:    resource.MustParse("100m"),
				},
			},
		},
		VolumeJail:      slurmv1.NodeVolume{VolumeSourceName: &[]string{"test-volume"}[0]},
		StatefulSet:     values.StatefulSet{Name: "test-login", Replicas: 1},
		HeadlessService: values.Service{Name: "test-headless"},
	}

	desiredReplicas := login.StatefulSet.Replicas
	result, err := RenderStatefulSet(namespace, clusterName, true, nodeFilters, secrets, volumeSources, login, &desiredReplicas)
	require.NoError(t, err)

	return result
}

func TestRenderStatefulSet_CustomLabelsAndAnnotations(t *testing.T) {
	result := renderStatefulSetWithExtras(t, map[string]string{"gcore.com/project-id": "123"}, map[string]string{"gcore.com/note": "abc"})

	if got := result.Labels["gcore.com/project-id"]; got != "123" {
		t.Errorf("StatefulSet label = %v, want 123", got)
	}
	if got := result.Spec.Template.Labels["gcore.com/project-id"]; got != "123" {
		t.Errorf("Pod template label = %v, want 123", got)
	}
	if got := result.Spec.Template.Annotations["gcore.com/note"]; got != "abc" {
		t.Errorf("Pod template annotation = %v, want abc", got)
	}
}

func TestRenderStatefulSet_ExtraLabelsDoNotOverrideSelector(t *testing.T) {
	selector := renderStatefulSetWithExtras(t, nil, nil).Spec.Selector.MatchLabels
	require.NotEmpty(t, selector)

	hijack := make(map[string]string, len(selector))
	for k := range selector {
		hijack[k] = "hijacked"
	}

	result := renderStatefulSetWithExtras(t, hijack, nil)

	assert.Equal(t, selector, result.Spec.Selector.MatchLabels)
	for k, v := range selector {
		assert.Equal(t, v, result.Spec.Template.Labels[k], "pod template label %q must match the selector", k)
		assert.Equal(t, v, result.Labels[k], "StatefulSet label %q must not be overridden", k)
	}
}
