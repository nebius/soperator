package sharedsteps

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cucumber/godog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

var testTrainingBenchmarkPlatform = trainingBenchmarkPlatform{GPUType: "h100", Architecture: "x86_64", GPUsPerNode: 8}

// trainingBenchmarkClusterConfigFixture is the file create_cluster_config of the pinned release
// writes for the Play configuration of the scenario, with the cluster name Slurm reports.
const trainingBenchmarkClusterConfigFixture = `schema_version: 2
llmb_repo: /home/e2e-training-benchmark/llmb/llmb_repo
llmb_install: /home/e2e-training-benchmark/llmb
gpu_type: h100
cluster_name: soperator
install:
  venv_type: venv
  method: local
  node_architecture: x86_64
environment:
  RUN_CONF_IMAGE: nvcr.io/nvidia/nemo:25.09.00
slurm:
  account: root
  gpu:
    partition: hidden
    gres: 8
  cpu:
    partition: hidden
    gres: null
workloads:
  installed:
  - pretrain_nemotron4-15b
  config:
    pretrain_nemotron4-15b:
      venv_path: /home/e2e-training-benchmark/llmb/venvs/venv_0a1b2c3d4e5f
      venv_type: venv
`

// trainingBenchmarkListing is the output of `llmb-run list` of the pinned release for an
// installation that holds the workload.
const trainingBenchmarkListing = `Available workloads:
==================================================

pretrain_nemotron4-15b:
  15b:
    Data types: bf16, fp8
    Scales: 16, 32, 64, 128, 256 (exact matches only)

`

func newTestTrainingBenchmark(runtime framework.Runtime) *TrainingBenchmark {
	steps := NewTrainingBenchmark(runtime, nil)
	platform := testTrainingBenchmarkPlatform
	steps.platform = &platform
	return steps
}

// requireCommandOrder requires a command containing each part, in the given order.
func requireCommandOrder(t *testing.T, log []string, parts ...string) {
	t.Helper()
	next := 0
	for _, part := range parts {
		found := -1
		for i := next; i < len(log); i++ {
			if strings.Contains(log[i], part) {
				found = i
				break
			}
		}
		require.NotEqualf(t, -1, found, "no command containing %q from position %d in:\n%s", part, next, strings.Join(log, "\n"))
		next = found + 1
	}
}

func TestResolveTrainingBenchmarkPlatform(t *testing.T) {
	for _, test := range []struct {
		name         string
		gpuNames     string
		architecture string
		wantGPUType  string
		unsupported  bool
		wantErr      string
	}{
		{name: "H100", gpuNames: strings.Repeat("NVIDIA H100 80GB HBM3\n", 8), architecture: "x86_64\n", wantGPUType: "h100"},
		{name: "H200 runs the H100 recipe", gpuNames: "NVIDIA H200\n", architecture: "x86_64", wantGPUType: "h100"},
		{name: "B200", gpuNames: "NVIDIA B200\n", architecture: "x86_64", wantGPUType: "b200"},
		{name: "B200 on Grace is GB200", gpuNames: "NVIDIA B200\n", architecture: "aarch64", wantGPUType: "gb200"},
		{name: "GB200", gpuNames: "NVIDIA GB200\n", architecture: "aarch64", wantGPUType: "gb200"},
		{name: "B300 on Grace is GB300", gpuNames: "NVIDIA B300\n", architecture: "aarch64", wantGPUType: "gb300"},
		{name: "GB300", gpuNames: "nvidia gb300\n", architecture: "aarch64", wantGPUType: "gb300"},
		{name: "B300 on x86_64 has no recipe", gpuNames: "NVIDIA B300\n", architecture: "x86_64", unsupported: true},
		{name: "H100 on aarch64 has no recipe", gpuNames: "NVIDIA H100\n", architecture: "aarch64", unsupported: true},
		{name: "GB200 on x86_64 has no recipe", gpuNames: "NVIDIA GB200\n", architecture: "x86_64", unsupported: true},
		{name: "L40S", gpuNames: "NVIDIA L40S\n", architecture: "x86_64", unsupported: true},
		{name: "model inside a longer name", gpuNames: "NVIDIA H1000\n", architecture: "x86_64", unsupported: true},
		{name: "unknown architecture", gpuNames: "NVIDIA H100\n", architecture: "riscv64", unsupported: true},
		{name: "mixed models", gpuNames: "NVIDIA H100 80GB HBM3\nNVIDIA L40S\n", architecture: "x86_64", wantErr: "expected one GPU model on the node"},
		{name: "no GPUs", gpuNames: "\n", architecture: "x86_64", wantErr: "expected one GPU model on the node"},
	} {
		t.Run(test.name, func(t *testing.T) {
			platform, err := resolveTrainingBenchmarkPlatform(test.gpuNames, test.architecture, 8)

			switch {
			case test.unsupported:
				require.ErrorIs(t, err, errTrainingBenchmarkUnsupportedPlatform)
			case test.wantErr != "":
				require.ErrorContains(t, err, test.wantErr)
				assert.NotErrorIs(t, err, errTrainingBenchmarkUnsupportedPlatform, "an unreadable platform must fail, not skip")
			default:
				require.NoError(t, err)
				assert.Equal(t, trainingBenchmarkPlatform{
					GPUType: test.wantGPUType, Architecture: strings.TrimSpace(test.architecture), GPUsPerNode: 8,
				}, platform)
			}
		})
	}
}

