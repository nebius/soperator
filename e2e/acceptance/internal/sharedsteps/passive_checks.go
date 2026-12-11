package sharedsteps

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cucumber/godog"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

const (
	passiveCPUJobTimeout          = 3 * time.Minute
	passiveGPUJobTimeout          = 5 * time.Minute
	passiveHCProgramTimeout       = 2 * time.Minute
	passiveAllocGPUDrainTimeout   = 3 * time.Minute
	passiveAllocGPUJobTimeout     = 4 * time.Minute
	passiveAllocGPURecoverTimeout = 3 * time.Minute
	passiveAllocMemDrainTimeout   = 3 * time.Minute
	passiveAllocMemJobTimeout     = 4 * time.Minute
	passiveAllocMemRecoverTimeout = 3 * time.Minute
	passiveTmpfsCleanupTimeout    = 1 * time.Minute

	passiveAllocGPUReason = "[user_problem] alloc_gpus_busy"
	passiveAllocMemReason = "[user_problem] alloc_mem_used"

	passiveAllocMemPressurePath = "/mnt/memory/soperator-acceptance-alloc-mem-used"
	allocMemPressureMargin      = uint64(2 * 1024 * 1024 * 1024)
	allocMemPressureMinimum     = uint64(1 * 1024 * 1024 * 1024)
	gpuCountCommand             = "set -o pipefail; timeout 30s nvidia-smi -L | wc -l"

	dropPageCacheCheckName = "drop_page_cache"
)

type PassiveChecks struct {
	info     *framework.ClusterInfo
	runtime  framework.Runtime
	slurm    *framework.SlurmClient
	selector *framework.WorkerSelector

	worker    framework.WorkerInfo
	gpuWorker framework.WorkerInfo

	cpuPrologOutput string
	cpuEpilogOutput string
	cpuHooksJob     framework.SbatchJob
	wholeNodeJob    framework.SbatchJob

	// Worker clock right before the last manual HealthCheckProgram run, used to tell its output from older runs.
	hcProgramStartedAt time.Time

	gpuHooksJob                framework.SbatchJob
	gpuHealthRunIDs            []string
	gpuHCProgramBaselineRunIDs []string

	periodicGPUChecks []periodicGPUHealthCheck

	multiNodeGPUWorkers []framework.WorkerInfo
	multiNodeGPUJob     framework.SbatchJob

	nvidiaLibraryFault *nvidiaLibraryFault
	nvidiaFaultJob     framework.SbatchJob

	tmpfsJobID   string
	tmpfsExisted bool

	allocGPUScenarioActive bool
	unmanagedGPUPID        string
	allocGPUJob            framework.SbatchJob
	gpuCount               int

	allocMemScenarioActive bool
	allocMemJob            framework.SbatchJob
}

func NewPassiveChecks(info *framework.ClusterInfo, runtime framework.Runtime, slurm *framework.SlurmClient, selector *framework.WorkerSelector) *PassiveChecks {
	return &PassiveChecks{
		info:     info,
		runtime:  runtime,
		slurm:    slurm,
		selector: selector,
	}
}

