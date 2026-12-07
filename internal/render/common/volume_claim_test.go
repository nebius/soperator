package common_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"

	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/render/common"
	"nebius.ai/slurm-operator/internal/values"
)

func TestRenderVolumeClaimTemplates_ExtraLabelsAndAnnotations(t *testing.T) {
	specs := []values.PVCTemplateSpec{
		{Name: "spool", Spec: &corev1.PersistentVolumeClaimSpec{}},
		{Name: "skipped"},
	}
	extraLabels := map[string]string{"team": "a", consts.LabelComponentKey: "hijacked"}
	extraAnnotations := map[string]string{"note": "abc"}

	got := common.RenderVolumeClaimTemplates(
		consts.ComponentTypeWorker, "test-ns", "test-cluster", specs, extraLabels, extraAnnotations,
	)

	if assert.Len(t, got, 1) {
		assert.Equal(t, "a", got[0].Labels["team"])
		assert.Equal(t, consts.ComponentTypeWorker.String(), got[0].Labels[consts.LabelComponentKey])
		assert.Equal(t, "abc", got[0].Annotations["note"])
	}

	extraAnnotations["note"] = "changed"
	assert.Equal(t, "abc", got[0].Annotations["note"], "rendered annotations must not alias the input map")
}