func TestTrainingBenchmarkResolvePlatformFromWorker(t *testing.T) {
	gpuWorker := func(model string) func(string) (string, error) {
		return func(command string) (string, error) {
			switch command {
			case "nvidia-smi --query-gpu=name --format=csv,noheader":
				return strings.Repeat(model+"\n", 4), nil
			case "uname -m":
				return "x86_64\n", nil
			}
			return "", fmt.Errorf("unexpected command %q", command)
		}
	}
	worker := framework.WorkerInfo{Name: "worker-0", SlurmNode: framework.SlurmNodeInfo{GPUCount: 4}}

	t.Run("supported platform", func(t *testing.T) {
		steps := NewTrainingBenchmark(newRecordingRuntimeWithWorker(t, nil, nil, gpuWorker("NVIDIA B200")), nil)

		require.NoError(t, steps.resolvePlatform(t.Context(), worker))

		require.NotNil(t, steps.platform)
		assert.Equal(t, trainingBenchmarkPlatform{GPUType: "b200", Architecture: "x86_64", GPUsPerNode: 4}, *steps.platform)
	})

	t.Run("unsupported platform skips", func(t *testing.T) {
		steps := NewTrainingBenchmark(newRecordingRuntimeWithWorker(t, nil, nil, gpuWorker("NVIDIA L40S")), nil)

		require.ErrorIs(t, steps.resolvePlatform(t.Context(), worker), godog.ErrSkip)

		assert.Nil(t, steps.platform)
	})

	t.Run("worker without configured GPUs fails", func(t *testing.T) {
		runtime := newRecordingRuntimeWithWorker(t, nil, nil, gpuWorker("NVIDIA B200"))
		steps := NewTrainingBenchmark(runtime, nil)

		err := steps.resolvePlatform(t.Context(), framework.WorkerInfo{Name: "worker-0"})

		require.ErrorContains(t, err, "Slurm reports no GPUs on worker-0")
		assert.NotErrorIs(t, err, godog.ErrSkip)
		assert.Empty(t, runtime.log)
	})
}

func TestRenderTrainingBenchmarkPlayConfig(t *testing.T) {
	rendered, err := renderTrainingBenchmarkPlayConfig(
		trainingBenchmarkPlatform{GPUType: "gb200", Architecture: "aarch64", GPUsPerNode: 4}, "/home/e2e-training-benchmark/llmb")

	require.NoError(t, err)
	// InstallConfig.from_dict of the pinned release reads exactly these keys; a null CPU GRES tells
	// it that the CPU partition has no generic resources.
	assert.Equal(t, `venv_type: venv
install_path: /home/e2e-training-benchmark/llmb
slurm:
    account: root
    gpu_partition: hidden
    cpu_partition: hidden
    gpu_partition_gres: 4
    cpu_partition_gres: null
gpu_type: gb200
node_architecture: aarch64
install_method: local
selected_workloads:
    - pretrain_nemotron4-15b
environment_vars:
    RUN_CONF_IMAGE: nvcr.io/nvidia/nemo:25.09.00
`, rendered)
}

func TestTrainingBenchmarkInstallerOutcome(t *testing.T) {
	for _, test := range []struct {
		name      string
		status    string
		done      bool
		permanent bool
		wantErr   string
	}{
		{name: "running", status: "alive=yes\nhost=login-0\nnode=login-0\n"},
		{name: "succeeded", status: "alive=no\nhost=login-0\nnode=login-0\nexit=0\n", done: true},
		{name: "succeeded between the probes", status: "alive=yes\nhost=login-0\nnode=login-0\nexit=0\n", done: true},
		{name: "succeeded before the login node changed", status: "alive=no\nhost=login-0\nnode=login-1\nexit=0\n", done: true},
		{name: "failed", status: "alive=no\nhost=login-0\nnode=login-0\nexit=1\n", permanent: true, wantErr: "benchmark installer exited with code 1"},
		{name: "killed", status: "alive=no\nhost=login-0\nnode=login-0\n", permanent: true, wantErr: "benchmark installer on login-0 is gone without an exit code"},
		{name: "other login node", status: "alive=no\nhost=login-0\nnode=login-1\n", permanent: true, wantErr: "started on login node login-0, but commands now reach login-1"},
		{name: "state files missing", status: "alive=no\nhost=\nnode=login-0\n", permanent: true, wantErr: "benchmark installer state files are missing"},
		{name: "unreadable exit code", status: "alive=no\nhost=login-0\nnode=login-0\nexit=abc\n", wantErr: `parse benchmark installer exit code "abc"`},
		{name: "no status", status: "Welcome to the login node\n", wantErr: "parse benchmark installer status"},
		{name: "unknown liveness", status: "host=login-0\nnode=login-0\n", wantErr: "parse benchmark installer status"},
	} {
		t.Run(test.name, func(t *testing.T) {
			done, err := trainingBenchmarkInstallerOutcome(test.status)

			assert.Equal(t, test.done, done)
			var permanent *framework.PermanentError
			assert.Equal(t, test.permanent, errors.As(err, &permanent), "an installer that cannot recover must stop the wait, a failed probe must not")
			if test.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, test.wantErr)
		})
	}
}

func TestTrainingBenchmarkWorkloadListed(t *testing.T) {
	assert.True(t, trainingBenchmarkWorkloadListed(trainingBenchmarkListing))
	assert.False(t, trainingBenchmarkWorkloadListed("No installed workloads found.\n"))
	assert.False(t, trainingBenchmarkWorkloadListed(strings.ReplaceAll(trainingBenchmarkListing, "pretrain_nemotron4-15b", "pretrain_nemotron4-340b")))
	assert.False(t, trainingBenchmarkWorkloadListed("Workload 'pretrain_nemotron4-15b' is not installed on this cluster.\n"))
}