func (s *PassiveChecks) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Step(`^a worker is selected$`, s.withWorkerReservation(s.aWorkerIsSelected))
	sc.Step(`^a CPU-only Slurm job runs on the selected worker$`, s.aCPUOnlySlurmJobRunsOnTheSelectedWorker)
	sc.Step(`^the CPU job Prolog check runner output is fresh and healthy$`, s.theCPUJobPrologCheckRunnerOutputIsFreshAndHealthy)
	sc.Step(`^the CPU job Epilog check runner output is fresh and healthy$`, s.theCPUJobEpilogCheckRunnerOutputIsFreshAndHealthy)
	sc.Step(`^GPU-only passive checks are not executed for the CPU job$`, s.gpuOnlyPassiveChecksAreNotExecutedForTheCPUJob)
	sc.Step(`^the drop_page_cache passive check completed in Epilog$`, s.theDropPageCachePassiveCheckCompletedInEpilog)
	sc.Step(`^an idle worker is selected$`, s.withWorkerReservation(s.anIdleWorkerIsSelected))
	sc.Step(`^a whole-node Slurm job runs on the selected worker$`, s.aWholeNodeSlurmJobRunsOnTheSelectedWorker)
	sc.Step(`^the drop_page_cache passive check completed in the whole-node job Epilog$`, s.theDropPageCachePassiveCheckCompletedInTheWholeNodeJobEpilog)
	sc.Step(`^the drop_page_cache passive check is not executed in the CPU job Epilog$`, s.theDropPageCachePassiveCheckIsNotExecutedInTheCPUJobEpilog)
	sc.Step(`^memory pressure is created on the selected worker$`, s.memoryPressureIsCreatedOnTheSelectedWorker)
	sc.Step(`^an all-memory Slurm job is submitted to the selected worker$`, s.anAllMemorySlurmJobIsSubmittedToTheSelectedWorker)
	sc.Step(`^the selected worker is drained by alloc_mem_used$`, s.theSelectedWorkerIsDrainedByAllocMemUsed)
	sc.Step(`^the memory pressure is removed$`, s.theMemoryPressureIsRemoved)
	sc.Step(`^HealthCheckProgram runs on the selected worker$`, s.healthCheckProgramRunsOnTheSelectedWorker)
	sc.Step(`^the nvidia_libraries check passes in HealthCheckProgram on the selected GPU worker$`, s.theNVIDIALibrariesCheckPassesInHealthCheckProgramOnTheSelectedGPUWorker)
	sc.Step(`^the nvidia_libraries check passed in the CPU job Prolog$`, s.theNVIDIALibrariesCheckPassedInTheCPUJobProlog)
	sc.Step(`^the selected worker no longer has alloc_mem_used reason$`, s.theSelectedWorkerNoLongerHasAllocMemUsedReason)
	sc.Step(`^the selected worker is usable after alloc_mem_used$`, s.theSelectedWorkerIsUsableAfterAllocMemUsed)
	sc.Step(`^a GPU worker is selected$`, s.withWorkerReservation(s.aGPUWorkerIsSelected))
	sc.Step(`^a small GPU Slurm job runs on the selected GPU worker$`, s.aSmallGPUSlurmJobRunsOnTheSelectedGPUWorker)
	sc.Step(`^the GPU job health-check Prolog report is fresh and passing$`, s.theGPUJobHealthCheckPrologReportIsFreshAndPassing)
	sc.Step(`^the GPU job health-check Epilog report is fresh and passing$`, s.theGPUJobHealthCheckEpilogReportIsFreshAndPassing)
	sc.Step(`^HealthCheckProgram runs on the selected GPU worker$`, s.healthCheckProgramRunsOnTheSelectedGPUWorker)
	sc.Step(`^the GPU HealthCheckProgram report is fresh and passing$`, s.theGPUHealthCheckProgramReportIsFreshAndPassing)
	sc.Step(`^raw GPU health-check command outputs are present$`, s.rawGPUHealthCheckCommandOutputsArePresent)
	sc.Step(`^two idle GPU workers are selected$`, s.withWorkerReservation(s.twoIdleGPUWorkersAreSelected))
	sc.Step(`^a Slurm job using every GPU on both workers runs$`, s.aSlurmJobUsingEveryGPUOnBothWorkersRuns)
	sc.Step(`^each worker's Prolog GPU health-check report for the job is fresh and passing$`, s.eachWorkersPrologGPUHealthCheckReportForTheJobIsFreshAndPassing)
	sc.Step(`^each worker's Epilog GPU health-check report for the job is fresh and passing$`, s.eachWorkersEpilogGPUHealthCheckReportForTheJobIsFreshAndPassing)
	sc.Step(`^(libcuda\.so\.1|libnvidia-ml\.so\.1) is replaced with (a truncated file|a corrupt file) on the selected GPU worker only$`, s.aLibraryIsReplacedWithAFaultyFileOnTheSelectedGPUWorkerOnly)
	sc.Step(`^a CPU-only Slurm job is submitted to the selected GPU worker$`, s.aCPUOnlySlurmJobIsSubmittedToTheSelectedGPUWorker)
	sc.Step(`^the CPU-only job is requeued without running$`, s.theCPUOnlyJobIsRequeuedWithoutRunning)
	sc.Step(`^the selected GPU worker is drained by nvidia_libraries because (\S+) is (file too short|not loadable) in Prolog$`, s.theSelectedGPUWorkerIsDrainedByNVIDIALibrariesBecauseTheLibraryFailsInProlog)
	sc.Step(`^the NVIDIA library fault is removed from the selected GPU worker$`, s.theNVIDIALibraryFaultIsRemovedFromTheSelectedGPUWorker)
	sc.Step(`^the selected GPU worker no longer has the nvidia_libraries reason$`, s.theSelectedGPUWorkerNoLongerHasTheNVIDIALibrariesReason)
	sc.Step(`^the selected GPU worker is usable after nvidia_libraries$`, s.theSelectedGPUWorkerIsUsableAfterNVIDIALibraries)
	sc.Step(`^the periodic HealthCheckProgram has just completed on the selected GPU worker$`, s.thePeriodicHealthCheckProgramHasJustCompletedOnTheSelectedGPUWorker)
	sc.Step(`^the powered-up GPU workers are selected for periodic health checks$`, s.withWorkerReservation(s.thePoweredUpGPUWorkersAreSelectedForPeriodicHealthChecks))
	sc.Step(`^a new periodic GPU health check completes on every selected GPU worker$`, s.aNewPeriodicGPUHealthCheckCompletesOnEverySelectedGPUWorker)
	sc.Step(`^every new periodic GPU health-check report is passing$`, s.everyNewPeriodicGPUHealthCheckReportIsPassing)
	sc.Step(`^every new periodic GPU health-check report has metadata matching its worker$`, s.everyNewPeriodicGPUHealthCheckReportHasMetadataMatchingItsWorker)
	sc.Step(`^every new periodic GPU health-check report has its raw command outputs$`, s.everyNewPeriodicGPUHealthCheckReportHasItsRawCommandOutputs)
	sc.Step(`^a Slurm job checks its job tmpfs directory on the selected worker$`, s.aSlurmJobChecksItsJobTmpfsDirectoryOnTheSelectedWorker)
	sc.Step(`^the job tmpfs directory existed during the job$`, s.theJobTmpfsDirectoryExistedDuringTheJob)
	sc.Step(`^the job tmpfs directory is removed after the job exits$`, s.theJobTmpfsDirectoryIsRemovedAfterTheJobExits)
	sc.Step(`^an unmanaged GPU workload is started on the selected GPU worker$`, s.anUnmanagedGPUWorkloadIsStartedOnTheSelectedGPUWorker)
	sc.Step(`^a full-node GPU Slurm job is submitted to the selected GPU worker$`, s.aFullNodeGPUSlurmJobIsSubmittedToTheSelectedGPUWorker)
	sc.Step(`^the selected GPU worker is drained by alloc_gpus_busy$`, s.theSelectedGPUWorkerIsDrainedByAllocGPUsBusy)
	sc.Step(`^the unmanaged GPU workload is stopped$`, s.theUnmanagedGPUWorkloadIsStopped)
	sc.Step(`^the selected GPU worker no longer has alloc_gpus_busy reason$`, s.theSelectedGPUWorkerNoLongerHasAllocGPUsBusyReason)
	sc.Step(`^the selected GPU worker is usable after alloc_gpus_busy$`, s.theSelectedGPUWorkerIsUsableAfterAllocGPUsBusy)
}

