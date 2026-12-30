package sharedsteps

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cucumber/godog"
	"gopkg.in/yaml.v3"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

const (
	// Nemotron4 15B was removed from the repository after this release, so the checkout is pinned
	// to the tag and its commit instead of following the default branch.
	trainingBenchmarkRepoURL    = "https://github.com/NVIDIA/dgxc-benchmarking.git"
	trainingBenchmarkRepoTag    = "v26.02.01"
	trainingBenchmarkRepoCommit = "b8f2b1a2eb76a03a924786d659632ed6dd076dfc"

	trainingBenchmarkWorkload = "pretrain_nemotron4-15b"
	trainingBenchmarkImage    = "nvcr.io/nvidia/nemo:25.09.00"
	// The installer names the imported image after the registry path in the recipe.
	trainingBenchmarkImageFile = "nvidia+nemo+25.09.00.sqsh"
	trainingBenchmarkAccount   = "root"
	trainingBenchmarkPartition = "hidden"
	// The pinned release installs with pip, which it supports on this Python version only.
	trainingBenchmarkPython = "3.12"
)

// trainingBenchmarkRoot holds everything the scenario creates for the suite in the jail.
const trainingBenchmarkRoot = "/home/e2e-training-benchmark"

const (
	// The installer imports a container image of tens of gigabytes and builds a Python environment
	// for the workload; the runner limits a single command to ten minutes, so it runs detached.
	trainingBenchmarkInstallTimeout = 45 * time.Minute
	trainingBenchmarkInstallPoll    = 30 * time.Second
	trainingBenchmarkCleanupTimeout = 3 * time.Minute
	trainingBenchmarkArtifactLimit  = 1 << 20
)

var trainingBenchmarkPackages = []string{"git-lfs", "gawk", "python3-venv"}

var errTrainingBenchmarkUnsupportedPlatform = errors.New("platform is not supported by the pinned benchmark")

var trainingBenchmarkGPUModel = regexp.MustCompile(`(?i)\b(GB300|GB200|B300|B200|H200|H100)\b`)

// trainingBenchmarkPaths lays out the suite under one root directory of the jail.
type trainingBenchmarkPaths struct {
	root string
}

func (p trainingBenchmarkPaths) repo() string       { return p.root + "/repo" }
func (p trainingBenchmarkPaths) toolsVenv() string  { return p.root + "/venv" }
func (p trainingBenchmarkPaths) playFile() string   { return p.root + "/play.yaml" }
func (p trainingBenchmarkPaths) installDir() string { return p.root + "/llmb" }

// installerState prefixes the files of the detached installer: its script (.sh), log (.log),
// process group (.pid), node (.host) and exit code (.exit).
func (p trainingBenchmarkPaths) installerState() string { return p.root + "/install" }
func (p trainingBenchmarkPaths) script() string         { return p.installerState() + ".sh" }
func (p trainingBenchmarkPaths) log() string            { return p.installerState() + ".log" }

func (p trainingBenchmarkPaths) clusterConfig() string {
	return p.installDir() + "/cluster_config.yaml"
}
func (p trainingBenchmarkPaths) timingParser() string {
	return p.installDir() + "/llmb_repo/common/parse_train_timing.sh"
}

// installerProbe defines the shell function alive, which succeeds while the process group of the
// detached installer exists. A group whose leader runs another command line is foreign: the
// process ID was reused after a restart of the login node.
func (p trainingBenchmarkPaths) installerProbe() string {
	return "state=" + framework.ShellQuote(p.installerState()) + "; " +
		`pid=$(cat "$state.pid" 2>/dev/null); case "$pid" in ''|0*|1|*[!0-9]*) pid=;; esac; ` +
		`alive() { [ -n "$pid" ] && kill -0 -- "-$pid" 2>/dev/null || return 1;` +
		` case "$(cat "/proc/$pid/cmdline" 2>/dev/null | tr '\0' ' ')" in ''|*"$state.sh"*) return 0;; *) return 1;; esac; }; `
}

