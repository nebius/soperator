package sharedsteps

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

func packageInventoryOutput(installed ...string) string {
	var rows []string
	for _, name := range installed {
		rows = append(rows, name+"\tinstalled")
	}
	return strings.Join(rows, "\n") + "\n"
}

func TestParsePackageInventory(t *testing.T) {
	packages, err := parsePackageInventory(strings.Join([]string{
		"gawk\tinstalled",
		"libc6:amd64\thalf-configured",
		"mawk\ttriggers-pending",
		"removed-with-config\tconfig-files",
		"never-installed\tnot-installed",
		"",
	}, "\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"gawk": true, "libc6:amd64": true, "mawk": true}, packages)

	packages, err = parsePackageInventory("\n")
	require.NoError(t, err)
	assert.Empty(t, packages)

	_, err = parsePackageInventory("gawk installed")
	assert.ErrorContains(t, err, `parse package inventory row "gawk installed"`)
	_, err = parsePackageInventory("Not A Package\tinstalled")
	assert.ErrorContains(t, err, "parse package inventory row")
	_, err = parsePackageInventory("gawk\tbroken")
	assert.ErrorContains(t, err, `parse package gawk status "broken"`)
}

func TestJailPackagesInstallUpdatesIndexesFirst(t *testing.T) {
	runtime := newRecordingRuntime(t, nil)
	packages := jailPackages{scope: runtime.Jail(), logger: runtime, node: "the login node"}

	require.NoError(t, packages.install(t.Context(), "git-lfs", "gawk"))

	assert.Equal(t, []string{
		"jail: DEBIAN_FRONTEND=noninteractive apt-get update",
		"jail: DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends 'git-lfs' 'gawk'",
	}, runtime.log)
}

func TestJailPackagesInstallFailureCollectsDiagnostics(t *testing.T) {
	for _, test := range []struct {
		failing string
		want    string
	}{
		{failing: "apt-get update", want: "update APT indexes on the login node: no route"},
		{failing: "apt-get install", want: "install package git-lfs gawk on the login node: no route"},
	} {
		t.Run(test.failing, func(t *testing.T) {
			runtime := newRecordingRuntime(t, func(command string) (string, error) {
				if strings.Contains(command, test.failing) {
					return "", errors.New("no route")
				}
				return "", nil
			})
			packages := jailPackages{scope: runtime.Jail(), logger: runtime, node: "the login node"}

			err := packages.install(t.Context(), "git-lfs", "gawk")

			require.EqualError(t, err, test.want)
			assert.Equal(t, "jail: apt-cache policy 'git-lfs' 'gawk' || true", runtime.log[len(runtime.log)-1])
			assert.Len(t, commandsContaining(runtime.log, "dpkg --audit"), 1)
		})
	}
}

func TestJailPackagesRemoveAddedSince(t *testing.T) {
	baseline := map[string]bool{"mawk": true, "git": true}

	t.Run("removes only added packages in a stable order", func(t *testing.T) {
		runtime := newRecordingRuntime(t, func(command string) (string, error) {
			if command == packageInventoryCommand {
				return packageInventoryOutput("mawk", "python3.12-venv", "git", "gawk", "git-lfs"), nil
			}
			return "", nil
		})
		packages := jailPackages{scope: runtime.Jail(), logger: runtime, node: "the login node"}

		require.NoError(t, packages.removeAddedSince(t.Context(), baseline))

		assert.Equal(t, []string{
			"jail: " + packageInventoryCommand,
			"jail: DEBIAN_FRONTEND=noninteractive apt-get remove -y --no-auto-remove 'gawk' 'git-lfs' 'python3.12-venv'",
		}, runtime.log)
	})

	t.Run("runs no removal without added packages", func(t *testing.T) {
		runtime := newRecordingRuntime(t, func(string) (string, error) {
			// A package missing since the baseline is not this helper's to restore.
			return packageInventoryOutput("mawk"), nil
		})
		packages := jailPackages{scope: runtime.Jail(), logger: runtime, node: "the login node"}

		require.NoError(t, packages.removeAddedSince(t.Context(), baseline))

		assert.Equal(t, []string{"jail: " + packageInventoryCommand}, runtime.log)
	})

	t.Run("reports a failed removal", func(t *testing.T) {
		runtime := newRecordingRuntime(t, func(command string) (string, error) {
			switch {
			case command == packageInventoryCommand:
				return packageInventoryOutput("mawk", "git", "gawk"), nil
			case strings.Contains(command, "apt-get remove"):
				return "", errors.New("dpkg lock is held")
			}
			return "", nil
		})
		packages := jailPackages{scope: runtime.Jail(), logger: runtime, node: "the login node"}

		err := packages.removeAddedSince(t.Context(), baseline)

		require.EqualError(t, err, "remove packages [gawk] on the login node: dpkg lock is held")
	})

	t.Run("does not remove anything from an unreadable inventory", func(t *testing.T) {
		runtime := newRecordingRuntime(t, func(string) (string, error) {
			return "gawk\tinstalled\ngarbage", nil
		})
		packages := jailPackages{scope: runtime.Jail(), logger: runtime, node: "the login node"}

		err := packages.removeAddedSince(t.Context(), baseline)

		require.ErrorContains(t, err, "parse package inventory row")
		assert.Empty(t, commandsContaining(runtime.log, "apt-get"))
	})
}

func TestPackageInstallationRemovesOnlyWhatTheInstallationAdded(t *testing.T) {
	installed := []string{"mawk"}
	runtime := newRecordingRuntimeWithWorker(t, nil, nil, func(command string) (string, error) {
		switch {
		case command == packageInventoryCommand:
			return packageInventoryOutput(installed...), nil
		case strings.Contains(command, "apt-get install"):
			installed = []string{"mawk", "cowsay", "libtext-charwidth-perl"}
		case strings.Contains(command, "apt-get remove"):
			installed = []string{"mawk"}
		}
		return "", nil
	})
	steps := NewPackageInstallation(runtime, nil)
	steps.packageWorker = framework.WorkerInfo{Name: "worker-0"}

	require.NoError(t, steps.installPackage(t.Context(), "cowsay"))
	require.NoError(t, steps.uninstallPackage(t.Context(), "cowsay"))

	assert.Equal(t, []string{
		"worker-0: " + packageInventoryCommand,
		"worker-0: DEBIAN_FRONTEND=noninteractive apt-get update",
		"worker-0: DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends 'cowsay'",
		"worker-0: " + packageInventoryCommand,
		"worker-0: DEBIAN_FRONTEND=noninteractive apt-get remove -y --no-auto-remove 'cowsay' 'libtext-charwidth-perl'",
		"worker-0: " + packageInventoryCommand,
	}, runtime.log)
	assert.Empty(t, steps.installedPackage)

	steps.CleanupAndReset(t.Context())
	assert.Len(t, runtime.log, 6, "a completed uninstallation leaves nothing to clean up")
}