// Manual HealthCheckProgram runs must own their workers too, so they cannot
// satisfy another scenario's periodic assertions, even in standalone runs.
func (s *PassiveChecks) withWorkerReservation(selectWorkers func(context.Context) error) func(context.Context) (context.Context, error) {
	return func(ctx context.Context) (context.Context, error) {
		if !framework.HasWorkerReservation(ctx) {
			ctx = framework.WithWorkerReservation(ctx, framework.NewReservationManager(), "passive checks")
		}
		return ctx, selectWorkers(ctx)
	}
}

func (s *PassiveChecks) CleanupAndReset(ctx context.Context) {
	s.cleanupAndResetNVIDIALibraryFault(ctx)
	cancelUnreservedJob(ctx, s.runtime, s.slurm, s.multiNodeGPUJob.ID, passiveGPUJobTimeout)
	cancelUnreservedJob(ctx, s.runtime, s.slurm, s.wholeNodeJob.ID, passiveCPUJobTimeout)
	s.cleanupAndResetAllocMem(ctx)
	s.cleanupAndResetAllocGPU(ctx)
	s.cleanupAndResetTmpfs(ctx)

	s.worker = framework.WorkerInfo{}
	s.gpuWorker = framework.WorkerInfo{}
	s.cpuPrologOutput = ""
	s.cpuEpilogOutput = ""
	s.cpuHooksJob = framework.SbatchJob{}
	s.wholeNodeJob = framework.SbatchJob{}
	s.hcProgramStartedAt = time.Time{}
	s.gpuHooksJob = framework.SbatchJob{}
	s.gpuHealthRunIDs = nil
	s.gpuHCProgramBaselineRunIDs = nil
	s.periodicGPUChecks = nil
	s.multiNodeGPUWorkers = nil
	s.multiNodeGPUJob = framework.SbatchJob{}
	s.gpuCount = 0
}

func (s *PassiveChecks) aWorkerIsSelected(ctx context.Context) error {
	if s.worker.Name != "" {
		return nil
	}
	workers, err := s.selector.PickWorkers(ctx, 1)
	if err != nil {
		return framework.SkipIfInsufficientWorkers(s.runtime, err)
	}
	s.worker = workers[0]
	s.runtime.Logf("passive checks: selected worker=%s", s.worker.Name)
	return nil
}

func (s *PassiveChecks) aCPUOnlySlurmJobRunsOnTheSelectedWorker(ctx context.Context) error {
	if err := s.ensureWorkerSelected(ctx); err != nil {
		return err
	}
	s.cpuHooksJob = framework.SbatchJob{}

	job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName:      "e2e-passive-cpu-hooks",
		Nodes:        1,
		Nodelist:     []string{s.worker.Name},
		TasksPerNode: 1,
		Wrap:         "true",
	})
	if err != nil {
		return err
	}
	if err := framework.WaitForJobSucceeded(ctx, s.runtime, s.slurm, job, passiveCPUJobTimeout); err != nil {
		return err
	}
	s.cpuHooksJob = job
	return nil
}

func (s *PassiveChecks) theCPUJobPrologCheckRunnerOutputIsFreshAndHealthy(ctx context.Context) error {
	output, err := s.cpuCheckRunnerOutput(ctx, "prolog")
	if err != nil {
		return err
	}
	s.cpuPrologOutput = output
	return assertLoggedCheckOutputsExist(ctx, s.runtime, s.worker, output)
}

func (s *PassiveChecks) theCPUJobEpilogCheckRunnerOutputIsFreshAndHealthy(ctx context.Context) error {
	output, err := s.cpuCheckRunnerOutput(ctx, "epilog")
	if err != nil {
		return err
	}
	s.cpuEpilogOutput = output
	return assertLoggedCheckOutputsExist(ctx, s.runtime, s.worker, output)
}

func (s *PassiveChecks) cpuCheckRunnerOutput(ctx context.Context, hook string) (string, error) {
	if s.cpuHooksJob.IsZero() {
		return "", fmt.Errorf("CPU hook job is not captured")
	}
	output, err := waitForHealthyCheckRunnerOutputForJob(ctx, s.runtime, s.worker, checkRunnerOutputPath(s.info.TargetSoperatorVersion, s.worker.Name, hook), s.cpuHooksJob.ID, passiveCPUJobTimeout)
	if err != nil {
		return "", fmt.Errorf("%s check_runner output: %w", hook, err)
	}
	return output, nil
}

func (s *PassiveChecks) gpuOnlyPassiveChecksAreNotExecutedForTheCPUJob(ctx context.Context) error {
	if s.cpuPrologOutput == "" || s.cpuEpilogOutput == "" {
		return fmt.Errorf("CPU job check_runner outputs are not captured")
	}
	if err := assertCheckRunnerCheckAbsent(s.cpuPrologOutput, gpuHealthCheckName); err != nil {
		return fmt.Errorf("CPU prolog: %w", err)
	}
	if err := assertCheckRunnerCheckAbsent(s.cpuEpilogOutput, gpuHealthCheckName); err != nil {
		return fmt.Errorf("CPU epilog: %w", err)
	}
	return nil
}

func (s *PassiveChecks) theDropPageCachePassiveCheckCompletedInEpilog(ctx context.Context) error {
	if s.cpuHooksJob.IsZero() {
		return fmt.Errorf("CPU hook job is not captured")
	}
	return s.dropPageCacheCompletedInEpilogOf(ctx, s.cpuHooksJob, passiveCPUJobTimeout)
}

