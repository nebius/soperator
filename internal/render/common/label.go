package common

import (
	"maps"

	"nebius.ai/slurm-operator/internal/consts"
)

// RenderLabels prepends to the provided labels, the default set of labels used for all resources.
// These labels are recommended by k8s https://kubernetes.io/docs/concepts/overview/working-with-objects/common-labels/
func RenderLabels(componentType consts.ComponentType, clusterName string) map[string]string {
	return map[string]string{
		consts.LabelNameKey:      consts.LabelNameValue,
		consts.LabelInstanceKey:  clusterName,
		consts.LabelComponentKey: componentType.String(),
		consts.LabelPartOfKey:    consts.LabelPartOfValue,
		consts.LabelManagedByKey: consts.LabelManagedByValue,
	}
}

// RenderMatchLabels prepends to the provided labels, the default set of match-labels used for all resources.
func RenderMatchLabels(componentType consts.ComponentType, clusterName string) map[string]string {
	return map[string]string{
		consts.LabelNameKey:      consts.LabelNameValue,
		consts.LabelInstanceKey:  clusterName,
		consts.LabelComponentKey: componentType.String(),
	}
}

// WithExtra returns a copy of base extended with the keys of extra that base doesn't have.
// base is expected to already contain every key that the operator relies on (e.g. the ones that build
// the resource's selector or that other controllers use to find the pod), so user-supplied extras can't
// override them and wedge an immutable selector on update.
func WithExtra(base, extra map[string]string) map[string]string {
	res := maps.Clone(base)
	if len(extra) == 0 {
		return res
	}
	if res == nil {
		res = make(map[string]string, len(extra))
	}
	for k, v := range extra {
		if _, exists := res[k]; !exists {
			res[k] = v
		}
	}
	return res
}
