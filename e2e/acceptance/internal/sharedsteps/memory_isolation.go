package sharedsteps

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cucumber/godog"
	corev1 "k8s.io/api/core/v1"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/kubeobjects"
)

const (
	memoryHeadroom        = int64(1024 * 1024 * 1024)
	memoryImageSetupLimit = int64(4 * 1024 * 1024 * 1024)
	memoryStartTimeout    = 10 * time.Minute
	memoryOOMTimeout      = 10 * time.Minute
	memoryCleanupTimeout  = 3 * time.Minute
	memoryImage           = "cr.eu-north1.nebius.cloud/ml-containers/neubuntu:noble-20260113164317"
	memoryEnrootImage     = "docker://cr.eu-north1.nebius.cloud#ml-containers/neubuntu:noble-20260113164317"
)

//go:embed memory_probe.py
var memoryProbe string

//go:embed memory_host_probe.py
var memoryHostProbe string

type memorySnapshot struct {
	OOMGroup   string            `json:"oom_group"`
	Cgroup     string            `json:"cgroup"`
	Maximum    string            `json:"maximum"`
	Current    int64             `json:"current"`
	Events     map[string]int64  `json:"events"`
	Swap       bool              `json:"swap"`
	SwapLimits map[string]string `json:"swap_limits"`
	Limits     map[string]string `json:"limits"`
}

type memoryBatch struct {
	JobID      string `json:"job_id"`
	TaskCgroup string `json:"task_cgroup"`
	Hostname   string `json:"hostname"`
	Kernel     string `json:"kernel"`
}

type memoryWorkload struct {
	PID           int     `json:"pid"`
	StartTicks    string  `json:"start_ticks"`
	Allocated     int64   `json:"allocated"`
	HeldSeconds   float64 `json:"held_seconds"`
	UID           int     `json:"uid"`
	Name          string  `json:"name"`
	TaskCgroup    string  `json:"task_cgroup"`
	PythonVersion string  `json:"python_version"`
}

type memoryJob struct {
	framework.SbatchJob
	Batch  memoryBatch
	Cgroup string
	Ready  memoryWorkload
}

type memoryObservation struct {
	Before      memorySnapshot `json:"before"`
	After       memorySnapshot `json:"after"`
	SampledPeak int64          `json:"sampled_peak"`
	Finished    bool           `json:"finished"`
	TimedOut    bool           `json:"timed_out"`
	Removed     bool           `json:"removed"`
	Error       string         `json:"error"`
}

type memoryHostProcess struct {
	Command    string `json:"command"`
	StartTicks string `json:"start_ticks"`
}

type memoryKernelMessage struct {
	Sequence int64  `json:"sequence"`
	Message  string `json:"message"`
}

type memoryHost struct {
	BootID        string                       `json:"boot_id"`
	Kernel        string                       `json:"kernel"`
	Available     int64                        `json:"available"`
	Processes     map[string]memoryHostProcess `json:"processes"`
	FirstSequence *int64                       `json:"first_sequence"`
	LastSequence  int64                        `json:"last_sequence"`
	OOMMessages   []memoryKernelMessage        `json:"oom_messages"`
}

type memoryHealth struct {
	Pod  corev1.Pod
	Node corev1.Node
}

type MemoryIsolation struct {
	info            *framework.ClusterInfo
	runtime         framework.Runtime
	slurm           *framework.SlurmClient
	kubectl         *framework.KubectlClient
	selector        *framework.WorkerSelector
	worker          framework.WorkerInfo
	pod             framework.WorkerPodInfo
	jobs            []memoryJob
	imageSetupJob   framework.SbatchJob
	execution       string
	workdir         string
	artifacts       framework.ScenarioArtifactPaths
	containerName   string
	containerLabel  string
	ownsReservation bool
	health          memoryHealth
	host            memoryHost
	rootObservation memoryObservation
	initial         memorySnapshot
	target          memoryWorkload
	workloadCgroup  string
	sshNode         string
	pressureName    string
	limit           int64
	belowBytes      int64
	report          map[string]any
}

func NewMemoryIsolation(info *framework.ClusterInfo, runtime framework.Runtime, slurm *framework.SlurmClient,
	kubectl *framework.KubectlClient, selector *framework.WorkerSelector) *MemoryIsolation {
	return &MemoryIsolation{info: info, runtime: runtime, slurm: slurm, kubectl: kubectl, selector: selector}
}

func (s *MemoryIsolation) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Before(func(ctx context.Context, scenario *godog.Scenario) (context.Context, error) {
		feature, _, _ := strings.Cut(scenario.Uri, ":")
		if !strings.HasSuffix(feature, "features/memory_isolation.feature") {
			return ctx, nil
		}
		// An existing, unacquired scope also belongs to the runner's finalization.
		if name, err := framework.WorkerReservationName(ctx); name == "" && err == nil {
			s.ownsReservation = true
			return framework.WithWorkerReservation(ctx, framework.NewReservationManager(), scenario.Name), nil
		}
		return ctx, nil
	})
	sc.Step(`^an all-memory (native|Enroot|Docker) job is running on a reserved worker$`, s.startJobs)
	sc.Step(`^root starts a memory workload over SSH on a (login|worker) node$`, s.startSSH)
	sc.Step(`^its workload holds memory below the configured limit$`, s.allocateBelow)
	sc.Step(`^the allocation succeeds within that limit$`, s.checkBelow)
	sc.Step(`^its workload exhausts the configured memory$`, s.allocateBeyond)
	sc.Step(`^only the pressure workload is OOM-killed$`, s.checkOOM)
	sc.Step(`^worker and host services remain healthy$`, s.checkServices)
	sc.Step(`^the node and its system services remain healthy$`, s.checkServices)
	sc.Step(`^root can open a new SSH session to the same node$`, s.checkSSH)
	sc.Step(`^a new job succeeds on (?:the same|a reserved) worker$`, s.checkWorker)
}