// A whole-node job pinned to a busy worker would wait for it, so the worker must be idle already.
func (s *PassiveChecks) anIdleWorkerIsSelected(ctx context.Context) error {
	var (
		workers []framework.WorkerInfo
		err     error
	)
	if framework.HasWorkerReservation(ctx) {
		workers, err = s.selector.Acquire(ctx, framework.WorkerRequirements{Count: 1, Idle: true})
	} else {
		var snapshot framework.WorkerSnapshot
		if snapshot, err = s.selector.Snapshot(ctx); err == nil {
			workers, err = snapshot.PickIdleWorkers(1)
		}
	}
	if err != nil {
		return framework.SkipIfInsufficientWorkers(s.runtime, err)
	}
	s.worker = workers[0]
	s.runtime.Logf("passive checks: selected idle worker=%s", s.worker.Name)
	return nil
}

func (s *PassiveChecks) aWholeNodeSlurmJobRunsOnTheSelectedWorker(ctx context.Context) error {
	job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName:      "e2e-passive-whole-node-hooks",
		Nodes:        1,
		Nodelist:     []string{s.worker.Name},
		TasksPerNode: 1,
		// Allocates every CPU of the worker, which makes the job a whole-node one on CPU and GPU workers alike.
		Args: []string{"--exclusive"},
		Wrap: "true",
	})
	if err != nil {
		return err
	}
	s.wholeNodeJob = job
	// On a GPU worker a whole-node job also runs the GPU health checks in Prolog and Epilog.
	return framework.WaitForJobSucceeded(ctx, s.runtime, s.slurm, job, passiveGPUJobTimeout)
}

func (s *PassiveChecks) theDropPageCachePassiveCheckCompletedInTheWholeNodeJobEpilog(ctx context.Context) error {
	return s.dropPageCacheCompletedInEpilogOf(ctx, s.wholeNodeJob, passiveGPUJobTimeout)
}

func (s *PassiveChecks) theDropPageCachePassiveCheckIsNotExecutedInTheCPUJobEpilog(ctx context.Context) error {
	epilog, err := s.cpuCheckRunnerOutput(ctx, "epilog")
	if err != nil {
		return err
	}
	return assertCheckRunnerCheckAbsent(epilog, dropPageCacheCheckName)
}

func (s *PassiveChecks) dropPageCacheCompletedInEpilogOf(ctx context.Context, job framework.SbatchJob, timeout time.Duration) error {
	if s.worker.Name == "" {
		return fmt.Errorf("worker is not selected")
	}
	epilog, err := waitForHealthyCheckRunnerOutputForJob(ctx, s.runtime, s.worker, checkRunnerOutputPath(s.info.TargetSoperatorVersion, s.worker.Name, "epilog"), job.ID, timeout)
	if err != nil {
		return fmt.Errorf("epilog check_runner output of job %s: %w", job.ID, err)
	}
	if err := assertCheckRunnerCheckOK(epilog, dropPageCacheCheckName); err != nil {
		return err
	}
	return assertLoggedCheckOutputsExist(ctx, s.runtime, s.worker, epilog)
}

func (s *PassiveChecks) memoryPressureIsCreatedOnTheSelectedWorker(ctx context.Context) error {
	if err := s.ensureWorkerSelected(ctx); err != nil {
		return err
	}
	availableBytes, err := s.availableMemoryBytes(ctx, s.worker)
	if err != nil {
		return err
	}
	realBytes, err := s.realMemoryBytes(ctx, s.worker)
	if err != nil {
		return err
	}
	pressureBytes, err := allocMemPressureBytes(availableBytes, realBytes)
	if err != nil {
		return err
	}

	s.allocMemScenarioActive = true
	cmd := fmt.Sprintf("rm -f %s && fallocate --length %d %s && ls -lh %s",
		framework.ShellQuote(passiveAllocMemPressurePath),
		pressureBytes,
		framework.ShellQuote(passiveAllocMemPressurePath),
		framework.ShellQuote(passiveAllocMemPressurePath),
	)
	if _, err := s.runtime.Worker(s.worker).RunWithDefaultRetry(ctx, cmd); err != nil {
		return fmt.Errorf("create memory pressure on %s: %w", s.worker.Name, err)
	}
	s.runtime.Logf("alloc_mem_used: created %d bytes of memory pressure on %s", pressureBytes, s.worker.Name)
	return nil
}

func (s *PassiveChecks) anAllMemorySlurmJobIsSubmittedToTheSelectedWorker(ctx context.Context) error {
	if s.worker.Name == "" {
		return fmt.Errorf("worker is not selected")
	}
	job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName:      "e2e-passive-alloc-mem-used",
		Nodes:        1,
		Nodelist:     []string{s.worker.Name},
		TasksPerNode: 1,
		Args:         []string{"--mem=0", "--no-requeue"},
		Wrap:         "true",
	})
	if err != nil {
		return err
	}
	s.allocMemJob = job

	// alloc_mem_used should reject the allocation in Prolog while the node has
	// less available memory than the job requested, then drain the node.
	info, err := waitForExpectedPrologFailure(
		ctx, s.runtime, s.slurm, job, passiveAllocMemJobTimeout, "alloc_mem_used",
	)
	if err != nil {
		return err
	}
	s.runtime.Logf("alloc_mem_used trigger job %s finished as expected: state=%s exit_code=%s", job.ID, info.SacctState, info.SacctExit)
	s.allocMemJob = framework.SbatchJob{}
	return nil
}

func (s *PassiveChecks) theSelectedWorkerIsDrainedByAllocMemUsed(ctx context.Context) error {
	if s.worker.Name == "" {
		return fmt.Errorf("worker is not selected")
	}
	return s.slurm.WaitForNodeReasonContains(ctx, s.worker.Name, passiveAllocMemReason, passiveAllocMemDrainTimeout)
}

func (s *PassiveChecks) theMemoryPressureIsRemoved(ctx context.Context) error {
	return s.removeMemoryPressure(ctx)
}

