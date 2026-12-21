package reconciler

import (
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestConfigMapReconciler_patch(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	tests := []struct {
		name              string
		existingConfigMap *corev1.ConfigMap
		desiredConfigMap  *corev1.ConfigMap
	}{
		{
			name: "Patch with identical data - should not update",
			existingConfigMap: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-configmap",
					Namespace: "test-namespace",
				},
				Data: map[string]string{
					"key1": "value1",
					"key2": "value2",
					"key3": "value3",
				},
			},
			desiredConfigMap: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-configmap",
					Namespace: "test-namespace",
				},
				Data: map[string]string{
					"key1": "value1",
					"key2": "value2",
					"key3": "value3",
				},
			},
		},
		{
			name: "Patch with different data - should update",
			existingConfigMap: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-configmap",
					Namespace: "test-namespace",
				},
				Data: map[string]string{
					"key1": "value1",
					"key2": "value2",
				},
			},
			desiredConfigMap: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-configmap",
					Namespace: "test-namespace",
				},
				Data: map[string]string{
					"key1": "value1",
					"key2": "value2-modified",
				},
			},
		},
		{
			name: "Patch with new keys - should update",
			existingConfigMap: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-configmap",
					Namespace: "test-namespace",
				},
				Data: map[string]string{
					"key1": "value1",
				},
			},
			desiredConfigMap: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-configmap",
					Namespace: "test-namespace",
				},
				Data: map[string]string{
					"key1": "value1",
					"key2": "value2",
				},
			},
		},
		{
			name: "Patch with labels update",
			existingConfigMap: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-configmap",
					Namespace: "test-namespace",
					Labels: map[string]string{
						"existing": "label",
					},
				},
				Data: map[string]string{
					"key1": "value1",
				},
			},
			desiredConfigMap: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-configmap",
					Namespace: "test-namespace",
					Labels: map[string]string{
						"new": "label",
					},
				},
				Data: map[string]string{
					"key1": "value1",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
			r := &ConfigMapReconciler{
				Reconciler: &Reconciler{
					Client: fakeClient,
					Scheme: scheme,
				},
			}

			patch, err := r.patch(tt.existingConfigMap, tt.desiredConfigMap)

			assert.NoError(t, err)
			assert.NotNil(t, patch)

			assert.Equal(t, tt.desiredConfigMap.Data, tt.existingConfigMap.Data,
				"Final data should match desired data")

			for k, v := range tt.desiredConfigMap.Labels {
				assert.Equal(t, v, tt.existingConfigMap.Labels[k],
					"Label %s should be updated correctly", k)
			}
		})
	}
}

// Annotations are applied in the same patch as the data, so a reconfigure key is never stored
// without the content it was computed for. Annotations set by others are kept.
func TestConfigMapReconciler_patch_Annotations(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	existing := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-configmap", Namespace: "test-namespace",
			Annotations: map[string]string{"owned-by-someone-else": "kept", "key": "old"},
		},
		Data: map[string]string{"file": "old"},
	}
	desired := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-configmap", Namespace: "test-namespace",
			Annotations: map[string]string{"key": "new"},
		},
		Data: map[string]string{"file": "new"},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()
	r := &ConfigMapReconciler{Reconciler: &Reconciler{Client: fakeClient, Scheme: scheme}}

	patch, err := r.patch(existing, desired)
	assert.NoError(t, err)
	assert.NoError(t, fakeClient.Patch(t.Context(), existing, patch))

	stored := &corev1.ConfigMap{}
	assert.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(existing), stored))
	assert.Equal(t, map[string]string{"file": "new"}, stored.Data)
	assert.Equal(t, map[string]string{"owned-by-someone-else": "kept", "key": "new"}, stored.Annotations)
}