func (s *MemoryIsolation) startJobs(ctx context.Context, execution string) error {
	if err := s.prepare(ctx, execution, ""); err != nil {
		return err
	}
	job, err := s.slurm.SubmitBatch(ctx, memoryPressureJobOptions(s.worker.Name, s.workdir, execution, s.containerLabel, s.pressureName))
	if !job.IsZero() {
		s.jobs = append(s.jobs, memoryJob{SbatchJob: job})
	}
	if err != nil {
		return framework.AnnotateWithJobLog(ctx, s.runtime, s.slurm, job, err)
	}
	if err := s.waitProbe(ctx, job, "target.ready.json", &s.target, memoryStartTimeout); err != nil {
		return err
	}
	if _, err := s.readJSON(ctx, "target.batch.json", &s.jobs[0].Batch); err != nil {
		return err
	}
	batch := s.jobs[0].Batch
	if batch.JobID != job.ID || batch.Hostname != s.worker.Name || batch.Kernel == "" {
		return fmt.Errorf("verify memory job %s identity on %s: %+v", job.ID, s.worker.Name, batch)
	}
	if err := s.configureProbe(ctx); err != nil {
		return err
	}
	s.jobs[0].Ready = s.target
	s.jobs[0].Cgroup, err = slurmJobCgroup(s.workloadCgroup, job.ID)
	if err != nil {
		return err
	}
	batchCgroup, err := slurmJobCgroup(batch.TaskCgroup, job.ID)
	if err != nil || batchCgroup != s.jobs[0].Cgroup {
		return fmt.Errorf("verify workload belongs to job %s: batch=%q task=%q error=%v", job.ID, batch.TaskCgroup, s.workloadCgroup, err)
	}
	if execution == "Docker" {
		s.containerName = memoryContainerName(job.ID)
		output, err := s.runtime.Worker(s.worker).Run(ctx, "docker inspect --format '{{.HostConfig.CgroupParent}}|{{.State.Pid}}|{{.Image}}' "+framework.ShellQuote(s.containerName))
		if err != nil {
			return fmt.Errorf("inspect memory container: %w", err)
		}
		s.report["docker_identity"] = strings.TrimSpace(output)
		fields := strings.Split(strings.TrimSpace(output), "|")
		if len(fields) != 3 || fields[2] == "" || !slurmCgroupParentBelongsToJob(fields[0], job.ID) {
			return fmt.Errorf("verify Docker memory container belongs to job %s: %q", job.ID, output)
		}
		if pid, err := strconv.ParseUint(fields[1], 10, 64); err != nil || pid == 0 {
			return fmt.Errorf("read running memory container PID: %q", output)
		}
	}
	return nil
}

func (s *MemoryIsolation) startSSH(ctx context.Context, node string) error {
	if err := s.prepare(ctx, "SSH", node); err != nil {
		return err
	}
	if err := s.launchSSH(ctx); err != nil {
		return err
	}
	if err := s.waitProbe(ctx, framework.SbatchJob{}, "target.ready.json", &s.target, memoryStartTimeout); err != nil {
		return err
	}
	return s.configureProbe(ctx)
}

func (s *MemoryIsolation) launchSSH(ctx context.Context) error {
	command := "nohup timeout 1800 python3 -u " + framework.ShellQuote(path.Join(s.workdir, "probe.py")) +
		" supervise " + framework.ShellQuote(s.workdir) + " " + framework.ShellQuote(s.pressureName) + " 1740 >" +
		framework.ShellQuote(path.Join(s.workdir, "supervisor.log")) + " 2>&1 </dev/null &"
	if _, err := s.runSSH(ctx, command); err != nil {
		return fmt.Errorf("launch root SSH memory workload on %s: %w", s.sshNode, err)
	}
	return nil
}

