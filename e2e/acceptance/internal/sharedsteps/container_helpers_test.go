package sharedsteps

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkloadImagesByUbuntuVersion(t *testing.T) {
	for _, tt := range []struct {
		name            string
		platform        PlatformVersions
		neubuntuTag     string
		trainingDiagTag string
	}{
		{"Noble", PlatformVersions{Ubuntu: "24.04", CUDA: "13.4.3"}, "noble-20261217100820", "13.4.3-ubuntu24.04-20261217145711"},
		{"Soperator 6 Resolute", PlatformVersions{Ubuntu: "26.04", CUDA: "13.5.0"}, "resolute-20261204091019", "13.5.0-ubuntu26.04-20261202110354"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, err := WithWorkloadImages(t.Context(), tt.platform)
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

func TestResolvePlatformVersions(t *testing.T) {
	for _, tt := range []struct {
		name            string
		soperator       string
		requestedUbuntu string
		want            PlatformVersions
		wantError       string
	}{
		{name: "Soperator 4 default workload platform", soperator: "4.1.12", want: PlatformVersions{Ubuntu: "24.04", CUDA: "13.4.3"}},
		{name: "Soperator 5 default", soperator: "5.0.2-rabcdef", want: PlatformVersions{Ubuntu: "24.04", CUDA: "13.4.3"}},
		{name: "Soperator 6 default", soperator: "6.0.0", want: PlatformVersions{Ubuntu: "24.04", CUDA: "13.4.3"}},
		{name: "Soperator 6 Resolute", soperator: "6.0.0", requestedUbuntu: "26.04", want: PlatformVersions{Ubuntu: "26.04", CUDA: "13.5.0"}},
		{name: "Soperator 5 rejects Resolute", soperator: "5.0.2", requestedUbuntu: "26.04", wantError: "requires Soperator 6.0.0"},
		{name: "unsupported Ubuntu", soperator: "6.0.0", requestedUbuntu: "22.04", wantError: "unsupported Ubuntu"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolvePlatformVersions(tt.soperator, tt.requestedUbuntu)
			if tt.wantError != "" {
				require.ErrorContains(t, err, tt.wantError)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}