// installerScript records its process group and node, and publishes the exit code atomically once
// the installer is done, so that the scenario can follow it between commands. It has no exit
// trap: a script that is killed must not publish a code.
func (p trainingBenchmarkPaths) installerScript() string {
	return fmt.Sprintf(`#!/bin/bash
state=%s
echo "$$" > "$state.pid"
hostname > "$state.host"
export PYTHONUNBUFFERED=1
cd %s && source %s && llmb-install --verbose --play %s && chmod +x %s
code=$?
echo "$code" > "$state.exit.tmp" && mv "$state.exit.tmp" "$state.exit"
exit "$code"
`,
		framework.ShellQuote(p.installerState()),
		framework.ShellQuote(p.repo()),
		framework.ShellQuote(p.toolsVenv()+"/bin/activate"),
		framework.ShellQuote(p.playFile()),
		framework.ShellQuote(p.timingParser()),
	)
}

// startCommand redirects every stream of the background command itself: a subshell around it
// would keep the streams of the calling command open until the installer exits.
func (p trainingBenchmarkPaths) startCommand() string {
	return "state=" + framework.ShellQuote(p.installerState()) + "; " +
		`rm -f "$state.pid" "$state.host" "$state.exit"` +
		` && { nohup setsid bash "$state.sh" >"$state.log" 2>&1 </dev/null & }` +
		` && for _ in $(seq 20); do if [ -s "$state.host" ]; then exit 0; fi; sleep 0.5; done;` +
		` echo 'benchmark installer did not start' >&2; exit 1`
}

// statusCommand probes the process group before it reads the exit code: the installer publishes
// the code before it exits, so a group that is gone without a code died abnormally.
func (p trainingBenchmarkPaths) statusCommand() string {
	return p.installerProbe() +
		`if alive; then echo alive=yes; else echo alive=no; fi;` +
		` echo "host=$(cat "$state.host" 2>/dev/null)"; echo "node=$(hostname)";` +
		` if [ -s "$state.exit" ]; then echo "exit=$(cat "$state.exit")"; fi`
}

// stopCommand terminates the process group of an installer that has not finished, and fails when
// it cannot confirm that the group is gone.
func (p trainingBenchmarkPaths) stopCommand() string {
	return p.installerProbe() +
		`if [ ! -s "$state.pid" ] || [ -s "$state.exit" ]; then exit 0; fi;` +
		` host=$(cat "$state.host" 2>/dev/null);` +
		` if [ "$host" != "$(hostname)" ]; then` +
		` echo "installer process group ${pid:-of $state.pid} was started on ${host:-an unknown node}, not on $(hostname)" >&2; exit 1; fi;` +
		` alive || exit 0;` +
		` kill -TERM -- "-$pid" 2>/dev/null;` +
		` for _ in $(seq 60); do alive || exit 0; sleep 0.5; done;` +
		` kill -KILL -- "-$pid" 2>/dev/null; sleep 2;` +
		` ! alive`
}

type trainingBenchmarkPlatform struct {
	GPUType      string
	Architecture string
	GPUsPerNode  int
}

type trainingBenchmarkPlayConfig struct {
	VenvType          string                     `yaml:"venv_type"`
	InstallPath       string                     `yaml:"install_path"`
	Slurm             trainingBenchmarkPlaySlurm `yaml:"slurm"`
	GPUType           string                     `yaml:"gpu_type"`
	NodeArchitecture  string                     `yaml:"node_architecture"`
	InstallMethod     string                     `yaml:"install_method"`
	SelectedWorkloads []string                   `yaml:"selected_workloads"`
	EnvironmentVars   map[string]string          `yaml:"environment_vars"`
}

type trainingBenchmarkPlaySlurm struct {
	Account          string `yaml:"account"`
	GPUPartition     string `yaml:"gpu_partition"`
	CPUPartition     string `yaml:"cpu_partition"`
	GPUPartitionGRES *int   `yaml:"gpu_partition_gres"`
	CPUPartitionGRES *int   `yaml:"cpu_partition_gres"`
}

// trainingBenchmarkClusterConfig is the part of the cluster configuration the installer writes
// for llmb-run that the scenario verifies.
type trainingBenchmarkClusterConfig struct {
	InstallPath string `yaml:"llmb_install"`
	GPUType     string `yaml:"gpu_type"`
	Install     struct {
		VenvType         string `yaml:"venv_type"`
		Method           string `yaml:"method"`
		NodeArchitecture string `yaml:"node_architecture"`
	} `yaml:"install"`
	Environment map[string]string `yaml:"environment"`
	Slurm       struct {
		Account string                            `yaml:"account"`
		GPU     trainingBenchmarkClusterPartition `yaml:"gpu"`
		CPU     trainingBenchmarkClusterPartition `yaml:"cpu"`
	} `yaml:"slurm"`
	Workloads struct {
		Installed []string `yaml:"installed"`
		Config    map[string]struct {
			VenvPath string `yaml:"venv_path"`
		} `yaml:"config"`
	} `yaml:"workloads"`
}