func (s *MemoryIsolation) prepare(ctx context.Context, execution, sshNode string) error {
	s.execution, s.sshNode = execution, sshNode
	if sshNode == "login" {
		var cluster kubeobjects.SlurmCluster
		if err := s.kubectl.GetJSON(ctx, &cluster, "get", "slurmcluster", s.info.SlurmClusterName, "-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
			return err
		}
		if cluster.Spec.SlurmNodes.Login.Size == 0 {
			s.runtime.Logf("Login nodes are disabled, skipping root SSH memory scenario")
			return godog.ErrSkip
		}
	}
	artifacts, ok := framework.ScenarioArtifacts(ctx)
	if !ok {
		return fmt.Errorf("prepare memory isolation: scenario artifacts are required")
	}
	s.artifacts = artifacts
	s.pressureName = "sopmem-" + rand.Text()[:8]
	s.workdir = path.Join(artifacts.JailDir, "memory-probe-"+rand.Text())
	s.report = map[string]any{"soperator_version": s.info.TargetSoperatorVersion, "execution": execution, "ssh_node": sshNode,
		"workdir": s.workdir, "pressure_name": s.pressureName, "image": memoryImage}
	workers, err := s.selector.Acquire(ctx, framework.WorkerRequirements{Count: 1, Docker: execution == "Docker", Idle: true})
	if err != nil {
		if execution == "Docker" {
			return framework.SkipIfInsufficientWorkers(s.runtime, err)
		}
		return err
	}
	s.worker = workers[0]
	s.report["worker"] = s.worker
	if sshNode == "login" {
		login := loginWorkload{info: s.info, runtime: s.runtime, kubectl: s.kubectl}
		pods, err := login.loginPods(ctx)
		if err != nil {
			return err
		}
		if len(pods) == 0 {
			return fmt.Errorf("find configured login pod")
		}
		slices.SortFunc(pods, func(a, b corev1.Pod) int { return strings.Compare(a.Name, b.Name) })
		s.pod = framework.WorkerPodInfo{PodName: pods[0].Name, KubernetesNodeName: pods[0].Spec.NodeName}
	} else {
		s.pod, err = s.kubectl.WorkerPodForSlurmNode(ctx, s.worker.Name)
		if err != nil {
			return err
		}
	}
	s.health, err = s.readHealth(ctx)
	if err != nil {
		return err
	}
	s.host, err = s.readHost(ctx, -1)
	if err != nil {
		return err
	}
	services := []string{"kubelet", "slurmd"}
	if sshNode == "login" {
		services = []string{"sshd"}
	}
	if err := validateMemoryHostBaseline(s.host, services...); err != nil {
		return err
	}
	if execution == "Enroot" {
		if s.host.Available < memoryImageSetupLimit+memoryHeadroom {
			return fmt.Errorf("require 5GiB available host memory for image preparation: available=%d", s.host.Available)
		}
		if err := s.prepareEnrootImage(ctx); err != nil {
			return err
		}
		after, err := s.readHost(ctx, s.host.LastSequence)
		if err != nil {
			return err
		}
		if err := validateMemoryHostIdentity(s.host, after); err != nil {
			return err
		}
		if len(after.OOMMessages) != 0 {
			return fmt.Errorf("verify image preparation caused no OOM: %+v", after.OOMMessages)
		}
		s.host = after
	}
	s.report["health_before"], s.report["host_before"] = s.health, s.host
	s.limit = 0
	for _, container := range s.health.Pod.Spec.Containers {
		if container.Name == s.container() {
			s.limit = container.Resources.Limits.Memory().Value()
		}
	}
	if sshNode == "" {
		if s.worker.SlurmNode.RealMemoryMiB == 0 || s.worker.SlurmNode.RealMemoryMiB > uint64((1<<63-1)/(1024*1024)) {
			return fmt.Errorf("read configured Slurm memory on %s: %dMiB", s.worker.Name, s.worker.SlurmNode.RealMemoryMiB)
		}
		s.limit = int64(s.worker.SlurmNode.RealMemoryMiB) * 1024 * 1024
	}
	if s.limit <= 0 {
		return fmt.Errorf("read configured memory limit for %s container %s", s.pod.PodName, s.container())
	}
	s.report["configured_memory_bytes"] = s.limit
	setup := "install -d -m 0755 -- " + framework.ShellQuote(s.workdir) + " && printf '%s' " + framework.ShellQuote(memoryProbe) + " > " + framework.ShellQuote(path.Join(s.workdir, "probe.py"))
	if _, err := s.files().Run(ctx, setup); err != nil {
		return fmt.Errorf("install memory isolation probe: %w", err)
	}
	if execution == "Docker" {
		s.containerLabel = rand.Text()
	}
	return nil
}

func (s *MemoryIsolation) configureProbe(ctx context.Context) error {
	if s.target.UID != 0 || s.target.Name != s.pressureName || s.target.PID <= 0 || s.target.StartTicks == "" {
		return fmt.Errorf("verify root memory workload identity: %+v", s.target)
	}
	process, err := s.locateWorkload(ctx, "target", s.target.StartTicks)
	if err != nil {
		return err
	}
	s.workloadCgroup = process.TaskCgroup
	s.report["target_process"] = process
	s.initial, err = s.snapshot(ctx, path.Join("/sys/fs/cgroup", s.workloadCgroup))
	if err != nil {
		return err
	}
	s.report["initial_memory"] = s.initial
	if err := validateMemoryLimit(s.initial, s.limit); err != nil {
		return err
	}
	s.belowBytes, err = memoryBelowBytes(s.limit, s.initial.Current)
	if err != nil {
		return err
	}
	if s.host.Available < s.limit-s.initial.Current+memoryHeadroom {
		return fmt.Errorf("require host headroom before full-memory pressure: available=%d remaining=%d reserve=%d", s.host.Available, s.limit-s.initial.Current, memoryHeadroom)
	}
	data, err := json.Marshal(map[string]int64{"limit": s.limit, "below_bytes": s.belowBytes})
	if err != nil {
		return err
	}
	_, err = s.files().Run(ctx, "printf '%s' "+framework.ShellQuote(string(data))+" > "+framework.ShellQuote(path.Join(s.workdir, "target.limits.json")))
	return err
}

func (s *MemoryIsolation) container() string {
	if s.sshNode == "login" {
		return loginSSHDContainer
	}
	return "slurmd"
}

func (s *MemoryIsolation) podScope() framework.CommandScope {
	if s.sshNode != "login" {
		return s.runtime.WorkerPod(s.pod)
	}
	return framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
		return s.runtime.Kubectl().Run(ctx, "exec", "-n", framework.SoperatorNamespace, s.pod.PodName, "-c", loginSSHDContainer, "--", "bash", "-lc", command)
	})
}

func (s *MemoryIsolation) files() framework.CommandScope {
	if s.sshNode != "login" {
		return s.runtime.Jail()
	}
	return framework.NewCommandScope(func(ctx context.Context, command string) (string, error) {
		return s.runtime.Kubectl().Run(ctx, "exec", "-n", framework.SoperatorNamespace, s.pod.PodName, "-c", loginSSHDContainer, "--", "chroot", "/mnt/jail", "bash", "-lc", command)
	})
}

func (s *MemoryIsolation) runSSH(ctx context.Context, command string) (string, error) {
	if s.sshNode == "login" {
		return s.files().Run(ctx, rootLoginSSHCommand(command))
	}
	return s.runtime.Worker(s.worker).Run(ctx, command)
}

func (s *MemoryIsolation) checkSSH(ctx context.Context) error {
	output, err := s.runSSH(ctx, "id -u")
	if err != nil || strings.TrimSpace(output) != "0" {
		return fmt.Errorf("verify fresh root SSH session on %s: output=%q error=%v", s.pod.PodName, output, err)
	}
	return nil
}

func (s *MemoryIsolation) checkWorker(ctx context.Context) error {
	return framework.RunTargetedWorkerSmoke(ctx, s.runtime, s.worker)
}