func TestTrainingBenchmarkClusterConfigProblems(t *testing.T) {
	const installDir = "/home/e2e-training-benchmark/llmb"
	problems := func(t *testing.T, raw string, platform trainingBenchmarkPlatform) []string {
		t.Helper()
		var config trainingBenchmarkClusterConfig
		require.NoError(t, yaml.Unmarshal([]byte(raw), &config))
		return config.problems(platform, installDir)
	}

	assert.Empty(t, problems(t, trainingBenchmarkClusterConfigFixture, testTrainingBenchmarkPlatform))

	for _, test := range []struct {
		name string
		old  string
		new  string
		want string
	}{
		{"installation path", "llmb_install: /home/e2e-training-benchmark/llmb\n", "llmb_install: /root/llmb\n",
			`llmb_install is "/root/llmb", want "/home/e2e-training-benchmark/llmb"`},
		{"GPU type", "gpu_type: h100", "gpu_type: b200", `gpu_type is "b200", want "h100"`},
		{"environment type", "  venv_type: venv\n  method", "  venv_type: conda\n  method", `install.venv_type is "conda", want "venv"`},
		{"installation method", "method: local", "method: slurm", `install.method is "slurm", want "local"`},
		{"architecture", "node_architecture: x86_64", "node_architecture: aarch64", `install.node_architecture is "aarch64", want "x86_64"`},
		{"image", "nemo:25.09.00", "nemo:25.07.01", `environment.RUN_CONF_IMAGE is "nvcr.io/nvidia/nemo:25.07.01", want "nvcr.io/nvidia/nemo:25.09.00"`},
		{"missing image", "environment:\n  RUN_CONF_IMAGE: nvcr.io/nvidia/nemo:25.09.00\n", "environment: {}\n",
			`environment.RUN_CONF_IMAGE is "", want "nvcr.io/nvidia/nemo:25.09.00"`},
		{"account", "account: root", "account: users", `slurm.account is "users", want "root"`},
		{"GPU partition", "gpu:\n    partition: hidden", "gpu:\n    partition: main", `slurm.gpu.partition is "main", want "hidden"`},
		{"GPU count", "gres: 8", "gres: 4", `slurm.gpu.gres is "4", want "8"`},
		{"missing GPU count", "gres: 8", "gres: null", `slurm.gpu.gres is "null", want "8"`},
		{"CPU partition", "cpu:\n    partition: hidden", "cpu:\n    partition: main", `slurm.cpu.partition is "main", want "hidden"`},
		{"CPU generic resources", "    gres: null", "    gres: 1", `slurm.cpu.gres is "1", want "null"`},
		{"workload not installed", "  installed:\n  - pretrain_nemotron4-15b\n", "  installed:\n  - pretrain_llama3.1\n",
			`workloads.installed is ["pretrain_llama3.1"], want it to contain "pretrain_nemotron4-15b"`},
		{"environment outside the installation", "venv_path: /home/e2e-training-benchmark/llmb/venvs/venv_0a1b2c3d4e5f", "venv_path: /root/venv",
			`workloads.config.pretrain_nemotron4-15b.venv_path is "/root/venv", want a path under /home/e2e-training-benchmark/llmb/venvs/`},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, 1, strings.Count(trainingBenchmarkClusterConfigFixture, test.old), "the fixture must hold the replaced text once")
			raw := strings.Replace(trainingBenchmarkClusterConfigFixture, test.old, test.new, 1)

			assert.Equal(t, []string{test.want}, problems(t, raw, testTrainingBenchmarkPlatform))
		})
	}

	t.Run("expectations follow the platform", func(t *testing.T) {
		assert.Equal(t, []string{
			`gpu_type is "h100", want "gb200"`,
			`install.node_architecture is "x86_64", want "aarch64"`,
			`slurm.gpu.gres is "8", want "4"`,
		}, problems(t, trainingBenchmarkClusterConfigFixture, trainingBenchmarkPlatform{GPUType: "gb200", Architecture: "aarch64", GPUsPerNode: 4}))
	})

	t.Run("empty file", func(t *testing.T) {
		assert.Len(t, problems(t, "", testTrainingBenchmarkPlatform), 12)
	})
}

func alternativesQueryOutput(selection alternativeSelection) string {
	return `Name: awk
Link: /usr/bin/awk
Slaves:
 awk.1.gz /usr/share/man/man1/awk.1.gz
 nawk /usr/bin/nawk
 nawk.1.gz /usr/share/man/man1/nawk.1.gz
Status: ` + selection.Status + `
Best: /usr/bin/gawk
Value: ` + selection.Value + `

Alternative: /usr/bin/gawk
Priority: 10
Slaves:
 awk.1.gz /usr/share/man/man1/gawk.1.gz
 nawk /usr/bin/gawk
 nawk.1.gz /usr/share/man/man1/gawk.1.gz

Alternative: /usr/bin/mawk
Priority: 5
Slaves:
 awk.1.gz /usr/share/man/man1/mawk.1.gz
 nawk /usr/bin/mawk
 nawk.1.gz /usr/share/man/man1/mawk.1.gz
`
}

func TestParseAlternativeSelection(t *testing.T) {
	for _, want := range []alternativeSelection{
		{Status: "auto", Value: "/usr/bin/mawk"},
		{Status: "manual", Value: "/usr/bin/gawk"},
	} {
		selection, err := parseAlternativeSelection(alternativesQueryOutput(want))
		require.NoError(t, err)
		assert.Equal(t, want, selection)
	}

	for name, output := range map[string]string{
		"no output":           "",
		"unknown link group":  "update-alternatives: error: no alternatives for awk\n",
		"unknown status":      alternativesQueryOutput(alternativeSelection{Status: "broken", Value: "/usr/bin/mawk"}),
		"no selected value":   alternativesQueryOutput(alternativeSelection{Status: "auto", Value: "none"}),
		"header after blocks": "\nStatus: auto\nValue: /usr/bin/mawk\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseAlternativeSelection(output)
			assert.ErrorContains(t, err, "parse alternative status")
		})
	}
}

// toolsJail models the jail state that the system tools step changes.
type toolsJail struct {
	python    string
	packages  []string
	awk       alternativeSelection
	lfsFilter bool
	// failing makes every command that contains it fail.
	failing string
	// stuckAwk ignores a request to return awk to automatic selection.
	stuckAwk bool
}

type toolsJailState struct {
	packages  []string
	awk       alternativeSelection
	lfsFilter bool
}

func (j *toolsJail) state() toolsJailState {
	return toolsJailState{packages: slices.Sorted(slices.Values(j.packages)), awk: j.awk, lfsFilter: j.lfsFilter}
}

func (j *toolsJail) run(command string) (string, error) {
	if j.failing != "" && strings.Contains(command, j.failing) {
		return "", errors.New("command failed")
	}
	switch {
	case strings.HasPrefix(command, "python3 -c "):
		return j.python + "\n", nil
	case command == packageInventoryCommand:
		return packageInventoryOutput(j.packages...), nil
	case command == "update-alternatives --query awk":
		return alternativesQueryOutput(j.awk), nil
	case strings.HasPrefix(command, "git config --global --get filter.lfs.process"):
		if j.lfsFilter {
			return "git-lfs filter-process\n", nil
		}
	case strings.Contains(command, "apt-get install"):
		for _, name := range []string{"gawk", "git-lfs", "libsigsegv2", "python3-venv", "python3.12-venv"} {
			if !slices.Contains(j.packages, name) {
				j.packages = append(j.packages, name)
			}
		}
	case strings.Contains(command, "apt-get remove"):
		j.packages = slices.DeleteFunc(j.packages, func(name string) bool { return strings.Contains(command, "'"+name+"'") })
	case command == "git lfs install --skip-repo":
		j.lfsFilter = true
	case strings.Contains(command, "git config --global --remove-section filter.lfs"):
		j.lfsFilter = false
	case command == "update-alternatives --auto awk":
		if j.stuckAwk {
			break
		}
		j.awk = alternativeSelection{Status: "auto", Value: "/usr/bin/mawk"}
		if slices.Contains(j.packages, "gawk") {
			j.awk.Value = "/usr/bin/gawk"
		}
	case strings.HasPrefix(command, "update-alternatives --set awk "):
		j.awk = alternativeSelection{Status: "manual", Value: strings.Trim(strings.TrimPrefix(command, "update-alternatives --set awk "), "'")}
	case strings.HasPrefix(command, "awk --version"):
		if j.awk.Value == "/usr/bin/gawk" {
			return "GNU Awk 5.2.1, API 3.2, PMA Avon 8-g1, (GNU MPFR 4.2.1, GNU MP 6.3.0)\n", nil
		}
		return "awk: not an option: --version\n", nil
	}
	return "", nil
}

