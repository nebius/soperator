package sharedsteps

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/cucumber/godog"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

const (
	// Small mirrored image; Docker lifecycle only needs sh/sleep and storage population.
	dockerLifecycleImage = "cr.nebius.cloud/soperator/busybox"

	dockerHostJailRoot = "/mnt/jail"

	dockerJobStartTimeout      = 5 * time.Minute
	dockerProbeTimeout         = 5 * time.Minute
	dockerJobCancelTimeout     = 3 * time.Minute
	dockerContainerStopTimeout = 3 * time.Minute
	dockerGPUSmokeTimeout      = 10 * time.Minute
	dockerSSHSmokeTimeout      = 10 * time.Minute
	dockerSrunSubmitTimeout    = 2 * time.Minute

	// srun is already blocking in the background, so a short interval only shortens the step.
	dockerSrunSubmitPollInterval = 2 * time.Second

	dockerSrunTasksPerWorker = 2

	dockerSSHKeyName    = "soperator_e2e_docker_ssh"
	dockerSSHKeyComment = "soperator-e2e-docker-ssh"
	dockerWorkerSSHOK   = "WORKER_SSH_DOCKER_OK"
)

type DockerContainers struct {
	info     *framework.ClusterInfo
	runtime  framework.Runtime
	slurm    *framework.SlurmClient
	kubectl  *framework.KubectlClient
	selector *framework.WorkerSelector
	workers  []framework.WorkerInfo
	job      framework.SbatchJob

	containerNamePrefix string
	connectionWorker    framework.WorkerInfo
	tasksPerWorker      int

	srunCancel context.CancelFunc
	srunDone   <-chan struct{}

	loginSSHContainerName string
	loginJailSubMounts    []framework.JailSubMountInfo
	dockerSSHIdentitySet  bool
	loginSSHOutput        string
	workerSSHOutput       string
}

func NewDockerContainers(
	info *framework.ClusterInfo,
	runtime framework.Runtime,
	slurm *framework.SlurmClient,
	kubectl *framework.KubectlClient,
	selector *framework.WorkerSelector,
) *DockerContainers {
	return &DockerContainers{
		info:     info,
		runtime:  runtime,
		slurm:    slurm,
		kubectl:  kubectl,
		selector: selector,
	}
}

func (s *DockerContainers) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Step(`^login Docker is enabled$`, s.loginDockerIsEnabled)
	sc.Step(`^a Docker SSH test user exists$`, s.aDockerSSHTestUserExists)
	sc.Step(`^the user runs Docker lifecycle commands over SSH on the login node$`, s.theUserRunsDockerLifecycleCommandsOverSSHOnTheLoginNode)
	sc.Step(`^Docker uses the login proxy, image storage, and the user's cgroup$`, s.dockerUsesTheLoginProxyImageStorageAndTheUsersCgroup)
	sc.Step(`^the user runs a Docker container over SSH on a (CPU|GPU) worker node$`, s.theUserRunsADockerContainerOverSSHOnAWorkerNode)
	sc.Step(`^the Docker container succeeds over worker SSH$`, s.theDockerContainerSucceedsOverWorkerSSH)
	sc.Step(`^a long-running Docker container job is submitted on two (CPU|GPU) workers$`, s.aLongRunningDockerContainerJobIsSubmittedOnTwoWorkers)
	sc.Step(`^a long-running Docker container job with several tasks per worker is launched directly from the login node on two (CPU|GPU) workers$`, s.aLongRunningDockerContainerJobIsLaunchedDirectlyFromTheLoginNode)
	sc.Step(`^the Docker container job is running$`, s.theDockerContainerJobIsRunning)
	sc.Step(`^Docker image and runtime storage is populated on a worker$`, s.dockerImageAndRuntimeStorageIsPopulatedOnAWorker)
	sc.Step(`^every Docker container from the job uses the Slurm job cgroup$`, s.everyDockerContainerFromTheJobUsesTheSlurmJobCgroup)
	sc.Step(`^Docker containers from the job are running on selected workers$`, s.dockerContainersFromTheJobAreRunningOnSelectedWorkers)
	sc.Step(`^the Docker container job is cancelled$`, s.theDockerContainerJobIsCancelled)
	sc.Step(`^Docker containers from the job are stopped explicitly$`, s.dockerContainersFromTheJobAreStoppedExplicitly)
	sc.Step(`^Docker containers from the job are no longer running$`, s.dockerContainersFromTheJobAreNoLongerRunning)
	sc.Step(`^a Docker GPU smoke job is submitted on one GPU worker$`, s.aDockerGPUSmokeJobIsSubmittedOnOneGPUWorker)
	sc.Step(`^the Docker GPU smoke job succeeds and reports visible GPUs$`, s.theDockerGPUSmokeJobSucceedsAndReportsVisibleGPUs)
}

