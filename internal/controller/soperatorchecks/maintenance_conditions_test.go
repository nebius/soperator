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

	computeCondition := corev1.NodeCondition{
		Type:    consts.ComputeMaintenanceConditionType,
		Status:  corev1.ConditionTrue,
		Reason:  "event-id",
		Message: `{"nvlInstanceGroupID":"group"}`,
	}
	condition, scheduled := conditionTypes.scheduledBy(node(
		corev1.NodeCondition{Type: consts.DeprecatedMaintenanceConditionType, Status: corev1.ConditionTrue},
		computeCondition,
	))
	assert.True(t, scheduled)
	assert.Equal(t, computeCondition, condition, "the compute maintenance condition takes precedence")

	condition, scheduled = conditionTypes.scheduledBy(node(
		corev1.NodeCondition{Type: consts.ComputeMaintenanceConditionType, Status: corev1.ConditionUnknown},
		corev1.NodeCondition{Type: consts.DeprecatedMaintenanceConditionType, Status: corev1.ConditionTrue},
	))
	assert.True(t, scheduled)
	assert.Equal(t, consts.DeprecatedMaintenanceConditionType, condition.Type)

	_, scheduled = conditionTypes.scheduledBy(node(
		corev1.NodeCondition{Type: consts.ComputeMaintenanceConditionType, Status: corev1.ConditionUnknown},
	))
	assert.False(t, scheduled)
}

func TestMaintenanceKind(t *testing.T) {
	tests := []struct {
		name       string
		condition  corev1.NodeCondition
		wantKind   string
		wantErr    bool
		wantReason string
	}{
		{
			name: "compute maintenance of an instance",
			condition: corev1.NodeCondition{
				Type:    consts.ComputeMaintenanceConditionType,
				Message: `{"reason":"PLANNED_UPDATE","deadline":"2026-11-12T14:00:00Z"}`,
			},
			wantKind:   consts.SlurmNodeMaintenanceKindInstance,
			wantReason: "[compute_maintenance] node replacement process: instance maintenance",
		},
		{
			name: "compute maintenance of an NVL instance group",
			condition: corev1.NodeCondition{
				Type:    consts.ComputeMaintenanceConditionType,
				Message: `{"reason":"SLA_BREACH","unplanned":true,"nvlInstanceGroupID":"computenvlinstancegroup-e00abc"}`,
			},
			wantKind:   consts.SlurmNodeMaintenanceKindNVLGroup,
			wantReason: "[compute_maintenance] node replacement process: nvlgroup maintenance",
		},
		{
			name: "compute maintenance with empty JSON message",
			condition: corev1.NodeCondition{
				Type:    consts.ComputeMaintenanceConditionType,
				Message: `{}`,
			},
			wantKind:   consts.SlurmNodeMaintenanceKindInstance,
			wantReason: "[compute_maintenance] node replacement process: instance maintenance",
		},
		{
			name: "unknown JSON fields are ignored",
			condition: corev1.NodeCondition{
				Type:    consts.ComputeMaintenanceConditionType,
				Message: `{"futureField":"value","nvlInstanceGroupID":"group"}`,
			},
			wantKind:   consts.SlurmNodeMaintenanceKindNVLGroup,
			wantReason: "[compute_maintenance] node replacement process: nvlgroup maintenance",
		},
		{
			name: "malformed JSON message",
			condition: corev1.NodeCondition{
				Type:    consts.ComputeMaintenanceConditionType,
				Message: `Node scheduled for planned maintenance`,
			},
			wantErr:    true,
			wantReason: "[compute_maintenance] node replacement process",
		},
		{
			name:       "empty message",
			condition:  corev1.NodeCondition{Type: consts.ComputeMaintenanceConditionType},
			wantErr:    true,
			wantReason: "[compute_maintenance] node replacement process",
		},
		{
			name: "legacy maintenance condition",
			condition: corev1.NodeCondition{
				Type:    consts.DeprecatedMaintenanceConditionType,
				Message: "Node scheduled for planned maintenance, maintenance reason is PLANNED_UPDATE",
			},
			wantKind:   consts.SlurmNodeMaintenanceKindInstance,
			wantReason: "[compute_maintenance] node replacement process: instance maintenance",
		},
		{
			name:       "custom maintenance condition",
			condition:  corev1.NodeCondition{Type: "CustomMaintenanceScheduled", Message: `{"nvlInstanceGroupID":"group"}`},
			wantReason: "[compute_maintenance] node replacement process",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.condition.Status = corev1.ConditionTrue
			kind, err := maintenanceKind(tt.condition)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantKind, kind)
			assert.Equal(t, tt.wantReason, maintenanceDrainReason(kind))
		})
	}
}

func TestK8SNodesControllerWatchesMaintenanceConditions(t *testing.T) {
	controller := &K8SNodesController{MaintenanceConditionTypes: DefaultMaintenanceConditionTypes()}

	assert.True(t, controller.watchesCondition(consts.ComputeMaintenanceConditionType))
	assert.True(t, controller.watchesCondition(consts.DeprecatedMaintenanceConditionType))
	assert.True(t, controller.watchesCondition(consts.SlurmNodeDrain))
	assert.False(t, controller.watchesCondition("MaintenanceScheduled"))
}
