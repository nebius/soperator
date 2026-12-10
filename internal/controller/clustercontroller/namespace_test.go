package clustercontroller

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/controller/reconciler"
	"nebius.ai/slurm-operator/internal/naming"
	"nebius.ai/slurm-operator/internal/values"
)

func TestReconcileNamespaceConfigSourceAndDisable(t *testing.T) {
	r := newTestReconciler(t)
	require.NoError(t, slurmv1alpha1.AddToScheme(r.Scheme))
	r.JailedConfig = reconciler.NewJailedConfigReconciler(r.Reconciler)
	cluster := &slurmv1.SlurmCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "slurm", UID: "cluster-uid"},
	}
	clusterValues := &values.SlurmCluster{
		NamespacedName:  types.NamespacedName{Name: cluster.Name, Namespace: cluster.Namespace},
		NamespaceConfig: values.NamespaceConfig{Enabled: true},
	}
	external := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "custom-namespace", Namespace: cluster.Namespace},
		Data:       map[string]string{"namespace.yaml": "custom configuration"},
	}
	require.NoError(t, r.Create(t.Context(), external))

	require.NoError(t, r.reconcileNamespaceConfig(t.Context(), cluster, clusterValues))
	key := types.NamespacedName{Name: naming.BuildJailedConfigNamespaceName(cluster.Name), Namespace: cluster.Namespace}
	config := &slurmv1alpha1.JailedConfig{}
	require.NoError(t, r.Get(t.Context(), key, config))
	assert.True(t, metav1.IsControlledBy(config, cluster))
	assert.Equal(t, naming.BuildConfigMapSlurmConfigsName(cluster.Name), config.Spec.ConfigMap.Name)

	// A referenced ConfigMap is read, not placed: its namespace.yaml is copied into the Slurm configs
	// ConfigMap, and the JailedConfig keeps pointing there.
	clusterValues.NamespaceConfig.ConfigMapName = external.Name
	require.NoError(t, r.loadCustomNamespaceConfig(t.Context(), cluster, clusterValues))
	require.NotNil(t, clusterValues.NamespaceConfig.CustomContent)
	assert.Equal(t, "custom configuration", *clusterValues.NamespaceConfig.CustomContent)
	require.NoError(t, r.reconcileNamespaceConfig(t.Context(), cluster, clusterValues))
	require.NoError(t, r.Get(t.Context(), key, config))
	assert.Equal(t, naming.BuildConfigMapSlurmConfigsName(cluster.Name), config.Spec.ConfigMap.Name)
	assert.True(t, metav1.IsControlledBy(config, cluster))

	clusterValues.NamespaceConfig.Enabled = false
	require.NoError(t, r.reconcileNamespaceConfig(t.Context(), cluster, clusterValues))
	assert.True(t, apierrors.IsNotFound(r.Get(t.Context(), key, config)))
	require.NoError(t, r.reconcileNamespaceConfig(t.Context(), cluster, clusterValues))
	unchanged := &corev1.ConfigMap{}
	require.NoError(t, r.Get(t.Context(), types.NamespacedName{Name: external.Name, Namespace: external.Namespace}, unchanged))
	assert.Equal(t, external.Data, unchanged.Data)
	assert.Empty(t, unchanged.OwnerReferences)
}

func TestDisableNamespaceConfigPreservesOtherOwners(t *testing.T) {
	for _, ownerUID := range []types.UID{"", "other-cluster-uid"} {
		t.Run(string(ownerUID), func(t *testing.T) {
			r := newTestReconciler(t)
			require.NoError(t, slurmv1alpha1.AddToScheme(r.Scheme))
			cluster := &slurmv1.SlurmCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "slurm", UID: "cluster-uid"},
			}
			config := &slurmv1alpha1.JailedConfig{
				ObjectMeta: metav1.ObjectMeta{Name: naming.BuildJailedConfigNamespaceName(cluster.Name), Namespace: cluster.Namespace},
			}
			if ownerUID != "" {
				otherCluster := cluster.DeepCopy()
				otherCluster.UID = ownerUID
				config.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(otherCluster, slurmv1.GroupVersion.WithKind("SlurmCluster"))}
			}
			require.NoError(t, r.Create(t.Context(), config))
			require.NoError(t, r.reconcileNamespaceConfig(t.Context(), cluster, &values.SlurmCluster{}))
			require.NoError(t, r.Get(t.Context(), types.NamespacedName{Name: config.Name, Namespace: config.Namespace}, &slurmv1alpha1.JailedConfig{}))
		})
	}
}