func (s *DockerContainers) CleanupAndReset(ctx context.Context) {
	if s.loginSSHContainerName != "" {
		cleanupCommand := fmt.Sprintf(
			"docker rm -f %s >/dev/null 2>&1 || true",
			framework.ShellQuote(s.loginSSHContainerName),
		)
		if _, cleanupErr := s.runtime.Jail().Run(ctx, cleanupCommand); cleanupErr != nil {
			reportCleanupErrorf(ctx, s.runtime, "remove login Docker container: %w", cleanupErr)
		}
	}
	if s.dockerSSHIdentitySet {
		if cleanupErr := removeSSHTestIdentity(
			ctx,
			s.runtime,
			dockerSSHUserName,
			dockerSSHKeyName,
			dockerSSHKeyComment,
		); cleanupErr != nil {
			reportCleanupErrorf(ctx, s.runtime, "remove Docker SSH identity: %w", cleanupErr)
		}
	}
	if !framework.HasWorkerReservation(ctx) {
		if cleanupErr := s.requestCurrentJobCancellation(ctx); cleanupErr != nil {
			reportCleanupErrorf(ctx, s.runtime, "cancel Docker job: %w", cleanupErr)
		}
	}
	if s.srunCancel != nil {
		s.srunCancel()
	}
	if s.srunDone != nil {
		settleCtx, cancel := context.WithTimeout(ctx, dockerJobCancelTimeout)
		select {
		case <-s.srunDone:
		case <-settleCtx.Done():
			reportCleanupErrorf(ctx, s.runtime, "settle Docker srun: %w", settleCtx.Err())
		}
		cancel()
	}
	if framework.HasWorkerReservation(ctx) && s.containerNamePrefix != "" {
		if err := framework.DrainWorkerReservation(ctx); err != nil {
			reportCleanupErrorf(ctx, s.runtime, "drain Docker jobs before container removal: %w", err)
		}
	}
	if !framework.HasWorkerReservation(ctx) {
		if cleanupErr := s.waitForCurrentJobGone(ctx); cleanupErr != nil {
			reportCleanupErrorf(ctx, s.runtime, "wait for Docker job to finish: %w", cleanupErr)
		}
	}
	s.stopContainersByNamePrefix(ctx)
	s.removeContainersByNamePrefix(ctx)
	s.srunCancel, s.srunDone = nil, nil
	s.tasksPerWorker = 0
	s.workers = nil
	s.job = framework.SbatchJob{}
	s.containerNamePrefix = ""
	s.connectionWorker = framework.WorkerInfo{}
	s.loginSSHContainerName = ""
	s.loginJailSubMounts = nil
	s.dockerSSHIdentitySet = false
	s.loginSSHOutput = ""
	s.workerSSHOutput = ""
}

func (s *DockerContainers) loginDockerIsEnabled(ctx context.Context) error {
	cluster, err := s.kubectl.SlurmCluster(ctx, s.info.SlurmClusterName)
	if err != nil {
		return err
	}
	if !cluster.LoginDockerEnabled {
		s.runtime.Logf("login Docker is disabled, skipping scenario")
		return godog.ErrSkip
	}
	s.loginJailSubMounts = cluster.LoginJailSubMounts

	return nil
}

func (s *DockerContainers) aDockerSSHTestUserExists(ctx context.Context) error {
	if err := ensureSSHTestUser(ctx, s.runtime, dockerSSHUserName); err != nil {
		return err
	}

	s.dockerSSHIdentitySet = true
	return ensureSSHTestIdentity(
		ctx,
		s.runtime,
		dockerSSHUserName,
		dockerSSHKeyName,
		dockerSSHKeyComment,
	)
}

func (s *DockerContainers) theUserRunsDockerLifecycleCommandsOverSSHOnTheLoginNode(ctx context.Context) error {
	s.loginSSHContainerName = fmt.Sprintf("soperator-e2e-login-docker-%d", time.Now().UnixNano())
	remoteCommand := fmt.Sprintf(`
set -euo pipefail
name=%s
image=%s
cleanup() {
    docker rm -f "${name}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

echo "DOCKER_ROOT=$(docker info --format '{{.DockerRootDir}}')"
if docker -H unix:///run/soperator-dockerd.sock version >/dev/null 2>&1; then
    echo "private Docker socket is accessible" >&2
    exit 1
fi

uid=$(id -u)
echo "EXPECTED_SESSION_CGROUP=/users/user-${uid}/sessions"
echo "SESSION_CGROUP=$(sed -n 's/^0:://p' /proc/self/cgroup)"

docker run -d \
    --name "${name}" \
    --cgroup-parent=/escape \
    "${image}" sleep 300 >/dev/null
container_pid=$(docker inspect --format '{{.State.Pid}}' "${name}")
echo "EXPECTED_USER_CGROUP=/users/user-${uid}/docker/"
echo "CONTAINER_CGROUP=$(sed -n 's/^0:://p' "/proc/${container_pid}/cgroup")"

docker exec "${name}" true
`, framework.ShellQuote(s.loginSSHContainerName), framework.ShellQuote(dockerLifecycleImage))

	output, err := s.runLoginDockerSSHCommand(ctx, remoteCommand)
	if err != nil {
		return fmt.Errorf("run Docker lifecycle over login SSH: %w", err)
	}
	s.loginSSHOutput = output
	return nil
}