func (s *PassiveChecks) healthCheckProgramRunsOnTheSelectedWorker(ctx context.Context) error {
	if s.worker.Name == "" {
		return fmt.Errorf("worker is not selected")
	}
	startedAt, err := workerClockNow(ctx, s.runtime, s.worker)
	if err != nil {
		return err
	}
	s.hcProgramStartedAt = startedAt
	return runManualHCProgram(ctx, s.runtime, s.worker)
}

func (s *PassiveChecks) theSelectedWorkerNoLongerHasAllocMemUsedReason(ctx context.Context) error {
	if s.worker.Name == "" {
		return fmt.Errorf("worker is not selected")
	}
	return s.slurm.WaitForNodeReasonCleared(ctx, s.worker.Name, passiveAllocMemReason, passiveAllocMemRecoverTimeout)
}

func (s *PassiveChecks) theSelectedWorkerIsUsableAfterAllocMemUsed(ctx context.Context) error {
	if s.worker.Name == "" {
		return fmt.Errorf("worker is not selected")
	}
	if err := s.slurm.WaitForNodeUsable(ctx, s.worker.Name, passiveAllocMemRecoverTimeout); err != nil {
		return err
	}
	s.allocMemScenarioActive = false
	return nil
}

func (s *PassiveChecks) aGPUWorkerIsSelected(ctx context.Context) error {
	if s.gpuWorker.Name != "" {
		return nil
	}
	workers, err := s.selector.PickGPUWorkers(ctx, 1)
	if err != nil {
		return framework.SkipIfInsufficientWorkers(s.runtime, err)
	}
	s.gpuWorker = workers[0]
	s.worker = s.gpuWorker
	s.runtime.Logf("passive checks: selected GPU worker=%s", s.gpuWorker.Name)
	return nil
}

func (s *PassiveChecks) aSmallGPUSlurmJobRunsOnTheSelectedGPUWorker(ctx context.Context) error {
	if err := s.ensureGPUWorkerSelected(ctx); err != nil {
		return err
	}
	s.gpuHooksJob = framework.SbatchJob{}

	job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName:      "e2e-passive-gpu-hooks",
		Nodes:        1,
		Nodelist:     []string{s.gpuWorker.Name},
		GPUsPerNode:  1,
		TasksPerNode: 1,
		Wrap:         "true",
	})
	if err != nil {
		return err
	}
	if err := framework.WaitForJobSucceeded(ctx, s.runtime, s.slurm, job, passiveGPUJobTimeout); err != nil {
		return err
	}
	s.gpuHooksJob = job
	return nil
}

func (s *PassiveChecks) theGPUJobHealthCheckPrologReportIsFreshAndPassing(ctx context.Context) error {
	return s.gpuJobHealthCheckReportIsFreshAndPassing(ctx, "prolog")
}

func (s *PassiveChecks) theGPUJobHealthCheckEpilogReportIsFreshAndPassing(ctx context.Context) error {
	return s.gpuJobHealthCheckReportIsFreshAndPassing(ctx, "epilog")
}

func (s *PassiveChecks) gpuJobHealthCheckReportIsFreshAndPassing(ctx context.Context, hook string) error {
	if s.gpuWorker.Name == "" {
		return fmt.Errorf("GPU worker is not selected")
	}
	if s.gpuHooksJob.IsZero() {
		return fmt.Errorf("GPU hook job is not captured")
	}
	ids, err := waitForPassingHealthCheckReports(ctx, s.runtime, s.gpuWorker, gpuHealthCheckOutputPath(s.info.TargetSoperatorVersion, s.gpuWorker.Name, hook), s.gpuHooksJob.ID, nil, passiveGPUJobTimeout)
	if err != nil {
		return fmt.Errorf("%s %s report: %w", hook, gpuHealthCheckName, err)
	}
	s.gpuHealthRunIDs = append(s.gpuHealthRunIDs, ids...)
	return nil
}

func (s *PassiveChecks) healthCheckProgramRunsOnTheSelectedGPUWorker(ctx context.Context) error {
	if s.gpuWorker.Name == "" {
		return fmt.Errorf("GPU worker is not selected")
	}
	runCtx, cancel := context.WithTimeout(ctx, passiveHCProgramTimeout)
	defer cancel()
	if err := assertHealthCheckProgramConfigured(runCtx, s.runtime); err != nil {
		return err
	}
	s.gpuHCProgramBaselineRunIDs = nil
	output, exists, err := readWorkerFileIfExists(runCtx, s.runtime, s.gpuWorker, gpuHealthCheckOutputPath(s.info.TargetSoperatorVersion, s.gpuWorker.Name, "hc_program"))
	if err != nil {
		return fmt.Errorf("read previous GPU HealthCheckProgram report: %w", err)
	}
	if exists {
		reports, err := parseHealthCheckReports(output)
		if err != nil {
			return fmt.Errorf("parse previous GPU HealthCheckProgram report: %w", err)
		}
		for _, report := range reports {
			s.gpuHCProgramBaselineRunIDs = append(s.gpuHCProgramBaselineRunIDs, healthCheckRunID(report))
		}
	}
	return runManualHCProgram(runCtx, s.runtime, s.gpuWorker)
}

func (s *PassiveChecks) theGPUHealthCheckProgramReportIsFreshAndPassing(ctx context.Context) error {
	if s.gpuWorker.Name == "" {
		return fmt.Errorf("GPU worker is not selected")
	}
	ids, err := waitForPassingHealthCheckReports(ctx, s.runtime, s.gpuWorker, gpuHealthCheckOutputPath(s.info.TargetSoperatorVersion, s.gpuWorker.Name, "hc_program"), "", s.gpuHCProgramBaselineRunIDs, passiveHCProgramTimeout)
	if err != nil {
		return fmt.Errorf("hc_program %s report: %w", gpuHealthCheckName, err)
	}
	s.gpuHealthRunIDs = append(s.gpuHealthRunIDs, ids...)
	return nil
}