// A missing referenced ConfigMap or key is a warning, not a reason to stop reconciling the cluster:
// the copy made before stays and the other components keep being reconciled.
func TestLoadCustomNamespaceConfigKeepsTheLastCopy(t *testing.T) {
	r := newTestReconciler(t)
	require.NoError(t, slurmv1alpha1.AddToScheme(r.Scheme))
	recorder := record.NewFakeRecorder(10)
	r.Recorder = recorder
	r.JailedConfig = reconciler.NewJailedConfigReconciler(r.Reconciler)
	cluster := &slurmv1.SlurmCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "slurm", UID: "cluster-uid"},
	}
	newValues := func() *values.SlurmCluster {
		return &values.SlurmCluster{
			NamespacedName:  types.NamespacedName{Name: cluster.Name, Namespace: cluster.Namespace},
			NamespaceConfig: values.NamespaceConfig{Enabled: true, ConfigMapName: "custom-namespace"},
		}
	}
	jailedConfigKey := types.NamespacedName{Name: naming.BuildJailedConfigNamespaceName(cluster.Name), Namespace: cluster.Namespace}

	// Nothing was copied yet: a warning, and no JailedConfig refers to a missing key.
	clusterValues := newValues()
	require.NoError(t, r.loadCustomNamespaceConfig(t.Context(), cluster, clusterValues))
	assert.Nil(t, clusterValues.NamespaceConfig.CustomContent)
	event := <-recorder.Events
	assert.Contains(t, event, "Warning "+namespaceConfigMissingReason)
	assert.Contains(t, event, `ConfigMap "custom-namespace" of namespaceConfig.configMapRef is not found`)
	assert.Contains(t, event, "namespace.yaml is not placed until it appears")
	require.NoError(t, r.reconcileNamespaceConfig(t.Context(), cluster, clusterValues))
	assert.True(t, apierrors.IsNotFound(r.Get(t.Context(), jailedConfigKey, &slurmv1alpha1.JailedConfig{})))

	// A copy made before stays.
	require.NoError(t, r.Create(t.Context(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: naming.BuildConfigMapSlurmConfigsName(cluster.Name), Namespace: cluster.Namespace},
		Data:       map[string]string{"namespace.yaml": "last copy"},
	}))
	clusterValues = newValues()
	require.NoError(t, r.loadCustomNamespaceConfig(t.Context(), cluster, clusterValues))
	require.NotNil(t, clusterValues.NamespaceConfig.CustomContent)
	assert.Equal(t, "last copy", *clusterValues.NamespaceConfig.CustomContent)
	assert.Contains(t, <-recorder.Events, "the last copy of namespace.yaml stays in place")

	// A ConfigMap without the key is reported the same way.
	require.NoError(t, r.Create(t.Context(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "custom-namespace", Namespace: cluster.Namespace},
		Data:       map[string]string{"other.yaml": "x"},
	}))
	require.NoError(t, r.loadCustomNamespaceConfig(t.Context(), cluster, newValues()))
	assert.Contains(t, <-recorder.Events, "has no namespace.yaml key")
}

// A failure to read from the API is not taken for a missing ConfigMap: it is returned and retried.
func TestLoadCustomNamespaceConfigReturnsReadFailures(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				return errors.New("the API server is unavailable")
			},
		}).
		Build()
	recorder := record.NewFakeRecorder(10)
	r := SlurmClusterReconciler{Reconciler: reconciler.NewReconciler(fakeClient, scheme, recorder)}
	cluster := &slurmv1.SlurmCluster{ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "slurm"}}
	clusterValues := &values.SlurmCluster{
		NamespaceConfig: values.NamespaceConfig{Enabled: true, ConfigMapName: "custom-namespace"},
	}

	require.ErrorContains(t, r.loadCustomNamespaceConfig(t.Context(), cluster, clusterValues), "the API server is unavailable")
	assert.Empty(t, recorder.Events)
}