func (s *MemoryIsolation) prepareEnrootImage(ctx context.Context) error {
	if s.worker.SlurmNode.RealMemoryMiB < uint64(memoryImageSetupLimit/(1024*1024)) {
		return fmt.Errorf("require 4GiB for Enroot image preparation on worker %s", s.worker.Name)
	}
	job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName: "e2e-memory-image-setup", Nodes: 1, Nodelist: []string{s.worker.Name}, TasksPerNode: 1,
		Args: []string{"--cpus-per-task=2", "--mem=4G", "--no-requeue"}, TimeLimit: memoryStartTimeout,
		Wrap: "ENROOT_MAX_PROCESSORS=2 srun --nodes=1 --ntasks=1 --container-image=" + framework.ShellQuote(memoryEnrootImage) + " python3 --version",
	})
	s.imageSetupJob = job
	s.report["image_setup_job"] = job
	s.report["image_setup_memory_bytes"] = memoryImageSetupLimit
	if err != nil {
		return framework.AnnotateWithJobLog(ctx, s.runtime, s.slurm, job, err)
	}
	if err := framework.WaitForJobSucceeded(ctx, s.runtime, s.slurm, job, memoryStartTimeout); err != nil {
		return err
	}
	s.imageSetupJob = framework.SbatchJob{}
	return nil
}

func memoryPressureJobOptions(worker, directory, execution, label, name string) framework.SbatchOptions {
	return framework.SbatchOptions{
		JobName: "e2e-memory-target", Nodes: 1, Nodelist: []string{worker}, TasksPerNode: 1,
		Args: []string{"--cpus-per-task=1", "--mem=0", "--no-requeue"}, TimeLimit: 30 * time.Minute,
		Wrap: memoryJobCommand(directory, execution, label, name),
	}
}

func memoryContainerName(jobID string) string { return "e2e-memory-" + jobID }

func memoryJobCommand(directory, execution, label, name string) string {
	probe := "python3 -u " + framework.ShellQuote(path.Join(directory, "probe.py"))
	identify := probe + " identify " + framework.ShellQuote(directory)
	payload := probe + " target " + framework.ShellQuote(directory) + " " + framework.ShellQuote(name)
	var container string
	switch execution {
	case "Enroot":
		container = "--container-image=" + framework.ShellQuote(memoryEnrootImage) + " --container-mounts=" + framework.ShellQuote(directory+":"+directory) + " "
	case "Docker":
		container = "docker run --name e2e-memory-${SLURM_JOB_ID} --label " + framework.ShellQuote("soperator.e2e.memory="+label) + " --volume " + framework.ShellQuote(directory+":"+directory) + " " + framework.ShellQuote(memoryImage) + " "
	}
	// Preserve cgroup evidence until the runner finishes observing the OOM.
	return identify + " || exit $?\nsrun --nodes=1 --ntasks=1 " + container + payload +
		"\nresult=$?\nprintf '%s' \"$result\" > " + framework.ShellQuote(path.Join(directory, "target.exit")) +
		"\ntimeout 120 sh -c " + framework.ShellQuote("while [ ! -f "+framework.ShellQuote(path.Join(directory, "target.release"))+" ]; do sleep 0.2; done") +
		"\nexit \"$result\""
}

func (s *MemoryIsolation) allocateBelow(ctx context.Context) error {
	_, err := s.files().Run(ctx, "touch -- "+framework.ShellQuote(path.Join(s.workdir, "target.start")))
	return err
}

func (s *MemoryIsolation) checkBelow(ctx context.Context) error {
	var workload memoryWorkload
	var job framework.SbatchJob
	if len(s.jobs) > 0 {
		job = s.jobs[0].SbatchJob
	}
	if err := s.waitProbe(ctx, job, "target.below.json", &workload, memoryOOMTimeout); err != nil {
		return err
	}
	state, err := s.snapshot(ctx, s.initial.Cgroup)
	if err != nil {
		return err
	}
	s.report["below_workload"], s.report["below_memory"] = workload, state
	return validateMemoryBelow(workload, s.target, s.initial, state, s.belowBytes)
}

func (s *MemoryIsolation) allocateBeyond(ctx context.Context) error {
	if s.sshNode != "" {
		before, err := s.snapshot(ctx, s.initial.Cgroup)
		if err != nil {
			return err
		}
		if err := validateMemoryLimit(before, s.limit); err != nil {
			return err
		}
		s.rootObservation = memoryObservation{Before: before, SampledPeak: before.Current}
		_, err = s.files().Run(ctx, "touch -- "+framework.ShellQuote(path.Join(s.workdir, "target.exceed")))
		return err
	}
	command := "nohup timeout 900 python3 " + framework.ShellQuote("/mnt/jail"+path.Join(s.workdir, "probe.py")) +
		" observe " + framework.ShellQuote("/mnt/jail"+s.workdir) + " " + framework.ShellQuote(s.initial.Cgroup) + " " + strconv.FormatFloat(memoryOOMTimeout.Seconds(), 'f', 0, 64) +
		" >" + framework.ShellQuote("/mnt/jail"+path.Join(s.workdir, "observer.log")) + " 2>&1 </dev/null &"
	if _, err := s.podScope().Run(ctx, command); err != nil {
		return fmt.Errorf("start memory observer: %w", err)
	}
	if err := s.runtime.WaitFor(ctx, "memory observer ready", time.Minute, time.Second, func(ctx context.Context) (bool, error) {
		var observation memoryObservation
		ready, err := s.readJSON(ctx, "observer.json", &observation)
		if err == nil && ready && (observation.Error != "" || observation.Finished) {
			return false, &framework.PermanentError{Err: fmt.Errorf("start memory observer: %+v", observation)}
		}
		return ready, err
	}); err != nil {
		return err
	}
	_, err := s.files().Run(ctx, "touch -- "+framework.ShellQuote(path.Join(s.workdir, "target.exceed")))
	return err
}