func TestTrainingBenchmarkSystemToolsAreInstalledAndRestored(t *testing.T) {
	for _, test := range []struct {
		name string
		jail toolsJail
	}{
		{name: "default jail", jail: toolsJail{
			packages: []string{"git", "mawk"}, awk: alternativeSelection{Status: "auto", Value: "/usr/bin/mawk"},
		}},
		{name: "pinned mawk and Git LFS in use", jail: toolsJail{
			packages: []string{"git", "git-lfs", "mawk"}, awk: alternativeSelection{Status: "manual", Value: "/usr/bin/mawk"}, lfsFilter: true,
		}},
		{name: "GNU awk already selected", jail: toolsJail{
			packages: []string{"gawk", "git", "libsigsegv2", "mawk"}, awk: alternativeSelection{Status: "auto", Value: "/usr/bin/gawk"},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			jail := test.jail
			jail.python = "3.12"
			baseline := jail.state()
			runtime := newRecordingRuntime(t, jail.run)
			steps := NewTrainingBenchmark(runtime, nil)
			ctx := framework.WithWorkerCleanup(t.Context())

			require.NoError(t, steps.installSystemTools(ctx))

			requireCommandOrder(t, runtime.log,
				packageInventoryCommand, "update-alternatives --query awk", "git config --global --get filter.lfs.process",
				"apt-get update", "apt-get install -y --no-install-recommends 'git-lfs' 'gawk' 'python3-venv'",
				"git lfs install --skip-repo", "update-alternatives --set awk /usr/bin/gawk")
			installed := jail.state()
			assert.Equal(t, alternativeSelection{Status: "manual", Value: "/usr/bin/gawk"}, installed.awk)
			assert.True(t, installed.lfsFilter)
			assert.Subset(t, installed.packages, []string{"gawk", "git-lfs", "python3-venv"})

			steps.CleanupAndReset(ctx)

			assert.Equal(t, baseline, jail.state())
			require.NoError(t, framework.FinishWorkerReservation(ctx, nil))
			assert.Nil(t, steps.tools)

			commands := len(runtime.log)
			steps.CleanupAndReset(ctx)
			assert.Len(t, runtime.log, commands, "a repeated cleanup must not touch the jail")
		})
	}
}

func TestTrainingBenchmarkSystemToolsRequireTheSupportedPython(t *testing.T) {
	jail := toolsJail{python: "3.10", packages: []string{"mawk"}, awk: alternativeSelection{Status: "auto", Value: "/usr/bin/mawk"}}
	runtime := newRecordingRuntime(t, jail.run)
	steps := NewTrainingBenchmark(runtime, nil)

	err := steps.installSystemTools(t.Context())

	require.EqualError(t, err, "expected Python 3.12 in the jail for benchmark release v26.02.01, found 3.10")
	assert.Len(t, runtime.log, 1, "the jail must stay untouched")
	assert.Nil(t, steps.tools)
}

func TestTrainingBenchmarkPartialToolsInstallationIsRestored(t *testing.T) {
	jail := toolsJail{python: "3.12", packages: []string{"git", "mawk"}, awk: alternativeSelection{Status: "auto", Value: "/usr/bin/mawk"}}
	baseline := jail.state()
	// The alternative switch fails after the packages and the Git LFS filter are in place.
	jail.failing = "update-alternatives --set awk"
	runtime := newRecordingRuntime(t, jail.run)
	steps := NewTrainingBenchmark(runtime, nil)
	ctx := framework.WithWorkerCleanup(t.Context())

	require.ErrorContains(t, steps.installSystemTools(ctx), `run "update-alternatives --set awk /usr/bin/gawk" in the jail`)
	require.NotEqual(t, baseline, jail.state())

	steps.CleanupAndReset(ctx)

	assert.Equal(t, baseline, jail.state())
	require.NoError(t, framework.FinishWorkerReservation(ctx, nil))
}

func TestTrainingBenchmarkFailedToolsRestorationFailsTheRun(t *testing.T) {
	t.Run("awk alternative stays switched", func(t *testing.T) {
		jail := toolsJail{python: "3.12", packages: []string{"gawk", "git", "mawk"}, awk: alternativeSelection{Status: "auto", Value: "/usr/bin/gawk"}}
		runtime := newRecordingRuntime(t, jail.run)
		steps := NewTrainingBenchmark(runtime, nil)
		ctx := framework.WithWorkerCleanup(t.Context())
		require.NoError(t, steps.installSystemTools(ctx))
		jail.stuckAwk = true

		steps.CleanupAndReset(ctx)

		err := framework.FinishWorkerReservation(ctx, nil)
		require.ErrorContains(t, err, "restore the jail system tools")
		require.ErrorContains(t, err, "expected the awk alternative restored to auto /usr/bin/gawk, got manual /usr/bin/gawk")
		assert.Nil(t, steps.tools)
	})

	t.Run("a failed removal does not stop the other restorations", func(t *testing.T) {
		jail := toolsJail{python: "3.12", packages: []string{"git", "mawk"}, awk: alternativeSelection{Status: "manual", Value: "/usr/bin/mawk"}}
		runtime := newRecordingRuntime(t, jail.run)
		steps := NewTrainingBenchmark(runtime, nil)
		ctx := framework.WithWorkerCleanup(t.Context())
		require.NoError(t, steps.installSystemTools(ctx))
		jail.failing = "apt-get remove"

		steps.CleanupAndReset(ctx)

		err := framework.FinishWorkerReservation(ctx, nil)
		require.ErrorContains(t, err, "remove packages [gawk git-lfs libsigsegv2 python3-venv python3.12-venv] on the login node")
		assert.Equal(t, alternativeSelection{Status: "manual", Value: "/usr/bin/mawk"}, jail.awk)
		assert.False(t, jail.lfsFilter)
	})
}