type trainingBenchmarkClusterPartition struct {
	Partition string `yaml:"partition"`
	GRES      *int   `yaml:"gres"`
}

// alternativeSelection is the current choice of an update-alternatives link group.
type alternativeSelection struct {
	Status string
	Value  string
}

// trainingBenchmarkToolsBaseline is the jail state recorded before the system tools are installed.
type trainingBenchmarkToolsBaseline struct {
	packages     map[string]bool
	awk          alternativeSelection
	gitLFSFilter bool
}

type TrainingBenchmark struct {
	runtime  framework.Runtime
	selector *framework.WorkerSelector
	paths    trainingBenchmarkPaths

	platform         *trainingBenchmarkPlatform
	tools            *trainingBenchmarkToolsBaseline
	installerStarted bool
}

func NewTrainingBenchmark(runtime framework.Runtime, selector *framework.WorkerSelector) *TrainingBenchmark {
	return &TrainingBenchmark{runtime: runtime, selector: selector, paths: trainingBenchmarkPaths{root: trainingBenchmarkRoot}}
}

func (s *TrainingBenchmark) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Step(`^GPU workers of a platform supported by the Nemotron4 15B benchmark are available$`, s.supportedGPUWorkersAreAvailable)
	sc.Step(`^the benchmark system tools are installed in the jail$`, s.installSystemTools)
	sc.Step(`^the benchmark suite is installed in Play mode for Nemotron4 15B$`, s.installSuiteInPlayMode)
	sc.Step(`^the installed suite lists the Nemotron4 15B workload$`, s.installedSuiteListsTheWorkload)
	sc.Step(`^the benchmark cluster configuration matches the cluster$`, s.clusterConfigurationMatchesTheCluster)
}

// CleanupAndReset leaves the installation in place: it is a healthy steady state that is replaced
// on the next run, and removing tens of gigabytes would only repeat an expensive operation.
func (s *TrainingBenchmark) CleanupAndReset(ctx context.Context) {
	if s.installerStarted {
		runRequiredCleanupPhase(ctx, s.runtime, "stop the benchmark installer", trainingBenchmarkCleanupTimeout, s.stopInstaller)
	}
	if s.tools != nil {
		runRequiredCleanupPhase(ctx, s.runtime, "restore the jail system tools", trainingBenchmarkCleanupTimeout, s.restoreSystemTools)
	}
	s.platform = nil
	s.tools = nil
	s.installerStarted = false
}

func (s *TrainingBenchmark) packages() jailPackages {
	return jailPackages{scope: s.runtime.Jail(), logger: s.runtime, node: "the login node"}
}

func (s *TrainingBenchmark) supportedGPUWorkersAreAvailable(ctx context.Context) error {
	workers, err := s.selector.PickGPUWorkers(ctx, 1)
	if err != nil {
		return framework.SkipIfInsufficientWorkers(s.runtime, err)
	}
	return s.resolvePlatform(ctx, workers[0])
}

func (s *TrainingBenchmark) resolvePlatform(ctx context.Context, worker framework.WorkerInfo) error {
	gpusPerNode, err := workersGPUCount([]framework.WorkerInfo{worker})
	if err != nil {
		return err
	}
	scope := s.runtime.Worker(worker)
	gpuNames, err := scope.RunWithDefaultRetry(ctx, "nvidia-smi --query-gpu=name --format=csv,noheader")
	if err != nil {
		return fmt.Errorf("read GPU models of worker %s: %w", worker.Name, err)
	}
	architecture, err := scope.RunWithDefaultRetry(ctx, "uname -m")
	if err != nil {
		return fmt.Errorf("read architecture of worker %s: %w", worker.Name, err)
	}

	platform, err := resolveTrainingBenchmarkPlatform(gpuNames, architecture, gpusPerNode)
	if errors.Is(err, errTrainingBenchmarkUnsupportedPlatform) {
		s.runtime.Logf("Training benchmark: worker %s: %v, skipping scenario", worker.Name, err)
		return godog.ErrSkip
	}
	if err != nil {
		return fmt.Errorf("resolve the benchmark platform of worker %s: %w", worker.Name, err)
	}
	s.platform = &platform
	s.runtime.Logf("Training benchmark: worker=%s gpu_type=%s architecture=%s gpus_per_node=%d",
		worker.Name, platform.GPUType, platform.Architecture, platform.GPUsPerNode)
	return nil
}

