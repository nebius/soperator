package soperatorchecks

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/slurmapi"
)

func TestMaintenanceConditionTypesConfiguration(t *testing.T) {
	scheme := runtime.NewScheme()
	client := fake.NewClientBuilder().WithScheme(scheme).Build()
	recorder := record.NewFakeRecorder(10)
	slurmAPIClients := slurmapi.NewClientSet(context.Background())

	tests := []struct {
		name     string
		input    MaintenanceConditionTypes
		expected MaintenanceConditionTypes
	}{
		{
			name: "defaults when none provided",
			expected: MaintenanceConditionTypes{
				"NebiusComputeMaintenanceScheduled",
				"NebiusMaintenanceScheduled",
			},
		},
		{
			name:     "custom types are preserved",
			input:    MaintenanceConditionTypes{"CustomMaintenanceScheduled"},
			expected: MaintenanceConditionTypes{"CustomMaintenanceScheduled"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k8sController := NewK8SNodesController(client, scheme, recorder, 15*time.Minute, true, tt.input, "")
			assert.Equal(t, tt.expected, k8sController.MaintenanceConditionTypes)

			slurmController := NewSlurmNodesController(client, scheme, recorder, slurmAPIClients, 30*time.Second, true, client, tt.input)
			assert.Equal(t, tt.expected, slurmController.MaintenanceConditionTypes)
		})
	}
}

func TestParseMaintenanceConditionTypes(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		expected MaintenanceConditionTypes
		wantErr  bool
	}{
		{
			name:     "single type",
			raw:      "NebiusMaintenanceScheduled",
			expected: MaintenanceConditionTypes{consts.DeprecatedMaintenanceConditionType},
		},
		{
			name: "list with spaces and empty items",
			raw:  " NebiusComputeMaintenanceScheduled, ,NebiusMaintenanceScheduled,",
			expected: MaintenanceConditionTypes{
				consts.ComputeMaintenanceConditionType,
				consts.DeprecatedMaintenanceConditionType,
			},
		},
		{
			name:     "default flag value round-trips",
			raw:      DefaultMaintenanceConditionTypes().String(),
			expected: DefaultMaintenanceConditionTypes(),
		},
		{
			name:     "empty value selects defaults",
			raw:      " ",
			expected: DefaultMaintenanceConditionTypes(),
		},
		{
			name:    "only separators",
			raw:     " , ",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conditionTypes, err := ParseMaintenanceConditionTypes(tt.raw)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, conditionTypes)
		})
	}
}

func TestMaintenanceConditionTypesScheduledBy(t *testing.T) {
	conditionTypes := DefaultMaintenanceConditionTypes()
	node := func(conditions ...corev1.NodeCondition) *corev1.Node {
		return &corev1.Node{Status: corev1.NodeStatus{Conditions: conditions}}
	}

	conditionType, scheduled := conditionTypes.scheduledBy(node(
		corev1.NodeCondition{Type: consts.DeprecatedMaintenanceConditionType, Status: corev1.ConditionTrue},
		corev1.NodeCondition{Type: consts.ComputeMaintenanceConditionType, Status: corev1.ConditionTrue},
	))
	assert.True(t, scheduled)
	assert.Equal(t, consts.ComputeMaintenanceConditionType, conditionType, "the compute maintenance condition takes precedence")

	conditionType, scheduled = conditionTypes.scheduledBy(node(
		corev1.NodeCondition{Type: consts.ComputeMaintenanceConditionType, Status: corev1.ConditionUnknown},
		corev1.NodeCondition{Type: consts.DeprecatedMaintenanceConditionType, Status: corev1.ConditionTrue},
	))
	assert.True(t, scheduled)
	assert.Equal(t, consts.DeprecatedMaintenanceConditionType, conditionType)

	_, scheduled = conditionTypes.scheduledBy(node(
		corev1.NodeCondition{Type: consts.ComputeMaintenanceConditionType, Status: corev1.ConditionUnknown},
	))
	assert.False(t, scheduled)
}

func TestK8SNodesControllerWatchesMaintenanceConditions(t *testing.T) {
	controller := &K8SNodesController{MaintenanceConditionTypes: DefaultMaintenanceConditionTypes()}

	assert.True(t, controller.watchesCondition(consts.ComputeMaintenanceConditionType))
	assert.True(t, controller.watchesCondition(consts.DeprecatedMaintenanceConditionType))
	assert.True(t, controller.watchesCondition(consts.SlurmNodeDrain))
	assert.False(t, controller.watchesCondition("MaintenanceScheduled"))
}