func (s *DockerContainers) dockerUsesTheLoginProxyImageStorageAndTheUsersCgroup() error {
	rawRoot := parseKeyValueLine(s.loginSSHOutput, "DOCKER_ROOT")
	root, err := dockerJailVisiblePath(rawRoot)
	if err != nil {
		return fmt.Errorf("validate login Docker root %q: %w; output: %s", rawRoot, err, strings.TrimSpace(s.loginSSHOutput))
	}
	if _, err := writableJailSubMountContaining(root, s.loginJailSubMounts); err != nil {
		return fmt.Errorf(
			"validate login Docker root: raw=%q normalized=%q: %w; output: %s",
			rawRoot,
			root,
			err,
			strings.TrimSpace(s.loginSSHOutput),
		)
	}

	expectedSessionCgroup := parseKeyValueLine(s.loginSSHOutput, "EXPECTED_SESSION_CGROUP")
	sessionCgroup := parseKeyValueLine(s.loginSSHOutput, "SESSION_CGROUP")
	if expectedSessionCgroup == "" || !strings.HasSuffix(sessionCgroup, expectedSessionCgroup) {
		return fmt.Errorf(
			"login Docker SSH session cgroup %q does not end with %q; output: %s",
			sessionCgroup,
			expectedSessionCgroup,
			strings.TrimSpace(s.loginSSHOutput),
		)
	}

	expectedCgroup := parseKeyValueLine(s.loginSSHOutput, "EXPECTED_USER_CGROUP")
	containerCgroup := parseKeyValueLine(s.loginSSHOutput, "CONTAINER_CGROUP")
	if expectedCgroup == "" || !strings.Contains(containerCgroup, expectedCgroup) {
		return fmt.Errorf(
			"login Docker container cgroup %q does not contain per-user parent %q; output: %s",
			containerCgroup,
			expectedCgroup,
			strings.TrimSpace(s.loginSSHOutput),
		)
	}

	return nil
}

func (s *DockerContainers) runLoginDockerSSHCommand(ctx context.Context, remoteCommand string) (string, error) {
	return runSSHCommand(
		ctx,
		s.runtime,
		dockerSSHUserName,
		dockerSSHKeyName,
		"localhost",
		dockerSSHSmokeTimeout,
		remoteCommand,
	)
}

func (s *DockerContainers) theUserRunsADockerContainerOverSSHOnAWorkerNode(ctx context.Context, workerType string) error {
	workers, err := s.pickWorkers(ctx, workerType, 1)
	if err != nil {
		return framework.SkipIfInsufficientWorkers(s.runtime, err)
	}
	worker := workers[0]
	if err := waitForSSHTestUserInGroupOnWorker(ctx, s.runtime, dockerSSHUserName, "docker", worker); err != nil {
		return err
	}

	remoteCommand := fmt.Sprintf(
		"docker run --rm %s echo %s",
		framework.ShellQuote(dockerLifecycleImage),
		framework.ShellQuote(dockerWorkerSSHOK),
	)
	output, err := runSSHCommand(
		ctx,
		s.runtime,
		dockerSSHUserName,
		dockerSSHKeyName,
		worker.Name,
		dockerSSHSmokeTimeout,
		remoteCommand,
	)
	if err != nil {
		return fmt.Errorf("run Docker container over SSH on worker %s: %w", worker.Name, err)
	}
	s.workerSSHOutput = output
	return nil
}

func (s *DockerContainers) theDockerContainerSucceedsOverWorkerSSH() error {
	if !strings.Contains(s.workerSSHOutput, dockerWorkerSSHOK) {
		return fmt.Errorf(
			"Docker worker SSH output does not contain %q: %s",
			dockerWorkerSSHOK,
			strings.TrimSpace(s.workerSSHOutput),
		)
	}

	return nil
}