// resolveTrainingBenchmarkPlatform maps the GPU models reported by nvidia-smi and the node
// architecture to the GPU type of the benchmark suite. Grace nodes may report the bare GPU model,
// so the architecture tells B200 from GB200. The suite has no H200 type; H200 runs the H100 recipe.
func resolveTrainingBenchmarkPlatform(gpuNames, architecture string, gpusPerNode int) (trainingBenchmarkPlatform, error) {
	var names []string
	for line := range strings.SplitSeq(gpuNames, "\n") {
		name := strings.TrimSpace(line)
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) != 1 {
		return trainingBenchmarkPlatform{}, fmt.Errorf("expected one GPU model on the node, got %q", names)
	}

	architecture = strings.TrimSpace(architecture)
	model := strings.ToUpper(trainingBenchmarkGPUModel.FindString(names[0]))
	var gpuType string
	switch {
	case architecture == "x86_64" && (model == "H100" || model == "H200"):
		gpuType = "h100"
	case architecture == "x86_64" && model == "B200":
		gpuType = "b200"
	case architecture == "aarch64" && (model == "B200" || model == "GB200"):
		gpuType = "gb200"
	case architecture == "aarch64" && (model == "B300" || model == "GB300"):
		gpuType = "gb300"
	default:
		return trainingBenchmarkPlatform{}, fmt.Errorf("%w: GPU %q on %s", errTrainingBenchmarkUnsupportedPlatform, names[0], architecture)
	}
	return trainingBenchmarkPlatform{GPUType: gpuType, Architecture: architecture, GPUsPerNode: gpusPerNode}, nil
}

func (s *TrainingBenchmark) installSystemTools(ctx context.Context) error {
	jail := s.runtime.Jail()
	version, err := jail.RunWithDefaultRetry(ctx, `python3 -c 'import sys; print("%d.%d" % sys.version_info[:2])'`)
	if err != nil {
		return fmt.Errorf("read the jail Python version: %w", err)
	}
	if strings.TrimSpace(version) != trainingBenchmarkPython {
		return fmt.Errorf("expected Python %s in the jail for benchmark release %s, found %s",
			trainingBenchmarkPython, trainingBenchmarkRepoTag, strings.TrimSpace(version))
	}

	// Record the baseline before the first change, so that a partial installation is restored too.
	baseline, err := s.readToolsBaseline(ctx)
	if err != nil {
		return err
	}
	s.tools = &baseline

	if err := s.packages().install(ctx, trainingBenchmarkPackages...); err != nil {
		return err
	}
	for _, command := range []string{
		"git lfs install --skip-repo",
		// The timing parser of the suite relies on GNU awk extensions.
		"update-alternatives --set awk /usr/bin/gawk",
		"git lfs version",
	} {
		if output, err := jail.Run(ctx, command); err != nil {
			return fmt.Errorf("run %q in the jail: %w; output: %s", command, err, output)
		}
	}
	awkVersion, err := jail.Run(ctx, "awk --version | head -n 1")
	if err != nil {
		return fmt.Errorf("read the awk version in the jail: %w", err)
	}
	if !strings.Contains(awkVersion, "GNU Awk") {
		return fmt.Errorf("expected awk to be GNU awk in the jail, got %q", strings.TrimSpace(awkVersion))
	}
	return nil
}

func (s *TrainingBenchmark) readToolsBaseline(ctx context.Context) (trainingBenchmarkToolsBaseline, error) {
	packages, err := s.packages().inventory(ctx)
	if err != nil {
		return trainingBenchmarkToolsBaseline{}, err
	}
	awk, err := s.awkAlternative(ctx)
	if err != nil {
		return trainingBenchmarkToolsBaseline{}, err
	}
	filter, err := s.runtime.Jail().Run(ctx, "git config --global --get filter.lfs.process 2>/dev/null || true")
	if err != nil {
		return trainingBenchmarkToolsBaseline{}, fmt.Errorf("read the global Git LFS filter in the jail: %w", err)
	}
	return trainingBenchmarkToolsBaseline{
		packages:     packages,
		awk:          awk,
		gitLFSFilter: strings.TrimSpace(filter) != "",
	}, nil
}