func (s *PassiveChecks) rawGPUHealthCheckCommandOutputsArePresent(ctx context.Context) error {
	if len(s.gpuHealthRunIDs) == 0 {
		return fmt.Errorf("GPU health-check run IDs are not captured")
	}
	return assertHealthCheckRawOutputsPresent(ctx, s.runtime, s.gpuWorker, s.info.TargetSoperatorVersion, s.gpuHealthRunIDs)
}

func (s *PassiveChecks) aSlurmJobChecksItsJobTmpfsDirectoryOnTheSelectedWorker(ctx context.Context) error {
	if err := s.ensureWorkerSelected(ctx); err != nil {
		return err
	}
	wrap := `printf 'JOB_ID=%s\n' "$SLURM_JOB_ID"; test -d "/mnt/memory/job_${SLURM_JOB_ID}"`
	job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName:      "e2e-passive-job-tmpfs",
		Nodes:        1,
		Nodelist:     []string{s.worker.Name},
		TasksPerNode: 1,
		Wrap:         wrap,
	})
	if err != nil {
		return err
	}
	if err := framework.WaitForJobSucceeded(ctx, s.runtime, s.slurm, job, passiveCPUJobTimeout); err != nil {
		return err
	}
	stdout, err := readJobFile(ctx, s.runtime, job.StdoutPath)
	if err != nil {
		return err
	}
	jobID := parseKeyValueLine(stdout, "JOB_ID")
	if jobID == "" {
		return fmt.Errorf("job tmpfs job id not found in stdout:\n%s", strings.TrimSpace(stdout))
	}
	s.tmpfsJobID = jobID
	s.tmpfsExisted = true
	return nil
}

func (s *PassiveChecks) theJobTmpfsDirectoryExistedDuringTheJob(ctx context.Context) error {
	if !s.tmpfsExisted || s.tmpfsJobID == "" {
		return fmt.Errorf("job tmpfs directory existence was not confirmed during the job")
	}
	return nil
}

func (s *PassiveChecks) theJobTmpfsDirectoryIsRemovedAfterTheJobExits(ctx context.Context) error {
	if s.worker.Name == "" || s.tmpfsJobID == "" {
		return fmt.Errorf("job tmpfs worker or job id is not captured")
	}
	targets := []string{
		"/mnt/memory/job_" + s.tmpfsJobID,
		"/mnt/jail/mnt/memory/job_" + s.tmpfsJobID,
	}
	if err := s.runtime.WaitFor(ctx, "job tmpfs directory removed", passiveTmpfsCleanupTimeout, framework.DefaultPollInterval, func(waitCtx context.Context) (bool, error) {
		var checks []string
		for _, target := range targets {
			checks = append(checks, fmt.Sprintf("test ! -e %s", framework.ShellQuote(target)))
		}
		probe := fmt.Sprintf("if %s; then echo gone; else echo exists; fi", strings.Join(checks, " && "))
		out, err := s.runtime.Worker(s.worker).Run(waitCtx, probe)
		if err != nil {
			return false, fmt.Errorf("check job tmpfs directory removal: %w", err)
		}
		state := strings.TrimSpace(out)
		if state == "gone" {
			return true, nil
		}
		if state == "exists" {
			return false, nil
		}
		return false, fmt.Errorf("unexpected job tmpfs removal probe output: %q", state)
	}); err != nil {
		return err
	}
	s.tmpfsJobID = ""
	s.tmpfsExisted = false
	return nil
}

func (s *PassiveChecks) anUnmanagedGPUWorkloadIsStartedOnTheSelectedGPUWorker(ctx context.Context) error {
	if err := s.ensureGPUWorkerSelected(ctx); err != nil {
		return err
	}
	s.allocGPUScenarioActive = true
	script := "CUDA_VISIBLE_DEVICES=0 nohup all_reduce_perf -b 1 -e 1 -g 1 -N 0 >/dev/null 2>&1 & echo $!"

	out, err := s.runtime.Worker(s.gpuWorker).RunWithDefaultRetry(ctx, framework.BashLC(script))
	if err != nil {
		return fmt.Errorf("start unmanaged GPU workload on %s: %w", s.gpuWorker.Name, err)
	}
	pid := strings.TrimSpace(out)
	if _, err := strconv.Atoi(pid); err != nil {
		return fmt.Errorf("parse unmanaged GPU workload PID from %q: %w", strings.TrimSpace(out), err)
	}
	s.unmanagedGPUPID = pid
	return s.waitForGPUComputeProcess(ctx)
}

func (s *PassiveChecks) aFullNodeGPUSlurmJobIsSubmittedToTheSelectedGPUWorker(ctx context.Context) error {
	if err := s.ensureGPUWorkerSelected(ctx); err != nil {
		return err
	}
	if err := s.ensureGPUCountDiscovered(ctx); err != nil {
		return err
	}

	job, err := s.slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName:      "e2e-passive-alloc-gpus-busy",
		Nodes:        1,
		Nodelist:     []string{s.gpuWorker.Name},
		GPUsPerNode:  s.gpuCount,
		TasksPerNode: 1,
		Args:         []string{"--no-requeue"},
		Wrap:         "true",
	})
	if err != nil {
		return err
	}
	s.allocGPUJob = job

	// This job is not expected to run successfully. It requests every GPU on
	// the worker while one GPU is already occupied by an unmanaged process, so
	// alloc_gpus_busy should reject the allocation in Prolog and drain the node.
	//
	// Prolog failure still runs Slurm/Epilog cleanup and can keep the job in
	// COMPLETING for a few minutes. Wait for squeue to clear so later scenarios
	// do not inherit unfinished cleanup from this disruptive check.
	// After the job leaves squeue, verify sacct recorded a terminal non-success
	// outcome. COMPLETED/0:0 would mean the Prolog guard did not catch the
	// unmanaged GPU process.
	info, err := waitForExpectedPrologFailure(
		ctx, s.runtime, s.slurm, job, passiveAllocGPUJobTimeout, "alloc_gpus_busy",
	)
	if err != nil {
		return err
	}
	s.runtime.Logf("alloc_gpus_busy trigger job %s finished as expected: state=%s exit_code=%s", job.ID, info.SacctState, info.SacctExit)
	s.allocGPUJob = framework.SbatchJob{}
	return nil
}