func (s *DockerContainers) aLongRunningDockerContainerJobIsSubmittedOnTwoWorkers(ctx context.Context, workerType string) error {
	if err := s.selectJobWorkers(ctx, workerType, 2); err != nil {
		return err
	}

	jobName := fmt.Sprintf("e2e-docker-containers-%d", time.Now().UnixNano())
	s.job = framework.SbatchJob{JobName: jobName}
	s.containerNamePrefix = jobName + "-"
	s.tasksPerWorker = 1
	wrap := fmt.Sprintf("srun docker run --rm --name %s${SLURM_JOB_ID}-${SLURM_NODEID} %s sh -c %s",
		framework.ShellQuote(s.containerNamePrefix),
		framework.ShellQuote(dockerLifecycleImage),
		framework.ShellQuote(containerLifecycleCommand),
	)
	job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName:      jobName,
		Nodes:        2,
		Nodelist:     framework.WorkerNames(s.workers),
		TasksPerNode: 1,
		Wrap:         wrap,
	})
	if !job.IsZero() {
		s.job = job
	}
	if err != nil {
		return err
	}
	s.runtime.Logf("Docker containers: selected workers=%s job_id=%s stdout=%s stderr=%s",
		strings.Join(framework.WorkerNames(s.workers), ","), job.ID, job.StdoutPath, job.StderrPath)
	return nil
}

// The job is a bare srun from the login node, so its tasks get only the
// environment Slurm gives each of them, not one inherited from a batch shell.
func (s *DockerContainers) aLongRunningDockerContainerJobIsLaunchedDirectlyFromTheLoginNode(ctx context.Context, workerType string) error {
	if err := s.selectJobWorkers(ctx, workerType, 2); err != nil {
		return err
	}
	s.tasksPerWorker = dockerSrunTasksPerWorker

	outputDir := framework.AcceptanceJobOutputDir
	if artifacts, ok := framework.ScenarioArtifacts(ctx); ok && artifacts.JailDir != "" {
		outputDir = artifacts.JailDir
	}
	if _, err := s.runtime.Jail().Run(ctx, "mkdir -p "+framework.ShellQuote(outputDir)); err != nil {
		return fmt.Errorf("prepare Docker srun output directory %s: %w", outputDir, err)
	}

	jobName := fmt.Sprintf("e2e-docker-srun-%d", time.Now().UnixNano())
	stdoutPath := path.Join(outputDir, jobName+".out")
	stderrPath := path.Join(outputDir, jobName+".err")
	options := framework.SlurmCommandOptions{
		Args: []string{
			"--job-name=" + jobName,
			fmt.Sprintf("--ntasks-per-node=%d", s.tasksPerWorker),
			"--output=" + stdoutPath,
			"--error=" + stderrPath,
		},
		Nodes:    len(s.workers),
		Nodelist: framework.WorkerNames(s.workers),
	}

	s.job = framework.SbatchJob{JobName: jobName, StdoutPath: stdoutPath, StderrPath: stderrPath}
	// Container ownership must be known even if the job ID is never observed.
	s.containerNamePrefix = jobName + "-"

	// srun blocks until the job ends, so it outlives this step and is stopped in cleanup.
	srunCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.srunCancel = cancel
	exited := make(chan struct{})
	s.srunDone = exited
	var exitErr error
	task := dockerSrunTaskCommand(s.containerNamePrefix)
	go func() {
		defer close(exited)
		output, srunErr := s.slurm.RunSlurm(srunCtx, "srun", options, "sh", "-c", task)
		exitErr = fmt.Errorf("srun exited before its job was queued: %v; output: %s", srunErr, strings.TrimSpace(output))
	}()

	err := s.runtime.WaitFor(ctx, "Docker srun job "+jobName+" in the queue", dockerSrunSubmitTimeout, dockerSrunSubmitPollInterval,
		func(waitCtx context.Context) (bool, error) {
			select {
			case <-exited:
				return false, exitErr
			default:
			}
			output, queryErr := s.runtime.Jail().RunWithDefaultRetry(waitCtx,
				"squeue -h --name="+framework.ShellQuote(jobName)+" -o '%i'")
			if queryErr != nil {
				return false, queryErr
			}
			jobID := strings.TrimSpace(output)
			if jobID == "" {
				return false, nil
			}
			if strings.ContainsAny(jobID, " \t\n") {
				return false, fmt.Errorf("expected one job named %s, got %q", jobName, jobID)
			}
			s.job.ID = jobID
			return true, nil
		})
	if err != nil {
		return err
	}
	s.runtime.Logf("Docker containers: direct srun selected workers=%s tasks_per_worker=%d job_id=%s stdout=%s stderr=%s",
		strings.Join(framework.WorkerNames(s.workers), ","), s.tasksPerWorker, s.job.ID, stdoutPath, stderrPath)
	return nil
}

