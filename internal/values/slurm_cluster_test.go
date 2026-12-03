package values

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"k8s.io/utils/ptr"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	"nebius.ai/slurm-operator/internal/consts"
)

func TestBuildSlurmClusterFrom_ExtraLabelsAndAnnotations(t *testing.T) {
	cluster := &slurmv1.SlurmCluster{
		Spec: slurmv1.SlurmClusterSpec{
			Maintenance:      ptr.To(consts.ModeNone),
			ExtraLabels:      map[string]string{"gcore.com/project-id": "123"},
			ExtraAnnotations: map[string]string{"gcore.com/note": "abc"},
		},
	}

	// The minimal cluster doesn't pass validation, but the built values are returned anyway.
	res, _ := BuildSlurmClusterFrom(context.Background(), cluster, "")
	if !assert.NotNil(t, res) {
		return
	}

	components := map[string]struct{ labels, annotations map[string]string }{
		"controller":        {res.NodeController.Labels, res.NodeController.Annotations},
		"accounting":        {res.NodeAccounting.Labels, res.NodeAccounting.Annotations},
		"rest":              {res.NodeRest.Labels, res.NodeRest.Annotations},
		"login":             {res.NodeLogin.Labels, res.NodeLogin.Annotations},
		"exporter":          {res.SlurmExporter.Labels, res.SlurmExporter.Annotations},
		"sconfigcontroller": {res.SConfigController.Labels, res.SConfigController.Annotations},
		"populateJail":      {res.PopulateJail.Labels, res.PopulateJail.Annotations},
	}
	for name, c := range components {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, cluster.Spec.ExtraLabels, c.labels)
			assert.Equal(t, cluster.Spec.ExtraAnnotations, c.annotations)
		})
	}
}

func Test_mergeClusterExtra(t *testing.T) {
	t.Run("component-specific wins on conflicting keys", func(t *testing.T) {
		got := mergeClusterExtra(
			map[string]string{"a": "cluster", "b": "cluster"},
			map[string]string{"a": "component"},
		)
		assert.Equal(t, map[string]string{"a": "component", "b": "cluster"}, got)
	})

	t.Run("nil cluster-wide map returns component-specific as-is", func(t *testing.T) {
		componentSpecific := map[string]string{"a": "component"}
		got := mergeClusterExtra(nil, componentSpecific)
		assert.Equal(t, componentSpecific, got)
	})

	t.Run("nil component-specific map returns a clone of cluster-wide", func(t *testing.T) {
		got := mergeClusterExtra(map[string]string{"a": "cluster"}, nil)
		assert.Equal(t, map[string]string{"a": "cluster"}, got)
	})
}
