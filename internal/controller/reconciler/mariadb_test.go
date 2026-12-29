package reconciler

import (
	"testing"

	mariadbv1alpha1 "github.com/mariadb-operator/mariadb-operator/v26/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
)

func TestMariaDbReconciler_patch(t *testing.T) {
	existing := &mariadbv1alpha1.MariaDB{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-acct-db",
			Namespace: "test-namespace",
		},
		Spec: mariadbv1alpha1.MariaDBSpec{
			Image: "mariadb:old",
			MyCnf: new("[mariadb]\ninnodb_buffer_pool_size=32768M"),
			UpdateStrategy: mariadbv1alpha1.UpdateStrategy{
				Type:                mariadbv1alpha1.ReplicasFirstPrimaryLastUpdateType,
				AutoUpdateDataPlane: new(false),
			},
		},
	}
	desired := &mariadbv1alpha1.MariaDB{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-acct-db",
			Namespace: "test-namespace",
		},
		Spec: mariadbv1alpha1.MariaDBSpec{
			Image: "mariadb:new",
			MyCnf: new("[mariadb]\ninnodb_buffer_pool_size=2048M"),
			UpdateStrategy: mariadbv1alpha1.UpdateStrategy{
				AutoUpdateDataPlane:       new(true),
				MariaDBAutoUpgradeEnabled: new(true),
			},
		},
	}

	patch, err := (&MariaDbReconciler{}).patch(existing, desired)

	assert.NoError(t, err)
	assert.NotNil(t, patch)
	assert.Equal(t, desired.Spec.Image, existing.Spec.Image)
	assert.Equal(t, desired.Spec.MyCnf, existing.Spec.MyCnf)
	assert.Equal(t, new(true), existing.Spec.UpdateStrategy.AutoUpdateDataPlane)
	assert.Equal(t, new(true), existing.Spec.UpdateStrategy.MariaDBAutoUpgradeEnabled)
	assert.Equal(t, mariadbv1alpha1.ReplicasFirstPrimaryLastUpdateType, existing.Spec.UpdateStrategy.Type,
		"the update type defaulted by the mariadb-operator must survive the patch")
}

func TestMariaDbReconciler_recordImageChange(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, mariadbv1alpha1.AddToScheme(scheme))
	require.NoError(t, slurmv1.AddToScheme(scheme))

	cluster := &slurmv1.SlurmCluster{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "test-namespace"}}
	mariaDb := func(image string) *mariadbv1alpha1.MariaDB {
		return &mariadbv1alpha1.MariaDB{
			ObjectMeta: metav1.ObjectMeta{Name: "test-acct-db", Namespace: "test-namespace"},
			Spec:       mariadbv1alpha1.MariaDBSpec{Image: image},
		}
	}

	tests := []struct {
		name      string
		existing  *mariadbv1alpha1.MariaDB
		wantEvent string
	}{
		{
			name:      "image changes",
			existing:  mariaDb("mariadb:12.1.2"),
			wantEvent: "Normal MariaDBImageChanged MariaDB test-acct-db image changes from mariadb:12.1.2 to mariadb:12.3.4",
		},
		{name: "image is the same", existing: mariaDb("mariadb:12.3.4")},
		{name: "MariaDB does not exist yet"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			builder := fake.NewClientBuilder().WithScheme(scheme)
			if tt.existing != nil {
				builder = builder.WithObjects(tt.existing)
			}
			recorder := record.NewFakeRecorder(1)
			r := NewMariaDbReconciler(NewReconciler(builder.Build(), scheme, recorder))
			before := testutil.ToFloat64(mariaDbImageChanges)

			r.recordImageChange(t.Context(), cluster, mariaDb("mariadb:12.3.4"))

			if tt.wantEvent == "" {
				assert.Empty(t, recorder.Events)
				assert.Equal(t, before, testutil.ToFloat64(mariaDbImageChanges))
				return
			}
			require.Len(t, recorder.Events, 1)
			assert.Equal(t, tt.wantEvent, <-recorder.Events)
			assert.Equal(t, before+1, testutil.ToFloat64(mariaDbImageChanges))
		})
	}
}