func (s *PassiveChecks) theSelectedGPUWorkerIsDrainedByAllocGPUsBusy(ctx context.Context) error {
	if s.gpuWorker.Name == "" {
		return fmt.Errorf("GPU worker is not selected")
	}
	return s.slurm.WaitForNodeReasonContains(ctx, s.gpuWorker.Name, passiveAllocGPUReason, passiveAllocGPUDrainTimeout)
}

func (s *PassiveChecks) theUnmanagedGPUWorkloadIsStopped(ctx context.Context) error {
	if err := s.stopUnmanagedGPUWorkload(ctx); err != nil {
		return err
	}
	s.unmanagedGPUPID = ""
	return nil
}

func (s *PassiveChecks) theSelectedGPUWorkerNoLongerHasAllocGPUsBusyReason(ctx context.Context) error {
	if s.gpuWorker.Name == "" {
		return fmt.Errorf("GPU worker is not selected")
	}
	return s.slurm.WaitForNodeReasonCleared(ctx, s.gpuWorker.Name, passiveAllocGPUReason, passiveAllocGPURecoverTimeout)
}

func (s *PassiveChecks) theSelectedGPUWorkerIsUsableAfterAllocGPUsBusy(ctx context.Context) error {
	if s.gpuWorker.Name == "" {
		return fmt.Errorf("GPU worker is not selected")
	}
	if err := s.slurm.WaitForNodeUsable(ctx, s.gpuWorker.Name, passiveAllocGPURecoverTimeout); err != nil {
		return err
	}
	s.allocGPUScenarioActive = false
	return nil
}

func (s *PassiveChecks) cleanupAndResetAllocMem(ctx context.Context) {
	if s.allocMemScenarioActive {
		if !s.allocMemJob.IsZero() {
			if err := s.slurm.CancelJob(ctx, s.allocMemJob.ID, passiveAllocMemJobTimeout); err != nil {
				s.runtime.Logf("cleanup: cancel alloc_mem_used trigger job %s: %v", s.allocMemJob.ID, err)
			}
		}
		if err := s.removeMemoryPressure(ctx); err != nil {
			reportCleanupErrorf(ctx, s.runtime, "remove alloc_mem_used memory pressure: %w", err)
		}
		if s.worker.Name != "" {
			if err := runManualHCProgram(ctx, s.runtime, s.worker); err != nil {
				s.runtime.Logf("cleanup: run hc_program on %s: %v", s.worker.Name, err)
			}
			if err := s.slurm.ResumeNodeIfDrainedByReason(ctx, s.worker.Name, passiveAllocMemReason); err != nil {
				s.runtime.Logf("cleanup: resume %s after alloc_mem_used: %v", s.worker.Name, err)
			}
		}
	}
	s.allocMemScenarioActive = false
	s.allocMemJob = framework.SbatchJob{}
}

func (s *PassiveChecks) cleanupAndResetAllocGPU(ctx context.Context) {
	if s.allocGPUScenarioActive {
		if !s.allocGPUJob.IsZero() {
			if err := s.slurm.CancelJob(ctx, s.allocGPUJob.ID, passiveAllocGPUJobTimeout); err != nil {
				s.runtime.Logf("cleanup: cancel alloc_gpus_busy trigger job %s: %v", s.allocGPUJob.ID, err)
			}
		}
		if err := s.stopUnmanagedGPUWorkload(ctx); err != nil {
			reportCleanupErrorf(ctx, s.runtime, "stop unmanaged GPU workload: %w", err)
		}
		if s.gpuWorker.Name != "" {
			if err := runManualHCProgram(ctx, s.runtime, s.gpuWorker); err != nil {
				s.runtime.Logf("cleanup: run hc_program on %s: %v", s.gpuWorker.Name, err)
			}
			if err := s.slurm.ResumeNodeIfDrainedByReason(ctx, s.gpuWorker.Name, passiveAllocGPUReason); err != nil {
				s.runtime.Logf("cleanup: resume %s after alloc_gpus_busy: %v", s.gpuWorker.Name, err)
			}
		}
	}
	s.allocGPUScenarioActive = false
	s.unmanagedGPUPID = ""
	s.allocGPUJob = framework.SbatchJob{}
}

func (s *PassiveChecks) cleanupAndResetTmpfs(ctx context.Context) {
	if s.worker.Name != "" && s.tmpfsJobID != "" {
		for _, target := range []string{
			"/mnt/memory/job_" + s.tmpfsJobID,
			"/mnt/jail/mnt/memory/job_" + s.tmpfsJobID,
		} {
			if _, err := s.runtime.Worker(s.worker).Run(ctx, fmt.Sprintf("rm -rf %s >/dev/null 2>&1 || true", framework.ShellQuote(target))); err != nil {
				s.runtime.Logf("cleanup: remove job tmpfs %s on %s: %v", target, s.worker.Name, err)
			}
		}
	}
	s.tmpfsJobID = ""
	s.tmpfsExisted = false
}

func (s *PassiveChecks) ensureWorkerSelected(ctx context.Context) error {
	if s.worker.Name != "" {
		return nil
	}
	return s.aWorkerIsSelected(ctx)
}