func (s *MemoryIsolation) readObservation(ctx context.Context) (memoryObservation, bool, error) {
	if s.sshNode == "" {
		var observation memoryObservation
		ready, err := s.readJSON(ctx, "observer.json", &observation)
		return observation, ready && observation.Finished, err
	}
	// A container-wide OOM can kill any observer inside the SSH memory boundary.
	after, err := s.snapshot(ctx, s.initial.Cgroup)
	if err != nil {
		return s.rootObservation, false, err
	}
	s.rootObservation.After = after
	s.rootObservation.SampledPeak = max(s.rootObservation.SampledPeak, after.Current)
	s.rootObservation.Finished = after.Events["oom_kill"] > s.rootObservation.Before.Events["oom_kill"]
	return s.rootObservation, s.rootObservation.Finished, nil
}

func (s *MemoryIsolation) checkOOM(ctx context.Context) error {
	var observation memoryObservation
	err := s.runtime.WaitFor(ctx, "workload OOM evidence", memoryOOMTimeout+30*time.Second, time.Second, func(ctx context.Context) (bool, error) {
		var bypass memoryWorkload
		if ready, err := s.readJSON(ctx, "target.bypassed.json", &bypass); err != nil {
			return false, err
		} else if ready {
			return false, &framework.PermanentError{Err: fmt.Errorf("enforce memory limit: allocator reached its finite ceiling")}
		}
		health, err := s.readHealth(ctx)
		if err != nil {
			return false, err
		}
		if err := validateMemoryHealth(s.health, health); err != nil {
			return false, &framework.PermanentError{Err: err}
		}
		var done bool
		observation, done, err = s.readObservation(ctx)
		return done, err
	})
	s.report["observation"] = observation
	if err != nil {
		return err
	}
	after, hostErr := s.readHost(ctx, s.host.LastSequence)
	s.report["host_after_oom"], s.report["host_after_oom_error"] = after, fmt.Sprint(hostErr)
	if err := validateMemoryOOM(observation, s.initial.Cgroup, s.limit); err != nil {
		return err
	}
	if hostErr != nil {
		return hostErr
	}
	if err := validateMemoryHost(s.host, after, s.initial.Cgroup, s.workloadCgroup, s.pressureName); err != nil {
		return err
	}
	var exit int
	if err := s.waitProbe(ctx, framework.SbatchJob{}, "target.exit", &exit, time.Minute); err != nil {
		return err
	}
	s.report["target_exit"] = exit
	if exit == 0 || exit == 42 || exit == 124 || exit == 127 {
		return fmt.Errorf("verify memory workload failed from OOM: exit=%d", exit)
	}
	if len(s.jobs) == 0 {
		return nil
	}
	if _, err := s.files().Run(ctx, "touch -- "+framework.ShellQuote(path.Join(s.workdir, "target.release"))); err != nil {
		return err
	}
	job := s.jobs[0].SbatchJob
	if err := s.slurm.WaitForJobGone(ctx, job.ID, memoryCleanupTimeout); err != nil {
		return err
	}
	var status framework.SlurmJobInfo
	err = s.runtime.WaitFor(ctx, "memory job terminal accounting", 2*time.Minute, framework.DefaultPollInterval, func(ctx context.Context) (bool, error) {
		var err error
		status, err = s.slurm.JobInfo(ctx, job.ID)
		return status.SacctFound && !status.IsAlive(), err
	})
	s.report["target_outcome"] = status
	if err != nil {
		return framework.AnnotateWithJobLog(ctx, s.runtime, s.slurm, job, err)
	}
	if status.CompletedSuccessfully() || !status.HasNoRestarts() {
		return fmt.Errorf("verify OOM job %s failed without restarting: %+v", status.ID, status)
	}
	return nil
}

func (s *MemoryIsolation) checkServices(ctx context.Context) error {
	health, err := s.readHealth(ctx)
	if err != nil {
		return err
	}
	s.report["health_after"] = health
	if err := validateMemoryHealth(s.health, health); err != nil {
		return err
	}
	host, err := s.readHost(ctx, s.host.LastSequence)
	if err != nil {
		return err
	}
	s.report["host_after"] = host
	return validateMemoryHost(s.host, host, s.initial.Cgroup, s.workloadCgroup, s.pressureName)
}

func (s *MemoryIsolation) readHealth(ctx context.Context) (memoryHealth, error) {
	var health memoryHealth
	if err := s.kubectl.GetJSON(ctx, &health.Pod, "get", "pod", s.pod.PodName, "-n", framework.SoperatorNamespace, "-o", "json"); err != nil {
		return health, err
	}
	if err := s.kubectl.GetJSON(ctx, &health.Node, "get", "node", s.pod.KubernetesNodeName, "-o", "json"); err != nil {
		return health, err
	}
	if health.Pod.DeletionTimestamp != nil || health.Pod.Status.Phase != corev1.PodRunning || len(health.Pod.Status.ContainerStatuses) == 0 || !kubeobjects.PodReady(health.Pod) || !k8sNodeReady(health.Node) {
		return health, fmt.Errorf("require healthy memory target %s: pod=%s phase=%s node=%s", s.worker.Name, health.Pod.Name, health.Pod.Status.Phase, health.Node.Name)
	}
	return health, nil
}

func (s *MemoryIsolation) readHost(ctx context.Context, since int64) (memoryHost, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	command := "python3 -c " + framework.ShellQuote(memoryHostProbe) + " " + strconv.FormatInt(since, 10)
	if s.sshNode != "login" {
		var err error
		command, err = s.hostCommand(command)
		if err != nil {
			return memoryHost{}, err
		}
	}
	output, err := s.podScope().Run(ctx, command)
	if err != nil {
		return memoryHost{}, fmt.Errorf("inspect services and kernel OOM log on %s: %w", s.pod.PodName, err)
	}
	var host memoryHost
	if err := json.Unmarshal([]byte(parseKeyValueLine(output, "MEMORY_HOST")), &host); err != nil {
		return host, fmt.Errorf("decode memory host evidence: %w; output=%s", err, output)
	}
	return host, nil
}

