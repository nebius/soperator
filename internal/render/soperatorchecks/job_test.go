package soperatorchecks_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/consts"
	"nebius.ai/slurm-operator/internal/render/soperatorchecks"
)

func Test_RenderK8sJob_CarriesCronJobLabelsAndPodMetadata(t *testing.T) {
	check := &slurmv1alpha1.ActiveCheck{
		ObjectMeta: metav1.ObjectMeta{Name: "test-check", Namespace: "test-ns"},
		Spec: slurmv1alpha1.ActiveCheckSpec{
			Name:                "test-check",
			SlurmClusterRefName: "test-cluster",
			CheckType:           "k8sJob",
		},
	}
	cronJob, err := soperatorchecks.RenderK8sCronJob(
		check, nil,
		map[string]string{"gcore.com/project-id": "123"},
		map[string]string{"gcore.com/note": "abc"},
	)
	require.NoError(t, err)

	job := soperatorchecks.RenderK8sJob(check, &cronJob)

	assert.Equal(t, "123", job.Labels["gcore.com/project-id"])
	assert.Equal(t, consts.ComponentTypeSoperatorChecks.String(), job.Labels[consts.LabelComponentKey])
	assert.Equal(t, "123", job.Spec.Template.Labels["gcore.com/project-id"])
	assert.Equal(t, "abc", job.Spec.Template.Annotations["gcore.com/note"])
}