// suiteJail answers the commands of the suite installation step.
type suiteJail struct {
	paths    trainingBenchmarkPaths
	commit   string
	statuses []string
	failing  string
}

func (j *suiteJail) run(command string) (string, error) {
	if j.failing != "" && strings.Contains(command, j.failing) {
		return "", errors.New("command failed")
	}
	switch {
	case strings.Contains(command, "rev-parse HEAD"):
		return j.commit + "\n", nil
	case command == j.paths.statusCommand():
		status := j.statuses[0]
		if len(j.statuses) > 1 {
			j.statuses = j.statuses[1:]
		}
		return status, nil
	case strings.HasPrefix(command, "tail -n 100 "):
		return "Error: RuntimeError: enroot import failed\n", nil
	case strings.HasPrefix(command, "tail -c ") && strings.Contains(command, j.paths.log()):
		return "=== HEADLESS INSTALLATION MODE ===\n", nil
	case strings.HasPrefix(command, "tail -c ") && strings.Contains(command, j.paths.playFile()):
		return "venv_type: venv\n", nil
	}
	return "", nil
}

func scenarioArtifactsContext(t *testing.T, runtime framework.Runtime) (context.Context, framework.ScenarioArtifactPaths) {
	t.Helper()
	ctx, err := framework.NewArtifactsManager(t.TempDir(), runtime.Jail()).PrepareScenario(
		framework.WithWorkerCleanup(t.Context()), "sequential", "features/training_benchmark.feature", "Training benchmark", "scenario-id")
	require.NoError(t, err)
	artifacts, ok := framework.ScenarioArtifacts(ctx)
	require.True(t, ok)
	return ctx, artifacts
}

func TestTrainingBenchmarkInstallsTheSuiteDetached(t *testing.T) {
	paths := trainingBenchmarkPaths{root: trainingBenchmarkRoot}
	jail := &suiteJail{paths: paths, commit: trainingBenchmarkRepoCommit, statuses: []string{
		"alive=yes\nhost=login-0\nnode=login-0\n",
		"alive=no\nhost=login-0\nnode=login-0\nexit=0\n",
	}}
	runtime := newRecordingRuntime(t, jail.run)
	steps := newTestTrainingBenchmark(runtime)
	ctx, artifacts := scenarioArtifactsContext(t, runtime)

	require.NoError(t, steps.installSuiteInPlayMode(ctx))

	requireCommandOrder(t, runtime.log,
		"jail: "+paths.stopCommand(),
		"rm -rf -- '/home/e2e-training-benchmark' && install -d -m 0700 -- '/home/e2e-training-benchmark'",
		"clone --quiet --depth 1 --branch 'v26.02.01' 'https://github.com/NVIDIA/dgxc-benchmarking.git' '/home/e2e-training-benchmark/repo'",
		"> '/home/e2e-training-benchmark/play.yaml' && chmod 0600 '/home/e2e-training-benchmark/play.yaml'",
		"python3 -m venv --clear '/home/e2e-training-benchmark/venv'",
		"cd '/home/e2e-training-benchmark/repo' && timeout 480 '/home/e2e-training-benchmark/venv'/bin/pip install --quiet ./cli/llmb-run ./cli/llmb-install",
		"> '/home/e2e-training-benchmark/install.sh' && chmod 0700 '/home/e2e-training-benchmark/install.sh'",
		"jail: "+paths.startCommand(),
		"jail: "+paths.statusCommand(),
		"jail: "+paths.statusCommand(),
		"cp -f -- \"$file\" '"+artifacts.JailDir+"'/",
	)
	assert.False(t, steps.installerStarted, "a finished installer needs no cleanup")
	assert.Empty(t, commandsContaining(runtime.log, "TOKEN"), "the installation is anonymous: the runner logs every command")

	written := func(file string) string {
		commands := commandsContaining(runtime.log, "> '"+file+"' && chmod")
		require.Len(t, commands, 1)
		_, encoded, found := strings.Cut(commands[0], "printf '%s' '")
		require.True(t, found)
		encoded, _, found = strings.Cut(encoded, "'")
		require.True(t, found)
		content, err := base64.StdEncoding.DecodeString(encoded)
		require.NoError(t, err)
		return string(content)
	}
	playConfig, err := renderTrainingBenchmarkPlayConfig(testTrainingBenchmarkPlatform, paths.installDir())
	require.NoError(t, err)
	assert.Equal(t, playConfig, written(paths.playFile()))
	assert.Equal(t, paths.installerScript(), written(paths.script()))

	log, err := os.ReadFile(filepath.Join(artifacts.RunnerDir, "install.log"))
	require.NoError(t, err)
	assert.Equal(t, "=== HEADLESS INSTALLATION MODE ===\n", string(log))
	assert.FileExists(t, filepath.Join(artifacts.RunnerDir, "play.yaml"))
	assert.NoFileExists(t, filepath.Join(artifacts.RunnerDir, "cluster_config.yaml"), "a file the installer did not write is not saved empty")

	commands := len(runtime.log)
	steps.CleanupAndReset(ctx)
	assert.Len(t, runtime.log, commands, "a finished installer needs no cleanup")
	require.NoError(t, framework.FinishWorkerReservation(ctx, nil))
}

func TestTrainingBenchmarkFailedInstallerIsReportedAndStopped(t *testing.T) {
	paths := trainingBenchmarkPaths{root: trainingBenchmarkRoot}
	jail := &suiteJail{paths: paths, commit: trainingBenchmarkRepoCommit, statuses: []string{
		"alive=yes\nhost=login-0\nnode=login-0\n",
		"alive=no\nhost=login-0\nnode=login-0\nexit=1\n",
	}}
	runtime := newRecordingRuntime(t, jail.run)
	steps := newTestTrainingBenchmark(runtime)
	ctx, artifacts := scenarioArtifactsContext(t, runtime)

	err := steps.installSuiteInPlayMode(ctx)

	require.ErrorContains(t, err, "benchmark installer exited with code 1; installer log tail:\nError: RuntimeError: enroot import failed")
	assert.FileExists(t, filepath.Join(artifacts.RunnerDir, "install.log"), "the log of a failed installation is the evidence")
	assert.True(t, steps.installerStarted)

	commands := len(runtime.log)
	steps.CleanupAndReset(ctx)

	assert.Equal(t, []string{"jail: " + paths.stopCommand()}, runtime.log[commands:])
	assert.False(t, steps.installerStarted)
	require.NoError(t, framework.FinishWorkerReservation(ctx, nil))
}