func (s *MemoryIsolation) hostCommand(command string) (string, error) {
	root, err := memoryHostRoot(s.health.Pod)
	if err != nil {
		return "", err
	}
	return "chroot " + framework.ShellQuote(root) + " nsenter -t 1 -m -u -i -n bash -c " + framework.ShellQuote(command), nil
}

func memoryHostRoot(pod corev1.Pod) (string, error) {
	for _, container := range pod.Spec.Containers {
		if container.Name != "slurmd" {
			continue
		}
		for _, mount := range container.VolumeMounts {
			for _, volume := range pod.Spec.Volumes {
				if mount.Name == volume.Name && volume.HostPath != nil &&
					(volume.HostPath.Path == "/" || volume.HostPath.Path == "/run/nvidia/driver") {
					return mount.MountPath, nil
				}
			}
		}
	}
	return "", fmt.Errorf("locate host root mount in worker pod %s", pod.Name)
}

func (s *MemoryIsolation) snapshot(ctx context.Context, cgroup string) (memorySnapshot, error) {
	command := "python3 " + framework.ShellQuote("/mnt/jail"+path.Join(s.workdir, "probe.py")) + " snapshot " + framework.ShellQuote(cgroup)
	output, err := s.podScope().Run(ctx, command)
	if err != nil {
		return memorySnapshot{}, fmt.Errorf("inspect memory cgroup %s: %w", cgroup, err)
	}
	var state memorySnapshot
	if err := json.Unmarshal([]byte(output), &state); err != nil {
		return state, fmt.Errorf("decode memory cgroup %s: %w", cgroup, err)
	}
	return state, nil
}

func (s *MemoryIsolation) locateWorkload(ctx context.Context, role, startTicks string) (memoryWorkload, error) {
	command := "python3 " + framework.ShellQuote("/mnt/jail"+path.Join(s.workdir, "probe.py")) + " locate " +
		framework.ShellQuote(s.workdir) + " " + framework.ShellQuote(role) + " " + framework.ShellQuote(startTicks)
	if s.sshNode != "login" {
		// Pyxis can launch tasks outside the worker container's PID namespace.
		command = "python3 -c " + framework.ShellQuote(memoryProbe) + " locate " + framework.ShellQuote(s.workdir) + " " + framework.ShellQuote(role) + " " + framework.ShellQuote(startTicks)
		var err error
		command, err = s.hostCommand(command)
		if err != nil {
			return memoryWorkload{}, err
		}
	}
	output, err := s.podScope().Run(ctx, command)
	if err != nil {
		return memoryWorkload{}, fmt.Errorf("locate %s memory process from the node process namespace: %w", role, err)
	}
	var process memoryWorkload
	if err := json.Unmarshal([]byte(output), &process); err != nil {
		return process, fmt.Errorf("decode node memory process identity: %w", err)
	}
	if process.PID <= 0 || process.StartTicks == "" || process.StartTicks != startTicks {
		return process, fmt.Errorf("verify node memory process identity: %+v", process)
	}
	return process, nil
}

func (s *MemoryIsolation) readJSON(ctx context.Context, name string, target any) (bool, error) {
	filename := framework.ShellQuote(path.Join(s.workdir, name))
	output, err := s.files().Run(ctx, "if test -s "+filename+"; then cat -- "+filename+"; fi")
	if err != nil || strings.TrimSpace(output) == "" {
		return false, err
	}
	if err := json.Unmarshal([]byte(output), target); err != nil {
		return false, &framework.PermanentError{Err: fmt.Errorf("decode memory probe %s: %w; output=%s", name, err, output)}
	}
	return true, nil
}

func (s *MemoryIsolation) waitProbe(ctx context.Context, job framework.SbatchJob, name string, target any, timeout time.Duration) error {
	condition := func(ctx context.Context) (bool, error) {
		ready, err := s.readJSON(ctx, name, target)
		if ready || err != nil || (name != "target.ready.json" && name != "target.below.json") {
			return ready, err
		}
		var exit int
		exited, err := s.readJSON(ctx, "target.exit", &exit)
		if err == nil && exited {
			return false, &framework.PermanentError{Err: fmt.Errorf("start memory workload before %s: exit=%d", name, exit)}
		}
		return false, err
	}
	if job.IsZero() {
		return s.runtime.WaitFor(ctx, name, timeout, time.Second, condition)
	}
	err := framework.WaitForWithJobAlive(ctx, s.runtime, s.slurm, job, name, timeout, time.Second, condition)
	return framework.AnnotateWithJobLog(ctx, s.runtime, s.slurm, job, err)
}