// Runs inside each task so that the Slurm variables expand per task.
func dockerSrunTaskCommand(prefix string) string {
	return fmt.Sprintf(
		`exec docker run --rm --name %s"${SLURM_NODEID}-${SLURM_LOCALID}" %s sh -c %s`,
		framework.ShellQuote(prefix), framework.ShellQuote(dockerLifecycleImage),
		framework.ShellQuote(containerLifecycleCommand),
	)
}

func (s *DockerContainers) selectJobWorkers(ctx context.Context, workerType string, count int) error {
	workers, err := s.pickWorkers(ctx, workerType, count)
	if err != nil {
		return framework.SkipIfInsufficientWorkers(s.runtime, err)
	}
	s.workers = workers
	s.connectionWorker = workers[0]
	return nil
}

func (s *DockerContainers) pickWorkers(ctx context.Context, workerType string, count int) ([]framework.WorkerInfo, error) {
	return selectDockerWorkers(ctx, s.selector, workerType, count)
}

func (s *DockerContainers) theDockerContainerJobIsRunning(ctx context.Context) error {
	if s.job.IsZero() {
		return fmt.Errorf("Docker job ID is empty")
	}
	return framework.AnnotateWithJobLog(ctx, s.runtime, s.slurm, s.job,
		s.slurm.WaitForJobRunning(ctx, s.job.ID, dockerJobStartTimeout))
}

func (s *DockerContainers) dockerImageAndRuntimeStorageIsPopulatedOnAWorker(ctx context.Context) error {
	return s.dockerStorageIsPopulatedOnAWorker(ctx, "runtime", s.dockerContainerRuntimePaths, runtimePathsUnder)
}

func (s *DockerContainers) dockerStorageIsPopulatedOnAWorker(
	ctx context.Context,
	pathKind string,
	containerStoragePaths func(context.Context, framework.WorkerInfo, string) (string, error),
	storagePathsUnder func(string, string) bool,
) error {
	if s.connectionWorker.Name == "" {
		return fmt.Errorf("Docker connection worker is not selected")
	}
	nodeSet, err := nodeSetForWorker(ctx, s.kubectl, s.info.SlurmClusterName, s.connectionWorker)
	if err != nil {
		return err
	}

	err = framework.WaitForWithJobAlive(ctx, s.runtime, s.slurm, s.job, "Docker image and runtime storage on local disk",
		dockerProbeTimeout, framework.DefaultPollInterval, func(waitCtx context.Context) (bool, error) {
			rawRootDir, err := s.dockerRootDir(waitCtx, s.connectionWorker)
			if err != nil {
				return false, err
			}
			rootDir, err := dockerJailVisiblePath(rawRootDir)
			if err != nil {
				return false, fmt.Errorf("validate Docker root on worker %s: %w", s.connectionWorker.Name, err)
			}
			mount, err := writableJailSubMountContaining(rootDir, nodeSet.JailSubMounts)
			if err != nil {
				return false, fmt.Errorf(
					"validate Docker root on worker %s in NodeSet %s: raw=%q normalized=%q: %w",
					s.connectionWorker.Name,
					nodeSet.Name,
					rawRootDir,
					rootDir,
					err,
				)
			}

			imageID, err := s.dockerImageID(waitCtx, s.connectionWorker, dockerLifecycleImage)
			if err != nil {
				return false, err
			}
			if imageID == "" {
				return false, nil
			}

			containerIDs, err := s.dockerContainerIDsByNamePrefix(waitCtx, s.connectionWorker)
			if err != nil {
				return false, err
			}
			for containerID := range containerIDs {
				paths, err := containerStoragePaths(waitCtx, s.connectionWorker, containerID)
				if err != nil {
					return false, err
				}
				if paths == "" {
					return false, nil
				}
				if !storagePathsUnder(paths, rootDir) {
					return false, fmt.Errorf(
						"expected Docker %s paths under normalized root %s on mount %s; raw root=%q; got:\n%s",
						pathKind,
						rootDir,
						mount.MountPath,
						rawRootDir,
						paths,
					)
				}

				return true, nil
			}
			return false, nil
		})
	return framework.AnnotateWithJobLog(ctx, s.runtime, s.slurm, s.job, err)
}