func TestTrainingBenchmarkUnstoppedInstallerFailsTheRun(t *testing.T) {
	paths := trainingBenchmarkPaths{root: trainingBenchmarkRoot}
	jail := &suiteJail{paths: paths, commit: trainingBenchmarkRepoCommit, statuses: []string{"alive=no\nhost=login-0\nnode=login-1\n"}}
	runtime := newRecordingRuntime(t, jail.run)
	steps := newTestTrainingBenchmark(runtime)
	ctx := framework.WithWorkerCleanup(t.Context())
	require.ErrorContains(t, steps.installSuiteInPlayMode(ctx), "commands now reach login-1")
	jail.failing = paths.stopCommand()

	steps.CleanupAndReset(ctx)

	require.ErrorContains(t, framework.FinishWorkerReservation(ctx, nil), "stop the benchmark installer")
}

func TestTrainingBenchmarkInstallationStopsBeforeTheInstaller(t *testing.T) {
	paths := trainingBenchmarkPaths{root: trainingBenchmarkRoot}
	for _, test := range []struct {
		name    string
		jail    suiteJail
		wantErr string
	}{
		{name: "tag moved to another commit", jail: suiteJail{commit: "0000000000000000000000000000000000000000"},
			wantErr: "expected benchmark repository tag v26.02.01 at commit b8f2b1a2eb76a03a924786d659632ed6dd076dfc, got 0000000000000000000000000000000000000000"},
		{name: "previous installer cannot be stopped", jail: suiteJail{commit: trainingBenchmarkRepoCommit, failing: paths.stopCommand()},
			wantErr: "stop a previous benchmark installer"},
		{name: "tools cannot be installed", jail: suiteJail{commit: trainingBenchmarkRepoCommit, failing: "pip install --quiet ./cli"},
			wantErr: "install the benchmark tools"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// The bubble skips the delays between the attempts of a failing command.
			synctest.Test(t, func(t *testing.T) {
				jail := test.jail
				jail.paths = paths
				runtime := newRecordingRuntime(t, jail.run)
				steps := newTestTrainingBenchmark(runtime)

				require.ErrorContains(t, steps.installSuiteInPlayMode(t.Context()), test.wantErr)

				assert.Empty(t, commandsContaining(runtime.log, "nohup setsid"))
				assert.False(t, steps.installerStarted)
			})
		})
	}

	t.Run("platform is not resolved", func(t *testing.T) {
		runtime := newRecordingRuntime(t, nil)

		require.ErrorContains(t, NewTrainingBenchmark(runtime, nil).installSuiteInPlayMode(t.Context()), "benchmark platform is not resolved")

		assert.Empty(t, runtime.log)
	})
}

func TestTrainingBenchmarkInstalledSuiteListsTheWorkload(t *testing.T) {
	for _, test := range []struct {
		name    string
		listing string
		failing string
		wantErr string
	}{
		{name: "installed", listing: trainingBenchmarkListing},
		{name: "nothing installed", listing: "No installed workloads found.\n", wantErr: "expected workload pretrain_nemotron4-15b in the llmb-run list, got:\nNo installed workloads found."},
		{name: "list fails", listing: trainingBenchmarkListing, failing: "llmb-run list", wantErr: "list the installed benchmark workloads"},
		{name: "image missing", listing: trainingBenchmarkListing, failing: "test -s",
			wantErr: "expected imported container image at /home/e2e-training-benchmark/llmb/images/nvidia+nemo+25.09.00.sqsh"},
		{name: "workload directory missing", listing: trainingBenchmarkListing, failing: "test -d",
			wantErr: "expected workload directory at /home/e2e-training-benchmark/llmb/workloads/pretrain_nemotron4-15b"},
		{name: "timing parser not executable", listing: trainingBenchmarkListing, failing: "test -x",
			wantErr: "expected executable timing parser at /home/e2e-training-benchmark/llmb/llmb_repo/common/parse_train_timing.sh"},
	} {
		t.Run(test.name, func(t *testing.T) {
			runtime := newRecordingRuntime(t, func(command string) (string, error) {
				if test.failing != "" && strings.Contains(command, test.failing) {
					return "", errors.New("command failed")
				}
				if strings.Contains(command, "llmb-run list") {
					return test.listing, nil
				}
				return "", nil
			})

			err := newTestTrainingBenchmark(runtime).installedSuiteListsTheWorkload(t.Context())

			if test.wantErr == "" {
				require.NoError(t, err)
				assert.Equal(t, "jail: source '/home/e2e-training-benchmark/venv/bin/activate' && cd '/home/e2e-training-benchmark/llmb' && llmb-run list 2>&1", runtime.log[0])
				return
			}
			require.ErrorContains(t, err, test.wantErr)
		})
	}
}

