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

	data, err := os.ReadFile(filepath.Join(chartsDir, "slurm-cluster", "values.yaml"))
	require.NoError(t, err)
	var values struct {
		Images map[string]any `json:"images"`
	}
	require.NoError(t, yaml.Unmarshal(data, &values))

	for _, image := range []string{"slurmctld", "slurmdbd", "slurmrestd", "slurmd", "sshd"} {
		ref, ok := values.Images[image].(string)
		require.Truef(t, ok, "images.%s is not a string", image)
		tag := ref[strings.LastIndex(ref, ":")+1:]
		require.Equalf(t, expectedTag, tag, "images.%s %q is not built for Slurm %s", image, ref, slurmVersion)
	}
}