func (s *DockerContainers) everyDockerContainerFromTheJobUsesTheSlurmJobCgroup(ctx context.Context) error {
	if len(s.workers) == 0 {
		return fmt.Errorf("Docker workers are not selected")
	}
	if s.job.IsZero() {
		return fmt.Errorf("Docker job ID is empty")
	}

	err := framework.WaitForWithJobAlive(ctx, s.runtime, s.slurm, s.job, "Docker containers in Slurm job cgroup",
		dockerProbeTimeout, framework.DefaultPollInterval, func(waitCtx context.Context) (bool, error) {
			for _, worker := range s.workers {
				ready, err := s.workerContainersUseJobCgroup(waitCtx, worker)
				if err != nil || !ready {
					return false, err
				}
			}
			return true, nil
		})
	return framework.AnnotateWithJobLog(ctx, s.runtime, s.slurm, s.job, err)
}

func (s *DockerContainers) workerContainersUseJobCgroup(ctx context.Context, worker framework.WorkerInfo) (ready bool, err error) {
	containerIDs, err := s.dockerContainerIDsByNamePrefix(ctx, worker)
	if err != nil {
		return false, err
	}
	if len(containerIDs) < s.tasksPerWorker {
		return false, nil
	}
	for containerID := range containerIDs {
		cgroupParent, err := s.dockerContainerCgroupParent(ctx, worker, containerID)
		if err != nil {
			return false, err
		}
		if !slurmCgroupParentBelongsToJob(cgroupParent, s.job.ID) {
			// The parent is fixed when the container is created, so polling cannot fix it.
			return false, &framework.PermanentError{Err: fmt.Errorf(
				"expected Docker cgroup parent for Slurm job %s on worker %s container %s, got %q",
				s.job.ID,
				worker.Name,
				containerID,
				cgroupParent,
			)}
		}
	}
	return true, nil
}

func (s *DockerContainers) dockerContainersFromTheJobAreRunningOnSelectedWorkers(ctx context.Context) error {
	err := framework.WaitForWithJobAlive(ctx, s.runtime, s.slurm, s.job, "Docker containers running on selected workers",
		dockerProbeTimeout, framework.DefaultPollInterval, func(waitCtx context.Context) (bool, error) {
			for _, worker := range s.workers {
				currentIDs, err := s.dockerContainerIDsByNamePrefix(waitCtx, worker)
				if err != nil {
					return false, err
				}
				if len(currentIDs) < s.tasksPerWorker {
					return false, nil
				}
			}
			return true, nil
		})
	return framework.AnnotateWithJobLog(ctx, s.runtime, s.slurm, s.job, err)
}

func (s *DockerContainers) theDockerContainerJobIsCancelled(ctx context.Context) error {
	return s.requestCurrentJobCancellation(ctx)
}

func (s *DockerContainers) dockerContainersFromTheJobAreStoppedExplicitly(ctx context.Context) error {
	s.stopContainersByNamePrefix(ctx)
	return nil
}

func (s *DockerContainers) dockerContainersFromTheJobAreNoLongerRunning(ctx context.Context) error {
	if err := s.waitForTrackedContainersGone(ctx, dockerContainerStopTimeout); err != nil {
		return err
	}
	return s.waitForCurrentJobGone(ctx)
}

func (s *DockerContainers) aDockerGPUSmokeJobIsSubmittedOnOneGPUWorker(ctx context.Context) error {
	// Future option: omit --nodelist and discover the allocated worker after
	// submission, letting Slurm avoid busy nodes before Docker log collection.
	if err := s.selectJobWorkers(ctx, "GPU", 1); err != nil {
		return err
	}

	jobName := fmt.Sprintf("e2e-docker-gpu-smoke-%d", time.Now().UnixNano())
	s.job = framework.SbatchJob{JobName: jobName}
	s.containerNamePrefix = jobName + "-"
	wrap := fmt.Sprintf("srun docker run --name %s${SLURM_JOB_ID}-${SLURM_NODEID} --gpus=all -e NVIDIA_DRIVER_CAPABILITIES=utility %s nvidia-smi -L",
		framework.ShellQuote(s.containerNamePrefix),
		framework.ShellQuote(imagesForRun(ctx).docker),
	)
	job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName:      jobName,
		Nodes:        1,
		Nodelist:     framework.WorkerNames(s.workers),
		GPUsPerNode:  1,
		TasksPerNode: 1,
		Wrap:         wrap,
	})
	if !job.IsZero() {
		s.job = job
	}
	if err != nil {
		return err
	}
	s.runtime.Logf("Docker GPU smoke: selected worker=%s job_id=%s stdout=%s stderr=%s",
		s.connectionWorker.Name, job.ID, job.StdoutPath, job.StderrPath)
	return nil
}

