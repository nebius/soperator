package nodesetcontroller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/controller/reconciler"
)

func TestReportIgnoredJailSubMountsRecordsEventsOnlyOnChange(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, slurmv1alpha1.AddToScheme(scheme))

	nodeSet := &slurmv1alpha1.NodeSet{
		ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "soperator"},
	}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(nodeSet).
		WithStatusSubresource(&slurmv1alpha1.NodeSet{}).
		Build()
	recorder := record.NewFakeRecorder(10)
	r := &NodeSetReconciler{Reconciler: reconciler.NewReconciler(fakeClient, scheme, recorder)}

	memory := slurmv1alpha1.NodeVolumeMount{Name: "memory", MountPath: "/mnt/memory"}
	memorySlash := slurmv1alpha1.NodeVolumeMount{Name: "memory-slash", MountPath: "/mnt/memory/"}

	assertCondition := func(status metav1.ConditionStatus) {
		t.Helper()
		var stored slurmv1alpha1.NodeSet
		require.NoError(t, fakeClient.Get(ctx, client.ObjectKeyFromObject(nodeSet), &stored))
		condition := meta.FindStatusCondition(stored.Status.Conditions, slurmv1alpha1.ConditionNodeSetMountsIgnored)
		require.NotNil(t, condition)
		assert.Equal(t, status, condition.Status)
	}
	drainEvents := func() []string {
		var events []string
		for {
			select {
			case event := <-recorder.Events:
				events = append(events, event)
			default:
				return events
			}
		}
	}

	require.NoError(t, r.reportIgnoredJailSubMounts(ctx, nodeSet, []slurmv1alpha1.NodeVolumeMount{memory}))
	require.NoError(t, r.reportIgnoredJailSubMounts(ctx, nodeSet, []slurmv1alpha1.NodeVolumeMount{memory}))
	assertCondition(metav1.ConditionTrue)
	assert.Equal(t, []string{
		`Warning MountIgnored Ignored jail sub-mount "memory" at /mnt/memory: ` +
			"Soperator already mounts a memory-backed volume there",
	}, drainEvents())

	require.NoError(t, r.reportIgnoredJailSubMounts(ctx, nodeSet, []slurmv1alpha1.NodeVolumeMount{memory, memorySlash}))
	assert.Len(t, drainEvents(), 2, "a changed set of ignored mounts is reported again")

	require.NoError(t, r.reportIgnoredJailSubMounts(ctx, nodeSet, nil))
	require.NoError(t, r.reportIgnoredJailSubMounts(ctx, nodeSet, nil))
	assertCondition(metav1.ConditionFalse)
	assert.Empty(t, drainEvents())
}
