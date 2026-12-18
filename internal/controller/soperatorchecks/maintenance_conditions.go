package soperatorchecks

import (
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"nebius.ai/slurm-operator/internal/consts"
)

// MaintenanceConditionTypes lists the node condition types through which the platform reports scheduled
// maintenance. Maintenance is scheduled while any of them is True.
type MaintenanceConditionTypes []corev1.NodeConditionType

func DefaultMaintenanceConditionTypes() MaintenanceConditionTypes {
	return MaintenanceConditionTypes{
		consts.ComputeMaintenanceConditionType,
		consts.DeprecatedMaintenanceConditionType,
	}
}

// ParseMaintenanceConditionTypes parses a comma-separated list of node condition types.
// An empty value selects the defaults, as it did when the flag took a single type.
func ParseMaintenanceConditionTypes(raw string) (MaintenanceConditionTypes, error) {
	if strings.TrimSpace(raw) == "" {
		return DefaultMaintenanceConditionTypes(), nil
	}

	var conditionTypes MaintenanceConditionTypes
	for item := range strings.SplitSeq(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		conditionTypes = append(conditionTypes, corev1.NodeConditionType(item))
	}
	if len(conditionTypes) == 0 {
		return nil, fmt.Errorf("parse maintenance condition types %q: no condition type given", raw)
	}
	return conditionTypes, nil
}

func (t MaintenanceConditionTypes) String() string {
	items := make([]string, 0, len(t))
	for _, conditionType := range t {
		items = append(items, string(conditionType))
	}
	return strings.Join(items, ",")
}

func (t MaintenanceConditionTypes) Contains(conditionType corev1.NodeConditionType) bool {
	return slices.Contains(t, conditionType)
}

// scheduledBy returns the first listed condition type that reports maintenance on the node.
// Only True counts: the platform resets the compute maintenance condition to Unknown after repairing the node.
func (t MaintenanceConditionTypes) scheduledBy(node *corev1.Node) (conditionType corev1.NodeConditionType, scheduled bool) {
	for _, candidate := range t {
		for _, condition := range node.Status.Conditions {
			if condition.Type == candidate && condition.Status == corev1.ConditionTrue {
				return candidate, true
			}
		}
	}
	return "", false
}

func maintenanceConditionTypesOrDefault(conditionTypes MaintenanceConditionTypes) MaintenanceConditionTypes {
	if len(conditionTypes) == 0 {
		return DefaultMaintenanceConditionTypes()
	}
	return conditionTypes
}
