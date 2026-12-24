// Package chartmetadata checks chart metadata that no template renders, so helm unittest cannot see it.
package chartmetadata

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

const (
	chartsDir              = "../../helm"
	slurmVersionAnnotation = "slurm.nebius.ai/slurm-version"
)

type chartMetadata struct {
	Version     string            `json:"version"`
	Annotations map[string]string `json:"annotations"`
}

func readChartMetadata(t *testing.T, chart string) chartMetadata {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(chartsDir, chart, "Chart.yaml"))
	require.NoError(t, err)
	var metadata chartMetadata
	require.NoError(t, yaml.Unmarshal(data, &metadata))
	require.NotEmptyf(t, metadata.Annotations[slurmVersionAnnotation], "%s chart has no %s annotation", chart, slurmVersionAnnotation)
	return metadata
}

func TestSlurmVersionAnnotationMatchesImages(t *testing.T) {
	cluster := readChartMetadata(t, "slurm-cluster")
	slurmVersion := cluster.Annotations[slurmVersionAnnotation]
	require.Equal(t, slurmVersion, readChartMetadata(t, "soperator-fluxcd").Annotations[slurmVersionAnnotation])

	// An unstable chart version is <version>-r<sha>, and its image tag is <version>-slurm<slurm version>-r<sha>.
	// Building the tag from the chart version catches an annotation that took the unstable suffix.
	version, unstableSuffix, unstable := strings.Cut(cluster.Version, "-")
	expectedTag := version + "-slurm" + slurmVersion
	if unstable {
		expectedTag += "-" + unstableSuffix
	}

	for _, chart := range []string{"slurm-cluster", "nodesets", "soperator-activechecks"} {
		data, err := os.ReadFile(filepath.Join(chartsDir, chart, "image-release.yaml"))
		require.NoError(t, err)
		var release struct {
			DefaultUbuntu string            `json:"defaultUbuntu"`
			CudaByUbuntu  map[string]string `json:"cudaByUbuntu"`
			Variants      []struct {
				Ubuntu string `json:"ubuntu"`
				Cuda   string `json:"cuda"`
				Tag    string `json:"tag"`
			} `json:"variants"`
		}
		require.NoError(t, yaml.Unmarshal(data, &release))

		defaultCuda := release.CudaByUbuntu[release.DefaultUbuntu]
		require.NotEmptyf(t, defaultCuda, "%s has no default CUDA for Ubuntu %s", chart, release.DefaultUbuntu)
		var defaultVariantTags []string
		for _, variant := range release.Variants {
			if variant.Ubuntu == release.DefaultUbuntu && variant.Cuda == defaultCuda {
				defaultVariantTags = append(defaultVariantTags, variant.Tag)
			}
		}
		require.Lenf(t, defaultVariantTags, 1, "%s must have exactly one default image variant", chart)
		require.Equalf(t, expectedTag, defaultVariantTags[0], "%s default image tag must match the Slurm version annotation", chart)
	}
}