func (s *TrainingBenchmark) awkAlternative(ctx context.Context) (alternativeSelection, error) {
	output, err := s.runtime.Jail().Run(ctx, "update-alternatives --query awk")
	if err != nil {
		return alternativeSelection{}, fmt.Errorf("read the awk alternative in the jail: %w", err)
	}
	selection, err := parseAlternativeSelection(output)
	if err != nil {
		return alternativeSelection{}, fmt.Errorf("read the awk alternative in the jail: %w", err)
	}
	return selection, nil
}

// parseAlternativeSelection reads the link group header of `update-alternatives --query`; the
// blocks after the first empty line describe the available alternatives.
func parseAlternativeSelection(output string) (alternativeSelection, error) {
	var selection alternativeSelection
	for line := range strings.SplitSeq(output, "\n") {
		if strings.TrimSpace(line) == "" {
			break
		}
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		switch key {
		case "Status":
			selection.Status = strings.TrimSpace(value)
		case "Value":
			selection.Value = strings.TrimSpace(value)
		}
	}
	if (selection.Status != "auto" && selection.Status != "manual") || !strings.HasPrefix(selection.Value, "/") {
		return alternativeSelection{}, fmt.Errorf("parse alternative status %q and value %q", selection.Status, selection.Value)
	}
	return selection, nil
}

func (s *TrainingBenchmark) restoreSystemTools(ctx context.Context) error {
	jail := s.runtime.Jail()
	var problems []string
	if !s.tools.gitLFSFilter {
		// Git itself may leave together with the packages, so its configuration goes first.
		command := "if command -v git >/dev/null; then git config --global --remove-section filter.lfs 2>/dev/null || true; fi"
		if _, err := jail.Run(ctx, command); err != nil {
			problems = append(problems, fmt.Sprintf("remove the global Git LFS filter: %v", err))
		}
	}
	if err := s.packages().removeAddedSince(ctx, s.tools.packages); err != nil {
		problems = append(problems, err.Error())
	}
	if err := s.restoreAwkAlternative(ctx); err != nil {
		problems = append(problems, err.Error())
	}
	return joinProblems(problems)
}

func (s *TrainingBenchmark) restoreAwkAlternative(ctx context.Context) error {
	command := "update-alternatives --auto awk"
	if s.tools.awk.Status == "manual" {
		command = "update-alternatives --set awk " + framework.ShellQuote(s.tools.awk.Value)
	}
	if _, err := s.runtime.Jail().Run(ctx, command); err != nil {
		return fmt.Errorf("restore the awk alternative in the jail: %w", err)
	}
	current, err := s.awkAlternative(ctx)
	if err != nil {
		return err
	}
	if current != s.tools.awk {
		return fmt.Errorf("expected the awk alternative restored to %s %s, got %s %s",
			s.tools.awk.Status, s.tools.awk.Value, current.Status, current.Value)
	}
	return nil
}