func (s *DockerContainers) theDockerGPUSmokeJobSucceedsAndReportsVisibleGPUs(ctx context.Context) error {
	if s.job.IsZero() {
		return fmt.Errorf("Docker GPU smoke job ID is empty")
	}
	job := s.job
	// A sacct-only wait would let us read Docker logs earlier, but it can hide
	// Slurm cleanup time and transfer resource-release waits to later scenarios.
	if err := framework.WaitForJobSucceeded(ctx, s.runtime, s.slurm, job, dockerGPUSmokeTimeout); err != nil {
		return err
	}
	logs, err := s.dockerContainerLogsByNamePrefix(ctx, s.connectionWorker)
	if err != nil {
		return err
	}
	if err := assertGPUListing(logs, fmt.Sprintf("Docker container logs on %s", s.connectionWorker.Name)); err != nil {
		return err
	}
	s.removeContainersByNamePrefix(ctx)
	s.job = framework.SbatchJob{}
	return nil
}

func (s *DockerContainers) waitForTrackedContainersGone(ctx context.Context, timeout time.Duration) error {
	if len(s.workers) == 0 {
		return fmt.Errorf("Docker workers are not selected")
	}
	return s.runtime.WaitFor(ctx, "Docker containers stopped on selected workers", timeout, framework.DefaultPollInterval, func(waitCtx context.Context) (bool, error) {
		for _, worker := range s.workers {
			currentIDs, err := s.dockerContainerIDsByNamePrefix(waitCtx, worker)
			if err != nil {
				return false, err
			}
			if len(currentIDs) > 0 {
				return false, nil
			}
		}
		return true, nil
	})
}

func (s *DockerContainers) requestCurrentJobCancellation(ctx context.Context) error {
	if !s.job.IsZero() {
		return s.slurm.CancelJob(ctx, s.job.ID, 0)
	}
	if s.job.JobName == "" {
		return nil
	}
	if _, err := s.runtime.Jail().Run(ctx, "scancel --name="+framework.ShellQuote(s.job.JobName)); err != nil {
		return fmt.Errorf("cancel Docker job named %s: %w", s.job.JobName, err)
	}
	return nil
}

func (s *DockerContainers) waitForCurrentJobGone(ctx context.Context) error {
	if !s.job.IsZero() {
		if err := s.slurm.WaitForJobGone(ctx, s.job.ID, dockerJobCancelTimeout); err != nil {
			return fmt.Errorf("wait for Docker job %s to finish: %w", s.job.ID, err)
		}
		return nil
	}
	if s.job.JobName == "" {
		return nil
	}
	if err := s.runtime.WaitFor(ctx, "Docker job named "+s.job.JobName+" gone from queue", dockerJobCancelTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			jobs, err := s.runtime.Jail().RunWithDefaultRetry(waitCtx, "squeue -h --all --name="+framework.ShellQuote(s.job.JobName)+" -o '%i'")
			return strings.TrimSpace(jobs) == "", err
		}); err != nil {
		return fmt.Errorf("wait for Docker job named %s to finish: %w", s.job.JobName, err)
	}
	return nil
}

func (s *DockerContainers) dockerContainerIDsByNamePrefix(ctx context.Context, worker framework.WorkerInfo) (map[string]struct{}, error) {
	if s.containerNamePrefix == "" {
		return nil, fmt.Errorf("Docker container name prefix is empty")
	}

	out, err := s.runtime.Worker(worker).RunWithDefaultRetry(ctx,
		fmt.Sprintf("sudo docker ps --filter name=%s --format '{{.ID}}'", framework.ShellQuote(s.containerNamePrefix)))
	if err != nil {
		return nil, err
	}
	return parseIDSet(out), nil
}

