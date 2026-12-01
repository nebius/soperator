package e2e

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInitRejectsInvalidVersionBeforeTerraform(t *testing.T) {
	installation := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(installation, "terraform.tfvars"), nil, 0o600))
	t.Setenv("PATH", t.TempDir())

	tf, varFilePath, cleanup, err := Init(t.Context(), Config{
		PathToInstallation: installation,
		SoperatorVersion:   "invalid",
	})
	require.ErrorContains(t, err, `setup terraform: override terraform variables: parse SOPERATOR_VERSION "invalid":`)
	assert.Nil(t, tf)
	assert.Empty(t, varFilePath)
	assert.Nil(t, cleanup)
	assert.NoFileExists(t, filepath.Join(installation, "e2e-override.tfvars.json"))
}