func (s *TrainingBenchmark) installSuiteInPlayMode(ctx context.Context) error {
	if s.platform == nil {
		return fmt.Errorf("benchmark platform is not resolved")
	}
	playConfig, err := renderTrainingBenchmarkPlayConfig(*s.platform, s.paths.installDir())
	if err != nil {
		return err
	}
	jail := s.runtime.Jail()

	if err := s.stopInstaller(ctx); err != nil {
		return fmt.Errorf("stop a previous benchmark installer: %w", err)
	}
	// Play mode refuses a directory that already holds an installation.
	root := framework.ShellQuote(s.paths.root)
	if _, err := jail.Run(ctx, "rm -rf -- "+root+" && install -d -m 0700 -- "+root); err != nil {
		return fmt.Errorf("prepare the benchmark directory %s: %w", s.paths.root, err)
	}

	commit, err := jail.RunWithRetry(ctx, s.paths.cloneCommand(), 3, framework.DefaultRetryDelay)
	if err != nil {
		return fmt.Errorf("clone the benchmark repository at %s: %w", trainingBenchmarkRepoTag, err)
	}
	if strings.TrimSpace(commit) != trainingBenchmarkRepoCommit {
		return fmt.Errorf("expected benchmark repository tag %s at commit %s, got %s",
			trainingBenchmarkRepoTag, trainingBenchmarkRepoCommit, strings.TrimSpace(commit))
	}

	venv := framework.ShellQuote(s.paths.toolsVenv())
	for _, step := range []struct {
		name     string
		command  string
		attempts int
	}{
		{"write the Play configuration", writeJailFileCommand(s.paths.playFile(), playConfig, "0600"), 1},
		{"create the benchmark tools environment", "python3 -m venv --clear " + venv +
			" && timeout 240 " + venv + "/bin/pip install --quiet --upgrade pip", 2},
		{"install the benchmark tools", "cd " + framework.ShellQuote(s.paths.repo()) +
			" && timeout 480 " + venv + "/bin/pip install --quiet ./cli/llmb-run ./cli/llmb-install", 2},
		{"write the installer script", writeJailFileCommand(s.paths.script(), s.paths.installerScript(), "0700"), 1},
	} {
		if output, err := jail.RunWithRetry(ctx, step.command, step.attempts, framework.DefaultRetryDelay); err != nil {
			return fmt.Errorf("%s: %w; output: %s", step.name, err, output)
		}
	}

	// The installer may be running even when its start is not confirmed.
	s.installerStarted = true
	defer s.saveInstallArtifacts(ctx)
	if _, err := jail.Run(ctx, s.paths.startCommand()); err != nil {
		return fmt.Errorf("start the benchmark installer: %w", err)
	}
	if err := s.waitForInstaller(ctx); err != nil {
		return err
	}
	s.installerStarted = false
	return nil
}

func (p trainingBenchmarkPaths) cloneCommand() string {
	repo := framework.ShellQuote(p.repo())
	return "rm -rf -- " + repo +
		" && timeout 300 git -c advice.detachedHead=false clone --quiet --depth 1 --branch " +
		framework.ShellQuote(trainingBenchmarkRepoTag) + " " + framework.ShellQuote(trainingBenchmarkRepoURL) + " " + repo +
		" && git -C " + repo + " rev-parse HEAD"
}

func renderTrainingBenchmarkPlayConfig(platform trainingBenchmarkPlatform, installDir string) (string, error) {
	rendered, err := yaml.Marshal(trainingBenchmarkPlayConfig{
		VenvType:    "venv",
		InstallPath: installDir,
		Slurm: trainingBenchmarkPlaySlurm{
			Account:          trainingBenchmarkAccount,
			GPUPartition:     trainingBenchmarkPartition,
			CPUPartition:     trainingBenchmarkPartition,
			GPUPartitionGRES: &platform.GPUsPerNode,
		},
		GPUType:           platform.GPUType,
		NodeArchitecture:  platform.Architecture,
		InstallMethod:     "local",
		SelectedWorkloads: []string{trainingBenchmarkWorkload},
		EnvironmentVars:   map[string]string{"RUN_CONF_IMAGE": trainingBenchmarkImage},
	})
	if err != nil {
		return "", fmt.Errorf("render the benchmark Play configuration: %w", err)
	}
	return string(rendered), nil
}

func writeJailFileCommand(file, content, mode string) string {
	quoted := framework.ShellQuote(file)
	return "umask 077 && printf '%s' " + framework.ShellQuote(base64.StdEncoding.EncodeToString([]byte(content))) +
		" | base64 --decode > " + quoted + " && chmod " + mode + " " + quoted
}

func (s *TrainingBenchmark) waitForInstaller(ctx context.Context) error {
	err := s.runtime.WaitFor(ctx, "benchmark suite installation", trainingBenchmarkInstallTimeout, trainingBenchmarkInstallPoll,
		func(waitCtx context.Context) (bool, error) {
			output, err := s.runtime.Jail().Run(waitCtx, s.paths.statusCommand())
			if err != nil {
				return false, err
			}
			return trainingBenchmarkInstallerOutcome(output)
		})
	if err != nil {
		return fmt.Errorf("%w; installer log tail:\n%s", err, s.installLogTail(ctx))
	}
	return nil
}