func (s *DockerContainers) dockerRootDir(ctx context.Context, worker framework.WorkerInfo) (string, error) {
	out, err := s.runtime.Worker(worker).RunWithDefaultRetry(ctx, "sudo docker info --format '{{.DockerRootDir}}'")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (s *DockerContainers) dockerImageID(ctx context.Context, worker framework.WorkerInfo, image string) (string, error) {
	out, err := s.runtime.Worker(worker).RunWithDefaultRetry(ctx,
		fmt.Sprintf("sudo docker image inspect --format '{{.Id}}' %s", framework.ShellQuote(image)))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (s *DockerContainers) dockerContainerRuntimePaths(ctx context.Context, worker framework.WorkerInfo, containerID string) (string, error) {
	out, err := s.runtime.Worker(worker).RunWithDefaultRetry(ctx,
		fmt.Sprintf(
			"sudo docker inspect --type container --format '{{println .ResolvConfPath}}{{println .HostnamePath}}{{println .HostsPath}}{{println .LogPath}}' %s",
			framework.ShellQuote(containerID),
		))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (s *DockerContainers) dockerContainerCgroupParent(ctx context.Context, worker framework.WorkerInfo, containerID string) (string, error) {
	out, err := s.runtime.Worker(worker).RunWithDefaultRetry(ctx,
		fmt.Sprintf("sudo docker inspect --format '{{.HostConfig.CgroupParent}}' %s", framework.ShellQuote(containerID)))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (s *DockerContainers) dockerContainerIDsByNamePrefixAll(ctx context.Context, worker framework.WorkerInfo) (map[string]struct{}, error) {
	if s.containerNamePrefix == "" {
		return nil, fmt.Errorf("Docker container name prefix is empty")
	}

	out, err := s.runtime.Worker(worker).RunWithDefaultRetry(ctx,
		fmt.Sprintf("sudo docker ps -a --filter name=%s --format '{{.ID}}'", framework.ShellQuote(s.containerNamePrefix)))
	if err != nil {
		return nil, err
	}
	return parseIDSet(out), nil
}

func (s *DockerContainers) dockerContainerLogsByNamePrefix(ctx context.Context, worker framework.WorkerInfo) (string, error) {
	ids, err := s.dockerContainerIDsByNamePrefixAll(ctx, worker)
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "", fmt.Errorf("no Docker containers found with prefix %s on worker %s", s.containerNamePrefix, worker.Name)
	}

	logs := make([]string, 0, len(ids))
	for id := range ids {
		out, err := s.runtime.Worker(worker).RunWithDefaultRetry(ctx,
			fmt.Sprintf("sudo docker logs %s 2>&1", framework.ShellQuote(id)))
		if err != nil {
			return "", err
		}
		logs = append(logs, out)
	}
	return strings.Join(logs, "\n"), nil
}

func parseIDSet(output string) map[string]struct{} {
	result := make(map[string]struct{})
	for line := range strings.SplitSeq(output, "\n") {
		id := strings.TrimSpace(line)
		if id == "" {
			continue
		}
		result[id] = struct{}{}
	}
	return result
}

func runtimePathsUnder(output, root string) bool {
	foundPath := false
	for line := range strings.SplitSeq(output, "\n") {
		candidate := strings.TrimSpace(line)
		if candidate == "" {
			continue
		}
		if !strings.HasPrefix(candidate, "/") {
			return false
		}
		candidate, err := dockerJailVisiblePath(candidate)
		if err != nil {
			return false
		}
		foundPath = true
		if !pathIsUnder(candidate, root) {
			return false
		}
	}
	return foundPath
}

func dockerJailVisiblePath(value string) (string, error) {
	cleaned, err := cleanAbsolutePath(value)
	if err != nil {
		return "", err
	}
	if cleaned == dockerHostJailRoot {
		return "/", nil
	}
	if strings.HasPrefix(cleaned, dockerHostJailRoot+"/") {
		return strings.TrimPrefix(cleaned, dockerHostJailRoot), nil
	}
	return cleaned, nil
}

func pathIsUnder(value, root string) bool {
	cleanValue := path.Clean(strings.TrimSpace(value))
	cleanRoot := path.Clean(strings.TrimSpace(root))
	return cleanValue == cleanRoot || strings.HasPrefix(cleanValue, cleanRoot+"/")
}

func (s *DockerContainers) stopContainersByNamePrefix(ctx context.Context) {
	if s.containerNamePrefix == "" {
		return
	}

	for _, worker := range s.workers {
		out, err := s.runtime.Worker(worker).RunWithDefaultRetry(ctx,
			fmt.Sprintf("sudo docker ps --filter name=%s --format '{{.ID}}'", framework.ShellQuote(s.containerNamePrefix)))
		if err != nil {
			reportCleanupErrorf(ctx, s.runtime, "list containers on worker %s failed: %w", worker.Name, err)
			continue
		}
		for id := range parseIDSet(out) {
			if err := runDockerContainerAction(ctx, s.runtime, worker, "stop", id); err != nil {
				reportCleanupErrorf(ctx, s.runtime, "stop container %s on worker %s failed: %w", id, worker.Name, err)
			}
		}
	}
}

func (s *DockerContainers) removeContainersByNamePrefix(ctx context.Context) {
	if s.containerNamePrefix == "" {
		return
	}

	for _, worker := range s.workers {
		ids, err := s.dockerContainerIDsByNamePrefixAll(ctx, worker)
		if err != nil {
			reportCleanupErrorf(ctx, s.runtime, "list all containers on worker %s failed: %w", worker.Name, err)
			continue
		}
		for id := range ids {
			if err := runDockerContainerAction(ctx, s.runtime, worker, "rm -f", id); err != nil {
				reportCleanupErrorf(ctx, s.runtime, "remove container %s on worker %s failed: %w", id, worker.Name, err)
			}
		}
	}
}