func (s *MemoryIsolation) CleanupAndReset(ctx context.Context) {
	if len(s.jobs) > 0 {
		collectWorkerDiagnostics(ctx, s.runtime, []framework.WorkerInfo{s.worker}, "")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), memoryCleanupTimeout+framework.TargetedWorkerSmokeTimeout)
	defer cancel()
	var failures []error
	if !s.imageSetupJob.IsZero() {
		if err := s.slurm.CancelJob(ctx, s.imageSetupJob.ID, time.Minute); err != nil {
			failures = append(failures, err)
		}
	}
	for _, job := range s.jobs {
		if err := s.slurm.CancelJob(ctx, job.ID, time.Minute); err != nil {
			failures = append(failures, err)
		}
	}
	if s.workdir != "" && s.worker.Name != "" {
		stop := "if test -d " + framework.ShellQuote(s.workdir) + "; then touch -- " + framework.ShellQuote(path.Join(s.workdir, "observer.stop")) + " " +
			framework.ShellQuote(path.Join(s.workdir, "supervisor.stop")) + " " + framework.ShellQuote(path.Join(s.workdir, "target.release")) + "; fi"
		if _, err := s.files().Run(ctx, stop); err != nil {
			failures = append(failures, err)
		}
		probe := framework.ShellQuote("/mnt/jail" + path.Join(s.workdir, "probe.py"))
		status := "if test -f " + probe + "; then python3 " + probe + " status " + framework.ShellQuote("/mnt/jail"+s.workdir) + "; else printf '[]'; fi"
		if s.sshNode != "login" && s.health.Pod.UID != "" {
			hostStatus, err := s.hostCommand("python3 -c " + framework.ShellQuote(memoryProbe) + " status " + framework.ShellQuote("/mnt/jail"+s.workdir))
			if err != nil {
				failures = append(failures, err)
			} else {
				status = hostStatus
			}
		}
		stopped := s.runtime.WaitFor(ctx, "owned memory processes stopped", time.Minute, time.Second, func(ctx context.Context) (bool, error) {
			output, err := s.podScope().Run(ctx, status)
			if err != nil {
				return false, err
			}
			var processes []int
			if err := json.Unmarshal([]byte(output), &processes); err != nil {
				return false, err
			}
			return len(processes) == 0, nil
		})
		if stopped != nil {
			failures = append(failures, stopped)
		}
		if s.containerLabel != "" {
			output, err := s.runtime.Worker(s.worker).Run(ctx, "docker ps -a --filter "+framework.ShellQuote("label=soperator.e2e.memory="+s.containerLabel)+" --format '{{.ID}}'")
			if err != nil {
				failures = append(failures, err)
			} else {
				for id := range strings.FieldsSeq(output) {
					if _, err := s.runtime.Worker(s.worker).Run(ctx, "docker rm -f "+framework.ShellQuote(id)); err != nil {
						failures = append(failures, err)
					}
				}
			}
		}
		if stopped == nil {
			// Retain JSON and logs as artifacts, but prevent any late launch from executing the fixture.
			var files []string
			for _, name := range []string{"probe.py", "target.start", "target.exceed", "target.release", "observer.stop", "supervisor.stop"} {
				files = append(files, framework.ShellQuote(path.Join(s.workdir, name)))
			}
			if _, err := s.files().Run(ctx, "rm -f -- "+strings.Join(files, " ")); err != nil {
				failures = append(failures, err)
			}
		}
		if err := framework.RunTargetedWorkerSmoke(ctx, s.runtime, s.worker); err != nil {
			failures = append(failures, err)
		}
	}
	if s.report != nil && s.pod.PodName != "" && s.host.FirstSequence != nil {
		health, err := s.readHealth(ctx)
		s.report["health_cleanup"], s.report["health_cleanup_error"] = health, fmt.Sprint(err)
		host, err := s.readHost(ctx, s.host.LastSequence)
		s.report["host_cleanup"], s.report["host_cleanup_error"] = host, fmt.Sprint(err)
	}
	cleanupErr := errors.Join(failures...)
	framework.RecordWorkerCleanupError(ctx, cleanupErr)
	if s.ownsReservation {
		cleanupErr = errors.Join(cleanupErr, framework.FinishWorkerReservation(ctx, s.runtime))
	}
	if s.report != nil {
		s.report["jobs"], s.report["cleanup_error"] = s.jobs, fmt.Sprint(cleanupErr)
		data, err := json.MarshalIndent(s.report, "", "  ")
		if err == nil && s.artifacts.RunnerDir != "" {
			err = s.artifacts.WriteRunnerFile("memory-isolation.json", string(data)+"\n")
		}
		if err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	info, runtime, slurm, kubectl, selector := s.info, s.runtime, s.slurm, s.kubectl, s.selector
	*s = MemoryIsolation{info: info, runtime: runtime, slurm: slurm, kubectl: kubectl, selector: selector}
	if cleanupErr != nil {
		panic(cleanupErr)
	}
}

func validateMemoryLimit(state memorySnapshot, expected int64) error {
	if state.Cgroup == "" || expected <= 0 || state.Maximum != strconv.FormatInt(expected, 10) || state.Current < 0 {
		return fmt.Errorf("verify configured memory limit %d: %+v", expected, state)
	}
	for _, name := range []string{"oom", "oom_kill", "max"} {
		if value, ok := state.Events[name]; !ok || value < 0 {
			return fmt.Errorf("read memory.events %s from %s: %v", name, state.Cgroup, state.Events)
		}
	}
	if state.Swap {
		for _, value := range state.SwapLimits {
			if value == "0" {
				return nil
			}
		}
		return fmt.Errorf("require swap disabled for bounded RAM exhaustion in %s: %v", state.Cgroup, state.SwapLimits)
	}
	return nil
}

func memoryBelowBytes(limit, current int64) (int64, error) {
	below := min(limit/4, (limit-current)/2) / (1024 * 1024) * (1024 * 1024)
	if limit <= 0 || current < 0 || current >= limit || below <= 0 {
		return 0, fmt.Errorf("require memory headroom for below-limit allocation: limit=%d current=%d", limit, current)
	}
	return below, nil
}

func validateMemoryBelow(workload, ready memoryWorkload, before, state memorySnapshot, below int64) error {
	limit, err := strconv.ParseInt(before.Maximum, 10, 64)
	if err != nil {
		return fmt.Errorf("parse baseline memory limit: %w", err)
	}
	if err := validateMemoryLimit(state, limit); err != nil {
		return err
	}
	if state.Cgroup != before.Cgroup || workload.PID <= 0 || workload.PID != ready.PID || workload.StartTicks == "" || workload.StartTicks != ready.StartTicks || workload.Name != ready.Name ||
		workload.Allocated != below || below <= 0 || workload.HeldSeconds < 3 || state.Current < below || state.Current > limit ||
		state.Events["oom"] != before.Events["oom"] || state.Events["oom_kill"] != before.Events["oom_kill"] {
		return fmt.Errorf("verify allocation below configured memory limit: workload=%+v ready=%+v before=%+v after=%+v", workload, ready, before, state)
	}
	return nil
}