// trainingBenchmarkInstallerOutcome reports whether the installer has succeeded. A failed, lost
// or unreachable installer cannot recover, so it stops the wait.
func trainingBenchmarkInstallerOutcome(statusOutput string) (bool, error) {
	status := parseKeyValues(statusOutput)
	if raw, exited := status["exit"]; exited {
		code, err := strconv.Atoi(raw)
		if err != nil {
			return false, fmt.Errorf("parse benchmark installer exit code %q", raw)
		}
		if code != 0 {
			return false, &framework.PermanentError{Err: fmt.Errorf("benchmark installer exited with code %d", code)}
		}
		return true, nil
	}

	host, node := status["host"], status["node"]
	switch {
	case node == "":
		return false, fmt.Errorf("parse benchmark installer status %q", strings.TrimSpace(statusOutput))
	case host == "":
		return false, &framework.PermanentError{Err: errors.New("benchmark installer state files are missing")}
	case host != node:
		return false, &framework.PermanentError{Err: fmt.Errorf(
			"benchmark installer was started on login node %s, but commands now reach %s", host, node)}
	case status["alive"] == "yes":
		return false, nil
	case status["alive"] == "no":
		return false, &framework.PermanentError{Err: fmt.Errorf("benchmark installer on %s is gone without an exit code", host)}
	default:
		return false, fmt.Errorf("parse benchmark installer status %q", strings.TrimSpace(statusOutput))
	}
}

func (s *TrainingBenchmark) stopInstaller(ctx context.Context) error {
	if output, err := s.runtime.Jail().Run(ctx, s.paths.stopCommand()); err != nil {
		return fmt.Errorf("stop the benchmark installer in %s: %w; output: %s", s.paths.root, err, output)
	}
	return nil
}

func (s *TrainingBenchmark) installLogTail(ctx context.Context) string {
	tailCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	tail, err := s.runtime.Jail().Run(tailCtx, "tail -n 100 "+framework.ShellQuote(s.paths.log())+" 2>&1 || true")
	if err != nil {
		return fmt.Sprintf("read %s: %v", s.paths.log(), err)
	}
	return strings.TrimSpace(tail)
}