func TestTrainingBenchmarkClusterConfigurationMatchesTheCluster(t *testing.T) {
	jail := func(config, failing string) func(string) (string, error) {
		return func(command string) (string, error) {
			if failing != "" && strings.Contains(command, failing) {
				return "", errors.New("command failed")
			}
			if strings.HasPrefix(command, "cat ") {
				return config, nil
			}
			return "", nil
		}
	}

	t.Run("matching configuration with a workload environment", func(t *testing.T) {
		runtime := newRecordingRuntime(t, jail(trainingBenchmarkClusterConfigFixture, ""))

		require.NoError(t, newTestTrainingBenchmark(runtime).clusterConfigurationMatchesTheCluster(t.Context()))

		assert.Equal(t, []string{
			"jail: cat '/home/e2e-training-benchmark/llmb/cluster_config.yaml'",
			"jail: test -x '/home/e2e-training-benchmark/llmb/venvs/venv_0a1b2c3d4e5f/bin/python3'",
		}, runtime.log)
	})

	t.Run("another platform", func(t *testing.T) {
		runtime := newRecordingRuntime(t, jail(trainingBenchmarkClusterConfigFixture, ""))
		steps := newTestTrainingBenchmark(runtime)
		steps.platform.GPUType = "b200"

		err := steps.clusterConfigurationMatchesTheCluster(t.Context())

		require.ErrorContains(t, err, `validate /home/e2e-training-benchmark/llmb/cluster_config.yaml: gpu_type is "h100", want "b200"; content:`)
		require.ErrorContains(t, err, "schema_version: 2")
	})

	for name, test := range map[string]struct {
		config  string
		failing string
		wantErr string
	}{
		"missing file":                 {failing: "cat ", wantErr: "read /home/e2e-training-benchmark/llmb/cluster_config.yaml"},
		"unreadable file":              {config: "slurm: [", wantErr: "parse /home/e2e-training-benchmark/llmb/cluster_config.yaml"},
		"missing workload environment": {config: trainingBenchmarkClusterConfigFixture, failing: "test -x", wantErr: "expected the workload Python environment at /home/e2e-training-benchmark/llmb/venvs/venv_0a1b2c3d4e5f/bin/python3"},
	} {
		t.Run(name, func(t *testing.T) {
			runtime := newRecordingRuntime(t, jail(test.config, test.failing))

			require.ErrorContains(t, newTestTrainingBenchmark(runtime).clusterConfigurationMatchesTheCluster(t.Context()), test.wantErr)
		})
	}
}

// runBash does not use the test context: cleanup functions run after it is canceled.
func runBash(t *testing.T, command string, env ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	bash := exec.CommandContext(ctx, "bash", "-c", command)
	bash.Env = append(os.Environ(), env...)
	// A background process that kept the output open would otherwise block the test until it exits.
	bash.WaitDelay = 5 * time.Second
	output, err := bash.CombinedOutput()
	return string(output), err
}

func requireTools(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not available: %v", tool, err)
		}
	}
}

func TestWriteJailFileCommandRunsInBash(t *testing.T) {
	requireTools(t, "bash", "base64")
	file := filepath.Join(t.TempDir(), "it's a play file.yaml")
	content := "environment_vars:\n    QUOTED: 'single' \"double\" $HOME `id`\n"

	output, err := runBash(t, writeJailFileCommand(file, content, "0600"))

	require.NoError(t, err, output)
	written, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, content, string(written))
	info, err := os.Stat(file)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

// detachedInstaller lays out a benchmark directory whose tools environment puts a fake
// llmb-install on the path, the way the real environment does.
func detachedInstaller(t *testing.T, fakeInstaller string) trainingBenchmarkPaths {
	t.Helper()
	requireTools(t, "bash", "setsid", "nohup", "seq", "hostname")
	// The directory name exercises the quoting of every command.
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	paths := trainingBenchmarkPaths{root: filepath.Join(base, "bench mark")}
	bin := filepath.Join(paths.root, "bin")
	for _, dir := range []string{paths.repo(), filepath.Join(paths.toolsVenv(), "bin"), bin, filepath.Dir(paths.timingParser())} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(paths.toolsVenv(), "bin", "activate"),
		[]byte("PATH="+framework.ShellQuote(bin)+":$PATH\n"), 0o644))
	require.NoError(t, os.WriteFile(paths.timingParser(), []byte("#!/bin/bash\n"), 0o644))
	writeExecutable(t, filepath.Join(bin, "llmb-install"), fakeInstaller)
	require.NoError(t, os.WriteFile(paths.script(), []byte(paths.installerScript()), 0o700))
	t.Cleanup(func() {
		if output, err := runBash(t, paths.stopCommand()); err != nil {
			t.Logf("stop the fake installer: %v: %s", err, output)
		}
	})
	return paths
}

func installerStatus(t *testing.T, paths trainingBenchmarkPaths) (string, bool, error) {
	t.Helper()
	output, err := runBash(t, paths.statusCommand())
	require.NoError(t, err, output)
	done, err := trainingBenchmarkInstallerOutcome(output)
	return output, done, err
}

// waitForInstaller polls the way the scenario does, until the installer is done or lost.
func waitForInstaller(t *testing.T, paths trainingBenchmarkPaths) (bool, error) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		output, done, err := installerStatus(t, paths)
		if done || err != nil {
			return done, err
		}
		require.True(t, time.Now().Before(deadline), "the installer is still running: %s", output)
	}
}

const sleepingInstaller = `#!/bin/sh
sleep 300 &
echo $! > "$(dirname "$0")/child.pid"
wait
`

func sleepingInstallerChild(t *testing.T, paths trainingBenchmarkPaths) int {
	t.Helper()
	var pid int
	require.Eventually(t, func() bool {
		content, err := os.ReadFile(filepath.Join(paths.root, "bin", "child.pid"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(content)))
		return err == nil
	}, 10*time.Second, 20*time.Millisecond)
	return pid
}