func (s *PassiveChecks) ensureGPUWorkerSelected(ctx context.Context) error {
	if s.gpuWorker.Name != "" {
		return nil
	}
	return s.aGPUWorkerIsSelected(ctx)
}

func (s *PassiveChecks) ensureGPUCountDiscovered(ctx context.Context) error {
	if s.gpuWorker.Name == "" {
		return fmt.Errorf("GPU worker is not selected")
	}
	if s.gpuCount > 0 {
		return nil
	}
	out, err := s.runtime.Worker(s.gpuWorker).RunWithDefaultRetry(ctx, framework.BashLC(gpuCountCommand))
	if err != nil {
		return fmt.Errorf("count GPUs on %s: %w", s.gpuWorker.Name, err)
	}
	count, err := parseGPUCount(s.gpuWorker.Name, out)
	if err != nil {
		return err
	}
	s.gpuCount = count
	s.runtime.Logf("passive checks: discovered GPU count worker=%s gpu_count=%d", s.gpuWorker.Name, s.gpuCount)
	return nil
}

func parseGPUCount(workerName, output string) (int, error) {
	count, err := strconv.Atoi(strings.TrimSpace(output))
	if err != nil || count <= 0 {
		return 0, fmt.Errorf("invalid GPU count on %s: %q", workerName, strings.TrimSpace(output))
	}
	return count, nil
}

func (s *PassiveChecks) availableMemoryBytes(ctx context.Context, worker framework.WorkerInfo) (uint64, error) {
	out, err := s.runtime.Worker(worker).RunWithDefaultRetry(ctx, "free -b | awk '/^Mem:/ {print $7}'")
	if err != nil {
		return 0, fmt.Errorf("read available memory on %s: %w", worker.Name, err)
	}
	value, err := strconv.ParseUint(strings.TrimSpace(out), 10, 64)
	if err != nil || value == 0 {
		return 0, fmt.Errorf("invalid available memory on %s: %q", worker.Name, strings.TrimSpace(out))
	}
	return value, nil
}

func (s *PassiveChecks) realMemoryBytes(ctx context.Context, worker framework.WorkerInfo) (uint64, error) {
	node, err := s.slurm.NodeInfo(ctx, worker.Name)
	if err != nil {
		return 0, err
	}
	if node.RealMemoryMiB == 0 {
		return 0, fmt.Errorf("RealMemory was not found in Slurm node %s", worker.Name)
	}
	return node.RealMemoryMiB * 1024 * 1024, nil
}

func allocMemPressureBytes(availableBytes, realMemoryBytes uint64) (uint64, error) {
	if availableBytes == 0 || realMemoryBytes == 0 {
		return 0, fmt.Errorf("available memory and RealMemory must be non-zero")
	}
	targetAvailable := realMemoryBytes / 2
	if realMemoryBytes > allocMemPressureMargin {
		targetAvailable = realMemoryBytes - allocMemPressureMargin
	}

	var pressureBytes uint64
	if availableBytes > targetAvailable {
		pressureBytes = availableBytes - targetAvailable
	}
	if pressureBytes < allocMemPressureMinimum {
		pressureBytes = allocMemPressureMinimum
	}

	maxPressure := availableBytes / 2
	if pressureBytes > maxPressure {
		return 0, fmt.Errorf("memory pressure would require %d bytes with %d bytes available; refusing to consume more than half of available memory",
			pressureBytes, availableBytes)
	}
	return pressureBytes, nil
}

func (s *PassiveChecks) removeMemoryPressure(ctx context.Context) error {
	if s.worker.Name == "" {
		return nil
	}
	if _, err := s.runtime.Worker(s.worker).Run(ctx, fmt.Sprintf("rm -f %s", framework.ShellQuote(passiveAllocMemPressurePath))); err != nil {
		return fmt.Errorf("remove memory pressure on %s: %w", s.worker.Name, err)
	}
	return nil
}

func (s *PassiveChecks) waitForGPUComputeProcess(ctx context.Context) error {
	if s.gpuWorker.Name == "" {
		return fmt.Errorf("GPU worker is not selected")
	}
	if s.unmanagedGPUPID == "" {
		return fmt.Errorf("unmanaged GPU workload PID is not captured")
	}
	command := fmt.Sprintf("nvidia-smi -i 0 --query-compute-apps=pid --format=csv,noheader 2>/dev/null | awk 'NF' | grep -Fx %s >/dev/null && echo found || true",
		framework.ShellQuote(s.unmanagedGPUPID))
	return s.runtime.WaitFor(ctx, "unmanaged GPU compute process visible", 2*time.Minute, framework.DefaultPollInterval, func(waitCtx context.Context) (bool, error) {
		out, err := s.runtime.Worker(s.gpuWorker).RunWithDefaultRetry(waitCtx, command)
		if err != nil {
			return false, err
		}
		return strings.TrimSpace(out) == "found", nil
	})
}

func (s *PassiveChecks) stopUnmanagedGPUWorkload(ctx context.Context) error {
	if !s.allocGPUScenarioActive {
		return nil
	}
	worker := s.gpuWorker
	if worker.Name == "" {
		return nil
	}
	pid := strings.TrimSpace(s.unmanagedGPUPID)
	if pid == "" {
		return nil
	}
	command := fmt.Sprintf("kill %s >/dev/null 2>&1 || true; sleep 2; kill -9 %s >/dev/null 2>&1 || true",
		framework.ShellQuote(pid),
		framework.ShellQuote(pid),
	)
	_, err := s.runtime.Worker(worker).Run(ctx, command)
	if err != nil {
		return fmt.Errorf("stop unmanaged GPU workload on %s: %w", worker.Name, err)
	}
	return nil
}