// saveInstallArtifacts keeps the installer log and the configurations with the scenario. They hold
// no secrets: the installation is anonymous.
func (s *TrainingBenchmark) saveInstallArtifacts(ctx context.Context) {
	artifacts, ok := framework.ScenarioArtifacts(ctx)
	if !ok {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()

	files := []string{s.paths.log(), s.paths.playFile(), s.paths.clusterConfig()}
	jail := s.runtime.Jail()
	copyCommand := "for file in " + framework.ShellJoin(files...) +
		`; do if [ -e "$file" ]; then cp -f -- "$file" ` + framework.ShellQuote(artifacts.JailDir) + `/; fi; done`
	if _, err := jail.Run(saveCtx, copyCommand); err != nil {
		s.runtime.Logf("Training benchmark: save installation artifacts to %s: %v", artifacts.JailDir, err)
	}
	for _, file := range files {
		content, err := jail.Run(saveCtx, fmt.Sprintf("tail -c %d %s 2>/dev/null || true", trainingBenchmarkArtifactLimit, framework.ShellQuote(file)))
		if err == nil && content != "" {
			err = artifacts.WriteRunnerFile(path.Base(file), content)
		}
		if err != nil {
			s.runtime.Logf("Training benchmark: save installation artifact %s: %v", file, err)
		}
	}
}

func (s *TrainingBenchmark) installedSuiteListsTheWorkload(ctx context.Context) error {
	jail := s.runtime.Jail()
	// llmb-run reads the installation from the working directory.
	command := "source " + framework.ShellQuote(s.paths.toolsVenv()+"/bin/activate") +
		" && cd " + framework.ShellQuote(s.paths.installDir()) + " && llmb-run list 2>&1"
	output, err := jail.Run(ctx, command)
	if err != nil {
		return fmt.Errorf("list the installed benchmark workloads: %w; output: %s", err, output)
	}
	if !trainingBenchmarkWorkloadListed(output) {
		return fmt.Errorf("expected workload %s in the llmb-run list, got:\n%s", trainingBenchmarkWorkload, strings.TrimSpace(output))
	}

	for _, check := range []struct {
		test string
		path string
		what string
	}{
		{"-s", path.Join(s.paths.installDir(), "images", trainingBenchmarkImageFile), "imported container image"},
		{"-d", path.Join(s.paths.installDir(), "workloads", trainingBenchmarkWorkload), "workload directory"},
		{"-x", s.paths.timingParser(), "executable timing parser"},
	} {
		if _, err := jail.Run(ctx, "test "+check.test+" "+framework.ShellQuote(check.path)); err != nil {
			return fmt.Errorf("expected %s at %s: %w", check.what, check.path, err)
		}
	}
	return nil
}

// trainingBenchmarkWorkloadListed reports whether `llmb-run list` printed the workload as one of
// the installed workloads, each of which heads its own block as "<workload>:".
func trainingBenchmarkWorkloadListed(output string) bool {
	for line := range strings.SplitSeq(output, "\n") {
		if strings.TrimSpace(line) == trainingBenchmarkWorkload+":" {
			return true
		}
	}
	return false
}

func (s *TrainingBenchmark) clusterConfigurationMatchesTheCluster(ctx context.Context) error {
	if s.platform == nil {
		return fmt.Errorf("benchmark platform is not resolved")
	}
	jail := s.runtime.Jail()
	clusterConfig := s.paths.clusterConfig()
	raw, err := jail.Run(ctx, "cat "+framework.ShellQuote(clusterConfig))
	if err != nil {
		return fmt.Errorf("read %s: %w", clusterConfig, err)
	}
	var config trainingBenchmarkClusterConfig
	if err := yaml.Unmarshal([]byte(raw), &config); err != nil {
		return fmt.Errorf("parse %s: %w", clusterConfig, err)
	}
	if err := joinProblems(config.problems(*s.platform, s.paths.installDir())); err != nil {
		return fmt.Errorf("validate %s: %w; content:\n%s", clusterConfig, err, strings.TrimSpace(raw))
	}

	python := path.Join(config.Workloads.Config[trainingBenchmarkWorkload].VenvPath, "bin", "python3")
	if _, err := jail.Run(ctx, "test -x "+framework.ShellQuote(python)); err != nil {
		return fmt.Errorf("expected the workload Python environment at %s: %w", python, err)
	}
	return nil
}

// problems lists every difference between the configuration and the values the scenario installed with.
func (c trainingBenchmarkClusterConfig) problems(platform trainingBenchmarkPlatform, installDir string) []string {
	var problems []string
	expect := func(field, want, got string) {
		if got != want {
			problems = append(problems, fmt.Sprintf("%s is %q, want %q", field, got, want))
		}
	}
	gres := func(value *int) string {
		if value == nil {
			return "null"
		}
		return strconv.Itoa(*value)
	}

	expect("llmb_install", installDir, c.InstallPath)
	expect("gpu_type", platform.GPUType, c.GPUType)
	expect("install.venv_type", "venv", c.Install.VenvType)
	expect("install.method", "local", c.Install.Method)
	expect("install.node_architecture", platform.Architecture, c.Install.NodeArchitecture)
	expect("environment.RUN_CONF_IMAGE", trainingBenchmarkImage, c.Environment["RUN_CONF_IMAGE"])
	expect("slurm.account", trainingBenchmarkAccount, c.Slurm.Account)
	expect("slurm.gpu.partition", trainingBenchmarkPartition, c.Slurm.GPU.Partition)
	expect("slurm.gpu.gres", strconv.Itoa(platform.GPUsPerNode), gres(c.Slurm.GPU.GRES))
	expect("slurm.cpu.partition", trainingBenchmarkPartition, c.Slurm.CPU.Partition)
	expect("slurm.cpu.gres", "null", gres(c.Slurm.CPU.GRES))
	if !slices.Contains(c.Workloads.Installed, trainingBenchmarkWorkload) {
		problems = append(problems, fmt.Sprintf("workloads.installed is %q, want it to contain %q", c.Workloads.Installed, trainingBenchmarkWorkload))
	}
	venvs := installDir + "/venvs/"
	if venv := c.Workloads.Config[trainingBenchmarkWorkload].VenvPath; !strings.HasPrefix(venv, venvs) {
		problems = append(problems, fmt.Sprintf("workloads.config.%s.venv_path is %q, want a path under %s", trainingBenchmarkWorkload, venv, venvs))
	}
	return problems
}