func validateMemoryOOM(observation memoryObservation, cgroup string, limit int64) error {
	if err := validateMemoryLimit(observation.Before, limit); err != nil {
		return err
	}
	if err := validateMemoryLimit(observation.After, limit); err != nil {
		return err
	}
	if !observation.Finished || observation.TimedOut || observation.Error != "" || observation.Before.Cgroup != cgroup || observation.After.Cgroup != cgroup ||
		observation.After.Events["oom"] <= observation.Before.Events["oom"] {
		return fmt.Errorf("verify workload OOM counters: %+v", observation)
	}
	if victims := observation.After.Events["oom_kill"] - observation.Before.Events["oom_kill"]; victims < 1 {
		return fmt.Errorf("verify workload OOM events in %s: observed=%d group_ooms=%d", cgroup, victims,
			observation.After.Events["oom_group_kill"]-observation.Before.Events["oom_group_kill"])
	}

	return nil
}

func validateMemoryHostBaseline(host memoryHost, services ...string) error {
	if host.BootID == "" || host.Kernel == "" || host.FirstSequence == nil || host.LastSequence < *host.FirstSequence || host.Available <= 0 {
		return fmt.Errorf("require host OOM evidence and available RAM: %+v", host)
	}
	for _, command := range services {
		found := false
		for _, process := range host.Processes {
			found = found || process.Command == command && process.StartTicks != ""
		}
		if !found {
			return fmt.Errorf("find service %s before memory exhaustion", command)
		}
	}
	return nil
}

func validateMemoryHostIdentity(before, after memoryHost) error {
	if before.BootID == "" || after.BootID != before.BootID || after.Kernel != before.Kernel || after.LastSequence < before.LastSequence ||
		after.FirstSequence == nil || *after.FirstSequence > before.LastSequence+1 {
		return fmt.Errorf("verify host identity and complete kernel log: before=%+v after=%+v", before, after)
	}
	for pid, process := range before.Processes {
		if after.Processes[pid] != process {
			return fmt.Errorf("verify host service process %s (%s) did not restart", pid, process.Command)
		}
	}
	return nil
}

func validateMemoryHost(before, after memoryHost, boundary, workloadCgroup, name string) error {
	if err := validateMemoryHostIdentity(before, after); err != nil {
		return err
	}
	root := strings.TrimPrefix(boundary, "/sys/fs/cgroup")
	oom := false
	killed := make(map[int]struct{})
	for _, record := range after.OOMMessages {
		if record.Sequence <= before.LastSequence {
			return fmt.Errorf("verify fresh kernel OOM evidence: %+v", record)
		}
		message := record.Message
		if strings.Contains(message, "oom-kill:") {
			fields := make(map[string]string)
			for _, field := range strings.Split(message, ",") {
				if k, v, ok := strings.Cut(strings.TrimSpace(field), "="); ok {
					fields[k] = v
				}
			}
			group, task := fields["oom_memcg"], fields["task_memcg"]
			if group == "" || (group != root && !strings.HasPrefix(group, root+"/")) || task != workloadCgroup || fields["task"] != name || !strings.Contains(message, "CONSTRAINT_MEMCG") {
				return fmt.Errorf("detect OOM outside workload %s in %s: %s", name, workloadCgroup, message)
			}
			oom = true
		}
		if strings.Contains(strings.ToLower(message), "killed process") {
			if !oom || name == "" || !strings.Contains(message, "("+name+")") || !strings.Contains(strings.ToLower(message), "memory cgroup out of memory") {
				return fmt.Errorf("attribute kernel OOM victim to workload %s: %s", name, message)
			}
			index := strings.Index(strings.ToLower(message), "killed process ")
			fields := strings.Fields(message[index+len("killed process "):])
			if len(fields) == 0 {
				return fmt.Errorf("parse kernel OOM victim: %s", message)
			}
			pid, err := strconv.Atoi(fields[0])
			if err != nil || pid <= 0 {
				return fmt.Errorf("parse kernel OOM victim PID: %s", message)
			}
			killed[pid] = struct{}{}
		}
		if strings.Contains(message, "oom_reaper:") && !strings.Contains(message, "("+name+")") {
			return fmt.Errorf("detect unrelated OOM reaper victim: %s", message)
		}
	}
	if !oom || len(killed) != 1 {
		return fmt.Errorf("find exactly one workload OOM victim for %s: %+v", name, after.OOMMessages)
	}
	return nil
}

func validateMemoryHealth(before, after memoryHealth) error {
	if before.Pod.UID == "" || before.Node.UID == "" || before.Pod.UID != after.Pod.UID || before.Node.UID != after.Node.UID ||
		before.Pod.Spec.NodeName != after.Pod.Spec.NodeName || after.Pod.DeletionTimestamp != nil || after.Node.DeletionTimestamp != nil ||
		after.Pod.Status.Phase != corev1.PodRunning || !kubeobjects.PodReady(after.Pod) || !k8sNodeReady(after.Node) {
		return fmt.Errorf("verify target pod and host remained ready without replacement")
	}
	for _, condition := range after.Node.Status.Conditions {
		if condition.Type == corev1.NodeMemoryPressure && condition.Status != corev1.ConditionFalse {
			return fmt.Errorf("verify host memory pressure: %+v", condition)
		}
	}
	for _, statuses := range [][2][]corev1.ContainerStatus{
		{before.Pod.Status.ContainerStatuses, after.Pod.Status.ContainerStatuses},
		{before.Pod.Status.InitContainerStatuses, after.Pod.Status.InitContainerStatuses},
	} {
		if len(statuses[0]) != len(statuses[1]) {
			return fmt.Errorf("verify target container membership did not change")
		}
		for i, initial := range statuses[0] {
			current := statuses[1][i]
			if initial.Name != current.Name || initial.ContainerID != current.ContainerID || initial.RestartCount != current.RestartCount ||
				(initial.Ready && !current.Ready) || (initial.State.Running != nil && current.State.Running == nil) ||
				!reflect.DeepEqual(initial.LastTerminationState, current.LastTerminationState) {
				return fmt.Errorf("verify target container %s did not restart or terminate: before=%+v after=%+v", initial.Name, initial, current)
			}
		}
	}
	return nil
}
