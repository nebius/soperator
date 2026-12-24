package sharedsteps

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkloadImagesByUbuntuVersion(t *testing.T) {
	for _, tt := range []struct {
		name            string
		version         string
		neubuntuTag     string
		trainingDiagTag string
	}{
		{"omitted", "", "noble-20261217100820", "13.4.3-ubuntu24.04-20261217145711"},
		{"Noble", "24.04", "noble-20261217100820", "13.4.3-ubuntu24.04-20261217145711"},
		{"Resolute", "26.04", "resolute-20261204091019", "13.5.0-ubuntu26.04-20261202110354"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, err := WithWorkloadImages(t.Context(), tt.version)
			require.NoError(t, err)
			require.Equal(t, workloadImages{
				docker:       "cr.nebius.cloud/ml-containers/neubuntu:" + tt.neubuntuTag,
				enroot:       "docker://cr.nebius.cloud#ml-containers/neubuntu:" + tt.neubuntuTag,
				memoryEnroot: "docker://cr.nebius.cloud#ml-containers/neubuntu:" + tt.neubuntuTag,
				gpuEnroot:    "docker://cr.nebius.cloud#ml-containers/training_diag:" + tt.trainingDiagTag,
			}, imagesForRun(ctx))
		})
	}
}