func TestTrainingBenchmarkDetachedInstallerRunsInBash(t *testing.T) {
	t.Run("a successful installer publishes its exit code", func(t *testing.T) {
		paths := detachedInstaller(t, "#!/bin/sh\necho \"arguments: $*\"\necho \"directory: $(pwd)\"\n")

		output, err := runBash(t, paths.startCommand())
		require.NoError(t, err, output)
		done, err := waitForInstaller(t, paths)

		require.NoError(t, err)
		require.True(t, done)
		log, err := os.ReadFile(paths.log())
		require.NoError(t, err)
		assert.Equal(t, "arguments: --verbose --play "+paths.playFile()+"\ndirectory: "+paths.repo()+"\n", string(log))
		info, err := os.Stat(paths.timingParser())
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())

		output, err = runBash(t, paths.stopCommand())
		require.NoError(t, err, output)
	})

	t.Run("a failed installer publishes its exit code", func(t *testing.T) {
		paths := detachedInstaller(t, "#!/bin/sh\necho 'Error: RuntimeError: enroot import failed'\nexit 3\n")

		output, err := runBash(t, paths.startCommand())
		require.NoError(t, err, output)
		done, err := waitForInstaller(t, paths)

		require.ErrorContains(t, err, "benchmark installer exited with code 3")
		assert.False(t, done)
		info, err := os.Stat(paths.timingParser())
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o644), info.Mode().Perm(), "a failed installation must not look prepared")
	})

	t.Run("a restart forgets the previous exit code", func(t *testing.T) {
		paths := detachedInstaller(t, sleepingInstaller)
		require.NoError(t, os.WriteFile(paths.installerState()+".exit", []byte("0\n"), 0o644))

		output, err := runBash(t, paths.startCommand())
		require.NoError(t, err, output)

		status, done, err := installerStatus(t, paths)
		require.NoError(t, err, status)
		assert.False(t, done, status)
	})

	t.Run("a running installer is stopped with its children", func(t *testing.T) {
		paths := detachedInstaller(t, sleepingInstaller)
		output, err := runBash(t, paths.startCommand())
		require.NoError(t, err, output)
		child := sleepingInstallerChild(t, paths)
		status, done, err := installerStatus(t, paths)
		require.NoError(t, err, status)
		require.False(t, done, status)

		output, err = runBash(t, paths.stopCommand())

		require.NoError(t, err, output)
		assert.Eventually(t, func() bool { return syscall.Kill(child, 0) != nil }, 10*time.Second, 20*time.Millisecond,
			"the child of the installer must not outlive it")
		status, done, err = installerStatus(t, paths)
		require.Error(t, err, "a stopped installer has not succeeded: %s", status)
		assert.False(t, done)
		assert.Contains(t, status, "alive=no")
	})

	t.Run("an installer of another login node is not confirmed stopped", func(t *testing.T) {
		paths := detachedInstaller(t, sleepingInstaller)
		output, err := runBash(t, paths.startCommand())
		require.NoError(t, err, output)
		child := sleepingInstallerChild(t, paths)
		hostFile := paths.installerState() + ".host"
		host, err := os.ReadFile(hostFile)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(hostFile, []byte("other-login\n"), 0o644))
		t.Cleanup(func() { require.NoError(t, os.WriteFile(hostFile, host, 0o644)) })

		output, err = runBash(t, paths.stopCommand())

		require.Error(t, err)
		assert.Contains(t, output, "was started on other-login, not on "+strings.TrimSpace(string(host)))
		require.NoError(t, syscall.Kill(child, 0), "an installer that may belong to another node must be left alone")
		_, _, err = installerStatus(t, paths)
		assert.ErrorContains(t, err, "started on login node other-login")
	})

	t.Run("a process group that does not run the installer is left alone", func(t *testing.T) {
		paths := detachedInstaller(t, sleepingInstaller)
		output, err := runBash(t, paths.startCommand())
		require.NoError(t, err, output)
		child := sleepingInstallerChild(t, paths)
		pid, err := os.ReadFile(paths.installerState() + ".pid")
		require.NoError(t, err)
		// The fake process table reports what the leader of the group runs.
		table := filepath.Join(t.TempDir(), "process table")
		cmdline := filepath.Join(table, strings.TrimSpace(string(pid)), "cmdline")
		require.NoError(t, os.MkdirAll(filepath.Dir(cmdline), 0o755))
		probed := func(command string) string {
			require.Equal(t, 1, strings.Count(command, `"/proc/$pid/cmdline"`))
			return strings.Replace(command, `"/proc/$pid/cmdline"`, framework.ShellQuote(table)+`"/$pid/cmdline"`, 1)
		}

		// The process ID was reused by another program after a restart of the login node.
		require.NoError(t, os.WriteFile(cmdline, []byte("sleep\x00300\x00"), 0o644))
		status, err := runBash(t, probed(paths.statusCommand()))
		require.NoError(t, err, status)
		assert.Contains(t, status, "alive=no")
		output, err = runBash(t, probed(paths.stopCommand()))
		require.NoError(t, err, output)
		require.NoError(t, syscall.Kill(child, 0), "a foreign process group must survive the stop")

		require.NoError(t, os.WriteFile(cmdline, []byte("bash\x00"+paths.script()+"\x00"), 0o644))
		status, err = runBash(t, probed(paths.statusCommand()))
		require.NoError(t, err, status)
		assert.Contains(t, status, "alive=yes")
		output, err = runBash(t, probed(paths.stopCommand()))
		require.NoError(t, err, output)
		assert.Eventually(t, func() bool { return syscall.Kill(child, 0) != nil }, 10*time.Second, 20*time.Millisecond)
	})

	t.Run("a directory without an installer needs no stop", func(t *testing.T) {
		paths := detachedInstaller(t, "#!/bin/sh\n")

		output, err := runBash(t, paths.stopCommand())
		require.NoError(t, err, output)

		_, _, err = installerStatus(t, paths)
		assert.ErrorContains(t, err, "benchmark installer state files are missing")
	})
}

// TestTrainingBenchmarkInstallerProbeRejectsUnsafeProcessGroups replaces kill with a recorder: a
// process group read from a damaged file must never reach a signal, because group 0 is the
// caller's own group and group 1 is every process the caller may signal.
func TestTrainingBenchmarkInstallerProbeRejectsUnsafeProcessGroups(t *testing.T) {
	requireTools(t, "bash", "seq", "hostname")
	paths := trainingBenchmarkPaths{root: t.TempDir()}
	killLog := filepath.Join(paths.root, "kill.log")
	recordKill := `kill() { echo "kill $*" >> "$KILL_LOG"; }; `
	hostname, err := runBash(t, "hostname")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(paths.installerState()+".host", []byte(hostname), 0o644))

	for _, pid := range []string{"0", "1", "01", "-1", "-4242", "4242 1", "abc", "\n"} {
		t.Run(fmt.Sprintf("process group %q", pid), func(t *testing.T) {
			require.NoError(t, os.WriteFile(paths.installerState()+".pid", []byte(pid), 0o644))

			status, err := runBash(t, recordKill+paths.statusCommand(), "KILL_LOG="+killLog)
			require.NoError(t, err, status)
			output, err := runBash(t, recordKill+paths.stopCommand(), "KILL_LOG="+killLog)
			require.NoError(t, err, output)

			assert.Contains(t, status, "alive=no")
			assert.NoFileExists(t, killLog)
		})
	}

	t.Run("a plain process group is probed", func(t *testing.T) {
		require.NoError(t, os.WriteFile(paths.installerState()+".pid", []byte("4242\n"), 0o644))

		status, err := runBash(t, recordKill+paths.statusCommand(), "KILL_LOG="+killLog)

		require.NoError(t, err, status)
		recorded, err := os.ReadFile(killLog)
		require.NoError(t, err)
		assert.Equal(t, "kill -0 -- -4242\n", string(recorded))
	})
}
